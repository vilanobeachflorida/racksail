package home

import (
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
)

func homeMesh() HeadscaleConfig {
	return HeadscaleConfig{
		Host: "mesh.example.com", BaseDomain: "mesh.home.arpa", MagicDNS: true,
		Prefix4: "100.64.0.0/10", Prefix6: "fd7a:115c:a1e0::/48",
	}
}

func TestHeadscaleGolden(t *testing.T) {
	conf, err := homeMesh().Render()
	if err != nil {
		t.Fatal(err)
	}
	unit, err := headscaleUnitFile(homeMesh())
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "headscale-tailscale-relays.golden", modulestest.AnyRelease(joinedFiles(map[string][]byte{"config.yaml": conf, headscaleUnit: unit}), headscaleUpstream, headscaleRelease.Version))

	own := homeMesh()
	own.EmbeddedRelay, own.ExpiryDays, own.Nameservers = true, 30, []string{"192.168.1.1", "2606:4700:4700::1111"}
	conf, err = own.Render()
	if err != nil {
		t.Fatal(err)
	}
	unit, err = headscaleUnitFile(own)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "headscale-own-relay.golden", modulestest.AnyRelease(joinedFiles(map[string][]byte{"config.yaml": conf, headscaleUnit: unit}), headscaleUpstream, headscaleRelease.Version))
	if !strings.Contains(string(unit), "SocketBindAllow=udp:3478") {
		t.Errorf("the unit doesn't let the relay bind STUN:\n%s", unit)
	}
	if got := own.ServerURL(); got != "https://mesh.example.com" {
		t.Errorf("server URL = %s", got)
	}
}

func TestHeadscaleRejects(t *testing.T) {
	for name, change := range map[string]func(*HeadscaleConfig){
		"no host":           func(c *HeadscaleConfig) { c.Host = "" },
		"host in domain":    func(c *HeadscaleConfig) { c.Host = "hs.mesh.home.arpa" },
		"same domain":       func(c *HeadscaleConfig) { c.BaseDomain = c.Host },
		"bad nameserver":    func(c *HeadscaleConfig) { c.Nameservers = []string{"one.one.one.one"} },
		"prefix outside":    func(c *HeadscaleConfig) { c.Prefix4 = "10.0.0.0/8" },
		"v6 prefix outside": func(c *HeadscaleConfig) { c.Prefix6 = "fd00::/48" },
		"expiry":            func(c *HeadscaleConfig) { c.ExpiryDays = -1 },
		"quote in host":     func(c *HeadscaleConfig) { c.Host = `mesh".example.com` },
	} {
		c := homeMesh()
		change(&c)
		if _, err := c.Render(); err == nil {
			t.Errorf("%s: rendered", name)
		}
	}
}

// A list tells keys apart by the prefix Headscale lists them by, the same
// for a key as made and as listed, and never shows what signs a device in.
func TestKeyPrefix(t *testing.T) {
	const prefix = "hskey-auth-A1b2-C3d_E4f"
	for _, tc := range []struct{ key, want string }{
		{prefix + "-" + strings.Repeat("s3cr3t-", 9) + "x", prefix},
		{prefix + "-***", prefix},
		{"hskey-auth-short-***", "hskey-auth-short"},
		// Keys from before Headscale hashed them, which it lists whole.
		{"0123456789abcdef0123456789abcdef0123456789abcdef", "0123456789ab"},
		{"tiny", "tiny"},
	} {
		if got := keyPrefix(tc.key); got != tc.want {
			t.Errorf("keyPrefix(%q) = %q, want %q", tc.key, got, tc.want)
		}
	}
	if keyPrefix(prefix+"-AAAA") == keyPrefix("hskey-auth-A1b2-C3d_E4g-AAAA") {
		t.Error("two keys that differ in their prefix's last character look the same")
	}
}
