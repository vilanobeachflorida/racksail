package cluster

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// storeServer keeps a server as the store would have it, joined or not,
// without its reconciler reaching for an agent.
func storeServer(t *testing.T, e *modulestest.Env, spec ServerSpec, joined bool) store.ID {
	t.Helper()
	id := store.NewID(Server.Info().Prefix)
	st := ServerStatus{}
	if joined {
		now := time.Now().UTC()
		st.JoinedAt = &now
	}
	status, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Store.Write(t.Context(), store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(t.Context(), &store.Resource{
			Meta: store.Meta{ID: id, Kind: Server.Name(), Scope: store.ServerScope()}, Spec: modulestest.JSON(t, spec), Status: status,
		})
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

// elements are the addresses an allow set of Racksail's firewall holds.
func elements(t *testing.T, c agent.Client, v6 bool) []string {
	t.Helper()
	list, err := agent.ListFirewallElements.Call(t.Context(), c, agent.SetRefInput{Set: system.FirewallSet("allow", v6)}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range list.Elements {
		out = append(out, e.Value)
	}
	slices.Sort(out)
	return out
}

// Joined servers let each other through Racksail's firewall: a server's
// allow sets get the panel's addresses and those of the other joined
// servers, and lose those of a server that leaves, never what was put
// there by hand.
func TestPeering(t *testing.T) {
	ctx := t.Context()
	e, m := apiEnv(t)
	machine := sim.New(sim.Options{Hostname: "web2"})
	client := agent.NewLocal(machine.Backend(), nil)

	self := storeServer(t, e, ServerSpec{Name: "web2", Address: "10.0.0.12"}, true)
	var st ServerStatus
	if err := m.peer(ctx, client, self, &st); err != nil || st.Peers != nil {
		t.Fatalf("peering a server without Racksail's firewall = %v, %v", st.Peers, err)
	}

	ruleset := "table inet racksail {\n  set allow_v4 { type ipv4_addr; }\n  set allow_v6 { type ipv6_addr; }\n" +
		"  chain input { type filter hook input priority 0; policy drop; }\n}\n"
	if _, err := agent.ApplyFirewall.Call(ctx, client, agent.ApplyFirewallInput{Ruleset: ruleset}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.AddFirewallElements.Call(ctx, client, agent.SetElementsInput{
		Set: system.FirewallSet("allow", false), Elements: []system.SetElement{{Value: "198.51.100.7"}},
	}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	web3 := storeServer(t, e, ServerSpec{Name: "web3", Address: "10.0.0.13", PublicAddresses: []string{"2001:db8::13"}}, true)
	storeServer(t, e, ServerSpec{Name: "web4", Address: "10.0.0.14"}, false)

	if err := m.peer(ctx, client, self, &st); err != nil {
		t.Fatal(err)
	}
	v4, v6 := elements(t, client, false), elements(t, client, true)
	if !slices.Contains(v4, "10.0.0.13") || !slices.Contains(v6, "2001:db8::13") || !slices.Contains(v4, "198.51.100.7") {
		t.Errorf("allow sets = %v %v, want web3's addresses beside the one put there by hand", v4, v6)
	}
	if slices.Contains(v4, "10.0.0.12") || slices.Contains(v4, "10.0.0.14") {
		t.Errorf("allow sets = %v, want neither the server's own address nor one of a server that hasn't joined", v4)
	}
	for _, a := range m.serverAddrs(ctx, "") {
		if set := elements(t, client, a.Is6()); !slices.Contains(set, a.String()) {
			t.Errorf("the panel's address %s isn't let in: %v", a, set)
		}
	}
	if !slices.Contains(st.Peers, "10.0.0.13") || slices.Contains(st.Peers, "198.51.100.7") {
		t.Errorf("peers = %v, want what the cluster added and only that", st.Peers)
	}

	// web3 leaves the cluster.
	w, err := Server.Get(ctx, e.Store, web3)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Remove web3", Changes: []changeset.Change{{
		Op: changeset.OpDelete, Kind: Server.Name(), ID: web3, Revision: w.Revision,
	}}})
	if err := m.peer(ctx, client, self, &st); err != nil {
		t.Fatal(err)
	}
	v4, v6 = elements(t, client, false), elements(t, client, true)
	if slices.Contains(v4, "10.0.0.13") || slices.Contains(v6, "2001:db8::13") {
		t.Errorf("allow sets = %v %v after web3 left", v4, v6)
	}
	if !slices.Contains(v4, "198.51.100.7") {
		t.Errorf("allow sets = %v, the address put there by hand went too", v4)
	}
}

// firewalled gives web2 Racksail's firewall with an address let in by
// hand, and has the cluster peer it again.
func firewalled(t *testing.T, e *modulestest.Env, web2 store.ID, machine *sim.Machine) agent.Client {
	t.Helper()
	ctx := t.Context()
	client := agent.NewLocal(machine.Backend(), nil)
	ruleset := "table inet racksail {\n  set allow_v4 { type ipv4_addr; }\n  set allow_v6 { type ipv6_addr; }\n" +
		"  chain input { type filter hook input priority 0; policy drop; }\n}\n"
	if _, err := agent.ApplyFirewall.Call(ctx, client, agent.ApplyFirewallInput{Ruleset: ruleset}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.AddFirewallElements.Call(ctx, client, agent.SetElementsInput{
		Set: system.FirewallSet("allow", false), Elements: []system.SetElement{{Value: "198.51.100.7"}},
	}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := e.Runner.Reconcile(ctx, web2, nil); err != nil {
		t.Fatal(err)
	}
	s, err := Server.Get(ctx, e.Store, web2)
	if err != nil || len(s.Status.Peers) == 0 {
		t.Fatalf("web2 wasn't peered: %+v, %v", s.Status, err)
	}
	return client
}

// The module can't be turned off while the cluster has servers; removing
// it with its data removes them, each taking the addresses the cluster
// added out of its firewall while its agent still answers, never what was
// put there by hand.
func TestRemovingTheModuleUnpeers(t *testing.T) {
	e, _, web2, machine := clusterOfTwo(t)
	client := firewalled(t, e, web2, machine)
	s, err := Server.Get(t.Context(), e.Store, web2)
	if err != nil {
		t.Fatal(err)
	}
	allowed := append(elements(t, client, false), elements(t, client, true)...)
	for _, p := range s.Status.Peers {
		if !slices.Contains(allowed, p) {
			t.Fatalf("%s isn't let in while web2 is in the cluster: %v", p, allowed)
		}
	}

	e.Remove(t, "cluster", false)
	allowed = append(elements(t, client, false), elements(t, client, true)...)
	for _, p := range s.Status.Peers {
		if slices.Contains(allowed, p) {
			t.Errorf("%s is still let in after removing the module: %v", p, allowed)
		}
	}
	if !slices.Contains(allowed, "198.51.100.7") {
		t.Errorf("allow sets = %v, the address put there by hand went too", allowed)
	}
}

// An account's records point at the public addresses of the server it runs
// on, or at its address when it has none, and at the panel's own server's
// while it runs there.
func TestAccountAddresses(t *testing.T) {
	ctx := t.Context()
	e, m := apiEnv(t)
	web2 := storeServer(t, e, ServerSpec{Name: "web2", Address: "10.0.0.12", PublicAddresses: []string{"198.51.100.12", "2001:db8::12"}}, true)
	web3 := storeServer(t, e, ServerSpec{Name: "web3", Address: "10.0.0.13"}, true)
	on := func(server store.ID) store.ID {
		t.Helper()
		scope := e.Account(t)
		if err := (&servers{m: m}).Moved(ctx, scope.ID, server); err != nil {
			t.Fatal(err)
		}
		return scope.ID
	}
	c := &servers{m: m}
	for _, tc := range []struct {
		account store.ID
		want    []string
	}{
		{on(web2), []string{"198.51.100.12", "2001:db8::12"}},
		{on(web3), []string{"10.0.0.13"}},
		{e.Account(t).ID, nil},
	} {
		addrs, ok, err := c.AccountAddresses(ctx, e.Store, tc.account)
		var got []string
		for _, a := range addrs {
			got = append(got, a.String())
		}
		if err != nil || ok != (tc.want != nil) || !slices.Equal(got, tc.want) {
			t.Errorf("AccountAddresses = %v, %v, %v; want %v", got, ok, err, tc.want)
		}
	}
}
