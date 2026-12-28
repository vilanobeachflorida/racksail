package network

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed manifest.yaml
var manifest []byte

// Module is the network module.
type Module struct {
	modules.Base

	mu  sync.Mutex
	svc *modules.Services
	// stop ends the background work Start began, and done says it ended.
	stop context.CancelFunc
	done chan struct{}
	// bans keeps track of failed sign-ins and the bans they led to.
	bans *banManager
	// handled says the module's job types are on the queue.
	handled bool
	// endpoints are other API addresses for failover providers, which
	// tests point at servers of their own.
	endpoints map[string]string
	// keeper writes again what checks and outcomes wrote that a reconcile
	// took back.
	keeper statusKeeper
	// fwMu keeps firewall applies from overlapping, and netMu networkd
	// applies.
	fwMu  sync.Mutex
	netMu sync.Mutex
	// removed are the resources removed since what was kept for them was
	// last released, and removedSignal says there are some.
	removedMu     sync.Mutex
	removed       map[store.ID]bool
	removedSignal chan struct{}
}

// New returns the network module.
func New() *Module {
	m := &Module{Base: modules.NewBase(manifest), removedSignal: make(chan struct{}, 1)}
	m.bans = newBanManager(m)
	return m
}

func init() {
	modules.Register(New())
}

var (
	_ modules.KindProvider       = (*Module)(nil)
	_ modules.ReconcilerProvider = (*Module)(nil)
	_ modules.APIProvider        = (*Module)(nil)
	_ modules.HookProvider       = (*Module)(nil)
	_ modules.EventProvider      = (*Module)(nil)
	_ modules.CapabilityProvider = (*Module)(nil)
	_ modules.HealthProvider     = (*Module)(nil)
	_ modules.HintProvider       = (*Module)(nil)
	_ modules.InboxProvider      = (*Module)(nil)
	_ modules.Starter            = (*Module)(nil)
	_ modules.Stopper            = (*Module)(nil)
)

// systemActor is who the module acts as when it changes something on its
// own, such as setting up the firewall the first time.
var systemActor = auth.System("network")

// Kinds implements modules.KindProvider.
func (m *Module) Kinds() []store.Kind { return allKinds }

// Reconcilers implements modules.ReconcilerProvider.
func (m *Module) Reconcilers() []reconcile.Reconciler { return m.reconcilers() }

// RegisterAPI implements modules.APIProvider.
func (m *Module) RegisterAPI(api huma.API, svc *modules.Services) { m.registerAPI(api, svc) }

// Hooks implements modules.HookProvider.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.bind(svc)
	return m.hooks(svc)
}

// Capabilities implements modules.CapabilityProvider.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.bind(svc)
	return []capabilities.Provision{
		capabilities.Addresses.Provide(&addressAllocation{m: m}),
		capabilities.Bridges.Provide(&bridgeAllocation{m: m}),
		capabilities.Firewall.Provide(&firewallOpenings{m: m}),
		capabilities.Monitoring.Provide(&monitoringTargets{m: m}),
		capabilities.Usage.Provide(&usage{m: m}),
	}
}

// InboxSources implements modules.InboxProvider.
func (m *Module) InboxSources(svc *modules.Services) []inbox.Registration {
	m.bind(svc)
	return m.inboxSources(svc)
}

// bind keeps the services the module's reconcilers and hooks use.
func (m *Module) bind(svc *modules.Services) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if svc != nil && svc.Store != nil {
		m.svc = svc
	}
}

// services returns the panel's services, or nil before the module has them.
func (m *Module) services() *modules.Services {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.svc
}

// Start implements modules.Starter: it sets up the firewall and the
// server's settings the first time, records the addresses the server has,
// and starts the brute-force watchers and the daily checks.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.bind(svc)
	if err := m.handleJobs(svc); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stop != nil {
		return nil
	}
	bg, cancel := context.WithCancel(context.WithoutCancel(ctx))
	// The goroutine closes its own channel: a Stop that comes before it
	// runs takes m.done away.
	done := make(chan struct{})
	m.stop, m.done = cancel, done
	ended := svc.Follow(16, "core.network.confirmed", "core.network.rolled_back")
	moved := svc.Follow(64, clusterMoved)
	go func() {
		defer close(done)
		m.run(bg, svc, ended, moved)
	}()
	return nil
}

// Stop implements modules.Stopper.
func (m *Module) Stop(ctx context.Context) error {
	m.mu.Lock()
	stop, done := m.stop, m.done
	m.stop, m.done = nil, nil
	m.mu.Unlock()
	if stop == nil {
		return nil
	}
	stop()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// run is the module's background work while it runs. It goes by how changes
// of the network ended, and by what moved between the cluster's servers.
func (m *Module) run(ctx context.Context, svc *modules.Services, ended, moved *events.Subscription) {
	var wg sync.WaitGroup
	start := func(fn func(context.Context)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn(ctx)
		}()
	}
	start(func(ctx context.Context) { m.setUp(ctx, svc) })
	start(m.watchStore)
	start(m.watchStatus)
	start(func(ctx context.Context) { m.followNetworkChanges(ctx, ended) })
	start(func(ctx context.Context) { m.followMoves(ctx, svc, moved) })
	start(m.bans.run)
	start(m.daily)
	start(m.releaseGone)
	wg.Wait()
}

// setUp makes what the module needs the first time it starts: the
// firewall, the server's network settings and a record of its addresses.
// It tries again until it works, since the first start may come before
// the agent answers.
func (m *Module) setUp(ctx context.Context, svc *modules.Services) {
	wait := time.Second
	for {
		err := m.ensureSetUp(ctx, svc)
		if err == nil || ctx.Err() != nil {
			return
		}
		svc.Log.Warn("setting up the network module", "error", err, "retry", wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, 5*time.Minute)
	}
}

// publish sends one of the module's events.
func (m *Module) publish(ctx context.Context, e events.Event) {
	svc := m.services()
	if svc == nil || svc.Events == nil {
		return
	}
	if e.Scope.Level == "" {
		e.Scope = store.ServerScope()
	}
	if err := svc.Events.Publish(context.WithoutCancel(ctx), e); err != nil && svc.Log != nil {
		svc.Log.Warn("publishing a network event", "type", e.Type, "error", err)
	}
}

// eventData encodes an event's data.
func eventData(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

// singleton returns the ID of a singleton kind's resource, if it exists.
func singleton[S, T any](ctx context.Context, st store.Reader, kind *store.KindOf[S, T]) (*store.Object[S, T], error) {
	page, _, err := kind.List(ctx, st, store.Query{Limit: 1})
	if err != nil || len(page) == 0 {
		return nil, err
	}
	return page[0], nil
}

// refreshFirewall has the firewall reconciled again, as when the modules
// that are active change, so its status says what is open now.
func (m *Module) refreshFirewall(reason string) {
	svc := m.services()
	if svc == nil || svc.Modules == nil {
		return
	}
	fw, err := singleton(context.Background(), svc.Store, Firewall)
	if err != nil || fw == nil {
		return
	}
	svc.Modules.Enqueue(fw.ID, reason)
}

// enqueueNetwork has every resource of the networkd configuration
// reconciled again, as when a change was kept or rolled back, so their
// status says so.
func (m *Module) enqueueNetwork(reason string) {
	svc := m.services()
	if svc == nil || svc.Modules == nil {
		return
	}
	ctx := context.Background()
	for _, kind := range networkKinds {
		q := store.Query{Kind: kind, Limit: store.MaxLimit}
		for {
			page, err := svc.Store.List(ctx, q)
			if err != nil {
				return
			}
			for _, r := range page.Items {
				svc.Modules.Enqueue(r.ID, reason)
			}
			if page.Next == "" {
				break
			}
			q.Cursor = page.Next
		}
	}
}

// updateStatus changes a resource's status in one write, from what the
// store holds.
func (m *Module) updateStatus(ctx context.Context, id store.ID, change func(json.RawMessage) (any, error)) error {
	svc := m.services()
	if svc == nil {
		return errNoServices
	}
	return svc.Store.Write(ctx, store.WriteMeta{Actor: "system:network"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, id)
		if err != nil {
			return err
		}
		st, err := change(r.Status)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(st)
		if err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, id, raw)
	})
}

// setSettingsStatus changes the network settings' status, keeping the
// change under key so a reconcile that read the status before it doesn't
// take it back.
func (m *Module) setSettingsStatus(ctx context.Context, key string, change func(st *SettingsStatus)) error {
	svc := m.services()
	if svc == nil {
		return errNoServices
	}
	s, err := singleton(ctx, svc.Store, Settings)
	if err != nil {
		return err
	}
	if s == nil {
		return errors.New("network: the network settings don't exist yet")
	}
	return m.keepStatus(ctx, s.ID, key, func(raw json.RawMessage) (any, error) {
		var st SettingsStatus
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &st); err != nil {
				return nil, err
			}
		}
		change(&st)
		return st, nil
	})
}

// secretsReader resolves the secret references of failover providers.
func (m *Module) secretsReader() secrets.Reader {
	svc := m.services()
	if svc == nil || svc.Secrets == nil {
		return nil
	}
	return svc.Secrets
}
