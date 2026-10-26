package vms

import (
	"net/netip"
	"strconv"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/config"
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
