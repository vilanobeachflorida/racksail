package builder

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

//go:embed manifest.yaml
var manifest []byte

// Module is the builder module.
type Module struct {
	modules.Base

	mu  sync.RWMutex
	svc *modules.Services
	// stopping is set while the module stops, until it starts again: the
	// builds it cancels then start again rather than count as canceled.
	stopping atomic.Bool
	// queue is the job queue the build job type is registered on.
	queue  jobs.Queue
	cancel context.CancelFunc
	done   chan struct{}

	// checker runs recipes' checks after a switch; the agent's when nil.
	checker reconcile.Checker
	// follow is how often a build's journal is read; a second when zero.
	follow time.Duration
	// cleanEvery is how often the cache is cleaned up; an hour when zero.
	cleanEvery time.Duration
	// trustedRoot names the Sigstore trusted root prebuilt bundles are
	// checked against; the one the binary pins when empty.
	trustedRoot string
	// kickEvery is how often builds that wait are looked at, besides when
	// a build ends; half a minute when zero.
	kickEvery time.Duration

	// buildMu guards deciding which builds start, so one hash is never
	// built twice at once and builds stay within their slots; lastScope
	// is the owner whose build started last, for taking turns.
	buildMu   sync.Mutex
	lastScope string
	// prepMu lets one build at a time install mmdebstrap and add the build
	// user; rootLocks let one make a build root while the others that need
	// it wait; recipeLocks keep a recipe's reconcile and the build job
	// switching it from working on it at once.
	prepMu      sync.Mutex
	rootLocks   keyedLocks
	recipeLocks keyedLocks

	counters struct {
		started, succeeded, failed, cleanups atomic.Int64
	}
}

func init() {
	modules.Register(New())
}

// New returns the builder module.
func New() *Module { return &Module{Base: modules.NewBase(manifest)} }

// Kinds implements modules.KindProvider.
func (m *Module) Kinds() []store.Kind { return []store.Kind{Recipe, Cache} }

// Reconcilers implements modules.ReconcilerProvider.
func (m *Module) Reconcilers() []reconcile.Reconciler {
	recipes := recipeReconciler{m: m}
	return []reconcile.Reconciler{
		merging{Reconciler: reconcile.Typed(Recipe, recipes), r: recipes},
		reconcile.Typed(Cache, cacheReconciler{m: m}),
	}
}

// Capabilities implements modules.CapabilityProvider: runtime builds for
// other modules, and what monitoring watches of builds.
func (m *Module) Capabilities(*modules.Services) []capabilities.Provision {
	return []capabilities.Provision{
		capabilities.Runtimes.Provide(runtimes{m: m}),
		capabilities.Monitoring.Provide(monitor{m: m}),
	}
}

func (m *Module) services() *modules.Services {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.svc
}

// Start keeps the services, registers the build job on the queue and
// starts the background work: cleaning up the cache, and starting the
// builds that wait.
func (m *Module) Start(ctx context.Context, svc *modules.Services) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.svc = svc
	m.stopping.Store(false)
	if svc.Jobs != nil && m.queue != svc.Jobs {
		err := svc.Jobs.Handle(jobs.Type{Name: BuildJob, Timeout: 26 * time.Hour, Run: m.runBuildJob, Ended: m.buildEnded})
		if err != nil {
			return err
		}
		m.queue = svc.Jobs
	}
	if m.cancel == nil && svc.Agent != nil && svc.Store != nil {
		loop, cancel := context.WithCancel(context.WithoutCancel(ctx))
		m.cancel, m.done = cancel, make(chan struct{})
		go m.loop(loop, m.done)
	}
	return nil
}

// Stop stops the cleanup and the builds that run, which their recipes'
// next reconciles start again once the module is on.
func (m *Module) Stop(ctx context.Context) error {
	m.stopping.Store(true)
	m.mu.Lock()
	cancel, done, svc := m.cancel, m.done, m.svc
	m.cancel, m.done = nil, nil
	m.mu.Unlock()
	if cancel != nil {
		cancel()
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	if svc != nil && svc.Jobs != nil {
		for _, state := range []jobs.State{jobs.StateRunning, jobs.StateQueued} {
			list, _, err := svc.Jobs.List(ctx, jobs.Filter{Type: BuildJob, State: state, Limit: 100})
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

// loop cleans the cache up as its settings say, whether or not they are
// kept as a resource, which reconciles on its own as well, and starts the
// builds that wait when slots are free, which a build that ends does too.
func (m *Module) loop(ctx context.Context, done chan struct{}) {
	defer close(done)
	every, kickEvery := m.cleanEvery, m.kickEvery
	if every <= 0 {
		every = time.Hour
	}
	if kickEvery <= 0 {
		kickEvery = 30 * time.Second
	}
	clean := time.NewTicker(every)
	defer clean.Stop()
	kick := time.NewTicker(kickEvery)
	defer kick.Stop()
	m.kick(ctx)
	m.sweepOrphans(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-kick.C:
			m.kick(ctx)
		case <-clean.C:
			if _, err := m.Clean(ctx, false); err != nil {
				if svc := m.services(); svc != nil && svc.Log != nil {
					svc.Log.Warn("cleaning up the build cache", "error", err)
				}
			}
			m.sweepOrphans(ctx)
		}
	}
}

// sweepOrphans releases the recipes of owners that went while the builder
// was off.
func (m *Module) sweepOrphans(ctx context.Context) {
	if err := m.releaseOrphans(ctx); err != nil && ctx.Err() == nil {
		if svc := m.services(); svc != nil && svc.Log != nil {
			svc.Log.Warn("removing the recipes made for resources that are gone", "error", err)
		}
	}
}

// Clean runs a cleanup of the cache now, as its settings say, and records
// what it removed.
func (m *Module) Clean(ctx context.Context, all bool) (CacheOutput, error) {
	svc := m.services()
	if svc == nil {
		return CacheOutput{}, nil
	}
	spec, obj, err := cacheSettings(ctx, svc.Store)
	if err != nil {
		return CacheOutput{}, err
	}
	keep, err := inUse(ctx, svc.Store)
	if err != nil {
		return CacheOutput{}, err
	}
	var owner store.ID
	if obj != nil {
		owner = obj.ID
	}
	out, err := CleanCache.Call(ctx, svc.Agent, cleanupInput(spec, keep, all), agent.CallOptions{Owner: owner})
	if err != nil {
		return out, err
	}
	m.counters.cleanups.Add(1)
	if obj != nil {
		st := obj.Status
		cacheReconciler{m: m}.record(ctx, &st, out, time.Now().UTC())
		if err := m.writeStatus(ctx, Cache.Name(), obj.ID, st); err != nil {
			return out, err
		}
	} else if len(out.Removed) > 0 {
		m.cleaned(ctx, out)
	}
	return out, nil
}

// cleaned tells the timeline what a cleanup removed.
func (m *Module) cleaned(ctx context.Context, out CacheOutput) {
	m.publish(ctx, events.Event{
		Type: "builder.cache.pruned", Severity: events.SeverityInfo, Kind: Cache.Name(), Scope: store.ServerScope(),
		Message: fmt.Sprintf("The build cache removed %d builds and build roots nothing uses.", len(out.Removed)),
	}, CleanOutput{Removed: out.Removed, Freed: out.Freed})
}

// ownerMoved has what a recipe was made for reconciled again once the
// build its link leads to changed, or failed to: a site waiting for its
// first build starts on it, and one that switches sees what it runs on.
// Its reconcile reads that from the recipe's status, so it is called once
// the status saying so is stored, not before: one that read the status
// before would go on waiting, or on the build before, until the resync.
func (m *Module) ownerMoved(obj *store.Object[RecipeSpec, RecipeStatus]) {
	svc := m.services()
	owner := store.ID(obj.Labels[capabilities.OwnerLabel])
	if svc == nil || svc.Modules == nil || owner == "" {
		return
	}
	svc.Modules.Enqueue(owner, "the build of its "+recipeTitle(obj.Spec.Content())+" changed")
}

// publish puts an event of the builder on the timeline, with its data.
func (m *Module) publish(ctx context.Context, e events.Event, data any) {
	svc := m.services()
	if svc == nil || svc.Events == nil {
		return
	}
	if e.Actor == nil {
		if a, ok := auth.ActorFrom(ctx); ok {
			e.Actor = a
		} else {
			e.Actor = auth.System("builder")
		}
	}
	if data != nil {
		raw, err := json.Marshal(data)
		if err != nil {
			return
		}
		e.Data = raw
	}
	if err := svc.Events.Publish(ctx, e); err != nil && svc.Log != nil {
		svc.Log.Warn("publishing an event of the builder", "type", e.Type, "error", err)
	}
}

// writeStatus replaces a resource's status.
func (m *Module) writeStatus(ctx context.Context, kind string, id store.ID, status any) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	raw, err := json.Marshal(status)
	if err != nil {
		return err
	}
	err = svc.Store.Write(ctx, store.WriteMeta{Actor: "system:builder"}, func(tx store.Tx) error {
		if _, err := tx.Get(ctx, id); err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, id, raw)
	})
	if store.ErrNotFound.Is(err) {
		return nil
	}
	return err
}

// updateRecipeStatus changes a recipe's status as it is now.
func (m *Module) updateRecipeStatus(ctx context.Context, id store.ID, change func(*RecipeStatus)) error {
	svc := m.services()
	if svc == nil {
		return nil
	}
	err := svc.Store.Write(ctx, store.WriteMeta{Actor: "system:builder"}, func(tx store.Tx) error {
		obj, err := Recipe.Get(ctx, tx, id)
		if err != nil {
			return err
		}
		st := obj.Status
		change(&st)
		raw, err := json.Marshal(st)
		if err != nil {
			return err
		}
		return tx.UpdateStatus(ctx, id, raw)
	})
	if store.ErrNotFound.Is(err) {
		return nil
	}
	return err
}

// PlanTransition stops the builds that run when the module is turned off,
// and on removal takes away everything builds put on the server: the
// builds, the links, the cache and the build roots, and the user builds
// run as.
func (m *Module) PlanTransition(ctx context.Context, req modules.TransitionRequest) (reconcile.Plan, error) {
	if !req.Remove {
		return reconcile.Plan{}, nil
	}
	if req.KeepData {
		return reconcile.Plan{Steps: []agent.Step{
			agent.DeleteUser.Titled("Remove the user builds run as", agent.DeleteUserInput{Name: builderUser}),
			agent.DeleteGroup.Titled("Remove the group of the user builds run as", agent.NameInput{Name: builderUser}),
		}}, nil
	}
	return reconcile.Plan{Steps: []agent.Step{
		CleanCache.Titled("Remove the builds, build roots and the build cache", CacheInput{Purge: true}),
		agent.DeleteUser.Titled("Remove the user builds run as", agent.DeleteUserInput{Name: builderUser}),
		agent.DeleteGroup.Titled("Remove the group of the user builds run as", agent.NameInput{Name: builderUser}),
	}}, nil
}

// Events implements modules.EventProvider.
func (m *Module) Events() []events.Type {
	return []events.Type{
		{Name: "builder.recipe.build_started", Description: "A build of a recipe started on this server.", Severity: events.SeverityInfo, Data: BuildEvent{}},
		{Name: "builder.recipe.built", Description: "A recipe was built on this server.", Severity: events.SeverityInfo, Data: BuildEvent{}, Ends: []string{"builder.recipe.build_failed"}},
		{Name: "builder.recipe.build_failed", Description: "A build of a recipe failed; its job's log says why.", Severity: events.SeverityError, Data: BuildEvent{}},
		{Name: "builder.recipe.switched", Description: "What runs on a recipe switched to a new build.", Severity: events.SeverityInfo, Data: SwitchEvent{}, Ends: []string{"builder.recipe.switch_failed", "builder.recipe.switched_back"}},
		{Name: "builder.recipe.switched_back", Description: "A new build didn't work, as when a service didn't start on it or it didn't pass its checks, so the build in use before is back.", Severity: events.SeverityWarning, Data: SwitchEvent{}},
		{Name: "builder.recipe.switch_failed", Description: "A new build didn't work, and there was no build before it to go back to, or going back failed too.", Severity: events.SeverityError, Data: SwitchEvent{}},
		{Name: "builder.cache.pruned", Description: "The build cache removed builds and build roots nothing used any more.", Severity: events.SeverityInfo, Data: CleanOutput{}},
	}
}

// HealthChecks implements modules.HealthProvider.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{
		{Name: "cache", Check: func(ctx context.Context, svc *modules.Services) error {
			spec, _, err := cacheSettings(ctx, svc.Store)
			if err != nil {
				return err
			}
			inv, err := CacheInventory.Call(ctx, svc.Agent, CacheInput{}, agent.CallOptions{})
			if err != nil {
				return err
			}
			if limit := int64(spec.MaxSizeGB) << 30; limit > 0 && inv.Bytes > limit+limit/10 {
				return ErrCacheFull.New("size", fmt.Sprintf("%.1f GB", float64(inv.Bytes)/(1<<30)), "limit", fmt.Sprintf("%d GB", spec.MaxSizeGB))
			}
			return nil
		}},
		{Name: "builds", Check: func(ctx context.Context, svc *modules.Services) error {
			spec, _, err := cacheSettings(ctx, svc.Store)
			if err != nil {
				return err
			}
			_, _, minutes := spec.buildLimits(1)
			running, _, err := svc.Jobs.List(ctx, jobs.Filter{Type: BuildJob, State: jobs.StateRunning, Limit: 100})
			if err != nil {
				return err
			}
			for _, j := range running {
				if j.StartedAt != nil && time.Since(*j.StartedAt) > time.Duration(minutes+150)*time.Minute {
					return ErrBuildStuck.New("job", string(j.ID), "title", j.Title)
				}
			}
			return nil
		}},
	}
}

// Errors of the health checks.
var (
	ErrCacheFull  = errorDef("builder.cache_full", "The build cache holds {size}, more than its {limit}, and what is in it is in use. Raise its size or remove recipes nothing needs.")
	ErrBuildStuck = errorDef("builder.build_stuck", "The build {title} ({job}) has run longer than builds may; cancel it from its job.")
)

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: Recipe.Name(), Description: "A build recipe is a runtime with its version, extensions with their versions, build options and php.ini defaults. " +
			"Its hash names the build: the same recipe is built once. A version that names a line, such as 8.4, follows the line's newest release. " +
			"Old PHP versions, from 5.4, and extensions no package offers are built here in a build root of their years, one build at a time; " +
			"popular recipes download prebuilt and signed. On a recipe of an account, the services that restart and the checks come from the " +
			"module it was made for, such as a site's, or from an admin.",
			Examples: []string{"Build PHP 7.4 with intl, gd and redis", "Which PHP extensions can I add to PHP 5.6?", "Why can't imap be built for PHP 8.5?"}},
		{Kind: Recipe.Name(), Action: "rebuild", Description: "Compiles the recipe on this server again and swaps the new build in; for a build that seems broken, or to try again one that failed.",
			Examples: []string{"Rebuild the PHP 8.2 recipe"}},
		{Kind: Recipe.Name(), Action: "rollback", Description: "Puts back the settings the recipe had before its last change, which switches back to that build at once.",
			Examples: []string{"Go back to the PHP build we had before adding imagick"}},
		{Kind: Cache.Name(), Description: "The build cache's settings: how long builds, roots and sources nothing uses stay, how large it may grow, where prebuilt bundles come from, the limits of builds and how many compile at once.",
			Examples: []string{"Keep unused builds for 30 days", "Compile every build here instead of downloading them"}},
		{Kind: Cache.Name(), Action: "clean", Description: "Removes the builds and build roots nothing uses, whose days are up, or all of them now.",
			Examples: []string{"Free the disk space of old builds"}},
	}
}
