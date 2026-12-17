package sim

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

func ifaceNamed(t *testing.T, ifaces []system.Interface, name string) system.Interface {
	t.Helper()
	for _, i := range ifaces {
		if i.Name == name {
			return i
		}
	}
	t.Fatalf("no interface %s in %+v", name, ifaces)
	return system.Interface{}
}

func cidrs(i system.Interface) []string {
	var out []string
	for _, a := range i.Addresses {
		out = append(out, a.CIDR)
	}
	return out
}

// Applying networkd files changes the simulated interfaces and routes the
// way networkd would, on top of what the installer configured.
func TestNetworkdChangesTheInterfaces(t *testing.T) {
	m := New(Options{})
	ctx := context.Background()
	b := m.Backend()
	before, _ := b.Network.Interfaces(ctx)
	if i := ifaceNamed(t, before, "enp1s0"); i.NetworkFile != installedNetworkFile || i.SetupState != "configured" {
		t.Errorf("the installed interface = %+v", i)
	}

	cfg := system.NetworkConfig{
		NetDevs: []system.NetDev{{Name: "rsbr0", Kind: "bridge"}, {Name: "vlan100", Kind: "vlan", VLANID: 100}, {Name: "rsbr1", Kind: "bridge"}},
		Networks: []system.NetworkFile{
			{Name: "enp1s0", MatchName: "enp1s0", Bridge: "rsbr0", VLANs: []string{"vlan100"}},
			{Name: "rsbr0", MatchName: "rsbr0", DHCP: "ipv4", Addresses: []string{"203.0.113.20/24"}, Gateways: []string{"203.0.113.1"}},
			{Name: "vlan100", MatchName: "vlan100", Addresses: []string{"192.168.100.2/24"},
				Routes: []system.NetworkRoute{{Destination: "0.0.0.0/0", Gateway: "192.168.100.1", Table: 1000}}},
			{Name: "rsbr1", MatchName: "rsbr1", ConfigureWithoutCarrier: true, Addresses: []string{"10.64.1.1/24"}, DHCPServer: &system.DHCPServer{}},
		},
	}
	files, err := cfg.Render()
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Network.ApplyConfig(ctx, files); err != nil {
		t.Fatal(err)
	}
	ifaces, _ := b.Network.Interfaces(ctx)
	uplink := ifaceNamed(t, ifaces, "enp1s0")
	if uplink.Master != "rsbr0" || len(uplink.Addresses) != 0 || !strings.HasSuffix(uplink.NetworkFile, "50-racksail-enp1s0.network") {
		t.Errorf("the bridged card = %+v", uplink)
	}
	// The bridge asks DHCP as something new, so it gets another address
	// than the card had.
	br := ifaceNamed(t, ifaces, "rsbr0")
	if br.Type != "bridge" || !br.Carrier || !slices.Contains(cidrs(br), "203.0.113.20/24") || !slices.Contains(cidrs(br), "203.0.113.138/24") || slices.Contains(cidrs(br), "203.0.113.10/24") {
		t.Errorf("the bridge = %+v", br)
	}
	if vlan := ifaceNamed(t, ifaces, "vlan100"); vlan.Type != "vlan" || !vlan.Carrier || !slices.Contains(cidrs(vlan), "192.168.100.2/24") {
		t.Errorf("the VLAN = %+v", vlan)
	}
	if empty := ifaceNamed(t, ifaces, "rsbr1"); empty.Carrier || !slices.Contains(cidrs(empty), "10.64.1.1/24") {
		t.Errorf("a bridge nothing is attached to = %+v", empty)
	}
	routes, _ := b.Network.Routes(ctx)
	if !slices.ContainsFunc(routes, func(r system.Route) bool {
		return r.Destination == "0.0.0.0/0" && r.Gateway == "192.168.100.1" && r.Table == 1000 && r.Interface == "vlan100"
	}) || !slices.ContainsFunc(routes, func(r system.Route) bool {
		return r.Destination == "0.0.0.0/0" && r.Gateway == "203.0.113.1" && r.Interface == "rsbr0"
	}) {
		t.Errorf("routes = %+v", routes)
	}

	// Taking the files away gives the installer's network back.
	if err := b.Network.ApplyConfig(ctx, map[string][]byte{}); err != nil {
		t.Fatal(err)
	}
	ifaces, _ = b.Network.Interfaces(ctx)
	if len(ifaces) != len(before) || ifaceNamed(t, ifaces, "enp1s0").NetworkFile != installedNetworkFile {
		t.Errorf("after the files went: %+v", ifaces)
	}
}

// A DHCP server tells who asks by the MAC address and the number networkd
// asks with: a bridge gets its card's address only with both of the card's.
func TestDHCPKnowsWhoAsks(t *testing.T) {
	const mac = "52:54:00:12:34:56"
	card := generatedIAID("enp1s0")
	for name, c := range map[string]struct {
		mac  string
		iaid uint32
		want string
	}{
		"the card's":          {mac, card, "203.0.113.10/24"},
		"its own":             {"", 0, "203.0.113.138/24"},
		"its own number":      {mac, 0, "203.0.113.138/24"},
		"its own MAC address": {"", card, "203.0.113.138/24"},
	} {
		t.Run(name, func(t *testing.T) {
			b := New(Options{}).Backend()
			files, err := system.NetworkConfig{
				NetDevs: []system.NetDev{{Name: "rsbr0", Kind: "bridge", MACAddress: c.mac}},
				Networks: []system.NetworkFile{
					{Name: "enp1s0", MatchMAC: mac, MatchCards: true, Bridge: "rsbr0"},
					{Name: "rsbr0", MatchName: "rsbr0", DHCP: "yes", IAID: c.iaid},
				},
			}.Render()
			if err != nil {
				t.Fatal(err)
			}
			if err := b.Network.ApplyConfig(context.Background(), files); err != nil {
				t.Fatal(err)
			}
			ifaces, _ := b.Network.Interfaces(context.Background())
			if br := ifaceNamed(t, ifaces, "rsbr0"); !slices.Contains(cidrs(br), c.want) || br.Master != "" {
				t.Errorf("the bridge = %+v, want %s", br, c.want)
			}
		})
	}
}

func TestProbe(t *testing.T) {
	m := New(Options{Hostname: "box"})
	ctx := context.Background()
	p := m.Backend().Probe
	names, err := p.LookupAddr(ctx, netip.MustParseAddr("203.0.113.10"))
	if err != nil || !slices.Equal(names, []string{"box.racksail.test"}) {
		t.Errorf("reverse DNS = %v, %v", names, err)
	}
	if _, err := p.LookupAddr(ctx, netip.MustParseAddr("198.51.100.1")); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("an address without PTR records: %v", err)
	}
	m.SetDNS("2.0.0.127.zen.spamhaus.org", netip.MustParseAddr("127.0.0.2"))
	if addrs, err := p.LookupIP(ctx, "2.0.0.127.zen.spamhaus.org"); err != nil || len(addrs) != 1 {
		t.Errorf("a listed address = %v, %v", addrs, err)
	}
	if _, err := p.LookupIP(ctx, "10.113.0.203.zen.spamhaus.org"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("an address no list has: %v", err)
	}
	res, err := p.Dial(ctx, system.DialRequest{Address: "gmail-smtp-in.l.google.com:25"})
	if err != nil || !res.Connected || !strings.HasPrefix(res.Greeting, "220 ") {
		t.Errorf("a mail server = %+v, %v", res, err)
	}
	if res, err := p.Dial(ctx, system.DialRequest{Address: "192.0.2.25:25"}); err != nil || !res.Connected {
		t.Errorf("a mail server by address = %+v, %v", res, err)
	}
	m.SetReachable("gmail-smtp-in.l.google.com:25", false, "")
	if res, err := p.Dial(ctx, system.DialRequest{Address: "gmail-smtp-in.l.google.com:25"}); err != nil || res.Connected || res.Error == "" {
		t.Errorf("a blocked port = %+v, %v", res, err)
	}
	if res, _ := p.Dial(ctx, system.DialRequest{Address: "gmail-smtp-in.l.google.com:25", Source: netip.MustParseAddr("198.51.100.9")}); res.Connected {
		t.Error("a connection from an address the server doesn't have was made")
	}
	if _, err := p.Dial(ctx, system.DialRequest{Address: "not a host:25"}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a bad host: %v", err)
	}
}
