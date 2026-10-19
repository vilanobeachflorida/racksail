package containers

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

//go:embed manifest.yaml
var manifest []byte

// Module is the containers module.
type Module struct {
	modules.Base
	svc     atomic.Pointer[modules.Services]
	updates *updateCache
	health  *healthWatch

	mu   sync.Mutex
	stop context.CancelFunc
	done chan struct{}
}

// New returns the module, as its init registers it and tests build it.
func New() *Module {
	return &Module{Base: modules.NewBase(manifest), updates: newUpdateCache(), health: newHealthWatch()}
}

func init() {
	modules.Register(New())
}

// Paths Racksail writes under on behalf of apps, which the agent's file
// operations may reach: the engines' settings.
func init() {
	agent.AllowWrite("/etc/docker")
	agent.AllowWrite("/etc/containers/containers.conf.d")
	agent.AllowWrite("/etc/containers/registries.conf.d")
	agent.AllowUnit("docker.service")
	agent.AllowUnit("docker.socket")
	agent.AllowUnit("podman.service")
	agent.AllowUnit("podman.socket")
}

// Permissions the module checks beyond its kinds' operations.
var (
	PermExec = auth.RegisterPermission("containers.app.exec", "Open a shell in an app's or a stack's containers.", store.ScopeServer, store.ScopeAccount)
)

// services returns what the panel gave the module, once it did.
func (m *Module) services() *modules.Services { return m.svc.Load() }

func (m *Module) setServices(svc *modules.Services) {
	if svc != nil {
		m.svc.Store(svc)
	}
}

// Kinds implements modules.KindProvider.
func (m *Module) Kinds() []store.Kind {
	return []store.Kind{AppKind, StackKind, NetworkKind, EngineKind}
}

// Reconcilers implements modules.ReconcilerProvider.
func (m *Module) Reconcilers() []reconcile.Reconciler {
	return []reconcile.Reconciler{
		reconcile.Typed(AppKind, &appReconciler{m: m}),
		reconcile.Typed(StackKind, &stackReconciler{m: m}),
		reconcile.Typed(NetworkKind, &networkReconciler{m: m}),
		reconcile.Typed(EngineKind, &engineReconciler{m: m}),
	}
}

// Event types beyond those every kind has.
var (
	EventAppUpdateAvailable   = events.Type{Name: "containers.app.update_available", Description: "A newer image of an app's image is out.", Severity: events.SeverityNotice, Data: UpdateNotice{}}
	EventStackUpdateAvailable = events.Type{Name: "containers.stack.update_available", Description: "A newer image of a stack's service is out.", Severity: events.SeverityNotice, Data: UpdateNotice{}}
	EventAppCrashed           = events.Type{Name: "containers.app.crashed", Description: "An app's container stopped on its own.", Severity: events.SeverityWarning, Data: ContainerNotice{}}
	EventStackCrashed         = events.Type{Name: "containers.stack.crashed", Description: "A container of a stack stopped on its own.", Severity: events.SeverityWarning, Data: ContainerNotice{}}
	EventAppUnhealthy         = events.Type{Name: "containers.app.unhealthy", Description: "An app's health check fails.", Severity: events.SeverityWarning, Data: ContainerNotice{}}
	EventStackUnhealthy       = events.Type{Name: "containers.stack.unhealthy", Description: "The health check of a stack's container fails.", Severity: events.SeverityWarning, Data: ContainerNotice{}}
)

// UpdateNotice is what an update_available event carries.
type UpdateNotice struct {
	Service string `json:"service,omitempty" doc:"For a stack, the service whose image is newer"`
	Image   string `json:"image" doc:"The image"`
	Current string `json:"current,omitempty" doc:"The digest it runs"`
	Latest  string `json:"latest" doc:"The digest of the newer image"`
}

// ContainerNotice is what crashed and unhealthy events carry.
type ContainerNotice struct {
	Container string `json:"container" doc:"The container"`
	Service   string `json:"service,omitempty" doc:"For a stack, the service it runs"`
	ExitCode  int    `json:"exitCode,omitempty" doc:"How it ended, for one that stopped"`
}

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{EventAppUpdateAvailable, EventStackUpdateAvailable, EventAppCrashed, EventStackCrashed, EventAppUnhealthy, EventStackUnhealthy}
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: AppKind.Name(), Description: "A container app runs one image with its ports, data volumes and environment. Account apps run in the account's rootless Podman; the server's in Docker Engine or Podman.",
			Examples: []string{"Run jellyfin/jellyfin with its web interface on media.example.com", "Give Home Assistant its own address on the LAN", "Why does my app keep restarting?"}},
		{Kind: AppKind.Name(), Action: "apply_update", Description: "Pulls the newest image of the app's tag after a snapshot of its data; roll_back goes back to the image before.",
			Examples: []string{"Update Nextcloud", "Which apps have updates?"}},
		{Kind: AppKind.Name(), Action: "roll_back", Description: "Pins the app to the image it ran before its last update, and can put its data back as the snapshot before the update had it.",
			Examples: []string{"Roll back the last update of Paperless with its data"}},
		{Kind: StackKind.Name(), Description: "A compose stack runs the services of a compose file; named volumes and relative paths live in the stack's data directory.",
			Examples: []string{"Install this compose file as a stack", "Publish the stack's web service on cloud.example.com with the panel's sign-in"}},
		{Kind: NetworkKind.Name(), Description: "A container network: a bridge of its own, or macvlan or ipvlan addresses on the LAN for apps other devices must find.",
			Examples: []string{"Make a LAN network for 192.168.1.0/24 with addresses from 192.168.1.192/27"}},
		{Kind: EngineKind.Name(), Description: "The server's engine settings: Docker Engine or Podman, logs, the default network, where app data goes and when updates happen.",
			Examples: []string{"Keep app data on the tank pool", "Update apps between 2 and 4 in the morning"}},
	}
}

// HealthChecks implements modules.HealthProvider.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{{Name: "engine", Check: func(ctx context.Context, svc *modules.Services) error {
		if svc == nil || svc.Store == nil || svc.Agent == nil {
			return nil
		}
		server := store.ServerScope()
		apps, err := listAll(ctx, svc.Store, AppKind, store.Query{Scope: &server})
		if err != nil {
			return err
		}
		stacks, err := listAll(ctx, svc.Store, StackKind, store.Query{Scope: &server})
		if err != nil {
			return err
		}
		if len(apps) == 0 && len(stacks) == 0 {
			return nil
		}
		eng, err := engineOf(ctx, svc.Store, server)
		if err != nil {
			return err
		}
		info, err := EngineInfo.Call(ctx, svc.Agent, EngineInput{Engine: eng}, agent.CallOptions{})
		if err != nil {
			return err
		}
		if !info.Running {
			return ErrEngineStopped.New("engine", engineName(eng))
		}
		return nil
	}}}
}

// Start implements modules.Starter: it checks images for updates on the
// engine's schedule, updates the apps that want it in the update window,
// and watches containers that stop or turn unhealthy on their own.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.setServices(svc)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stop != nil {
		return nil
	}
	run, cancel := context.WithCancel(context.WithoutCancel(ctx))
	m.stop, m.done = cancel, make(chan struct{})
	go func() {
		defer close(m.done)
		m.loop(run)
	}()
	return nil
}

// Stop implements modules.Stopper.
func (m *Module) Stop(ctx context.Context) error {
	m.mu.Lock()
	cancel, done := m.stop, m.done
	m.stop, m.done = nil, nil
	m.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// How often the background work looks.
const (
	watchEvery   = time.Minute
	firstCheckIn = 2 * time.Minute
)

func (m *Module) loop(ctx context.Context) {
	svc := m.services()
	if svc == nil {
		return
	}
	log := svc.Log
	nextCheck := time.Now().Add(firstCheckIn)
	tick := time.NewTicker(watchEvery)
	defer tick.Stop()
	for {
		if err := m.watch(ctx); err != nil && ctx.Err() == nil && log != nil {
			log.Debug("watching containers", "error", err)
		}
		if !time.Now().Before(nextCheck) {
			eng, err := engineSettings(ctx, svc.Store)
			if err == nil {
				if err := m.checkAll(ctx, false); err != nil && ctx.Err() == nil && log != nil {
					log.Warn("checking container images for updates", "error", err)
				}
				if err := m.autoUpdate(ctx, eng.Spec, time.Now().UTC()); err != nil && ctx.Err() == nil && log != nil {
					log.Warn("updating container apps", "error", err)
				}
				hours := eng.Spec.UpdateCheckHours
				if eng.Spec.NoUpdateChecks || hours <= 0 {
					hours = 24 * 365
				}
				nextCheck = time.Now().Add(time.Duration(hours) * time.Hour)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// PlanTransition implements modules.TransitionPlanner: turning the module
// off stops the engines with every container, keeping images and data;
// turning it on starts them again, and the apps' reconciles start their
// containers; removing it removes what the engines kept, once their
// software is gone.
func (m *Module) PlanTransition(ctx context.Context, req modules.TransitionRequest) (reconcile.Plan, error) {
	engines, err := enginesInUse(ctx, req.Read)
	if err != nil {
		return reconcile.Plan{}, err
	}
	var plan reconcile.Plan
	switch {
	case req.Remove:
		for _, e := range []system.EngineRef{{Runtime: system.RuntimeDocker}, {Runtime: system.RuntimePodman}} {
			plan.Steps = append(plan.Steps, RemoveEngine.Titled("Remove what "+engineName(e)+" kept", EngineInput{Engine: e}))
		}
		for _, e := range engines {
			if e.Rootless() {
				plan.Steps = append(plan.Steps, RemoveEngine.Titled("Remove what "+engineName(e)+" kept", EngineInput{Engine: e}))
			}
		}
	case req.To == modules.StateOff:
		for _, e := range engines {
			plan.Steps = append(plan.Steps, StopEngine.Titled("Stop "+engineName(e), EngineInput{Engine: e}))
		}
	default:
		settings, err := engineSettings(ctx, req.Read)
		if err != nil {
			return reconcile.Plan{}, err
		}
		for _, e := range engines {
			install, err := installSteps(ctx, req.Read, e)
			if err != nil {
				return reconcile.Plan{}, err
			}
			plan.Steps = append(plan.Steps, install...)
			setup, err := m.engineSetup(ctx, e, settings.Spec)
			if err != nil {
				return reconcile.Plan{}, err
			}
			plan.Steps = append(plan.Steps, EnsureEngine.Titled("Start "+engineName(e), setup))
		}
	}
	return plan, nil
}

// enginesInUse are the engines apps, stacks and networks run in.
func enginesInUse(ctx context.Context, rd store.Reader) ([]system.EngineRef, error) {
	seen := map[string]bool{}
	var out []system.EngineRef
	add := func(scope store.Scope) error {
		e, err := engineOf(ctx, rd, scope)
		if err != nil {
			if store.ErrNotFound.Is(err) {
				return nil
			}
			return err
		}
		if !seen[e.String()] {
			seen[e.String()] = true
			out = append(out, e)
		}
		return nil
	}
	apps, err := listAll(ctx, rd, AppKind, store.Query{})
	if err != nil {
		return nil, err
	}
	for _, a := range apps {
		if !a.Deleted() {
			if err := add(a.Scope); err != nil {
				return nil, err
			}
		}
	}
	stacks, err := listAll(ctx, rd, StackKind, store.Query{})
	if err != nil {
		return nil, err
	}
	for _, s := range stacks {
		if !s.Deleted() {
			if err := add(s.Scope); err != nil {
				return nil, err
			}
		}
	}
	nets, err := listAll(ctx, rd, NetworkKind, store.Query{})
	if err != nil {
		return nil, err
	}
	for _, n := range nets {
		if !n.Deleted() {
			if err := add(n.Scope); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// installSteps install the software of an engine the first time something
// needs it.
func installSteps(ctx context.Context, rd store.Reader, e system.EngineRef) ([]agent.Step, error) {
	man, err := modules.ParseManifest(manifest)
	if err != nil {
		return nil, err
	}
	upstream := "docker"
	if e.Runtime == system.RuntimePodman {
		upstream = "podman"
	}
	return modules.InstallSteps(ctx, rd, man, upstream, modules.Install{})
}

// errNoServices is what code that needs the panel's services meets when
// the module wasn't given them yet.
var errNoServices = errors.New("containers: the module hasn't started yet")

// describeEngine names an engine for the UI's lists.
func describeEngine(e system.EngineRef) string {
	if e.Rootless() {
		return fmt.Sprintf("Podman (rootless, %s)", e.User)
	}
	return runtimeName(e.Runtime)
}
