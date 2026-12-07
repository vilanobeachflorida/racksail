package cluster

import (
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// TestLifecycle turns the module on, adds a server waiting to join and
// placement settings, and removes the module with its data: the hub stops,
// the firewall closes again and nothing is left on the machine.
func TestLifecycle(t *testing.T) {
	m := testModule()
	fw := capabilitiestest.NewFirewall()
	modulestest.Lifecycle(t, m, modulestest.Use{
		// The network module, which keeps the firewall, is always on.
		Setup: func(t *testing.T, e *modulestest.Env) { e.TurnOn(t, "network") },
		// A server added through the generic endpoints has no join token,
		// which only the module's own API makes; it waits to join all the
		// same.
		Changes: func(e *modulestest.Env) []changeset.Change {
			return []changeset.Change{
				{Op: changeset.OpCreate, Kind: Server.Name(), Scope: store.ServerScope(),
					Spec: modulestest.JSON(t, ServerSpec{Name: "web2", Address: "203.0.113.12", Roles: []string{RoleWeb, RoleDNS},
						Labels: map[string]string{"region": "eu"}})},
				{Op: changeset.OpCreate, Kind: Placement.Name(), Scope: store.ServerScope(),
					Spec: modulestest.JSON(t, PlacementSpec{Strategy: StrategyPacked, IncludePanel: true})},
			}
		},
		Check: func(t *testing.T, e *modulestest.Env) {
			if h, addr := m.running(); h == nil || m.HubAddress() != addr {
				t.Errorf("while a server waits to join, the hub runs at %q, and says %q", addr, m.HubAddress())
			}
			list, _, err := Server.List(t.Context(), e.Store, store.Query{})
			if err != nil || len(list) != 1 || list[0].Status.Phase != store.PhasePending {
				t.Fatalf("servers = %+v, %v", list, err)
			}
			p, _, err := Placement.List(t.Context(), e.Store, store.Query{})
			if err != nil || len(p) != 1 || p[0].Status.Phase != store.PhaseReady {
				t.Fatalf("placement = %+v, %v", p, err)
			}
			if !fw.Opened("tcp", agent.DefaultHubPort) || !fw.Opened("tcp", system.MigrationPort) {
				t.Error("the firewall doesn't let the server reach the hub and Incus")
			}
			openings, _ := fw.Openings(t.Context(), e.Store, list[0].ID)
			for _, o := range openings {
				if len(o.From) != 1 || o.From[0].String() != "203.0.113.12/32" {
					t.Errorf("opening %s lets in %v, want the server's address alone", o.Name, o.From)
				}
			}
		},
	}, withStandIns([]modules.Module{modulestest.StandIn("network", capabilities.Firewall.Provide(fw)), modulestest.StandIn("dns")})...)
	if h, _ := m.running(); h != nil || m.HubAddress() != "" {
		t.Errorf("the hub still runs at %q after the module was removed", m.HubAddress())
	}
}

func TestOpeningsFor(t *testing.T) {
	if got := openingsFor(ServerSpec{Name: "web2"}, true); len(got) != 1 || got[0].Port != agent.DefaultHubPort || len(got[0].From) != 0 {
		t.Errorf("a server without an address: %+v", got)
	}
	got := openingsFor(ServerSpec{Name: "web2", Address: "fd00::12"}, true)
	if len(got) != 2 || got[1].Port != system.MigrationPort || got[1].From[0].String() != "fd00::12/128" {
		t.Errorf("a server on the panel's private network: %+v", got)
	}
	// A private address the panel can't reach directly: the server comes
	// from some other address, so only the hub opens, to everyone.
	got = openingsFor(ServerSpec{Name: "web2", Address: "10.0.0.12"}, false)
	if len(got) != 1 || len(got[0].From) != 0 {
		t.Errorf("a server on a private network the panel isn't on: %+v", got)
	}
	got = openingsFor(ServerSpec{Name: "web2", Address: "203.0.113.12"}, false)
	if len(got) != 2 || got[0].From[0].String() != "203.0.113.12/32" {
		t.Errorf("a server with a public address: %+v", got)
	}
}
