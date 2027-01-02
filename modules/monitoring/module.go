package monitoring

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed manifest.yaml
var manifest []byte

//go:embed migrations/*.sql
var migrations embed.FS

// Module is the monitoring and analytics module.
type Module struct {
	modules.Base

	mu  sync.Mutex
	svc *modules.Services
	// stop ends the background work Start began, and done says it ended.
	stop context.CancelFunc
	done chan struct{}

	// dir holds the module's database and files when the panel keeps
	// neither, as in tests; empty means a temporary directory then.
	dir string
	// background is false in tests that drive the module's work
	// themselves.
	background bool
	// clock is the time; time.Now unless a test sets it.
	clock func() time.Time

	dataMu sync.Mutex
	data   *dataStore
	// archived is the state of the access log archive.
	archived archiveState

	col      *collector
	checks   *checker
	alerts   *alerter
	warnings *warner
	ingest   *ingester
	security *securityWatch
	exporter *exporter
	geo      atomic.Pointer[geoDB]
	// geoBusy says the country data is being downloaded.
	geoBusy atomic.Bool
	// side is the background work the minute's work starts, such as that
	// download, which stopping the module waits for too.
	side sync.WaitGroup
	// client makes the module's own requests to the world: osv.dev and
	// the OpenTelemetry collector.
	client *http.Client
	// net is what checks reach what they check through; the panel's own
	// network when nil.
	net Network
	// osvURL is osv.dev's API, which tests point at a server of their own.
	osvURL string

	// pulse tells live streams that something new was recorded.
	pulse *pulse

	// gone are sites deleted whose analytics are still to be deleted;
	// goneSignal says there are some.
	goneMu     sync.Mutex
	gone       map[store.ID]bool
	goneSignal chan struct{}
}

// New returns the monitoring module.
func New() *Module {
	m := &Module{Base: modules.NewBase(manifest), background: true, osvURL: defaultOSV, pulse: newPulse(), goneSignal: make(chan struct{}, 1)}
	m.col = newCollector(m)
	m.checks = newChecker(m)
	m.alerts = newAlerter(m)
	m.warnings = newWarner(m)
	m.ingest = newIngester(m)
	m.security = newSecurityWatch(m)
	m.exporter = newExporter(m)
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
	_ modules.MigrationProvider  = (*Module)(nil)
	_ modules.BackupProvider     = (*Module)(nil)
	_ modules.HealthProvider     = (*Module)(nil)
	_ modules.HintProvider       = (*Module)(nil)
	_ modules.InboxProvider      = (*Module)(nil)
	_ modules.Starter            = (*Module)(nil)
	_ modules.Stopper            = (*Module)(nil)
)

// systemActor is who the module acts as when it changes something on its
// own.
var systemActor = auth.System("monitoring")

// Permissions the module checks itself.
var (
	// PermServerRead covers the server's own metrics, services, logs and
	// security.
	PermServerRead = auth.RegisterPermission("monitoring.server.read",
		"See the server's own metrics, services, logs, security events, pending security updates and the vulnerabilities known in its runtimes.",
		store.ScopeServer)
	// PermMetricsRead covers the Prometheus endpoint.
	PermMetricsRead = auth.RegisterPermission("monitoring.metrics.read",
		"Read every metric in the Prometheus format, as a Prometheus server scraping the panel does.", store.ScopeServer)
)

// Kinds implements modules.KindProvider.
func (m *Module) Kinds() []store.Kind { return allKinds }

// Reconcilers implements modules.ReconcilerProvider.
func (m *Module) Reconcilers() []reconcile.Reconciler {
	return []reconcile.Reconciler{
		reconcile.Typed(Settings, &settingsReconciler{m: m}),
		reconcile.Typed(Check, &checkReconciler{m: m}),
		reconcile.Typed(AlertRule, &alertRuleReconciler{m: m}),
		reconcile.Typed(SiteAnalytics, &analyticsReconciler{m: m}),
	}
}

// Migrations implements modules.MigrationProvider: the tables of metrics,
// analytics and what the checks of security found.
func (m *Module) Migrations() fs.FS {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

// RegisterAPI implements modules.APIProvider.
func (m *Module) RegisterAPI(api huma.API, svc *modules.Services) {
	m.bind(svc)
	m.registerAPI(api)
}

// Hooks implements modules.HookProvider.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.bind(svc)
	if err := declareConfigs(svc); err != nil && svc != nil && svc.Log != nil {
		svc.Log.Error("declaring the journal's configuration point", "error", err)
	}
	return m.hooks()
}

// InboxSources implements modules.InboxProvider.
func (m *Module) InboxSources(svc *modules.Services) []inbox.Registration {
	m.bind(svc)
	return m.inboxSources()
}

// Capabilities implements modules.CapabilityProvider: an account's checks,
// alert rules and site analytics travel in its portable archive, the
// analytics with what was counted of each site and its access logs.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.bind(svc)
	return []capabilities.Provision{capabilities.Archive.Provide(accountArchive{m: m})}
}

// bind keeps the services the module's reconcilers, hooks and operations
// use.
func (m *Module) bind(svc *modules.Services) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if svc != nil && svc.Store != nil {
		m.svc = svc
	}
}

// services returns the panel's services, or nil before the module has
// them.
func (m *Module) services() *modules.Services {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.svc
}

var errNoServices = errors.New("monitoring: the module has no services yet")

// now is the time.
func (m *Module) now() time.Time {
	if m.clock != nil {
		return m.clock().UTC()
	}
	return time.Now().UTC()
}

// dataStore holds the module's own tables and files.
type dataStore struct {
	// panel is the panel's store the tables were opened for.
	panel   store.Store
	db      *store.DB
	metrics *metricsDB
	// dir is where the module keeps files, such as the access log archive.
	dir string
	// own says the database is the module's, as when the panel keeps its
	// state in memory, so the module closes it.
	own bool
}

// store returns the module's tables, opening them the first time: the
// panel's database, or one of the module's own when the panel keeps its
// state in memory. They belong to the panel they were opened for, so a
// process that starts a panel again, as tests do, opens them again, and a
// database of the module's own for the panel before is closed.
func (m *Module) store(ctx context.Context) (*dataStore, error) {
	m.dataMu.Lock()
	defer m.dataMu.Unlock()
	svc := m.services()
	if svc == nil {
		return nil, errNoServices
	}
	if m.data != nil {
		if m.data.panel == svc.Store {
			return m.data, nil
		}
		if m.data.own {
			m.data.db.Close()
		}
		m.data = nil
	}
	ds := &dataStore{panel: svc.Store}
	if svc.Config.Paths.State != "" {
		ds.dir = filepath.Join(svc.Config.Paths.State, "monitoring")
	}
	if sq, ok := svc.Store.(*store.SQLite); ok {
		ds.db = sq.DB()
	} else {
		dir := m.dir
		if dir == "" {
			tmp, err := os.MkdirTemp("", "racksail-monitoring-")
			if err != nil {
				return nil, err
			}
			// Opening the tables again, after the module stopped, finds
			// them where they were.
			dir, m.dir = tmp, tmp
		}
		db, err := store.OpenDB(ctx, filepath.Join(dir, "monitoring.db"))
		if err != nil {
			return nil, err
		}
		if err := db.Migrate(ctx, m.Manifest().ID, m.Migrations()); err != nil {
			db.Close()
			return nil, err
		}
		ds.db, ds.own = db, true
		if ds.dir == "" {
			ds.dir = dir
		}
	}
	if ds.dir == "" {
		dir := m.dir
		if dir == "" {
			tmp, err := os.MkdirTemp("", "racksail-monitoring-")
			if err != nil {
				return nil, err
			}
			dir, m.dir = tmp, tmp
		}
		ds.dir = dir
	}
	ds.metrics = newMetricsDB(ds.db)
	m.data = ds
	return ds, nil
}

// Start implements modules.Starter: it starts recording metrics, running
// checks, reading access logs, evaluating alerts and early warnings, and
// the security checks.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.bind(svc)
	if _, err := m.store(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stop != nil || !m.background {
		return nil
	}
	bg, cancel := context.WithCancel(context.WithoutCancel(ctx))
	// The goroutine closes its own channel: a Stop that comes before it
	// runs takes m.done away.
	done := make(chan struct{})
	m.stop, m.done = cancel, done
	go func() {
		defer close(done)
		m.run(bg)
	}()
	return nil
}

// Stop implements modules.Stopper. Nothing the module does reaches the
// world once it returns. Its tables stay open: the screens still read what
// it recorded while it is off.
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

// running reports whether the module's background work runs, which is
// while the module is on.
func (m *Module) running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stop != nil
}

// run is the module's background work while it is on.
func (m *Module) run(ctx context.Context) {
	var wg sync.WaitGroup
	start := func(fn func(context.Context)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn(ctx)
		}()
	}
	stop := m.warnings.followSignIns()
	defer stop()
	start(m.everyMinute)
	start(m.checks.run)
	start(m.security.run)
	start(m.exporter.run)
	start(m.watchStore)
	start(m.releaseGone)
	wg.Wait()
	m.side.Wait()
}

// everyMinute records a minute's metrics, reads the access logs, evaluates
// alerts and, every few minutes, early warnings, at the start of every
// minute. Its first minute, and every hour after until they are made, it
// makes the settings that hold the access log archive's backups.
func (m *Module) everyMinute(ctx context.Context) {
	var kept time.Time
	for {
		now := m.now()
		next := now.Truncate(time.Minute).Add(time.Minute)
		select {
		case <-ctx.Done():
			return
		case <-time.After(next.Sub(now)):
		}
		if now := m.now(); now.Sub(kept) >= time.Hour {
			kept = now
			if err := m.ensureSettings(ctx); err != nil && ctx.Err() == nil {
				m.logWarn("keeping monitoring's settings", err)
			}
		}
		m.minute(ctx)
	}
}

// minute is one minute's work, which tests run themselves.
func (m *Module) minute(ctx context.Context) {
	svc := m.services()
	if svc == nil {
		return
	}
	now := m.now()
	if err := m.col.round(ctx, now); err != nil && ctx.Err() == nil {
		svc.Log.Warn("recording metrics", "error", err)
	}
	if err := m.ingest.round(ctx, now); err != nil && ctx.Err() == nil {
		svc.Log.Warn("reading the access logs", "error", err)
	}
	if err := m.loadImports(ctx); err != nil && ctx.Err() == nil {
		svc.Log.Warn("loading the visitor figures archives brought", "error", err)
	}
	ds, err := m.store(ctx)
	if err == nil {
		if err := ds.metrics.Rollup(ctx, now); err != nil && ctx.Err() == nil {
			svc.Log.Warn("rolling up metrics", "error", err)
		}
	}
	if now.Minute()%5 == 0 {
		if err := m.warnings.round(ctx, now); err != nil && ctx.Err() == nil {
			svc.Log.Warn("looking for early warnings", "error", err)
		}
	}
	if err := m.alerts.round(ctx, now); err != nil && ctx.Err() == nil {
		svc.Log.Warn("evaluating alerts", "error", err)
	}
	m.pulse.beat(now)
	if now.Minute() == 7 {
		if err := m.prune(ctx, now); err != nil && ctx.Err() == nil {
			svc.Log.Warn("dropping old metrics and analytics", "error", err)
		}
		if err := m.release(ctx, nil); err != nil && ctx.Err() == nil {
			svc.Log.Warn("deleting the analytics of sites that are gone", "error", err)
		}
	}
}

// prune drops what the settings no longer keep.
func (m *Module) prune(ctx context.Context, now time.Time) error {
	ds, err := m.store(ctx)
	if err != nil {
		return err
	}
	s := m.settings(ctx)
	return errors.Join(
		ds.metrics.Prune(ctx, now, s.retention()),
		m.pruneAnalytics(ctx, ds, now, s),
		m.pruneFindings(ctx, ds, now),
		m.archive(ds).Prune(now, s.accessDays()),
	)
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
		svc.Log.Warn("publishing a monitoring event", "type", e.Type, "error", err)
	}
}

// eventData encodes an event's data.
func eventData(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}
