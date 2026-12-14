package databases

import (
	"context"
	_ "embed"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed manifest.yaml
var manifest []byte

// PermAdminer lets someone open a database in Adminer, signed in as one of
// its users.
var PermAdminer = auth.RegisterPermission("databases.database.adminer",
	"Open databases in Adminer, signed in as one of their users.", store.ScopeServer, store.ScopeAccount)

// Module is the databases module.
type Module struct {
	modules.Base

	mu sync.Mutex
	// svc are the panel's services, which the module gets when its hooks,
	// capabilities or API are set up and when it starts; reconcilers and
	// background work reach the panel through them.
	svc *modules.Services
	// watch stops the background work that measures databases and reads
	// slow queries.
	watch context.CancelFunc
	done  chan struct{}
	// gen guards the list of the passwords the module made.
	gen sync.Mutex
}

// New returns the module.
func New() *Module { return &Module{Base: modules.NewBase(manifest)} }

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

// Kinds implements modules.KindProvider.
func (m *Module) Kinds() []store.Kind { return kinds }

// Reconcilers implements modules.ReconcilerProvider.
func (m *Module) Reconcilers() []reconcile.Reconciler {
	servers, databases := &serverReconciler{m: m}, &databaseReconciler{m: m}
	return []reconcile.Reconciler{
		merged(reconcile.Typed(Server, servers), servers),
		merged(reconcile.Typed(Database, databases), databases),
		reconcile.Typed(User, &userReconciler{m: m}),
		reconcile.Typed(Adminer, &adminerReconciler{m: m}),
	}
}

// Capabilities implements modules.CapabilityProvider: database
// provisioning for sites and apps, monitoring targets, usage for plans and
// the portable account archive.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.use(svc)
	return []capabilities.Provision{
		capabilities.Databases.Provide(&provisioning{m: m}),
		capabilities.Monitoring.Provide(&monitoring{m: m}),
		capabilities.Usage.Provide(&usage{m: m}),
		capabilities.Archive.Provide(&archive{m: m}),
	}
}

// Start implements modules.Starter: it starts the background work that
// measures databases and reads slow queries.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.use(svc)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.watch != nil {
		return nil
	}
	watchCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	m.watch, m.done = cancel, make(chan struct{})
	go func(done chan struct{}) {
		defer close(done)
		m.observe(watchCtx)
	}(m.done)
	return nil
}

// Stop implements modules.Stopper.
func (m *Module) Stop(ctx context.Context) error {
	m.mu.Lock()
	cancel, done := m.watch, m.done
	m.watch, m.done = nil, nil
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
