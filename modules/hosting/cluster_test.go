package hosting

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// web2 stands in for a cluster of the panel's own server and one more, a
// simulated server of its own with an edge of its own.
type web2 struct {
	id      store.ID
	panel   agent.Client
	machine *sim.Machine
	agent   agent.Client
	edge    *servedTable
	// lost has web2's edge not answer.
	lost bool
}

func newWeb2() *web2 {
	m := sim.New(sim.Options{Hostname: "web2"})
	return &web2{id: store.NewID("srv"), machine: m, agent: agent.NewLocal(m.Backend(), nil), edge: &servedTable{Table: edge.NewTable()}}
}

func (w *web2) Servers(ctx context.Context, rd store.Reader) ([]capabilities.ClusterServer, error) {
	return []capabilities.ClusterServer{
		{Name: "panel", Address: netip.MustParseAddr("10.0.0.10"), Online: true},
		{ID: w.id, Name: "web2", Address: netip.MustParseAddr("10.0.0.12"), Online: true, Roles: []string{"web"}},
	}, nil
}

func (w *web2) Agent(ctx context.Context, server store.ID) (agent.Client, error) {
	if server == "" {
		return w.panel, nil
	}
	return w.agent, nil
}

func (w *web2) Moved(ctx context.Context, resource, server store.ID) error { return nil }

func (w *web2) Edge(ctx context.Context, server store.ID) (edge.Router, error) {
	if w.lost {
		return nil, errors.New("web2 doesn't answer")
	}
	return w.edge, nil
}

// An account that runs on another server of a cluster has its plan's
// limits and its suspension applied there: its slice there is frozen, the
// suspension page goes in front of its sites on that server's edge, and
// what it uses and the domains its sites answer on are read there.
func TestAccountOnAnotherServer(t *testing.T) {
	ctx := context.Background()
	w := newWeb2()
	e := newEnv(t, modulestest.StandIn("cluster", capabilities.Servers.Provide(w)))
	e.TurnOn(t, "cluster")
	w.panel = e.Agent
	plan := e.plan(t, store.ServerScope(), starter)
	acct := store.NewID(account.Kind.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Open acme on web2", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: account.Kind.Name(), ID: acct, Scope: store.AccountScope(acct), Server: w.id,
		Spec: modulestest.JSON(t, account.AccountSpec{Slug: "acme", Name: "Account acme"}),
	}}})
	cust := store.NewID(Customer.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Put acme on a plan", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Customer.Name(), ID: cust, Scope: store.AccountScope(acct), Server: w.id,
		Spec: modulestest.JSON(t, CustomerSpec{Plan: plan, Contact: Contact{Name: "Jo", Email: "jo@example.com"}}),
	}}})
	slice := system.AccountSlice("acme")
	if _, err := agent.StartUnit.Call(ctx, w.agent, agent.UnitInput{Name: slice}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	site := store.NewID(siteKind.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Add a site", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: siteKind.Name(), ID: site, Scope: store.AccountScope(acct), Server: w.id, Spec: modulestest.JSON(t, siteSpec{Domain: "acme.example"}),
	}}})
	hosts := []string{"acme.example", "www.acme.example", "acme.web2.racksail.test"}
	if err := w.edge.SetRoutes(ctx, site, []edge.Route{{ID: "main", Owner: site, Hosts: hosts, Handler: edge.Handler{Type: edge.HandleRespond, Body: "hello"}}}); err != nil {
		t.Fatal(err)
	}

	e.action(t, cust, ActionSuspendAccount, SuspendInput{Reason: ReasonBilling, Message: "Your invoice is overdue."})
	if st, err := w.machine.Backend().Units.Status(ctx, slice); err != nil || !st.Frozen() {
		t.Errorf("the slice on web2 = %+v, %v", st, err)
	}
	route, ok := w.edge.Match("www.acme.example", "/")
	if !ok || route.Owner != cust || route.Handler.Code != 503 || !strings.Contains(route.Handler.Body, "Your invoice is overdue.") {
		t.Errorf("web2's edge answers www.acme.example with %+v", route)
	}
	if route, ok := e.table.Match("www.acme.example", "/"); ok {
		t.Errorf("the panel's own edge answers www.acme.example with %+v", route)
	}

	e.action(t, cust, ActionUnsuspendAccount, nil)
	if st, err := w.machine.Backend().Units.Status(ctx, slice); err != nil || st.Frozen() {
		t.Errorf("the slice on web2 after unsuspending = %+v, %v", st, err)
	}
	if route, _ := w.edge.Match("acme.example", "/"); route.Owner != site {
		t.Errorf("web2's edge answers acme.example after unsuspending with %s", route.Owner)
	}

	if err := w.machine.Backend().Files.WriteFile(ctx, system.AccountDir("acme")+"/big.bin", bytes.Repeat([]byte("x"), 5000), 0o640, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	values, err := e.m.measure(ctx, e.get(t, cust), e.m.readEdge(ctx, now), now)
	if err != nil {
		t.Fatal(err)
	}
	if values[MeterDisk] < 5000 {
		t.Errorf("the account's files on web2 take %d bytes", values[MeterDisk])
	}
	if values[MeterDomains] != 1 {
		t.Errorf("the account's sites answer on %d domains", values[MeterDomains])
	}
}

// What the edge of every server of a cluster serves for an account's
// sites counts toward its bandwidth, each edge read against what it said
// itself the round before. What an edge a round can't read served is
// counted by the next round that reads it.
func TestBandwidthOnEveryServer(t *testing.T) {
	ctx := context.Background()
	w := newWeb2()
	e := newEnv(t, modulestest.StandIn("cluster", capabilities.Servers.Provide(w)))
	e.TurnOn(t, "cluster")
	w.panel = e.Agent
	acct := e.account(t, "acme", "")
	here := e.site(t, acct, "acme.example")
	away := store.NewID(siteKind.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Add a site on web2", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: siteKind.Name(), ID: away, Scope: store.AccountScope(acct), Server: w.id, Spec: modulestest.JSON(t, siteSpec{Domain: "shop.acme.example"}),
	}}})
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	read := func(want int64) {
		t.Helper()
		if v := e.m.readEdge(ctx, now); !v.bandwidth {
			t.Fatal("bandwidth wasn't measured")
		}
		if n, err := e.m.usageStore().Bandwidth(ctx, acct, monthOf(now)); err != nil || n != want {
			t.Errorf("the account's bandwidth = %d, %v, want %d", n, err, want)
		}
	}

	e.edge.served(here, 1000)
	w.edge.served(away, 3000)
	read(4000)
	e.edge.served(here, 1500)
	w.edge.served(away, 5000)
	read(6500)

	// A round that can't read web2's edge counts the panel's own edge's,
	// and the next one what web2's served since it was last read.
	w.lost = true
	e.edge.served(here, 1600)
	w.edge.served(away, 6000)
	read(6600)
	w.lost = false
	w.edge.served(away, 7000)
	read(8600)

	// web2's edge started again: what it counted since is new.
	w.edge.restarted()
	w.edge.served(away, 300)
	read(8900)
}
