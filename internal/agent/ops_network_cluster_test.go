package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The cluster's sets of networks and ports take those alone, keep what
// they hold when the ruleset is applied again, and keep it for the next
// boot.
func TestClusterPortElements(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	ruleset, err := system.FirewallPolicy{Open: []system.PortRule{{Protocol: "tcp", Ports: []string{"22"}}}}.Render()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyFirewall.Call(ctx, c, ApplyFirewallInput{Ruleset: string(ruleset)}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	ports := system.FirewallSet(system.ClusterTCPSet, false)
	for _, in := range []SetElementsInput{
		{Set: ports, Elements: []system.SetElement{{Value: "10.0.0.12"}}},
		{Set: ports, Elements: []system.SetElement{{Value: "10.0.0.12 . 3306 } accept"}}},
		{Set: system.FirewallSet("cluster", false), Elements: []system.SetElement{{Value: "10.0.0.12 . 3306"}}},
	} {
		if err := in.Validate(); err == nil {
			t.Errorf("%s took %q", in.Set.Set, in.Elements[0].Value)
		}
	}
	add := SetElementsInput{Set: ports, Elements: []system.SetElement{{Value: "10.0.0.12 . 3306"}, {Value: "10.0.1.0/24 . 5432"}}}
	if _, err := AddFirewallElements.Call(ctx, c, add, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	// What runs on the server opens its ports to everyone, or ranges of
	// them, in the open sets, which take nothing but networks and ports.
	open := system.FirewallSet(system.ClusterOpenUDPSet, true)
	if err := (SetElementsInput{Set: open, Elements: []system.SetElement{{Value: "2001:db8::1"}}}).Validate(); err == nil {
		t.Error("the open set took an address without a port")
	}
	opened := SetElementsInput{Set: open, Elements: []system.SetElement{{Value: "::/0 . 53"}, {Value: "2001:db8::/64 . 60000-61000"}}}
	if _, err := AddFirewallElements.Call(ctx, c, opened, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := m.Backend().Firewall.Apply(ctx, ruleset); err != nil {
		t.Fatal(err)
	}
	list, err := ListFirewallElements.Call(ctx, c, SetRefInput{Set: ports}, CallOptions{})
	if err != nil || len(list.Elements) != 2 {
		t.Fatalf("after applying the ruleset again = %+v, %v", list, err)
	}
	if list, err := ListFirewallElements.Call(ctx, c, SetRefInput{Set: open}, CallOptions{}); err != nil || len(list.Elements) != 2 {
		t.Fatalf("the open set after applying the ruleset again = %+v, %v", list, err)
	}
	if _, err := PersistFirewall.Call(ctx, c, Empty{}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	saved, err := m.Backend().Files.ReadFile(ctx, system.FirewallBootFile, 1<<20)
	if err != nil || !strings.Contains(string(saved), "add element inet racksail cluster_tcp_v4 { 10.0.0.12 . 3306, 10.0.1.0/24 . 5432 }") {
		t.Errorf("boot file = %s, %v", saved, err)
	}
}
