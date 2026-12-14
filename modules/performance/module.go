package performance

import (
	"context"
	_ "embed"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

//go:embed manifest.yaml
var manifest []byte

// moduleID is the module's id.
const moduleID = "performance"

// owner is how the module's hooks are named.
const owner = "module:" + moduleID

// Module is the performance module.
type Module struct {
	modules.Base

	mu  sync.Mutex
	svc *modules.Services
	// data keeps what collection measured: the panel database's tables, or
	// memory in tests.
	data dataStore
	// facts and lastDefaults are what the last round measured of the
	// server, which hooks read while changes are planned.
	facts        *system.MachineFacts
	lastDefaults *Defaults
	// loop collects, evaluates the rules, decides comparisons and runs
	// auto-tune while the module runs; rounds keeps one round of it from
	// running over another.
	loop   context.CancelFunc
	done   chan struct{}
	rounds sync.Mutex
	stats  roundStats
	// asked is when each target was last measured on request, which
	// keeps whoever may read one from having it measured over and over.
	asked map[store.ID]time.Time
	// now is the clock, which tests move.
	now func() time.Time
	// firstWait is how long the loop waits before its first round.
	firstWait time.Duration
}

// New returns the module.
func New() *Module {
	return &Module{Base: modules.NewBase(manifest), now: func() time.Time { return time.Now().UTC() }, firstWait: 30 * time.Second}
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
	if m.svc == svc {
		return
	}
	m.svc = svc
	m.data, m.facts, m.lastDefaults = nil, nil, nil
}

// services returns the panel's services, or nil before the module got them.
func (m *Module) services() *modules.Services {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.svc
}

// log is the panel's logger.
func (m *Module) log() *slog.Logger {
	if svc := m.services(); svc != nil && svc.Log != nil {
		return svc.Log
	}
	return slog.New(slog.DiscardHandler)
}

// store returns where collection is kept: the panel database when the
// store is kept there, otherwise memory.
func (m *Module) store() dataStore {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.data != nil {
		return m.data
	}
	if m.svc != nil {
		if sq, ok := m.svc.Store.(*store.SQLite); ok {
			m.data = newSQLData(sq.DB())
			return m.data
		}
	}
	m.data = newMemoryData()
	return m.data
}

// on says whether the module is on, so its hooks and background work act.
// Hooks are registered whatever the module's state; they do nothing while
// it is off.
func (m *Module) on() bool {
	svc := m.services()
	return svc != nil && svc.Modules != nil && svc.Modules.State(moduleID).IsOn()
}

// onFor says whether the module is on for a change set's hooks: on now,
// unless the change set turns it off, or turned on by the change set
// itself, which the core lets the module's own resources in with.
func (m *Module) onFor(cs *changeset.ChangeSet) bool {
	svc := m.services()
	if svc == nil || svc.Modules == nil {
		return false
	}
	on := svc.Modules.State(moduleID).IsOn()
	rid, ok := svc.Modules.Resource(moduleID)
	if !ok || cs == nil {
		return on
	}
	for i := range cs.Changes {
		ch := &cs.Changes[i]
		if ch.ID != rid || ch.Op == changeset.OpDelete {
			continue
		}
		var spec modules.ModuleSpec
		if json.Unmarshal(ch.After, &spec) == nil {
			on = spec.Enabled
		}
	}
	return on
}

// Kinds implements modules.KindProvider.
func (m *Module) Kinds() []store.Kind { return kinds }

// Reconcilers implements modules.ReconcilerProvider.
func (m *Module) Reconcilers() []reconcile.Reconciler {
	// What rounds and runs record of profiles, comparisons, capacity
	// tests and image optimizations stays when their reconcile stores its
	// status; see each reconciler's MergeStatus.
	profiles, comparisons := &profileReconciler{m: m}, &comparisonReconciler{m: m}
	capacity, images := &capacityReconciler{m: m}, &imagesReconciler{m: m}
	return []reconcile.Reconciler{
		merged(reconcile.Typed(Profile, profiles), profiles),
		reconcile.Typed(Preset, &presetReconciler{m: m}),
		merged(reconcile.Typed(Comparison, comparisons), comparisons),
		merged(reconcile.Typed(CapacityTest, capacity), capacity),
		reconcile.Typed(ObjectCache, &objectCacheReconciler{m: m}),
		merged(reconcile.Typed(ImageOptimization, images), images),
	}
}

// Capabilities implements modules.CapabilityProvider: what the module
// measures, for monitoring.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.use(svc)
	return []capabilities.Provision{capabilities.Monitoring.Provide(&monitoring{m: m})}
}

// Settings are the module's settings, as its manifest's schema describes
// them.
type Settings struct {
	// CollectMinutes is how often sites and servers are measured.
	CollectMinutes int `json:"collectMinutes,omitempty"`
	// RetentionDays is how long measurements are kept.
	RetentionDays int `json:"retentionDays,omitempty"`
	// ManualDefaults leaves new sites' PHP workers and OPcache to web
	// hosting's own defaults rather than measured ones.
	ManualDefaults bool `json:"manualDefaults,omitempty"`
	// SlowRequestMS is when a request counts as slow, unless a target's
	// profile says otherwise.
	SlowRequestMS int `json:"slowRequestMs,omitempty"`
}

// Defaults of the settings.
const (
	defaultCollectMinutes = 5
	defaultRetentionDays  = 14
	defaultSlowRequestMS  = 1000
)

func (s Settings) interval() time.Duration {
	return time.Duration(orDefault(s.CollectMinutes, defaultCollectMinutes)) * time.Minute
}

func (s Settings) retention() time.Duration {
	return time.Duration(orDefault(s.RetentionDays, defaultRetentionDays)) * 24 * time.Hour
}

func (s Settings) slowMS() int { return orDefault(s.SlowRequestMS, defaultSlowRequestMS) }

// settings reads the module's settings from its core.module resource.
func (m *Module) settings(ctx context.Context) Settings {
	var s Settings
	svc := m.services()
	if svc == nil || svc.Modules == nil || svc.Store == nil {
		return s
	}
	id, ok := svc.Modules.Resource(moduleID)
	if !ok {
		return s
	}
	obj, err := modules.Kind.Get(ctx, svc.Store, id)
	if err != nil || len(obj.Spec.Settings) == 0 {
		return s
	}
	raw, err := json.Marshal(obj.Spec.Settings)
	if err == nil {
		_ = json.Unmarshal(raw, &s)
	}
	return s
}

// Start implements modules.Starter: it starts measuring.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.use(svc)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.loop != nil || svc == nil || svc.Agent == nil {
		return nil
	}
	loopCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	m.loop, m.done = cancel, make(chan struct{})
	go func(done chan struct{}) {
		defer close(done)
		m.run(loopCtx)
	}(m.done)
	return nil
}

// Stop implements modules.Stopper.
func (m *Module) Stop(ctx context.Context) error {
	m.mu.Lock()
	cancel, done := m.loop, m.done
	m.loop, m.done = nil, nil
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

// run measures every interval until it is stopped. The first round waits
// a little, so the panel settles first.
func (m *Module) run(ctx context.Context) {
	wait := m.firstWait
	for {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if err := m.Round(ctx); err != nil && ctx.Err() == nil {
			m.log().Warn("measuring sites and database servers", "error", err)
		}
		wait = m.settings(ctx).interval()
	}
}
