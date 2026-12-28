package web

import (
	"context"
	"encoding/json"
	"net/netip"
	"path"
	"slices"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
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
)

// serverIP is the simulated server's public address.
var serverIP = netip.MustParseAddr("203.0.113.10")

// testEnv is a panel with the web module on, a fake edge, and an account
// with its user on the simulated server.
type testEnv struct {
	*modulestest.Env
	mod   *Module
	edge  *fakeEdge
	dns   *capabilitiestest.DNS
	addrs *capabilitiestest.Addresses
	scope store.Scope
	slug  string
	// accounts counts the accounts made, which take user IDs in turn.
	accounts int
}

// newTestEnv builds the panel. The network module is a stand-in with the
// firewall and the server's address.
func newTestEnv(t *testing.T, extra ...modules.Module) *testEnv {
	t.Helper()
	return newTestEnvZones(t, nil, extra...)
}

// newTestEnvZones builds the panel with the DNS fake serving some zones.
func newTestEnvZones(t *testing.T, zones []string, extra ...modules.Module) *testEnv {
	t.Helper()
	return newTestEnvWith(t, testEnvOptions{Zones: zones}, extra...)
}

// testEnvOptions adjust the test panel.
type testEnvOptions struct {
	// Zones are served by the DNS fake.
	Zones []string
	// Kinds are core kinds the panel has besides accounts and modules.
	Kinds []store.Kind
	// Plans, when set, stand in for the hosting module's plans.
	Plans *capabilitiestest.Plans
	// Addresses are the server's addresses besides its shared one.
	Addresses []capabilities.NetworkAddress
	// Reconcilers are those of the core kinds besides, such as the recipe
	// engine's for installations.
	Reconcilers func(svc *modules.Services) []reconcile.Reconciler
	// ReleaseChecks, when set, stand in for security scanning's checks of
	// the releases plans build.
	ReleaseChecks *capabilitiestest.ReleaseChecks
	// Restores, when set, stand in for the backups module's restores and
	// imports, which sites wait for.
	Restores *capabilitiestest.Restores
}

// newTestEnvWith builds the panel as the options say.
func newTestEnvWith(t *testing.T, opts testEnvOptions, extra ...modules.Module) *testEnv {
	t.Helper()
	zones := opts.Zones
	mod := New()
	mod.checker = fakeChecker{}
	fe := newFakeEdge()
	dns := capabilitiestest.NewDNS(zones...)
	addrs := capabilitiestest.NewAddresses(append([]capabilities.NetworkAddress{
		{ID: "addr_test", IP: serverIP, Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared},
	}, opts.Addresses...)...)
	mods := append([]modules.Module{
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall()), capabilities.Addresses.Provide(addrs)),
	}, extra...)
	fakes := map[string][]capabilities.Provision{"dns": {capabilities.DNS.Provide(dns)}}
	if opts.Plans != nil {
		fakes["hosting"] = []capabilities.Provision{capabilities.Plans.Provide(opts.Plans)}
	}
	if opts.ReleaseChecks != nil {
		fakes["security"] = []capabilities.Provision{capabilities.ReleaseChecks.Provide(opts.ReleaseChecks)}
	}
	if opts.Restores != nil {
		fakes["backups"] = []capabilities.Provision{capabilities.Restores.Provide(opts.Restores)}
	}
	e := modulestest.New(t, modulestest.Options{Kinds: opts.Kinds, Reconcilers: opts.Reconcilers, Capabilities: fakes}, append(mods, mod)...)
	e.Services.Edge = fe
	te := &testEnv{Env: e, mod: mod, edge: fe, dns: dns, addrs: addrs}
	te.scope, te.slug = te.account(t)
	e.TurnOn(t, "web")
	return te
}

// account makes an account and its user on the server, as the account's
// reconciler would.
func (e *testEnv) account(t *testing.T) (store.Scope, string) {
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
	e.accounts++
	steps, err := account.Steps(spec, system.AccountUIDMin+e.accounts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Execute(ctx, e.Agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	return scope, spec.Slug
}

// create makes a site and returns it once reconciled.
func (e *testEnv) create(t *testing.T, spec SiteSpec, secrets map[string]string) *store.Object[SiteSpec, SiteStatus] {
	t.Helper()
	cs := e.MustApply(t, changeset.Request{Title: "Create " + spec.Name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Site.Name(), Scope: e.scope, Spec: modulestest.JSON(t, spec), Secrets: secrets,
	}}})
	return e.site(t, cs.Changes[0].ID)
}

// act runs an action of a resource and returns the change set.
func (e *testEnv) act(t *testing.T, kind string, id store.ID, action string, input any) *changeset.ChangeSet {
	t.Helper()
	ch := changeset.Change{Op: changeset.OpAction, Kind: kind, ID: id, Action: action}
	if input != nil {
		ch.Input = modulestest.JSON(t, input)
	}
	return e.MustApply(t, changeset.Request{Title: action, Changes: []changeset.Change{ch}})
}

// update changes a site's spec.
func (e *testEnv) update(t *testing.T, id store.ID, change func(*SiteSpec)) *store.Object[SiteSpec, SiteStatus] {
	t.Helper()
	s := e.site(t, id)
	spec := s.Spec
	change(&spec)
	e.MustApply(t, changeset.Request{Title: "Change " + spec.Name, Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Site.Name(), ID: id, Revision: s.Revision, Spec: modulestest.JSON(t, spec),
	}}})
	return e.site(t, id)
}

// site reads a site.
func (e *testEnv) site(t *testing.T, id store.ID) *store.Object[SiteSpec, SiteStatus] {
	t.Helper()
	r, err := e.Store.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	obj, err := Site.Decode(r)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

// file reads a file on the simulated server.
func (e *testEnv) file(t *testing.T, name string) string {
	t.Helper()
	data, err := e.Machine.Backend().Files.ReadFile(context.Background(), name, 16<<20)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// liveFile reads a file of a site's live release, following its current
// link as the site's processes do.
func (e *testEnv) liveFile(t *testing.T, site, name string) string {
	t.Helper()
	dir := siteDirOf(e.slug, site)
	info, err := e.Machine.Backend().Files.Stat(context.Background(), path.Join(dir, "current"))
	if err != nil || !info.IsSymlink() {
		t.Fatalf("%s has no live release: %v", site, err)
	}
	return e.file(t, path.Join(dir, info.Target, name))
}

// exists says whether a path is on the simulated server.
func (e *testEnv) exists(name string) bool {
	_, err := e.Machine.Backend().Files.Stat(context.Background(), name)
	return err == nil
}

// fakeChecker verifies no domain over the network, and finds none
// pointing anywhere: only a domain in a zone the DNS fake serves for the
// site's owner is verified, as the reconciler checks those itself.
type fakeChecker struct{}

func (fakeChecker) verify(ctx context.Context, domain, token string, own []netip.Addr, ds *DomainStatus) string {
	return ""
}

func (fakeChecker) point(ctx context.Context, domain string, own []netip.Addr, ds *DomainStatus) {}

func (fakeChecker) lookup(ctx context.Context, records []capabilities.DNSRecord) []capabilities.DNSRecordCheck {
	out := make([]capabilities.DNSRecordCheck, len(records))
	for i, r := range records {
		out[i] = capabilities.DNSRecordCheck{Record: r}
	}
	return out
}

// fakeEdge keeps the routes it is given and counts cache purges.
type fakeEdge struct {
	mu      sync.Mutex
	routes  map[store.ID][]edge.Route
	purged  map[store.ID]int
	entries map[store.ID][]edge.AccessEntry
}

func newFakeEdge() *fakeEdge {
	return &fakeEdge{routes: map[store.ID][]edge.Route{}, purged: map[store.ID]int{}, entries: map[store.ID][]edge.AccessEntry{}}
}

func (f *fakeEdge) SetRoutes(_ context.Context, owner store.ID, routes []edge.Route) error {
	for _, r := range routes {
		r.Owner = owner
		if err := r.Validate(); err != nil {
			return err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[owner] = slices.Clone(routes)
	return nil
}

func (f *fakeEdge) DeleteRoutes(_ context.Context, owner store.ID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.routes, owner)
	return nil
}

func (f *fakeEdge) Routes(context.Context) ([]edge.Route, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []edge.Route
	for _, rs := range f.routes {
		out = append(out, rs...)
	}
	return out, nil
}

func (f *fakeEdge) PurgeCache(_ context.Context, owner store.ID, paths []string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.purged[owner]++
	return 3, nil
}

func (f *fakeEdge) AccessLog(_ context.Context, owner store.ID, q edge.AccessQuery) ([]edge.AccessEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.entries[owner]), nil
}

func (f *fakeEdge) Activity(context.Context) ([]edge.RouteActivity, error) {
	return []edge.RouteActivity{}, nil
}

// routesOf are the routes the edge has for an owner.
func (f *fakeEdge) routesOf(owner store.ID) []edge.Route {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.routes[owner])
}
