package performance

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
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

// A change an API token made is rolled back with no more than the token
// may do: its person's grants narrowed to the token's permissions and
// accounts, and only while the token still works. What an automation, an
// add-on or the assistant made waits for a person, since a comparison
// can't tell how far their access reaches.
func TestRollbackHasNoMoreThanTheTokensAccess(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	other, _, _ := otherAccount(t, e)
	ops := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "ops", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}}
	e.users.add(ops)
	token := func(limit []string, accounts ...store.ID) *Maker {
		return &Maker{Type: string(auth.ActorToken), ID: store.NewID("tok"), Name: "deploy", User: ops.ID, Limit: limit, Accounts: accounts}
	}
	revoked := token(nil)
	e.users.revoke(revoked.ID)
	cases := []struct {
		name   string
		by     *Maker
		rolled bool
	}{
		{"a token that may change sites in the account", token([]string{"web.*", "performance.*"}, e.scope.ID), true},
		{"a token with the person's access", token(nil), true},
		{"a token that may only measure", token([]string{"performance.*"}), false},
		{"a token for another account", token(nil, other.ID), false},
		{"a revoked token", revoked, false},
		{"the assistant", &Maker{Type: string(auth.ActorAssistant), ID: "conv_1", Name: "assistant", User: ops.ID}, false},
		{"an automation", &Maker{Type: string(auth.ActorAutomation), ID: "auto_1", Name: "nightly", User: ops.ID}, false},
		{"an add-on", &Maker{Type: string(auth.ActorAddon), ID: "addon_1", Name: "tuner"}, false},
		{"Racksail for someone", &Maker{Type: string(auth.ActorSystem), Name: "performance", User: ops.ID}, false},
	}
	ids := make([]store.ID, len(cases))
	sites := make([]store.ID, len(cases))
	for i, c := range cases {
		s := e.site(t, fmt.Sprintf("shop%d", i), map[string]any{"php": map[string]any{"workers": 6}})
		sites[i] = s.ID
		ids[i] = plant(t, e, e.scope, ComparisonSpec{Target: s.ID, Title: "Raise PHP workers", Source: SourceManual, MadeBy: c.by,
			Changes: []FieldChange{{Path: "php.workers", Before: json.RawMessage("4"), After: json.RawMessage("6")}}, Metrics: []string{mTimeP95}})
	}
	e.round(t)

	for i, c := range cases {
		cmp, err := Comparison.Get(ctx, e.Store, ids[i])
		if err != nil {
			t.Fatal(err)
		}
		workers := phpWorkers(t, e, sites[i])
		switch {
		case c.rolled && (cmp.Spec.RolledBack == nil || cmp.Status.Waiting || workers != 4):
			t.Errorf("%s: not rolled back: %+v %+v, %d workers", c.name, cmp.Spec.RolledBack, cmp.Status, workers)
		case !c.rolled && (cmp.Spec.RolledBack != nil || !cmp.Status.Waiting || workers != 6):
			t.Errorf("%s: rolled back without the access: %+v %+v, %d workers", c.name, cmp.Spec.RolledBack, cmp.Status, workers)
		}
	}

	// The rollback acted for the token's person, narrowed as the token was.
	list, _, err := e.Pipeline.List(ctx, changeset.ListQuery{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, cs := range list {
		if cs.Title != "Roll back: Raise PHP workers" || cs.Actor == nil || len(cs.Actor.Accounts) == 0 {
			continue
		}
		found = true
		if cs.Actor.Type != auth.ActorSystem || cs.Actor.User != ops.ID || !slices.Equal(cs.Actor.Limit, []string{"web.*", "performance.*"}) {
			t.Errorf("rolled back as %+v", cs.Actor)
		}
		for _, g := range cs.Actor.Grants {
			if g.Role != auth.RoleOwner || g.Scope != e.scope {
				t.Errorf("rolled back with %+v", g)
			}
		}
	}
	if !found {
		t.Error("no rollback narrowed to the token's account")
	}
}

// Only someone who may change a site records a change of its settings,
// whose rollback puts back what it says the site had: a token that may
// only measure can record a comparison, but not one of settings. What a
// token makes is recorded with what the token was narrowed to, which
// nobody leaves out, then or later.
func TestOnlyWhoMayChangeATargetRecordsItsChange(t *testing.T) {
	e := newEnv(t)
	s := e.site(t, "shop", map[string]any{"php": map[string]any{"workers": 6}})
	tokenOf := func(limit ...string) *auth.Actor {
		return &auth.Actor{Type: auth.ActorToken, ID: store.NewID("tok"), Name: "deploy", User: e.owner.ID, Source: auth.SourceAPI,
			Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: e.scope, Limit: limit}}, Limit: limit, Accounts: []store.ID{e.scope.ID}}
	}
	changes := []FieldChange{{Path: "php.workers", Before: json.RawMessage("4"), After: json.RawMessage("6")}}

	measures := tokenOf("performance.*")
	_, err := e.Submit(t, changeset.Request{Actor: measures, Changes: []changeset.Change{
		comparisonCreate(t, e.scope, ComparisonSpec{Target: s.ID, Title: "Raise PHP workers", Source: SourceManual, Changes: changes}),
	}})
	refusedWith(t, err, ErrNotChangeable.Code)
	e.MustApply(t, changeset.Request{Actor: measures, Changes: []changeset.Change{
		comparisonCreate(t, e.scope, ComparisonSpec{Target: s.ID, Title: "A deploy", Source: SourceManual}),
	}})

	// The token can't say it made the change without its narrowing.
	changer := tokenOf("web.*", "performance.*")
	_, err = e.Submit(t, changeset.Request{Actor: changer, Changes: []changeset.Change{
		comparisonCreate(t, e.scope, ComparisonSpec{Target: s.ID, Title: "Raise PHP workers", Source: SourceManual, Changes: changes,
			MadeBy: &Maker{Type: string(auth.ActorToken), ID: changer.ID, Name: changer.Name, User: e.owner.ID}}),
	}})
	refusedWith(t, err, ErrNotMaker.Code)
	e.MustApply(t, changeset.Request{Actor: changer, Changes: []changeset.Change{
		comparisonCreate(t, e.scope, ComparisonSpec{Target: s.ID, Title: "Raise PHP workers", Source: SourceManual, Changes: changes}),
	}})
	var made *comparisonObj
	for _, c := range e.comparisonsOf(t, s.ID) {
		if c.Spec.Title == "Raise PHP workers" {
			made = c
		}
	}
	if made == nil || made.Spec.MadeBy == nil {
		t.Fatalf("comparison: %+v", made)
	}
	if by := made.Spec.MadeBy; by.ID != changer.ID || by.User != e.owner.ID || !slices.Equal(by.Limit, changer.Limit) || !slices.Equal(by.Accounts, changer.Accounts) {
		t.Errorf("made by %+v", by)
	}
	spec := made.Spec
	spec.MadeBy = &Maker{Type: string(auth.ActorToken), ID: changer.ID, Name: changer.Name, User: e.owner.ID}
	_, err = e.Submit(t, changeset.Request{Actor: e.owner, Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Comparison.Name(), ID: made.ID, Spec: modulestest.JSON(t, spec)}}})
	refusedWith(t, err, i18n.ErrImmutable.Code)
}

// Auto-tune changes its target's settings on its own, as Racksail, so only
// someone who may change them can turn it on or let it change more: a
// token that may manage performance alone can make a profile, narrow
// auto-tune, turn it off, leave rules out or change the rest of the
// profile, but not turn it on, let it apply more rules, whether by naming
// them or by no longer leaving them out, raise its bounds or shorten its
// cooldown.
func TestOnlyWhoMayChangeATargetLetsAutoTuneChangeIt(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "shop", nil)
	tokenOf := func(limit ...string) *auth.Actor {
		return &auth.Actor{Type: auth.ActorToken, ID: store.NewID("tok"), Name: "deploy", User: e.owner.ID, Source: auth.SourceAPI,
			Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: e.scope, Limit: limit}}, Limit: limit, Accounts: []store.ID{e.scope.ID}}
	}
	measures, changer := tokenOf("performance.*"), tokenOf("web.*", "performance.*")
	id := store.NewID(Profile.Info().Prefix)
	create := func(actor *auth.Actor, at AutoTune) error {
		_, err := e.Submit(t, changeset.Request{Actor: actor, Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Profile.Name(), ID: id, Scope: e.scope,
			Spec: modulestest.JSON(t, ProfileSpec{Target: s.ID, AutoTune: at})}}})
		return err
	}
	update := func(actor *auth.Actor, change func(*ProfileSpec)) error {
		t.Helper()
		cur, err := Profile.Get(ctx, e.Store, id)
		if err != nil {
			t.Fatal(err)
		}
		spec := cur.Spec
		spec.AutoTune.Rules = slices.Clone(spec.AutoTune.Rules)
		change(&spec)
		_, err = e.Submit(t, changeset.Request{Actor: actor, Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Profile.Name(), ID: id, Spec: modulestest.JSON(t, spec)}}})
		return err
	}
	tune := func(at AutoTune) func(*ProfileSpec) { return func(p *ProfileSpec) { p.AutoTune = at } }
	denied := func(err error) bool {
		if err == nil {
			return false
		}
		e := i18n.From(err)
		return e.Code == ErrAutoTuneDenied.Code || slices.ContainsFunc(e.Fields, func(f i18n.FieldError) bool { return f.Code == ErrAutoTuneDenied.Code })
	}

	refusedWith(t, create(measures, AutoTune{Enabled: true}), ErrAutoTuneDenied.Code)
	narrow := AutoTune{Rules: []string{"opcache-off"}, MaxWorkers: 6, MaxOPcacheMB: 256, CooldownHours: 48}
	if err := create(measures, narrow); err != nil {
		t.Fatalf("a profile with auto-tune off: %v", err)
	}
	on := narrow
	on.Enabled = true
	refusedWith(t, update(measures, tune(on)), ErrAutoTuneDenied.Code)
	if err := update(changer, tune(on)); err != nil {
		t.Fatalf("turning auto-tune on with leave to change the site: %v", err)
	}

	for name, mutate := range map[string]func(*AutoTune){
		"every rule":                  func(a *AutoTune) { a.Rules = nil },
		"another rule":                func(a *AutoTune) { a.Rules = append(a.Rules, "php-workers-saturated") },
		"more workers":                func(a *AutoTune) { a.MaxWorkers = 8 },
		"the measured workers":        func(a *AutoTune) { a.MaxWorkers = 0 },
		"OPcache's default of 512":    func(a *AutoTune) { a.MaxOPcacheMB = 0 },
		"more connections":            func(a *AutoTune) { a.MaxConnections = 2000 },
		"the measured server memory":  func(a *AutoTune) { a.MaxMemoryMB = 4096 },
		"a shorter cooldown":          func(a *AutoTune) { a.CooldownHours = 12 },
		"the default cooldown of 24h": func(a *AutoTune) { a.CooldownHours = 0 },
	} {
		at := on
		at.Rules = slices.Clone(on.Rules)
		mutate(&at)
		if err := update(measures, tune(at)); !denied(err) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// What does no more is anyone's who may change the profile.
	for _, step := range []struct {
		name   string
		change func(*ProfileSpec)
	}{
		{"leaving a rule out", func(p *ProfileSpec) { p.Ignore = []string{"db-tmp-disk"} }},
		{"fewer workers", func(p *ProfileSpec) { p.AutoTune.MaxWorkers = 4 }},
		{"a longer cooldown", func(p *ProfileSpec) { p.AutoTune.CooldownHours = 72 }},
		{"fewer rules", func(p *ProfileSpec) { p.AutoTune.Rules = []string{"opcache-off"} }},
		{"turning it off", func(p *ProfileSpec) { p.AutoTune.Enabled = false }},
	} {
		if err := update(measures, step.change); err != nil {
			t.Errorf("%s: %v", step.name, err)
		}
	}
	// The server's admin turns it on again, letting it apply every rule
	// but one the profile leaves out, which then makes no suggestion.
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Profile.Name(), ID: id,
		Spec: modulestest.JSON(t, ProfileSpec{Target: s.ID, Ignore: []string{"php-workers-saturated"}, AutoTune: AutoTune{Enabled: true}})}}})

	// No longer leaving the rule out lets auto-tune apply it, as does
	// naming it alone in place of every other rule.
	for name, change := range map[string]func(*ProfileSpec){
		"no longer leaving it out":     func(p *ProfileSpec) { p.Ignore = nil },
		"another rule left out":        func(p *ProfileSpec) { p.Ignore = []string{"opcache-off"} },
		"naming it alone in its place": func(p *ProfileSpec) { p.Ignore, p.AutoTune.Rules = nil, []string{"php-workers-saturated"} },
	} {
		if err := update(measures, change); !denied(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Leaving more out is anyone's, as is no longer leaving out a rule
	// auto-tune may not apply, whether it can't apply any rule's on its
	// own or the profile doesn't name it.
	for _, step := range []struct {
		name   string
		change func(*ProfileSpec)
	}{
		{"leaving more out", func(p *ProfileSpec) { p.Ignore = append(p.Ignore, "slow-requests", "opcache-keys-full") }},
		{"no longer leaving out what isn't auto-tuned", func(p *ProfileSpec) { p.Ignore = []string{"php-workers-saturated", "opcache-keys-full"} }},
		{"fewer rules", func(p *ProfileSpec) { p.AutoTune.Rules = []string{"opcache-off"} }},
		{"no longer leaving out rules it doesn't name", func(p *ProfileSpec) { p.Ignore = nil }},
	} {
		if err := update(measures, step.change); err != nil {
			t.Errorf("%s: %v", step.name, err)
		}
	}
	if err := update(changer, func(p *ProfileSpec) { p.AutoTune.Rules = nil }); err != nil {
		t.Errorf("letting it apply every rule with leave to change the site: %v", err)
	}
	if got, _ := Profile.Get(ctx, e.Store, id); got == nil || len(got.Spec.Ignore) != 0 || len(got.Spec.AutoTune.Rules) != 0 || !got.Spec.AutoTune.Enabled {
		t.Errorf("profile: %+v", got)
	}
}

// What an object cache records of its site's settings, which removing it
// puts back, is Racksail's alone: a change of the cache that says
// otherwise keeps what the cache recorded, as does one that leaves it out.
// Removing a cache puts back only what a cache sets, whatever a record
// written before this was checked holds.
func TestObjectCacheKeepsWhatItRecorded(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.site(t, "app", map[string]any{"framework": "laravel", "env": map[string]any{"APP_ENV": "production", "CACHE_STORE": "file"},
		"php": map[string]any{"extensions": []string{"intl"}}})
	req, err := objectCacheRequest(ctx, e.Store, s.ID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, req)
	caches, err := listIndexed(ctx, e.Store, ObjectCache, "site", string(s.ID))
	if err != nil || len(caches) != 1 {
		t.Fatalf("caches: %v, %v", caches, err)
	}
	id := caches[0].ID
	recordOf := func() map[string]json.RawMessage {
		t.Helper()
		c, err := ObjectCache.Get(ctx, e.Store, id)
		if err != nil {
			t.Fatal(err)
		}
		return c.Spec.Previous
	}
	recorded := recordOf()
	if string(recorded["env.CACHE_STORE"]) != `"file"` || len(recorded["php.extensions"]) == 0 {
		t.Fatalf("recorded %v", recorded)
	}
	same := func(a, b json.RawMessage) bool { return string(a) == string(b) }
	planted := map[string]json.RawMessage{
		"env.CACHE_STORE": json.RawMessage(`"planted"`), "env.APP_KEY": json.RawMessage(`"base64:planted"`),
		"env.APP_DEBUG": json.RawMessage(`"true"`),
	}
	change := func(memoryMB int, previous map[string]json.RawMessage) {
		t.Helper()
		c, err := ObjectCache.Get(ctx, e.Store, id)
		if err != nil {
			t.Fatal(err)
		}
		spec := c.Spec
		spec.MemoryMB, spec.Previous = memoryMB, previous
		e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: ObjectCache.Name(), ID: id, Spec: modulestest.JSON(t, spec)}}})
	}
	change(128, planted)
	if got := recordOf(); !maps.EqualFunc(got, recorded, same) {
		t.Errorf("a change that says what the site had: %v; want %v", got, recorded)
	}
	change(96, nil)
	if got := recordOf(); !maps.EqualFunc(got, recorded, same) {
		t.Errorf("a change that leaves it out: %v; want %v", got, recorded)
	}

	// A record written before this was checked.
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, id)
		if err != nil {
			return err
		}
		c, err := ObjectCache.Decode(r)
		if err != nil {
			return err
		}
		spec := c.Spec
		spec.Previous = maps.Clone(recorded)
		spec.Previous["env.APP_KEY"], spec.Previous["env.APP_DEBUG"] = planted["env.APP_KEY"], planted["env.APP_DEBUG"]
		r.Spec = modulestest.JSON(t, spec)
		return tx.Update(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: ObjectCache.Name(), ID: id}}})
	doc := siteDoc(t, e, s.ID)
	if valueAt(doc, "env.CACHE_STORE") != `"file"` || valueAt(doc, "env.REDIS_HOST") != "" || valueAt(doc, "php.extensions") != `["intl"]` {
		t.Errorf("the site wasn't put back: %v", doc)
	}
	if valueAt(doc, "env.APP_KEY") != "" || valueAt(doc, "env.APP_DEBUG") != "" {
		t.Errorf("removing the cache gave the site what its record was planted with: %v", doc)
	}
}

// Seeing a site isn't seeing its performance: the suggestions of every
// target the actor may see leave out the accounts where they may see sites
// but not performance, and with nothing else to show, are refused.
func TestSuggestionsLeaveOutTargetsWhosePerformanceIsHidden(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	other, theirSite, _ := otherAccount(t, e)
	mine := e.site(t, "mine", nil)
	sitesOnly := auth.Grant{Role: auth.RoleOwner, Scope: other, Limit: []string{"web.*"}}
	both := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "both", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: e.scope}, sitesOnly}}
	got, err := e.m.readableTargets(auth.WithActor(ctx, both), e.Services, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, mine.ID) || slices.Contains(got, theirSite) {
		t.Errorf("targets %v; want %s and not %s", got, mine.ID, theirSite)
	}
	got, err = e.m.readableTargets(auth.WithActor(ctx, both), e.Services, "", other.ID, kindSite)
	refusedWith(t, err, i18n.ErrForbidden.Code)
	if len(got) != 0 {
		t.Errorf("their targets: %v", got)
	}

	theirs := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "theirs", Source: auth.SourceUI, Grants: []auth.Grant{sitesOnly}}
	_, err = e.m.readableTargets(auth.WithActor(ctx, theirs), e.Services, "", "", "")
	refusedWith(t, err, i18n.ErrForbidden.Code)
	_, err = e.m.readableTargets(auth.WithActor(ctx, theirs), e.Services, theirSite, "", "")
	refusedWith(t, err, i18n.ErrForbidden.Code)
}

// What Racksail does on its own with an account's resources, removing
// what it kept of deleted targets and running scheduled image
// optimizations, it does as that account's owner, in a change set of the
// account's own: never with the whole server's access.
func TestRacksailActsWithinEachAccount(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	other, theirSite, theirCache := otherAccount(t, e)
	mine := e.site(t, "mine", nil)
	for _, p := range []struct {
		scope store.Scope
		site  store.ID
	}{{e.scope, mine.ID}, {other, theirSite}} {
		e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Profile.Name(), Scope: p.scope,
			Spec: modulestest.JSON(t, ProfileSpec{Target: p.site})}}})
	}
	// Deleted while the module is off, so a round finds what is left.
	e.TurnOff(t, moduleID)
	for _, id := range []store.ID{mine.ID, theirSite} {
		e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: kindSite, ID: id}}})
	}
	e.TurnOn(t, moduleID)
	photos := e.site(t, "photos", map[string]any{"framework": "wordpress"})
	e.uploads(t, "photos", "a.jpg")
	req, err := imagesRequest(ctx, e.Store, photos.ID, ImageOptimizationSpec{Schedule: "daily"})
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, req)
	e.clock.Add(25 * time.Hour)
	e.round(t)

	for _, id := range []store.ID{mine.ID, theirSite} {
		if left, err := listIndexed(ctx, e.Store, Profile, "target", string(id)); err != nil || len(left) != 0 {
			t.Errorf("the profile of %s is left: %v, %v", id, left, err)
		}
	}
	if r, err := e.Store.Get(ctx, theirCache); err == nil && !r.Deleted() {
		t.Error("the object cache of their deleted site is left")
	}
	list, _, err := e.Pipeline.List(ctx, changeset.ListQuery{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	as := map[string][]store.Scope{}
	for _, cs := range list {
		if cs.Actor == nil || cs.Actor.Type != auth.ActorSystem || cs.Title == "" {
			continue
		}
		switch cs.Title {
		case "Remove what performance kept of what was deleted", "Optimize images on schedule":
		default:
			continue
		}
		if len(cs.Actor.Grants) != 1 || cs.Actor.Grants[0].Role != auth.RoleOwner {
			t.Errorf("%s as %+v", cs.Title, cs.Actor.Grants)
			continue
		}
		as[cs.Title] = append(as[cs.Title], cs.Actor.Grants[0].Scope)
	}
	if got := as["Remove what performance kept of what was deleted"]; len(got) != 2 || !slices.Contains(got, e.scope) || !slices.Contains(got, other) {
		t.Errorf("leftovers removed as the owners of %v", got)
	}
	if got := as["Optimize images on schedule"]; len(got) != 1 || got[0] != e.scope {
		t.Errorf("images optimized on schedule as the owners of %v", got)
	}
}
