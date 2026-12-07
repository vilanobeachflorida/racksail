package network

import (
	"cmp"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Jails are the brute-force watchers and their ban sets.
const (
	JailSSH       = "ssh"
	JailSFTP      = "sftp"
	JailPanel     = "panel"
	JailMail      = "mail"
	JailWordPress = "wordpress"
	JailSMB       = "smb"
	JailWebDAV    = "webdav"
	// JailManual holds the bans people make by hand.
	JailManual = "manual"
)

// jailDefaults are the watchers' settings when the firewall doesn't say.
var jailDefaults = map[string]Jail{
	JailSSH:       {Name: JailSSH, MaxRetry: 5, FindTime: 600, BanTime: 3600},
	JailSFTP:      {Name: JailSFTP, MaxRetry: 5, FindTime: 600, BanTime: 3600},
	JailPanel:     {Name: JailPanel, MaxRetry: 10, FindTime: 900, BanTime: 1800},
	JailMail:      {Name: JailMail, MaxRetry: 8, FindTime: 900, BanTime: 3600},
	JailWordPress: {Name: JailWordPress, MaxRetry: 10, FindTime: 600, BanTime: 3600},
	// File sharing clients try a saved password again on their own, often
	// several requests at once, so they take more failures to ban; each
	// share user is locked out after fewer, and these slow down trying a
	// password across many of them.
	JailSMB:    {Name: JailSMB, MaxRetry: 20, FindTime: 600, BanTime: 1800},
	JailWebDAV: {Name: JailWebDAV, MaxRetry: 20, FindTime: 600, BanTime: 3600},
}

// watchedJails are the jails a watcher fills, in the order screens show
// them.
var watchedJails = []string{JailSSH, JailSFTP, JailPanel, JailMail, JailWordPress, JailSMB, JailWebDAV}

// manualBanTime is how long a ban by hand lasts unless it says.
const manualBanTime = 24 * time.Hour

// maxBanTime caps an escalated ban.
const maxBanTime = 7 * 24 * time.Hour

// jail returns a watcher's settings, with the defaults for what the
// firewall leaves out.
func (s FirewallSpec) jail(name string) Jail {
	j := jailDefaults[name]
	for _, set := range s.Bans.Jails {
		if set.Name != name {
			continue
		}
		j.Disabled = set.Disabled
		if set.MaxRetry > 0 {
			j.MaxRetry = set.MaxRetry
		}
		if set.FindTime > 0 {
			j.FindTime = set.FindTime
		}
		if set.BanTime > 0 {
			j.BanTime = set.BanTime
		}
	}
	return j
}

// jails returns every watcher's settings as it runs, in the order screens
// show them; turning bans off turns every watcher off.
func (s FirewallSpec) jails() []Jail {
	out := make([]Jail, 0, len(watchedJails))
	for _, name := range watchedJails {
		j := s.jail(name)
		j.Disabled = j.Disabled || s.Bans.Disabled
		out = append(out, j)
	}
	return out
}

// escalates reports whether repeat offenders get longer bans.
func (s FirewallSpec) escalates() bool { return s.Bans.Escalate == nil || *s.Bans.Escalate }

// sshPort is the port SSH is reached on.
func (s FirewallSpec) sshPort() int {
	if s.SSH.Port > 0 {
		return s.SSH.Port
	}
	return defaultSSHPort
}

// sshPorts are all the ports SSH is reached on, the main one first.
func (s FirewallSpec) sshPorts() []int {
	out := []int{s.sshPort()}
	for _, p := range s.SSH.Ports {
		if p > 0 && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// moduleState is what the firewall needs to know of a module.
type moduleState struct {
	ID     string
	Name   string
	Active bool
	Ports  []modules.Port
}

// firewallInputs is what the firewall is planned from besides the
// module's own resources.
type firewallInputs struct {
	// PanelPort is where the panel listens, and PanelFrom who may reach it.
	PanelPort int
	PanelFrom []string
	// Modules are every module with its state, for the ports of those that
	// are active.
	Modules []moduleState
	// Accounts are the accounts' Linux users, for outbound addresses.
	Accounts map[store.ID]accountUser
}

// panelPort reads the port from where the panel listens.
func panelPort(listen string) int {
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		return 8443
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return 8443
	}
	return n
}

var unsafeComment = lazyregexp.New(`[^A-Za-z0-9 ._:/()-]+`)

// comment makes text fit a firewall rule's comment.
func comment(text string) string {
	text = strings.Join(strings.Fields(unsafeComment.ReplaceAllString(text, " ")), " ")
	if len(text) > 64 {
		text = strings.TrimSpace(text[:64])
	}
	return text
}

// firewallPolicy renders the firewall: SSH and the panel, the ports of
// active modules, what resources asked for, the allow and deny lists, ban
// sets, blocked countries, rate limits, the admin's own rules and
// forwards, the NAT and forwarding of bridges, and accounts' outbound
// addresses. It also lists what is open and why, for the screens.
func (c *netConfig) firewallPolicy(in firewallInputs) (system.FirewallPolicy, []OpenPort) {
	var p system.FirewallPolicy
	var open []OpenPort
	spec := FirewallSpec{}
	if c.firewall != nil {
		spec = c.firewall.Spec
	}
	add := func(rule system.PortRule, op OpenPort) {
		p.Open = append(p.Open, rule)
		op.Protocol, op.Ports, op.From, op.To = rule.Protocol, strings.Join(rule.Ports, ", "), rule.From, rule.To
		open = append(open, op)
	}

	var ssh []string
	for _, port := range spec.sshPorts() {
		ssh = append(ssh, strconv.Itoa(port))
	}
	add(system.PortRule{Protocol: "tcp", Ports: ssh, From: networks(spec.SSH.From), Comment: "SSH"},
		OpenPort{Source: "core", Description: "SSH"})
	if in.PanelPort > 0 {
		add(system.PortRule{Protocol: "tcp", Ports: []string{strconv.Itoa(in.PanelPort)}, From: networks(in.PanelFrom), Comment: "Panel"},
			OpenPort{Source: "core", Description: "The panel"})
	}

	mods := slices.Clone(in.Modules)
	slices.SortFunc(mods, func(a, b moduleState) int { return cmp.Compare(a.ID, b.ID) })
	for _, m := range mods {
		if !m.Active {
			continue
		}
		for _, port := range m.Ports {
			add(system.PortRule{Protocol: port.Protocol, Ports: []string{strconv.Itoa(port.Port)}, Comment: comment(m.Name + " " + port.Description)},
				OpenPort{Source: "module", Module: m.ID, Description: port.Description})
		}
	}

	var owned []ownedPort
	for _, o := range c.openings {
		if c.owners[o.Spec.Owner].Server != "" {
			// It runs on another server of the cluster, whose firewall the
			// cluster opens for it (capabilities.AllFirewallOpenings). What
			// it routes would arrive on that server's interfaces, so this
			// firewall leaves it out too, and the opening says its routes
			// aren't applied (routesElsewhere).
			continue
		}
		// What an account's resource opens to every address is open on the
		// addresses the account is reached at, never on another's.
		reached := c.reachedAt(o.Spec.Owner)
		for _, op := range o.Spec.Openings {
			ports := portSpec(op.Port, op.ToPort)
			from := prefixes(op.From)
			var to []string
			for _, a := range op.To {
				to = append(to, c.privateAddress(a).String())
			}
			if len(to) == 0 && op.Forward == nil {
				for _, a := range reached {
					to = append(to, a.String())
				}
			}
			var target netip.Addr
			if op.Forward != nil {
				target = op.Forward.Address
			}
			if !familiesMeet(from, to, target) {
				// It lets nobody in, and rendering it would fail the whole
				// firewall.
				continue
			}
			if op.Forward != nil {
				fw := system.PortForward{
					Protocol: op.Protocol, Ports: ports, From: from, To: to, Address: op.Forward.Address.Unmap().String(),
					Port: int(op.Forward.Port), Comment: comment(op.Name),
				}
				p.Forwards = append(p.Forwards, fw)
				open = append(open, OpenPort{
					Protocol: op.Protocol, Ports: ports, From: from, To: to, Source: "forward", Owner: o.Spec.Owner,
					Description: op.Description,
				})
				continue
			}
			rule := system.PortRule{Protocol: op.Protocol, Ports: []string{ports}, From: from, To: to, Comment: comment(op.Name)}
			add(rule, OpenPort{Source: "owner", Owner: o.Spec.Owner, Description: op.Description})
			owned = append(owned, ownedPort{rule: rule, lo: int(op.Port), hi: int(max(op.Port, op.ToPort))})
		}
		// What an owner routes, such as a VPN's peers, goes through the
		// server as a NAT bridge's traffic does.
		for _, r := range o.Spec.Routes {
			p.Forward = append(p.Forward, system.ForwardRule{In: r.Interface})
			for _, n := range r.Networks {
				p.Masquerade = append(p.Masquerade, system.MasqueradeRule{Source: n.Masked().String()})
			}
		}
	}
	p.Published = published(owned)

	p.AllowFrom = networks(spec.Allow)
	p.DenyFrom = networks(spec.Deny)
	for _, name := range watchedJails {
		j := spec.jail(name)
		p.Bans = append(p.Bans, system.BanSet{Name: name, Timeout: time.Duration(j.BanTime) * time.Second})
	}
	p.Bans = append(p.Bans, system.BanSet{Name: JailManual, Timeout: manualBanTime})
	if len(spec.Countries) > 0 {
		p.BlockSets = []string{countrySet}
	}
	for _, rl := range spec.RateLimits {
		p.RateLimits = append(p.RateLimits, system.RateLimit{Protocol: rl.Protocol, Port: rl.Port, Rate: rl.Rate, Per: rl.Per, Burst: rl.Burst})
	}
	for _, r := range spec.Rules {
		p.Rules = append(p.Rules, system.CustomRule{
			Protocol: r.Protocol, Ports: r.Ports, From: networks(r.From), To: networks(r.To), Action: r.Action, Comment: comment(r.Name),
		})
		if r.Action == "accept" {
			ports := strings.Join(r.Ports, ", ")
			if ports == "" {
				ports = "*"
			}
			protocol := r.Protocol
			if protocol == "" {
				protocol = "tcp, udp"
			}
			open = append(open, OpenPort{Protocol: protocol, Ports: ports, From: networks(r.From), To: networks(r.To), Source: "rule", Description: r.Name})
		}
	}
	for _, f := range spec.Forwards {
		p.Forwards = append(p.Forwards, system.PortForward{
			Protocol: f.Protocol, Ports: f.Ports, From: networks(f.From), To: networks(f.To), Address: f.Address, Port: f.Port, Comment: comment(f.Name),
		})
		open = append(open, OpenPort{Protocol: f.Protocol, Ports: f.Ports, From: networks(f.From), To: networks(f.To), Source: "forward", Description: f.Name})
	}

	for _, b := range c.bridges {
		name := b.Spec.Name
		// What attaches to a bridge reaches what else does, also once the
		// kernel passes bridged traffic through the firewall, as it does
		// when br_netfilter is loaded.
		p.Forward = append(p.Forward, system.ForwardRule{In: name, Out: name})
		if b.Spec.Mode == capabilities.BridgeLAN {
			continue
		}
		hasV4 := false
		for _, sub := range b.Spec.Subnets {
			pre, err := netip.ParsePrefix(sub)
			if err != nil {
				continue
			}
			hasV4 = hasV4 || pre.Addr().Is4()
			if b.Spec.Mode == capabilities.BridgeNAT {
				p.Masquerade = append(p.Masquerade, system.MasqueradeRule{Source: pre.Masked().String(), Hairpin: true})
			}
		}
		if b.Spec.Mode == capabilities.BridgeNAT {
			p.Forward = append(p.Forward, system.ForwardRule{In: name})
		}
		if hasV4 {
			p.Services = append(p.Services, system.InterfaceRule{Interface: name, Protocol: "udp", Ports: []string{"67"}})
		}
		if b.Spec.Mode == capabilities.BridgeIsolated {
			p.Isolated = append(p.Isolated, name)
		}
	}
	// Container engines and hypervisors that run beside Racksail filter
	// their own bridges' traffic in tables of their own, which a packet
	// has to pass too; this firewall only lets it out.
	for _, name := range engineBridges {
		p.Forward = append(p.Forward, system.ForwardRule{In: name})
	}

	p.Outbound = c.outbound(in.Accounts)
	p.LogDrops = spec.LogDrops
	return p, open
}

// familiesMeet reports whether an opening can let anyone in: whether some
// of the networks it lets in, the addresses it opens on and, for a
// forward, the address it forwards to are of one family. A side that
// names nothing takes every family. An opening of IPv6 networks alone on
// an account reached only at IPv4 addresses, say, lets nobody in.
func familiesMeet(from, to []string, target netip.Addr) bool {
	families := func(list []string) (v4, v6 bool) {
		if len(list) == 0 {
			return true, true
		}
		for _, s := range list {
			if p, ok := parseAddrOrPrefix(s); ok {
				v4, v6 = v4 || p.Addr().Is4(), v6 || p.Addr().Is6()
			}
		}
		return v4, v6
	}
	from4, from6 := families(from)
	to4, to6 := families(to)
	if target.IsValid() {
		target = target.Unmap()
		to4, to6 = to4 && target.Is4(), to6 && target.Is6()
	}
	return (from4 && to4) || (from6 && to6)
}

// ownedPort is an owner's opening as the firewall lets it in, with the
// ports it opens.
type ownedPort struct {
	rule   system.PortRule
	lo, hi int
}

// published picks the owners' openings that decide who reaches what a
// container engine forwards. An engine such as Docker Engine sends what
// arrives for a port it publishes on into the container, past the input
// chain where openings let connections in, so an opening that lets only
// some networks reach its port holds what the engine forwards for it to
// those networks too. The openings of the same ports that let others in
// come with it, since a connection may come in through any of them; what
// the engine forwards for other ports stays as the incoming chain leaves
// it.
func published(owned []ownedPort) []system.PortRule {
	var out []system.PortRule
	for _, o := range owned {
		held := len(o.rule.From) > 0 || slices.ContainsFunc(owned, func(r ownedPort) bool {
			return len(r.rule.From) > 0 && r.rule.Protocol == o.rule.Protocol && r.lo <= o.hi && o.lo <= r.hi
		})
		if held {
			out = append(out, o.rule)
		}
	}
	return out
}

// countrySet is the name of the set blocked countries' networks go in.
const countrySet = "countries"

// engineBridges are the bridges container engines and hypervisors make for
// themselves: Docker's, Podman's, Incus', LXD's and libvirt's.
var engineBridges = []string{"docker0", "br-*", "podman*", "cni-podman*", "incusbr*", "lxdbr*", "virbr*"}

// networks normalizes a list of addresses and networks, leaving out what
// isn't one, which validation already refused.
func networks(list []string) []string {
	var out []string
	for _, s := range list {
		if p, ok := parseAddrOrPrefix(s); ok {
			if p.IsSingleIP() {
				out = append(out, p.Addr().String())
			} else {
				out = append(out, p.String())
			}
		}
	}
	return out
}

func prefixes(list []netip.Prefix) []string {
	out := make([]string, 0, len(list))
	for _, p := range list {
		if p.IsValid() {
			out = append(out, p.Masked().String())
		}
	}
	return out
}
