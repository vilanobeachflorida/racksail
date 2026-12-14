package cluster

import (
	"context"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/updates"
)

// testModule is the module with its hub on a free loopback port.
func testModule() *Module {
	m := New()
	m.listen = "127.0.0.1:0"
	return m
}

// addServer adds a server with a join token and returns the token.
func addServer(t *testing.T, e *modulestest.Env, id store.ID, spec ServerSpec) string {
	t.Helper()
	token, kept, _, err := newToken(time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	applyGranted(t, e, changeset.Request{Title: "Add " + spec.Name, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Server.Name(), ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
		Secrets: map[string]string{"joinToken": kept},
	}}})
	return token
}

// applyGranted applies a change set as the module's own API does when it
// gives a server a join token.
func applyGranted(t *testing.T, e *modulestest.Env, req changeset.Request) {
	t.Helper()
	req.Actor = e.Admin
	cs, err := e.Pipeline.Submit(grantTokens(context.Background()), req)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := e.Queue.Wait(ctx, cs.Job); err != nil {
		t.Fatal(err)
	}
	if final, err := e.Pipeline.Get(ctx, cs.ID); err != nil || final.State != changeset.StateApplied {
		t.Fatalf("%s: %+v, %v", req.Title, final, err)
	}
	e.Settle(t)
}

// TestJoinConnectAndPlace joins a simulated server through the module's
// real hub: the token works once, the agent connects out over mutual TLS,
// the panel reads the server's capacity through it, and placement then
// sends accounts there and refuses unsuitable servers.
func TestJoinConnectAndPlace(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m := testModule()
	e := modulestest.New(t, modulestest.Options{}, withStandIns([]modules.Module{modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall())), modulestest.StandIn("dns"), m})...)
	e.TurnOn(t, "network")
	e.TurnOn(t, "cluster")

	id := store.NewID(Server.Info().Prefix)
	token := addServer(t, e, id, ServerSpec{Name: "web2", Roles: []string{RoleWeb}, Address: "10.0.0.12"})
	e.Settle(t)
	s, err := Server.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if s.Status.Phase != store.PhasePending || s.Status.TokenExpires == nil {
		t.Fatalf("before joining: phase %s, token expires %v, %q", s.Status.Phase, s.Status.TokenExpires, s.Status.Message)
	}
	// Join tokens come only from the module's own API, which checks the
	// join permission and the lifetime: the generic endpoints can set none,
	// on a server being added or one already there.
	_, chosen, _, err := newToken(1000*time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.Submit(t, changeset.Request{Title: "Choose web2's token", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Server.Name(), ID: id, Revision: s.Revision, Spec: modulestest.JSON(t, s.Spec),
		Secrets: map[string]string{"joinToken": chosen},
	}}})
	if !ErrTokenByHand.Is(err) {
		t.Errorf("a join token set through a generic update: %v", err)
	}
	_, err = e.Submit(t, changeset.Request{Title: "Add web3 with a chosen token", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Server.Name(), Scope: store.ServerScope(), Spec: modulestest.JSON(t, ServerSpec{Name: "web3"}),
		Secrets: map[string]string{"joinToken": chosen},
	}}})
	if !ErrTokenByHand.Is(err) {
		t.Errorf("a join token set through a generic create: %v", err)
	}
	relabelled := s.Spec
	relabelled.Labels = map[string]string{"region": "eu"}
	e.MustApply(t, changeset.Request{Title: "Label web2", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Server.Name(), ID: id, Revision: s.Revision, Spec: modulestest.JSON(t, relabelled),
	}}})

	h, addr := m.running()
	if h == nil {
		t.Fatal("the hub doesn't run while the cluster has a server")
	}
	m.hub.mu.Lock()
	fingerprint := m.hub.ca.Fingerprint()
	m.hub.mu.Unlock()

	if _, err := agent.Join(ctx, addr, "not-the-token", fingerprint, "web2.example.net"); err == nil {
		t.Fatal("a wrong token joined")
	}
	creds, err := agent.Join(ctx, addr, token, fingerprint, "web2.example.net")
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	if ident, _ := creds.Identity(); ident.Server != string(id) {
		t.Fatalf("joined as %+v, want server %s", ident, id)
	}
	if _, err := agent.Join(ctx, addr, token, fingerprint, "web2.example.net"); err == nil {
		t.Fatal("a join token worked twice")
	}

	machine := sim.New(sim.Options{Hostname: "web2"})
	conn := &agent.Connector{Addr: addr, Credentials: creds, Server: agent.NewServer(machine.Backend(), updates.Build().Version, nil), Conns: 2}
	connDone := make(chan error, 1)
	go func() { connDone <- conn.Run(ctx) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if ok, _ := m.online(id); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the server's agent never connected")
		}
		time.Sleep(50 * time.Millisecond)
	}

	if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	s, err = Server.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if s.Status.JoinedAt == nil || s.Status.Hostname != "web2.example.net" || s.Spec.JoinToken != "" {
		t.Fatalf("after joining: joined %v as %q, token %q", s.Status.JoinedAt, s.Status.Hostname, s.Spec.JoinToken)
	}
	if !s.Status.Online || s.Status.Phase != store.PhaseReady || s.Status.MemoryBytes == 0 || s.Status.Skew != SkewSame {
		t.Fatalf("after connecting: online %v, phase %s %q, memory %d, skew %q",
			s.Status.Online, s.Status.Phase, s.Status.Message, s.Status.MemoryBytes, s.Status.Skew)
	}
	if s.Status.Protocol != agent.ProtocolVersion {
		t.Errorf("the server's agent speaks version %q of the agent protocol, as its status has it, not %s", s.Status.Protocol, agent.ProtocolVersion)
	}
	if joined, _, err := e.Events.QueryEvents(ctx, events.Query{Types: []string{EventJoined}}); err != nil || len(joined) != 1 {
		t.Errorf("%d joined events, want 1 (%v)", len(joined), err)
	}

	// Calls reach the server's agent through the cluster.servers
	// capability, which is how reconcilers of placed resources run there.
	c := &servers{m: m}
	client, err := c.Agent(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := agent.GetFacts.Call(ctx, client, agent.Empty{}, agent.CallOptions{})
	if err != nil || facts.Hostname != "web2" {
		t.Fatalf("facts through the hub = %+v, %v", facts, err)
	}
	list, err := c.Servers(ctx, e.Store)
	if err != nil || len(list) != 2 || list[1].ID != id || !list[1].Online || list[1].Address.String() != "10.0.0.12" {
		t.Fatalf("cluster servers = %+v, %v", list, err)
	}

	// Placement keeps accounts off the panel's own server, so web2 takes
	// the next one.
	next, ranked, err := m.Suggest(ctx, e.Store, RoleWeb)
	if err != nil || next.ID != id {
		t.Fatalf("next = %+v, ranked %+v, %v", next, ranked, err)
	}

	// An account placed by hand goes only where placement would put it:
	// not on a server outside the cluster, nor on a drained one.
	open := func(slug string, server store.ID) error {
		acct := store.NewID(account.Kind.Info().Prefix)
		_, err := e.Submit(t, changeset.Request{Title: "Open " + slug, Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: account.Kind.Name(), ID: acct, Scope: store.AccountScope(acct), Server: server,
			Spec: modulestest.JSON(t, account.AccountSpec{Slug: slug, Name: "Account " + slug}),
		}}})
		return err
	}
	if err := open("ghost", "srv_ghost"); !ErrNoServer.Is(err) {
		t.Errorf("an account placed on a server outside the cluster: %v", err)
	}

	// A server that hosts an account can't be removed until it is moved.
	placed := store.NewID(account.Kind.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{
			Meta: store.Meta{ID: placed, Kind: account.Kind.Name(), Scope: store.AccountScope(placed), Server: id},
			Spec: modulestest.JSON(t, account.AccountSpec{Slug: "placed", Name: "Placed"}),
		})
	}); err != nil {
		t.Fatal(err)
	}
	s, _ = Server.Get(ctx, e.Store, id)
	_, err = e.Submit(t, changeset.Request{Title: "Remove web2", Changes: []changeset.Change{{
		Op: changeset.OpDelete, Kind: Server.Name(), ID: id, Revision: s.Revision,
	}}})
	if !ErrServerHosts.Is(err) {
		t.Errorf("removing a server that hosts an account: %v", err)
	}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Purge(ctx, placed)
	}); err != nil {
		t.Fatal(err)
	}

	// A resource of any other kind placed there holds it as well, as a
	// virtual machine another module moved to it does.
	other := store.NewID(Placement.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{
			Meta: store.Meta{ID: other, Kind: Placement.Name(), Scope: store.ServerScope(), Server: id},
			Spec: []byte(`{}`),
		})
	}); err != nil {
		t.Fatal(err)
	}
	s, _ = Server.Get(ctx, e.Store, id)
	_, err = e.Submit(t, changeset.Request{Title: "Remove web2", Changes: []changeset.Change{{
		Op: changeset.OpDelete, Kind: Server.Name(), ID: id, Revision: s.Revision,
	}}})
	if !ErrServerHosts.Is(err) {
		t.Errorf("removing a server another resource is placed on: %v", err)
	}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Purge(ctx, other)
	}); err != nil {
		t.Fatal(err)
	}

	// Nor can the standby panel's server go, or one a move that hasn't
	// finished goes to; a finished move doesn't hold it.
	for _, c := range []struct {
		r    *store.Resource
		want interface{ Is(error) bool }
	}{
		{&store.Resource{Meta: store.Meta{ID: store.NewID(PanelStandby.Info().Prefix), Kind: PanelStandby.Name(), Scope: store.ServerScope()},
			Spec: modulestest.JSON(t, PanelStandbySpec{Server: id})}, ErrServerPanel},
		{&store.Resource{Meta: store.Meta{ID: store.NewID(Move.Info().Prefix), Kind: Move.Name(), Scope: store.ServerScope()},
			Spec: modulestest.JSON(t, MoveSpec{Account: "acct_moving", To: id}), Status: modulestest.JSON(t, MoveStatus{Stage: StageCopying})}, ErrServerMoving},
		{&store.Resource{Meta: store.Meta{ID: store.NewID(Move.Info().Prefix), Kind: Move.Name(), Scope: store.ServerScope()},
			Spec: modulestest.JSON(t, MoveSpec{Account: "acct_moved", To: id}), Status: modulestest.JSON(t, MoveStatus{Stage: StageFinished})}, nil},
	} {
		if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error { return tx.Create(ctx, c.r) }); err != nil {
			t.Fatal(err)
		}
		s, _ = Server.Get(ctx, e.Store, id)
		cs, err := e.Submit(t, changeset.Request{Title: "Remove web2", DryRun: true, Changes: []changeset.Change{{
			Op: changeset.OpDelete, Kind: Server.Name(), ID: id, Revision: s.Revision,
		}}})
		switch {
		case c.want == nil && err != nil:
			t.Errorf("a finished move holds the server it went to: %v", err)
		case c.want == nil && cs.State != changeset.StatePlanned:
			t.Errorf("previewing the removal ended %s", cs.State)
		case c.want != nil && !c.want.Is(err):
			t.Errorf("removing a server a %s uses: %v", c.r.Kind, err)
		}
		if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error { return tx.Purge(ctx, c.r.ID) }); err != nil {
			t.Fatal(err)
		}
	}

	drained := s.Spec
	drained.Drain = true
	e.MustApply(t, changeset.Request{Title: "Drain web2", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Server.Name(), ID: id, Revision: s.Revision, Spec: modulestest.JSON(t, drained),
	}}})
	e.Settle(t)
	if _, _, err := m.Suggest(ctx, e.Store, RoleWeb); err == nil {
		t.Error("a drained server still takes accounts")
	}
	if err := open("drained", id); !ErrNotPlaceable.Is(err) {
		t.Errorf("an account placed on a drained server: %v", err)
	}

	// A server that runs the panel's release already has nothing to
	// install.
	s, _ = Server.Get(ctx, e.Store, id)
	if out, err := m.upgrade(ctx, s); err != nil || out.To != updates.Build().Version {
		t.Errorf("upgrading a server on the panel's release = %+v, %v", out, err)
	}

	// Removing the server cuts it off and stops the hub, the cluster
	// having no server left.
	s, _ = Server.Get(ctx, e.Store, id)
	e.MustApply(t, changeset.Request{Title: "Remove web2", Changes: []changeset.Change{{
		Op: changeset.OpDelete, Kind: Server.Name(), ID: id, Revision: s.Revision,
	}}})
	e.Settle(t)
	if h, _ := m.running(); h != nil {
		t.Error("the hub still runs with no server in the cluster")
	}
	cancel()
	<-connDone
}
