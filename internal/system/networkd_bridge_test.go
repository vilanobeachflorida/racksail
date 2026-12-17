package system

import (
	"errors"
	"testing"
)

func TestNetworkdBridgesGolden(t *testing.T) {
	cfg := NetworkConfig{
		NetDevs: []NetDev{{Name: "rsbr0", Kind: "bridge"}, {Name: "rsbr1", Kind: "bridge"}, {Name: "rsbr2", Kind: "bridge", MACAddress: "52:54:00:12:34:56"}},
		Networks: []NetworkFile{
			{
				Name: "rsbr0", MatchName: "rsbr0", ConfigureWithoutCarrier: true,
				Addresses:    []string{"10.64.0.1/24", "fd64::1/64"},
				DHCPServer:   &DHCPServer{PoolOffset: 10, PoolSize: 245},
				IPv6Prefixes: []string{"fd64::/64"},
			},
			{Name: "rsbr1", MatchName: "rsbr1", ConfigureWithoutCarrier: true, Addresses: []string{"10.64.1.1/24"}, DHCPServer: &DHCPServer{DNS: []string{"10.64.1.1"}}},
			// A bridge on the local network, with what its card is known by.
			{Name: "enp1s0", MatchMAC: "52:54:00:12:34:56", MatchCards: true, Bridge: "rsbr2"},
			{Name: "rsbr2", MatchName: "rsbr2", DHCP: "yes", IAID: 0x0d968f69},
		},
	}
	files, err := cfg.Render()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "networkd-bridges.golden", RenderedNetworkd(files))
	for name, data := range files {
		if err := CheckNetworkdFile(name, data); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	for name, bad := range map[string]NetworkConfig{
		"a DHCP server on a card":        {Networks: []NetworkFile{{Name: "enp1s0", MatchName: "enp1s0", Addresses: []string{"10.0.0.1/24"}, DHCPServer: &DHCPServer{}}}},
		"a DHCP server on public space":  {Networks: []NetworkFile{{Name: "rsbr0", MatchName: "rsbr0", Addresses: []string{"203.0.113.1/24"}, DHCPServer: &DHCPServer{}}}},
		"a bridge matched by MAC":        {Networks: []NetworkFile{{Name: "rsbr0", MatchName: "rsbr0", MatchMAC: "52:54:00:12:34:56", DHCPServer: &DHCPServer{}}}},
		"advertising a public prefix":    {Networks: []NetworkFile{{Name: "rsbr0", MatchName: "rsbr0", Addresses: []string{"2001:db8::1/64"}, IPv6Prefixes: []string{"2001:db8::/64"}}}},
		"advertising an IPv4 network":    {Networks: []NetworkFile{{Name: "rsbr0", MatchName: "rsbr0", IPv6Prefixes: []string{"10.0.0.0/24"}}}},
		"a DHCP pool past the addresses": {Networks: []NetworkFile{{Name: "rsbr0", MatchName: "rsbr0", DHCPServer: &DHCPServer{PoolSize: 70000}}}},
	} {
		if _, err := bad.Render(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: Render should fail: %v", name, err)
		}
	}

	for name, content := range map[string]string{
		"a server on a card":            "[Match]\nName=enp1s0\n[Network]\nDHCPServer=yes\n",
		"advertisements on a card":      "[Match]\nName=enp1s0\n[Network]\nIPv6SendRA=yes\n[IPv6Prefix]\nPrefix=fd00::/64\n",
		"a server matched by MAC":       "[Match]\nMACAddress=52:54:00:12:34:56\n[Network]\nDHCPServer=yes\n",
		"a server on public addresses":  "[Match]\nName=rsbr0\n[Network]\nAddress=203.0.113.1/24\nDHCPServer=yes\n",
		"a pool without a server":       "[Match]\nName=rsbr0\n[DHCPServer]\nPoolOffset=10\n",
		"prefixes without adverts":      "[Match]\nName=rsbr0\n[IPv6Prefix]\nPrefix=fd00::/64\n",
		"a server turned off but there": "[Match]\nName=rsbr0\n[Network]\nDHCPServer=no\n[DHCPServer]\nPoolOffset=10\n",
		"a kind Racksail doesn't match": "[Match]\nName=rsbr0\nKind=bridge\n",
		"only a kind":                   "[Match]\nKind=!*\n",
		"another DHCP option":           "[Match]\nName=rsbr0\n[DHCPv4]\nSendHostname=no\n",
	} {
		if err := CheckNetworkdFile("50-racksail-x.network", []byte(content)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: should be refused: %v", name, err)
		}
	}
}
