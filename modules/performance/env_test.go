package performance

import (
	"context"
	"encoding/json"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The tests stand in for web hosting's sites and the databases module's
// servers with kinds of the same names and the settings the module reads,
// whose reconcilers keep what the tests set in their status.

var testSite = store.Define[siteSpec, siteStatus](store.KindInfo{
	Name: kindSite, Prefix: "site", Scope: store.ScopeAccount, Title: "Site", Plural: "sites", Description: "A site the tests make.",
})

var testServer = store.Define[serverSpec, serverStatus](store.KindInfo{
	Name: kindServer, Prefix: "dbserver", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeAccount},
	Title: "Database server", Plural: "servers", Description: "A database server the tests make.",
})

type testDatabaseSpec struct {
	Server store.ID `json:"server" doc:"The database's server"`
	Name   string   `json:"name" doc:"The database's name"`
}

var testDatabase = store.Define[testDatabaseSpec, store.Status](store.KindInfo{
	Name: kindDatabase, Prefix: "db", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeAccount},
	Title: "Database", Plural: "databases", Description: "A database the tests make.",
})

// keepStatus is the stand-ins' reconciler: it leaves the status the tests
// wrote and says the resource is ready.
type keepStatus[S, T any] struct {
	status func(*T) *store.Status
}

func (k keepStatus[S, T]) Plan(context.Context, *store.Object[S, T], reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (k keepStatus[S, T]) Apply(ctx context.Context, obj *store.Object[S, T], plan reconcile.Plan, ex reconcile.Executor) (T, error) {
	st := obj.Status
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, k.status(&st), time.Now())
	return st, err
}

// fakeEdge is a routing table whose edge says what it answered for each
// owner, as the tests set it.
type fakeEdge struct {
	*edge.Table
	mu      sync.Mutex
	entries map[store.ID][]edge.AccessEntry
}

// AccessLog implements edge.AccessLogReader.
func (f *fakeEdge) AccessLog(_ context.Context, owner store.ID, q edge.AccessQuery) ([]edge.AccessEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []edge.AccessEntry
	list := f.entries[owner]
	for i := len(list) - 1; i >= 0; i-- {
		e := list[i]
		if !q.Since.IsZero() && e.Time.Before(q.Since) {
			continue
		}
		out = append(out, e)
		if q.Limit > 0 && len(out) == q.Limit {
			break
		}
	}
	return out, nil
}

func (f *fakeEdge) answered(owner store.ID, entries ...edge.AccessEntry) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entries[owner] = append(f.entries[owner], entries...)
}

// directory is the panel's users, as the tests add them, and the API
// tokens they revoked.
type directory struct {
	mu      sync.Mutex
	users   map[store.ID]auth.DirectoryUser
	revoked map[store.ID]bool
}

// SignedIn says an API token still works: not revoked, and its person
// neither gone nor turned off.
func (d *directory) SignedIn(_ context.Context, a *auth.Actor) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if a == nil {
		return false
	}
	u, ok := d.users[a.Person()]
	if !ok || u.Disabled {
		return false
	}
	return a.Type != auth.ActorToken || !d.revoked[a.ID]
}

// revoke revokes an API token.
func (d *directory) revoke(id store.ID) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.revoked == nil {
		d.revoked = map[store.ID]bool{}
	}
	d.revoked[id] = true
}

func (d *directory) User(_ context.Context, id store.ID) (auth.DirectoryUser, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	u, ok := d.users[id]
	if !ok {
		return auth.DirectoryUser{}, store.ErrNotFound.New("what", string(id))
	}
	return u, nil
}

func (d *directory) Members(context.Context, store.ID) ([]auth.DirectoryUser, error) { return nil, nil }

func (d *directory) SSHKeys(context.Context, store.ID) ([]auth.SSHKey, error) { return nil, nil }

// add makes a user of an actor that acts as one, with its grants.
func (d *directory) add(a *auth.Actor) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.users[a.ID] = auth.DirectoryUser{ID: a.ID, Username: a.Name, Name: a.Name, Grants: a.Grants}
}

// disable turns a user off.
func (d *directory) disable(id store.ID) {
	d.mu.Lock()
	defer d.mu.Unlock()
	u := d.users[id]
	u.Disabled = true
	d.users[id] = u
}

// env is a panel with the performance module on, web hosting and the
// databases module standing in, and the hosting module's plans and the
// backups module's snapshots as fakes.
type env struct {
	*modulestest.Env
	m     *Module
	db    *capabilitiestest.Databases
	plans *capabilitiestest.Plans
	snaps *capabilitiestest.Snapshots
	edge  *fakeEdge
	clock *testClock
	users *directory
	scope store.Scope
	slug  string
	// owner is the test account's owner.
	owner *auth.Actor
	// asked is who asked for each change set, with what they may do.
	asked *asked
}

// asked is the pipeline, keeping the requests it took: a change set as kept
// says who asked for it and not what they may do.
type asked struct {
	changeset.Pipeline
	mu       sync.Mutex
	requests []changeset.Request
}

func (a *asked) Submit(ctx context.Context, req changeset.Request) (*changeset.ChangeSet, error) {
	cs, err := a.Pipeline.Submit(ctx, req)
	if err == nil {
		a.mu.Lock()
		a.requests = append(a.requests, req)
		a.mu.Unlock()
	}
	return cs, err
}

// as lists the actors whose requests of a title it took.
func (a *asked) as(title string) []*auth.Actor {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []*auth.Actor
	for _, r := range a.requests {
		if r.Title == title {
			out = append(out, r.Actor)
		}
	}
	return out
}

// testClock is the module's clock, which the tests move.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newEnv(t *testing.T, more ...modules.Module) *env {
	t.Helper()
	m := New()
	clock := &testClock{now: time.Now().UTC().Truncate(time.Minute)}
	m.now = clock.Now
	db := capabilitiestest.NewDatabases(
		capabilities.DatabaseEngine{Engine: capabilities.EngineMariaDB, Family: capabilities.DatabaseMySQL, Version: "11.8", Installed: true, Default: true},
		capabilities.DatabaseEngine{Engine: capabilities.EngineValkey, Family: capabilities.DatabaseKeyValue, Version: "8.1", Default: true},
		capabilities.DatabaseEngine{Engine: capabilities.EngineMemcached, Family: capabilities.DatabaseKeyValue, Version: "1.6"},
	)
	plans := capabilitiestest.NewPlans()
	snaps := capabilitiestest.NewSnapshots()
	mods := append([]modules.Module{
		modulestest.StandIn("web"),
		modulestest.StandIn("databases", capabilities.Databases.Provide(db)),
		modulestest.StandIn("hosting", capabilities.Plans.Provide(plans)),
		modulestest.StandIn("backups", capabilities.Snapshots.Provide(snaps)),
	}, more...)
	e := modulestest.New(t, modulestest.Options{
		Kinds: []store.Kind{testSite, testServer, testDatabase},
		Reconcilers: func(svc *modules.Services) []reconcile.Reconciler {
			return []reconcile.Reconciler{
				reconcile.Typed(testSite, keepStatus[siteSpec, siteStatus]{status: func(s *siteStatus) *store.Status { return &s.Status }}),
				reconcile.Typed(testServer, keepStatus[serverSpec, serverStatus]{status: func(s *serverStatus) *store.Status { return &s.Status }}),
				reconcile.Typed(testDatabase, keepStatus[testDatabaseSpec, store.Status]{status: func(s *store.Status) *store.Status { return s }}),
			}
		},
	}, append(mods, m)...)
	fe := &fakeEdge{Table: edge.NewTable(), entries: map[store.ID][]edge.AccessEntry{}}
	e.Services.Edge = fe
	users := &directory{users: map[store.ID]auth.DirectoryUser{}}
	e.Services.Identity = users
	users.add(e.Admin)
	pipeline := &asked{Pipeline: e.Services.Pipeline}
	e.Services.Pipeline = pipeline
	te := &env{Env: e, m: m, db: db, plans: plans, snaps: snaps, edge: fe, clock: clock, users: users, asked: pipeline}
	te.scope, te.slug = te.account(t)
	te.owner = te.ownerOf(te.scope, "owner")
	e.TurnOn(t, "web")
	e.TurnOn(t, "databases")
	e.TurnOn(t, "hosting")
	e.TurnOn(t, "backups")
	e.TurnOn(t, moduleID)
	return te
}

// account makes an account and its user on the server.
func (e *env) account(t *testing.T) (store.Scope, string) {
	t.Helper()
	ctx := context.Background()
	scope := e.Account(t)
	r, err := e.Store.Get(ctx, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	var spec account.AccountSpec
	if err := json.Unmarshal(r.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	steps, err := account.Steps(spec, system.AccountUIDMin+1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Execute(ctx, e.Agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	return scope, spec.Slug
}

// ownerOf makes a user who owns an account.
func (e *env) ownerOf(scope store.Scope, name string) *auth.Actor {
	a := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: name, Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: scope}}}
	e.users.add(a)
	return a
}

// limitAccount sets what the test account's processes may use.
func (e *env) limitAccount(t *testing.T, limits account.AccountLimits) {
	t.Helper()
	ctx := context.Background()
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, e.scope.ID)
		if err != nil {
			return err
		}
		var spec account.AccountSpec
		if err := json.Unmarshal(r.Spec, &spec); err != nil {
			return err
		}
		spec.Limits = limits
		r.Spec = modulestest.JSON(t, spec)
		return tx.Update(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
}

// site makes a PHP site of the test account, served by the edge at
// <name>.example.com, and returns it once reconciled. spec adds to its
// settings, as web hosting's sites have them.
func (e *env) site(t *testing.T, name string, spec map[string]any) *store.Object[siteSpec, siteStatus] {
	t.Helper()
	doc := map[string]any{"name": name, "stack": "php", "domains": []map[string]any{{"name": name + ".example.com"}}}
	for k, v := range spec {
		doc[k] = v
	}
	id := store.NewID("site")
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: kindSite, ID: id, Scope: e.scope, Spec: modulestest.JSON(t, doc)}}})
	e.setStatus(t, id, func(r *store.Resource) {
		var st siteStatus
		_ = json.Unmarshal(r.Status, &st)
		st.Hosts = []string{name + ".example.com"}
		st.URL = "https://" + name + "-" + e.slug + ".srv.example.com"
		r.Status = modulestest.JSON(t, st)
	})
	return e.getSite(t, id)
}

func (e *env) getSite(t *testing.T, id store.ID) *store.Object[siteSpec, siteStatus] {
	t.Helper()
	obj, err := testSite.Get(context.Background(), e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

// server makes a database server.
func (e *env) server(t *testing.T, scope store.Scope, spec serverSpec) *store.Object[serverSpec, serverStatus] {
	t.Helper()
	id := store.NewID("dbserver")
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: kindServer, ID: id, Scope: scope, Spec: modulestest.JSON(t, spec)}}})
	obj, err := testServer.Get(context.Background(), e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

// setStatus changes a resource's status as its module would.
func (e *env) setStatus(t *testing.T, id store.ID, fn func(*store.Resource)) {
	t.Helper()
	ctx := context.Background()
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, id)
		if err != nil {
			return err
		}
		fn(r)
		return tx.UpdateStatus(ctx, id, r.Status)
	}); err != nil {
		t.Fatal(err)
	}
}

// runPHP starts a site's PHP-FPM on the simulated server, as web hosting
// would, with its workers and OPcache.
func (e *env) runPHP(t *testing.T, s *store.Object[siteSpec, siteStatus], workers, opcacheMB int) {
	t.Helper()
	e.runPHPOn(t, e.Machine, s, workers, opcacheMB)
}

// runPHPOn starts a site's PHP pool on a simulated server.
func (e *env) runPHPOn(t *testing.T, machine *sim.Machine, s *store.Object[siteSpec, siteStatus], workers, opcacheMB int) {
	t.Helper()
	ctx := context.Background()
	files := machine.Backend().Files
	conf := path.Join("/etc/racksail/generated", string(s.ID))
	stem := e.slug + "-" + s.Spec.Name
	unit := "racksail-site-" + stem + ".service"
	for _, dir := range []string{"/etc/racksail", "/etc/racksail/generated", conf} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !strings.Contains(err.Error(), "exist") {
			t.Fatal(err)
		}
	}
	write := func(p, content string) {
		if err := files.WriteFile(ctx, p, []byte(content), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	write(path.Join(conf, "php-fpm.conf"), "[www]\npm = ondemand\npm.max_children = "+itoa(workers)+"\n")
	write(path.Join(conf, "php.ini"), "[opcache]\nopcache.enable = 1\nopcache.memory_consumption = "+itoa(opcacheMB)+"\nopcache.max_accelerated_files = 20000\n")
	write(path.Join(system.UnitDir, unit), "[Service]\nType=notify\nExecStart=/usr/sbin/php-fpm8.4 --nodaemonize --fpm-config "+path.Join(conf, "php-fpm.conf")+" --php-ini "+path.Join(conf, "php.ini")+"\n")
	if err := machine.Backend().Units.Start(ctx, unit); err != nil {
		t.Fatal(err)
	}
}

// runServer starts a database server's unit on the simulated server.
func (e *env) runServer(t *testing.T, name string) {
	t.Helper()
	ctx := context.Background()
	unit := "racksail-db-" + name + ".service"
	if err := e.Machine.Backend().Files.WriteFile(ctx, path.Join(system.UnitDir, unit), []byte("[Service]\nExecStart=/usr/sbin/mariadbd\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := e.Machine.Backend().Units.Start(ctx, unit); err != nil {
		t.Fatal(err)
	}
}

// record keeps samples of a target as rounds would have taken them, one
// every five minutes up to now, with the values fn gives the i-th.
func (e *env) record(t *testing.T, target store.ID, from, to time.Time, fn func(i int, at time.Time) map[string]float64) {
	t.Helper()
	data := e.m.store()
	for i, at := 0, from; !at.After(to); i, at = i+1, at.Add(5*time.Minute) {
		if err := data.Record(context.Background(), target, Sample{At: at, Values: fn(i, at)}, collectorState{At: at}); err != nil {
			t.Fatal(err)
		}
	}
}

// findings reads what the module keeps of a target.
func (e *env) findings(t *testing.T, target store.ID) Findings {
	t.Helper()
	f, ok, err := e.m.store().Findings(context.Background(), target)
	if err != nil || !ok {
		t.Fatalf("no findings of %s: %v", target, err)
	}
	return f
}

// suggestion finds what a rule suggests for a target.
func (e *env) suggestion(t *testing.T, target store.ID, rule string) Suggestion {
	t.Helper()
	for _, s := range e.findings(t, target).Suggestions {
		if s.Rule == rule {
			return s
		}
	}
	t.Fatalf("%s suggests nothing for %s; it suggests %+v", rule, target, e.findings(t, target).Suggestions)
	return Suggestion{}
}

// comparisonsOf lists the comparisons of a target.
func (e *env) comparisonsOf(t *testing.T, target store.ID) []*comparisonObj {
	t.Helper()
	list, err := listIndexed(context.Background(), e.Store, Comparison, "target", string(target))
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// round runs a round of the module.
func (e *env) round(t *testing.T) {
	t.Helper()
	if err := e.m.Round(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
}
