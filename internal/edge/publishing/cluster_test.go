package publishing

import (
	"context"
	"net/netip"
	"slices"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// otherServers stands in for the cluster's servers: one more server, whose
// edge is a table of its own, reached as the panel's agent.
type otherServers struct {
	mu     sync.Mutex
	agent  agent.Client
	tables map[store.ID]*edge.Table
}

func (o *otherServers) Servers(ctx context.Context, rd store.Reader) ([]capabilities.ClusterServer, error) {
	return nil, nil
}

func (o *otherServers) Agent(ctx context.Context, server store.ID) (agent.Client, error) {
	return o.agent, nil
}

func (o *otherServers) Moved(ctx context.Context, resource, server store.ID) error { return nil }

func (o *otherServers) Edge(ctx context.Context, server store.ID) (edge.Router, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.tables[server] == nil {
		o.tables[server] = edge.NewTable()
	}
	return o.tables[server], nil
}

// A publication placed on another server of a cluster is served by that
// server's edge, which can't put the panel's sign-in in front, and taken
// off it with its owner.
func TestPublicationOnAnotherServer(t *testing.T) {
	ctx := context.Background()
	servers := &otherServers{tables: map[store.ID]*edge.Table{}}
	te := newEnv(t, "server.example.test", map[string][]capabilities.Provision{"cluster": {capabilities.Servers.Provide(servers)}})
	servers.agent = te.Agent
	scope := te.Account(t)
	app := te.newApp(t, scope, appSpec{Publications: []capabilities.EdgePublication{web("web", capabilities.EdgePublic)}})
	pub := te.publications(t, app)["web"]
	if _, ok := te.routes(t)[string(pub.ID)+"/web"]; !ok {
		t.Fatal("the panel's edge doesn't serve the publication")
	}

	web2 := store.NewID("srv")
	if err := te.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		r, err := tx.Get(ctx, pub.ID)
		if err != nil {
			return err
		}
		r.Server = web2
		return tx.Update(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	if err := te.Runner.Reconcile(ctx, pub.ID, nil); err != nil {
		t.Fatal(err)
	}
	routes, _ := servers.tables[web2].Routes(ctx)
	if len(routes) != 1 || routes[0].Owner != pub.ID || routes[0].Auth != nil {
		t.Fatalf("web2's edge serves %+v", routes)
	}

	// The panel's sign-in needs the panel's own server's edge.
	obj, err := PublicationKind.Get(ctx, te.Store, pub.ID)
	if err != nil {
		t.Fatal(err)
	}
	obj.Spec.Access = capabilities.EdgePanel
	if _, err := (publicationReconciler{te.service}).Plan(ctx, obj, reconcile.Request{}); !ErrNoForwardAuth.Is(err) {
		t.Errorf("the panel's sign-in on another server's edge = %v", err)
	}

	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: appKind.Name(), ID: app}}})
	if routes, _ := servers.tables[web2].Routes(ctx); len(routes) != 0 {
		t.Errorf("web2's edge still serves %+v", routes)
	}
}

// The other servers of a cluster have no ports to give in place of names:
// people reach the panel, and its certificate, on its own server alone. So
// what runs there needs a host of its own, and one whose account moved
// there says so until it has one.
func TestNoPortsOnAnotherServer(t *testing.T) {
	ctx := context.Background()
	servers := &otherServers{tables: map[store.ID]*edge.Table{}}
	te := newEnv(t, "nas", map[string][]capabilities.Provision{"cluster": {capabilities.Servers.Provide(servers)}})
	servers.agent = te.Agent
	scope := te.Account(t)
	app := te.newApp(t, scope, appSpec{Publications: []capabilities.EdgePublication{web("web", capabilities.EdgePublic)}})
	pub := te.publications(t, app)["web"]
	if pub.Spec.Port == 0 {
		t.Fatalf("on the panel's own server = %+v", pub.Spec)
	}
	web2 := store.NewID("srv")
	if err := te.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		for _, id := range []store.ID{app, pub.ID} {
			r, err := tx.Get(ctx, id)
			if err != nil {
				return err
			}
			r.Server = web2
			if err := tx.Update(ctx, r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	moved := te.publications(t, app)["web"]
	if _, err := (publicationReconciler{te.service}).Plan(ctx, moved, reconcile.Request{}); !ErrNoHostname.Is(err) {
		t.Errorf("a port on another server's edge = %v", err)
	}
	owner := capabilities.Owner{ID: app, Kind: appKind.Name(), Scope: scope}
	if err := te.refused(owner, appSpec{Publications: []capabilities.EdgePublication{web("web", capabilities.EdgePublic)}}); !ErrNoHostname.Is(err) {
		t.Errorf("publishing without a host there = %v", err)
	}
	named := web("web", capabilities.EdgePublic)
	named.Host = "media.example.org"
	if err := te.refused(owner, appSpec{Publications: []capabilities.EdgePublication{named}}); err != nil {
		t.Errorf("publishing at a host there = %v", err)
	}
}

// accountElsewhere stands in for a cluster with one account on its other
// server, whose public addresses are given.
type accountElsewhere struct {
	*otherServers
	account store.ID
	public  []netip.Addr
}

func (a *accountElsewhere) AccountAddresses(ctx context.Context, rd store.Reader, account store.ID) ([]netip.Addr, bool, error) {
	if account != a.account {
		return nil, false, nil
	}
	return a.public, true, nil
}

// What an account publishes while it runs on another server of the
// cluster, whose edge serves it, has its records point at that server.
func TestPublicationRecordsOnAnotherServer(t *testing.T) {
	ctx := context.Background()
	dns := capabilitiestest.NewDNS()
	servers := &accountElsewhere{
		otherServers: &otherServers{tables: map[store.ID]*edge.Table{}},
		public:       []netip.Addr{netip.MustParseAddr("198.51.100.12"), netip.MustParseAddr("2001:db8::12")},
	}
	te := newEnv(t, "server.example.test", map[string][]capabilities.Provision{
		"dns": {capabilities.DNS.Provide(dns)}, "network": {capabilities.Addresses.Provide(capabilitiestest.NewAddresses())},
		"cluster": {capabilities.Servers.Provide(servers)},
	})
	servers.agent = te.Agent
	elsewhere, here := te.Account(t), te.Account(t)
	servers.account = elsewhere.ID
	edges, _ := capabilities.Edge.Get(te.Capabilities)
	manual := func(scope store.Scope) []string {
		t.Helper()
		pub := web("web", capabilities.EdgePublic)
		pub.Host = "media-" + string(scope.ID) + ".example.net"
		owner := capabilities.Owner{ID: store.NewID("tapp"), Kind: appKind.Name(), Scope: scope}
		plan, err := edges.Publish(ctx, te.Store, capabilities.PublishRequest{Owner: owner, Publications: []capabilities.EdgePublication{pub}})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range plan.Manual {
			out = append(out, string(r.Type)+" "+r.Value)
		}
		slices.Sort(out)
		return out
	}
	if got := manual(elsewhere); !slices.Equal(got, []string{"A 198.51.100.12", "AAAA 2001:db8::12"}) {
		t.Errorf("the records of what an account on web2 publishes = %q", got)
	}
	if got := manual(here); !slices.Equal(got, []string{"A 203.0.113.10", "AAAA 2001:db8::10"}) {
		t.Errorf("the records of what an account on the panel's own server publishes = %q", got)
	}
}
