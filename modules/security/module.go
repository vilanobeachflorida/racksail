package security

import (
	"context"
	_ "embed"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed manifest.yaml
var manifest []byte

// Module is the security scanning module.
type Module struct {
	modules.Base

	mu sync.Mutex
	// svc are the panel's services, which the module gets when its hooks,
	// capabilities or API are set up and when it starts.
	svc *modules.Services
	// rec keeps findings, quarantined files, runs and baselines, in the
	// database of the store svc has.
	rec    records
	recFor store.Store
	queue  jobs.Queue
	// running are the scans and checks running now, so one never runs
	// twice at once.
	running map[string]bool
	// lastScan is when ClamAV's scanner last scanned, or may have been
	// started, so it stops once it has been idle a while. Scans hold
	// clamLock shared while they use the scanner, which a long scan can do
	// for longer than that, and stopping it takes the lock alone, as does
	// restarting it to read new settings.
	lastScan time.Time
	clamLock sync.RWMutex
	// clamInfo is what was last learned of ClamAV, at clamAt.
	clamInfo *ClamInfo
	clamAt   time.Time
	// prunedAt is when old records were last deleted.
	prunedAt time.Time
	// checking are the checks of new live files started lately, by
	// checkKey, so a release reached by several hooks, or seen going live
	// by the module itself as well, is checked once.
	checking map[string]time.Time
	// planned are the resources whose releases' checks were planned
	// lately, by the server each runs on, and staged the releases those
	// checks read before they went live, by checkKey.
	planned map[store.ID]plannedCheck
	staged  map[string]time.Time
	// sweep holds the servers what checks refused was taken from since the
	// module started, until it was taken from every server of the cluster,
	// when it is nil again: records a check left before the panel stopped,
	// or while a server couldn't be reached, are taken from there.
	sweep map[store.ID]bool
	// collecting is held while what checks refused is taken, so a record
	// taken by one collection is recorded and said once it returns, and no
	// other takes it meanwhile.
	collecting sync.Mutex
	stop       context.CancelFunc
	done       chan struct{}
	// now is the module's clock, which tests set.
	now func() time.Time
	// counts are the module's own metrics.
	counts counters
}

// New returns the module.
func New() *Module {
	return &Module{Base: modules.NewBase(manifest), running: map[string]bool{}, now: time.Now}
}

func init() {
	modules.Register(New())
}

// use keeps the panel's services. The API document is exported with
// services that hold nothing, which the module leaves alone.
func (m *Module) use(svc *modules.Services) {
	if svc == nil || svc.Store == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.svc = svc
	if m.running == nil {
		m.running = map[string]bool{}
	}
}

func (m *Module) services() *modules.Services {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.svc
}

func (m *Module) clock() time.Time {
	m.mu.Lock()
	now := m.now
	m.mu.Unlock()
	if now == nil {
		return time.Now().UTC()
	}
	return now().UTC()
}

func (m *Module) log() *slog.Logger {
	if svc := m.services(); svc != nil && svc.Log != nil {
		return svc.Log.With("module", "security")
	}
	return slog.Default().With("module", "security")
}

// records returns where the module keeps its rows: the panel database
// when the store is kept there, memory otherwise.
func (m *Module) records() records {
	m.mu.Lock()
	defer m.mu.Unlock()
	var st store.Store
	if m.svc != nil {
		st = m.svc.Store
	}
	if m.rec != nil && m.recFor == st {
		return m.rec
	}
	if sq, ok := st.(*store.SQLite); ok {
		m.rec = &sqlRecords{db: sq.DB()}
	} else {
		m.rec = newMemoryRecords()
	}
	m.recFor = st
	return m.rec
}

// Kinds implements modules.KindProvider.
func (m *Module) Kinds() []store.Kind { return kinds }

// Reconcilers implements modules.ReconcilerProvider.
func (m *Module) Reconcilers() []reconcile.Reconciler {
	scan, integrity := &scanReconciler{m: m}, &integrityReconciler{m: m}
	return []reconcile.Reconciler{
		merging{Reconciler: reconcile.Typed(Scan, scan), r: scan},
		merging{Reconciler: reconcile.Typed(Integrity, integrity), r: integrity},
	}
}

// Capabilities implements modules.CapabilityProvider: what monitoring
// watches of the module, and the checks of the releases web hosting's
// plans build.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.use(svc)
	return []capabilities.Provision{
		capabilities.Monitoring.Provide(&monitor{m: m}),
		capabilities.ReleaseChecks.Provide(releaseChecks{m: m}),
	}
}

// caps returns the registry of what other modules provide.
func (m *Module) caps() *capabilities.Registry {
	if svc := m.services(); svc != nil {
		return svc.Capabilities
	}
	return nil
}

// Start implements modules.Starter: it handles the module's jobs, follows
// uploads, and starts the scheduler, which runs scans and checks when
// they are due, deletes expired quarantined files and stops ClamAV's
// scanner once it is idle.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.use(svc)
	if err := m.handleJobs(svc); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stop != nil || svc.Agent == nil {
		return nil
	}
	loop, cancel := context.WithCancel(context.WithoutCancel(ctx))
	m.stop, m.done = cancel, make(chan struct{})
	m.sweep = map[store.ID]bool{}
	// A scanner left running when the panel last stopped is stopped once
	// it has been idle a while, as if it had just scanned.
	if m.lastScan.IsZero() {
		m.lastScan = m.now()
	}
	// New files and plans that failed are followed before Start returns:
	// once the module is on, none goes by unseen.
	feed, failed := followFiles(ctx, svc), svc.Follow(64, failedEvents...)
	go func(done chan struct{}) {
		defer close(done)
		m.schedule(loop, feed, failed)
	}(m.done)
	return nil
}

// Stop implements modules.Stopper: the scheduler stops, and the module's jobs
// end when it is turned off; what they found so far stays. When the panel
// stops, its next start goes on with them.
func (m *Module) Stop(ctx context.Context) error {
	m.mu.Lock()
	cancel, done, svc := m.stop, m.done, m.svc
	m.stop, m.done = nil, nil
	m.mu.Unlock()
	if cancel != nil {
		cancel()
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	if svc == nil || svc.Jobs == nil || svc.Modules != nil && svc.Modules.Enabled("security") {
		return nil
	}
	for _, typ := range []string{jobScan, jobIntegrity} {
		for _, state := range []jobs.State{jobs.StateRunning, jobs.StateQueued} {
			list, _, err := svc.Jobs.List(ctx, jobs.Filter{Type: typ, State: state, Limit: 100})
			if err != nil {
				continue
			}
			for _, j := range list {
				_, _ = svc.Jobs.Cancel(ctx, j.ID)
			}
		}
	}
	return nil
}

// settings are the module's settings, as its manifest's schema describes
// them.
type settings struct {
	MaxFileMB       int  `json:"maxFileMB"`
	SignatureChecks int  `json:"signatureChecks"`
	QuarantineDays  int  `json:"quarantineDays"`
	BlockDeploys    bool `json:"blockDeploys"`
}

func defaultSettings() settings {
	return settings{MaxFileMB: 100, SignatureChecks: 12, QuarantineDays: 90, BlockDeploys: true}
}

// settingsFrom reads the module's settings from its core.module
// resource, as rd has it, with their defaults.
func settingsFrom(ctx context.Context, rd store.Reader) settings {
	s := defaultSettings()
	if rd == nil {
		return s
	}
	objs, _, err := modules.Kind.List(ctx, rd, store.Query{Index: map[string]string{"module": "security"}, Limit: 1})
	if err != nil || len(objs) == 0 {
		return s
	}
	if raw, err := json.Marshal(objs[0].Spec.Settings); err == nil {
		_ = json.Unmarshal(raw, &s)
	}
	s.MaxFileMB = min(max(s.MaxFileMB, minClamFileMB), maxClamFileMB)
	s.SignatureChecks = min(max(s.SignatureChecks, minSignatureChecks), maxSignatureChecks)
	s.QuarantineDays = min(max(s.QuarantineDays, 1), 3650)
	return s
}

// settingsOf reads the module's settings from the store.
func (m *Module) settingsOf(ctx context.Context) settings {
	svc := m.services()
	if svc == nil {
		return defaultSettings()
	}
	return settingsFrom(ctx, svc.Store)
}
