package network

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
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

// A VLAN on an interface the server doesn't have is refused with the
// module's own answer however often it's asked for, as previews are.
// Refusing isn't failing, so the hook that takes parents over stays on and
// goes on refusing, and a VLAN on a card that is there still takes it over.
func TestAVLANOnAMissingParentIsRefused(t *testing.T) {
	e, _ := started(t, modulestest.Options{})
	vlan := func(parent string) changeset.Change {
		return changeset.Change{Op: changeset.OpCreate, Kind: Interface.Name(), Scope: store.ServerScope(),
			Spec: spec(t, InterfaceSpec{Name: "vlan100", Type: TypeVLAN, Parent: parent, VLAN: 100})}
	}
	for i := range hooks.BreakerThreshold + 1 {
		_, err := e.Submit(t, changeset.Request{Title: "Add a VLAN", DryRun: i < hooks.BreakerThreshold, Changes: []changeset.Change{vlan("enp9s0")}})
		if !ErrUplinkMissing.Is(err) || errors.Is(err, hooks.ErrHookFailed) || i18n.From(err).Status != http.StatusConflict {
			t.Fatalf("a VLAN on a missing card, the %d. time: %v", i+1, err)
		}
	}
	point := hooks.KindPoint(Interface.Name(), "create", changeset.StagePlan)
	if off := e.Hooks.Registry.Disabled(); len(off) != 0 || len(e.Hooks.Registry.For(point, hooks.Modify)) == 0 {
		t.Fatalf("refusals switched hooks off: %+v", off)
	}
	cs, err := e.Submit(t, changeset.Request{Title: "Add a VLAN", DryRun: true, Changes: []changeset.Change{vlan("enp1s0")}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(cs.Changes, func(c changeset.ResourceChange) bool {
		return c.Kind == Interface.Name() && c.Op == changeset.OpCreate && strings.Contains(string(c.After), `"enp1s0"`)
	}) {
		t.Errorf("the VLAN's card isn't taken over: %+v", cs.Changes)
	}
}

// A bridge on the local network goes on with what the network knows its
// card by. With anything else, the DHCP server would give the server
// another address, and whoever made the change couldn't reach the panel to
// keep it.
func TestALANBridgeKeepsTheAddressDHCPGave(t *testing.T) {
	ctx := context.Background()
	e, m := started(t, modulestest.Options{})
	e.MustApply(t, changeset.Request{Title: "Configure enp1s0", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Interface.Name(), Scope: store.ServerScope(), Spec: spec(t, InterfaceSpec{Name: "enp1s0", Type: TypeEthernet, DHCP: DHCPBoth}),
	}}})
	keep(t, e, m)
	card, _ := liveInterface(t, e, "enp1s0")
	if card.IAID == 0 || !hasAddress(card, "203.0.113.10/24") {
		t.Fatalf("the card before = %+v", card)
	}

	cs := e.MustApply(t, changeset.Request{Title: "Add a bridge", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Bridge.Name(), Scope: store.ServerScope(),
		Spec: spec(t, BridgeSpec{Name: "rsbr0", Mode: capabilities.BridgeLAN, Uplink: "enp1s0"}),
	}}})
	bridge, _ := liveInterface(t, e, "rsbr0")
	if !hasAddress(bridge, "203.0.113.10/24") || bridge.MAC != card.MAC || bridge.IAID != card.IAID {
		t.Errorf("the bridge = %+v, its card before = %+v", bridge, card)
	}
	keep(t, e, m)

	// What the bridge has of the card stays when something else about it
	// changes, and goes when it moves to another interface.
	id := cs.Changes[slices.IndexFunc(cs.Changes, func(c changeset.ResourceChange) bool { return c.Kind == Bridge.Name() })].ID
	e.MustApply(t, changeset.Request{Title: "Add a VLAN", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Interface.Name(), Scope: store.ServerScope(),
		Spec: spec(t, InterfaceSpec{Name: "vlan100", Type: TypeVLAN, Parent: "enp1s0", VLAN: 100}),
	}}})
	keep(t, e, m)
	vlan, _ := liveInterface(t, e, "vlan100")
	for _, c := range []struct {
		name   string
		change func(*BridgeSpec)
		mac    string
		iaid   uint32
	}{
		{"a note", func(s *BridgeSpec) { s.Note = "For the machines" }, card.MAC, card.IAID},
		{"another interface", func(s *BridgeSpec) { s.Uplink = "vlan100" }, vlan.MAC, 0},
		{"a MAC address of its own", func(s *BridgeSpec) { s.Uplink, s.MAC, s.IAID = "vlan100", "02:00:00:00:00:01", 7 }, "02:00:00:00:00:01", 7},
		{"behind NAT", func(s *BridgeSpec) {
			s.Mode, s.Uplink, s.Subnets = capabilities.BridgeNAT, "", []string{"10.64.9.0/24"}
		}, "", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			have, err := Bridge.Get(ctx, e.Store, id)
			if err != nil {
				t.Fatal(err)
			}
			next := have.Spec
			c.change(&next)
			cs, err := e.Submit(t, changeset.Request{Title: "Change the bridge", DryRun: true, Changes: []changeset.Change{{
				Op: changeset.OpUpdate, Kind: Bridge.Name(), ID: id, Revision: have.Revision, Spec: spec(t, next),
			}}})
			if err != nil {
				t.Fatal(err)
			}
			var after BridgeSpec
			for _, ch := range cs.Changes {
				if ch.ID == id {
					if err := json.Unmarshal(ch.After, &after); err != nil {
						t.Fatal(err)
					}
				}
			}
			if after.MAC != c.mac || after.IAID != c.iaid {
				t.Errorf("the bridge is known by %q and %d, want %q and %d", after.MAC, after.IAID, c.mac, c.iaid)
			}
		})
	}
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

// The DNS servers and domains the file an interface had named come with it,
// unless the change names its own.
func TestConfiguringAnInterfaceKeepsItsDNSServers(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	files := e.Machine.Backend().Files
	for _, d := range []string{"/etc/systemd", system.NetworkdDir} {
		if _, err := files.Stat(ctx, d); err != nil {
			if err := files.Mkdir(ctx, d, 0o755, system.Owner{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	installer := "[Match]\nName=enp1s0\n\n[Network]\nAddress=203.0.113.10/24\nGateway=203.0.113.1\nDNS=192.0.2.53\nDNS=2001:db8::53 dns.example\nDomains=example.com ~corp.example\n"
	if err := files.WriteFile(ctx, system.NetworkdDir+"/90-installer.network", []byte(installer), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Configure enp1s0", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Interface.Name(), Scope: store.ServerScope(), Spec: spec(t, InterfaceSpec{Name: "enp1s0", Type: TypeEthernet}),
	}}})
	list, err := listAll(ctx, e.Store, Interface)
	if err != nil || len(list) != 1 {
		t.Fatalf("interfaces = %v, %v", list, err)
	}
	if got := list[0].Spec; !slices.Equal(got.DNS, []string{"192.0.2.53", "2001:db8::53"}) || !slices.Equal(got.Domains, []string{"example.com", "~corp.example"}) {
		t.Errorf("enp1s0 = %+v", got)
	}
	keep(t, e, m)
}

func TestParseResolvers(t *testing.T) {
	for name, c := range map[string]struct {
		file         string
		dns, domains []string
	}{
		"none":         {"[Match]\nName=eth0\n[Network]\nDHCP=yes\n", nil, nil},
		"several":      {"[Network]\nDNS=9.9.9.9 149.112.112.112\nDNS=2620:fe::fe\nDomains=example.com\n", []string{"9.9.9.9", "149.112.112.112", "2620:fe::fe"}, []string{"example.com"}},
		"reset":        {"[Network]\nDNS=9.9.9.9\nDNS=\nDNS=1.1.1.1\n", []string{"1.1.1.1"}, nil},
		"other places": {"[Match]\nDNS=9.9.9.9\n[DHCPv4]\nUseDNS=no\n# DNS=8.8.8.8\n", nil, nil},
		"not plain":    {"[Network]\nDNS=9.9.9.9:53 1.1.1.1#cloudflare-dns.com fe80::1%eth0 192.0.2.1\n", []string{"192.0.2.1"}, nil},
	} {
		dns, domains := ParseResolvers([]byte(c.file))
		if !slices.Equal(dns, c.dns) || !slices.Equal(domains, c.domains) {
			t.Errorf("%s: %v, %v; want %v, %v", name, dns, domains, c.dns, c.domains)
		}
	}
}
