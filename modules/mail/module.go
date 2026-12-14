package mail

import (
	"context"
	"embed"
	_ "embed"
	"io/fs"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

//go:embed manifest.yaml
var manifest []byte

//go:embed migrations/*.sql
var migrations embed.FS

// Module is the mail module.
type Module struct {
	modules.Base

	mu  sync.Mutex
	svc *modules.Services
	// facts is what the agent last said of the server, for hooks, which
	// plan without a reconcile's facts.
	facts *system.MachineFacts
	keys  *keyCache
	// reports keeps DMARC and TLS reports: in the panel's database, or in
	// memory where the store has none, as in tests.
	reports ReportStore
	// watch is what the last check of the queue and the quarantine found.
	watch watchState
	// handled says the job queue has the module's handlers.
	handled bool
	stop    context.CancelFunc
	done    chan struct{}
	// serverMu keeps two first domains from both adding the server's
	// settings.
	serverMu sync.Mutex
}

// New returns the mail module.
func New() *Module {
	return &Module{Base: modules.NewBase(manifest), keys: newKeyCache()}
}

func init() {
	modules.Register(New())
}

// bind keeps the services the panel gave the module, the first time it
// gives them.
func (m *Module) bind(svc *modules.Services) {
	if svc == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.svc == nil {
		m.svc = svc
	}
}

// services returns the panel's services, or nil before the panel gave
// them.
func (m *Module) services() *modules.Services {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.svc
}

// Kinds implements modules.KindProvider.
func (m *Module) Kinds() []store.Kind { return kinds }

// Reconcilers implements modules.ReconcilerProvider.
func (m *Module) Reconcilers() []reconcile.Reconciler {
	imports := &importReconciler{m: m}
	return []reconcile.Reconciler{
		reconcile.Typed(Server, &serverReconciler{m: m}),
		reconcile.Typed(Domain, &domainReconciler{m: m}),
		reconcile.Typed(Mailbox, &mailboxReconciler{m: m}),
		reconcile.Typed(Alias, &aliasReconciler{m: m}),
		reconcile.Typed(Autoresponder, &autoresponderReconciler{m: m}),
		reconcile.Typed(Filter, &filterReconciler{m: m}),
		reconcile.Typed(AppPassword, &appPasswordReconciler{m: m}),
		mergingImports{Reconciler: reconcile.Typed(Import, imports), r: imports},
		reconcile.Typed(Webmail, &webmailReconciler{m: m}),
	}
}

// Migrations implements modules.MigrationProvider: the tables reports are
// kept in.
func (m *Module) Migrations() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// Start implements modules.Starter: it makes the module's own secrets the
// first time, and starts collecting reports and watching the queue.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.bind(svc)
	if err := m.ensureSecrets(ctx); err != nil {
		return err
	}
	m.registerJobs(svc.Jobs)
	m.mu.Lock()
	if m.reports == nil {
		m.reports = newReportStore(svc.Store)
	}
	if m.stop == nil {
		bg, cancel := context.WithCancel(context.WithoutCancel(ctx))
		m.stop, m.done = cancel, make(chan struct{})
		go m.background(bg, m.done, subscribeAddresses(svc))
	}
	m.mu.Unlock()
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
	case <-ctx.Done():
	}
	return nil
}

// reportStore returns where reports are kept.
func (m *Module) reportStore() ReportStore {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.reports == nil && m.svc != nil {
		m.reports = newReportStore(m.svc.Store)
	}
	return m.reports
}
