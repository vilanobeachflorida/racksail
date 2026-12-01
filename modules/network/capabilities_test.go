package network

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func TestAddressAllocation(t *testing.T) {
	e, _ := started(t, modulestest.Options{})
	ctx := context.Background()
	addrs, err := capabilities.Addresses.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	acct := e.Account(t)
	site := capabilities.Owner{ID: store.NewID("site"), Kind: "web.site", Scope: acct}
	shared, err := addrs.For(ctx, e.Store, site)
	if err != nil || len(shared) != 2 || shared[0].IP != mustAddr("203.0.113.10") || shared[1].IP != mustAddr("2001:db8::10") {
		t.Fatalf("a site without its own = %+v, %v", shared, err)
	}
	if _, err := addrs.Assign(ctx, e.Store, capabilities.AddressRequest{Owner: capabilities.Owner{ID: acct.ID, Kind: "core.account", Scope: acct}}); !ErrNoFreeAddress.Is(err) {
		t.Errorf("nothing free: %v", err)
	}
	// Another address, recorded as configured elsewhere and free.
	e.MustApply(t, changeset.Request{Title: "Add an address", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Address.Name(), Scope: store.ServerScope(),
		Spec: spec(t, AddressSpec{Address: "203.0.113.30", Prefix: 24, Interface: "enp1s0", External: true, Role: capabilities.AddressDedicated, Public: "198.51.100.30"}),
	}}})
	owner := capabilities.Owner{ID: acct.ID, Kind: "core.account", Scope: acct}
	plan, err := addrs.Assign(ctx, e.Store, capabilities.AddressRequest{Owner: owner, Family: 4})
	if err != nil || len(plan.Changes) != 1 || len(plan.Addresses) != 1 || plan.Addresses[0].Owner != acct.ID || plan.Addresses[0].Reached() != mustAddr("198.51.100.30") {
		t.Fatalf("assign = %+v, %v", plan, err)
	}
	e.MustApply(t, changeset.Request{Title: "Dedicate", Changes: plan.Changes})
	got, err := addrs.For(ctx, e.Store, site)
	if err != nil || len(got) != 1 || got[0].IP != mustAddr("203.0.113.30") || got[0].Public != mustAddr("198.51.100.30") {
		t.Errorf("a site of the account = %+v, %v", got, err)
	}
	// Asking again for the same owner keeps what it has.
	again, err := addrs.Assign(ctx, e.Store, capabilities.AddressRequest{Owner: owner, Family: 4})
	if err != nil || len(again.Changes) != 0 || again.Addresses[0].IP != mustAddr("203.0.113.30") {
		t.Errorf("assigning again = %+v, %v", again, err)
	}
	if _, err := addrs.Assign(ctx, e.Store, capabilities.AddressRequest{Owner: capabilities.Owner{ID: store.NewID("acct"), Kind: "core.account", Scope: store.AccountScope(store.NewID("acct"))}, Address: mustAddr("203.0.113.30")}); !ErrNotFree.Is(err) {
		t.Errorf("an address dedicated to someone else: %v", err)
	}
	free, _ := addrs.Addresses(ctx, e.Store, capabilities.AddressFilter{Free: true, Family: 4})
	if len(free) != 1 || free[0].IP != mustAddr("203.0.113.10") {
		t.Errorf("free = %+v", free)
	}
	release, err := addrs.Release(ctx, e.Store, acct.ID)
	if err != nil || len(release) != 1 {
		t.Fatalf("release = %+v, %v", release, err)
	}
	e.MustApply(t, changeset.Request{Title: "Release", Changes: release})
	if a := addressOf(t, e, "203.0.113.30"); a.Spec.Owner != "" || a.Spec.Role != capabilities.AddressDedicated {
		t.Errorf("after release = %+v", a.Spec)
	}
}

func TestBridgeAllocation(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	bridges, err := capabilities.Bridges.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	vm1 := capabilities.Owner{ID: store.NewID("vm"), Kind: "vms.machine", Scope: store.ServerScope()}
	vm2 := capabilities.Owner{ID: store.NewID("vm"), Kind: "vms.machine", Scope: store.ServerScope()}
	plan, err := bridges.Ensure(ctx, e.Store, capabilities.BridgeRequest{Owner: vm1, Mode: capabilities.BridgeNAT, IPv6: true})
	if err != nil || len(plan.Changes) != 1 || plan.Bridge.Name != "rsbr0" || len(plan.Bridge.Subnets) != 2 || plan.Bridge.Subnets[0].String() != "10.64.0.0/24" {
		t.Fatalf("ensure = %+v, %v", plan, err)
	}
	if !strings.HasPrefix(plan.Bridge.Subnets[1].String(), "fd") || plan.Bridge.Subnets[1].Bits() != 64 {
		t.Errorf("the IPv6 network = %s", plan.Bridge.Subnets[1])
	}
	e.MustApply(t, changeset.Request{Title: "Bridge for vm1", Changes: plan.Changes})
	// Nothing is bridged into a NAT bridge, so it can't cut the server off
	// and doesn't wait to be kept.
	if p := pending(t, e); p != nil {
		t.Errorf("a NAT bridge waits to be kept: %+v", p)
	}
	files, _ := e.Machine.Backend().Network.Config(ctx)
	if !strings.Contains(string(files["50-racksail-rsbr0.network"]), "DHCPServer=yes") {
		t.Errorf("networkd files = %v", files)
	}
	// The bridge says which addresses its DHCP server hands out, as its
	// file has it: the upper half, the lower one is for fixed addresses.
	if !strings.Contains(string(files["50-racksail-rsbr0.network"]), "PoolOffset=128\nPoolSize=127\n") {
		t.Errorf("the bridge's pool:\n%s", files["50-racksail-rsbr0.network"])
	}
	want := []capabilities.AddressRange{{First: netip.MustParseAddr("10.64.0.128"), Last: netip.MustParseAddr("10.64.0.254")}}
	if !slices.Equal(plan.Bridge.Leases, want) {
		t.Errorf("the planned bridge's leases = %v", plan.Bridge.Leases)
	}
	if list, _ := bridges.Bridges(ctx, e.Store); len(list) != 1 || !slices.Equal(list[0].Leases, want) ||
		!list[0].Leased(netip.MustParseAddr("10.64.0.200")) || list[0].Leased(netip.MustParseAddr("10.64.0.127")) || list[0].Leased(netip.MustParseAddr("10.64.0.255")) {
		t.Errorf("the bridges = %+v", list)
	}
	ruleset, _ := e.Machine.Backend().Firewall.Ruleset(ctx)
	if !strings.Contains(string(ruleset), "ip saddr 10.64.0.0/24 ip daddr != 10.64.0.0/24 masquerade") || !strings.Contains(string(ruleset), `iifname "rsbr0" accept`) {
		t.Errorf("the firewall doesn't masquerade for the bridge:\n%s", ruleset)
	}
	if fwd, _ := e.Machine.Backend().Sysctl.Get(ctx, "net.ipv4.ip_forward"); fwd != "1" {
		t.Errorf("forwarding = %q", fwd)
	}

	plan2, err := bridges.Ensure(ctx, e.Store, capabilities.BridgeRequest{Owner: vm2, Mode: capabilities.BridgeNAT})
	if err != nil || plan2.Bridge.Name != "rsbr0" || len(plan2.Changes) != 1 || !slices.Contains(plan2.Bridge.Users, vm2.ID) {
		t.Fatalf("a second user = %+v, %v", plan2, err)
	}
	e.MustApply(t, changeset.Request{Title: "Bridge for vm2", Changes: plan2.Changes})
	isolated, err := bridges.Ensure(ctx, e.Store, capabilities.BridgeRequest{Owner: vm2, Mode: capabilities.BridgeIsolated})
	if err != nil || isolated.Bridge.Name != "rsbr1" || isolated.Bridge.Subnets[0].String() != "10.64.1.0/24" {
		t.Errorf("an isolated bridge = %+v, %v", isolated, err)
	}
	if _, err := bridges.Ensure(ctx, e.Store, capabilities.BridgeRequest{Owner: vm2, Mode: capabilities.BridgeLAN}); !ErrNoUplink.Is(err) {
		t.Errorf("a LAN bridge on a server whose network Racksail doesn't configure: %v", err)
	}

	for _, vm := range []capabilities.Owner{vm1, vm2} {
		changes, err := bridges.Release(ctx, e.Store, vm.ID)
		if err != nil {
			t.Fatal(err)
		}
		e.MustApply(t, changeset.Request{Title: "Release", Changes: changes})
	}
	keep(t, e, m)
	list, _ := bridges.Bridges(ctx, e.Store)
	if len(list) != 0 {
		t.Errorf("a bridge made for its users stayed after the last: %+v", list)
	}
	if files, _ := e.Machine.Backend().Network.Config(ctx); len(files) != 0 {
		t.Errorf("networkd files after the bridges went = %v", files)
	}
}

// Whether a bridge on the local network can be had is told before anything
// asks for one, the way Ensure picks its interface: none while Racksail
// configures no interface with the default route, nor one Racksail doesn't
// configure, and the default route's once Racksail configures it.
func TestLANUplink(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	alloc, err := capabilities.Bridges.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	uplinks, ok := alloc.(capabilities.LANUplinks)
	if !ok {
		t.Fatal("the network module doesn't tell whether a lan bridge can be had")
	}
	for _, name := range []string{"", "enp1s0"} {
		if got, ok, err := uplinks.LANUplink(ctx, e.Store, name); err != nil || ok || got != "" {
			t.Errorf("%q before Racksail configures an interface = %q, %v, %v", name, got, ok, err)
		}
	}
	e.MustApply(t, changeset.Request{Title: "Configure enp1s0", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Interface.Name(), Scope: store.ServerScope(), Spec: spec(t, InterfaceSpec{Name: "enp1s0", Type: TypeEthernet}),
	}}})
	keep(t, e, m)
	if got, ok, err := uplinks.LANUplink(ctx, e.Store, ""); err != nil || !ok || got != "enp1s0" {
		t.Errorf("the default route's = %q, %v, %v", got, ok, err)
	}
	if got, ok, err := uplinks.LANUplink(ctx, e.Store, "enp9s0"); err != nil || ok || got != "" {
		t.Errorf("an interface Racksail doesn't configure = %q, %v, %v", got, ok, err)
	}
	vm := capabilities.Owner{ID: store.NewID("vm"), Kind: "vms.machine", Scope: store.ServerScope()}
	if plan, err := alloc.Ensure(ctx, e.Store, capabilities.BridgeRequest{Owner: vm, Mode: capabilities.BridgeLAN}); err != nil || plan.Bridge.Uplink != "enp1s0" {
		t.Errorf("Ensure = %+v, %v", plan, err)
	}
	if _, err := alloc.Ensure(ctx, e.Store, capabilities.BridgeRequest{Owner: vm, Mode: capabilities.BridgeLAN, Uplink: "enp9s0"}); !ErrInterfaceUnknown.Is(err) {
		t.Errorf("Ensure on an interface Racksail doesn't configure: %v", err)
	}
}

// An owner leaves one of its bridges and stays on the others; a bridge
// made for its users goes with the last of them, and one an admin made
// stays.
func TestLeavingOneBridge(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	alloc, err := capabilities.Bridges.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	leaver, ok := alloc.(capabilities.BridgeLeaver)
	if !ok {
		t.Fatal("the network module doesn't take an owner off one bridge")
	}
	vm1 := capabilities.Owner{ID: store.NewID("vm"), Kind: "vms.machine", Scope: store.ServerScope()}
	vm2 := capabilities.Owner{ID: store.NewID("vm"), Kind: "vms.machine", Scope: store.ServerScope()}
	ensure := func(o capabilities.Owner, mode capabilities.BridgeMode) capabilities.NetworkBridge {
		t.Helper()
		plan, err := alloc.Ensure(ctx, e.Store, capabilities.BridgeRequest{Owner: o, Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		e.MustApply(t, changeset.Request{Title: "Bridge", Changes: plan.Changes})
		return plan.Bridge
	}
	nat := ensure(vm1, capabilities.BridgeNAT)
	isolated := ensure(vm1, capabilities.BridgeIsolated)
	ensure(vm2, capabilities.BridgeNAT)
	// An admin's own bridge, which vm1 joins as well.
	e.MustApply(t, changeset.Request{Title: "A bridge of the admin's", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Bridge.Name(), Scope: store.ServerScope(),
		Spec: spec(t, BridgeSpec{Name: "rsbr70", Mode: capabilities.BridgeIsolated, Subnets: []string{"10.70.0.0/24"}, Users: []store.ID{vm1.ID}}),
	}}})
	list, _ := alloc.Bridges(ctx, e.Store)
	var lab capabilities.NetworkBridge
	for _, b := range list {
		if b.Name == "rsbr70" {
			lab = b
		}
	}
	users := func(id store.ID) []store.ID {
		t.Helper()
		list, err := alloc.Bridges(ctx, e.Store)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range list {
			if b.ID == id {
				return b.Users
			}
		}
		return nil
	}
	leave := func(o capabilities.Owner, bridge store.ID) []changeset.Change {
		t.Helper()
		changes, err := leaver.Leave(ctx, e.Store, o.ID, bridge)
		if err != nil {
			t.Fatal(err)
		}
		if len(changes) > 0 {
			e.MustApply(t, changeset.Request{Title: "Leave a bridge", Changes: changes})
		}
		return changes
	}

	// vm1 leaves the NAT bridge it shares with vm2, which stays for vm2,
	// and keeps its isolated one.
	if changes := leave(vm1, nat.ID); len(changes) != 1 || changes[0].Op != changeset.OpUpdate {
		t.Fatalf("leaving a shared bridge = %+v", changes)
	}
	if got := users(nat.ID); !slices.Equal(got, []store.ID{vm2.ID}) {
		t.Errorf("the NAT bridge's users = %v", got)
	}
	if got := users(isolated.ID); !slices.Equal(got, []store.ID{vm1.ID}) {
		t.Errorf("the isolated bridge's users = %v", got)
	}
	// Leaving again, or a bridge it isn't on, or one that isn't there,
	// changes nothing.
	for _, b := range []store.ID{nat.ID, store.NewID("br")} {
		if changes := leave(vm1, b); len(changes) != 0 {
			t.Errorf("leaving %s again = %+v", b, changes)
		}
	}
	// The last of a bridge's users takes the bridge Racksail made with it,
	// and leaves the admin's.
	if changes := leave(vm1, isolated.ID); len(changes) != 1 || changes[0].Op != changeset.OpDelete {
		t.Fatalf("leaving the last bridge it made = %+v", changes)
	}
	if changes := leave(vm1, lab.ID); len(changes) != 1 || changes[0].Op != changeset.OpUpdate {
		t.Fatalf("leaving the admin's bridge = %+v", changes)
	}
	keep(t, e, m)
	list, _ = alloc.Bridges(ctx, e.Store)
	names := map[string][]store.ID{}
	for _, b := range list {
		names[b.Name] = b.Users
	}
	if _, ok := names[isolated.Name]; ok || len(names) != 2 || len(names["rsbr70"]) != 0 || !slices.Equal(names[nat.Name], []store.ID{vm2.ID}) {
		t.Errorf("bridges after leaving = %v", names)
	}
	files, _ := e.Machine.Backend().Network.Config(ctx)
	if _, ok := files["50-racksail-"+isolated.Name+".network"]; ok {
		t.Errorf("the isolated bridge is still configured: %v", files)
	}
}

// A bridge's network is never one the server is on, as a provider's
// private network or a home LAN in 10.64.0.0/10 can be.
func TestBridgeNetworksStayClearOfTheServers(t *testing.T) {
	e, _ := started(t, modulestest.Options{})
	ctx := context.Background()
	e.MustApply(t, changeset.Request{Title: "A private network", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Address.Name(), Scope: store.ServerScope(),
		Spec: spec(t, AddressSpec{Address: "10.64.3.7", Prefix: 16, Interface: "enp7s0", External: true, Role: capabilities.AddressReserved}),
	}}})
	bridges, _ := capabilities.Bridges.Get(e.Capabilities)
	vm := capabilities.Owner{ID: store.NewID("vm"), Kind: "vms.machine", Scope: store.ServerScope()}
	plan, err := bridges.Ensure(ctx, e.Store, capabilities.BridgeRequest{Owner: vm, Mode: capabilities.BridgeNAT})
	if err != nil || plan.Bridge.Subnets[0].String() != "10.65.0.0/24" {
		t.Errorf("a bridge beside 10.64.0.0/16 = %+v, %v", plan.Bridge, err)
	}
	_, err = e.Submit(t, changeset.Request{Title: "A clashing bridge", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Bridge.Name(), Scope: store.ServerScope(),
		Spec: spec(t, BridgeSpec{Name: "rsbr7", Mode: capabilities.BridgeNAT, Subnets: []string{"10.64.9.0/24"}}),
	}}})
	if e := i18n.From(err); err == nil || len(e.Fields) != 1 || e.Fields[0].Code != ErrSubnetInUse.Code || !strings.Contains(e.Fields[0].Message, "10.64.0.0/16") {
		t.Errorf("a bridge on the server's own network = %+v", e)
	}
	// The ranges after 10.64.0.0/10 take over once it is all taken.
	taken := []netip.Prefix{netip.MustParsePrefix("10.64.0.0/10")}
	if p, ok := freeSubnet(taken); !ok || p.String() != "172.16.0.0/24" {
		t.Errorf("freeSubnet past 10.64.0.0/10 = %v, %v", p, ok)
	}
	taken = append(taken, netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("192.168.0.0/16"))
	if p, ok := freeSubnet(taken); ok {
		t.Errorf("freeSubnet with everything taken = %v", p)
	}
}

func TestFirewallOpenings(t *testing.T) {
	e, _ := started(t, modulestest.Options{})
	ctx := context.Background()
	fw, err := capabilities.Firewall.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	app := capabilities.Owner{ID: store.NewID("app"), Kind: "containers.app", Scope: store.ServerScope()}
	openings := []capabilities.FirewallOpening{
		{Name: "game", Protocol: "tcp", Port: 25565, Description: "Game server"},
		{Name: "rcon", Protocol: "tcp", Port: 25575, From: []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}, Description: "Remote console"},
	}
	changes, err := fw.Open(ctx, e.Store, capabilities.OpeningsRequest{Owner: app, Openings: openings})
	if err != nil || len(changes) != 1 || changes[0].Labels[capabilities.OwnerLabel] != string(app.ID) {
		t.Fatalf("open = %+v, %v", changes, err)
	}
	e.MustApply(t, changeset.Request{Title: "Open", Changes: changes})
	ruleset, _ := e.Machine.Backend().Firewall.Ruleset(ctx)
	if !strings.Contains(string(ruleset), `tcp dport 25565 accept comment "game"`) || !strings.Contains(string(ruleset), `ip saddr { 198.51.100.0/24 } tcp dport 25575 accept`) {
		t.Errorf("the ruleset lacks the openings:\n%s", ruleset)
	}
	waitFor(t, "the firewall's status to list them", func() bool {
		return slices.ContainsFunc(firewallOf(t, e).Status.Open, func(o OpenPort) bool { return o.Owner == app.ID && o.Ports == "25565" })
	})
	got, err := fw.Openings(ctx, e.Store, app.ID)
	if err != nil || len(got) != 2 {
		t.Errorf("openings = %+v, %v", got, err)
	}
	if again, _ := fw.Open(ctx, e.Store, capabilities.OpeningsRequest{Owner: app, Openings: openings}); len(again) != 0 {
		t.Errorf("asking for the same openings = %+v", again)
	}
	if _, err := fw.Open(ctx, e.Store, capabilities.OpeningsRequest{Owner: app, Openings: []capabilities.FirewallOpening{{Name: "x", Protocol: "sctp", Port: 1}}}); err == nil {
		t.Error("an opening for sctp was taken")
	}
	closing, err := fw.Close(ctx, e.Store, app.ID)
	if err != nil || len(closing) != 1 || closing[0].Op != changeset.OpDelete {
		t.Fatalf("close = %+v, %v", closing, err)
	}
	e.MustApply(t, changeset.Request{Title: "Close", Changes: closing})
	ruleset, _ = e.Machine.Backend().Firewall.Ruleset(ctx)
	if strings.Contains(string(ruleset), "25565") {
		t.Error("the port is still open after the opening went")
	}
}

// What an owner routes, such as a VPN's peers, goes through the server as
// a NAT bridge's traffic does: forwarded from its interface, behind the
// server's address, with forwarding on for its families.
func TestFirewallRoutes(t *testing.T) {
	e, _ := started(t, modulestest.Options{})
	ctx := context.Background()
	fw, err := capabilities.Firewall.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	vpn := capabilities.Owner{ID: store.NewID("vpn"), Kind: "home.vpn", Scope: store.ServerScope()}
	routes := []capabilities.FirewallRoute{{
		Interface: "wg0", Description: "WireGuard VPN wg0",
		Networks: []netip.Prefix{netip.MustParsePrefix("10.8.0.0/24"), netip.MustParsePrefix("fd42:8::/64")},
	}}
	openings := []capabilities.FirewallOpening{{Name: "wireguard", Protocol: "udp", Port: 51820, Description: "WireGuard VPN wg0"}}
	changes, err := fw.Open(ctx, e.Store, capabilities.OpeningsRequest{Owner: vpn, Openings: openings, Routes: routes})
	if err != nil || len(changes) != 1 {
		t.Fatalf("open = %+v, %v", changes, err)
	}
	e.MustApply(t, changeset.Request{Title: "Route the VPN", Changes: changes})
	ruleset, _ := e.Machine.Backend().Firewall.Ruleset(ctx)
	for _, want := range []string{
		"iifname \"wg0\" accept",
		"ip saddr 10.8.0.0/24 ip daddr != 10.8.0.0/24 masquerade",
		"ip6 saddr fd42:8::/64 ip6 daddr != fd42:8::/64 masquerade",
		"udp dport 51820 accept",
	} {
		if !strings.Contains(string(ruleset), want) {
			t.Errorf("the ruleset lacks %q:\n%s", want, ruleset)
		}
	}
	for _, key := range []string{"net.ipv4.ip_forward", "net.ipv6.conf.all.forwarding"} {
		if v, err := e.Machine.Backend().Sysctl.Get(ctx, key); err != nil || strings.TrimSpace(v) != "1" {
			t.Errorf("%s = %q, %v", key, v, err)
		}
	}
	if again, _ := fw.Open(ctx, e.Store, capabilities.OpeningsRequest{Owner: vpn, Openings: openings, Routes: routes}); len(again) != 0 {
		t.Errorf("asking for the same routes = %+v", again)
	}
	// Routes alone keep the owner's resource, and asking for none closes it.
	alone, err := fw.Open(ctx, e.Store, capabilities.OpeningsRequest{Owner: vpn, Routes: routes})
	if err != nil || len(alone) != 1 || alone[0].Op != changeset.OpUpdate {
		t.Errorf("routes without openings = %+v, %v", alone, err)
	}
	for name, r := range map[string]capabilities.FirewallRoute{
		"a public network":     {Interface: "wg0", Description: "VPN", Networks: []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}},
		"past a private range": {Interface: "wg0", Description: "VPN", Networks: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/7")}},
		"no networks":          {Interface: "wg0", Description: "VPN"},
		"the loopback":         {Interface: "lo", Description: "VPN", Networks: []netip.Prefix{netip.MustParsePrefix("10.8.0.0/24")}},
		"a bad interface":      {Interface: "wg0; drop", Description: "VPN", Networks: []netip.Prefix{netip.MustParsePrefix("10.8.0.0/24")}},
	} {
		if _, err := fw.Open(ctx, e.Store, capabilities.OpeningsRequest{Owner: vpn, Routes: []capabilities.FirewallRoute{r}}); err == nil {
			t.Errorf("%s was routed", name)
		}
	}
	closing, err := fw.Open(ctx, e.Store, capabilities.OpeningsRequest{Owner: vpn})
	if err != nil || len(closing) != 1 || closing[0].Op != changeset.OpDelete {
		t.Fatalf("asking for nothing = %+v, %v", closing, err)
	}
	e.MustApply(t, changeset.Request{Title: "Stop routing the VPN", Changes: closing})
	ruleset, _ = e.Machine.Backend().Firewall.Ruleset(ctx)
	if strings.Contains(string(ruleset), "wg0") || strings.Contains(string(ruleset), "10.8.0.0/24") {
		t.Errorf("the route stayed after it went:\n%s", ruleset)
	}
}

// The DNS module keeps an address's reverse DNS and its nameserver's
// address record, through dns.records.
func TestAddressDNSRecords(t *testing.T) {
	dns := capabilitiestest.NewDNS("example.com", "113.0.203.in-addr.arpa")
	e, _ := started(t, modulestest.Options{}, modulestest.StandIn("dns", capabilities.DNS.Provide(dns)))
	e.SetAvailable(t, "dns", true)
	e.MustApply(t, changeset.Request{Title: "A nameserver address", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Address.Name(), Scope: store.ServerScope(),
		Spec: spec(t, AddressSpec{Address: "203.0.113.53", Prefix: 24, Interface: "enp1s0", External: true, Role: capabilities.AddressNameserver,
			Nameserver: "ns1.example.com", ReverseName: "ns1.example.com"}),
	}}})
	a := addressOf(t, e, "203.0.113.53")
	owned := dns.Owned(a.ID)
	slices.SortFunc(owned, func(x, y capabilities.DNSRecord) int { return strings.Compare(string(x.Type), string(y.Type)) })
	if len(owned) != 2 || owned[0].Type != capabilities.DNSA || owned[0].Name != "ns1.example.com" || owned[0].Value != "203.0.113.53" ||
		owned[1].Type != capabilities.DNSPTR || owned[1].Name != "53.113.0.203.in-addr.arpa" || owned[1].Value != "ns1.example.com" {
		t.Errorf("records = %+v", owned)
	}
	e.MustApply(t, changeset.Request{Title: "Remove it", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Address.Name(), ID: a.ID}}})
	if left := dns.Owned(a.ID); len(left) != 0 {
		t.Errorf("records left = %+v", left)
	}
}

// A VM's or a container's bridge can't cut the server off, so it never
// waits for anyone to keep it: not on its own, not while another change
// waits, which keeps it when it goes back, and not while a change that
// went back is held.
func TestBridgesForVMsDontWaitForAnyone(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	bridges, err := capabilities.Bridges.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	has := func(name string) bool {
		files, _ := e.Machine.Backend().Network.Config(ctx)
		_, ok := files["50-racksail-"+name+".netdev"]
		return ok
	}
	takeOver(t, e)
	first := pending(t, e)
	if first == nil {
		t.Fatal("nothing waits")
	}
	vm := capabilities.Owner{ID: store.NewID("vm"), Kind: "vms.machine", Scope: store.ServerScope()}
	plan, err := bridges.Ensure(ctx, e.Store, capabilities.BridgeRequest{Owner: vm, Mode: capabilities.BridgeNAT})
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "A VM's bridge", Changes: plan.Changes})
	waitFor(t, "the bridge", func() bool { return has(plan.Bridge.Name) })
	if p := pending(t, e); p == nil || p.Token != first.Token {
		t.Fatalf("pending = %+v, want the first change still", p)
	}

	if _, err := agent.RollBackNetworkConfig.Call(ctx, e.Agent, agent.RollBackNetworkInput{Token: first.Token}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	m.recordOutcome(ctx, changeEnded{How: endTimedOut, Fingerprint: first.Fingerprint, At: time.Now()})
	e.Settle(t)
	if !has(plan.Bridge.Name) {
		t.Error("the bridge went back with the change")
	}
	if files, _ := e.Machine.Backend().Network.Config(ctx); files["50-racksail-enp1s0.network"] != nil {
		t.Error("the change that went back is still there")
	}

	vm2 := capabilities.Owner{ID: store.NewID("vm"), Kind: "vms.machine", Scope: store.ServerScope()}
	plan2, err := bridges.Ensure(ctx, e.Store, capabilities.BridgeRequest{Owner: vm2, Mode: capabilities.BridgeIsolated})
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Another VM's bridge", Changes: plan2.Changes})
	waitFor(t, "the second bridge", func() bool { return has(plan2.Bridge.Name) })
	waitFor(t, "the second bridge to be ready", func() bool {
		list, _ := listAll(ctx, e.Store, Bridge)
		return slices.ContainsFunc(list, func(b *store.Object[BridgeSpec, BridgeStatus]) bool {
			return b.Spec.Name == plan2.Bridge.Name && b.Status.Phase == store.PhaseReady && b.Status.Present
		})
	})
	if p := pending(t, e); p != nil {
		t.Errorf("a bridge waits to be kept: %+v", p)
	}
	if files, _ := e.Machine.Backend().Network.Config(ctx); files["50-racksail-enp1s0.network"] != nil {
		t.Error("the change that went back was applied again with the bridge")
	}
}

// Dedicating an address, from the network screens or through
// network.addresses, and freeing it again, is announced with whom it went
// to and left, for what the owners make of where they are reached.
func TestAssigningAnAddressIsAnnounced(t *testing.T) {
	e, _ := started(t, modulestest.Options{})
	ctx := context.Background()
	acct := e.Account(t)
	e.MustApply(t, changeset.Request{Title: "Add an address", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Address.Name(), Scope: store.ServerScope(),
		Spec: spec(t, AddressSpec{Address: "203.0.113.30", Prefix: 24, Interface: "enp1s0", External: true, Role: capabilities.AddressDedicated}),
	}}})
	a := addressOf(t, e, "203.0.113.30")
	dedicate := func(owner store.ID) {
		next := addressOf(t, e, "203.0.113.30").Spec
		next.Owner = owner
		e.MustApply(t, changeset.Request{Title: "Dedicate", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Address.Name(), ID: a.ID, Spec: spec(t, next)}}})
	}
	announced := func(n int) []AssignedData {
		t.Helper()
		var out []AssignedData
		waitFor(t, "the announcements", func() bool {
			page, _, err := e.Events.QueryEvents(ctx, events.Query{Types: []string{EventAddressAssigned}})
			if err != nil || len(page) < n {
				return false
			}
			out = out[:0]
			for _, ev := range page {
				var d AssignedData
				if json.Unmarshal(ev.Data, &d) == nil && ev.Subject == a.ID {
					out = append(out, d)
				}
			}
			return len(out) == n
		})
		return out
	}
	dedicate(acct.ID)
	if got := announced(1); got[0].Owner != acct.ID || got[0].Previous != "" || got[0].Address != "203.0.113.30" {
		t.Errorf("dedicated = %+v", got)
	}
	dedicate("")
	got := announced(2)
	if !slices.ContainsFunc(got, func(d AssignedData) bool { return d.Owner == "" && d.Previous == acct.ID }) {
		t.Errorf("freed = %+v", got)
	}
}
