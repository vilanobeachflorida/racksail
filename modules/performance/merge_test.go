package performance

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// reconcileAround reconciles a resource around write, as the resync may:
// the reconcile reads the resource, write runs, and the reconcile then
// stores its status.
func reconcileAround(t *testing.T, e *env, id store.ID, write func()) {
	t.Helper()
	read, wrote := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.Runner.Registry.AddGate(func(ctx context.Context, _ store.Reader, res *store.Resource) error {
		if res.ID == id {
			once.Do(func() {
				close(read)
				select {
				case <-wrote:
				case <-ctx.Done():
				}
			})
		}
		return nil
	})
	done := make(chan error, 1)
	go func() { done <- e.Runner.Reconcile(context.Background(), id, nil) }()
	<-read
	func() {
		defer close(wrote)
		write()
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A round that decides a comparison while the comparison is reconciled
// keeps its verdict: the change that measured worse waits for a person.
func TestVerdictStaysWhileTheComparisonIsReconciled(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "blog", map[string]any{"php": map[string]any{"workers": 4}})
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Profile.Name(), Scope: e.scope,
		Spec: modulestest.JSON(t, ProfileSpec{Target: s.ID, Rollback: RollbackPolicy{Mode: RollbackAsk, WindowMinutes: 30}})}}})
	now := e.clock.Now()
	e.record(t, s.ID, now.Add(-2*time.Hour), now.Add(-time.Minute), saturated(4, 800))
	e.round(t)
	req, err := suggestionRequest(ctx, e.Store, e.suggestion(t, s.ID, "php-workers-saturated"), SourceSuggestion)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, req)
	c := e.comparisonsOf(t, s.ID)[0]
	e.record(t, s.ID, c.Status.Started.Add(5*time.Minute), *c.Status.Ends, settled(6, 3000))
	e.clock.Add(35 * time.Minute)
	reconcileAround(t, e, c.ID, func() {
		if err := e.m.Round(ctx); err != nil {
			t.Fatal(err)
		}
	})
	c, err = Comparison.Get(ctx, e.Store, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.Status.Verdict != VerdictWorse || c.Status.Decided == nil || len(c.Status.Results) == 0 || !c.Status.Waiting {
		t.Errorf("the verdict was lost: %+v", c.Status)
	}
}

// A round that auto-tunes a target while its profile is reconciled keeps
// when auto-tune acted, which the profile's cooldown counts from.
func TestAutoTuneStaysWhileTheProfileIsReconciled(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "busy", map[string]any{"php": map[string]any{"workers": 4}})
	profile := store.NewID(Profile.Info().Prefix)
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Profile.Name(), ID: profile, Scope: e.scope,
		Spec: modulestest.JSON(t, ProfileSpec{Target: s.ID, AutoTune: AutoTune{Enabled: true, MaxWorkers: 5}})}}})
	now := e.clock.Now()
	e.record(t, s.ID, now.Add(-2*time.Hour), now.Add(-time.Minute), saturated(4, 900))
	reconcileAround(t, e, profile, func() {
		if err := e.m.Round(ctx); err != nil {
			t.Fatal(err)
		}
	})
	e.Settle(t)
	if got := phpWorkers(t, e, s.ID); got != 5 {
		t.Fatalf("auto-tune gave the site %d workers", got)
	}
	p, err := Profile.Get(ctx, e.Store, profile)
	if err != nil {
		t.Fatal(err)
	}
	if p.Status.AutoTuned == nil || p.Status.Collected == nil {
		t.Errorf("what the round recorded was lost: %+v", p.Status)
	}
}

// A capacity test's run that ends while the test is reconciled keeps what
// it found.
func TestCapacityRunStaysWhileTheTestIsReconciled(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "shop", nil)
	id := store.NewID(CapacityTest.Info().Prefix)
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: CapacityTest.Name(), ID: id, Scope: e.scope,
		Spec: modulestest.JSON(t, CapacityTestSpec{Site: s.ID, Steps: 2, StepSeconds: 5})}}})
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: CapacityTest.Name(), ID: id, Action: "run"}}})
	var run any
	reconcileAround(t, e, id, func() {
		res, err := e.Store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if run, err = (&capacityReconciler{m: e.m}).ApplyAction(ctx, reconcile.ActionRequest{Request: reconcile.Request{Resource: res, Read: e.Store}, Action: "run"}); err != nil {
			t.Fatal(err)
		}
	})
	obj, err := CapacityTest.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if last, ok := run.(CapacityRun); !ok || len(obj.Status.History) != 2 || obj.Status.Last == nil || !obj.Status.Last.Finished.Equal(last.Finished) {
		t.Errorf("the second run wasn't kept: %+v", obj.Status)
	}
}

// An image optimization's run that ends while the optimization is
// reconciled keeps what it saved and when the next one is due, so the
// next round doesn't run it again.
func TestImageRunStaysWhileItIsReconciled(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "photos", map[string]any{"framework": "wordpress"})
	e.uploads(t, "photos", "a.jpg", "b.png")
	req, err := imagesRequest(ctx, e.Store, s.ID, ImageOptimizationSpec{Schedule: "weekly"})
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, req)
	list, err := listIndexed(ctx, e.Store, ImageOptimization, "site", string(s.ID))
	if err != nil || len(list) != 1 || list[0].Status.Runs != 1 {
		t.Fatalf("after the first run: %+v, %v", list, err)
	}
	id := list[0].ID
	// The week is up, and a run starts.
	e.clock.Add(7 * 24 * time.Hour)
	reconcileAround(t, e, id, func() {
		res, err := e.Store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := (&imagesReconciler{m: e.m}).ApplyAction(ctx, reconcile.ActionRequest{Request: reconcile.Request{Resource: res, Read: e.Store}, Action: "run"}); err != nil {
			t.Fatal(err)
		}
	})
	obj, err := ImageOptimization.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if obj.Status.Runs != 2 || obj.Status.NextRun == nil || !obj.Status.NextRun.After(e.clock.Now()) {
		t.Fatalf("the second run wasn't kept: %+v", obj.Status)
	}
	e.round(t)
	if obj, _ = ImageOptimization.Get(ctx, e.Store, id); obj.Status.Runs != 2 {
		t.Errorf("the round ran the optimization again: %d runs", obj.Status.Runs)
	}
}

// The reconciles of profiles, comparisons, capacity tests and image
// optimizations store their status through the one stored by then, so
// what rounds and runs recorded meanwhile stays, with what the reconcile
// owns; nothing needs to be reconciled again for it.
func TestStatusesKeepWhatRoundsAndRunsRecorded(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	m := New()
	m.now = func() time.Time { return at }
	mergers := map[string]reconcile.StatusMerger{}
	for _, rec := range m.Reconcilers() {
		mg, ok := rec.(reconcile.StatusMerger)
		if !ok {
			continue
		}
		mergers[rec.Kind()] = mg
		_, plans := rec.(reconcile.ActionPlanner)
		_, applies := rec.(reconcile.ActionApplier)
		if acts := rec.Kind() != Profile.Name(); plans != acts || applies != acts {
			t.Errorf("the reconciler of %s plans actions %v, applies them %v", rec.Kind(), plans, applies)
		}
	}
	for _, k := range []string{Profile.Name(), Comparison.Name(), CapacityTest.Name(), ImageOptimization.Name()} {
		if mergers[k] == nil {
			t.Fatalf("the reconciler of %s doesn't merge its status", k)
		}
	}
	ready := store.Status{Phase: store.PhaseReady, ObservedGeneration: 2}
	before := at.Add(-time.Hour)

	p := Profile.New(store.ServerScope(), ProfileSpec{})
	p.Status = ProfileStatus{Collected: &at, Suggestions: 3, AutoTuned: &at}
	if got := mergeStatus(t, mergers[Profile.Name()], Profile, p, ProfileStatus{Status: ready, Collected: &before}); got.Phase != store.PhaseReady ||
		got.ObservedGeneration != 2 || got.Collected == nil || !got.Collected.Equal(at) || got.Suggestions != 3 || got.AutoTuned == nil {
		t.Errorf("profile: %+v", got)
	}

	c := Comparison.New(store.ServerScope(), ComparisonSpec{})
	c.Status = ComparisonStatus{Started: &before, Ends: &at, Verdict: VerdictWorse, Decided: &at, Waiting: true,
		Results: []MetricResult{{Metric: mTimeP95, Outcome: VerdictWorse}}}
	applied := ComparisonStatus{Status: ready, Started: &before, Ends: &at, Verdict: VerdictMeasuring}
	if got := mergeStatus(t, mergers[Comparison.Name()], Comparison, c, applied); got.Phase != store.PhaseReady || got.Verdict != VerdictWorse ||
		got.Decided == nil || len(got.Results) != 1 || !got.Waiting || got.Started == nil {
		t.Errorf("comparison: %+v", got)
	}
	c.Spec.Kept = true
	if got := mergeStatus(t, mergers[Comparison.Name()], Comparison, c, applied); got.Waiting || got.Verdict != VerdictWorse {
		t.Errorf("a kept comparison: %+v", got)
	}

	ct := CapacityTest.New(store.ServerScope(), CapacityTestSpec{})
	ct.Status = CapacityTestStatus{Last: &CapacityRun{Finished: at}, History: []CapacitySummary{{Finished: at}, {Finished: before}}}
	if got := mergeStatus(t, mergers[CapacityTest.Name()], CapacityTest, ct, CapacityTestStatus{Status: ready, Last: &CapacityRun{Finished: before},
		History: []CapacitySummary{{Finished: before}}}); got.Phase != store.PhaseReady || len(got.History) != 2 || got.Last == nil || !got.Last.Finished.Equal(at) {
		t.Errorf("capacity test: %+v", got)
	}

	img := ImageOptimization.New(store.ServerScope(), ImageOptimizationSpec{Schedule: "daily"})
	next := at.Add(24 * time.Hour)
	img.Status = ImageOptimizationStatus{Runs: 2, SavedBytes: 300, Since: &at, NextRun: &next}
	appliedImg := ImageOptimizationStatus{Status: ready, Runs: 1, SavedBytes: 100, Since: &before, NextRun: &at}
	if got := mergeStatus(t, mergers[ImageOptimization.Name()], ImageOptimization, img, appliedImg); got.Phase != store.PhaseReady || got.Runs != 2 ||
		got.SavedBytes != 300 || got.Since == nil || !got.Since.Equal(at) || got.NextRun == nil || !got.NextRun.Equal(next) {
		t.Errorf("image optimization: %+v", got)
	}
	// The schedule holds as Apply keeps it: a run that set the next one
	// a week out, of a daily schedule, waits a day at most.
	week := at.Add(7 * 24 * time.Hour)
	img.Status.NextRun = &week
	if got := mergeStatus(t, mergers[ImageOptimization.Name()], ImageOptimization, img, appliedImg); got.NextRun == nil || !got.NextRun.Equal(next) {
		t.Errorf("the next run of a daily schedule is at %v", got.NextRun)
	}
}

// mergeStatus merges what a reconcile returned into the status stored, as
// the runner does, and fails the test when the merge asks for another
// reconcile.
func mergeStatus[S, T any](t *testing.T, m reconcile.StatusMerger, kind *store.KindOf[S, T], stored *store.Object[S, T], applied T) T {
	t.Helper()
	res, err := kind.Encode(stored)
	if err != nil {
		t.Fatal(err)
	}
	raw, again, err := m.MergeStatus(context.Background(), res, modulestest.JSON(t, applied))
	if err != nil {
		t.Fatal(err)
	}
	if again {
		t.Errorf("a %s is reconciled again", kind.Name())
	}
	var got T
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	return got
}
