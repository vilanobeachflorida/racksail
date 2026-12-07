package web

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/databases"
)

// Sites reach resources of their own account alone: another account's
// database would hand a site its password, and a staging copy of another
// account's site would copy that site's files and data both ways.

// dbEnv is the test panel with the databases module on and a shared
// MariaDB server.
type dbEnv struct {
	*testEnv
	server store.ID
}

func newDBEnv(t *testing.T) *dbEnv {
	t.Helper()
	e := newTestEnv(t, databases.New(), modulestest.StandIn("backups", capabilities.Snapshots.Provide(capabilitiestest.NewSnapshots())))
	e.TurnOn(t, "databases")
	server := store.NewID(databases.Server.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Create the database server", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: databases.Server.Name(), ID: server, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, databases.ServerSpec{Name: "main", Engine: capabilities.EngineMariaDB, Default: true}),
	}}})
	return &dbEnv{testEnv: e, server: server}
}

// owner is someone who owns one account, making changes.
func owner(name string, scope store.Scope) *auth.Actor {
	return &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: name, Source: auth.SourceUI, Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: scope}}}
}

// database makes a database in an account, holding what sql makes.
func (e *dbEnv) database(t *testing.T, scope store.Scope, slug, name, sql string) store.ID {
	t.Helper()
	id := store.NewID(databases.Database.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Create " + name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: databases.Database.Name(), ID: id, Scope: scope,
		Spec: modulestest.JSON(t, databases.DatabaseSpec{Server: e.server, Name: name}),
	}}})
	if sql != "" {
		e.load(t, slug, id, sql)
	}
	return id
}

// load imports SQL into a database from its account's directory.
func (e *dbEnv) load(t *testing.T, slug string, db store.ID, sql string) {
	t.Helper()
	ctx := context.Background()
	files := e.Machine.Backend().Files
	who := system.Owner{User: slug, Group: slug}
	dir := path.Join(system.AccountDir(slug), "imports")
	if err := files.Mkdir(ctx, dir, 0o750, who); err != nil && !strings.Contains(err.Error(), "exist") {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, path.Join(dir, "load.sql"), []byte(sql), 0o640, who); err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Load SQL", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: databases.Database.Name(), ID: db, Action: "import",
		Input: modulestest.JSON(t, databases.ImportInput{Path: "imports/load.sql"}),
	}}})
}

// tables lists what the simulated server holds in a database.
func (e *dbEnv) tables(t *testing.T, db store.ID) []string {
	t.Helper()
	ctx := context.Background()
	r, err := e.Store.Get(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	obj, err := databases.Database.Decode(r)
	if err != nil {
		t.Fatal(err)
	}
	data, err := e.Machine.Backend().Files.ReadFile(ctx, "/var/lib/racksail-db/main/data/racksail-sim.json", 16<<20)
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		Databases map[string]struct {
			Tables map[string]json.RawMessage `json:"tables"`
		} `json:"databases"`
	}
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatal(err)
	}
	var out []string
	for name := range st.Databases[obj.Spec.Name].Tables {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// hasFieldError reports whether err says the field at path is wrong for
// the reason d gives.
func hasFieldError(err error, path string, d *i18n.Def) bool {
	if err == nil {
		return false
	}
	return slices.ContainsFunc(i18n.From(err).Fields, func(f i18n.FieldError) bool { return f.Path == path && f.Code == d.Code })
}

// legacySite puts a site in the store as validation never saw it, as one
// saved before validation held its references would be.
func (e *dbEnv) legacySite(t *testing.T, scope store.Scope, spec SiteSpec) store.ID {
	t.Helper()
	ctx := context.Background()
	id := store.NewID(Site.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: id, Kind: Site.Name(), Scope: scope}, Spec: modulestest.JSON(t, spec)})
	}); err != nil {
		t.Fatal(err)
	}
	// It fails to reconcile, which its status says.
	_ = e.Runner.Reconcile(ctx, id, nil)
	return id
}

func TestSitesUseOnlyTheirAccountsDatabases(t *testing.T) {
	e := newDBEnv(t)
	aliceDB := e.database(t, e.scope, e.slug, e.slug+"_shop", "")
	bobScope, _ := e.account(t)
	bob := owner("bob", bobScope)
	steal := changeset.Change{Op: changeset.OpCreate, Kind: Site.Name(), Scope: bobScope, Spec: modulestest.JSON(t, SiteSpec{
		Name: "steal", Domains: []SiteDomain{{Name: "steal.example.net"}}, Stack: StackPHP, Database: aliceDB,
	})}
	if _, err := e.Submit(t, changeset.Request{Actor: bob, Title: "Steal", Changes: []changeset.Change{steal}}); !hasFieldError(err, "spec.database", ErrDatabaseElsewhere) {
		t.Fatalf("a site of another account names the database: %v", err)
	}
	// Nor can an administrator join them, or a site name a database server.
	if _, err := e.Submit(t, changeset.Request{Title: "Steal", Changes: []changeset.Change{steal}}); !hasFieldError(err, "spec.database", ErrDatabaseElsewhere) {
		t.Fatalf("the administrator gave a site another account's database: %v", err)
	}
	server := changeset.Change{Op: changeset.OpCreate, Kind: Site.Name(), Scope: bobScope, Spec: modulestest.JSON(t, SiteSpec{
		Name: "cache", Domains: []SiteDomain{{Name: "cache.example.net"}}, Stack: StackPHP, Database: e.server,
	})}
	if _, err := e.Submit(t, changeset.Request{Actor: bob, Title: "Cache", Changes: []changeset.Change{server}}); !hasFieldError(err, "spec.database", i18n.ErrBadValue) {
		t.Fatalf("a site names a database server as its database: %v", err)
	}

	// Bob's own site can't take it on later either.
	cs := e.MustApply(t, changeset.Request{Actor: bob, Title: "Bob's site", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Site.Name(), Scope: bobScope, Spec: modulestest.JSON(t, SiteSpec{
			Name: "blog", Domains: []SiteDomain{{Name: "blog.example.net"}}, Stack: StackStatic,
		}),
	}}})
	blog := e.site(t, cs.Changes[0].ID)
	spec := blog.Spec
	spec.Database = aliceDB
	_, err := e.Submit(t, changeset.Request{Actor: bob, Title: "Take the database", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Site.Name(), ID: blog.ID, Revision: blog.Revision, Spec: modulestest.JSON(t, spec),
	}}})
	if !hasFieldError(err, "spec.database", ErrDatabaseElsewhere) {
		t.Fatalf("an update gave a site another account's database: %v", err)
	}

	// A site of Alice's own uses it.
	shop := e.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackPHP, Database: aliceDB}, nil)
	if shop.Status.Phase != store.PhaseReady || shop.Status.Database == nil || shop.Status.Database.Database != e.slug+"_shop" {
		t.Fatalf("Alice's site is %s with %+v: %s", shop.Status.Phase, shop.Status.Database, shop.Status.Message)
	}
	if env := e.file(t, path.Join(configDirOf(shop.ID), "env")); !strings.Contains(env, "DB_DATABASE") {
		t.Fatalf("Alice's site doesn't reach its database:\n%s", env)
	}

	// A site saved before validation held it gets none of the database.
	legacy := e.site(t, e.legacySite(t, bobScope, SiteSpec{
		Name: "old", Domains: []SiteDomain{{Name: "old.example.net"}}, Stack: StackPHP, Database: aliceDB,
	}))
	if legacy.Status.Database != nil {
		t.Fatalf("the old site reports Alice's database: %+v", legacy.Status.Database)
	}
	if env := path.Join(configDirOf(legacy.ID), "env"); e.exists(env) && strings.Contains(e.file(t, env), "DB_") {
		t.Fatalf("the old site's processes get Alice's database:\n%s", e.file(t, env))
	}
	if !strings.Contains(legacy.Status.Message, "another account") {
		t.Errorf("the old site says %q", legacy.Status.Message)
	}
	// Nor does its account's archive name the database.
	r, err := e.Store.Get(context.Background(), legacy.ID)
	if err != nil {
		t.Fatal(err)
	}
	exp, err := accountArchive{m: e.mod}.Export(context.Background(), e.Store, r, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if site := exp.Items[0].Site; site == nil || len(site.Databases) > 0 {
		t.Errorf("the old site's archive names %+v", site)
	}
}

func TestStagingCopiesStayInTheirAccount(t *testing.T) {
	e := newDBEnv(t)
	ctx := context.Background()
	aliceDB := e.database(t, e.scope, e.slug, e.slug+"_shop", "CREATE TABLE `customers` (`id` int);\nINSERT INTO `customers` VALUES (1);\n")
	shop := e.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackStatic, Database: aliceDB}, nil)
	index := path.Join(siteDirOf(e.slug, "shop"), "files", "index.html")
	if err := e.Machine.Backend().Files.WriteFile(ctx, index, []byte("Alice's page"), 0o644, system.Owner{User: e.slug, Group: e.slug}); err != nil {
		t.Fatal(err)
	}
	bobScope, bobSlug := e.account(t)
	bob := owner("bob", bobScope)
	bobDB := e.database(t, bobScope, bobSlug, bobSlug+"_clone", "")
	clone := changeset.Change{Op: changeset.OpCreate, Kind: Site.Name(), Scope: bobScope, Spec: modulestest.JSON(t, SiteSpec{
		Name: "clone", Stack: StackStatic, Database: bobDB, Staging: &StagingLink{Of: shop.ID},
	})}
	if _, err := e.Submit(t, changeset.Request{Actor: bob, Title: "Clone", Changes: []changeset.Change{clone}}); !hasFieldError(err, "spec.staging.of", ErrStagingElsewhere) {
		t.Fatalf("a site of another account became a staging copy of Alice's: %v", err)
	}

	// One saved before validation held it copies nothing, and keeps Alice
	// from none of her own.
	legacy := e.legacySite(t, bobScope, SiteSpec{Name: "old", Stack: StackStatic, Database: bobDB, Staging: &StagingLink{Of: shop.ID}})
	if got := e.site(t, legacy); got.Status.Cloned || !strings.Contains(got.Status.Message, "another account") {
		t.Fatalf("the old copy is %s, cloned %v: %s", got.Status.Phase, got.Status.Cloned, got.Status.Message)
	}
	for _, action := range []string{actionRefresh, actionPush} {
		cs, err := e.Submit(t, changeset.Request{Title: action, Changes: []changeset.Change{{
			Op: changeset.OpAction, Kind: Site.Name(), ID: legacy, Action: action, Input: modulestest.JSON(t, PushInput{Files: true, Database: true}),
		}}})
		e.Settle(t)
		if err == nil && cs.State == changeset.StateApplied {
			t.Fatalf("the old copy's %s was applied", action)
		}
	}
	if got := e.tables(t, bobDB); len(got) > 0 {
		t.Errorf("Alice's data reached Bob's database: %v", got)
	}
	if got := e.tables(t, aliceDB); !slices.Equal(got, []string{"customers"}) {
		t.Errorf("Alice's database holds %v", got)
	}
	if got := e.file(t, index); got != "Alice's page" {
		t.Errorf("Alice's page is %q", got)
	}
	req, err := e.mod.stagingRequest(auth.WithActor(ctx, e.Admin), e.Services, &stagingInput{ID: shop.ID})
	if err != nil {
		t.Fatalf("Alice can't make her own staging copy: %v", err)
	}
	e.MustApply(t, req)
}

func TestStagingCopiesTheDatabase(t *testing.T) {
	e := newDBEnv(t)
	prodDB := e.database(t, e.scope, e.slug, e.slug+"_shop", "CREATE TABLE `orders` (`id` int);\nINSERT INTO `orders` VALUES (1);\n")
	prod := e.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackStatic, Database: prodDB}, nil)
	in := &stagingInput{ID: prod.ID}
	in.Body.Database = true
	req, err := e.mod.stagingRequest(auth.WithActor(context.Background(), e.Admin), e.Services, in)
	if err != nil {
		t.Fatal(err)
	}
	cs := e.MustApply(t, req)
	staging := e.site(t, cs.Changes[len(cs.Changes)-1].ID)
	if staging.Status.Phase != store.PhaseReady || !staging.Status.Cloned || staging.Spec.Database == "" {
		t.Fatalf("staging is %s, cloned %v, database %q: %s", staging.Status.Phase, staging.Status.Cloned, staging.Spec.Database, staging.Status.Message)
	}
	if got := e.tables(t, staging.Spec.Database); !slices.Equal(got, []string{"orders"}) {
		t.Fatalf("staging's database holds %v", got)
	}

	// A push replaces production's data with staging's.
	e.load(t, e.slug, staging.Spec.Database, "CREATE TABLE `reviews` (`id` int);\n")
	e.act(t, Site.Name(), staging.ID, actionPush, PushInput{Database: true})
	if got := e.tables(t, prodDB); !slices.Equal(got, []string{"orders", "reviews"}) {
		t.Fatalf("production holds %v after the push", got)
	}
	// A refresh replaces staging's with production's, dropping what only
	// staging had.
	e.load(t, e.slug, staging.Spec.Database, "CREATE TABLE `drafts` (`id` int);\n")
	e.load(t, e.slug, prodDB, "CREATE TABLE `refunds` (`id` int);\n")
	e.act(t, Site.Name(), staging.ID, actionRefresh, PushInput{Database: true})
	if got := e.tables(t, staging.Spec.Database); !slices.Equal(got, []string{"orders", "refunds", "reviews"}) {
		t.Fatalf("staging holds %v after the refresh", got)
	}
}

// Sites say which names they serve, so the DNS module keeps other
// accounts' zones off them.
func TestSitesSayWhichNamesTheyServe(t *testing.T) {
	e := newTestEnv(t)
	shop := e.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example"}, {Name: "*.apps.shop.example"}}, Stack: StackStatic}, nil)
	e.create(t, SiteSpec{Name: "blog", Domains: []SiteDomain{{Name: "blog.example.net"}}, Stack: StackStatic}, nil)
	for domain, want := range map[string][]string{
		"shop.example":        {"*.apps.shop.example", "shop.example", "www.shop.example"},
		"www.shop.example":    {"www.shop.example"},
		"apps.shop.example":   {"*.apps.shop.example"},
		"x.apps.shop.example": {"*.apps.shop.example"},
		"example.org":         nil,
	} {
		uses, err := dnsNames{}.NamesUnder(context.Background(), e.Store, domain)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, u := range uses {
			if u.Resource != shop.ID || u.Scope != e.scope || u.Kind != Site.Name() {
				t.Errorf("%s is used by %s %s of %v", u.Name, u.Kind, u.Resource, u.Scope)
			}
			got = append(got, u.Name)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("under %s sites serve %v, want %v", domain, got, want)
		}
	}
}

// Sites' and previews' temporary addresses are in use too, and so is the
// server's own name, which they are under and which is the server's, so no
// other account's zone takes them.
func TestTemporaryAddressesAreInUse(t *testing.T) {
	e := newTestEnv(t)
	url := "https://git.example.com/acme/app.git"
	heads := SimulateRepository(url, map[string]SimCommit{
		"main":      {Author: "Ann", Message: "Launch", Files: map[string]string{"index.html": "<h1>App</h1>"}},
		"feature/x": {Author: "Bo", Message: "Try X", Files: map[string]string{"index.html": "<h1>X</h1>"}},
	})
	s := e.create(t, SiteSpec{Name: "app", Stack: StackStatic, Source: SiteSource{Type: SourceGit, Git: GitSource{URL: url, AutoDeploy: true}},
		Previews: PreviewSettings{Enabled: true}}, map[string]string{"source.git.webhookSecret": "s3cret"})
	if res := e.push(t, s.ID, "s3cret", map[string]any{"ref": "refs/heads/feature/x", "after": heads["feature/x"]}); res.Result != "previewed" {
		t.Fatalf("the push to feature/x did %q: %s", res.Result, res.Reason)
	}
	s, p := e.site(t, s.ID), e.previewOf(t, s.ID, "feature/x")
	fqdn, _ := e.mod.serverName()
	server, ok := serverDomain(fqdn)
	site, preview := urlHost(s.Status.URL), urlHost(p.Status.URL)
	if !ok || !strings.HasSuffix(site, "."+server) || !strings.HasSuffix(preview, "."+server) {
		t.Fatalf("the server is %q, the site is at %q and its preview at %q", fqdn, s.Status.URL, p.Status.URL)
	}

	names := dnsNames{m: e.mod}
	uses, err := names.NamesUnder(context.Background(), e.Store, server)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]capabilities.DNSNameUse{
		server:  {Name: server, Scope: store.ServerScope()},
		site:    {Name: site, Resource: s.ID, Kind: Site.Name(), Scope: e.scope},
		preview: {Name: preview, Resource: p.ID, Kind: Preview.Name(), Scope: e.scope},
	}
	if len(uses) != len(want) {
		t.Errorf("under %s sites use %+v", server, uses)
	}
	for _, u := range uses {
		if u != want[u.Name] {
			t.Errorf("under %s: %+v, want %+v", server, u, want[u.Name])
		}
	}
	// A zone of the site's address would hold that address alone.
	if uses, err := names.NamesUnder(context.Background(), e.Store, site); err != nil || len(uses) != 1 || uses[0] != want[site] {
		t.Errorf("under %s sites use %+v (%v)", site, uses, err)
	}
}
