package shares

import (
	"context"
	_ "embed"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed manifest.yaml
var manifest []byte

// Module is the shares module.
type Module struct {
	modules.Base

	mu sync.Mutex
	// svc are the panel's services, which the module gets when its hooks,
	// capabilities or API are set up and when it starts; reconcilers and
	// the housekeeping reach the panel through them.
	svc *modules.Services
	// stop ends the housekeeping that takes scheduled snapshots and empties
	// recycle bins, the watcher of WebDAV sign-ins and the following of
	// suspensions, and done closes once they have.
	stop context.CancelFunc
	done chan struct{}
	// signIns locks share users out of WebDAV after too many wrong
	// passwords.
	signIns *signInWatch
	// unannounced are the announcers that couldn't be set up when they
	// were last tried, by who they announce the server to.
	unannounced map[string]failedAnnouncer
}

// New returns the module.
func New() *Module {
	m := &Module{Base: modules.NewBase(manifest), unannounced: map[string]failedAnnouncer{}}
	m.signIns = newSignInWatch(m)
	return m
}

func init() {
	modules.Register(New())
}

// use keeps the panel's services. The API document is exported with
// services that hold nothing, which the module leaves alone; a panel made
// later, as tests make several, takes over from the one before.
func (m *Module) use(svc *modules.Services) {
	if svc == nil || svc.Store == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.svc = svc
}

// services returns the panel's services, or nil before the module was
// given them.
func (m *Module) services() *modules.Services {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.svc
}

// storage is the storage module's volumes, or nil while nothing provides
// them.
func (m *Module) storage() (capabilities.StorageAllocation, error) {
	svc := m.services()
	if svc == nil || svc.Capabilities == nil {
		return nil, nil
	}
	return capabilities.Storage.Get(svc.Capabilities)
}

// Kinds implements modules.KindProvider.
func (m *Module) Kinds() []store.Kind { return []store.Kind{Share, User, Group} }

// Reconcilers implements modules.ReconcilerProvider.
func (m *Module) Reconcilers() []reconcile.Reconciler {
	shares := &shareReconciler{m: m}
	return []reconcile.Reconciler{
		mergingShares{Reconciler: reconcile.Typed(Share, shares), r: shares},
		reconcile.Typed(User, &userReconciler{m: m}),
		reconcile.Typed(Group, &groupReconciler{m: m}),
	}
}

// Capabilities implements modules.CapabilityProvider: monitoring targets
// for the services shares run, and the portable account archive's share
// users and shares.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.use(svc)
	return []capabilities.Provision{
		capabilities.Monitoring.Provide(&monitoring{m: m}),
		capabilities.Archive.Provide(&archive{m: m}),
	}
}

// Start implements modules.Starter: it starts the housekeeping that takes
// shares' scheduled snapshots, prunes them, and empties recycle bins of
// what they kept long enough, the watcher that locks share users out of
// WebDAV after too many wrong passwords, and the following of the hosting
// module's suspensions.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.use(svc)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stop != nil {
		return nil
	}
	work, cancel := context.WithCancel(context.WithoutCancel(ctx))
	m.stop, m.done = cancel, make(chan struct{})
	suspended := svc.Follow(64, suspensionEvents...)
	follow := func(ctx context.Context) { m.followSuspensions(ctx, svc, suspended) }
	go func(done chan struct{}) {
		defer close(done)
		var wg sync.WaitGroup
		for _, run := range []func(context.Context){m.housekeep, m.signIns.run, follow} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				run(work)
			}()
		}
		wg.Wait()
	}(m.done)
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
