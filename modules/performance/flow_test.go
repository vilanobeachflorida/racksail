package performance

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// saturated are a site's measurements while every PHP worker is busy and
// requests wait, at a 95th percentile of p95 milliseconds.
func saturated(workers int, p95 float64) func(int, time.Time) map[string]float64 {
	return func(i int, at time.Time) map[string]float64 {
		return map[string]float64{
			mWorkersLimit: float64(workers), mWorkersActive: float64(workers), mWorkersPeak: float64(workers),
			mSaturated: 3, mQueue: 2, mTimeP95: p95, mTimeP50: p95 / 3, mErrors: 0, mRequests: 600, mRPM: 120, mMemoryP95: 40,
		}
	}
}

// settled are a site's measurements once nothing waits.
func settled(workers int, p95 float64) func(int, time.Time) map[string]float64 {
	return func(i int, at time.Time) map[string]float64 {
		return map[string]float64{
			mWorkersLimit: float64(workers), mWorkersActive: 2, mWorkersPeak: float64(workers - 1),
			mSaturated: 0, mQueue: 0, mTimeP95: p95, mTimeP50: p95 / 3, mErrors: 0, mRequests: 600, mRPM: 120, mMemoryP95: 40,
		}
	}
}

func phpWorkers(t *testing.T, e *env, id store.ID) int {
	t.Helper()
	return e.getSite(t, id).Spec.PHP.Workers
}

// A site whose PHP workers are all busy gets a suggestion to raise them,
// with its evidence and expected impact. Applying it raises them and starts
// a comparison; when the site measures slower after, the change is rolled
// back on its own and the site has its workers back.
func TestSuggestionAppliedMeasuredAndRolledBack(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "shop", map[string]any{"php": map[string]any{"workers": 4}})
	now := e.clock.Now()
	e.record(t, s.ID, now.Add(-2*time.Hour), now.Add(-time.Minute), saturated(4, 900))
	e.round(t)

	sug := e.suggestion(t, s.ID, "php-workers-saturated")
	if sug.Severity != SeverityHigh || !sug.Actionable() || len(sug.Evidence) == 0 || sug.Impact.Text == "" {
		t.Fatalf("suggestion: %+v", sug)
	}
	if len(sug.Changes) != 1 || sug.Changes[0].Path != "php.workers" || string(sug.Changes[0].After) != "6" {
		t.Fatalf("it changes %+v", sug.Changes)
	}
	if sug.Params["from"] != "4" || sug.Params["to"] != "6" {
		t.Errorf("params: %v", sug.Params)
	}
	// The inbox says it with the rule's own words and values.
	items, err := e.m.suggestionItems(ctx, inbox.Query{All: true})
	if err != nil || len(items) != 1 {
		t.Fatalf("inbox: %+v, %v", items, err)
	}
	if p := items[0].Params; p["rule"] != "php_workers_saturated" || p["from"] != "4" || p["to"] != "6" || p["target"] != sug.TargetName ||
		p["title"] != sug.Title || p["share"] != "" || p["server"] != "" || p["count"] != "1" {
		t.Errorf("the inbox item's values: %+v", p)
	}

	req, err := suggestionRequest(ctx, e.Store, sug, SourceSuggestion)
	if err != nil {
		t.Fatal(err)
	}
	req.DryRun = true
	preview, err := e.Submit(t, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Changes) != 2 || preview.Changes[0].Kind != kindSite || preview.Changes[1].Kind != Comparison.Name() {
		t.Fatalf("the preview changes %+v", preview.Changes)
	}
	if phpWorkers(t, e, s.ID) != 4 {
		t.Fatal("a preview changed the site")
	}

	req.DryRun = false
	e.MustApply(t, req)
	if got := phpWorkers(t, e, s.ID); got != 6 {
		t.Fatalf("the site has %d workers", got)
	}
	cmps := e.comparisonsOf(t, s.ID)
	if len(cmps) != 1 {
		t.Fatalf("%d comparisons", len(cmps))
	}
	c := cmps[0]
	if c.Spec.Source != SourceSuggestion || c.Spec.Rule != "php-workers-saturated" || c.Status.Verdict != VerdictMeasuring || c.Status.Started == nil || c.Status.Ends == nil {
		t.Fatalf("comparison: %+v %+v", c.Spec, c.Status)
	}
	if !c.Status.Ends.Equal(c.Status.Started.Add(time.Hour)) {
		t.Errorf("the window ends at %s, from %s", c.Status.Ends, c.Status.Started)
	}

	// The site measures slower after the change.
	e.record(t, s.ID, c.Status.Started.Add(5*time.Minute), *c.Status.Ends, settled(6, 2400))
	e.clock.Add(65 * time.Minute)
	e.round(t)

	c, err = Comparison.Get(ctx, e.Store, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.Status.Verdict != VerdictWorse || c.Status.Decided == nil {
		t.Fatalf("verdict %q: %+v", c.Status.Verdict, c.Status.Results)
	}
	if c.Spec.RolledBack == nil || c.Status.RolledBackAt == nil || c.Status.RolledBackBy != "Racksail" {
		t.Fatalf("not rolled back: %+v %+v", c.Spec.RolledBack, c.Status)
	}
	if !strings.Contains(c.Spec.RolledBack.Reason, "worse") {
		t.Errorf("reason: %q", c.Spec.RolledBack.Reason)
	}
	if got := phpWorkers(t, e, s.ID); got != 4 {
		t.Fatalf("after the rollback the site has %d workers", got)
	}
	i := slices.IndexFunc(c.Status.Results, func(r MetricResult) bool { return r.Metric == mTimeP95 })
	if i < 0 || c.Status.Results[i].Outcome != VerdictWorse || c.Status.Results[i].Before.Value != 900 {
		t.Errorf("results: %+v", c.Status.Results)
	}
}

// A change whose rollback is left to a person waits for them when it
// measures worse, shows in the attention inbox, and stops waiting once they
// keep it.
func TestWorseChangeWaitsForAPerson(t *testing.T) {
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
	if c.Spec.Rollback != RollbackAsk || c.Spec.WindowMinutes != 30 {
		t.Fatalf("the profile's rollback isn't the comparison's: %+v", c.Spec)
	}
	e.record(t, s.ID, c.Status.Started.Add(5*time.Minute), *c.Status.Ends, settled(6, 3000))
	e.clock.Add(35 * time.Minute)
	e.round(t)
	c, _ = Comparison.Get(ctx, e.Store, c.ID)
	if c.Status.Verdict != VerdictWorse || !c.Status.Waiting || c.Spec.RolledBack != nil {
		t.Fatalf("comparison: %+v %+v", c.Spec, c.Status)
	}
	if phpWorkers(t, e, s.ID) != 6 {
		t.Fatal("a change left to a person was rolled back")
	}
	items, err := e.m.comparisonItems(ctx, inbox.Query{All: true})
	if err != nil || len(items) != 1 || items[0].Subject != c.ID || items[0].Code != "worse" {
		t.Fatalf("inbox: %+v, %v", items, err)
	}
	name := (&site{spec: s.Spec}).name()
	if p := items[0].Params; p["what"] != "rule" || p["rule"] != "php_workers_saturated" || p["target"] != name || p["from"] != "4" || p["to"] != "6" ||
		items[0].Title != "Raising the PHP workers of "+name+" from 4 to 6 made things worse" {
		t.Errorf("the inbox item: %q %+v", items[0].Title, p)
	}

	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Comparison.Name(), ID: c.ID, Action: "keep"}}})
	c, _ = Comparison.Get(ctx, e.Store, c.ID)
	if !c.Spec.Kept || c.Status.Waiting {
		t.Fatalf("after keeping: %+v %+v", c.Spec, c.Status)
	}
	if items, _ := e.m.comparisonItems(ctx, inbox.Query{All: true}); len(items) != 0 {
		t.Errorf("a kept change is still in the inbox: %+v", items)
	}
	// Rolling back by hand still works, and says who did it.
	cs := e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Comparison.Name(), ID: c.ID, Action: "roll_back",
		Input: modulestest.JSON(t, RollBackInput{Reason: "The shop is slower"})}}})
	if phpWorkers(t, e, s.ID) != 4 {
		t.Fatal("rolling back by hand didn't put the workers back")
	}
	var out RollBackOutput
	if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil || !slices.Contains(out.Restored, "php.workers") {
		t.Errorf("output %s: %v", cs.Changes[0].Output, err)
	}
	c, _ = Comparison.Get(ctx, e.Store, c.ID)
	if c.Status.RolledBackBy != "admin" {
		t.Errorf("rolled back by %q", c.Status.RolledBackBy)
	}
	// What a rollback put back comes back with undoing it.
	if _, err := e.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: e.Admin, ChangeSet: cs.ID}); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if phpWorkers(t, e, s.ID) != 6 {
		t.Error("undoing the rollback didn't bring the change back")
	}
}

// A rollback leaves alone a setting someone changed again since.
func TestRollbackKeepsWhatChangedSince(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "news", map[string]any{"php": map[string]any{"workers": 4}})
	now := e.clock.Now()
	e.record(t, s.ID, now.Add(-2*time.Hour), now.Add(-time.Minute), saturated(4, 800))
	e.round(t)
	req, err := suggestionRequest(ctx, e.Store, e.suggestion(t, s.ID, "php-workers-saturated"), SourceSuggestion)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, req)
	raw, err := e.Store.Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := decodeDoc(raw.Spec)
	setPath(doc, "php.workers", 10)
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: kindSite, ID: s.ID, Spec: mustJSON(doc)}}})
	c := e.comparisonsOf(t, s.ID)[0]
	cs := e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Comparison.Name(), ID: c.ID, Action: "roll_back"}}})
	if got := phpWorkers(t, e, s.ID); got != 10 {
		t.Errorf("the rollback replaced a later change: %d workers", got)
	}
	var out RollBackOutput
	_ = json.Unmarshal(cs.Changes[0].Output, &out)
	if !slices.Contains(out.Kept, "php.workers") {
		t.Errorf("output: %+v", out)
	}
	if _, err := e.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Comparison.Name(), ID: c.ID, Action: "roll_back"}}}); !ErrRolledBack.Is(err) {
		t.Errorf("rolling back twice: %v", err)
	}
}

// An inbox item about a change that made things worse names it by what
// kind of change it was, with every value its message names in any of
// them, and its English says it as the panel's English does.
func TestWorseChangesSaidByKind(t *testing.T) {
	for _, c := range []struct {
		spec              ComparisonSpec
		target, want      string
		wantWhat, wantSel string
	}{
		{ComparisonSpec{Source: SourceAutoTune, Rule: "php-workers-saturated", Params: map[string]string{"from": "4", "to": "6"}}, "shop",
			"Raising the PHP workers of shop from 4 to 6 made things worse", "rule", "php_workers_saturated"},
		{ComparisonSpec{Source: SourcePreset, Params: map[string]string{"app": "woocommerce", "site": "shop"}}, "shop",
			"The WooCommerce preset on shop made things worse", "preset", ""},
		{ComparisonSpec{Source: SourceOneClick, Rule: "page-cache", Params: map[string]string{"site": "shop"}}, "shop",
			"Turning on the page cache of shop made things worse", "page_cache", "page_cache"},
		{ComparisonSpec{Source: SourceSuggestion, Rule: "db-connections-near-limit", Params: map[string]string{"from": "100", "to": "150", "server": "main"}}, "main",
			"Letting main take 150 connections made things worse", "rule", "db_connections_near_limit"},
		{ComparisonSpec{Source: SourceManual, Title: "Moved the uploads"}, "shop", "Moved the uploads made things worse", "manual", ""},
		{ComparisonSpec{Source: SourceSuggestion, Rule: "some-future-rule"}, "shop", "A change to shop made things worse", "rule", "some_future_rule"},
		// Without the values its rule's words name, a change is said as one.
		{ComparisonSpec{Source: SourceAutoTune, Rule: "php-workers-saturated"}, "shop", "A change to shop made things worse", "change", "php_workers_saturated"},
		{ComparisonSpec{Source: SourceManual, Rule: "opcache-off", Title: "Turned the OPcache on"}, "shop", "Turned the OPcache on made things worse", "manual", "opcache_off"},
	} {
		p := worseParams(&comparisonObj{Spec: c.spec}, c.target)
		if got := worseTitle(p); got != c.want || p["what"] != c.wantWhat || p["rule"] != c.wantSel {
			t.Errorf("%+v: %q %+v", c.spec, got, p)
		}
		for _, k := range []string{"what", "rule", "target", "title", "app", "from", "to", "server"} {
			if _, ok := p[k]; !ok {
				t.Errorf("%+v: no %s", c.spec, k)
			}
		}
	}
}
