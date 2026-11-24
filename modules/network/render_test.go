package network

import (
	"bytes"
	"flag"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update to create it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

func obj[S, T any](kind *store.KindOf[S, T], id string, spec S) *store.Object[S, T] {
	return &store.Object[S, T]{Meta: store.Meta{ID: store.ID(kind.Info().Prefix + "_" + id), Kind: kind.Name(), Scope: store.ServerScope()}, Spec: spec}
}

// sampleConfig is a server with a bond, a VLAN, a LAN bridge over the
// bond, a NAT bridge, extra addresses, a block of addresses with a gateway
// of its own, and an account with its own outbound address.
func sampleConfig() *netConfig {
	acct := store.ID("acct_01j9x3acme")
	return &netConfig{
		firewall: obj(Firewall, "01fw", FirewallSpec{
			SSH: SSHAccess{Port: 2222, From: []string{"198.51.100.0/24"}}, Allow: []string{"198.51.100.7"}, Deny: []string{"192.0.2.0/24"},
			Countries:  []string{"KP"},
			RateLimits: []RateLimit{{Protocol: "tcp", Port: 2222, Rate: 10, Per: "minute"}},
			Rules:      []Rule{{Name: "Office's \"monitoring\"", Protocol: "tcp", Ports: []string{"9100"}, From: []string{"198.51.100.0/24"}, Action: "accept"}},
			Forwards:   []Forward{{Name: "Game server", Protocol: "tcp", Ports: "25565", Address: "10.64.0.12"}},
			Bans:       BanSettings{Jails: []Jail{{Name: JailSSH, MaxRetry: 3, BanTime: 7200}}},
		}),
		ifaces: []*store.Object[InterfaceSpec, InterfaceStatus]{
			obj(Interface, "01bond", InterfaceSpec{Name: "bond0", Type: TypeBond, Members: []string{"enp1s0", "enp2s0"}, BondMode: "802.3ad", HashPolicy: "layer3+4", DHCP: DHCPNone, DNS: []string{"9.9.9.9"}}),
			obj(Interface, "01vlan", InterfaceSpec{Name: "vlan20", Type: TypeVLAN, Parent: "bond0", VLAN: 20, DHCP: DHCPv4, Optional: true}),
		},
		bridges: []*store.Object[BridgeSpec, BridgeStatus]{
			obj(Bridge, "01lan", BridgeSpec{Name: "rsbr0", Mode: capabilities.BridgeLAN, Uplink: "bond0"}),
			obj(Bridge, "01nat", BridgeSpec{Name: "rsbr1", Mode: capabilities.BridgeNAT, Subnets: []string{"10.64.0.0/24", "fd12:3456:789a:1::/64"}, Auto: true}),
			obj(Bridge, "01iso", BridgeSpec{Name: "rsbr2", Mode: capabilities.BridgeIsolated, Subnets: []string{"10.65.0.0/24"}}),
		},
		addresses: []*store.Object[AddressSpec, AddressStatus]{
			obj(Address, "01a", AddressSpec{Address: "203.0.113.10", Prefix: 24, Interface: "bond0", Role: capabilities.AddressShared}),
			obj(Address, "01b", AddressSpec{Address: "203.0.113.11", Prefix: 24, Interface: "bond0", Role: capabilities.AddressDedicated, Owner: acct, Outbound: true}),
			obj(Address, "01c", AddressSpec{Address: "198.51.100.66", Prefix: 28, Interface: "bond0", Role: capabilities.AddressDedicated}),
			obj(Address, "01d", AddressSpec{Address: "2001:db8::10", Prefix: 64, Interface: "bond0", Role: capabilities.AddressShared}),
			obj(Address, "01e", AddressSpec{Address: "192.168.1.5", Prefix: 24, Interface: "enp9s0", Role: capabilities.AddressReserved, External: true}),
			obj(Address, "01f", AddressSpec{Address: "2001:db8:100::11", Prefix: 64, Interface: "bond0", Role: capabilities.AddressDedicated, Owner: acct, Outbound: true}),
		},
		routes: []*store.Object[RouteSpec, RouteStatus]{
			obj(Route, "01r4", RouteSpec{Gateway: "203.0.113.1", Interface: "bond0"}),
			obj(Route, "01r6", RouteSpec{Gateway: "fe80::1", Interface: "bond0"}),
			obj(Route, "01src", RouteSpec{Gateway: "198.51.100.65", Interface: "bond0", Source: "198.51.100.64/28"}),
			obj(Route, "01net", RouteSpec{Destination: "172.16.0.0/12", Gateway: "203.0.113.254", Interface: "bond0", Metric: 50}),
			obj(Route, "01src6", RouteSpec{Gateway: "fe80::2", Interface: "bond0", Source: "2001:db8:100::/56"}),
		},
		openings: []*store.Object[OpeningSpec, OpeningStatus]{
			obj(Opening, "01open", OpeningSpec{Owner: "app_01j9x3mc", OwnerKind: "containers.app", Openings: []capabilities.FirewallOpening{
				{Name: "minecraft", Protocol: "tcp", Port: 25566, Description: "Minecraft"},
				{Name: "voice", Protocol: "udp", Port: 9987, ToPort: 9990, From: []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}, To: []netip.Addr{netip.MustParseAddr("198.51.100.200")}, Description: "Voice"},
				{Name: "vm-ssh", Protocol: "tcp", Port: 2200, Forward: &capabilities.PortForward{Address: netip.MustParseAddr("10.64.0.13"), Port: 22}, Description: "A VM's SSH"},
			}}),
		},
	}
}

func TestRenderNetworkdGolden(t *testing.T) {
	c := sampleConfig()
	// The NAT bridge's dedicated address maps a public one.
	c.addresses[2].Spec.Public = ""
	accounts := map[store.ID]accountUser{"acct_01j9x3acme": {UID: 20001, Slug: "acme"}}
	nc, err := c.networkd(accounts)
	if err != nil {
		t.Fatal(err)
	}
	files, err := nc.Render()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "networkd.golden", system.RenderedNetworkd(files))
	for name, data := range files {
		if err := system.CheckNetworkdFile(name, data); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, ok := files["50-racksail-enp9s0.network"]; ok {
		t.Error("an address configured elsewhere took over its interface")
	}
	// The same resources render the same files, whatever their order.
	c2 := sampleConfig()
	c2.addresses[0], c2.addresses[3] = c2.addresses[3], c2.addresses[0]
	nc2, _ := c2.networkd(accounts)
	files2, _ := nc2.Render()
	if fingerprint(files) != fingerprint(files2) {
		t.Error("the fingerprint depends on the order resources were read in")
	}
}

func TestRenderFirewallGolden(t *testing.T) {
	c := sampleConfig()
	c.addresses[2].Spec.Public = "198.51.100.200"
	in := firewallInputs{
		PanelPort: 8443, PanelFrom: []string{"198.51.100.0/24"},
		Modules: []moduleState{
			{ID: "web", Name: "Web hosting", Active: true, Ports: []modules.Port{{Port: 80, Protocol: "tcp", Description: "HTTP"}, {Port: 443, Protocol: "tcp", Description: "HTTPS"}, {Port: 443, Protocol: "udp", Description: "HTTP/3"}}},
			{ID: "mail", Name: "Mail", Active: false, Ports: []modules.Port{{Port: 25, Protocol: "tcp", Description: "SMTP"}}},
		},
		Accounts: map[store.ID]accountUser{"acct_01j9x3acme": {UID: 20001, Slug: "acme"}},
	}
	policy, open := c.firewallPolicy(in)
	ruleset, err := policy.Render()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "firewall.nft", ruleset)
	var lines []string
	for _, o := range open {
		lines = append(lines, o.Source+" "+o.Protocol+"/"+o.Ports+" "+strings.Join(o.From, ",")+" -> "+strings.Join(o.To, ",")+" "+o.Module+string(o.Owner)+" "+o.Description)
	}
	golden(t, "open.golden", []byte(strings.Join(lines, "\n")+"\n"))
	if strings.Contains(string(ruleset), "dport 25 ") {
		t.Error("a module that isn't active has its port open")
	}
	// The opening that names the public address matches the private one
	// NAT maps it to.
	if !strings.Contains(string(ruleset), "ip daddr { 198.51.100.66 }") {
		t.Error("an opening for a NAT-mapped address doesn't match the address on the server")
	}
}

// A bridge's DHCP server hands out the upper half of its network, and of a
// large one as many addresses as systemd-networkd is given, so the lower
// half stays for fixed addresses; network.bridges says which it hands out.
func TestDHCPPool(t *testing.T) {
	for prefix, want := range map[string][2]int{
		"10.64.0.0/24": {128, 127}, "10.64.0.0/29": {4, 3}, "10.64.0.0/16": {32768, 32767}, "10.64.0.0/30": {2, 1},
		"10.64.0.0/15": {32768, 65535}, "10.0.0.0/8": {32768, 65535},
	} {
		p := netip.MustParsePrefix(prefix)
		offset, size := dhcpPool(p)
		if offset != want[0] || size != want[1] {
			t.Errorf("dhcpPool(%s) = %d, %d, want %v", prefix, offset, size, want)
		}
		file := system.NetworkFile{Name: "rsbr0", MatchName: "rsbr0", ConfigureWithoutCarrier: true,
			Addresses: []string{netip.PrefixFrom(p.Addr().Next(), p.Bits()).String()}, DHCPServer: &system.DHCPServer{PoolOffset: offset, PoolSize: size}}
		if _, err := (system.NetworkConfig{NetDevs: []system.NetDev{{Name: "rsbr0", Kind: "bridge"}}, Networks: []system.NetworkFile{file}}).Render(); err != nil {
			t.Errorf("the pool of %s doesn't render: %v", prefix, err)
		}
	}
	for prefix, want := range map[string][2]string{
		"10.64.0.0/24": {"10.64.0.128", "10.64.0.254"}, "10.64.3.0/29": {"10.64.3.4", "10.64.3.6"},
		"10.64.0.0/30": {"10.64.0.2", "10.64.0.2"}, "10.0.0.0/8": {"10.0.128.0", "10.1.127.254"},
	} {
		r := dhcpRange(netip.MustParsePrefix(prefix))
		if r.First.String() != want[0] || r.Last.String() != want[1] {
			t.Errorf("dhcpRange(%s) = %s-%s, want %v", prefix, r.First, r.Last, want)
		}
	}
}

func TestComment(t *testing.T) {
	for in, want := range map[string]string{
		`Office's "monitoring"`:  "Office s monitoring",
		"Mail":                   "Mail",
		strings.Repeat("x ", 50): strings.TrimSpace(strings.Repeat("x ", 32)),
	} {
		if got := comment(in); got != want {
			t.Errorf("comment(%q) = %q, want %q", in, got, want)
		}
	}
}
