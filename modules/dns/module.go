package dns

import (
	"context"
	_ "embed"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed manifest.yaml
var manifest []byte

// Module is the DNS module.
type Module struct {
	modules.Base

	mu  sync.RWMutex
	svc *modules.Services
	// net asks name servers on the network; tests give it a fake.
	net Resolver
	// stop ends what Start started.
	stop func()
	// ledger knows which records the zone files published hold.
	ledger ledger
	// writing is held by whatever writes Knot DNS's configuration or a
	// zone's file, from its last plan until it is done.
	writing sync.Mutex
	// waits are the servers where zones may wait to be published again.
	waits waitingOn
	// historyScan replaces changesScan, for tests.
	historyScan int
}

// New returns the DNS module. The binary registers one; tests make their
// own.
func New() *Module {
	return &Module{Base: modules.NewBase(manifest)}
}

func init() {
	modules.Register(New())
}

// UseResolver makes the module ask resolver instead of the network, for
// tests and development servers without one.
func (m *Module) UseResolver(r Resolver) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.net = r
}

func (m *Module) resolver() Resolver {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.net != nil {
		return m.net
	}
	return netResolver{}
}

// bind keeps the panel's services, which the module's reconcilers,
// capabilities and hooks work with. The empty services the API document is
// exported with are left alone.
func (m *Module) bind(svc *modules.Services) {
	if svc == nil || svc.Store == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.svc = svc
}

func (m *Module) services() *modules.Services {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.svc
}

func (m *Module) store() store.Store {
	if svc := m.services(); svc != nil {
		return svc.Store
	}
	return nil
}

func (m *Module) capabilities() *capabilities.Registry {
	if svc := m.services(); svc != nil {
		return svc.Capabilities
	}
	return nil
}

func (m *Module) hooks() *hooks.Runner {
	if svc := m.services(); svc != nil && svc.Hooks != nil && svc.Hooks.Registry != nil {
		return svc.Hooks
	}
	return nil
}

// enqueue asks for a resource to be reconciled again.
func (m *Module) enqueue(id store.ID, reason string) {
	if svc := m.services(); svc != nil && svc.Modules != nil {
		svc.Modules.Enqueue(id, reason)
	}
}

// publish sends one of the module's events about a resource.
func (m *Module) publish(ctx context.Context, meta store.Meta, t events.Type, severity events.Severity, message string, data any) {
	m.emit(ctx, events.Event{Type: t.Name, Severity: severity, Subject: meta.ID, Kind: meta.Kind, Scope: meta.Scope, Message: message}, data)
}

// emit sends an event with its data.
func (m *Module) emit(ctx context.Context, ev events.Event, data any) {
	svc := m.services()
	if svc == nil || svc.Events == nil {
		return
	}
	if data != nil {
		if raw, err := marshal(data); err == nil {
			ev.Data = raw
		}
	}
	if err := svc.Events.Publish(context.WithoutCancel(ctx), ev); err != nil && svc.Log != nil {
		svc.Log.Warn("publishing a DNS event", "type", ev.Type, "error", err)
	}
}

// Kinds implements modules.KindProvider.
func (m *Module) Kinds() []store.Kind { return kinds }

// Reconcilers implements modules.ReconcilerProvider.
func (m *Module) Reconcilers() []reconcile.Reconciler {
	return []reconcile.Reconciler{
		zoneReconciler{m}, recordReconciler{m}, nameserversReconciler{m},
		secondaryReconciler{m}, connectionReconciler{m}, settingsReconciler{m},
	}
}

// Capabilities implements modules.CapabilityProvider: the records other
// modules keep in the zones here, what monitoring watches, and the zones'
// part of the portable account archive.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.bind(svc)
	return []capabilities.Provision{
		capabilities.DNS.Provide(&records{m: m}),
		capabilities.Monitoring.Provide(&monitor{m: m}),
		capabilities.Archive.Provide(&archive{m: m}),
	}
}

// Start implements modules.Starter: the edge gets its DNS-01 challenge
// records published through the zones here, ALIAS records are looked up
// again as their targets' addresses change, and zones that wait to be
// published again always have one of them on its way.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.bind(svc)
	removeChallenger := edge.DefaultAnswers.SetDNSChallenger(&challenger{m: m})
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	var running sync.WaitGroup
	for _, loop := range []func(context.Context){m.refreshAliases, m.carryWaiting} {
		running.Go(func() { loop(runCtx) })
	}
	m.mu.Lock()
	m.stop = func() {
		removeChallenger()
		cancel()
		running.Wait()
	}
	m.mu.Unlock()
	return nil
}

// Stop implements modules.Stopper.
func (m *Module) Stop(ctx context.Context) error {
	m.mu.Lock()
	stop := m.stop
	m.stop = nil
	m.mu.Unlock()
	if stop != nil {
		stop()
	}
	return nil
}
