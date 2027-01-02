package system

import (
	"errors"
	"slices"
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
		Services: []InterfaceRule{{Interface: "rsbr0", Protocol: "udp", Ports: []string{"67"}}, {Interface: "rsbr2", Protocol: "udp", Ports: []string{"67"}}},
		Isolated: []string{"rsbr2"},
		Forwards: []PortForward{
			{Protocol: "tcp", Ports: "25565", Address: "10.64.0.12", Comment: "Game server"},
			{Protocol: "tcp", Ports: "2222", Address: "fd64::12", Port: 22, From: []string{"2001:db8:1::/48"}},
			{Protocol: "tcp", Ports: "8443", Address: "10.64.0.13", To: []string{"203.0.113.20"}, Comment: "Its own address"},
		},
		Forward:    []ForwardRule{{In: "rsbr0"}, {In: "rsbr0", Out: "rsbr0"}, {In: "rsbr2", Out: "rsbr2"}, {In: "br-*"}},
		Masquerade: []MasqueradeRule{{Source: "10.64.0.0/24", Hairpin: true}, {Source: "fd64::/64"}},
		RateLimits: []RateLimit{{Protocol: "tcp", Port: 25565, Rate: 30, Per: "minute"}},
		DenyFrom:   []string{"192.0.2.66"},
	}
	out, err := p.Render()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "firewall-extras.nft", out)
	if _, err := CheckRuleset(out); err != nil {
		t.Errorf("what Render writes is refused: %v", err)
	}
	text := string(out)
	// What a forward sends on passes the same checks as what comes in for
	// the server: the deny list, bans and countries, the rate limits and
	// the admin's own rules, by the port and address it arrived for.
	incoming := text[strings.Index(text, "chain barred {"):strings.Index(text, "chain input {")]
	for _, want := range []string{"ip saddr @deny_v4 drop", "ip saddr @ban_manual_v4 drop", "ip saddr @block_countries_v4 drop",
		"ct original proto-dst 25565 ct state new add @rate_tcp_25565_v4", `ct original proto-dst { 8080, 9000-9100 } accept comment "Office"`,
		"meta nfproto ipv6 ct original ip6 daddr { 2001:db8::20 } meta l4proto udp reject"} {
		if !strings.Contains(incoming, want) {
			t.Errorf("the incoming chain lacks %q:\n%s", want, incoming)
		}
	}
	forward := text[strings.Index(text, "chain forward {"):strings.Index(text, "chain output {")]
	if !strings.Contains(forward, "ct status dnat jump incoming\n\t\tct status dnat accept") {
		t.Errorf("forwarded traffic skips the incoming chain:\n%s", forward)
	}
	// A forward without addresses of its own takes only what is for the
	// server, not what machines behind it send elsewhere to the same port.
	if !strings.Contains(text, "fib daddr type local tcp dport 25565 dnat ip to 10.64.0.12") ||
		strings.Contains(text, "fib daddr type local tcp dport 8443") {
		t.Errorf("forwards match the wrong destinations:\n%s", text)
	}
	// An isolated bridge reaches DHCP and nothing else of the server's.
	if strings.Index(text, `iifname "rsbr2" udp dport 67 accept`) > strings.Index(text, `iifname "rsbr2" drop`) {
		t.Error("the isolated bridge's services come after its drop")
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

// Connections go on whatever becomes of the rules, but not those of an
// address that is denied or banned, whether they are to the server or
// through a forward. The allow list still wins over bans, and the
// connections the server opened itself aren't touched.
func TestBansCutOpenConnections(t *testing.T) {
	out, err := FirewallPolicy{
		Open:       []PortRule{{Protocol: "tcp", Ports: []string{"443"}}},
		AllowFrom:  []string{"198.51.100.0/24"},
		DenyFrom:   []string{"192.0.2.66"},
		Bans:       []BanSet{{Name: "panel", Timeout: time.Hour}, {Name: "ssh", Timeout: time.Hour}},
		BlockSets:  []string{"countries"},
		RateLimits: []RateLimit{{Protocol: "tcp", Port: 22, Rate: 10, Per: "minute"}},
	}.Render()
	if err != nil {
		t.Fatal(err)
	}
	chain := func(name string) []string {
		t.Helper()
		_, rest, ok := strings.Cut(string(out), "\tchain "+name+" {\n")
		if !ok {
			t.Fatalf("no chain %s:\n%s", name, out)
		}
		body, _, _ := strings.Cut(rest, "\n\t}\n")
		return strings.Split(strings.ReplaceAll(body, "\t", ""), "\n")
	}
	before := func(name string, lines ...string) {
		t.Helper()
		last := -1
		for _, want := range lines {
			at := slices.Index(chain(name), want)
			if at <= last {
				t.Errorf("the %s chain has %q at line %d, after %d:\n%s", name, want, at, last, strings.Join(chain(name), "\n"))
			}
			last = at
		}
	}
	const accepted = "ct state vmap { established : accept, related : accept, invalid : drop }"
	before("barred", "ip saddr @deny_v4 drop", "ip saddr @allow_v4 accept", "ip saddr @cluster_v4 udp dport 53 accept",
		"ip saddr . tcp dport @cluster_tcp_v4 accept", "ip saddr @ban_panel_v4 drop", "ip6 saddr @ban_panel_v6 drop", "ip saddr @ban_ssh_v4 drop")
	before("incoming", "jump barred", "ip saddr @block_countries_v4 drop")
	before("input", `iif "lo" accept`, "ct state established ct direction original jump barred", accepted, "jump incoming")
	before("forward", "ct status dnat ct state established ct direction original jump barred", accepted, "ct status dnat jump incoming")
	// Countries and limits are for new connections.
	for _, line := range chain("barred") {
		if strings.Contains(line, "@block_") || strings.Contains(line, "@rate_") {
			t.Errorf("open connections are held to %q", line)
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

func TestTimeoutSets(t *testing.T) {
	ruleset, err := FirewallPolicy{
		Bans:       []BanSet{{Name: "ssh", Timeout: time.Hour}},
		BlockSets:  []string{"countries"},
		RateLimits: []RateLimit{{Protocol: "tcp", Port: 22, Rate: 10, Per: "minute"}},
		Outbound:   []OutboundRule{{Cgroups: "out_blog", CgroupLevel: 3, Mark: 1, SNAT4: "203.0.113.11", Out4: "eth0"}},
	}.Render()
	if err != nil {
		t.Fatal(err)
	}
	kept, err := TimeoutSets(ruleset)
	if err != nil {
		t.Fatal(err)
	}
	want := []SetRef{FirewallSet("ban_ssh", false), FirewallSet("ban_ssh", true)}
	if !slices.Equal(kept, want) {
		t.Errorf("sets kept = %v, want %v", kept, want)
	}
	one, _ := TimeoutSets([]byte("table inet racksail {\n  set a { type ipv4_addr; flags timeout }\n  set b { type ipv4_addr; flags dynamic, timeout; }\n}\n"))
	if !slices.Equal(one, []SetRef{{Family: "inet", Table: "racksail", Set: "a"}}) {
		t.Errorf("sets kept from one line = %v", one)
	}
	if _, err := TimeoutSets([]byte("flush ruleset\n")); !errors.Is(err, ErrInvalid) {
		t.Errorf("a ruleset that isn't Racksail's: %v", err)
	}
}

func TestValidCgroupPath(t *testing.T) {
	for v, want := range map[string]bool{
		"racksail.slice": true, "racksail.slice/racksail-accounts.slice/racksail-accounts-blog.slice": true,
		"system.slice/ssh.service": true, "user.slice/user-1000.slice/session-2.scope": true,
		"": false, "/racksail.slice": false, "racksail.slice/": false, "racksail.slice/../etc": false, "racksail": false,
		`racksail.slice" }`: false, "racksail.slice/.slice": false,
	} {
		if got := ValidCgroupPath(v); got != want {
			t.Errorf("ValidCgroupPath(%q) = %v", v, got)
		}
	}
}

func TestValidPortElement(t *testing.T) {
	for v, want := range map[string]bool{
		"10.0.0.12 . 3306": true, "10.0.1.0/24 . 5432": true, "2001:db8::12 . 3306": true, "2001:db8::/64 . 1": true, "10.0.0.12 . 65535": true,
		"0.0.0.0/0 . 53": true, "::/0 . 53": true, "192.0.2.0/24 . 8000-8010": true, "::/0 . 1-65535": true,
		"10.0.0.12": false, "10.0.0.12 . 0": false, "10.0.0.12 . 65536": false, "10.0.0.12 . 03306": false, "10.0.0.12 . 3306 }": false,
		"10.0.0.12 .3306": false, "10.0.0.1-10.0.0.9 . 3306": false, "fe80::1%eth0 . 3306": false, "example.com . 3306": false, " . 3306": false,
		"10.0.0.12 . 8010-8000": false, "10.0.0.12 . 8000-8000": false, "10.0.0.12 . 0-80": false, "10.0.0.12 . 80-": false, "10.0.0.12 . -80": false,
		"10.0.0.12 . 80-90-100": false, "10.0.0.12 . 80-65536": false,
	} {
		if got := ValidPortElement(v); got != want {
			t.Errorf("ValidPortElement(%q) = %v", v, got)
		}
	}
}

// The cluster's sets of networks and ports, and no other set, take them.
func TestPortSet(t *testing.T) {
	for name, want := range map[string]bool{
		"cluster_tcp_v4": true, "cluster_tcp_v6": true, "cluster_open_tcp_v4": true, "cluster_open_udp_v6": true,
		"cluster_v4": false, "cluster_tcp": false, "cluster_open_udp": false, "cluster_tcp_v4x": false, "ban_ssh_v4": false, "allow_v6": false,
	} {
		if got := PortSet(name); got != want {
			t.Errorf("PortSet(%q) = %v", name, got)
		}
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
