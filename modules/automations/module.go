package automations

import (
	"context"
	_ "embed"
	"encoding/json"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed manifest.yaml
var manifest []byte

// ID is the module's ID.
const ID = "automations"

// Module is the automations module.
type Module struct {
	modules.Base

	mu sync.Mutex
	// svc are the panel's services, which the module gets when its
	// capabilities or API are set up and when it starts.
	svc *modules.Services
	// rec keeps runs and marks, in the database of the store svc has.
	rec    records
	recFor store.Store
	// work lets one pass of the engine run at a time.
	work sync.Mutex
	// stop ends the loop, and wake asks it to look at runs now.
	stop     context.CancelFunc
	done     chan struct{}
	wake     chan struct{}
	lastTick time.Time
	// key signs webhook addresses, once read from the secret store.
	key []byte
	// eventRuns and webhookRuns count the runs events and webhook
	// deliveries started this minute, by workflow.
	eventRuns, webhookRuns minuteCounter
	// lastPrune is when the history of ended runs was last pruned.
	lastPrune time.Time
	// exprs evaluates runs' expressions and triggers' filters.
	exprs exprs
	// now is the module's clock, which tests set.
	now func() time.Time
}

// New returns the module.
func New() *Module {
	return &Module{Base: modules.NewBase(manifest), now: time.Now, wake: make(chan struct{}, 1)}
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
	if m.now == nil {
		m.now = time.Now
	}
	if m.wake == nil {
		m.wake = make(chan struct{}, 1)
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

// records returns where the module keeps runs: the panel database when
// the store is kept there, memory otherwise.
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
func (m *Module) Kinds() []store.Kind { return []store.Kind{Workflow} }

// Reconcilers implements modules.ReconcilerProvider.
func (m *Module) Reconcilers() []reconcile.Reconciler {
	return []reconcile.Reconciler{reconcile.Typed(Workflow, &workflowReconciler{m: m})}
}

// Capabilities implements modules.CapabilityProvider: what monitoring
// watches of workflows and their runs.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.use(svc)
	return []capabilities.Provision{capabilities.Monitoring.Provide(&monitor{m: m})}
}

// Start implements modules.Starter: the engine starts, which runs what is
// due, fires schedules and follows the event timeline.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.use(svc)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stop != nil || svc == nil || svc.Store == nil {
		return nil
	}
	loop, cancel := context.WithCancel(context.WithoutCancel(ctx))
	m.stop, m.done = cancel, make(chan struct{})
	go func(done chan struct{}) {
		defer close(done)
		m.loop(loop)
	}(m.done)
	return nil
}

// Stop implements modules.Stopper: the engine stops between steps, and the
// next start carries on with the runs where they were. A module turned
// off forgets its place in the event timeline, so the events of while it
// was off start nothing once it is on again.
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
	if svc != nil && svc.Modules != nil && !svc.Modules.Enabled(ID) {
		_ = m.records().DeleteMarks(ctx, markEvents)
	}
	return nil
}

// off reports whether the module is turned off, when nothing it does may
// start runs, webhooks included.
func off(svc *modules.Services) bool {
	return svc != nil && svc.Modules != nil && !svc.Modules.Enabled(ID)
}

// kick asks the engine to look at runs now rather than at its next tick.
func (m *Module) kick() {
	m.mu.Lock()
	wake := m.wake
	m.mu.Unlock()
	if wake == nil {
		return
	}
	select {
	case wake <- struct{}{}:
	default:
	}
}

// settings are the module's settings, as its manifest's schema describes
// them.
type settings struct {
	MaxRunning        int `json:"maxRunning"`
	KeepDays          int `json:"keepDays"`
	KeepRuns          int `json:"keepRuns"`
	EventsPerMinute   int `json:"eventsPerMinute"`
	WebhooksPerMinute int `json:"webhooksPerMinute"`
	WebhookKB         int `json:"webhookKB"`
	QueueLimit        int `json:"queueLimit"`
}

func defaultSettings() settings {
	return settings{MaxRunning: 10, KeepDays: 30, KeepRuns: 1000, EventsPerMinute: 30, WebhooksPerMinute: 60, WebhookKB: 256, QueueLimit: 100}
}

// settingsOf reads the module's settings, with their defaults.
func (m *Module) settingsOf(ctx context.Context) settings {
	s := defaultSettings()
	svc := m.services()
	if svc == nil || svc.Modules == nil || svc.Store == nil {
		return s
	}
	id, ok := svc.Modules.Resource(ID)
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
	s.MaxRunning = min(max(s.MaxRunning, 1), 100)
	s.KeepDays = min(max(s.KeepDays, 1), 365)
	s.KeepRuns = min(max(s.KeepRuns, 10), 100000)
	s.EventsPerMinute = min(max(s.EventsPerMinute, 1), 600)
	s.WebhooksPerMinute = min(max(s.WebhooksPerMinute, 1), 600)
	s.WebhookKB = min(max(s.WebhookKB, 1), 4096)
	s.QueueLimit = min(max(s.QueueLimit, 1), 1000)
	return s
}

// PlanTransition implements modules.TransitionPlanner. Workflows run in
// the panel, so turning the module off only stops the engine, which Stop
// does, and keeps the workflows and their history until it is on again.
// Nothing is on the server to remove.
func (m *Module) PlanTransition(ctx context.Context, req modules.TransitionRequest) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}
