package system

import (
	"bytes"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// FirewallTable is the nftables table Racksail renders its firewall into.
const FirewallTable = "racksail"

// FirewallPolicy is Racksail's firewall: default deny for incoming
// traffic, open ports per active module, allow and deny lists, ban sets the
// brute-force watchers fill, blocked address sets such as countries, rate
// limits on new connections, forwarding for VMs and containers, NAT, and an
// outbound address per account.
type FirewallPolicy struct {
	// Open are the ports reachable from outside.
	Open []PortRule `json:"open,omitempty"`
	// AllowFrom may reach every port; DenyFrom is dropped before anything
	// else. Both take addresses and prefixes.
	AllowFrom []string `json:"allowFrom,omitempty"`
	DenyFrom  []string `json:"denyFrom,omitempty"`
	// Bans are sets with timeouts that ban watchers add addresses to.
	Bans []BanSet `json:"bans,omitempty"`
	// BlockSets are sets of prefixes whose traffic is dropped, such as
	// countries; their elements are added separately because they are big.
	BlockSets []string `json:"blockSets,omitempty"`
	// RateLimits drop new connections from one address above a rate.
	RateLimits []RateLimit `json:"rateLimits,omitempty"`
	// Forward allows traffic between interfaces, such as from a VM bridge
	// to the uplink.
	Forward []ForwardRule `json:"forward,omitempty"`
	// Masquerade hides private networks behind the uplink's address.
	Masquerade []MasqueradeRule `json:"masquerade,omitempty"`
	// Outbound gives accounts their own outbound addresses.
	Outbound []OutboundRule `json:"outbound,omitempty"`
	// LogDrops logs dropped incoming packets, rate-limited.
	LogDrops bool `json:"logDrops,omitempty"`
	// Forwards send what arrives for the server on to an address behind
	// it, such as a VM on a NAT bridge.
	Forwards []PortForward `json:"forwards,omitempty"`
	// Rules are the admin's own rules, checked after the rate limits and
	// before the open ports.
	Rules []CustomRule `json:"rules,omitempty"`
	// Services let what is on some interfaces, such as the VMs on a NAT
	// bridge, reach services the server runs for them, such as DHCP and DNS.
	Services []InterfaceRule `json:"services,omitempty"`
}

// PortRule opens ports.
type PortRule struct {
	Protocol string `json:"protocol" enum:"tcp,udp"`
	// Ports are single ports or ranges such as "8000-8100".
	Ports []string `json:"ports"`
	// From limits the rule to these addresses and prefixes.
	From []string `json:"from,omitempty"`
	// To limits the rule to some of the server's addresses, such as a
	// site's dedicated one.
	To      []string `json:"to,omitempty"`
	Comment string   `json:"comment,omitempty"`
}

// PortForward sends traffic for a port of the server on to an address
// behind it.
type PortForward struct {
	Protocol string `json:"protocol" enum:"tcp,udp"`
	// Ports is one port or a range such as "8000-8100".
	Ports string `json:"ports"`
	// From limits the forward to these addresses and prefixes; To to some
	// of the server's addresses.
	From []string `json:"from,omitempty"`
	To   []string `json:"to,omitempty"`
	// Address is where the traffic goes, and Port the port there; the same
	// port when zero.
	Address string `json:"address"`
	Port    int    `json:"port,omitempty"`
	Comment string `json:"comment,omitempty"`
}

// CustomRule is an admin's own rule for incoming traffic.
type CustomRule struct {
	// Protocol is tcp, udp or empty for both; Ports needs a protocol.
	Protocol string   `json:"protocol,omitempty" enum:"tcp,udp"`
	Ports    []string `json:"ports,omitempty"`
	From     []string `json:"from,omitempty"`
	To       []string `json:"to,omitempty"`
	// Action is accept, drop or reject.
	Action  string `json:"action" enum:"accept,drop,reject"`
	Comment string `json:"comment,omitempty"`
}

// InterfaceRule lets what arrives on an interface reach some ports of the
// server.
type InterfaceRule struct {
	Interface string   `json:"interface"`
	Protocol  string   `json:"protocol" enum:"tcp,udp"`
	Ports     []string `json:"ports"`
}

// BanSet is a set of banned addresses that expire.
type BanSet struct {
	Name    string        `json:"name" doc:"Set name, such as ssh or panel"`
	Timeout time.Duration `json:"timeout" doc:"How long a ban lasts unless the element says otherwise"`
}

// RateLimit drops new connections from an address beyond a rate.
type RateLimit struct {
	Protocol string `json:"protocol" enum:"tcp,udp"`
	Port     int    `json:"port"`
	// Rate is connections per Per, which is second, minute or hour.
	Rate  int    `json:"rate"`
	Per   string `json:"per" enum:"second,minute,hour"`
	Burst int    `json:"burst,omitempty"`
}

// ForwardRule lets traffic in on one interface go out on another.
type ForwardRule struct {
	In  string `json:"in"`
	Out string `json:"out,omitempty" doc:"Any interface when empty"`
}

// MasqueradeRule rewrites the source of traffic from a private network
// leaving through an interface.
type MasqueradeRule struct {
	Source string `json:"source"`
	// Out is the interface it leaves through; any, as long as it leaves
	// the source network, when empty.
	Out string `json:"out,omitempty"`
}

// OutboundRule sends an account's traffic from its own addresses: sockets
// of the account's user are marked, the mark selects a routing table, and
// the source is rewritten to the account's address.
type OutboundRule struct {
	UID   int    `json:"uid"`
	Mark  uint32 `json:"mark"`
	SNAT4 string `json:"snat4,omitempty"`
	SNAT6 string `json:"snat6,omitempty"`
}

var (
	nftSetNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,30}$`)
	nftCommentPattern = regexp.MustCompile(`^[A-Za-z0-9 ._:/()-]{0,64}$`)
	nftPortPattern    = regexp.MustCompile(`^([0-9]{1,5})(-([0-9]{1,5}))?$`)
	nftProtocols      = []string{"tcp", "udp"}
	nftRateUnits      = []string{"second", "minute", "hour"}
)

// Render returns the ruleset in nft syntax. Applying it replaces every
// table whose name starts with racksail.
func (p FirewallPolicy) Render() ([]byte, error) {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s\n", GeneratedHeader)
	fmt.Fprintf(&b, "table inet %s {\n", FirewallTable)

	allow4, allow6, err := splitAddresses(p.AllowFrom)
	if err != nil {
		return nil, fmt.Errorf("allow list: %w", err)
	}
	deny4, deny6, err := splitAddresses(p.DenyFrom)
	if err != nil {
		return nil, fmt.Errorf("deny list: %w", err)
	}
	writeIntervalSet(&b, "allow_v4", "ipv4_addr", allow4)
	writeIntervalSet(&b, "allow_v6", "ipv6_addr", allow6)
	writeIntervalSet(&b, "deny_v4", "ipv4_addr", deny4)
	writeIntervalSet(&b, "deny_v6", "ipv6_addr", deny6)

	seen := map[string]bool{}
	for _, ban := range p.Bans {
		if !nftSetNamePattern.MatchString(ban.Name) || seen["ban_"+ban.Name] {
			return nil, fmt.Errorf("ban set %q: %w", ban.Name, ErrInvalid)
		}
		if ban.Timeout < time.Second {
			return nil, fmt.Errorf("ban set %s needs a timeout of at least a second: %w", ban.Name, ErrInvalid)
		}
		seen["ban_"+ban.Name] = true
		for _, fam := range [][2]string{{"v4", "ipv4_addr"}, {"v6", "ipv6_addr"}} {
			fmt.Fprintf(&b, "\tset ban_%s_%s {\n\t\ttype %s\n\t\tflags timeout\n\t\ttimeout %s\n\t}\n", ban.Name, fam[0], fam[1], Seconds(ban.Timeout.Truncate(time.Second)))
		}
	}
	for _, name := range p.BlockSets {
		if !nftSetNamePattern.MatchString(name) || seen["block_"+name] {
			return nil, fmt.Errorf("block set %q: %w", name, ErrInvalid)
		}
		seen["block_"+name] = true
		writeIntervalSet(&b, "block_"+name+"_v4", "ipv4_addr", nil)
		writeIntervalSet(&b, "block_"+name+"_v6", "ipv6_addr", nil)
	}
	for _, rl := range p.RateLimits {
		if err := rl.validate(); err != nil {
			return nil, err
		}
		for _, fam := range [][2]string{{"v4", "ipv4_addr"}, {"v6", "ipv6_addr"}} {
			fmt.Fprintf(&b, "\tset %s_%s {\n\t\ttype %s\n\t\tsize 65535\n\t\tflags dynamic,timeout\n\t\ttimeout 1h\n\t}\n", rl.setName(), fam[0], fam[1])
		}
	}

	b.WriteString("\tchain input {\n\t\ttype filter hook input priority filter; policy drop;\n")
	b.WriteString("\t\tiif \"lo\" accept\n")
	b.WriteString("\t\tct state vmap { established : accept, related : accept, invalid : drop }\n")
	// An explicit deny wins over everything; the allow list wins over bans
	// and blocked regions, so an admin can't lock themselves out by
	// mistyping a password.
	b.WriteString("\t\tip saddr @deny_v4 drop\n\t\tip6 saddr @deny_v6 drop\n")
	b.WriteString("\t\tip saddr @allow_v4 accept\n\t\tip6 saddr @allow_v6 accept\n")
	for _, ban := range p.Bans {
		fmt.Fprintf(&b, "\t\tip saddr @ban_%s_v4 drop\n\t\tip6 saddr @ban_%s_v6 drop\n", ban.Name, ban.Name)
	}
	for _, name := range p.BlockSets {
		fmt.Fprintf(&b, "\t\tip saddr @block_%s_v4 drop\n\t\tip6 saddr @block_%s_v6 drop\n", name, name)
	}
	// ICMP that the network needs to work, with echo rate-limited.
	b.WriteString("\t\tip protocol icmp icmp type { destination-unreachable, time-exceeded, parameter-problem } accept\n")
	b.WriteString("\t\tip protocol icmp icmp type echo-request limit rate 20/second burst 50 packets accept\n")
	b.WriteString("\t\tmeta l4proto ipv6-icmp icmpv6 type { destination-unreachable, packet-too-big, time-exceeded, parameter-problem, nd-router-solicit, nd-router-advert, nd-neighbor-solicit, nd-neighbor-advert, mld-listener-query, mld2-listener-report } accept\n")
	b.WriteString("\t\tmeta l4proto ipv6-icmp icmpv6 type echo-request limit rate 20/second burst 50 packets accept\n")
	// Replies to the DHCPv6 client.
	b.WriteString("\t\tip6 saddr fe80::/10 udp sport 547 udp dport 546 accept\n")
	for _, rl := range p.RateLimits {
		fmt.Fprintf(&b, "\t\tmeta nfproto ipv4 %s dport %d ct state new add @%s_v4 { ip saddr limit rate over %d/%s burst %d packets } drop\n",
			rl.Protocol, rl.Port, rl.setName(), rl.Rate, rl.Per, rl.burst())
		fmt.Fprintf(&b, "\t\tmeta nfproto ipv6 %s dport %d ct state new add @%s_v6 { ip6 saddr limit rate over %d/%s burst %d packets } drop\n",
			rl.Protocol, rl.Port, rl.setName(), rl.Rate, rl.Per, rl.burst())
	}
	for _, rule := range p.Rules {
		lines, err := rule.render()
		if err != nil {
			return nil, err
		}
		for _, l := range lines {
			fmt.Fprintf(&b, "\t\t%s\n", l)
		}
	}
	for _, s := range p.Services {
		line, err := s.render()
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&b, "\t\t%s\n", line)
	}
	for _, rule := range p.Open {
		lines, err := rule.render()
		if err != nil {
			return nil, err
		}
		for _, l := range lines {
			fmt.Fprintf(&b, "\t\t%s\n", l)
		}
	}
	if p.LogDrops {
		b.WriteString("\t\tlimit rate 5/minute burst 10 packets log prefix \"racksail drop: \" level info\n")
	}
	b.WriteString("\t}\n")

	b.WriteString("\tchain forward {\n\t\ttype filter hook forward priority filter; policy drop;\n")
	b.WriteString("\t\tct state vmap { established : accept, related : accept, invalid : drop }\n")
	if len(p.Forwards) > 0 {
		// What a forward rewrote was let in on purpose.
		b.WriteString("\t\tct status dnat accept\n")
	}
	for _, f := range p.Forward {
		if !ifaceNamePattern.MatchString(f.In) || (f.Out != "" && !ifaceNamePattern.MatchString(f.Out)) {
			return nil, fmt.Errorf("forward rule %s to %s: %w", f.In, f.Out, ErrInvalid)
		}
		if f.Out == "" {
			fmt.Fprintf(&b, "\t\tiifname %q accept\n", f.In)
		} else {
			fmt.Fprintf(&b, "\t\tiifname %q oifname %q accept\n", f.In, f.Out)
		}
	}
	b.WriteString("\t}\n")

	b.WriteString("\tchain output {\n\t\ttype filter hook output priority filter; policy accept;\n\t}\n")

	if len(p.Outbound) > 0 {
		// A route chain, so the mark is set before routing decides where
		// the packet goes.
		b.WriteString("\tchain mark_accounts {\n\t\ttype route hook output priority mangle; policy accept;\n")
		marks := map[uint32]bool{}
		for _, o := range p.Outbound {
			if o.UID < AccountUIDMin || o.UID > AccountUIDMax || o.Mark == 0 || marks[o.Mark] {
				return nil, fmt.Errorf("outbound rule for uid %d with mark %d: %w", o.UID, o.Mark, ErrInvalid)
			}
			marks[o.Mark] = true
			fmt.Fprintf(&b, "\t\tmeta skuid %d meta mark set 0x%08x\n", o.UID, o.Mark)
		}
		b.WriteString("\t}\n")
	}
	if len(p.Outbound) > 0 || len(p.Masquerade) > 0 {
		b.WriteString("\tchain postrouting {\n\t\ttype nat hook postrouting priority srcnat; policy accept;\n")
		for _, o := range p.Outbound {
			if o.SNAT4 == "" && o.SNAT6 == "" {
				return nil, fmt.Errorf("outbound rule for uid %d needs an address: %w", o.UID, ErrInvalid)
			}
			if o.SNAT4 != "" {
				a, err := netip.ParseAddr(o.SNAT4)
				if err != nil || !a.Is4() {
					return nil, fmt.Errorf("outbound IPv4 address %q: %w", o.SNAT4, ErrInvalid)
				}
				fmt.Fprintf(&b, "\t\tmeta nfproto ipv4 meta mark 0x%08x snat ip to %s\n", o.Mark, a)
			}
			if o.SNAT6 != "" {
				a, err := netip.ParseAddr(o.SNAT6)
				if err != nil || !a.Is6() || a.Is4In6() {
					return nil, fmt.Errorf("outbound IPv6 address %q: %w", o.SNAT6, ErrInvalid)
				}
				fmt.Fprintf(&b, "\t\tmeta nfproto ipv6 meta mark 0x%08x snat ip6 to %s\n", o.Mark, a)
			}
		}
		for _, m := range p.Masquerade {
			src, err := netip.ParsePrefix(m.Source)
			if err != nil || (m.Out != "" && !ifaceNamePattern.MatchString(m.Out)) {
				return nil, fmt.Errorf("masquerade %s through %s: %w", m.Source, m.Out, ErrInvalid)
			}
			family := "ip"
			if src.Addr().Is6() {
				family = "ip6"
			}
			if m.Out == "" {
				// Whichever way it leaves the network, as long as it does.
				fmt.Fprintf(&b, "\t\t%s saddr %s %s daddr != %s masquerade\n", family, src.Masked(), family, src.Masked())
				continue
			}
			fmt.Fprintf(&b, "\t\t%s saddr %s oifname %q masquerade\n", family, src.Masked(), m.Out)
		}
		b.WriteString("\t}\n")
	}
	if len(p.Forwards) > 0 {
		b.WriteString("\tchain prerouting {\n\t\ttype nat hook prerouting priority dstnat; policy accept;\n")
		for _, f := range p.Forwards {
			lines, err := f.render()
			if err != nil {
				return nil, err
			}
			for _, l := range lines {
				fmt.Fprintf(&b, "\t\t%s\n", l)
			}
		}
		b.WriteString("\t}\n")
	}
	b.WriteString("}\n")
	if _, err := CheckRuleset(b.Bytes()); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func (rl RateLimit) validate() error {
	if !slices.Contains(nftProtocols, rl.Protocol) || rl.Port < 1 || rl.Port > 65535 {
		return fmt.Errorf("rate limit on %s port %d: %w", rl.Protocol, rl.Port, ErrInvalid)
	}
	if rl.Rate < 1 || !slices.Contains(nftRateUnits, rl.Per) || rl.Burst < 0 {
		return fmt.Errorf("rate limit %d/%s: %w", rl.Rate, rl.Per, ErrInvalid)
	}
	return nil
}

func (rl RateLimit) setName() string { return "rate_" + rl.Protocol + "_" + strconv.Itoa(rl.Port) }

func (rl RateLimit) burst() int {
	if rl.Burst > 0 {
		return rl.Burst
	}
	return rl.Rate
}

// ParsePorts checks port specifications such as "22" and "8000-8100".
func ParsePorts(ports []string) ([]string, error) {
	out := make([]string, 0, len(ports))
	for _, p := range ports {
		m := nftPortPattern.FindStringSubmatch(p)
		if m == nil {
			return nil, fmt.Errorf("port %q: %w", p, ErrInvalid)
		}
		lo, _ := strconv.Atoi(m[1])
		if lo < 1 || lo > 65535 {
			return nil, fmt.Errorf("port %q: %w", p, ErrInvalid)
		}
		if m[3] != "" {
			hi, _ := strconv.Atoi(m[3])
			if hi <= lo || hi > 65535 {
				return nil, fmt.Errorf("port range %q: %w", p, ErrInvalid)
			}
		}
		out = append(out, p)
	}
	return out, nil
}

func (r PortRule) render() ([]string, error) {
	if !slices.Contains(nftProtocols, r.Protocol) {
		return nil, fmt.Errorf("protocol %q: %w", r.Protocol, ErrInvalid)
	}
	if len(r.Ports) == 0 {
		return nil, fmt.Errorf("open rule without ports: %w", ErrInvalid)
	}
	ports, err := ParsePorts(r.Ports)
	if err != nil {
		return nil, err
	}
	if !nftCommentPattern.MatchString(r.Comment) {
		return nil, fmt.Errorf("comment %q: %w", r.Comment, ErrInvalid)
	}
	set := ports[0]
	if len(ports) > 1 {
		set = "{ " + strings.Join(ports, ", ") + " }"
	}
	comment := ""
	if r.Comment != "" {
		comment = fmt.Sprintf(" comment %q", r.Comment)
	}
	matches, err := addressMatches(r.From, r.To)
	if err != nil {
		return nil, err
	}
	lines := make([]string, 0, len(matches))
	for _, m := range matches {
		lines = append(lines, fmt.Sprintf("%s%s dport %s accept%s", m.text, r.Protocol, set, comment))
	}
	return lines, nil
}

// addressMatch is what one rule matches of the addresses it names, in one
// family: "ip saddr { ... } ip daddr { ... } ", or nothing for every
// address.
type addressMatch struct {
	family string
	text   string
}

// addressMatches turns the sources and destinations of a rule into one
// match per family they name; a family the rule names on one side only
// matches every address of that family on the other. A rule naming
// neither matches everything once.
func addressMatches(from, to []string) ([]addressMatch, error) {
	f4, f6, err := splitAddresses(from)
	if err != nil {
		return nil, err
	}
	t4, t6, err := splitAddresses(to)
	if err != nil {
		return nil, err
	}
	if len(from) == 0 && len(to) == 0 {
		return []addressMatch{{}}, nil
	}
	var out []addressMatch
	for _, fam := range []struct {
		name, kw string
		from, to []string
	}{{"ipv4", "ip", f4, t4}, {"ipv6", "ip6", f6, t6}} {
		if (len(from) > 0 && len(fam.from) == 0) || (len(to) > 0 && len(fam.to) == 0) {
			continue
		}
		text := ""
		if len(fam.from) > 0 {
			text += fmt.Sprintf("%s saddr { %s } ", fam.kw, strings.Join(fam.from, ", "))
		}
		if len(fam.to) > 0 {
			text += fmt.Sprintf("%s daddr { %s } ", fam.kw, strings.Join(fam.to, ", "))
		}
		out = append(out, addressMatch{family: fam.name, text: text})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("the sources %v and destinations %v have no family in common: %w", from, to, ErrInvalid)
	}
	return out, nil
}

func (r CustomRule) render() ([]string, error) {
	if r.Protocol != "" && !slices.Contains(nftProtocols, r.Protocol) {
		return nil, fmt.Errorf("protocol %q: %w", r.Protocol, ErrInvalid)
	}
	if len(r.Ports) > 0 && r.Protocol == "" {
		return nil, fmt.Errorf("a rule with ports needs a protocol: %w", ErrInvalid)
	}
	if !slices.Contains([]string{"accept", "drop", "reject"}, r.Action) {
		return nil, fmt.Errorf("rule action %q: %w", r.Action, ErrInvalid)
	}
	if !nftCommentPattern.MatchString(r.Comment) {
		return nil, fmt.Errorf("comment %q: %w", r.Comment, ErrInvalid)
	}
	ports, err := ParsePorts(r.Ports)
	if err != nil {
		return nil, err
	}
	matches, err := addressMatches(r.From, r.To)
	if err != nil {
		return nil, err
	}
	what := ""
	switch {
	case len(ports) == 1:
		what = r.Protocol + " dport " + ports[0] + " "
	case len(ports) > 1:
		what = r.Protocol + " dport { " + strings.Join(ports, ", ") + " } "
	case r.Protocol != "":
		what = "meta l4proto " + r.Protocol + " "
	}
	comment := ""
	if r.Comment != "" {
		comment = fmt.Sprintf(" comment %q", r.Comment)
	}
	lines := make([]string, 0, len(matches))
	for _, m := range matches {
		lines = append(lines, m.text+what+r.Action+comment)
	}
	return lines, nil
}

func (s InterfaceRule) render() (string, error) {
	if !ifaceNamePattern.MatchString(s.Interface) || !slices.Contains(nftProtocols, s.Protocol) || len(s.Ports) == 0 {
		return "", fmt.Errorf("service rule %s %s %v: %w", s.Interface, s.Protocol, s.Ports, ErrInvalid)
	}
	ports, err := ParsePorts(s.Ports)
	if err != nil {
		return "", err
	}
	set := ports[0]
	if len(ports) > 1 {
		set = "{ " + strings.Join(ports, ", ") + " }"
	}
	return fmt.Sprintf("iifname %q %s dport %s accept", s.Interface, s.Protocol, set), nil
}

func (f PortForward) render() ([]string, error) {
	if !slices.Contains(nftProtocols, f.Protocol) {
		return nil, fmt.Errorf("protocol %q: %w", f.Protocol, ErrInvalid)
	}
	ports, err := ParsePorts([]string{f.Ports})
	if err != nil {
		return nil, err
	}
	addr, err := netip.ParseAddr(f.Address)
	if err != nil || addr.Zone() != "" {
		return nil, fmt.Errorf("forward to %q: %w", f.Address, ErrInvalid)
	}
	addr = addr.Unmap()
	if f.Port < 0 || f.Port > 65535 || (f.Port != 0 && strings.Contains(ports[0], "-")) {
		return nil, fmt.Errorf("forward of %s to port %d: %w", ports[0], f.Port, ErrInvalid)
	}
	if !nftCommentPattern.MatchString(f.Comment) {
		return nil, fmt.Errorf("comment %q: %w", f.Comment, ErrInvalid)
	}
	family, kw, target := "ipv4", "ip", addr.String()
	if addr.Is6() {
		family, kw, target = "ipv6", "ip6", "["+addr.String()+"]"
	}
	if f.Port != 0 {
		target += ":" + strconv.Itoa(f.Port)
	} else if addr.Is6() {
		target = addr.String()
	}
	matches, err := addressMatches(f.From, f.To)
	if err != nil {
		return nil, err
	}
	comment := ""
	if f.Comment != "" {
		comment = fmt.Sprintf(" comment %q", f.Comment)
	}
	var lines []string
	for _, m := range matches {
		if m.family != "" && m.family != family {
			continue
		}
		lines = append(lines, fmt.Sprintf("meta nfproto %s %s%s dport %s dnat %s to %s%s", family, m.text, f.Protocol, ports[0], kw, target, comment))
	}
	if len(lines) == 0 {
		return nil, fmt.Errorf("the forward to %s matches no address of its family: %w", f.Address, ErrInvalid)
	}
	return lines, nil
}

// splitAddresses parses addresses and prefixes into IPv4 and IPv6 lists of
// normalized prefixes and addresses.
func splitAddresses(list []string) (v4, v6 []string, err error) {
	for _, s := range list {
		var p netip.Prefix
		if addr, aerr := netip.ParseAddr(s); aerr == nil {
			p = netip.PrefixFrom(addr.Unmap(), addr.Unmap().BitLen())
		} else if p, err = netip.ParsePrefix(s); err != nil {
			return nil, nil, fmt.Errorf("%q isn't an address or prefix: %w", s, ErrInvalid)
		}
		p = p.Masked()
		text := p.String()
		if p.IsSingleIP() {
			text = p.Addr().String()
		}
		if p.Addr().Is4() {
			v4 = append(v4, text)
		} else {
			v6 = append(v6, text)
		}
	}
	return v4, v6, nil
}

func writeIntervalSet(b *bytes.Buffer, name, typ string, elems []string) {
	fmt.Fprintf(b, "\tset %s {\n\t\ttype %s\n\t\tflags interval\n\t\tauto-merge\n", name, typ)
	if len(elems) > 0 {
		fmt.Fprintf(b, "\t\telements = { %s }\n", strings.Join(elems, ", "))
	}
	b.WriteString("\t}\n")
}

// FirewallSet returns the reference of one of the policy's sets, such as
// the IPv4 half of the ssh ban set.
func FirewallSet(name string, v6 bool) SetRef {
	suffix := "_v4"
	family := "inet"
	if v6 {
		suffix = "_v6"
	}
	return SetRef{Family: family, Table: FirewallTable, Set: name + suffix}
}

// BanSetRef returns the set an address is banned in.
func BanSetRef(ban string, addr netip.Addr) SetRef {
	return FirewallSet("ban_"+ban, addr.Is6() && !addr.Is4In6())
}
