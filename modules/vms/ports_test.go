package vms

import (
	"errors"
	"net/netip"
	"strconv"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A machine that forwards the hub's or Incus's migration port would take
// the cluster's own traffic away from them.
func TestServerPortsHoldTheClustersOwn(t *testing.T) {
	ports := serverPorts(config.Config{})
	for _, key := range []string{
		"tcp/22", "tcp/80", "tcp/443", "udp/443", "tcp/8443",
		"tcp/" + strconv.Itoa(agent.DefaultHubPort),
		"tcp/" + strconv.Itoa(system.MigrationPort),
	} {
		if ports[key] == "" {
			t.Errorf("%s isn't held for the server", key)
		}
	}
}

// The panel and the edge are where the configuration has them listen, and
// the ports they don't use are a machine's to forward.
func TestServerPortsFollowTheConfiguration(t *testing.T) {
	cfg := config.Config{Panel: config.Panel{Listen: "[::]:9443"}, Edge: config.Edge{HTTP: "0.0.0.0:8080", HTTPS: "[::]:8843"}}
	ports := serverPorts(cfg)
	for key, want := range map[string]string{"tcp/9443": "the panel", "tcp/8080": "websites", "tcp/8843": "websites", "udp/8843": "websites"} {
		if ports[key] != want {
			t.Errorf("%s is held for %q, not %s", key, ports[key], want)
		}
	}
	for _, key := range []string{"tcp/8443", "tcp/80", "tcp/443"} {
		if ports[key] != "" {
			t.Errorf("%s is still held for %s", key, ports[key])
		}
	}
}

func TestReservedOn(t *testing.T) {
	sub := netip.MustParsePrefix("10.64.0.0/24")
	for addr, reserved := range map[string]bool{
		"10.64.0.0": true, "10.64.0.1": true, "10.64.0.255": true,
		"10.64.0.2": false, "10.64.0.254": false,
	} {
		if got := reservedOn(sub, netip.MustParseAddr(addr)) != nil; got != reserved {
			t.Errorf("%s reserved = %v, want %v", addr, got, reserved)
		}
	}
	v6 := netip.MustParsePrefix("fd42::/64")
	if reservedOn(v6, netip.MustParseAddr("fd42::1")) == nil || reservedOn(v6, netip.MustParseAddr("fd42::2")) != nil {
		t.Error("IPv6 gateway handling is wrong")
	}
	if reservedOn(netip.MustParsePrefix("192.0.2.7/32"), netip.MustParseAddr("192.0.2.7")) != nil {
		t.Error("a single address is no network with a gateway")
	}
	for addr, want := range map[string]string{
		"10.64.0.0":   "it's the address of the 10.64.0.0/24 network itself",
		"10.64.0.1":   "it's the gateway of 10.64.0.0/24",
		"10.64.0.255": "it's the broadcast address of 10.64.0.0/24",
	} {
		a := netip.MustParseAddr(addr)
		err := refuseAddress(a, "eth0", reservedOn(sub, a))
		if got := err.Error(); got != addr+" can't be the address of the card eth0: "+want+"." {
			t.Errorf("%s is refused as %q", addr, got)
		}
		wordedByTheMessage(t, err)
	}
}

// wordedByTheMessage checks that an address refused is worded by the
// message of vms.address_taken alone, as each language's translation of it
// words it: the error says which reason, one the message has words for,
// and names nothing but addresses, names and modes, never words of its
// own, which a translation would leave in English.
func wordedByTheMessage(t *testing.T, err error) {
	t.Helper()
	var refused *i18n.Error
	for e := err; e != nil; e = errors.Unwrap(e) {
		if ie, ok := e.(*i18n.Error); ok && ie.Code == ErrAddressTaken.Code {
			refused = ie
			break
		}
	}
	if refused == nil {
		t.Errorf("no address is refused: %v", err)
		return
	}
	if refused.Params["why"] == nil {
		t.Errorf("the refusal says no reason: %v", refused.Params)
	}
	for k, v := range refused.Params {
		if s, ok := v.(string); !ok || strings.ContainsAny(s, " \t") {
			t.Errorf("the refusal's %s is %q, words of its own", k, v)
		}
	}
	if strings.HasSuffix(i18n.Format(addressTakenMessage, refused.Params), ": it's taken.") {
		t.Errorf("the message has no words for the reason %v", refused.Params["why"])
	}
}

// An address a card is given is never one its bridge's DHCP server hands
// out: the next free one is past the gateway and short of the leases, the
// one a card had before goes once the server hands it out, and a network
// whose addresses for fixed ones are all taken is full.
func TestAssignedAddressesStayOutOfTheLeases(t *testing.T) {
	sub := netip.MustParsePrefix("10.64.1.0/24")
	b := capabilities.NetworkBridge{Name: "rsbr1", Mode: capabilities.BridgeNAT, Subnets: []netip.Prefix{sub},
		Leases: []capabilities.AddressRange{{First: netip.MustParseAddr("10.64.1.128"), Last: netip.MustParseAddr("10.64.1.254")}}}
	taken := map[netip.Addr]bool{}
	if a, ok := freeAddress(b, sub, taken); !ok || a != netip.MustParseAddr("10.64.1.2") {
		t.Errorf("the first free address = %v, %v", a, ok)
	}
	for a := netip.MustParseAddr("10.64.1.2"); a != netip.MustParseAddr("10.64.1.128"); a = a.Next() {
		taken[a] = true
	}
	if a, ok := freeAddress(b, sub, taken); ok {
		t.Errorf("with every address short of the leases taken, %v is free", a)
	}
	before := MachineSpec{Networks: []NIC{{Name: "eth0", Mode: "nat", Address: "10.64.1.200/24"}, {Name: "eth1", Mode: "nat", Address: "10.64.1.20/24"}}}
	if a, ok := previousAddress(before, "eth0", b, sub, map[netip.Addr]bool{}); ok {
		t.Errorf("a card keeps %v, which the DHCP server hands out", a)
	}
	if a, ok := previousAddress(before, "eth1", b, sub, map[netip.Addr]bool{}); !ok || a != netip.MustParseAddr("10.64.1.20") {
		t.Errorf("a card's address before = %v, %v", a, ok)
	}
	first := netip.MustParseAddr("10.64.1.128")
	if why := refuseAddress(first, "eth0", leasedOn(b, first)).Error(); !strings.Contains(why, "hands out 10.64.1.128 to 10.64.1.254") {
		t.Errorf("why the first lease can't be fixed: %q", why)
	}
	for _, addr := range []string{"10.64.1.127", "10.64.1.255", "10.64.2.130"} {
		if why := leasedOn(b, netip.MustParseAddr(addr)); why != nil {
			t.Errorf("%s is leased: %v", addr, why)
		}
	}
}
