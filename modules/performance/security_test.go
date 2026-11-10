package performance

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// refusedWith fails the test unless err, or one of its fields, has the
// code.
func refusedWith(t *testing.T, err error, code i18n.Code) {
	t.Helper()
	if err == nil {
		t.Fatalf("it was let through; want %s", code)
	}
	e := i18n.From(err)
	if e.Code == code {
		return
	}
	for _, f := range e.Fields {
		if f.Code == code {
			return
		}
	}
	t.Fatalf("refused with %s (%s), %+v; want %s", e.Code, e.Message, e.Fields, code)
}

// otherAccount makes a second account with a site of its own and an object
// cache for it, as its admin would.
func otherAccount(t *testing.T, e *env) (store.Scope, store.ID, store.ID) {
	t.Helper()
	scope := e.Account(t)
	siteID := store.NewID("site")
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: kindSite, ID: siteID, Scope: scope,
		Spec: modulestest.JSON(t, map[string]any{"name": "theirs", "stack": "php", "php": map[string]any{"workers": 3}})}}})
	req, err := objectCacheRequest(context.Background(), e.Store, siteID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, req)
	caches, err := listIndexed(context.Background(), e.Store, ObjectCache, "site", string(siteID))
	if err != nil || len(caches) != 1 {
		t.Fatalf("their cache: %v, %v", caches, err)
	}
	return scope, siteID, caches[0].ID
}

func comparisonCreate(t *testing.T, scope store.Scope, spec ComparisonSpec) changeset.Change {
	t.Helper()
	return changeset.Change{Op: changeset.OpCreate, Kind: Comparison.Name(), ID: store.NewID(Comparison.Info().Prefix), Scope: scope, Spec: modulestest.JSON(t, spec)}
}

// A comparison an account's owner makes by hand can only name, as what
// rolling it back removes, an object cache or preset of its own target:
// never another account's site or cache, nor a cache of another of the
// account's sites. Nor can it say someone else made the change.
func TestComparisonNamesOnlyItsTargetsOwnResources(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, theirSite, theirCache := otherAccount(t, e)
	mine := e.site(t, "mine", nil)
	other := e.site(t, "other", nil)
	req, err := objectCacheRequest(ctx, e.Store, other.ID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, req)
	otherCache, err := listIndexed(ctx, e.Store, ObjectCache, "site", string(other.ID))
	if err != nil || len(otherCache) != 1 {
		t.Fatalf("caches: %v, %v", otherCache, err)
	}

	// Another account's site, another account's object cache, and a cache
	// of another of the account's own sites.
	for _, id := range []store.ID{theirSite, theirCache, otherCache[0].ID} {
		_, err := e.Submit(t, changeset.Request{Actor: e.owner, Changes: []changeset.Change{
			comparisonCreate(t, e.scope, ComparisonSpec{Target: mine.ID, Title: "Tuned by hand", Source: SourceManual, Resources: []store.ID{id}}),
		}})
		refusedWith(t, err, ErrNotRemovable.Code)
	}

	_, err = e.Submit(t, changeset.Request{Actor: e.owner, Changes: []changeset.Change{
		comparisonCreate(t, e.scope, ComparisonSpec{Target: mine.ID, Title: "Tuned by hand", Source: SourceAutoTune,
			MadeBy: &Maker{Type: string(auth.ActorSystem), Name: "performance"}}),
	}})
	refusedWith(t, err, ErrNotMaker.Code)

	// What the owner may make is recorded as theirs.
	e.MustApply(t, changeset.Request{Actor: e.owner, Changes: []changeset.Change{
		comparisonCreate(t, e.scope, ComparisonSpec{Target: mine.ID, Title: "Tuned by hand", Source: SourceManual}),
	}})
	cmps := e.comparisonsOf(t, mine.ID)
	if len(cmps) != 1 || cmps[0].Spec.MadeBy == nil || cmps[0].Spec.MadeBy.User != e.owner.ID || cmps[0].Spec.MadeBy.Type != string(auth.ActorUser) {
		t.Fatalf("made by %+v", cmps)
	}
	// And stays theirs.
	spec := cmps[0].Spec
	spec.MadeBy = &Maker{Type: string(auth.ActorSystem), Name: "performance"}
	_, err = e.Submit(t, changeset.Request{Actor: e.owner, Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Comparison.Name(), ID: cmps[0].ID, Spec: modulestest.JSON(t, spec)}}})
	refusedWith(t, err, i18n.ErrImmutable.Code)
	// Only the actions say a change was rolled back or kept.
	spec = cmps[0].Spec
	spec.RolledBack = &RolledBack{Reason: "Racksail did it", By: "Racksail"}
	_, err = e.Submit(t, changeset.Request{Actor: e.owner, Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Comparison.Name(), ID: cmps[0].ID, Spec: modulestest.JSON(t, spec)}}})
	refusedWith(t, err, i18n.ErrBadValue.Code)
}

// plant writes a comparison as it is, past its checks, as one recorded
// before they were there would be, already measured as worse.
func plant(t *testing.T, e *env, scope store.Scope, spec ComparisonSpec) store.ID {
	t.Helper()
	ctx := context.Background()
	id := store.NewID(Comparison.Info().Prefix)
	started := e.clock.Now().Add(-90 * time.Minute)
	ends := started.Add(time.Hour)
	status := ComparisonStatus{Started: &started, Ends: &ends, Verdict: VerdictMeasuring}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: id, Kind: Comparison.Name(), Scope: scope}, Spec: modulestest.JSON(t, spec), Status: modulestest.JSON(t, status)})
	}); err != nil {
		t.Fatal(err)
	}
	e.record(t, spec.Target, started.Add(-time.Hour), started.Add(-time.Minute), settled(4, 300))
	e.record(t, spec.Target, started.Add(5*time.Minute), ends, settled(4, 3000))
	return id
}

// A change that measured worse is rolled back for whoever made it, with
// the access they have: a comparison that names another account's things,
// however it got there, never removes or changes them, and waits for a
// person instead.
func TestAutomaticRollbackHasTheMakersAccess(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, theirSite, theirCache := otherAccount(t, e)
	mine := e.site(t, "mine", map[string]any{"php": map[string]any{"workers": 4}})
	owner := makerOf(e.owner)

	removing := plant(t, e, e.scope, ComparisonSpec{Target: mine.ID, Title: "Tuned by hand", Source: SourceManual, MadeBy: owner,
		Resources: []store.ID{theirSite, theirCache}, Metrics: []string{mTimeP95}})
	changing := plant(t, e, e.scope, ComparisonSpec{Target: theirSite, Title: "Tuned by hand", Source: SourceManual, MadeBy: owner,
		Changes: []FieldChange{{Path: "php.workers", Before: json.RawMessage("64"), After: json.RawMessage("3")}}, Metrics: []string{mTimeP95}})
	e.round(t)

	for _, id := range []store.ID{theirSite, theirCache} {
		if r, err := e.Store.Get(ctx, id); err != nil || r.Deleted() {
			t.Errorf("%s was removed: %v", id, err)
		}
	}
	if got := e.getSite(t, theirSite).Spec.PHP.Workers; got != 3 {
		t.Errorf("their site has %d workers", got)
	}
	c, err := Comparison.Get(ctx, e.Store, changing)
	if err != nil {
		t.Fatal(err)
	}
	if c.Spec.RolledBack != nil || !c.Status.Waiting || c.Status.Verdict != VerdictWorse {
		t.Errorf("a rollback the maker can't make: %+v %+v", c.Spec.RolledBack, c.Status)
	}
	// What the owner could remove, nothing here, went as they could.
	c, err = Comparison.Get(ctx, e.Store, removing)
	if err != nil {
		t.Fatal(err)
	}
	if c.Spec.RolledBack == nil || c.Status.RolledBackBy != "Racksail" {
		t.Errorf("the owner's own change wasn't rolled back: %+v %+v", c.Spec.RolledBack, c.Status)
	}
}

// A change made by someone who is gone, or turned off, since isn't rolled
// back by anyone's access: it waits for a person, in the inbox.
func TestRollbackWaitsWhenTheMakerIsGone(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "shop", map[string]any{"php": map[string]any{"workers": 4}})
	now := e.clock.Now()
	e.record(t, s.ID, now.Add(-2*time.Hour), now.Add(-time.Minute), saturated(4, 900))
	e.round(t)
	req, err := suggestionRequest(ctx, e.Store, e.suggestion(t, s.ID, "php-workers-saturated"), SourceSuggestion)
	if err != nil {
		t.Fatal(err)
	}
	req.Actor = e.owner
	e.MustApply(t, req)
	c := e.comparisonsOf(t, s.ID)[0]
	if c.Spec.MadeBy == nil || c.Spec.MadeBy.User != e.owner.ID {
		t.Fatalf("made by %+v", c.Spec.MadeBy)
	}
	e.users.disable(e.owner.ID)
	e.record(t, s.ID, c.Status.Started.Add(5*time.Minute), *c.Status.Ends, settled(6, 2400))
	e.clock.Add(65 * time.Minute)
	e.round(t)
	c, err = Comparison.Get(ctx, e.Store, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.Status.Verdict != VerdictWorse || c.Spec.RolledBack != nil || !c.Status.Waiting {
		t.Fatalf("comparison: %+v %+v", c.Spec, c.Status)
	}
	if phpWorkers(t, e, s.ID) != 6 {
		t.Error("the change was rolled back without anyone's access")
	}
	if items, err := e.m.comparisonItems(ctx, inbox.Query{All: true}); err != nil || len(items) != 1 || items[0].Subject != c.ID {
		t.Errorf("inbox: %+v, %v", items, err)
	}
}

// The owner's own changes are rolled back on their behalf, with no more
// than an owner may do.
func TestOwnersChangeRolledBackForThem(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "shop", map[string]any{"php": map[string]any{"workers": 4}})
	now := e.clock.Now()
	e.record(t, s.ID, now.Add(-2*time.Hour), now.Add(-time.Minute), saturated(4, 900))
	e.round(t)
	req, err := suggestionRequest(ctx, e.Store, e.suggestion(t, s.ID, "php-workers-saturated"), SourceSuggestion)
	if err != nil {
		t.Fatal(err)
	}
	req.Actor = e.owner
	e.MustApply(t, req)
	c := e.comparisonsOf(t, s.ID)[0]
	e.record(t, s.ID, c.Status.Started.Add(5*time.Minute), *c.Status.Ends, settled(6, 2400))
	e.clock.Add(65 * time.Minute)
	e.round(t)
	c, err = Comparison.Get(ctx, e.Store, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.Spec.RolledBack == nil || c.Status.RolledBackBy != "Racksail" || c.Status.Waiting {
		t.Fatalf("comparison: %+v %+v", c.Spec, c.Status)
	}
	if phpWorkers(t, e, s.ID) != 4 {
		t.Error("the change wasn't rolled back")
	}
	list, _, err := e.Pipeline.List(ctx, changeset.ListQuery{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	for _, cs := range list {
		if cs.Title != "Roll back: "+c.Spec.Title {
			continue
		}
		if cs.Actor == nil || cs.Actor.Type != auth.ActorSystem || cs.Actor.User != e.owner.ID {
			t.Errorf("rolled back as %v", cs.Actor)
		}
		return
	}
	t.Error("no rollback change set")
}
