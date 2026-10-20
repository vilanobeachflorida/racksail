package network

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// liveInterface is what the server reports of one of its interfaces now.
func liveInterface(t *testing.T, e *modulestest.Env, name string) (system.Interface, []system.Route) {
	t.Helper()
	ctx := context.Background()
	ifaces, err := e.Machine.Backend().Network.Interfaces(ctx)
	if err != nil {
		t.Fatal(err)
	}
	routes, _ := e.Machine.Backend().Network.Routes(ctx)
	var routesOf []system.Route
	for _, r := range routes {
		if r.Interface == name {
			routesOf = append(routesOf, r)
		}
	}
	for _, i := range ifaces {
		if i.Name == name {
			return i, routesOf
		}
	}
	t.Fatalf("no interface %s", name)
	return system.Interface{}, nil
}

func hasAddress(ifc system.Interface, cidr string) bool {
	return slices.ContainsFunc(ifc.Addresses, func(a system.Address) bool { return a.CIDR == cidr })
}

func hasDefault(routes []system.Route, gateway string) bool {
	return slices.ContainsFunc(routes, func(r system.Route) bool { return isDefault(r.Destination) && r.Gateway == gateway })
}

// Configuring an interface takes it over with what it has: its addresses
// and gateways come along, and the preview shows them.
func TestConfiguringAnInterfaceKeepsWhatItHas(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	req := changeset.Request{Title: "Configure enp1s0", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Interface.Name(), Scope: store.ServerScope(), Spec: spec(t, InterfaceSpec{Name: "enp1s0", Type: TypeEthernet}),
	}}}
	preview := req
	preview.DryRun = true
	cs, err := e.Submit(t, preview)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, c := range cs.Changes {
		kinds[c.Kind+" "+string(c.Op)]++
	}
	if kinds["network.address update"] != 2 || kinds["network.route create"] != 2 {
		t.Errorf("the preview's changes = %v", kinds)
	}
	e.MustApply(t, req)
	ifc, routes := liveInterface(t, e, "enp1s0")
	if !strings.Contains(ifc.NetworkFile, "50-racksail-enp1s0") || !hasAddress(ifc, "203.0.113.10/24") || !hasAddress(ifc, "2001:db8::10/64") {
		t.Errorf("enp1s0 = %+v", ifc)
	}
	if !hasDefault(routes, "203.0.113.1") || !hasDefault(routes, "fe80::1") {
		t.Errorf("enp1s0's routes = %+v", routes)
	}
	for _, ip := range []string{"203.0.113.10", "2001:db8::10"} {
		if a := addressOf(t, e, ip); a.Spec.External || a.Spec.Interface != "enp1s0" {
			t.Errorf("%s = %+v", ip, a.Spec)
		}
	}
	keep(t, e, m)
}

// A VLAN on an interface Racksail doesn't configure yet takes the
// interface over too, rather than leaving it with nothing but the VLAN.
func TestAVLANKeepsWhatItsParentHas(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	e.MustApply(t, changeset.Request{Title: "Add a VLAN", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Interface.Name(), Scope: store.ServerScope(),
		Spec: spec(t, InterfaceSpec{Name: "vlan100", Type: TypeVLAN, Parent: "enp1s0", VLAN: 100}),
	}}})
	ifc, routes := liveInterface(t, e, "enp1s0")
	if !hasAddress(ifc, "203.0.113.10/24") || !hasDefault(routes, "203.0.113.1") {
		t.Errorf("enp1s0 = %+v, routes %+v", ifc, routes)
	}
	list, _ := listAll(context.Background(), e.Store, Interface)
	if len(list) != 2 {
		t.Errorf("interfaces = %d", len(list))
	}
	keep(t, e, m)
}

// What DHCP and router advertisements give isn't recorded as static, and
// an interface that has its IPv4 address from DHCP keeps asking for it, or
// the takeover is refused.
func TestTakingOverWhatDHCPGave(t *testing.T) {
	state := agent.NetworkState{
		Interfaces: []system.Interface{
			{Name: "enp1s0", Type: "ether", Addresses: []system.Address{
				{CIDR: "192.168.1.20/24", Scope: "global", Dynamic: true},
				{CIDR: "2001:db8::20/64", Scope: "global", Dynamic: true},
				{CIDR: "fe80::1234/64", Scope: "link"},
			}},
			{Name: "enp2s0", Type: "ether", Addresses: []system.Address{{CIDR: "10.0.0.5/8", Scope: "global"}}},
			{Name: "enp3s0", Type: "ether"},
			{Name: "bond9", Type: "bond"},
		},
		Routes: []system.Route{
			{Destination: "0.0.0.0/0", Gateway: "192.168.1.1", Interface: "enp1s0", Metric: 1024},
			{Destination: "::/0", Gateway: "fe80::1", Interface: "enp1s0", Metric: 1024},
			{Destination: "172.16.0.0/12", Gateway: "10.0.0.1", Interface: "enp2s0"},
			{Destination: "0.0.0.0/0", Gateway: "172.31.1.1", Interface: "enp2s0", Metric: 100},
		},
	}
	shared := &store.Object[AddressSpec, AddressStatus]{
		Meta: store.Meta{ID: "netip_shared", Revision: 3},
		Spec: AddressSpec{Address: "10.0.0.5", Prefix: 8, Interface: "enp2s0", External: true, Role: capabilities.AddressShared},
	}
	newAdoption := func() *adoption {
		return &adoption{state: state, cfg: &netConfig{addresses: []*store.Object[AddressSpec, AddressStatus]{shared}}, addresses: map[string]bool{}, routes: map[string]bool{}}
	}
	if err := newAdoption().adopt("enp1s0", "enp1s0", DHCPNone); !ErrKeepDHCP.Is(err) {
		t.Errorf("taking over a DHCP address without DHCP = %v", err)
	}
	a := newAdoption()
	if err := a.adopt("enp1s0", "enp1s0", DHCPv4); err != nil {
		t.Fatal(err)
	}
	// Nothing is recorded: DHCP and router advertisements give the
	// addresses and gateways again.
	if len(a.changes) != 0 {
		t.Errorf("changes = %+v", a.changes)
	}
	// An address of its own keeps the server reached over IPv4 without
	// DHCP.
	a = newAdoption()
	a.cfg.addresses = append(a.cfg.addresses, &store.Object[AddressSpec, AddressStatus]{Spec: AddressSpec{Address: "192.168.1.5", Prefix: 24, Interface: "enp1s0"}})
	if err := a.adopt("enp1s0", "enp1s0", DHCPNone); err != nil {
		t.Errorf("taking over with an address of its own = %v", err)
	}

	// A card's static address moves to the bond it becomes a port of,
	// with its routes; a gateway outside its network is reached on the
	// link.
	a = newAdoption()
	if err := a.adopt("enp2s0", "bond0", DHCPNone); err != nil {
		t.Fatal(err)
	}
	var routes []RouteSpec
	for _, c := range a.changes {
		switch c.Kind {
		case Address.Name():
			var s AddressSpec
			json.Unmarshal(c.Spec, &s)
			if c.Op != changeset.OpUpdate || c.ID != shared.ID || c.Revision != 3 || s.External || s.Interface != "bond0" {
				t.Errorf("the address's change = %+v %+v", c, s)
			}
		case Route.Name():
			var s RouteSpec
			json.Unmarshal(c.Spec, &s)
			routes = append(routes, s)
		}
	}
	if len(routes) != 2 || routes[0].Destination != "172.16.0.0/12" || routes[0].OnLink || routes[1].Destination != "" || !routes[1].OnLink || routes[1].Interface != "bond0" {
		t.Errorf("routes = %+v", routes)
	}
	// Doing it again adds nothing.
	n := len(a.changes)
	if err := a.adopt("enp2s0", "bond0", DHCPNone); err != nil || len(a.changes) != n {
		t.Errorf("adopting twice = %v, %d changes", err, len(a.changes))
	}

	// A VLAN's parent is configured with what it has; something else's
	// bond can't be.
	a = newAdoption()
	if err := a.configure("enp3s0"); err != nil || len(a.changes) != 1 || a.changes[0].Kind != Interface.Name() {
		t.Errorf("configuring a card = %v, %+v", err, a.changes)
	}
	if err := newAdoption().configure("bond9"); !ErrCantTakeOver.Is(err) {
		t.Errorf("configuring someone else's bond = %v", err)
	}
	if err := newAdoption().configure("enp9s0"); !ErrUplinkMissing.Is(err) {
		t.Errorf("configuring a card that isn't there = %v", err)
	}
}
