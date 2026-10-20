package vms

import (
	"net/netip"
	"strconv"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A machine that forwards the hub's or Incus's migration port would take
// the cluster's own traffic away from them.
func TestServerPortsHoldTheClustersOwn(t *testing.T) {
	ports := serverPorts()
	for _, key := range []string{
		"tcp/22", "tcp/8443",
		"tcp/" + strconv.Itoa(agent.DefaultHubPort),
		"tcp/" + strconv.Itoa(system.MigrationPort),
	} {
		if ports[key] == "" {
			t.Errorf("%s isn't held for the server", key)
		}
	}
}

func TestReservedOn(t *testing.T) {
	sub := netip.MustParsePrefix("10.64.0.0/24")
	for addr, reserved := range map[string]bool{
		"10.64.0.0": true, "10.64.0.1": true, "10.64.0.255": true,
		"10.64.0.2": false, "10.64.0.254": false,
	} {
		if got := reservedOn(sub, netip.MustParseAddr(addr)) != ""; got != reserved {
			t.Errorf("%s reserved = %v, want %v", addr, got, reserved)
		}
	}
	v6 := netip.MustParsePrefix("fd42::/64")
	if reservedOn(v6, netip.MustParseAddr("fd42::1")) == "" || reservedOn(v6, netip.MustParseAddr("fd42::2")) != "" {
		t.Error("IPv6 gateway handling is wrong")
	}
	if reservedOn(netip.MustParsePrefix("192.0.2.7/32"), netip.MustParseAddr("192.0.2.7")) != "" {
		t.Error("a single address is no network with a gateway")
	}
}
