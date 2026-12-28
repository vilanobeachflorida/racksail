package backups

import (
	"context"
	_ "embed"
	"encoding/json"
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

// Module is the backups module.
type Module struct {
	modules.Base

	mu sync.Mutex
	// svc are the panel's services, which the module gets when its hooks,
	// capabilities or API are set up and when it starts.
	svc *modules.Services
	// rec keeps runs, restore points and tests, in the database of the
	// store svc has.
	rec    records
	recFor store.Store
	// queue is the job queue the module's jobs are handled on.
	queue jobs.Queue
	// ceremonies are keys shown once, waiting to be typed back.
	ceremonies *ceremonies
	// inUse is what the work that goes on now keeps, and the slots it holds,
	// which the module's concurrency limits.
	inUse inUse
	// starting is held while a restore is given its job, for it to get one.
	starting sync.Mutex
	// following stops following the change sets applied, which start the
	// jobs of imports applied from their previews.
	following func()
	// loop stops the scheduler, and lastTick is when it last looked at
	// what is due.
	stop     context.CancelFunc
	done     chan struct{}
	lastTick time.Time
	// started is when the module was started last, and poolsWithin how long
	// after that storage pools that aren't mounted are waited for.
	started     time.Time
	poolsWithin time.Duration
	// lastMoment is how long a job that failed waits to hear that the panel
	// stops.
	lastMoment time.Duration
	// marker is what a server's restore left for its panel to finish, once
	// markerKnown says that it was looked for, and waited are the resources
	// that waited for the server's data the last time that was looked after.
	marker      *ServerRestoreMarker
	markerKnown bool
	waited      map[store.ID]bool
	// now is the module's clock, which tests set.
	now func() time.Time
	// panelState makes a copy of the panel's state for a backup of the
	// server; nil when the panel's state isn't the module's to copy, as in
	// tests that leave it out.
	panelState panelStater
}

// New returns the module.
func New() *Module {
	return &Module{Base: modules.NewBase(manifest), ceremonies: newCeremonies(), now: time.Now, poolsWithin: poolsWithin, lastMoment: lastMoment}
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
	if m.svc != svc {
		m.marker, m.markerKnown, m.waited = nil, false, nil
	}
	m.svc = svc
	if m.ceremonies == nil {
		m.ceremonies = newCeremonies()
	}
	if m.now == nil {
		m.now = time.Now
	}
}

// services returns the panel's services, or nil before the module was
// given them.
func (m *Module) services() *modules.Services {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.svc
}

// clock is the module's time.
func (m *Module) clock() time.Time {
	m.mu.Lock()
	now := m.now
	m.mu.Unlock()
	if now == nil {
		return time.Now().UTC()
	}
	return now().UTC()
}

// records returns where the module keeps its runs, points and tests: the
// panel database when the store is kept there, memory otherwise.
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
		m.rec = newSQLRecords(sq.DB())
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
	return []reconcile.Reconciler{
		reconcile.Typed(Destination, &destinationReconciler{m: m}),
		reconcile.Typed(Policy, &policyReconciler{m: m}),
		reconcile.Typed(Schedule, &scheduleReconciler{m: m}),
		reconcile.Typed(Key, &keyReconciler{m: m}),
		reconcile.Typed(Restore, &restoreReconciler{m: m}),
		reconcile.Typed(Archive, &archiveReconciler{m: m}),
		reconcile.Typed(Replication, &replicationReconciler{m: m}),
	}
}

// Capabilities implements modules.CapabilityProvider: snapshots taken on
// request before something risky, what waits for a restore of its data,
// encrypted copies of the panel's settings, and what monitoring watches of
// backups.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.use(svc)
	return []capabilities.Provision{
		capabilities.Snapshots.Provide(&snapshotRequests{m: m}),
		capabilities.Restores.Provide(restores{m: m}),
		capabilities.PanelCopies.Provide(panelCopies{m: m}),
		capabilities.Monitoring.Provide(&monitor{m: m}),
	}
}

// Start implements modules.Starter: it handles the module's jobs on the
// panel's queue, follows the change sets applied for the imports they
// make, puts back the data of a server that was restored, and starts the
// scheduler, which starts backups, snapshots, checks, restore tests and
// copies when they are due.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.use(svc)
	if err := m.handleJobs(svc); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.started = time.Now()
	if m.following == nil && svc.Events != nil {
		m.following = m.followImports(svc.Events)
	}
	if m.stop != nil || svc.Agent == nil {
		return nil
	}
	loop, cancel := context.WithCancel(context.WithoutCancel(ctx))
	m.stop, m.done = cancel, make(chan struct{})
	go func(done chan struct{}) {
		defer close(done)
		var both sync.WaitGroup
		both.Go(func() { m.comeBack(loop) })
		both.Go(func() {
			m.restoreFromInstaller(loop, svc)
			m.schedule(loop)
		})
		both.Wait()
	}(m.done)
	return nil
}

// Stop implements modules.Stopper: the scheduler stops, and the module's jobs
// end when it is turned off. Their data stays. When the panel stops, its next
// start goes on with them.
func (m *Module) Stop(ctx context.Context) error {
	m.mu.Lock()
	cancel, done, svc, following := m.stop, m.done, m.svc, m.following
	m.stop, m.done, m.following = nil, nil, nil
	m.mu.Unlock()
	if following != nil {
		following()
	}
	if cancel != nil {
		cancel()
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	if svc == nil || svc.Jobs == nil || svc.Modules != nil && svc.Modules.Enabled("backups") {
		return nil
	}
	for _, typ := range jobTypes {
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
	Concurrency      int  `json:"concurrency"`
	WindowStart      int  `json:"windowStart"`
	WindowHours      int  `json:"windowHours"`
	PruneDays        int  `json:"pruneDays"`
	RestoreTests     bool `json:"restoreTests"`
	TestSampleMB     int  `json:"testSampleMB"`
	SnapshotKeepDays int  `json:"snapshotKeepDays"`
	ArchiveKeepDays  int  `json:"archiveKeepDays"`
	RotateKeyDays    int  `json:"rotateKeyDays"`
}

func defaultSettings() settings {
	return settings{Concurrency: 1, WindowStart: 1, WindowHours: 5, PruneDays: 7, RestoreTests: true, TestSampleMB: 256,
		SnapshotKeepDays: 7, ArchiveKeepDays: 7, RotateKeyDays: 365}
}

// settingsOf reads the module's settings, with their defaults.
func (m *Module) settingsOf(ctx context.Context) settings {
	s := defaultSettings()
	svc := m.services()
	if svc == nil || svc.Modules == nil || svc.Store == nil {
		return s
	}
	id, ok := svc.Modules.Resource("backups")
	if !ok {
		return s
	}
	mod, err := modules.Kind.Get(ctx, svc.Store, id)
	if err != nil {
		return s
	}
	raw, err := json.Marshal(mod.Spec.Settings)
	if err == nil {
		_ = json.Unmarshal(raw, &s)
	}
	s.Concurrency = min(max(s.Concurrency, 1), 4)
	s.WindowStart = min(max(s.WindowStart, 0), 23)
	s.WindowHours = min(max(s.WindowHours, 1), 24)
	s.PruneDays = min(max(s.PruneDays, 1), 90)
	s.TestSampleMB = min(max(s.TestSampleMB, 16), 10240)
	s.SnapshotKeepDays = min(max(s.SnapshotKeepDays, 1), 365)
	s.ArchiveKeepDays = min(max(s.ArchiveKeepDays, 1), 90)
	s.RotateKeyDays = min(max(s.RotateKeyDays, 0), 3650)
	return s
}
