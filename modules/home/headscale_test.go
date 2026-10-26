package home

import (
	"strings"
	"testing"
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
	golden(t, "headscale-tailscale-relays.golden", joinedFiles(map[string][]byte{"config.yaml": conf, headscaleUnit: unit}))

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
	golden(t, "headscale-own-relay.golden", joinedFiles(map[string][]byte{"config.yaml": conf, headscaleUnit: unit}))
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
