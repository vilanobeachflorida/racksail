package builder

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// ownerOf is a person who runs one account, as its customer does.
func ownerOf(scope store.Scope) *auth.Actor {
	return &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "customer", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: scope}}}
}

func slugOf(t *testing.T, e *modulestest.Env, scope store.Scope) string {
	t.Helper()
	acct, err := account.Kind.Get(context.Background(), e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	return acct.Spec.Slug
}

func denied(err error) bool {
	return err != nil && strings.Contains(err.Error(), "Only an admin, or the module a build is made for")
}

// An account's people make and change the recipes of their account, but
// what restarts on them and what checks them only an admin, or the module
// a recipe is made for, sets: otherwise a customer could have the agent
// restart other customers' services or the platform's, and have the panel
// probe any address.
func TestAccountsSetNoRestartsOrChecksThemselves(t *testing.T) {
	m := newModule()
	e := newEnv(t, m)
	scope := e.Account(t)
	owner := ownerOf(scope)
	create := func(actor *auth.Actor, spec RecipeSpec) (store.ID, error) {
		id := store.NewID(Recipe.Info().Prefix)
		_, err := e.Submit(t, changeset.Request{Actor: actor, Title: "Build", Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: Recipe.Name(), ID: id, Scope: scope, Spec: modulestest.JSON(t, spec),
		}}})
		return id, err
	}
	other := "racksail-site-" + "someone-www.service"
	for name, spec := range map[string]RecipeSpec{
		"restarts": {Runtime: PHP, Version: "8.4", Restart: []string{other}},
		"checks":   {Runtime: PHP, Version: "8.4", Checks: []reconcile.HealthCheck{{Name: "metadata", Type: reconcile.CheckTCP, Target: "169.254.169.254:80"}}},
	} {
		if _, err := create(owner, spec); !denied(err) {
			t.Errorf("a customer's recipe with %s: %v", name, err)
		}
	}
	// What builds is theirs to choose.
	id, err := create(owner, RecipeSpec{Runtime: PHP, Version: "8.4", Extensions: []RecipeExtension{{Name: "intl"}}})
	if err != nil {
		t.Fatalf("a customer's own recipe: %v", err)
	}
	e.Settle(t)
	if getRecipe(t, e, id).Status.Phase != store.PhaseReady {
		t.Fatalf("status: %+v", getRecipe(t, e, id).Status)
	}
	update := func(actor *auth.Actor, spec RecipeSpec) error {
		_, err := e.Submit(t, changeset.Request{Actor: actor, Title: "Change the build", Changes: []changeset.Change{{
			Op: changeset.OpUpdate, Kind: Recipe.Name(), ID: id, Spec: modulestest.JSON(t, spec),
		}}})
		return err
	}
	if err := update(owner, RecipeSpec{Runtime: PHP, Version: "8.4", Extensions: []RecipeExtension{{Name: "intl"}}, Restart: []string{other}}); !denied(err) {
		t.Errorf("a customer adding restarts: %v", err)
	}
	// An admin may, and the customer then changes the rest, keeping them.
	own := "racksail-site-" + slugOf(t, e, scope) + "-www.service"
	withUses := RecipeSpec{Runtime: PHP, Version: "8.4", Extensions: []RecipeExtension{{Name: "intl"}}, Restart: []string{own},
		Checks: []reconcile.HealthCheck{{Name: "php", Type: reconcile.CheckUnit, Target: own}}}
	startUnit(t, e.Machine, own, system.AccountSlice(slugOf(t, e, scope)))
	if err := update(e.Admin, withUses); err != nil {
		t.Fatalf("an admin setting restarts: %v", err)
	}
	e.Settle(t)
	withUses.Extensions = append(withUses.Extensions, RecipeExtension{Name: "gd"})
	if err := update(owner, withUses); err != nil {
		t.Errorf("a customer changing the extensions of a recipe with restarts: %v", err)
	}
	e.Settle(t)
	if obj := getRecipe(t, e, id); obj.Status.Phase != store.PhaseReady || obj.Status.Active.Hash != obj.Spec.Hash() || !restarted(e.Machine, own) {
		t.Errorf("after the customer's change: %+v", obj.Status)
	}
	withUses.Restart, withUses.Checks = nil, nil
	if err := update(owner, withUses); !denied(err) {
		t.Errorf("a customer removing restarts and checks: %v", err)
	}
}

// A recipe of an account restarts only the account's own services, even
// when an admin listed another's: the switch fails before anything moves.
func TestAccountRecipesRestartOnlyTheirOwnServices(t *testing.T) {
	m := newModule()
	e := newEnv(t, m)
	scope := e.Account(t)
	theirs := "racksail-site-zzzother-www.service"
	startUnit(t, e.Machine, theirs, "racksail-accounts-zzzother.slice")
	id := store.NewID(Recipe.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Build", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Recipe.Name(), ID: id, Scope: scope,
		Spec: modulestest.JSON(t, RecipeSpec{Runtime: PHP, Version: "8.3", Restart: []string{theirs}}),
	}}})
	e.Settle(t)
	obj := getRecipe(t, e, id)
	if obj.Status.Active != nil || linkTarget(t, e, id) != "" || !strings.Contains(obj.Status.Message, "doesn't run in racksail-accounts-") {
		t.Fatalf("status: %+v", obj.Status)
	}
	for _, c := range e.Machine.Calls() {
		if c.Area == "units" && c.Op == "restart" && c.Target == theirs {
			t.Error("another account's service was restarted")
		}
	}
}

// siteSpec is a site of the fake web module: its PHP and the extensions
// it asks for.
type siteSpec struct {
	PHP        string   `json:"php"`
	Extensions []string `json:"extensions,omitempty"`
}

type siteStatus struct {
	store.Status
}

var siteKind = store.Define[siteSpec, siteStatus](store.KindInfo{
	Name: "web.site", Prefix: "site", Scope: store.ScopeAccount, Title: "Site", Plural: "sites", Description: "A site, as the builder's tests keep one.",
})

const fakeWebManifest = `id: web
name: Web
description: Keeps sites in the builder's tests, which ask for their PHP through builder.runtimes.
version: 0.0.0
license: AGPL-3.0-or-later
category: hosting
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 0, activeMemoryMB: 0, diskMB: 0}
upstream: []
`

// fakeWeb asks the builder for each site's PHP as the web module does:
// its hooks add what builder.runtimes answers to the site's change sets,
// with the site's service to restart and a check of it.
type fakeWeb struct{ modules.Base }

func (fakeWeb) Kinds() []store.Kind { return []store.Kind{siteKind} }

func (fakeWeb) Hooks(svc *modules.Services) []hooks.Registration {
	slug := func(ctx context.Context, rd store.Reader, scope store.Scope) string {
		acct, err := account.Kind.Get(ctx, rd, scope.ID)
		if err != nil {
			return ""
		}
		return acct.Spec.Slug
	}
	ensure := func(ctx context.Context, c *hooks.Context) error {
		builds, err := capabilities.Runtimes.Get(svc.Capabilities)
		if err != nil {
			return err
		}
		rd, _ := store.ReaderFrom(ctx)
		for _, i := range c.Changes {
			site := c.ChangeSet.Changes[i]
			var spec siteSpec
			if err := json.Unmarshal(site.After, &spec); err != nil {
				return err
			}
			unit := "racksail-site-" + slug(ctx, rd, site.Scope) + "-www.service"
			req := capabilities.RuntimeRequest{
				Owner: capabilities.Owner{ID: site.ID, Kind: site.Kind, Scope: site.Scope}, Name: "php",
				Recipe:  capabilities.RuntimeRecipe{Runtime: PHP, Version: spec.PHP},
				Restart: []string{unit},
				Checks:  []reconcile.HealthCheck{{Name: "php", Type: reconcile.CheckUnit, Target: unit}},
			}
			for _, x := range spec.Extensions {
				req.Recipe.Extensions = append(req.Recipe.Extensions, capabilities.RuntimeExtension{Name: x})
			}
			plan, err := builds.Ensure(ctx, rd, req)
			if err != nil {
				return err
			}
			if err := capabilities.Contribute(c.ChangeSet, plan.Changes); err != nil {
				return err
			}
		}
		return nil
	}
	release := func(ctx context.Context, c *hooks.Context) error {
		builds, err := capabilities.Runtimes.Get(svc.Capabilities)
		if err != nil {
			return err
		}
		rd, _ := store.ReaderFrom(ctx)
		for _, i := range c.Changes {
			site := c.ChangeSet.Changes[i]
			changes, err := builds.Release(ctx, rd, capabilities.Owner{ID: site.ID, Kind: site.Kind, Scope: site.Scope})
			if err != nil {
				return err
			}
			if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
				return err
			}
		}
		return nil
	}
	reg := func(op string, fn func(context.Context, *hooks.Context) error) hooks.Registration {
		return hooks.Registration{Point: hooks.KindPoint(siteKind.Name(), op, changeset.StagePlan), Kind: hooks.Modify, Owner: "module:web", Failure: hooks.Block, OnModify: fn}
	}
	return []hooks.Registration{reg("create", ensure), reg("update", ensure), reg("delete", release)}
}

// A site's own module asks for its build through builder.runtimes, with
// the site's service to restart and its check, which the customer's change
// of the site carries; undoing it puts the recipe back as it was.
func TestSitesAskForTheirBuildsThroughTheirModule(t *testing.T) {
	m := newModule()
	e := modulestest.New(t, modulestest.Options{}, modulestest.StandIn("network"), fakeWeb{Base: modules.NewBase([]byte(fakeWebManifest))}, m)
	e.TurnOn(t, "builder")
	scope := e.Account(t)
	owner := ownerOf(scope)
	unit := "racksail-site-" + slugOf(t, e, scope) + "-www.service"
	startUnit(t, e.Machine, unit, system.AccountSlice(slugOf(t, e, scope)))
	site := store.NewID(siteKind.Info().Prefix)
	if _, err := e.Submit(t, changeset.Request{Actor: owner, Title: "New site", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: siteKind.Name(), ID: site, Scope: scope, Spec: modulestest.JSON(t, siteSpec{PHP: "8.4", Extensions: []string{"intl"}}),
	}}}); err != nil {
		t.Fatalf("a customer's new site: %v", err)
	}
	e.Settle(t)
	owned, err := capabilities.OwnedBy(context.Background(), e.Store, Recipe.Name(), site)
	if err != nil || len(owned) != 1 {
		t.Fatalf("the site's recipes: %v, %v", owned, err)
	}
	id := owned[0].ID
	first := getRecipe(t, e, id)
	if first.Status.Phase != store.PhaseReady || first.Status.Active == nil || len(first.Spec.Restart) != 1 {
		t.Fatalf("the site's recipe: %+v %+v", first.Spec, first.Status)
	}
	e.Machine.ResetCalls()
	cs, err := e.Submit(t, changeset.Request{Actor: owner, Title: "Add redis", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: siteKind.Name(), ID: site, Spec: modulestest.JSON(t, siteSpec{PHP: "8.4", Extensions: []string{"intl", "redis"}}),
	}}})
	if err != nil {
		t.Fatalf("a customer changing the site's extensions: %v", err)
	}
	e.Settle(t)
	second := getRecipe(t, e, id)
	if second.Status.Active == nil || second.Status.Active.Hash == first.Status.Active.Hash || second.Status.Previous == nil {
		t.Fatalf("after the change: %+v", second.Status)
	}
	if !restarted(e.Machine, unit) {
		t.Error("the site's service didn't restart on its new build")
	}
	if _, err := e.Pipeline.Undo(context.Background(), changeset.UndoRequest{Actor: owner, ChangeSet: cs.ID}); err != nil {
		t.Fatalf("the customer undoing the change: %v", err)
	}
	e.Settle(t)
	if back := getRecipe(t, e, id); back.Status.Active == nil || back.Status.Active.Hash != first.Status.Active.Hash {
		t.Errorf("after the undo: %+v", back.Status.Active)
	}
	if _, err := e.Submit(t, changeset.Request{Actor: owner, Title: "Remove the site", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: siteKind.Name(), ID: site}}}); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if left, err := capabilities.OwnedBy(context.Background(), e.Store, Recipe.Name(), site); err != nil || len(left) != 0 {
		t.Errorf("the site's recipes outlived it: %v, %v", left, err)
	}
}

// The hook judges only what restarts and what checks, and only on
// accounts' recipes.
func TestUsesCheck(t *testing.T) {
	raw := func(s RecipeSpec) json.RawMessage { data, _ := json.Marshal(s); return data }
	acct := store.AccountScope(store.NewID("acct"))
	plain := RecipeSpec{Runtime: PHP, Version: "8.4"}
	with := RecipeSpec{Runtime: PHP, Version: "8.4", Restart: []string{"racksail-site-a-www.service"}}
	customer := ownerOf(acct)
	cases := []struct {
		name   string
		change changeset.ResourceChange
		actor  *auth.Actor
		ok     bool
	}{
		{"nothing of the sort", changeset.ResourceChange{Op: changeset.OpCreate, Scope: acct, After: raw(plain), Source: changeset.RequestSource}, customer, true},
		{"a customer's", changeset.ResourceChange{Op: changeset.OpCreate, Scope: acct, After: raw(with), Source: changeset.RequestSource}, customer, false},
		{"a module's", changeset.ResourceChange{Op: changeset.OpCreate, Scope: acct, After: raw(with), Source: changeset.Source{Type: hooks.OwnerModule, Name: "web"}}, customer, true},
		{"an add-on's", changeset.ResourceChange{Op: changeset.OpCreate, Scope: acct, After: raw(with), Source: changeset.Source{Type: hooks.OwnerAddon, Name: "x"}}, customer, false},
		{"kept", changeset.ResourceChange{Op: changeset.OpUpdate, Scope: acct, Before: raw(with), After: raw(with), Source: changeset.RequestSource}, customer, true},
		{"the server's", changeset.ResourceChange{Op: changeset.OpCreate, Scope: store.ServerScope(), After: raw(with), Source: changeset.RequestSource}, customer, true},
		{"an admin's", changeset.ResourceChange{Op: changeset.OpCreate, Scope: acct, After: raw(with), Source: changeset.RequestSource}, auth.System("tests"), true},
	}
	for _, c := range cases {
		change := c.change
		change.Kind = Recipe.Name()
		cs := &changeset.ChangeSet{Changes: []changeset.ResourceChange{change}}
		err := checkUses(context.Background(), nil, &hooks.Context{Actor: c.actor, ChangeSet: cs, Change: &cs.Changes[0]})
		if (err == nil) != c.ok || (err != nil && !ErrUsesAdminOnly.Is(err)) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// A hook that rewrote the person's change is judged as its own.
	change := changeset.ResourceChange{Op: changeset.OpUpdate, Kind: Recipe.Name(), Scope: acct, Before: raw(plain), After: raw(with), Source: changeset.RequestSource}
	asked := change
	asked.After = raw(plain)
	for _, typ := range []string{hooks.OwnerModule, hooks.OwnerAddon} {
		cs := &changeset.ChangeSet{Changes: []changeset.ResourceChange{change}, Contributions: []changeset.Contribution{{Source: changeset.Source{Type: typ, Name: "x"}, Changes: []int{0}}}}
		err := checkUses(context.Background(), nil, &hooks.Context{Actor: customer, ChangeSet: cs, Change: &cs.Changes[0], Requested: &asked})
		if (err == nil) != (typ == hooks.OwnerModule) {
			t.Errorf("rewritten by a %s: %v", typ, err)
		}
	}
	if code := i18n.CodeOf(ErrUsesAdminOnly.New()); code != "builder.uses_admin_only" {
		t.Errorf("code %s", code)
	}
}
