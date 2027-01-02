package system

import (
	"bytes"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// FirewallTable is the nftables table Racksail renders its firewall into.
const FirewallTable = "racksail"

// FirewallPolicy is Racksail's firewall: default deny for incoming
// traffic, open ports per active module, allow and deny lists, ban sets the
// brute-force watchers fill, blocked address sets such as countries, rate
// limits on new connections, forwarding for VMs and containers, NAT, and an
// outbound address per account.
//
// What decides whether an address may come in at all, the deny and allow
// lists, bans, blocked sets, rate limits and the admin's own rules, is one
// chain, incoming, which both what arrives for the server and what a port
// forward sends on to a machine behind it pass through, so a forward never
// lets in what the server itself would keep out. It matches ports and the
// server's addresses as the connection first arrived, before a forward
// rewrote them.
//
// Connections that are open go on whatever becomes of the rules, but for
// those of addresses on the deny list and banned ones, which are cut off:
// someone who guesses passwords could go on over a connection made before
// the ban. Connections the server opened itself are left alone.
//
// A container engine running beside Racksail, such as Docker Engine,
// forwards what arrives for a port it publishes into the container, so
// that traffic passes the forward chain rather than the input chain, where
// Open lets connections in. Published holds what such a forward sends on
// to who the openings of its port let in, and what any forward sends on
// that was addressed to the loopback network is dropped, so a port
// published there stays the server's.
type FirewallPolicy struct {
	// Open are the ports reachable from outside.
	Open []PortRule `json:"open,omitempty"`
	// AllowFrom may reach every port; DenyFrom is dropped before anything
	// else. Both take addresses and prefixes.
	AllowFrom []string `json:"allowFrom,omitempty"`
	DenyFrom  []string `json:"denyFrom,omitempty"`
	// Bans are sets with timeouts that ban watchers add addresses and
	// networks to.
	Bans []BanSet `json:"bans,omitempty"`
	// BlockSets are sets of prefixes whose traffic is dropped, such as
	// countries; their elements are added separately because they are big.
	BlockSets []string `json:"blockSets,omitempty"`
	// RateLimits drop new connections from one address above a rate.
	RateLimits []RateLimit `json:"rateLimits,omitempty"`
	// Forward allows traffic between interfaces, such as from a VM bridge
	// to the uplink, or within a bridge.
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
	// Isolated are interfaces, such as an isolated bridge's, whose traffic
	// reaches nothing of the server's but what Services open for them.
	Isolated []string `json:"isolated,omitempty"`
	// Published decide who reaches the ports something behind the server
	// is published on through a forward this firewall doesn't render, such
	// as a container's port Docker Engine forwards. A forwarded connection
	// for a port and address one of them lets only some senders reach goes
	// on only when one of them lets its sender in; connections for other
	// ports are left to the incoming chain alone.
	Published []PortRule `json:"published,omitempty"`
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
	// of the server's addresses. Without To, it takes what arrives for any
	// of the server's own addresses, never what only passes through it.
	From []string `json:"from,omitempty"`
	To   []string `json:"to,omitempty"`
	// Address is where the traffic goes, and Port the port there; the same
	// port when zero.
	Address string `json:"address"`
	Port    int    `json:"port,omitempty"`
	Comment string `json:"comment,omitempty"`
}

// CustomRule is an admin's own rule for incoming traffic, forwarded or not.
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

// BanSet is a set of banned addresses and networks that expire.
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

// ForwardRule lets traffic in on one interface go out on another. In may
// end in *, as in br-*, to take every interface whose name starts so, such
// as the bridges a container engine makes.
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
	// Hairpin also rewrites what a machine of the network sends to one of
	// the server's addresses when a forward sends it on to another machine
	// of the same network, so the answer comes back the way it went.
	Hairpin bool `json:"hairpin,omitempty"`
}

// OutboundRule sends an account's traffic from its own addresses: what the
// account sends is marked, the mark selects a routing table, and the source
// of what leaves through the address's interface is rewritten to the
// account's address. Traffic that stays on the server, or leaves through
// another interface, such as a private network's, keeps its source.
type OutboundRule struct {
	// UID marks what the account's own user sends, wherever it runs.
	UID int `json:"uid,omitempty"`
	// Cgroups names a set of control groups, which the account's slice
	// adds itself to as it starts (systemd's NFTSet=), so what runs in it
	// as other users, such as services with users of their own or the
	// helpers of rootless containers, is marked too. CgroupLevel is how
	// deep in the cgroup tree the slice is.
	Cgroups     string `json:"cgroups,omitempty"`
	CgroupLevel int    `json:"cgroupLevel,omitempty"`
	Mark        uint32 `json:"mark"`
	// SNAT4 and SNAT6 are the account's addresses, and Out4 and Out6 the
	// interfaces they are on.
	SNAT4 string `json:"snat4,omitempty"`
	Out4  string `json:"out4,omitempty"`
	SNAT6 string `json:"snat6,omitempty"`
	Out6  string `json:"out6,omitempty"`
}

var (
	nftSetNamePattern = lazyregexp.New(`^[a-z][a-z0-9_]{0,30}$`)
	nftCommentPattern = lazyregexp.New(`^[A-Za-z0-9 ._:/()-]{0,64}$`)
	nftPortPattern    = lazyregexp.New(`^([0-9]{1,5})(-([0-9]{1,5}))?$`)
	nftProtocols      = []string{"tcp", "udp"}
	nftRateUnits      = []string{"second", "minute", "hour"}
	// forwardInPattern is an interface name, or the start of one with *.
	forwardInPattern = lazyregexp.New(`^[A-Za-z0-9_.-]{1,14}\*?$|^[A-Za-z0-9_.-]{15}$`)
)

// incomingChain decides whether what comes from outside may come in.
const incomingChain = "incoming"

// barredChain keeps out the addresses on the deny list and banned ones. It
// has the first say in the incoming chain, and the packets of connections
// that are open pass it too.
const barredChain = "barred"

// openConnections are the packets a client sends over a connection it has
// open.
const openConnections = "ct state established ct direction original"

// publishedChain decides who reaches what a container engine forwards.
const publishedChain = "published"

// What a connection was first sent to when that was the loopback network,
// which only the server itself reaches.
const (
	loopbackOriginal4 = "meta nfproto ipv4 ct original ip daddr 127.0.0.0/8"
	loopbackOriginal6 = "meta nfproto ipv6 ct original ip6 daddr ::1"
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
	// The cluster module keeps the addresses of a cluster's other servers
	// in these, on each server, which let them reach ClusterPorts only.
	writeIntervalSet(&b, "cluster_v4", "ipv4_addr", nil)
	writeIntervalSet(&b, "cluster_v6", "ipv6_addr", nil)
	// And the networks and ports of these, each opening one TCP port to
	// one network, such as a database server's to the server whose sites
	// use it (ClusterTCPSet), and of the ports what runs on the server
	// opens to whom it asks, as the open ports are (ClusterOpenTCPSet and
	// ClusterOpenUDPSet). nft merges no intervals of concatenations.
	for _, set := range ClusterPortSets() {
		for _, typ := range []string{"ipv4_addr", "ipv6_addr"} {
			fmt.Fprintf(&b, "\tset %s_v%s {\n\t\ttype %s . inet_service\n\t\tflags interval\n\t}\n", set, typ[3:4], typ)
		}
	}

	seen := map[string]bool{}
	for _, ban := range p.Bans {
		if !nftSetNamePattern.MatchString(ban.Name) || seen["ban_"+ban.Name] {
			return nil, fmt.Errorf("ban set %q: %w", ban.Name, ErrInvalid)
		}
		if ban.Timeout < time.Second {
			return nil, fmt.Errorf("ban set %s needs a timeout of at least a second: %w", ban.Name, ErrInvalid)
		}
		seen["ban_"+ban.Name] = true
		// Intervals, so a whole network can be banned, such as the /64 an
		// IPv6 address is one of.
		for _, fam := range [][2]string{{"v4", "ipv4_addr"}, {"v6", "ipv6_addr"}} {
			fmt.Fprintf(&b, "\tset ban_%s_%s {\n\t\ttype %s\n\t\tflags interval,timeout\n\t\ttimeout %s\n\t}\n", ban.Name, fam[0], fam[1], Seconds(ban.Timeout.Truncate(time.Second)))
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
	marks := map[uint32]bool{}
	for _, o := range p.Outbound {
		if err := o.validate(); err != nil {
			return nil, err
		}
		if marks[o.Mark] || (o.Cgroups != "" && seen[o.Cgroups]) {
			return nil, fmt.Errorf("outbound rule with mark %d: %w", o.Mark, ErrInvalid)
		}
		marks[o.Mark] = true
		if o.Cgroups != "" {
			seen[o.Cgroups] = true
			// The type systemd's NFTSet= fills; the rule says at which
			// level of the tree a socket's cgroup is looked up.
			fmt.Fprintf(&b, "\tset %s {\n\t\ttype cgroupsv2\n\t}\n", o.Cgroups)
		}
	}

	b.WriteString("\tchain " + barredChain + " {\n")
	// An explicit deny wins over everything; the allow list wins over bans
	// and blocked regions, so an admin can't lock themselves out by
	// mistyping a password.
	b.WriteString("\t\tip saddr @deny_v4 drop\n\t\tip6 saddr @deny_v6 drop\n")
	b.WriteString("\t\tip saddr @allow_v4 accept\n\t\tip6 saddr @allow_v6 accept\n")
	for _, proto := range []string{"tcp", "udp"} {
		if ports := clusterPorts(proto); ports != "" {
			fmt.Fprintf(&b, "\t\tip saddr @cluster_v4 %s dport %s accept\n\t\tip6 saddr @cluster_v6 %s dport %s accept\n", proto, ports, proto, ports)
		}
	}
	fmt.Fprintf(&b, "\t\tip saddr . tcp dport @%s_v4 accept\n\t\tip6 saddr . tcp dport @%s_v6 accept\n", ClusterTCPSet, ClusterTCPSet)
	for _, ban := range p.Bans {
		fmt.Fprintf(&b, "\t\tip saddr @ban_%s_v4 drop\n\t\tip6 saddr @ban_%s_v6 drop\n", ban.Name, ban.Name)
	}
	b.WriteString("\t}\n")

	b.WriteString("\tchain " + incomingChain + " {\n")
	b.WriteString("\t\tjump " + barredChain + "\n")
	for _, name := range p.BlockSets {
		fmt.Fprintf(&b, "\t\tip saddr @block_%s_v4 drop\n\t\tip6 saddr @block_%s_v6 drop\n", name, name)
	}
	for _, rl := range p.RateLimits {
		fmt.Fprintf(&b, "\t\tmeta nfproto ipv4 meta l4proto %s ct original proto-dst %d ct state new add @%s_v4 { ip saddr limit rate over %d/%s burst %d packets } drop\n",
			rl.Protocol, rl.Port, rl.setName(), rl.Rate, rl.Per, rl.burst())
		fmt.Fprintf(&b, "\t\tmeta nfproto ipv6 meta l4proto %s ct original proto-dst %d ct state new add @%s_v6 { ip6 saddr limit rate over %d/%s burst %d packets } drop\n",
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
	b.WriteString("\t}\n")

	if len(p.Published) > 0 {
		lines, err := renderPublished(p.Published)
		if err != nil {
			return nil, err
		}
		b.WriteString("\tchain " + publishedChain + " {\n")
		for _, l := range lines {
			fmt.Fprintf(&b, "\t\t%s\n", l)
		}
		b.WriteString("\t}\n")
	}

	b.WriteString("\tchain input {\n\t\ttype filter hook input priority filter; policy drop;\n")
	b.WriteString("\t\tiif \"lo\" accept\n")
	b.WriteString("\t\t" + openConnections + " jump " + barredChain + "\n")
	b.WriteString("\t\tct state vmap { established : accept, related : accept, invalid : drop }\n")
	b.WriteString("\t\tjump " + incomingChain + "\n")
	// ICMP that the network needs to work, with echo rate-limited.
	b.WriteString("\t\tip protocol icmp icmp type { destination-unreachable, time-exceeded, parameter-problem } accept\n")
	b.WriteString("\t\tip protocol icmp icmp type echo-request limit rate 20/second burst 50 packets accept\n")
	b.WriteString("\t\tmeta l4proto ipv6-icmp icmpv6 type { destination-unreachable, packet-too-big, time-exceeded, parameter-problem, nd-router-solicit, nd-router-advert, nd-neighbor-solicit, nd-neighbor-advert, mld-listener-query, mld2-listener-report } accept\n")
	b.WriteString("\t\tmeta l4proto ipv6-icmp icmpv6 type echo-request limit rate 20/second burst 50 packets accept\n")
	// Replies to the DHCPv6 client.
	b.WriteString("\t\tip6 saddr fe80::/10 udp sport 547 udp dport 546 accept\n")
	for _, s := range p.Services {
		line, err := s.render()
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&b, "\t\t%s\n", line)
	}
	for _, name := range p.Isolated {
		if !ifaceNamePattern.MatchString(name) {
			return nil, fmt.Errorf("isolated interface %q: %w", name, ErrInvalid)
		}
		fmt.Fprintf(&b, "\t\tiifname %q drop\n", name)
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
	// What the cluster opens for what runs on a server of it, once the
	// incoming chain let the sender past its lists, bans and limits, as the
	// open ports above.
	for _, p := range [][2]string{{"tcp", ClusterOpenTCPSet}, {"udp", ClusterOpenUDPSet}} {
		fmt.Fprintf(&b, "\t\tip saddr . %[1]s dport @%[2]s_v4 accept\n\t\tip6 saddr . %[1]s dport @%[2]s_v6 accept\n", p[0], p[1])
	}
	if p.LogDrops {
		b.WriteString("\t\tlimit rate 5/minute burst 10 packets log prefix \"racksail drop: \" level info\n")
	}
	b.WriteString("\t}\n")

	b.WriteString("\tchain forward {\n\t\ttype filter hook forward priority filter; policy drop;\n")
	b.WriteString("\t\tct status dnat " + openConnections + " jump " + barredChain + "\n")
	b.WriteString("\t\tct state vmap { established : accept, related : accept, invalid : drop }\n")
	// A port published on the loopback address is the server's alone, but
	// Docker Engine before 28.0 forwards what another machine sends to
	// 127.0.0.1 on into the container all the same. Nothing the server
	// forwards comes from its own loopback address, so whatever was sent
	// there is dropped before any allow list or opening can let it on.
	b.WriteString("\t\tct status dnat " + loopbackOriginal4 + " drop\n")
	b.WriteString("\t\tct status dnat " + loopbackOriginal6 + " drop\n")
	// What a forward rewrote, Racksail's or a container engine's, was let in
	// on purpose, once the server would let its sender in at all.
	b.WriteString("\t\tct status dnat jump " + incomingChain + "\n")
	if len(p.Published) > 0 {
		b.WriteString("\t\tct status dnat jump " + publishedChain + "\n")
	}
	b.WriteString("\t\tct status dnat accept\n")
	for _, f := range p.Forward {
		if !forwardInPattern.MatchString(f.In) || (f.Out != "" && !ifaceNamePattern.MatchString(f.Out)) {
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
		for _, o := range p.Outbound {
			if o.UID != 0 {
				fmt.Fprintf(&b, "\t\tmeta skuid %d meta mark set 0x%08x\n", o.UID, o.Mark)
			}
			if o.Cgroups != "" {
				fmt.Fprintf(&b, "\t\tsocket cgroupv2 level %d @%s meta mark set 0x%08x\n", o.CgroupLevel, o.Cgroups, o.Mark)
			}
		}
		b.WriteString("\t}\n")
	}
	if len(p.Outbound) > 0 || len(p.Masquerade) > 0 {
		b.WriteString("\tchain postrouting {\n\t\ttype nat hook postrouting priority srcnat; policy accept;\n")
		for _, o := range p.Outbound {
			if o.SNAT4 != "" {
				fmt.Fprintf(&b, "\t\tmeta nfproto ipv4 meta mark 0x%08x oifname %q snat ip to %s\n", o.Mark, o.Out4, netip.MustParseAddr(o.SNAT4))
			}
			if o.SNAT6 != "" {
				fmt.Fprintf(&b, "\t\tmeta nfproto ipv6 meta mark 0x%08x oifname %q snat ip6 to %s\n", o.Mark, o.Out6, netip.MustParseAddr(o.SNAT6))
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
			if m.Hairpin {
				fmt.Fprintf(&b, "\t\tct status dnat %s saddr %s %s daddr %s masquerade\n", family, src.Masked(), family, src.Masked())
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

// validate checks an outbound rule before anything of it is written.
func (o OutboundRule) validate() error {
	switch {
	case o.Mark == 0:
		return fmt.Errorf("outbound rule without a mark: %w", ErrInvalid)
	case o.UID == 0 && o.Cgroups == "":
		return fmt.Errorf("outbound rule with mark %d marks nothing: %w", o.Mark, ErrInvalid)
	case o.UID != 0 && (o.UID < AccountUIDMin || o.UID > AccountUIDMax):
		return fmt.Errorf("outbound rule for uid %d: %w", o.UID, ErrInvalid)
	case o.Cgroups != "" && (!nftSetNamePattern.MatchString(o.Cgroups) || o.CgroupLevel < 1 || o.CgroupLevel > 16):
		return fmt.Errorf("outbound rule's cgroup set %q at level %d: %w", o.Cgroups, o.CgroupLevel, ErrInvalid)
	case o.SNAT4 == "" && o.SNAT6 == "":
		return fmt.Errorf("outbound rule with mark %d needs an address: %w", o.Mark, ErrInvalid)
	}
	if o.SNAT4 != "" {
		a, err := netip.ParseAddr(o.SNAT4)
		if err != nil || !a.Is4() || !ifaceNamePattern.MatchString(o.Out4) {
			return fmt.Errorf("outbound IPv4 address %q on %q: %w", o.SNAT4, o.Out4, ErrInvalid)
		}
	}
	if o.SNAT6 != "" {
		a, err := netip.ParseAddr(o.SNAT6)
		if err != nil || !a.Is6() || a.Is4In6() || a.Zone() != "" || !ifaceNamePattern.MatchString(o.Out6) {
			return fmt.Errorf("outbound IPv6 address %q on %q: %w", o.SNAT6, o.Out6, ErrInvalid)
		}
	}
	return nil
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
	matches, err := addressMatches(r.From, r.To, false)
	if err != nil {
		return nil, err
	}
	lines := make([]string, 0, len(matches))
	for _, m := range matches {
		lines = append(lines, fmt.Sprintf("%s%s dport %s accept%s", m.text, r.Protocol, set, comment))
	}
	return lines, nil
}

// renderPublished renders the published chain: first what each rule lets
// in, then, for the ports and addresses a rule lets only some senders
// reach, a drop of everything else, so a connection one rule lets in isn't
// dropped for another of the same port. Ports and addresses are matched as
// the connection first arrived, before the engine's forward rewrote them.
func renderPublished(rules []PortRule) ([]string, error) {
	var accept, drop []string
	for _, r := range rules {
		if !slices.Contains(nftProtocols, r.Protocol) {
			return nil, fmt.Errorf("protocol %q: %w", r.Protocol, ErrInvalid)
		}
		if len(r.Ports) == 0 {
			return nil, fmt.Errorf("published rule without ports: %w", ErrInvalid)
		}
		ports, err := ParsePorts(r.Ports)
		if err != nil {
			return nil, err
		}
		if !nftCommentPattern.MatchString(r.Comment) {
			return nil, fmt.Errorf("comment %q: %w", r.Comment, ErrInvalid)
		}
		what := "meta l4proto " + r.Protocol + " ct original proto-dst " + ports[0] + " "
		if len(ports) > 1 {
			what = "meta l4proto " + r.Protocol + " ct original proto-dst { " + strings.Join(ports, ", ") + " } "
		}
		comment := ""
		if r.Comment != "" {
			comment = fmt.Sprintf(" comment %q", r.Comment)
		}
		matches, err := addressMatches(r.From, r.To, true)
		if err != nil {
			return nil, err
		}
		for _, m := range matches {
			accept = append(accept, m.text+what+"accept"+comment)
		}
		if len(r.From) == 0 {
			continue
		}
		everyone, err := addressMatches(nil, r.To, true)
		if err != nil {
			return nil, err
		}
		for _, m := range everyone {
			drop = append(drop, m.text+what+"drop"+comment)
		}
	}
	return append(accept, drop...), nil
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
// neither matches everything once. With original, destinations are
// matched as the connection first arrived, before a forward rewrote them.
func addressMatches(from, to []string, original bool) ([]addressMatch, error) {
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
		if original && len(fam.to) > 0 {
			text = "meta nfproto " + fam.name + " "
		}
		if len(fam.from) > 0 {
			text += fmt.Sprintf("%s saddr { %s } ", fam.kw, strings.Join(fam.from, ", "))
		}
		if len(fam.to) > 0 {
			daddr := fam.kw + " daddr"
			if original {
				daddr = "ct original " + daddr
			}
			text += fmt.Sprintf("%s { %s } ", daddr, strings.Join(fam.to, ", "))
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
	matches, err := addressMatches(r.From, r.To, true)
	if err != nil {
		return nil, err
	}
	// Ports are those the connection arrived for, which a forward may have
	// rewritten since.
	what := ""
	switch {
	case len(ports) == 1:
		what = "meta l4proto " + r.Protocol + " ct original proto-dst " + ports[0] + " "
	case len(ports) > 1:
		what = "meta l4proto " + r.Protocol + " ct original proto-dst { " + strings.Join(ports, ", ") + " } "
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
	matches, err := addressMatches(f.From, f.To, false)
	if err != nil {
		return nil, err
	}
	comment := ""
	if f.Comment != "" {
		comment = fmt.Sprintf(" comment %q", f.Comment)
	}
	// Without addresses of its own, a forward takes what arrives for any of
	// the server's addresses, never what VMs and containers send through it
	// to the same port elsewhere.
	local := ""
	if len(f.To) == 0 {
		local = "fib daddr type local "
	}
	var lines []string
	for _, m := range matches {
		if m.family != "" && m.family != family {
			continue
		}
		lines = append(lines, fmt.Sprintf("meta nfproto %s %s%s%s dport %s dnat %s to %s%s", family, m.text, local, f.Protocol, ports[0], kw, target, comment))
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

// ClusterPort is a port a server lets the other servers of its cluster
// reach, from the addresses in its cluster sets.
type ClusterPort struct {
	Protocol string
	Port     uint16
}

// ClusterPorts are what a server lets the other servers of its cluster
// reach: Incus's port, which a virtual machine moving between two of them
// goes through, and DNS, which a primary tells a secondary its zones
// changed through. Nothing else of a server is open to all the others for
// being in the cluster: what runs on it opens its ports to the servers
// that use it alone (ClusterTCPSet), and what they reach besides, they
// reach as anyone does.
func ClusterPorts() []ClusterPort {
	return []ClusterPort{{"tcp", 53}, {"udp", 53}, {"tcp", MigrationPort}}
}

// ClusterTCPSet names the sets of the TCP ports a server of a cluster
// opens to single networks, which the cluster module keeps for what runs
// there: a database server's port to the servers whose sites and apps use
// its databases, and to the networks its users may connect from. Each
// element is a network and a port, such as 10.0.0.12 . 3306
// (ValidPortElement).
const ClusterTCPSet = "cluster_tcp"

// ClusterOpenTCPSet and ClusterOpenUDPSet name the sets of the ports a
// joined server of a cluster opens for what runs there, which the cluster
// module keeps as the network module keeps the open ports of the panel's
// own server: what a resource placed there opens, such as an account's
// app's port, to the networks it names or to everyone, and the ports of
// the modules that run something there, such as DNS for a secondary. Each
// element is a network and a port or a range of ports, such as
// 0.0.0.0/0 . 53 or 192.0.2.0/24 . 8000-8010 (ValidPortElement). Their
// rules come after the incoming chain, as the open ports do, so the deny
// list, bans, blocked networks, rate limits and the admin's own rules
// still apply.
const (
	ClusterOpenTCPSet = "cluster_open_tcp"
	ClusterOpenUDPSet = "cluster_open_udp"
)

// ClusterPortSets are the cluster's sets of networks and ports, by the
// name FirewallSet takes.
func ClusterPortSets() []string {
	return []string{ClusterTCPSet, ClusterOpenTCPSet, ClusterOpenUDPSet}
}

// PortSet reports whether a set, by its full name such as cluster_tcp_v4,
// holds networks and ports rather than addresses.
func PortSet(name string) bool {
	for _, base := range ClusterPortSets() {
		if name == base+"_v4" || name == base+"_v6" {
			return true
		}
	}
	return false
}

// clusterPorts is a protocol's ClusterPorts as a rule matches them; ""
// when it has none.
func clusterPorts(proto string) string {
	var list []string
	for _, p := range ClusterPorts() {
		if p.Protocol == proto {
			list = append(list, strconv.Itoa(int(p.Port)))
		}
	}
	switch len(list) {
	case 0:
		return ""
	case 1:
		return list[0]
	}
	return "{ " + strings.Join(list, ", ") + " }"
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
