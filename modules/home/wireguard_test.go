package home

import (
	"bytes"
	"flag"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files")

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
		Addresses:       []netip.Prefix{netip.MustParsePrefix("10.66.0.2/32"), netip.MustParsePrefix("fd66::2/128")},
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
	c.Routes = []netip.Prefix{netip.MustParsePrefix("192.168.1.7/24"), netip.MustParsePrefix("192.168.1.0/24")}
	got := joinPrefixes(c.AllowedIPs())
	if want := "192.168.1.0/24, 10.66.0.1/32"; got != want {
		t.Errorf("AllowedIPs = %s, want %s", got, want)
	}
	c.Routes = append(c.Routes, netip.MustParsePrefix("10.66.0.0/24"))
	if got := joinPrefixes(c.AllowedIPs()); got != "192.168.1.0/24, 10.66.0.0/24" {
		t.Errorf("AllowedIPs with the tunnel network = %s", got)
	}
}

func TestClientConfigRejects(t *testing.T) {
	for name, change := range map[string]func(*ClientConfig){
		"no private key":   func(c *ClientConfig) { c.PrivateKey = WireGuardKey{} },
		"no server key":    func(c *ClientConfig) { c.ServerPublicKey = WireGuardKey{} },
		"no address":       func(c *ClientConfig) { c.Addresses = nil },
		"split, no routes": func(c *ClientConfig) { c.Tunnel = TunnelSplit; c.Routes = nil },
		"unknown mode":     func(c *ClientConfig) { c.Tunnel = "half" },
		"no port":          func(c *ClientConfig) { c.Endpoint = "home.racksail.com" },
		"bad port":         func(c *ClientConfig) { c.Endpoint = "home.racksail.com:70000" },
		"injected host":    func(c *ClientConfig) { c.Endpoint = "a\nPostUp = x:1" },
		"keepalive":        func(c *ClientConfig) { c.Keepalive = -1 },
		"mtu":              func(c *ClientConfig) { c.MTU = 100 },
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
