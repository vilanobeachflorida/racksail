package containers

import (
	"context"
	_ "embed"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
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
	svc         atomic.Pointer[modules.Services]
	updates     *updateCache
	health      *healthWatch
	autos       *autoTries
	republished *republishTries

	mu   sync.Mutex
	stop context.CancelFunc
	done chan struct{}
}

// New returns the module, as its init registers it and tests build it.
func New() *Module {
	return &Module{
		Base: modules.NewBase(manifest), updates: newUpdateCache(), health: newHealthWatch(), autos: newAutoTries(),
		republished: newRepublishTries(),
	}
}

func init() {
	modules.Register(New())
}

// The engines' units, which the agent's unit operations may reach. Their
// settings are no write root: both engines run as root and start what
// their settings name, such as a runtime in daemon.json or conmon in
// containers.conf, so only EnsureEngine writes them, once
// checkEngineSettings has found nothing in them that makes the engine
// anything but Racksail's.
func init() {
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
	EventAppCrashed           = events.Type{Name: "containers.app.crashed", Description: "An app's container stopped on its own, or keeps stopping.", Severity: events.SeverityWarning, Data: ContainerNotice{}, About: containerAbout}
	EventStackCrashed         = events.Type{Name: "containers.stack.crashed", Description: "A container of a stack stopped on its own, or keeps stopping.", Severity: events.SeverityWarning, Data: ContainerNotice{}, About: containerAbout}
	EventAppUnhealthy         = events.Type{Name: "containers.app.unhealthy", Description: "An app's health check fails.", Severity: events.SeverityWarning, Data: ContainerNotice{}, About: containerAbout}
	EventStackUnhealthy       = events.Type{Name: "containers.stack.unhealthy", Description: "The health check of a stack's container fails.", Severity: events.SeverityWarning, Data: ContainerNotice{}, About: containerAbout}
	EventAppRecovered         = events.Type{Name: "containers.app.recovered", Description: "An app's container that stopped, kept stopping or failed its health check works again.", Severity: events.SeverityInfo, Data: ContainerNotice{}, About: containerAbout, Ends: []string{EventAppCrashed.Name, EventAppUnhealthy.Name}}
	EventStackRecovered       = events.Type{Name: "containers.stack.recovered", Description: "A stack's container that stopped, kept stopping or failed its health check works again.", Severity: events.SeverityInfo, Data: ContainerNotice{}, About: containerAbout, Ends: []string{EventStackCrashed.Name, EventStackUnhealthy.Name}}
)

// Besides their app or stack, the events of containers say which container
// they are about, as a stack runs several: one working again ends only its
// own alerts.
var containerAbout = []string{"container"}

// UpdateNotice is what an update_available event carries.
type UpdateNotice struct {
	Service string `json:"service,omitempty" doc:"For a stack, the service whose image is newer"`
	Image   string `json:"image" doc:"The image"`
	Current string `json:"current,omitempty" doc:"The digest it runs"`
	Latest  string `json:"latest" doc:"The digest of the newer image"`
}

// ContainerNotice is what crashed, unhealthy and recovered events carry.
type ContainerNotice struct {
	Container string `json:"container" doc:"The container"`
	Service   string `json:"service,omitempty" doc:"For a stack, the service it runs"`
	ExitCode  int    `json:"exitCode,omitempty" doc:"How it ended, for one that stopped"`
}

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{EventAppUpdateAvailable, EventStackUpdateAvailable, EventAppCrashed, EventStackCrashed, EventAppUnhealthy, EventStackUnhealthy, EventAppRecovered, EventStackRecovered}
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: AppKind.Name(), Description: "A container app runs one image with its ports, data volumes and environment. Account apps run in the account's rootless Podman, when the account's hosting plan includes container images; the server's in Docker Engine or Podman. A port open in the firewall lets everyone in, or only the networks its from lists.",
			Examples: []string{"Run jellyfin/jellyfin with its web interface on media.example.com", "Let only my LAN reach Jellyfin's port 8920", "Give Home Assistant its own address on the LAN", "Why does my app keep restarting?"}},
		{Kind: AppKind.Name(), Action: "apply_update", Description: "Pulls the newest image of the app's tag, after a snapshot of its data while the Backups module is on; roll_back goes back to the image before.",
			Examples: []string{"Update Nextcloud", "Which apps have updates?"}},
		{Kind: AppKind.Name(), Action: "roll_back", Description: "Pins the app to the image it ran before its last update, and can put its data back as the snapshot taken before the update had it, when there is one.",
			Examples: []string{"Roll back the last update of Paperless with its data"}},
		{Kind: StackKind.Name(), Description: "A compose stack runs the services of a compose file; named volumes and relative paths live in the stack's data directory.",
			Examples: []string{"Install this compose file as a stack", "Publish the stack's web service on cloud.example.com with the panel's sign-in"}},
		{Kind: NetworkKind.Name(), Description: "A container network: a bridge of its own, or macvlan or ipvlan addresses on the LAN for apps other devices must find.",
			Examples: []string{"Make a LAN network for 192.168.1.0/24 with addresses from 192.168.1.192/27"}},
		{Kind: EngineKind.Name(), Description: "The server's engine settings: Docker Engine or Podman, logs, the default network, where app data goes and when updates happen.",
			Examples: []string{"Keep app data on the tank pool", "Update apps between 02:00 and 04:00 UTC"}},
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
			return ErrEngineStopped.New("engine", runtimeName(eng.Runtime))
		}
		return nil
	}}}
}

// Start implements modules.Starter: it checks images for updates on the
// engine's schedule, updates the apps that want it in the update window,
// watches containers that stop or turn unhealthy on their own, and
// publishes web interfaces the edge doesn't serve again.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.setServices(svc)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stop != nil {
		return nil
	}
	run, cancel := context.WithCancel(context.WithoutCancel(ctx))
	// The goroutine closes its own channel: Stop may take m.done away, and
	// a later Start make another, before the goroutine first runs.
	done := make(chan struct{})
	m.stop, m.done = cancel, done
	go func() {
		defer close(done)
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
	if m.services() == nil {
		return
	}
	s := &schedule{started: time.Now()}
	tick := time.NewTicker(watchEvery)
	defer tick.Stop()
	for {
		m.tick(ctx, s, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// schedule is when the background work started and last checked images.
type schedule struct {
	started, checked time.Time
}

// checkDue reports whether images are due to be checked: a little after
// the panel starts, then as often as the engine's settings say, which are
// read again every time, so a change of them counts at once.
func (s *schedule) checkDue(settings EngineSpec, now time.Time) bool {
	hours := settings.UpdateCheckHours
	if settings.NoUpdateChecks || hours <= 0 {
		return false
	}
	if s.checked.IsZero() {
		return !now.Before(s.started.Add(firstCheckIn))
	}
	return !now.Before(s.checked.Add(time.Duration(hours) * time.Hour))
}

// tick is one round of the background work: it watches the containers,
// publishes again the web interfaces the edge doesn't serve, checks images
// when a check is due, and updates the apps and stacks that want it while
// the update window is open, which it looks at every round, however the
// checks fall.
func (m *Module) tick(ctx context.Context, s *schedule, now time.Time) {
	svc := m.services()
	if svc == nil {
		return
	}
	log := svc.Log
	if log == nil {
		log = slog.Default()
	}
	if err := m.watch(ctx); err != nil && ctx.Err() == nil {
		log.Debug("watching containers", "error", err)
	}
	if err := m.republish(ctx, now); err != nil && ctx.Err() == nil {
		log.Warn("publishing web interfaces again", "error", err)
	}
	eng, err := engineSettings(ctx, svc.Store)
	if err != nil {
		if ctx.Err() == nil {
			log.Warn("reading the container engine's settings", "error", err)
		}
		return
	}
	if s.checkDue(eng.Spec, now) {
		s.checked = now
		if err := m.checkAll(ctx, false); err != nil && ctx.Err() == nil {
			log.Warn("checking container images for updates", "error", err)
		}
	}
	if err := m.autoUpdate(ctx, eng.Spec, now.UTC()); err != nil && ctx.Err() == nil {
		log.Warn("updating container apps", "error", err)
	}
}

// PlanTransition implements modules.TransitionPlanner: turning the module
// off stops every container and then the engines, keeping images and
// data; turning it on starts the engines and the containers of the apps
// and stacks that aren't stopped, which their reconciles then look after;
// removing it removes what the engines kept, once their software is gone.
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
			setup, err := m.engineSetup(ctx, req.Read, e, settings)
			if err != nil {
				return reconcile.Plan{}, err
			}
			plan.Steps = append(plan.Steps, EnsureEngine.Titled("Start "+engineName(e), setup))
		}
		waiting := map[store.ID]bool{}
		if svc := m.services(); svc != nil {
			if waiting, err = capabilities.AllAwaiting(ctx, svc.Capabilities, req.Read); err != nil {
				return reconcile.Plan{}, err
			}
		}
		running, err := runningContainers(ctx, req.Read, waiting)
		if err != nil {
			return reconcile.Plan{}, err
		}
		for _, e := range engines {
			if names := running[e.String()]; len(names) > 0 {
				plan.Steps = append(plan.Steps, StartContainers.Titled("Start the containers of "+engineName(e), StartInput{Engine: e, Names: names}))
			}
		}
	}
	return plan, nil
}

// runningContainers are the containers of the apps and stacks that run, by
// engine, in the order they start: apps, then each stack's services after
// those they depend on. Those waiting for their data start once it is back.
func runningContainers(ctx context.Context, rd store.Reader, waiting map[store.ID]bool) (map[string][]string, error) {
	out := map[string][]string{}
	apps, err := listAll(ctx, rd, AppKind, store.Query{})
	if err != nil {
		return nil, err
	}
	for _, a := range apps {
		if a.Deleted() || a.Spec.Stopped || waiting[a.ID] {
			continue
		}
		e, err := engineOf(ctx, rd, a.Scope)
		if err != nil {
			return nil, err
		}
		out[e.String()] = append(out[e.String()], a.Spec.Name)
	}
	stacks, err := listAll(ctx, rd, StackKind, store.Query{})
	if err != nil {
		return nil, err
	}
	for _, s := range stacks {
		if s.Deleted() || s.Spec.Stopped || waiting[s.ID] {
			continue
		}
		e, err := engineOf(ctx, rd, s.Scope)
		if err != nil {
			return nil, err
		}
		p, err := ParseCompose([]byte(s.Spec.Compose), stackVars(s.Spec))
		if err != nil {
			continue
		}
		for _, svc := range p.Services {
			out[e.String()] = append(out[e.String()], s.Spec.Name+"-"+svc.Name)
		}
	}
	return out, nil
}

// enginesInUse are the engines apps, stacks and networks run in on the
// panel's own server, which the module's transitions start, stop and
// remove: an account's engine on another server of the cluster is that
// server's.
func enginesInUse(ctx context.Context, rd store.Reader) ([]system.EngineRef, error) {
	placed, err := placedEngines(ctx, rd)
	if err != nil {
		return nil, err
	}
	var out []system.EngineRef
	for _, p := range placed {
		if p.Server == "" {
			out = append(out, p.EngineRef)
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
