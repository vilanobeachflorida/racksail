package home

import (
	"net/netip"
	"strings"
	"testing"
)

// fixedKey makes a deterministic key for golden files.
func fixedKey(t *testing.T, fill byte) WireGuardKey {
	t.Helper()
	var k WireGuardKey
	for i := range k {
		k[i] = fill + byte(i)
	}
	return k
}

func TestWireGuardKeys(t *testing.T) {
	priv, err := NewWireGuardPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	if priv[0]&7 != 0 || priv[31]&128 != 0 || priv[31]&64 == 0 {
		t.Errorf("private key is not clamped: %x", priv)
	}
	pub, err := priv.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseWireGuardKey(pub.String())
	if err != nil || parsed != pub {
		t.Errorf("ParseWireGuardKey(%s) = %v, %v", pub, parsed, err)
	}
	if len(pub.String()) != 44 {
		t.Errorf("encoded key is %d characters, want 44", len(pub.String()))
	}

	// RFC 7748 section 6.1 test vector.
	alice, err := ParseWireGuardKey("dwdtCnMYpX08FsFyUbJmRd9ML4frwJkqsXf7pR25LCo=")
	if err != nil {
		t.Fatal(err)
	}
	alicePub, err := alice.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := alicePub.String(), "hSDwCYkwp1R0i33ctD73Wg2/Og0mOBr066SpjqqbTmo="; got != want {
		t.Errorf("public key = %s, want %s", got, want)
	}

	for _, bad := range []string{"", "not base64!", "AAAA"} {
		if _, err := ParseWireGuardKey(bad); err == nil {
			t.Errorf("ParseWireGuardKey(%q) succeeded", bad)
		}
	}

	psk, err := NewWireGuardPresharedKey()
	if err != nil || psk.IsZero() {
		t.Errorf("preshared key %v, %v", psk, err)
	}
}

func phoneConfig(t *testing.T, mode TunnelMode) ClientConfig {
	return ClientConfig{
		PrivateKey:      fixedKey(t, 1),
		Addresses:       []netip.Prefix{netip.MustParsePrefix("10.66.0.2/24"), netip.MustParsePrefix("fd66::2/64")},
		DNS:             []netip.Addr{netip.MustParseAddr("10.66.0.1")},
		ServerPublicKey: fixedKey(t, 100),
		PresharedKey:    fixedKey(t, 200),
		Endpoint:        "home.racksail.com:51820",
		Tunnel:          mode,
		Routes:          []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24")},
		Keepalive:       25,
	}
}

func TestClientConfigGolden(t *testing.T) {
	full, err := phoneConfig(t, TunnelFull).Render()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "wireguard-client-full.conf", full)

	split, err := phoneConfig(t, TunnelSplit).Render()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "wireguard-client-split.conf", split)

	minimal := phoneConfig(t, TunnelSplit)
	minimal.DNS = nil
	minimal.PresharedKey = WireGuardKey{}
	minimal.Keepalive = 0
	minimal.MTU = 1420
	out, err := minimal.Render()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "wireguard-client-minimal.conf", out)
}

func TestClientConfigSplitRoutes(t *testing.T) {
	c := phoneConfig(t, TunnelSplit)
	c.DNS = []netip.Addr{netip.MustParseAddr("192.168.9.9")}
	c.Routes = []netip.Prefix{netip.MustParsePrefix("192.168.1.7/24"), netip.MustParsePrefix("192.168.1.0/24")}
	got := joinPrefixes(c.AllowedIPs())
	if want := "10.66.0.0/24, fd66::/64, 192.168.1.0/24, 192.168.9.9/32"; got != want {
		t.Errorf("AllowedIPs = %s, want %s", got, want)
	}
	// A resolver inside the tunnel needs no route of its own.
	c.DNS = []netip.Addr{netip.MustParseAddr("10.66.0.1")}
	if got := joinPrefixes(c.AllowedIPs()); got != "10.66.0.0/24, fd66::/64, 192.168.1.0/24" {
		t.Errorf("AllowedIPs with a resolver in the tunnel = %s", got)
	}
	if got := joinPrefixes(phoneConfig(t, TunnelFull).AllowedIPs()); got != "0.0.0.0/0, ::/0" {
		t.Errorf("a full tunnel's AllowedIPs = %s", got)
	}
}

func TestClientConfigRejects(t *testing.T) {
	for name, change := range map[string]func(*ClientConfig){
		"no server key":    func(c *ClientConfig) { c.ServerPublicKey = WireGuardKey{} },
		"no address":       func(c *ClientConfig) { c.Addresses = nil },
		"split, no routes": func(c *ClientConfig) { c.Tunnel = TunnelSplit; c.Routes = nil },
		"unknown mode":     func(c *ClientConfig) { c.Tunnel = "half" },
		"no port":          func(c *ClientConfig) { c.Endpoint = "home.racksail.com" },
		"bad port":         func(c *ClientConfig) { c.Endpoint = "home.racksail.com:70000" },
		"injected host":    func(c *ClientConfig) { c.Endpoint = "a\nPostUp = x:1" },
		"keepalive":        func(c *ClientConfig) { c.Keepalive = -1 },
		"mtu":              func(c *ClientConfig) { c.MTU = 100 },
		"signed port":      func(c *ClientConfig) { c.Endpoint = "home.racksail.com:+51820" },
		"zero port":        func(c *ClientConfig) { c.Endpoint = "home.racksail.com:0" },
		"invalid DNS":      func(c *ClientConfig) { c.DNS = []netip.Addr{{}} },
		"zoned DNS":        func(c *ClientConfig) { c.DNS = []netip.Addr{netip.MustParseAddr("fe80::1%wlan0")} },
		"invalid route":    func(c *ClientConfig) { c.Tunnel = TunnelSplit; c.Routes = []netip.Prefix{{}} },
	} {
		c := phoneConfig(t, TunnelFull)
		change(&c)
		if out, err := c.Render(); err == nil {
			t.Errorf("%s: rendered %s", name, out)
		} else if strings.TrimSpace(err.Error()) == "" {
			t.Errorf("%s: empty error", name)
		}
	}
}

// A peer that made its own keys gets a configuration with a line for its
// private key.
func TestClientConfigWithoutPrivateKey(t *testing.T) {
	c := phoneConfig(t, TunnelFull)
	c.PrivateKey = WireGuardKey{}
	out, err := c.Render()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "PrivateKey = "+privateKeyPlaceholder+"\n") {
		t.Errorf("configuration:\n%s", out)
	}
}

func homeServer(t *testing.T) WireGuardServer {
	return WireGuardServer{
		Interface: "wg0", Port: 51820, MTU: 1420,
		Addresses: []string{"10.8.0.1/24", "fd42:8::1/64"},
		Peers: []WireGuardPeer{
			{ID: "vpnpeer_phone", PublicKey: fixedKey(t, 10).String(), PresharedKey: fixedKey(t, 20).String(), AllowedIPs: []string{"10.8.0.2/32", "fd42:8::2/128"}},
			{ID: "vpnpeer_laptop", PublicKey: fixedKey(t, 30).String(), AllowedIPs: []string{"10.8.0.3/32"}},
		},
	}
}

func TestWireGuardServerGolden(t *testing.T) {
	files, err := homeServer(t).Render()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "wireguard-server.golden", joinedFiles(files))
	// The firewall decides what peers reach past the server, so networkd
	// neither forwards nor masquerades for the interface: it would turn
	// IPv6 forwarding on for the whole server without keeping the router
	// advertisements its other interfaces take.
	s := homeServer(t)
	if network := string(files[s.NetworkName()]); strings.Contains(network, "Forwarding") || strings.Contains(network, "IPMasquerade") {
		t.Errorf("networkd forwards for the VPN:\n%s", network)
	}
	// The network module's configuration only replaces files starting
	// with 50-racksail.
	for name := range files {
		if strings.HasPrefix(name, "50-racksail") {
			t.Errorf("%s would be replaced by the network module", name)
		}
	}
}

func TestWireGuardServerRejects(t *testing.T) {
	for name, change := range map[string]func(*WireGuardServer){
		"interface":        func(s *WireGuardServer) { s.Interface = "eth0" },
		"port":             func(s *WireGuardServer) { s.Port = 0 },
		"no address":       func(s *WireGuardServer) { s.Addresses = nil },
		"bad address":      func(s *WireGuardServer) { s.Addresses = []string{"10.8.0.1"} },
		"mtu":              func(s *WireGuardServer) { s.MTU = 100 },
		"bad peer id":      func(s *WireGuardServer) { s.Peers[0].ID = "../etc" },
		"same peer twice":  func(s *WireGuardServer) { s.Peers[1].ID = s.Peers[0].ID },
		"shared key":       func(s *WireGuardServer) { s.Peers[1].PublicKey = s.Peers[0].PublicKey },
		"bad psk":          func(s *WireGuardServer) { s.Peers[0].PresharedKey = "x" },
		"network route":    func(s *WireGuardServer) { s.Peers[0].AllowedIPs = []string{"10.8.0.0/24"} },
		"injected address": func(s *WireGuardServer) { s.Peers[0].AllowedIPs = []string{"10.8.0.2/32\n[WireGuardPeer]"} },
	} {
		s := homeServer(t)
		change(&s)
		if _, err := s.Render(); err == nil {
			t.Errorf("%s: rendered", name)
		}
	}
}

// Peers get addresses in order, never the network's own, its broadcast or
// the server's, and their IPv6 addresses sit where their IPv4 ones do.
func TestPeerAddresses(t *testing.T) {
	n4 := netip.MustParsePrefix("10.8.0.0/29")
	var usable []string
	for a := n4.Addr(); n4.Contains(a); a = a.Next() {
		if usablePeerAddress(n4, a) {
			usable = append(usable, a.String())
		}
	}
	if got := strings.Join(usable, " "); got != "10.8.0.2 10.8.0.3 10.8.0.4 10.8.0.5 10.8.0.6" {
		t.Errorf("usable addresses: %s", got)
	}
	a6, ok := peerAddress6(n4, netip.MustParsePrefix("fd42:8::/64"), netip.MustParseAddr("10.8.0.6"))
	if !ok || a6.String() != "fd42:8::6" {
		t.Errorf("IPv6 address = %s, %v", a6, ok)
	}
	if _, ok := peerAddress6(netip.MustParsePrefix("10.8.0.0/16"), netip.MustParsePrefix("fd42:8::ff00/120"), netip.MustParseAddr("10.8.3.1")); ok {
		t.Error("an IPv6 network too small for the address gave one")
	}
}
