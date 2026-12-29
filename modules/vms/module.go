package vms

import (
	"context"
	_ "embed"
	"sync"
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

// Module is the virtual machines module.
type Module struct {
	modules.Base

	mu sync.Mutex
	// svc are the panel's services, once the panel has given them.
	svc *modules.Services
	// stop ends the module's background work while it is on.
	stop context.CancelFunc
	done chan struct{}
	// started is when each machine that waited for its bridge was last
	// started, and opened when each person last opened each console.
	started attempts
	opened  openings
}

// New returns the module.
func New() *Module { return &Module{Base: modules.NewBase(manifest)} }

func init() {
	modules.Register(New())
	// Machines' media, uploads and imports live under the module's own
	// directory, which is under /srv/racksail, a root the agent writes.
	for _, u := range incusUnits {
		agent.AllowUnit(u)
	}
}

// Permissions the module checks beyond its kinds' operations.
var (
	PermHostRead = auth.RegisterPermission("vms.host.read", "See the server's hardware for machines: its devices by IOMMU group, its USB devices and what it can't do.", store.ScopeServer)
	PermConsole  = auth.RegisterPermission("vms.machine.console", "Use a machine's console: its screen, keyboard and mouse, or its serial console.")
)

// services returns the panel's services, nil until the panel has given
// them.
func (m *Module) services() *modules.Services {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.svc
}

// keep remembers the panel's services the first time the panel gives
// them; exporting the API document gives empty ones.
func (m *Module) keep(svc *modules.Services) {
	if svc == nil || svc.Store == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.svc == nil {
		m.svc = svc
	}
}

// Kinds implements modules.KindProvider.
func (m *Module) Kinds() []store.Kind { return []store.Kind{Machine, ISO, Template} }

// Reconcilers implements modules.ReconcilerProvider. Templates are only
// settings, so they have no reconciler.
func (m *Module) Reconcilers() []reconcile.Reconciler {
	return []reconcile.Reconciler{
		reconcile.Typed(Machine, machineReconciler{m: m}),
		reconcile.Typed(ISO, isoReconciler{m: m}),
	}
}

// Events the module publishes beyond its kinds' own.
const (
	EventConsoleOpened = "vms.machine.console_opened"
	EventRecovered     = "vms.machine.recovered"
	EventUploadStarted = "vms.iso.upload_started"
)

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{
		{Name: EventConsoleOpened, Description: "Someone opened a machine's console: its screen or its serial console."},
		{Name: EventRecovered, Description: "A machine that should run had stopped by itself, and Racksail started it again."},
		{Name: EventUploadStarted, Description: "Someone started uploading an ISO image to the library."},
	}
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: "vms.machine", Description: "A virtual machine or system container run by Incus. Make one from an image such as debian/13/cloud or ubuntu/24.04/cloud, which cloud-init sets up with a user and SSH keys, or from an ISO image of the library with source type empty and the image in media with boot on.",
			Examples: []string{"Create a Debian 13 virtual machine with 2 CPUs, 4 GiB of memory and my SSH key", "Make an Ubuntu system container for Docker", "Give windows-11 8 GiB of memory"}},
		{Kind: "vms.machine", Action: "snapshot", Description: "Takes a snapshot of a machine before something risky, such as an upgrade, to restore it if it goes wrong.",
			Examples: []string{"Take a snapshot of debian-web before upgrading it"}},
		{Kind: "vms.machine", Action: "restore", Description: "Puts a machine back as one of its snapshots has it; what changed since is lost.",
			Examples: []string{"Restore debian-web to its snapshot before-upgrade"}},
		{Kind: "vms.machine", Action: "migrate", Description: "Moves a machine to another server of the cluster, while it runs when live migration is on.",
			Examples: []string{"Move home-assistant to the second server without stopping it"}},
		{Kind: "vms.iso", Description: "An ISO image in the library: downloaded by URL and checked against its checksum, or uploaded. Windows media can have the virtio drivers put into it with drivers and windowsVersion.",
			Examples: []string{"Add the Debian 13 netinst ISO to the library", "Put the virtio drivers into my Windows 11 media"}},
	}
}

// HealthChecks implements modules.HealthProvider: once machines need it,
// Incus must answer.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{{Name: "incus", Check: func(ctx context.Context, svc *modules.Services) error {
		if svc == nil || svc.Store == nil || svc.Agent == nil {
			return nil
		}
		page, err := svc.Store.List(ctx, store.Query{Kind: Machine.Name(), Limit: 1})
		if err != nil || len(page.Items) == 0 {
			return err
		}
		_, err = agent.VirtStatus.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
		return err
	}}}
}

// Capabilities implements modules.CapabilityProvider: what the machines run
// for monitoring, their part of accounts' portable archives, and which of
// them a restart of the server leaves off.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.keep(svc)
	return []capabilities.Provision{
		capabilities.Monitoring.Provide(monitoringTargets{m: m}),
		capabilities.Archive.Provide(accountArchive{m: m}),
		capabilities.Usage.Provide(usage{}),
		capabilities.UnderWay.Provide(underWay{}),
	}
}

// uploadMaxAge is how long an upload that was never finished is kept.
const uploadMaxAge = 24 * time.Hour

// Start implements modules.Starter: while the module is on, uploads that
// were given up are removed once a day has passed.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.keep(svc)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stop != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	// The goroutine closes its own channel: Stop clears m.done, maybe
	// before the goroutine starts.
	done := make(chan struct{})
	m.stop, m.done = cancel, done
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			cleanUploads(ctx, svc, time.Now())
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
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
	}
	return nil
}

// PlanTransition implements modules.TransitionPlanner: turning the module
// off stops its machines and keeps them, turning it on again starts those
// that should run, and removing it takes away the default storage pool and
// the module's directory.
func (m *Module) PlanTransition(ctx context.Context, req modules.TransitionRequest) (reconcile.Plan, error) {
	var plan reconcile.Plan
	machines, err := listMachines(ctx, req.Read, nil)
	if err != nil {
		return plan, err
	}
	switch {
	case req.Remove:
		plan.Steps = append(plan.Steps, agent.DeleteVirtPool.Titled("Remove the default storage pool for machines' disks", agent.VirtPoolName{Name: system.DefaultVirtPool}))
		if !req.KeepData {
			plan.Steps = append(plan.Steps, agent.RemovePath.Titled("Remove the ISO library, uploads and machines' disks", agent.RemovePathInput{Path: system.VirtDir, Recursive: true}))
		}
	case req.To == modules.StateOff:
		for _, obj := range machines {
			plan.Steps = append(plan.Steps, agent.SetInstanceState.Titled("Stop "+obj.Spec.Name, agent.InstanceStateInput{
				InstanceName: agent.InstanceName{Name: instanceName(obj.Scope, obj.Spec.Name), Owner: string(obj.ID)}, State: string(StateStopped), TimeoutSeconds: 60, IfPresent: true,
			}))
		}
		// Incus starts the machines that autostart when it starts, so it
		// stops, and doesn't start with the server, while the module is off.
		// It is installed with the first machine, so its units may not be
		// there.
		plan.Steps = append(plan.Steps, agent.DisableUnits.Titled("Stop Incus, and keep it and the machines that autostart from starting with the server", agent.UnitsInput{Names: incusUnits, IfPresent: true, Now: true}))
	case req.To.IsOn():
		plan.Steps = append(plan.Steps, agent.EnableUnits.Titled("Start Incus, and with the server again, and the machines that autostart", agent.UnitsInput{Names: incusUnits, IfPresent: true, Now: true}))
		for _, obj := range machines {
			if obj.Deleted() || obj.Spec.State == StateStopped {
				continue
			}
			plan.Steps = append(plan.Steps, agent.SetInstanceState.Titled("Start "+obj.Spec.Name, agent.InstanceStateInput{
				InstanceName: agent.InstanceName{Name: instanceName(obj.Scope, obj.Spec.Name), Owner: string(obj.ID)}, State: string(obj.Spec.State), IfPresent: true,
			}))
		}
	}
	return plan, nil
}

var _ modules.ServerRemovalPlanner = (*Module)(nil)

// PlanServerRemoval implements modules.ServerRemovalPlanner: on another
// server of a cluster that machines ran on, removing the module takes
// away the default storage pool, and without its data the module's
// directory with the machines' disks, as it does on the panel's own.
func (m *Module) PlanServerRemoval(ctx context.Context, req modules.TransitionRequest) (reconcile.Plan, error) {
	return m.PlanTransition(ctx, req)
}

// incusUnits are Incus's units that start it at boot: its socket and
// daemon, and incus-startup, which starts the daemon as the server boots
// when an instance autostarts.
var incusUnits = []string{"incus.socket", "incus.service", "incus-startup.service"}

// startUnits are those of them that start the daemon, which can't be
// enabled itself.
var startUnits = []string{"incus.socket", "incus-startup.service"}

// listMachines lists the machines, on one server when server isn't nil.
func listMachines(ctx context.Context, rd store.Reader, server *store.ID) ([]*store.Object[MachineSpec, MachineStatus], error) {
	var out []*store.Object[MachineSpec, MachineStatus]
	q := store.Query{Server: server, Limit: store.MaxLimit}
	for {
		page, next, err := Machine.List(ctx, rd, q)
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if next == "" {
			return out, nil
		}
		q.Cursor = next
	}
}
