package cluster

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// portsOf stands in for the databases module's provisioning, of which the
// cluster asks only which ports to open.
type portsOf struct {
	capabilities.DatabaseProvisioning
	mu    sync.Mutex
	ports []capabilities.ClusterPort
}

func (p *portsOf) ClusterPorts(ctx context.Context, rd store.Reader) ([]capabilities.ClusterPort, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.ports), nil
}

func (p *portsOf) set(ports ...capabilities.ClusterPort) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ports = ports
}

func single(v string) netip.Prefix {
	a := netip.MustParseAddr(v)
	return netip.PrefixFrom(a, a.BitLen())
}

// What runs on a server and takes connections from others has its port
// opened in that server's firewall to those servers alone, the panel's own
// server's included, and closed once nothing takes them any more.
func TestPortsOpenToTheirServersAlone(t *testing.T) {
	ctx := t.Context()
	ports := &portsOf{}
	e, m, web2, machine := clusterOfTwoWith(t, nil, nil, modulestest.StandIn("databases", capabilities.Databases.Provide(ports)))
	e.TurnOn(t, "databases")
	remote := agent.NewLocal(machine.Backend(), nil)
	for _, c := range []agent.Client{e.Agent, remote} {
		if _, err := agent.ApplyFirewall.Call(ctx, c, agent.ApplyFirewallInput{Ruleset: racksailRuleset(t)}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	ports.set(
		capabilities.ClusterPort{Server: web2, Port: 3306, From: []netip.Prefix{single("10.0.0.10"), single("2001:db8::10")}},
		capabilities.ClusterPort{Server: web2, Port: 3307, From: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}},
		capabilities.ClusterPort{Port: 5432, From: []netip.Prefix{single("10.0.0.12")}},
	)
	servers, err := listServers(ctx, e.Store)
	if err != nil {
		t.Fatal(err)
	}
	m.openPorts(ctx, servers)
	if got := setElements(t, remote, system.ClusterTCPSet, false); strings.Join(got, ", ") != "10.0.0.10 . 3306, 203.0.113.0/24 . 3307" {
		t.Errorf("web2 opens %q", got)
	}
	if got := setElements(t, remote, system.ClusterTCPSet, true); strings.Join(got, ", ") != "2001:db8::10 . 3306" {
		t.Errorf("web2 opens %q over IPv6", got)
	}
	if got := setElements(t, e.Agent, system.ClusterTCPSet, false); strings.Join(got, ", ") != "10.0.0.12 . 5432" {
		t.Errorf("the panel's server opens %q", got)
	}

	ports.set(capabilities.ClusterPort{Server: web2, Port: 3306, From: []netip.Prefix{single("10.0.0.10")}})
	m.openPorts(ctx, servers)
	if got := setElements(t, remote, system.ClusterTCPSet, false); strings.Join(got, ", ") != "10.0.0.10 . 3306" {
		t.Errorf("web2 opens %q", got)
	}
	if got := append(setElements(t, remote, system.ClusterTCPSet, true), setElements(t, e.Agent, system.ClusterTCPSet, false)...); len(got) != 0 {
		t.Errorf("what nothing takes is still open: %q", got)
	}
}

// A port opens as soon as what takes connections on it changes, such as a
// database user for a site on another server, rather than at the minute's
// reading, and closes as soon as nothing does any more.
func TestPortsOpenOnceTheirUsersChange(t *testing.T) {
	ctx := t.Context()
	ports := &portsOf{}
	e, _, web2, machine := clusterOfTwoWith(t, nil, nil, modulestest.StandIn("databases", capabilities.Databases.Provide(ports)))
	e.TurnOn(t, "databases")
	remote := agent.NewLocal(machine.Backend(), nil)
	if _, err := agent.ApplyFirewall.Call(ctx, remote, agent.ApplyFirewallInput{Ruleset: racksailRuleset(t)}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	changed := func(typ string) {
		t.Helper()
		if err := e.Events.Publish(ctx, events.Event{Type: typ, Severity: events.SeverityInfo, Message: "Something changed."}); err != nil {
			t.Fatal(err)
		}
	}
	opens := func(want string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			got := strings.Join(setElements(t, remote, system.ClusterTCPSet, false), ", ")
			if got == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("web2 opens %q, want %q", got, want)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	ports.set(capabilities.ClusterPort{Server: web2, Port: 3306, From: []netip.Prefix{single("10.0.0.10")}})
	changed("databases.user.created")
	opens("10.0.0.10 . 3306")
	ports.set()
	changed(webSiteKind + ".deleted")
	opens("")
	// A database server moving to web2, as a failover or a move takes one.
	ports.set(capabilities.ClusterPort{Server: web2, Port: 5432, From: []netip.Prefix{single("10.0.0.10")}})
	changed(EventMoved)
	opens("10.0.0.10 . 5432")
}

// Turning off the module whose servers take other servers' connections
// closes their ports, as what provides them goes with it.
func TestPortsCloseWithTheirModule(t *testing.T) {
	ctx := t.Context()
	ports := &portsOf{}
	e, _, web2, machine := clusterOfTwoWith(t, nil, nil, modulestest.StandIn("databases", capabilities.Databases.Provide(ports)))
	e.TurnOn(t, "databases")
	remote := agent.NewLocal(machine.Backend(), nil)
	if _, err := agent.ApplyFirewall.Call(ctx, remote, agent.ApplyFirewallInput{Ruleset: racksailRuleset(t)}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	opens := func(want string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			got := strings.Join(setElements(t, remote, system.ClusterTCPSet, false), ", ")
			if got == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("web2 opens %q, want %q", got, want)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	ports.set(capabilities.ClusterPort{Server: web2, Port: 3306, From: []netip.Prefix{single("10.0.0.10")}})
	if err := e.Events.Publish(ctx, events.Event{Type: "databases.user.created", Severity: events.SeverityInfo, Message: "A user was made."}); err != nil {
		t.Fatal(err)
	}
	opens("10.0.0.10 . 3306")
	e.TurnOff(t, "databases")
	opens("")
}

// databaseServerStandIn stands in for the databases module's servers.
var databaseServerStandIn = store.Define[serverStandInSpec, store.Status](store.KindInfo{
	Name: databaseServerKind, Prefix: "tdbserver", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeAccount},
	Title: "Database server", Plural: "servers", Description: "A database server, for the cluster's tests.",
})

type serverStandInSpec struct {
	Name   string `json:"name"`
	Engine string `json:"engine"`
	// Replica is where the server keeps its replica, as the databases
	// module's servers say.
	Replica *standInReplica `json:"replica,omitempty"`
}

type standInReplica struct {
	On store.ID `json:"on,omitempty"`
}

// databaseStandInSpec is a database's or a user's, on its server.
type databaseStandInSpec struct {
	Name   string   `json:"name"`
	Server store.ID `json:"server,omitempty"`
}

// readyStandIn reconciles a stand-in to ready, doing nothing.
type readyStandIn[S any] struct{}

func (readyStandIn[S]) Plan(ctx context.Context, obj *store.Object[S, store.Status], req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (readyStandIn[S]) Apply(ctx context.Context, obj *store.Object[S, store.Status], plan reconcile.Plan, ex reconcile.Executor) (store.Status, error) {
	st := obj.Status
	return st, reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st, time.Now())
}

// databaseUserStandIn stands in for the databases module's users.
var databaseUserStandIn = store.Define[databaseStandInSpec, store.Status](store.KindInfo{
	Name: databaseUserKind, Prefix: "tdbuser", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeAccount},
	Title: "Database user", Plural: "users", Description: "A database user, for the cluster's tests.",
})

type databaseServersModule struct{ modules.Base }

func (databaseServersModule) Kinds() []store.Kind {
	return []store.Kind{databaseServerStandIn, databaseUserStandIn, databaseKind}
}

func (databaseServersModule) Reconcilers() []reconcile.Reconciler {
	return []reconcile.Reconciler{
		reconcile.Typed(databaseServerStandIn, readyStandIn[serverStandInSpec]{}),
		reconcile.Typed(databaseUserStandIn, readyStandIn[databaseStandInSpec]{}),
		reconcile.Typed(databaseKind, readyStandIn[databaseStandInSpec]{}),
	}
}

func newDatabaseServersModule() databaseServersModule {
	return databaseServersModule{modules.NewBase([]byte(`id: databases
name: Databases
description: Database servers, for the cluster's tests.
version: 0.1.0
license: AGPL-3.0-or-later
category: hosting
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 1, activeMemoryMB: 4, diskMB: 1}
upstream: []
`))}
}

// An account's own database servers, its dedicated ones and its sites'
// caches, run beside its files on its server, which needs no databases
// role for them; a move takes its caches along and refuses an account with
// a dedicated server, whose data doesn't move as files do.
func TestAccountDatabaseServers(t *testing.T) {
	ctx := t.Context()
	e, m, web2, _ := clusterOfTwoWith(t, nil, nil, newDatabaseServersModule())
	e.TurnOn(t, "databases")
	scope := e.Account(t)
	if err := (&servers{m: m}).Moved(ctx, scope.ID, web2); err != nil {
		t.Fatal(err)
	}
	cache, dedicated := store.NewID("tdbserver"), store.NewID("tdbserver")
	e.MustApply(t, changeset.Request{Title: "The account's cache", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: databaseServerKind, ID: cache, Scope: scope,
		Spec: modulestest.JSON(t, serverStandInSpec{Name: "cache-1", Engine: "valkey"}),
	}}})
	if r, err := e.Store.Get(ctx, cache); err != nil || r.Server != web2 {
		t.Fatalf("the account's cache runs on %q, %v", r.Server, err)
	}
	resources, err := m.movable(ctx, scope.ID, web2)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(resources, func(r *store.Resource) bool { return r.ID == cache }) {
		t.Error("a move leaves the account's cache behind")
	}
	move := func() error {
		_, err := e.Submit(t, changeset.Request{Title: "Move the account", DryRun: true, Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: Move.Name(), Scope: store.ServerScope(),
			Spec: modulestest.JSON(t, MoveSpec{Account: scope.ID, To: ""}),
		}}})
		return err
	}
	if err := move(); err != nil {
		t.Errorf("moving an account with a cache: %v", err)
	}

	e.MustApply(t, changeset.Request{Title: "The account's own server", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: databaseServerKind, ID: dedicated, Scope: scope,
		Spec: modulestest.JSON(t, serverStandInSpec{Name: "acme-mariadb118", Engine: "mariadb"}),
	}}})
	if r, err := e.Store.Get(ctx, dedicated); err != nil || r.Server != web2 {
		t.Fatalf("the account's own server runs on %q, %v", r.Server, err)
	}
	if err := move(); !ErrMoveDatabaseServer.Is(err) {
		t.Errorf("moving an account with a server of its own: %v", err)
	}
}

// Once an account moves, its database users and the servers of its
// databases are reconciled again, for the hosts and rules that let it in
// from where it runs now; once a database server moves, so are its users
// and the sites and apps of the accounts whose databases it keeps, which
// reach it at its new address.
func TestReconnectAfterMoving(t *testing.T) {
	ctx := t.Context()
	e, m, web2, _ := clusterOfTwoWith(t, nil, nil, newDatabaseServersModule())
	e.TurnOn(t, "databases")
	scope := e.Account(t)
	srv, db, user, page := store.NewID("tdbserver"), store.NewID(databaseKind.Info().Prefix), store.NewID("tdbuser"), store.NewID(pageKind.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		for _, r := range []*store.Resource{
			{Meta: store.Meta{ID: srv, Kind: databaseServerKind, Scope: store.ServerScope(), Server: web2}, Spec: modulestest.JSON(t, serverStandInSpec{Name: "shared", Engine: "mariadb"})},
			{Meta: store.Meta{ID: db, Kind: databaseKindName, Scope: scope, Server: web2}, Spec: modulestest.JSON(t, databaseStandInSpec{Name: "blog", Server: srv})},
			{Meta: store.Meta{ID: user, Kind: databaseUserKind, Scope: scope, Server: web2}, Spec: modulestest.JSON(t, databaseStandInSpec{Name: "blog", Server: srv})},
			{Meta: store.Meta{ID: page, Kind: pageKind.Name(), Scope: scope}, Spec: modulestest.JSON(t, pageSpec{Name: "blog"})},
		} {
			if err := tx.Create(ctx, r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ids := func(list []reconnection) []string {
		var out []string
		for _, r := range list {
			out = append(out, string(r.id))
		}
		slices.Sort(out)
		return out
	}
	want := func(id ...store.ID) []string {
		var out []string
		for _, v := range id {
			out = append(out, string(v))
		}
		slices.Sort(out)
		return out
	}
	account, err := e.Store.Get(ctx, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(m.reconnecting(ctx, []*store.Resource{account})); !slices.Equal(got, want(user, srv)) {
		t.Errorf("after the account moved: %v", got)
	}
	server, err := e.Store.Get(ctx, srv)
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(m.reconnecting(ctx, []*store.Resource{server})); !slices.Equal(got, want(user, page)) {
		t.Errorf("after the database server moved: %v", got)
	}
}
