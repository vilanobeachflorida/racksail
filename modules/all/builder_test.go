package all

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/builder"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// The web module simulates systemd-run for the units it starts. With it
// linked in, as it is in the product, builds still run as their script
// would and leave a bundle sites can run.
func TestBuildsRunWithTheWebModule(t *testing.T) {
	ctx := context.Background()
	e := modulestest.New(t, modulestest.Options{},
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall())), web.New(), builder.New())
	e.TurnOn(t, "web")
	e.TurnOn(t, "builder")
	id := store.NewID(builder.Recipe.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Build", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: builder.Recipe.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, builder.RecipeSpec{Runtime: builder.PHP, Version: "8.4.26", Extensions: []builder.RecipeExtension{{Name: "intl"}, {Name: "redis", Version: "6.3.0"}}}),
	}}})
	e.Settle(t)
	obj, err := builder.Recipe.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if obj.Status.Phase != store.PhaseReady || obj.Status.Active == nil {
		t.Fatalf("status: %+v", obj.Status)
	}
	if info, err := e.Machine.Backend().Files.Stat(ctx, builder.LinkPath(id)); err != nil || info.Target != builder.BundlePath(obj.Spec.Hash()) {
		t.Errorf("link -> %+v %v", info, err)
	}
	list, _, err := e.Queue.List(ctx, jobs.Filter{Type: builder.BuildJob, Resource: id, Limit: 10})
	if err != nil || len(list) == 0 {
		t.Fatalf("no build job: %v", err)
	}
	lines, err := e.Queue.Logs(ctx, list[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	for _, l := range lines {
		log.WriteString(l.Message + "\n")
	}
	for _, want := range []string{"==> Configuring PHP 8.4.26", "==> Done"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the build's log lacks %q:\n%s", want, log.String())
		}
	}
}

// builderSites is a panel with web hosting and the builder, an account
// whose Linux user is on the server, and the reconcile queue running.
func builderSites(t *testing.T) (*modulestest.Env, store.Scope, string) {
	t.Helper()
	ctx := context.Background()
	addrs := capabilitiestest.NewAddresses()
	e := modulestest.New(t, modulestest.Options{},
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall()), capabilities.Addresses.Provide(addrs)),
		web.New(), builder.New())
	running(t, e)
	e.TurnOn(t, "web")
	e.TurnOn(t, "builder")
	scope := e.Account(t)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := account.Steps(acct.Spec, system.AccountUIDMin+1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Execute(ctx, e.Agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	return e, scope, acct.Spec.Slug
}

// recipesOf lists the recipes made for an owner.
func recipesOf(t *testing.T, e *modulestest.Env, owner store.ID) []*store.Object[builder.RecipeSpec, builder.RecipeStatus] {
	t.Helper()
	list, _, err := builder.Recipe.List(context.Background(), e.Store, store.Query{Kind: builder.Recipe.Name(), Labels: map[string]string{capabilities.OwnerLabel: string(owner)}, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var out []*store.Object[builder.RecipeSpec, builder.RecipeStatus]
	for _, r := range list {
		if !r.Deleted() {
			out = append(out, r)
		}
	}
	return out
}

// until waits for what the modules do in the background.
func until(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A site whose runtime the builder makes runs PHP from the link of the
// recipe made for it: the recipe has the extensions every PHP site gets
// and those the site asks for, the site waits for its first build and
// starts on it, changing its extensions builds again and switches the
// site to the new build, a build its PHP doesn't start on is switched
// back from, and the recipe goes with the site.
func TestSitesRunOnTheBuildsTheBuilderMakes(t *testing.T) {
	ctx := context.Background()
	e, scope, slug := builderSites(t)
	site := store.NewID(web.Site.Info().Prefix)
	spec := web.SiteSpec{Name: "shop", Stack: web.StackPHP, AlwaysOn: true,
		Runtime: web.RuntimeRef{Version: "8.4", Builder: true}, PHP: web.PHPSettings{Extensions: []string{"redis"}}}
	e.MustApply(t, changeset.Request{Title: "Create shop", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: web.Site.Name(), ID: site, Scope: scope, Spec: modulestest.JSON(t, spec),
	}}})
	e.Settle(t)
	recipes := recipesOf(t, e, site)
	if len(recipes) != 1 || recipes[0].Labels[builder.RuntimeLabel] != "php" || recipes[0].Scope != scope {
		t.Fatalf("the recipes made for the site: %+v", recipes)
	}
	r := recipes[0]
	var names []string
	for _, x := range r.Spec.Extensions {
		names = append(names, x.Name)
	}
	for _, want := range []string{"mysqli", "pdo_mysql", "intl", "opcache", "redis"} {
		if !slices.Contains(names, want) {
			t.Errorf("the recipe lacks %s: %v", want, names)
		}
	}
	unit := "racksail-site-" + slug + "-shop.service"
	if !slices.Contains(r.Spec.Restart, unit) || len(r.Spec.Checks) == 0 {
		t.Errorf("the recipe restarts %v and checks %+v", r.Spec.Restart, r.Spec.Checks)
	}
	status := func() *store.Object[web.SiteSpec, web.SiteStatus] {
		t.Helper()
		s, err := web.Site.Get(ctx, e.Store, site)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	until(t, "the site to run on its first build", func() bool {
		s := status()
		return s.Status.Phase == store.PhaseReady && s.Status.Runtime != nil && s.Status.Runtime.Active != ""
	})
	link := builder.LinkPath(r.ID)
	s := status()
	if s.Status.Runtime.Recipe != r.ID || s.Status.Runtime.Path != link {
		t.Fatalf("the site's runtime: %+v", s.Status.Runtime)
	}
	content, err := e.Machine.Backend().Files.ReadFile(ctx, "/etc/systemd/system/"+unit, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "ExecStart="+link+"/sbin/php-fpm") {
		t.Errorf("the site's PHP doesn't run from the recipe's link:\n%s", content)
	}
	e.RequireUnit(t, unit, "active")
	first := s.Status.Runtime.Active

	// Another extension builds again and switches the site.
	change := func(title string, edit func(*web.SiteSpec)) {
		t.Helper()
		s := status()
		next := s.Spec
		edit(&next)
		e.MustApply(t, changeset.Request{Title: title, Changes: []changeset.Change{{
			Op: changeset.OpUpdate, Kind: web.Site.Name(), ID: site, Revision: s.Revision, Spec: modulestest.JSON(t, next),
		}}})
		e.Settle(t)
	}
	change("Add imagick", func(s *web.SiteSpec) { s.PHP.Extensions = append(s.PHP.Extensions, "imagick") })
	until(t, "the site to switch to the new build", func() bool {
		rt := status().Status.Runtime
		return rt != nil && rt.Active != first && rt.Active == rt.Build
	})
	second := status().Status.Runtime.Active
	if info, err := e.Machine.Backend().Files.Stat(ctx, link); err != nil || info.Target != builder.BundlePath(second) {
		t.Fatalf("the link leads to %+v %v", info, err)
	}

	// PHP that doesn't start on a new build leaves the site on the one
	// before.
	e.Machine.FailNext("units.restart", unit, errors.New("php-fpm: unable to load dynamic library apcu.so"))
	change("Add apcu", func(s *web.SiteSpec) { s.PHP.Extensions = append(s.PHP.Extensions, "apcu") })
	until(t, "the switch to be rolled back", func() bool {
		rs := recipesOf(t, e, site)
		return len(rs) == 1 && rs[0].Status.Failed != nil && rs[0].Status.Failed.SwitchedBack
	})
	if info, err := e.Machine.Backend().Files.Stat(ctx, link); err != nil || info.Target != builder.BundlePath(second) {
		t.Fatalf("after the failed switch the link leads to %+v %v", info, err)
	}
	until(t, "the site to say it runs on the build before", func() bool {
		rt := status().Status.Runtime
		return rt != nil && rt.Active == second && rt.Build != second
	})
	e.RequireUnit(t, unit, "active")

	// The recipe goes with the site, and not before.
	_, err = e.Submit(t, changeset.Request{Title: "Delete the recipe", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: builder.Recipe.Name(), ID: r.ID}}})
	if !builder.ErrOwnedRecipe.Is(err) {
		t.Fatalf("deleting the recipe the site runs on: %v", err)
	}
	e.MustApply(t, changeset.Request{Title: "Delete shop", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: web.Site.Name(), ID: site}}})
	e.Settle(t)
	if rs := recipesOf(t, e, site); len(rs) != 0 {
		t.Errorf("the site's recipes stayed: %+v", rs)
	}
}

// While the builder is off, a site can't ask it for another build, or a
// first one, and its other settings still change, its services running
// from the build it has; a site deleted meanwhile has its recipe removed
// once the builder is on again.
func TestSiteBuildsWhileTheBuilderIsOff(t *testing.T) {
	ctx := context.Background()
	e, scope, _ := builderSites(t)
	site := store.NewID(web.Site.Info().Prefix)
	spec := web.SiteSpec{Name: "blog", Stack: web.StackPHP, Runtime: web.RuntimeRef{Version: "8.4", Builder: true}}
	e.MustApply(t, changeset.Request{Title: "Create blog", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: web.Site.Name(), ID: site, Scope: scope, Spec: modulestest.JSON(t, spec),
	}}})
	e.Settle(t)
	if len(recipesOf(t, e, site)) != 1 {
		t.Fatal("no recipe was made for the site")
	}
	until(t, "the site to run on its first build", func() bool {
		s, err := web.Site.Get(ctx, e.Store, site)
		return err == nil && s.Status.Runtime != nil && s.Status.Runtime.Active != ""
	})
	e.TurnOff(t, "builder")
	refused := func(title string, err error) {
		t.Helper()
		if !i18n.ErrInvalid.Is(err) || !slices.ContainsFunc(i18n.From(err).Fields, func(f i18n.FieldError) bool { return f.Path == "spec.runtime.builder" }) {
			t.Fatalf("%s with the builder off: %v", title, err)
		}
	}
	other := web.SiteSpec{Name: "shop", Stack: web.StackPHP, Runtime: web.RuntimeRef{Version: "8.4", Builder: true}}
	_, err := e.Submit(t, changeset.Request{Title: "Create shop", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: web.Site.Name(), Scope: scope, Spec: modulestest.JSON(t, other),
	}}})
	refused("a new site asked for a build", err)
	cur, err := web.Site.Get(ctx, e.Store, site)
	if err != nil {
		t.Fatal(err)
	}
	more := cur.Spec
	more.PHP.Extensions = []string{"redis"}
	_, err = e.Submit(t, changeset.Request{Title: "Add redis", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: web.Site.Name(), ID: site, Spec: modulestest.JSON(t, more),
	}}})
	refused("a site asked for another build", err)
	idle := cur.Spec
	idle.IdleMinutes = 30
	e.MustApply(t, changeset.Request{Title: "Sleep later", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: web.Site.Name(), ID: site, Spec: modulestest.JSON(t, idle),
	}}})
	e.Settle(t)
	until(t, "the site to take its new settings", func() bool {
		s, err := web.Site.Get(ctx, e.Store, site)
		return err == nil && s.Status.ObservedGeneration == s.Generation && s.Status.Phase == store.PhaseReady
	})

	e.MustApply(t, changeset.Request{Title: "Delete blog", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: web.Site.Name(), ID: site}}})
	e.Settle(t)
	if len(recipesOf(t, e, site)) != 1 {
		t.Fatal("the recipe went while the builder was off")
	}
	e.TurnOn(t, "builder")
	until(t, "the recipe of the deleted site to go", func() bool { return len(recipesOf(t, e, site)) == 0 })
}

// The builder turns itself on for what needs a custom build, as a catalog
// item does: the change set that turns it on makes the recipe after it.
func TestTheBuilderTurnsItselfOn(t *testing.T) {
	ctx := context.Background()
	e := modulestest.New(t, modulestest.Options{},
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall())), web.New(), builder.New())
	e.TurnOn(t, "web")
	b, ok := e.Registry.Get("builder")
	if !ok || !b.Manifest().OnDemand {
		t.Fatal("the builder doesn't turn itself on")
	}
	req, err := e.Manager.TurnOnRequest(ctx, "builder")
	if err != nil {
		t.Fatal(err)
	}
	id := store.NewID(builder.Recipe.Info().Prefix)
	req.Changes = append(req.Changes, changeset.Change{
		Op: changeset.OpCreate, Kind: builder.Recipe.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, builder.RecipeSpec{Runtime: builder.PHP, Version: "8.4"}),
	})
	e.MustApply(t, req)
	e.Settle(t)
	e.RequireState(t, "builder", modules.StateActive)
	obj, err := builder.Recipe.Get(ctx, e.Store, id)
	if err != nil || obj.Status.Active == nil {
		t.Fatalf("the recipe after turning the builder on: %+v %v", obj, err)
	}
}

// Removing the builder with its data deletes every recipe, and a site
// that builds with the builder runs from its own: that removal is refused,
// naming the site, whether the builder is on or off, so no site is left
// waiting for a recipe that is gone. Once the site runs on another
// runtime, its recipe goes with the setting and the builder can go.
func TestTheBuilderStaysWhileASiteBuildsWithIt(t *testing.T) {
	ctx := context.Background()
	e, scope, _ := builderSites(t)
	site := store.NewID(web.Site.Info().Prefix)
	spec := web.SiteSpec{Name: "blog", Stack: web.StackPHP, Runtime: web.RuntimeRef{Version: "8.4", Builder: true}}
	e.MustApply(t, changeset.Request{Title: "Create blog", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: web.Site.Name(), ID: site, Scope: scope, Spec: modulestest.JSON(t, spec),
	}}})
	e.Settle(t)
	status := func() *store.Object[web.SiteSpec, web.SiteStatus] {
		t.Helper()
		s, err := web.Site.Get(ctx, e.Store, site)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	until(t, "the site to run on its first build", func() bool {
		rt := status().Status.Runtime
		return rt != nil && rt.Active != ""
	})
	running := status().Status.Runtime
	removing := func(when string) {
		t.Helper()
		req, err := e.Manager.RemoveRequest(ctx, "builder", "builder", false)
		if err != nil {
			t.Fatal(err)
		}
		_, err = e.Submit(t, req)
		if !builder.ErrOwnedRecipe.Is(err) || !strings.Contains(i18n.From(err).Message, "blog") {
			t.Fatalf("removing the builder with its data %s: %v", when, err)
		}
	}
	removing("while blog builds with it")
	e.TurnOff(t, "builder")
	removing("while it is off and blog builds with it")
	if rs := recipesOf(t, e, site); len(rs) != 1 || rs[0].ID != running.Recipe {
		t.Fatalf("the site's recipes after the refusals: %+v", rs)
	}
	e.TurnOn(t, "builder")
	until(t, "the site to run from its recipe's build again", func() bool {
		s := status()
		rt := s.Status.Runtime
		return s.Status.Phase == store.PhaseReady && rt != nil && rt.Recipe == running.Recipe && rt.Active != ""
	})

	s := status()
	stock := s.Spec
	stock.Runtime.Builder = false
	e.MustApply(t, changeset.Request{Title: "Run blog on the packaged PHP", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: web.Site.Name(), ID: site, Revision: s.Revision, Spec: modulestest.JSON(t, stock),
	}}})
	e.Settle(t)
	if rs := recipesOf(t, e, site); len(rs) != 0 {
		t.Fatalf("the recipe stayed after the site stopped building with the builder: %+v", rs)
	}
	e.Remove(t, "builder", false)
	e.Settle(t)
	e.RequireState(t, "builder", modules.StateOff)
}
