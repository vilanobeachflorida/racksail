package monitoring

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/notify"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// testSiteSpec is a website, as far as the tests need one: the parts of
// web.site the module reads.
type testSiteSpec struct {
	Name    string           `json:"name" doc:"The site's short name"`
	Domains []testSiteDomain `json:"domains,omitempty" doc:"The site's domains"`
	Rules   testSiteRules    `json:"rules,omitzero" doc:"What the edge does with the site's requests"`
}

type testSiteDomain struct {
	Name string `json:"name" doc:"The domain"`
}

type testSiteRules struct {
	Bots   *BotRules   `json:"bots,omitempty" doc:"What happens to bots"`
	Robots *RobotsRule `json:"robots,omitempty" doc:"The site's robots.txt"`
}

type testSiteStatus struct {
	store.Status
}

// siteKind stands in for the web module's sites.
var siteKind = store.Define[testSiteSpec, testSiteStatus](store.KindInfo{
	Name: webSiteKind, Prefix: "tsite", Scope: store.ScopeAccount, Title: "Site", Plural: "sites", Description: "A site the tests make.",
})

// testEnv is a panel with the monitoring module on, web hosting, mail and
// hosting standing in with fakes, an edge whose access log the tests
// write, and a clock the tests move.
type testEnv struct {
	*modulestest.Env
	m       *Module
	edge    *fakeEdge
	plans   *capabilitiestest.Plans
	targets *fakeTargets
	// mail is what the mail module says it runs and counts.
	mail *fakeTargets
	// sites is web hosting's archive of sites.
	sites *capabilitiestest.Archive
	sent  *fakeSender
	scope store.Scope

	mu  sync.Mutex
	now time.Time
}

// start is when the tests' clock starts: a Monday morning, on a minute.
var start = time.Date(2026, 10, 19, 9, 0, 0, 0, time.UTC)

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	return newTestEnvWith(t)
}

// newTestEnvWith builds the panel with more of the core's kinds, such as
// notification channels.
func newTestEnvWith(t *testing.T, kinds ...store.Kind) *testEnv {
	t.Helper()
	return newTestEnvOf(t, nil, kinds...)
}

// newTestEnvOf builds the panel with more modules, such as stand-ins, and
// more of the core's kinds.
func newTestEnvOf(t *testing.T, more []modules.Module, kinds ...store.Kind) *testEnv {
	t.Helper()
	te := &testEnv{
		edge: newFakeEdge(), plans: capabilitiestest.NewPlans(), targets: &fakeTargets{}, mail: &fakeTargets{}, sent: &fakeSender{}, now: start,
		sites: capabilitiestest.NewArchive([]string{webSiteKind}, capabilities.ItemSite),
	}
	m := New()
	m.background = false
	m.dir = t.TempDir()
	m.clock = te.clock
	m.alerts.send = te.sent
	te.m = m
	machine := sim.New(sim.Options{Clock: te.clock})
	mods := append([]modules.Module{
		modulestest.StandIn("web", capabilities.Monitoring.Provide(te.targets), capabilities.Archive.Provide(te.sites)),
		modulestest.StandIn("mail", capabilities.Monitoring.Provide(te.mail)),
		modulestest.StandIn("hosting", capabilities.Plans.Provide(te.plans)),
	}, more...)
	e := modulestest.New(t, modulestest.Options{Machine: machine, Kinds: append([]store.Kind{siteKind}, kinds...)}, append(mods, m)...)
	e.Services.Edge = te.edge
	te.Env = e
	te.scope = e.Account(t)
	e.TurnOn(t, "monitoring")
	e.TurnOn(t, "web")
	e.TurnOn(t, "mail")
	e.TurnOn(t, "hosting")
	return te
}

func (e *testEnv) clock() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.now
}

// advance moves the clock on.
func (e *testEnv) advance(d time.Duration) time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.now = e.now.Add(d)
	return e.now
}

// minutes runs the module's work of n minutes, one minute after the other.
func (e *testEnv) minutes(t *testing.T, n int) {
	t.Helper()
	for range n {
		e.advance(time.Minute)
		e.m.minute(context.Background())
	}
	e.Settle(t)
}

// site makes a website of the test account.
func (e *testEnv) site(t *testing.T, name string, domains ...string) *store.Resource {
	t.Helper()
	spec := testSiteSpec{Name: name}
	for _, d := range domains {
		spec.Domains = append(spec.Domains, testSiteDomain{Name: d})
	}
	cs := e.MustApply(t, changeset.Request{Title: "Create " + name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: webSiteKind, Scope: e.scope, Spec: modulestest.JSON(t, spec),
	}}})
	r, err := e.Store.Get(context.Background(), cs.Changes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// analyticsRequest is the request that turns visitor analytics on for a
// site.
func (e *testEnv) analyticsRequest(t *testing.T, site store.ID, ignore ...string) changeset.Request {
	t.Helper()
	return changeset.Request{Title: "Turn on visitor analytics", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: SiteAnalytics.Name(), Scope: e.scope,
		Spec: modulestest.JSON(t, SiteAnalyticsSpec{Site: site, Ignore: ignore}),
	}}}
}

// api serves the module's operations to an actor.
func (e *testEnv) api(t *testing.T, actor *auth.Actor) humatest.TestAPI {
	t.Helper()
	_, a := humatest.New(t)
	a.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		next(huma.WithContext(ctx, auth.WithActor(ctx.Context(), actor)))
	})
	e.m.RegisterAPI(a, e.Services)
	return a
}

// owner is someone with every grant on the test account and none beyond.
func (e *testEnv) owner() *auth.Actor {
	return &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "owner", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: e.scope}}}
}

func decode[T any](t *testing.T, body []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return v
}

// fakeEdge is a routing table whose access log and traffic the tests set.
type fakeEdge struct {
	*edge.Table

	mu      sync.Mutex
	log     map[store.ID][]edge.AccessEntry
	traffic edge.Traffic
}

func newFakeEdge() *fakeEdge {
	return &fakeEdge{Table: edge.NewTable(), log: map[store.ID][]edge.AccessEntry{}}
}

// served adds requests to an owner's access log and traffic.
func (f *fakeEdge) served(owner store.ID, entries ...edge.AccessEntry) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log[owner] = append(f.log[owner], entries...)
	if f.traffic.Since.IsZero() {
		f.traffic.Since = start.Add(-time.Hour)
	}
	i := slices.IndexFunc(f.traffic.Owners, func(o edge.OwnerTraffic) bool { return o.Owner == owner })
	if i < 0 {
		f.traffic.Owners = append(f.traffic.Owners, edge.OwnerTraffic{Owner: owner})
		i = len(f.traffic.Owners) - 1
	}
	for _, e := range entries {
		f.traffic.Owners[i].Requests++
		f.traffic.Owners[i].Bytes += e.Bytes
	}
}

// AccessLog implements edge.AccessLogReader, newest first.
func (f *fakeEdge) AccessLog(_ context.Context, owner store.ID, q edge.AccessQuery) ([]edge.AccessEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	limit := q.Limit
	if limit <= 0 {
		limit = 200
	}
	all := f.log[owner]
	out := []edge.AccessEntry{}
	for i := len(all) - 1; i >= 0 && len(out) < limit; i-- {
		e := all[i]
		if (!q.Since.IsZero() && e.Time.Before(q.Since)) || (!q.Before.IsZero() && !e.Time.Before(q.Before)) {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

// Traffic implements edge.TrafficReader.
func (f *fakeEdge) Traffic(context.Context) (edge.Traffic, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return edge.Traffic{Since: f.traffic.Since, Owners: slices.Clone(f.traffic.Owners)}, nil
}

// fakeSender keeps the notifications alerts send.
type fakeSender struct {
	mu   sync.Mutex
	sent []sentMessage
}

type sentMessage struct {
	To  notify.Recipient
	Msg notify.Message
}

func (s *fakeSender) Send(_ context.Context, to notify.Recipient, msg notify.Message) (*notify.Notification, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, sentMessage{To: to, Msg: msg})
	return &notify.Notification{}, nil
}

func (s *fakeSender) messages() []sentMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sent)
}

// fakeTargets is what the web module would say it runs, as the tests set
// it.
type fakeTargets struct {
	mu      sync.Mutex
	targets []capabilities.MonitoringTarget
	samples []capabilities.MetricSample
}

// SetTargets replaces what runs.
func (f *fakeTargets) SetTargets(targets ...capabilities.MonitoringTarget) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.targets = targets
}

// Set replaces the module's own metrics.
func (f *fakeTargets) Set(samples ...capabilities.MetricSample) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.samples = samples
}

// Targets implements capabilities.MonitoringTargets.
func (f *fakeTargets) Targets(context.Context, store.Reader) ([]capabilities.MonitoringTarget, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.targets), nil
}

// Collect implements capabilities.MonitoringTargets.
func (f *fakeTargets) Collect(context.Context) ([]capabilities.MetricSample, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.samples), nil
}

// startUnit starts a service on the simulated server, writing it first.
func (e *testEnv) startUnit(t *testing.T, name string) {
	t.Helper()
	ctx := context.Background()
	units := e.Machine.Backend().Units
	if _, err := units.ReadUnit(ctx, name); err != nil {
		unit := "[Unit]\nDescription=" + name + "\n\n[Service]\nExecStart=/usr/bin/sleep infinity\nSlice=" + system.AccountSlice("shop") + "\n"
		if err := units.WriteUnit(ctx, name, []byte(unit)); err != nil {
			t.Fatal(err)
		}
		if err := units.DaemonReload(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := units.Start(ctx, name); err != nil {
		t.Fatal(err)
	}
}

// stopUnit stops a service on the simulated server.
func (e *testEnv) stopUnit(t *testing.T, name string) {
	t.Helper()
	if err := e.Machine.Backend().Units.Stop(context.Background(), name); err != nil {
		t.Fatal(err)
	}
}

// nobody is signed in without any grant.
func nobody() *auth.Actor {
	return &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "nobody", Source: auth.SourceUI}
}
