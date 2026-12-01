package capabilitiestest

import (
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

func TestCluster(t *testing.T) {
	own := agent.NewLocal(sim.New(sim.Options{Hostname: "one"}).Backend(), nil)
	other := agent.NewLocal(sim.New(sim.Options{Hostname: "two"}).Backend(), nil)
	c := NewCluster(capabilities.ClusterServer{Name: "one", Online: true}, own)
	two := store.NewID("srv")
	c.Join(capabilities.ClusterServer{ID: two, Name: "two", Online: true, Arch: "amd64", KVM: true}, other)

	servers, err := c.Servers(ctx, nil)
	if err != nil || len(servers) != 2 || servers[0].ID != "" || servers[1].ID != two {
		t.Fatalf("Servers = %+v, %v", servers, err)
	}
	if a, err := c.Agent(ctx, ""); err != nil || a != own {
		t.Errorf("the panel's own agent = %v, %v", a, err)
	}
	if a, err := c.Agent(ctx, two); err != nil || a != other {
		t.Errorf("the second server's agent = %v, %v", a, err)
	}
	if _, err := c.Agent(ctx, store.NewID("srv")); err == nil {
		t.Error("a server that didn't join answered")
	}
	vm := store.NewID("vm")
	if err := c.Moved(ctx, vm, two); err != nil {
		t.Fatal(err)
	}
	if got := c.Moves()[vm]; got != two {
		t.Errorf("the move recorded %q", got)
	}
	if err := c.Moved(ctx, vm, store.NewID("srv")); err == nil {
		t.Error("a move to a server that didn't join was recorded")
	}

	reg := capabilities.NewRegistry(capabilities.Options{})
	if err := reg.Add("cluster", capabilities.Servers.Provide(c)); err != nil {
		t.Fatal(err)
	}
	paired := func(a, b store.ID) bool {
		t.Helper()
		ok, err := capabilities.StandbyPaired(ctx, reg, nil, a, b)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if paired("", two) {
		t.Error("servers no pair joins are paired")
	}
	c.Pair("", two)
	if !paired("", two) || !paired(two, "") {
		t.Error("a standby pair doesn't join its primary and its standby both ways")
	}
	if paired(two, two) || paired("", store.NewID("srv")) {
		t.Error("a pair joins servers it doesn't name")
	}
	c.Unpair("", two)
	if paired("", two) {
		t.Error("a removed pair still joins its servers")
	}
	if ok, err := capabilities.StandbyPaired(ctx, capabilities.NewRegistry(capabilities.Options{}), nil, "", two); ok || err != nil {
		t.Errorf("without a cluster, servers are paired: %v, %v", ok, err)
	}
}
