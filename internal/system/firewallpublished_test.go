package system

import (
	"errors"
	"strings"
	"testing"
)

// A container engine forwards what arrives for a port it publishes into
// the container, past the input chain, so the openings of that port hold
// what it forwards: after the incoming chain, each opening's senders go on,
// and the rest of what was forwarded for a port an opening holds to some
// senders is dropped.
func TestFirewallPublishedGolden(t *testing.T) {
	p := FirewallPolicy{
		Open: []PortRule{
			{Protocol: "tcp", Ports: []string{"22"}, Comment: "SSH"},
			{Protocol: "tcp", Ports: []string{"8920"}, From: []string{"192.168.1.0/24"}, Comment: "jellyfin-8920-tcp"},
		},
		DenyFrom: []string{"192.168.1.66"},
		Rules:    []CustomRule{{Protocol: "tcp", Ports: []string{"8920"}, From: []string{"198.51.100.7"}, Action: "accept", Comment: "Office"}},
		Published: []PortRule{
			{Protocol: "tcp", Ports: []string{"8920"}, From: []string{"192.168.1.0/24"}, Comment: "jellyfin-8920-tcp"},
			{Protocol: "udp", Ports: []string{"9987-9990"}, From: []string{"198.51.100.0/24", "2001:db8:1::/48"}, Comment: "voice"},
			{Protocol: "udp", Ports: []string{"9990"}, To: []string{"203.0.113.21"}, Comment: "Everyone on its own address"},
			{Protocol: "tcp", Ports: []string{"3000"}, From: []string{"10.0.0.0/8"}, To: []string{"203.0.113.20", "2001:db8::20"}},
		},
		Forward: []ForwardRule{{In: "docker0"}, {In: "br-*"}},
	}
	out, err := p.Render()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "firewall-published.nft", out)
	if _, err := CheckRuleset(out); err != nil {
		t.Errorf("what Render writes is refused: %v", err)
	}
	text := string(out)
	// What the engine forwards passes the deny list and the admin's rules
	// first, and goes on only once the openings of its port let it.
	forward := text[strings.Index(text, "chain forward {"):strings.Index(text, "chain output {")]
	if !strings.Contains(forward, "ct status dnat jump incoming\n\t\tct status dnat jump published\n\t\tct status dnat accept") {
		t.Errorf("forwarded traffic skips the published chain:\n%s", forward)
	}
	published := text[strings.Index(text, "chain published {"):strings.Index(text, "chain input {")]
	verdict := func(line string) string {
		if i := strings.Index(line, " comment "); i >= 0 {
			line = line[:i]
		}
		return line[strings.LastIndex(line, " ")+1:]
	}
	dropped := false
	lines := strings.Split(strings.TrimSpace(published), "\n")
	for _, l := range lines[1 : len(lines)-1] {
		switch verdict(l) {
		case "drop":
			dropped = true
		case "accept":
			if dropped {
				t.Errorf("a connection one opening lets in can be dropped for another first:\n%s", published)
			}
		default:
			t.Errorf("a line of the published chain neither accepts nor drops: %q", l)
		}
	}
	if !dropped {
		t.Errorf("nothing forwarded is dropped:\n%s", published)
	}
	for _, want := range []string{
		`ip saddr { 192.168.1.0/24 } meta l4proto tcp ct original proto-dst 8920 accept comment "jellyfin-8920-tcp"`,
		`meta l4proto tcp ct original proto-dst 8920 drop comment "jellyfin-8920-tcp"`,
		`ip6 saddr { 2001:db8:1::/48 } meta l4proto udp ct original proto-dst 9987-9990 accept comment "voice"`,
		`meta nfproto ipv4 ct original ip daddr { 203.0.113.21 } meta l4proto udp ct original proto-dst 9990 accept`,
		`meta nfproto ipv6 ct original ip6 daddr { 2001:db8::20 } meta l4proto tcp ct original proto-dst 3000 drop`,
	} {
		if !strings.Contains(published, want) {
			t.Errorf("the published chain lacks %q:\n%s", want, published)
		}
	}
	// An opening that lets everyone in drops nothing.
	if strings.Contains(published, `9990 drop comment "Everyone`) {
		t.Errorf("an opening for everyone drops what it forwards:\n%s", published)
	}
	// An opening of IPv4 networks alone lets no IPv6 sender in: its drop
	// names no family, and its accept only IPv4's.
	if strings.Contains(published, "ip6 saddr { 192.168.1.0/24 }") {
		t.Errorf("an IPv4 network is matched as IPv6:\n%s", published)
	}

	// Without published rules there is no such chain, and what was
	// forwarded goes on once the incoming chain lets it.
	plain, err := FirewallPolicy{Open: p.Open}.Render()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "published") {
		t.Errorf("a firewall without published rules renders the chain:\n%s", plain)
	}

	for name, bad := range map[string]FirewallPolicy{
		"a protocol nftables lacks": {Published: []PortRule{{Protocol: "sctp", Ports: []string{"80"}}}},
		"no ports":                  {Published: []PortRule{{Protocol: "tcp"}}},
		"a port out of range":       {Published: []PortRule{{Protocol: "tcp", Ports: []string{"70000"}}}},
		"a comment that escapes":    {Published: []PortRule{{Protocol: "tcp", Ports: []string{"80"}, Comment: `x" accept`}}},
		"families that don't meet":  {Published: []PortRule{{Protocol: "tcp", Ports: []string{"80"}, From: []string{"192.0.2.1"}, To: []string{"2001:db8::1"}}}},
		"a sender that isn't one":   {Published: []PortRule{{Protocol: "tcp", Ports: []string{"80"}, From: []string{"example.com"}}}},
	} {
		if _, err := bad.Render(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: Render should fail: %v", name, err)
		}
	}
}

// A port published on the loopback address is the server's alone, but
// Docker Engine before 28.0 forwards what another machine sends to
// 127.0.0.1 into the container too. Whatever a forward rewrote that was
// sent to the loopback network is dropped, before the allow list, the
// admin's rules or an opening could let it on, whether or not anything
// is published.
func TestForwardedLoopbackIsDropped(t *testing.T) {
	drops := []string{
		"ct status dnat meta nfproto ipv4 ct original ip daddr 127.0.0.0/8 drop",
		"ct status dnat meta nfproto ipv6 ct original ip6 daddr ::1 drop",
	}
	for name, p := range map[string]FirewallPolicy{
		"nothing published": {Open: []PortRule{{Protocol: "tcp", Ports: []string{"22"}, Comment: "SSH"}}},
		"ports published": {
			AllowFrom: []string{"192.168.1.0/24"},
			Rules:     []CustomRule{{Protocol: "tcp", Ports: []string{"56001"}, From: []string{"192.168.1.0/24"}, Action: "accept", Comment: "LAN"}},
			Published: []PortRule{{Protocol: "tcp", Ports: []string{"8920"}, From: []string{"192.168.1.0/24"}, Comment: "jellyfin-8920-tcp"}},
			Forward:   []ForwardRule{{In: "docker0"}, {In: "podman*"}},
		},
	} {
		out, err := p.Render()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		text := string(out)
		forward := text[strings.Index(text, "chain forward {"):strings.Index(text, "chain output {")]
		lines := strings.Split(forward, "\n")
		at := func(line string) int {
			for i, l := range lines {
				if strings.TrimSpace(l) == line {
					return i
				}
			}
			return -1
		}
		first := at("ct status dnat jump incoming")
		for _, d := range drops {
			i := at(d)
			if i < 0 {
				t.Errorf("%s: the forward chain lacks %q:\n%s", name, d, forward)
				continue
			}
			// The incoming chain accepts the allow list, which would end
			// the forward chain's say too.
			if first < 0 || i > first || i < at("ct state vmap { established : accept, related : accept, invalid : drop }") {
				t.Errorf("%s: %q comes after what could let it on:\n%s", name, d, forward)
			}
		}
		// The server's own connections to the loopback network never pass
		// the forward chain, and the input chain still takes them in.
		if !strings.Contains(text, "chain input {\n\t\ttype filter hook input priority filter; policy drop;\n\t\tiif \"lo\" accept\n") {
			t.Errorf("%s: the input chain no longer takes in the loopback interface:\n%s", name, text)
		}
	}
}
