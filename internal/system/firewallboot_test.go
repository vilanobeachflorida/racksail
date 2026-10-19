package system

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestFirewallExtrasGolden(t *testing.T) {
	p := FirewallPolicy{
		Open: []PortRule{
			{Protocol: "tcp", Ports: []string{"22"}, Comment: "SSH"},
			{Protocol: "tcp", Ports: []string{"443"}, To: []string{"203.0.113.20", "2001:db8::20"}, Comment: "Its own address"},
			{Protocol: "udp", Ports: []string{"51820"}, From: []string{"198.51.100.0/24"}, To: []string{"203.0.113.20", "2001:db8::20"}, Comment: "WireGuard"},
		},
		Bans:      []BanSet{{Name: "manual", Timeout: 24 * time.Hour}},
		BlockSets: []string{"countries"},
		Rules: []CustomRule{
			{Protocol: "tcp", Ports: []string{"8080", "9000-9100"}, From: []string{"192.0.2.0/24"}, Action: "accept", Comment: "Office"},
			{From: []string{"198.51.100.66"}, Action: "drop", Comment: "Scanner"},
			{Protocol: "udp", Action: "reject", To: []string{"2001:db8::20"}, Comment: "No UDP there"},
		},
		Services:   []InterfaceRule{{Interface: "rsbr0", Protocol: "udp", Ports: []string{"67"}}},
		Forwards:   []PortForward{{Protocol: "tcp", Ports: "25565", Address: "10.64.0.12", Comment: "Game server"}, {Protocol: "tcp", Ports: "2222", Address: "fd64::12", Port: 22, From: []string{"2001:db8:1::/48"}}},
		Forward:    []ForwardRule{{In: "rsbr0"}},
		Masquerade: []MasqueradeRule{{Source: "10.64.0.0/24"}, {Source: "fd64::/64"}},
	}
	out, err := p.Render()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "firewall-extras.nft", out)
	if _, err := CheckRuleset(out); err != nil {
		t.Errorf("what Render writes is refused: %v", err)
	}
	for name, bad := range map[string]FirewallPolicy{
		"ports without a protocol":   {Rules: []CustomRule{{Ports: []string{"80"}, Action: "accept"}}},
		"an unknown action":          {Rules: []CustomRule{{Action: "allow"}}},
		"a comment that escapes":     {Rules: []CustomRule{{Action: "drop", Comment: `x" accept`}}},
		"families that don't meet":   {Open: []PortRule{{Protocol: "tcp", Ports: []string{"80"}, From: []string{"192.0.2.1"}, To: []string{"2001:db8::1"}}}},
		"a forward to a name":        {Forwards: []PortForward{{Protocol: "tcp", Ports: "80", Address: "vm.example"}}},
		"a range to one port":        {Forwards: []PortForward{{Protocol: "tcp", Ports: "80-90", Address: "10.0.0.2", Port: 8080}}},
		"a forward of another fam":   {Forwards: []PortForward{{Protocol: "tcp", Ports: "80", Address: "10.0.0.2", From: []string{"2001:db8::/32"}}}},
		"a service on a bad name":    {Services: []InterfaceRule{{Interface: "br0; drop", Protocol: "udp", Ports: []string{"67"}}}},
		"a service without ports":    {Services: []InterfaceRule{{Interface: "rsbr0", Protocol: "udp"}}},
		"masquerade through garbage": {Masquerade: []MasqueradeRule{{Source: "10.0.0.0/8", Out: "eth0 }"}}},
	} {
		if _, err := bad.Render(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: Render should fail: %v", name, err)
		}
	}
}

func TestFirewallBootGolden(t *testing.T) {
	ruleset, err := FirewallPolicy{
		Open:      []PortRule{{Protocol: "tcp", Ports: []string{"22"}, Comment: "SSH"}},
		Bans:      []BanSet{{Name: "ssh", Timeout: time.Hour}},
		BlockSets: []string{"countries"},
	}.Render()
	if err != nil {
		t.Fatal(err)
	}
	script, err := FirewallBootScript(ruleset, map[SetRef][]SetElement{
		FirewallSet("block_countries", false): {{Value: "198.19.0.0/22"}, {Value: "198.18.0.0-198.18.0.9"}},
		FirewallSet("block_countries", true):  {{Value: "2001:db8:8000::/35"}},
		FirewallSet("ban_ssh", false):         {{Value: "203.0.113.66", Timeout: 90 * time.Minute}},
	})
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "firewall-boot.golden", append(append(FirewallBootUnit(), "### script\n"...), script...))
	if !strings.HasPrefix(string(script), GeneratedHeader+"\ntable inet racksail\ndelete table inet racksail\n") {
		t.Errorf("the script doesn't replace the table first:\n%s", script)
	}
	if strings.Count(string(script), GeneratedHeader) != 1 {
		t.Error("the script repeats the ruleset's header")
	}
	if _, err := FirewallBootScript(ruleset, map[SetRef][]SetElement{FirewallSet("elsewhere", false): {{Value: "192.0.2.1"}}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a set the ruleset doesn't declare: %v", err)
	}
	if _, err := FirewallBootScript(ruleset, map[SetRef][]SetElement{FirewallSet("ban_ssh", false): {{Value: "192.0.2.1 }; flush ruleset"}}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("an element that escapes: %v", err)
	}
	if _, err := FirewallBootScript([]byte("flush ruleset\n"), nil); !errors.Is(err, ErrInvalid) {
		t.Errorf("a ruleset that isn't Racksail's: %v", err)
	}
}

func TestValidSetElement(t *testing.T) {
	for v, want := range map[string]bool{
		"192.0.2.1": true, "192.0.2.0/24": true, "2001:db8::/32": true, "192.0.2.1-192.0.2.9": true, "2001:db8::1-2001:db8::9": true,
		"192.0.2.9-192.0.2.1": false, "192.0.2.1-2001:db8::1": false, "example.com": false, "192.0.2.1 }": false, "": false,
		"fe80::1%eth0-fe80::2": false,
	} {
		if got := ValidSetElement(v); got != want {
			t.Errorf("ValidSetElement(%q) = %v", v, got)
		}
	}
}
