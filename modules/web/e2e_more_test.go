package web

import (
	"context"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// runtimeOf finds the runtime resource of a line.
func (e *testEnv) runtimeOf(t *testing.T, name, version string) *store.Object[RuntimeSpec, RuntimeStatusFull] {
	t.Helper()
	list, _, err := Runtime.List(context.Background(), e.Store, store.Query{Kind: Runtime.Name(), Index: map[string]string{"ref": runtimeRef(name, version, "")}, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) == 0 {
		t.Fatalf("there is no runtime %s %s", name, version)
	}
	return list[0]
}

// An admin who adds PHP's repository beside Racksail's, by its own
// instructions, keeps apt from reading its sources. The last PHP goes all
// the same, and apt works again.
func TestTheLastPHPGoesFromAServerWithItsRepository(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	s := e.create(t, SiteSpec{Name: "wp", Domains: []SiteDomain{{Name: "wp.example.com"}}, Stack: StackPHP, Runtime: RuntimeRef{Version: "8.4"}}, nil)
	rt := e.runtimeOf(t, RuntimePHP, "8.4")
	b := e.Machine.Backend()
	if err := b.Files.WriteFile(ctx, system.AptSourceDir+"/php.list",
		[]byte("deb [signed-by=/usr/share/keyrings/deb.sury.org-php.gpg] https://packages.sury.org/php trixie main\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Packages.UpdateIndex(ctx); err == nil {
		t.Fatal("apt reads two sources with different keys for one repository")
	}
	e.MustApply(t, changeset.Request{Title: "Delete", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Site.Name(), ID: s.ID}}})
	e.Settle(t)
	if r, err := e.Store.Get(ctx, rt.ID); err == nil && !r.Deleted() {
		t.Error("PHP 8.4 is still there")
	}
	if installed, err := b.Packages.Installed(ctx, "php8.4-fpm", "php8.4-cli"); err != nil || len(installed) != 0 {
		t.Errorf("its packages: %v %v", installed, err)
	}
	if err := b.Packages.UpdateIndex(ctx); err != nil {
		t.Errorf("apt afterwards: %v", err)
	}
}

// A PHP site installs its PHP version the first time it is needed, from
// the pinned repository, and runs it as its own PHP-FPM pool.
func TestPHPRuntimeInstalledOnFirstUse(t *testing.T) {
	e := newTestEnv(t)
	s := e.create(t, SiteSpec{Name: "wp", Domains: []SiteDomain{{Name: "wp.example.com"}}, Stack: StackPHP, Runtime: RuntimeRef{Version: "8.4"}}, nil)
	if s.Status.Phase != store.PhaseReady {
		t.Fatalf("the site is %s: %s", s.Status.Phase, s.Status.Message)
	}
	rt := e.runtimeOf(t, RuntimePHP, "8.4")
	if rt.Status.Phase != store.PhaseReady {
		t.Fatalf("PHP 8.4 is %s: %s", rt.Status.Phase, rt.Status.Message)
	}
	sources, err := e.Machine.Backend().Packages.Sources(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(sources, surySource().Name) {
		t.Errorf("the PHP repository isn't there: %v", sources)
	}
	installed, err := e.Machine.Backend().Packages.Installed(context.Background(), "php8.4-fpm", "php8.4-cli")
	if err != nil || len(installed) != 2 {
		t.Fatalf("PHP 8.4's packages: %v %v", installed, err)
	}
	pool := e.file(t, path.Join(configDirOf(s.ID), "php-fpm.conf"))
	for _, want := range []string{"pm = ondemand", "listen = /run/racksail-sites/", "security.limit_extensions = .php"} {
		if !strings.Contains(pool, want) {
			t.Errorf("the pool has no %q:\n%s", want, pool)
		}
	}
	// The distribution's own PHP-FPM service stays out of the way.
	if st, err := e.Machine.Backend().Units.Status(context.Background(), "php8.4-fpm.service"); err == nil && st.ActiveState == "active" {
		t.Errorf("php8.4-fpm.service runs")
	}
	e.RequireUnit(t, unitBase(e.slug, "wp")+".socket", "active")

	// Once no site uses it, the version is removed again.
	e.MustApply(t, changeset.Request{Title: "Delete", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Site.Name(), ID: s.ID}}})
	list, _, err := Runtime.List(context.Background(), e.Store, store.Query{Kind: Runtime.Name(), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range list {
		if !r.Deleted() {
			t.Errorf("%s %s is still there", r.Spec.Name, r.Spec.Version)
		}
	}
}

// A Python site gets its version through uv.
func TestPythonThroughUV(t *testing.T) {
	e := newTestEnv(t)
	s := e.create(t, SiteSpec{Name: "api", Domains: []SiteDomain{{Name: "api.example.com"}}, Stack: StackPython, Runtime: RuntimeRef{Version: "3.13"},
		Processes: []Process{{Name: "web", Command: "gunicorn app:app"}}}, nil)
	if s.Status.Phase != store.PhaseReady {
		t.Fatalf("the site is %s: %s", s.Status.Phase, s.Status.Message)
	}
	rt := e.runtimeOf(t, RuntimePython, "3.13")
	if rt.Status.Phase != store.PhaseReady || rt.Status.Patch != "3.13.9" {
		t.Fatalf("Python 3.13 is %s at %q: %s", rt.Status.Phase, rt.Status.Patch, rt.Status.Message)
	}
	if !e.exists(path.Join(runtimeDir(RuntimePython, "3.13"), "pythons", "cpython-3.13.9-linux-x86_64-gnu", "bin", "python3")) {
		t.Error("uv didn't install Python")
	}
}

// Scheduled jobs become timers, which the site's suspension stops along
// with everything else, while visitors see the suspension page.
func TestSchedulesAndSuspension(t *testing.T) {
	e := newTestEnv(t)
	s := e.create(t, SiteSpec{Name: "app", Domains: []SiteDomain{{Name: "app.example.com"}}, Stack: StackNode,
		Processes: []Process{{Name: "web", Command: "node server.js"}},
		Schedules: []Schedule{{Name: "cleanup", When: "*/15 * * * *", Command: "node cleanup.js"}}}, nil)
	timer := unitBase(e.slug, "app") + "-job-cleanup.timer"
	e.RequireUnit(t, timer, "active")
	unit := e.file(t, path.Join("/etc/systemd/system", timer))
	if !strings.Contains(unit, "OnCalendar=*-*-* *:00/15:00") {
		t.Errorf("the timer doesn't run every 15 minutes:\n%s", unit)
	}

	e.act(t, Site.Name(), s.ID, actionSuspend, SuspendInput{Reason: "unpaid", Message: "Back soon."})
	s = e.site(t, s.ID)
	if !s.Status.Suspended || s.Spec.Suspended == nil {
		t.Fatalf("the site isn't suspended: %+v", s.Status)
	}
	if st, err := e.Machine.Backend().Units.Status(context.Background(), timer); err == nil && st.LoadState != "not-found" {
		t.Errorf("the timer of a suspended site is %s", st.ActiveState)
	}
	routes := e.edge.routesOf(s.ID)
	if len(routes) == 0 || routes[0].Rules == nil || routes[0].Rules.Maintenance == nil || !strings.Contains(routes[0].Rules.Maintenance.Body, "Back soon.") {
		t.Errorf("visitors of a suspended site don't get its page: %+v", routes)
	}

	e.act(t, Site.Name(), s.ID, actionUnsuspend, nil)
	e.RequireUnit(t, timer, "active")
}

// A domain in a zone this server's DNS hosts is verified and gets its
// records; one elsewhere waits, with the records to make there.
func TestDomainsAndRecords(t *testing.T) {
	e := newTestEnv(t)
	s := e.create(t, SiteSpec{Name: "site", Domains: []SiteDomain{{Name: "example.org"}}, WWW: WWWBoth, Stack: StackStatic}, nil)
	if len(s.Status.Domains) != 1 || s.Status.Domains[0].Verified {
		t.Fatalf("a domain nobody verified: %+v", s.Status.Domains)
	}
	if s.Status.Domains[0].Token == "" {
		t.Error("the domain has no verification token")
	}
	if s.Status.URL == "" || !strings.HasPrefix(s.Status.URL, "https://") {
		t.Errorf("the site has no temporary address: %q", s.Status.URL)
	}
}

// A staging copy is filled from production's live files and pushes them
// back.
func TestStagingCloneAndPush(t *testing.T) {
	e := newTestEnv(t)
	prod := e.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackStatic}, nil)
	files := e.Machine.Backend().Files
	ctx := context.Background()
	index := path.Join(siteDirOf(e.slug, "shop"), "files", "index.html")
	if err := files.WriteFile(ctx, index, []byte("<h1>Shop</h1>"), 0o644, system.Owner{User: e.slug, Group: e.slug}); err != nil {
		t.Fatal(err)
	}
	actx := auth.WithActor(ctx, e.Admin)
	req, err := e.mod.stagingRequest(actx, e.Services, &stagingInput{ID: prod.ID})
	if err != nil {
		t.Fatal(err)
	}
	cs := e.MustApply(t, req)
	staging := e.site(t, cs.Changes[len(cs.Changes)-1].ID)
	if staging.Spec.Staging == nil || staging.Spec.Staging.Of != prod.ID {
		t.Fatalf("the copy isn't production's staging: %+v", staging.Spec.Staging)
	}
	if staging.Status.Phase != store.PhaseReady || !staging.Status.Cloned {
		t.Fatalf("staging is %s, cloned %v: %s", staging.Status.Phase, staging.Status.Cloned, staging.Status.Message)
	}
	copied := path.Join(siteDirOf(e.slug, "shop-staging"), "files", "index.html")
	if got := e.file(t, copied); got != "<h1>Shop</h1>" {
		t.Fatalf("staging has %q", got)
	}
	if err := files.WriteFile(ctx, copied, []byte("<h1>New shop</h1>"), 0o644, system.Owner{User: e.slug, Group: e.slug}); err != nil {
		t.Fatal(err)
	}
	e.act(t, Site.Name(), staging.ID, actionPush, PushInput{Files: true})
	if got := e.file(t, index); got != "<h1>New shop</h1>" {
		t.Errorf("production has %q after the push", got)
	}
}

// The module turns on, serves a site, turns off, and is removed without
// leaving anything on the server but the account the test made.
func TestLifecycle(t *testing.T) {
	var scope store.Scope
	var slug string
	mod := New()
	mod.checker = fakeChecker{}
	modulestest.Lifecycle(t, mod, modulestest.Use{
		Setup: func(t *testing.T, e *modulestest.Env) {
			e.Services.Edge = newFakeEdge()
			te := &testEnv{Env: e, mod: mod}
			scope, slug = te.account(t)
		},
		Changes: func(e *modulestest.Env) []changeset.Change {
			return []changeset.Change{{Op: changeset.OpCreate, Kind: Site.Name(), Scope: scope, Spec: mustJSON(SiteSpec{
				Name: "www", Domains: []SiteDomain{{Name: "www.example.net"}}, Stack: StackNode, Processes: []Process{{Name: "web", Command: "node server.js"}},
			})}}
		},
		Check: func(t *testing.T, e *modulestest.Env) {
			e.RequireUnit(t, unitBase(slug, "www")+".socket", "active")
		},
		Kept: []string{"/srv/racksail/accounts"},
	}, modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall())))
}

var _ modules.Module = New()

// New settings that leave fields out get what their descriptions say,
// as a new site's do, except what was chosen when the site was made: an
// update without a source is edited in place, while the runtime's line and
// the port stay, rather than the line that is the default now and the
// first port that is free.
func TestUpdatesGetTheDefaults(t *testing.T) {
	e := newTestEnv(t)
	node := func(name string) SiteSpec {
		return SiteSpec{Name: name, Domains: []SiteDomain{{Name: name + ".example.com"}}, Stack: StackNode, Runtime: RuntimeRef{Version: "22"},
			Source: SiteSource{Type: SourceDirect}, Processes: []Process{{Name: "web", Command: "node server.js"}}}
	}
	first := e.create(t, node("first"), nil)
	second := e.create(t, node("second"), nil)
	if first.Spec.Port == 0 || second.Spec.Port == first.Spec.Port {
		t.Fatalf("ports = %d, %d", first.Spec.Port, second.Spec.Port)
	}
	e.MustApply(t, changeset.Request{Title: "Delete first", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Site.Name(), ID: first.ID}}})

	got := e.update(t, second.ID, func(s *SiteSpec) {
		s.Source.Type, s.Runtime.Version, s.Port = "", "", 0
	})
	if got.Spec.Source.Type != SourceDirect {
		t.Errorf("the source = %q", got.Spec.Source.Type)
	}
	if got.Spec.Runtime.Version != "22" || got.Spec.Port != second.Spec.Port {
		t.Errorf("the update moved the site to Node %s on port %d, from Node 22 on %d", got.Spec.Runtime.Version, got.Spec.Port, second.Spec.Port)
	}
	if got.Status.Phase != store.PhaseReady {
		t.Errorf("the site is %s: %s", got.Status.Phase, got.Status.Message)
	}
}
