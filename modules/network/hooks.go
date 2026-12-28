package network

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Hook points the module adds, which its manifest lists.
const (
	PointRuleset  hooks.Point = "system.nftables.ruleset"
	PointNetworkd hooks.Point = "system.networkd.config"
	// PointFailover is where providers of failover addresses attach.
	PointFailover = hooks.ProvideFailoverIP
)

const hookOwner = "module:network"

// hooks declares the module's configuration points and returns its hooks.
func (m *Module) hooks(svc *modules.Services) []hooks.Registration {
	if svc != nil && svc.Hooks != nil && svc.Hooks.Registry != nil {
		reg := svc.Hooks.Registry
		if err := reg.DeclareConfig(rulesetService()); err != nil && svc.Log != nil {
			svc.Log.Error("declaring the firewall's configuration point", "error", err)
		}
		if err := reg.DeclareConfig(networkdService()); err != nil && svc.Log != nil {
			svc.Log.Error("declaring the network's configuration point", "error", err)
		}
	}
	out := []hooks.Registration{
		{
			Point: hooks.KindPoint(Firewall.Name(), "delete", changeset.StageValidate), Kind: hooks.Validate, Owner: hookOwner,
			Security: true, Failure: hooks.Block, Label: "Keep the firewall",
			OnValidate: func(ctx context.Context, c *hooks.Context) error { return ErrKeepFirewall.New() },
		},
		{
			Point: hooks.KindPoint(Settings.Name(), "delete", changeset.StageValidate), Kind: hooks.Validate, Owner: hookOwner,
			Security: true, Failure: hooks.Block, Label: "Keep the network settings",
			OnValidate: func(ctx context.Context, c *hooks.Context) error { return ErrKeepSettings.New() },
		},
		{
			Point: hooks.KindPoint(Firewall.Name(), "update", changeset.StageValidate), Kind: hooks.Validate, Owner: hookOwner,
			Security: true, Failure: hooks.Block, Deadline: lookupDeadline, Label: "Don't shut out whoever makes the change",
			OnValidate: func(ctx context.Context, c *hooks.Context) error { return m.checkLockout(ctx, c) },
		},
		{
			Point: hooks.KindPoint(Firewall.Name(), ActionBan, changeset.StageValidate), Kind: hooks.Validate, Owner: hookOwner,
			Security: true, Failure: hooks.Block, Label: "Don't ban whoever makes the change",
			OnValidate: func(ctx context.Context, c *hooks.Context) error { return checkBanLockout(c) },
		},
		{
			Point: hooks.KindPoint(Firewall.Name(), ActionRefreshCountries, changeset.StageValidate), Kind: hooks.Validate, Owner: hookOwner,
			Security: true, Failure: hooks.Block, Deadline: lookupDeadline, Label: "Don't block the country whoever makes the change is in",
			OnValidate: func(ctx context.Context, c *hooks.Context) error { return m.checkRefreshLockout(ctx, c) },
		},
		{
			Point: hooks.KindPoint(Interface.Name(), "create", changeset.StagePlan), Kind: hooks.Modify, Owner: hookOwner,
			Failure: hooks.Block, Deadline: lookupDeadline, Label: "Take over what the interface has",
			OnModify: func(ctx context.Context, c *hooks.Context) error { return m.adoptForInterfaces(ctx, c) },
		},
	}
	for _, op := range []string{"create", "update"} {
		out = append(out, hooks.Registration{
			Point: hooks.KindPoint(Bridge.Name(), op, changeset.StagePlan), Kind: hooks.Modify, Owner: hookOwner,
			Failure: hooks.Block, Deadline: lookupDeadline, Label: "Take over what the bridged interface has",
			OnModify: func(ctx context.Context, c *hooks.Context) error { return m.adoptForBridges(ctx, c) },
		})
	}
	for _, point := range []hooks.Point{
		hooks.KindPoint(Firewall.Name(), "create", changeset.StageValidate), hooks.KindPoint(Firewall.Name(), "update", changeset.StageValidate),
		hooks.KindPoint(Opening.Name(), "create", changeset.StageValidate), hooks.KindPoint(Opening.Name(), "update", changeset.StageValidate),
	} {
		out = append(out, hooks.Registration{
			Point: point, Kind: hooks.Validate, Owner: hookOwner, Security: true, Failure: hooks.Block,
			Label: "Keep SSH and the panel reachable, every forward its own port, and what owners open to what is theirs",
			OnValidate: func(ctx context.Context, c *hooks.Context) error {
				if err := m.checkForwards(ctx, c.Change); err != nil {
					return err
				}
				return m.checkOwnersOpening(ctx, c)
			},
		})
	}
	for _, op := range []string{"create", "update"} {
		out = append(out, hooks.Registration{
			Point: hooks.KindPoint(Bridge.Name(), op, changeset.StageValidate), Kind: hooks.Validate, Owner: hookOwner, Security: true, Failure: hooks.Block,
			Label: "Keep what owners attach on NAT and isolated bridges of their own", OnValidate: m.checkOwnersBridge,
		})
	}
	for _, op := range []string{"create", "update", "delete"} {
		out = append(out, hooks.Registration{
			Point: hooks.KindPoint(Address.Name(), op, changeset.StagePlan), Kind: hooks.Modify, Owner: hookOwner,
			Failure: hooks.Allow, Label: "Keep the DNS records of addresses",
			OnModify: func(ctx context.Context, c *hooks.Context) error { return m.addressRecords(ctx, svc, c) },
		})
		out = append(out, hooks.Registration{
			Point: hooks.KindPoint(Address.Name(), op, changeset.StageApplied), Kind: hooks.Observe, Owner: hookOwner,
			Label: "Tell the owners of addresses dedicated or freed", OnObserve: m.addressAssigned,
		})
	}
	out = append(out, hooks.Registration{
		Point: hooks.KindPattern("", "delete", string(changeset.StageApplied)), Kind: hooks.Observe, Owner: hookOwner,
		Label: "Release what was kept for resources that are gone", OnObserve: m.ownersRemoved,
	})
	for _, p := range failoverProviders(m) {
		out = append(out, hooks.Registration{Point: PointFailover, Kind: hooks.Provide, Owner: hookOwner, Provider: p})
	}
	return out
}

// Errors of the module's own hooks.
var (
	ErrKeepFirewall = i18n.Define("network.keep_firewall", 409, "The firewall can't be deleted. Change what it lets in instead.")
	ErrKeepSettings = i18n.Define("network.keep_settings", 409, "The network settings can't be deleted. Change them instead.")
)

// lookupDeadline bounds hooks that ask the server something, such as which
// country an address is in.
const lookupDeadline = 10 * time.Second

// personIP is the address the person making a change is connected from,
// when a person makes it from somewhere the firewall could shut out.
func personIP(a *auth.Actor) (netip.Addr, bool) {
	ip, ok := actorIP(a)
	if !ok || a.Type == auth.ActorSystem || ip.IsLoopback() || ip.IsUnspecified() {
		return netip.Addr{}, false
	}
	return ip, true
}

// checkLockout refuses a firewall change that would shut out the address
// the person making it is connected from: a deny list, a blocked country or
// a rule of their own that catches it. Their session would end with nobody
// there to undo it.
func (m *Module) checkLockout(ctx context.Context, c *hooks.Context) error {
	ip, ok := personIP(c.Actor)
	if !ok || c.Change == nil {
		return nil
	}
	var spec, before FirewallSpec
	if err := json.Unmarshal(c.Change.After, &spec); err != nil {
		return nil
	}
	if len(c.Change.Before) > 0 {
		_ = json.Unmarshal(c.Change.Before, &before)
	}
	self := netip.PrefixFrom(ip, ip.BitLen())
	if protectedBy(self, spec.Allow) {
		return nil
	}
	if protectedBy(self, spec.Deny) {
		return ErrLockout.New("address", ip.String())
	}
	panel := 8443
	if svc := m.services(); svc != nil {
		panel = panelPort(svc.Config.Panel.Listen)
	}
	for _, r := range spec.Rules {
		if r.Action == "accept" || (r.Protocol != "" && r.Protocol != "tcp") {
			continue
		}
		if len(r.From) > 0 && !protectedBy(self, r.From) {
			continue
		}
		if len(r.Ports) > 0 && !portIn(panel, r.Ports) {
			continue
		}
		return ErrLockout.New("address", ip.String())
	}
	var added []string
	for _, cc := range spec.Countries {
		if !containsFold(before.Countries, cc) {
			added = append(added, strings.ToUpper(cc))
		}
	}
	if len(added) == 0 {
		return nil
	}
	country, known, err := m.countryOf(ctx, ip)
	if err != nil {
		return err
	}
	switch {
	case !known && publicAddress(ip):
		// Whether the country blocked is the one the person is in can't be
		// told before the lists are there.
		return ErrCountriesUnknown.New("countries", strings.Join(added, ", "))
	case country != "" && containsFold(spec.Countries, country):
		return ErrLockoutCountry.New("address", ip.String(), "country", country)
	}
	return nil
}

// checkBanLockout refuses a ban by hand of the address the person making
// it is connected from, or of a network it is in.
func checkBanLockout(c *hooks.Context) error {
	ip, ok := personIP(c.Actor)
	if !ok || c.Change == nil {
		return nil
	}
	var in BanInput
	if err := json.Unmarshal(c.Change.Input, &in); err != nil {
		return nil
	}
	if p, ok := parseAddrOrPrefix(strings.TrimSpace(in.Address)); ok && p.Contains(ip) {
		return ErrLockout.New("address", ip.String())
	}
	return nil
}

// checkRefreshLockout refuses downloading the country lists again when the
// country the person asking is in is blocked and the allow list doesn't
// let them in, as blocking it again would shut them out.
func (m *Module) checkRefreshLockout(ctx context.Context, c *hooks.Context) error {
	ip, ok := personIP(c.Actor)
	if !ok || c.Change == nil {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		if svc := m.services(); svc != nil {
			rd = svc.Store
		}
	}
	if rd == nil {
		return nil
	}
	fw, err := Firewall.Get(ctx, rd, c.Change.ID)
	if err != nil || len(fw.Spec.Countries) == 0 || protectedBy(netip.PrefixFrom(ip, ip.BitLen()), fw.Spec.Allow) {
		return nil
	}
	country, _, err := m.countryOf(ctx, ip)
	if err != nil {
		return err
	}
	if country != "" && containsFold(fw.Spec.Countries, country) {
		return ErrLockoutCountry.New("address", ip.String(), "country", country)
	}
	return nil
}

// countryOf asks the agent which country an address is in, by the lists it
// keeps; known is false before they were downloaded.
func (m *Module) countryOf(ctx context.Context, ip netip.Addr) (country string, known bool, err error) {
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return "", false, errNoServices
	}
	res, err := CountriesOf.Call(ctx, svc.Agent, CountriesOfInput{Addresses: []netip.Addr{ip}}, agent.CallOptions{})
	if err != nil {
		return "", false, err
	}
	for _, c := range res.Countries {
		if c.Address == ip.Unmap() {
			return c.Country, res.Known, nil
		}
	}
	return "", res.Known, nil
}

// forwardRange is one forward's ports, for telling forwards apart.
type forwardRange struct {
	name     string
	protocol string
	lo, hi   int
	// to are the server's addresses it takes traffic for; all when empty.
	to []netip.Addr
}

// overlaps reports whether two forwards take some of the same traffic.
func (f forwardRange) overlaps(g forwardRange) bool {
	if f.protocol != g.protocol || f.hi < g.lo || g.hi < f.lo {
		return false
	}
	if len(f.to) == 0 || len(g.to) == 0 {
		return true
	}
	return slices.ContainsFunc(f.to, func(a netip.Addr) bool { return slices.Contains(g.to, a) })
}

// checkForwards refuses forwards that would send on what SSH, the panel or
// an app at a port in place of a name should answer, which would shut
// everyone out, and forwards that take traffic another forward already
// takes, which would never get it, as the firewall and the openings leave
// them.
func (m *Module) checkForwards(ctx context.Context, change *changeset.ResourceChange) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok || change == nil {
		return nil
	}
	cfg, err := loadConfig(ctx, rd)
	if err != nil {
		return err
	}
	// The change being checked, as it would leave its resource.
	switch change.Kind {
	case Firewall.Name():
		var spec FirewallSpec
		if err := json.Unmarshal(change.After, &spec); err != nil {
			return nil
		}
		cfg.firewall = &store.Object[FirewallSpec, FirewallStatus]{Meta: store.Meta{ID: change.ID}, Spec: spec}
	case Opening.Name():
		var spec OpeningSpec
		if err := json.Unmarshal(change.After, &spec); err != nil {
			return nil
		}
		cfg.openings = slices.DeleteFunc(cfg.openings, func(o *store.Object[OpeningSpec, OpeningStatus]) bool {
			return o.ID == change.ID || o.Spec.Owner == spec.Owner
		})
		cfg.openings = append(cfg.openings, &store.Object[OpeningSpec, OpeningStatus]{Meta: store.Meta{ID: change.ID}, Spec: spec})
	}
	var forwards []forwardRange
	add := func(name, protocol, ports string, to []netip.Addr) {
		lo, hi, ok := portRange(ports)
		if ok {
			forwards = append(forwards, forwardRange{name: name, protocol: protocol, lo: lo, hi: hi, to: to})
		}
	}
	if cfg.firewall != nil {
		for _, f := range cfg.firewall.Spec.Forwards {
			var to []netip.Addr
			for _, s := range f.To {
				if p, ok := parseAddrOrPrefix(s); ok {
					to = append(to, cfg.privateAddress(p.Addr()))
				}
			}
			add(f.Name, f.Protocol, f.Ports, to)
		}
	}
	for _, o := range cfg.openings {
		for _, op := range o.Spec.Openings {
			if op.Forward == nil {
				continue
			}
			var to []netip.Addr
			for _, a := range op.To {
				to = append(to, cfg.privateAddress(a))
			}
			add(op.Name, op.Protocol, portSpec(op.Port, op.ToPort), to)
		}
	}
	type reservedPort struct {
		port int
		what string
	}
	reserved := []reservedPort{{defaultSSHPort, "SSH"}}
	if cfg.firewall != nil {
		reserved = reserved[:0]
		for _, port := range cfg.firewall.Spec.sshPorts() {
			reserved = append(reserved, reservedPort{port, "SSH"})
		}
	}
	if svc := m.services(); svc != nil {
		reserved = append(reserved, reservedPort{panelPort(svc.Config.Panel.Listen), "the panel"})
	}
	served := cfg.servedPorts()
	for i, f := range forwards {
		for _, r := range reserved {
			if f.protocol == "tcp" && f.lo <= r.port && r.port <= f.hi {
				return ErrForwardReserved.New("forward", f.name, "port", strconv.Itoa(r.port), "service", r.what)
			}
		}
		for _, s := range served {
			if f.overlaps(s) {
				return ErrForwardReserved.New("forward", f.name, "port", strconv.Itoa(s.lo), "service", s.name)
			}
		}
		for _, g := range forwards[i+1:] {
			if f.overlaps(g) {
				return ErrForwardTaken.New("forward", g.name, "other", f.name)
			}
		}
	}
	return nil
}

// servedPorts are the ports the edge serves apps at in place of names, on
// the addresses they are reached at: every one where the network knows of
// none.
func (c *netConfig) servedPorts() []forwardRange {
	var out []forwardRange
	for _, o := range c.openings {
		if !slices.Contains(edgeKinds(), o.Spec.OwnerKind) {
			continue
		}
		var to []netip.Addr
		for _, a := range reachedBy(c.addresses, reachCandidates(o.Spec.Owner, c.owners[o.Spec.Owner])) {
			if ip, err := netip.ParseAddr(a.Spec.Address); err == nil {
				to = append(to, ip.Unmap())
			}
		}
		for _, op := range o.Spec.Openings {
			if !edgePort(op) {
				out = append(out, forwardRange{name: "an app", protocol: op.Protocol, lo: int(op.Port), hi: int(max(op.Port, op.ToPort)), to: to})
			}
		}
	}
	return out
}

// portRange reads a port or a range such as 8000-8100.
func portRange(ports string) (lo, hi int, ok bool) {
	a, b, isRange := strings.Cut(ports, "-")
	lo, err := strconv.Atoi(a)
	if err != nil {
		return 0, 0, false
	}
	hi = lo
	if isRange {
		if hi, err = strconv.Atoi(b); err != nil {
			return 0, 0, false
		}
	}
	return lo, hi, true
}

// portIn reports whether a port is among ports and ranges.
func portIn(port int, ports []string) bool {
	for _, p := range ports {
		lo, hi, isRange := strings.Cut(p, "-")
		a, err := strconv.Atoi(lo)
		if err != nil {
			continue
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil {
				continue
			}
		}
		if port >= a && port <= b {
			return true
		}
	}
	return false
}

// addressAssigned announces addresses dedicated or freed, and has the
// owners they went to and left reconciled again, so what those make of
// where they are reached, such as a site's name for its address, follows.
func (m *Module) addressAssigned(ctx context.Context, c *hooks.Context) {
	svc := m.services()
	if svc == nil || c.ChangeSet == nil {
		return
	}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var before, after AddressSpec
		if len(ch.Before) > 0 {
			_ = json.Unmarshal(ch.Before, &before)
		}
		if ch.Op != changeset.OpDelete && len(ch.After) > 0 {
			_ = json.Unmarshal(ch.After, &after)
		}
		if before.Owner == after.Owner {
			continue
		}
		addr := after.Address
		if addr == "" {
			addr = before.Address
		}
		msg := addr + " was freed."
		if after.Owner != "" {
			msg = addr + " was dedicated to " + string(after.Owner) + "."
		}
		m.publish(ctx, events.Event{
			Type: EventAddressAssigned, Severity: events.SeverityInfo, Subject: ch.ID, Kind: Address.Name(), Message: msg,
			Data: eventData(AssignedData{Address: addr, Role: string(after.Role), Owner: after.Owner, Previous: before.Owner}),
		})
		if svc.Modules == nil {
			continue
		}
		for _, id := range []store.ID{before.Owner, after.Owner} {
			if id != "" {
				svc.Modules.Enqueue(id, "the address it is reached at changed")
			}
		}
	}
}

// addressRecords keeps the DNS records an address has where this server
// serves the zones: the reverse DNS name it should give, and for a
// nameserver address its nameserver's address record. Without the DNS
// module, the screens list the records to make elsewhere.
func (m *Module) addressRecords(ctx context.Context, svc *modules.Services, c *hooks.Context) error {
	if svc == nil || svc.Capabilities == nil {
		return nil
	}
	dns, err := capabilities.DNS.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		rd = svc.Store
	}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var changes []changeset.Change
		if ch.Op == changeset.OpDelete {
			changes, err = dns.Release(ctx, rd, ch.ID)
		} else {
			var spec AddressSpec
			if err := json.Unmarshal(ch.After, &spec); err != nil {
				return err
			}
			var plan capabilities.DNSRecordsPlan
			plan, err = dns.Ensure(ctx, rd, capabilities.DNSRecordsRequest{
				Owner:   capabilities.Owner{ID: ch.ID, Kind: Address.Name(), Scope: store.ServerScope()},
				Records: addressDNS(spec),
			})
			changes = plan.Changes
		}
		if err != nil {
			return err
		}
		if err := capabilities.Contribute(c.ChangeSet, changes); err != nil {
			return err
		}
	}
	return nil
}

// addressDNS lists the records an address keeps: its PTR record and, for a
// nameserver address, the nameserver's address record, both for the
// address the world reaches.
func addressDNS(spec AddressSpec) []capabilities.DNSRecord {
	addr, err := netip.ParseAddr(spec.Address)
	if err != nil {
		return nil
	}
	reached := addr.Unmap()
	if pub, err := netip.ParseAddr(spec.Public); err == nil {
		reached = pub.Unmap()
	}
	var out []capabilities.DNSRecord
	if name := strings.TrimSuffix(spec.ReverseName, "."); name != "" && publicAddress(reached) {
		out = append(out, capabilities.DNSRecord{Name: reverseName(reached), Type: capabilities.DNSPTR, Value: name})
	}
	if ns := strings.TrimSuffix(spec.Nameserver, "."); ns != "" && spec.Role == capabilities.AddressNameserver {
		typ := capabilities.DNSA
		if reached.Is6() {
			typ = capabilities.DNSAAAA
		}
		out = append(out, capabilities.DNSRecord{Name: ns, Type: typ, Value: reached.String()})
	}
	return out
}

// reverseName is the name an address's PTR record has: its bytes reversed
// under in-addr.arpa, or its nibbles under ip6.arpa.
func reverseName(addr netip.Addr) string {
	addr = addr.Unmap()
	if addr.Is4() {
		return strings.TrimSuffix(blocklistName(addr, "in-addr.arpa"), ".")
	}
	return blocklistName(addr, "ip6.arpa")
}

// rulesetService is the firewall's configuration point. Hooks may make the
// firewall stricter; opening anything, taking an address off the deny
// list, dropping a ban set, a rule that drops or a rate limit, or raising
// one, needs core.override.
func rulesetService() hooks.ConfigService {
	return hooks.ConfigService{
		Point:       PointRuleset,
		Description: "Patches to the firewall before it is checked and applied: open, allowFrom, denyFrom, bans, blockSets, rateLimits, forward, masquerade, outbound, forwards, rules, services and published, as system.FirewallPolicy describes them.",
		Check: func(ctx context.Context, doc map[string]any) error {
			var p system.FirewallPolicy
			if err := decodeDoc(doc, &p); err != nil {
				return err
			}
			_, err := p.Render()
			return err
		},
		Invariants: []hooks.Invariant{
			hooks.KeepItems("denyFrom", "Addresses the firewall drops"),
			addsNothing("open", "Ports the firewall opens"),
			addsNothing("allowFrom", "Addresses that reach every port"),
			addsNothing("forwards", "Ports forwarded behind the server"),
			addsNothing("forward", "Traffic the server forwards between interfaces"),
			addsNothing("services", "Ports what is on some interfaces reaches"),
			keepsAll("bans", "The ban sets the watchers fill"),
			keepsAll("blockSets", "Blocked networks such as countries"),
			keepsAll("isolated", "Interfaces that reach nothing of the server's"),
			{Path: "published", Description: "Who reaches the ports container engines publish", Looser: publishedLooser},
			{Path: "rules", Description: "The admin's own rules", Looser: rulesLooser},
			{Path: "rateLimits", Description: "Limits on new connections", Looser: rateLimitsLooser},
		},
	}
}

// networkdService is the network configuration's point.
func networkdService() hooks.ConfigService {
	return hooks.ConfigService{
		Point:       PointNetworkd,
		Description: "Patches to the systemd-networkd configuration before it is applied on probation: netdevs and networks, as system.NetworkConfig describes them.",
		Check: func(ctx context.Context, doc map[string]any) error {
			var c system.NetworkConfig
			if err := decodeDoc(doc, &c); err != nil {
				return err
			}
			files, err := c.Render()
			if err != nil {
				return err
			}
			for name, data := range files {
				if err := system.CheckNetworkdFile(name, data); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

// addsNothing protects a list hooks may only shorten: adding to it
// loosens the firewall.
func addsNothing(path, description string) hooks.Invariant {
	return hooks.Invariant{Path: path, Description: description, Looser: func(before, after any) bool {
		have := asList(before)
		for _, item := range asList(after) {
			if !slices.ContainsFunc(have, func(h any) bool { return reflect.DeepEqual(h, item) }) {
				return true
			}
		}
		return false
	}}
}

// keepsAll protects a list hooks may only lengthen.
func keepsAll(path, description string) hooks.Invariant {
	return hooks.Invariant{Path: path, Description: description, Looser: func(before, after any) bool {
		have := asList(after)
		for _, item := range asList(before) {
			if !slices.ContainsFunc(have, func(h any) bool { return reflect.DeepEqual(h, item) }) {
				return true
			}
		}
		return false
	}}
}

// rulesLooser reports whether the admin's own rules let in more after a
// patch: a rule that accepts was added, one that drops or refuses was taken
// away, or the rules that stayed were put in another order, which could
// put an accepting rule ahead of one that drops.
func rulesLooser(before, after any) bool {
	have, want := asList(before), asList(after)
	same := func(a, b any) bool { return reflect.DeepEqual(a, b) }
	for _, r := range want {
		if action(r) == "accept" && !slices.ContainsFunc(have, func(h any) bool { return same(h, r) }) {
			return true
		}
	}
	last := -1
	for _, r := range have {
		i := slices.IndexFunc(want, func(w any) bool { return same(w, r) })
		switch {
		case i < 0 && action(r) != "accept":
			return true
		case i < 0:
		case i < last:
			return true
		default:
			last = i
		}
	}
	return false
}

// publishedLooser reports whether a patch lets more of what container
// engines forward through: any rule added lets its senders in, even for a
// port another rule holds to some networks, and taking away a rule that
// names its senders lets everyone reach its port. Taking away one that
// lets everyone in only holds a port to the networks the rest name.
func publishedLooser(before, after any) bool {
	have, want := asList(before), asList(after)
	same := func(a, b any) bool { return reflect.DeepEqual(a, b) }
	for _, r := range want {
		if !slices.ContainsFunc(have, func(h any) bool { return same(h, r) }) {
			return true
		}
	}
	for _, r := range have {
		m, _ := r.(map[string]any)
		if from, _ := m["from"].([]any); len(from) > 0 && !slices.ContainsFunc(want, func(w any) bool { return same(w, r) }) {
			return true
		}
	}
	return false
}

// action is what a rule of the document does.
func action(rule any) string {
	m, _ := rule.(map[string]any)
	a, _ := m["action"].(string)
	return a
}

// rateLimitsLooser reports whether a patch took a rate limit away or let
// more connections through one: a higher rate, or a larger burst.
func rateLimitsLooser(before, after any) bool {
	type limit struct {
		Protocol string `json:"protocol"`
		Port     int    `json:"port"`
		Rate     int    `json:"rate"`
		Per      string `json:"per"`
		Burst    int    `json:"burst"`
	}
	decode := func(v any) []limit {
		raw, err := json.Marshal(v)
		if err != nil {
			return nil
		}
		var out []limit
		_ = json.Unmarshal(raw, &out)
		return out
	}
	perSecond := func(l limit) float64 {
		switch l.Per {
		case "minute":
			return float64(l.Rate) / 60
		case "hour":
			return float64(l.Rate) / 3600
		}
		return float64(l.Rate)
	}
	burst := func(l limit) int {
		if l.Burst > 0 {
			return l.Burst
		}
		return l.Rate
	}
	now := decode(after)
	for _, b := range decode(before) {
		i := slices.IndexFunc(now, func(a limit) bool { return a.Protocol == b.Protocol && a.Port == b.Port })
		if i < 0 || perSecond(now[i]) > perSecond(b) || burst(now[i]) > burst(b) {
			return true
		}
	}
	return false
}

func asList(v any) []any {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var out []any
	_ = json.Unmarshal(raw, &out)
	return out
}

// toDoc and decodeDoc move a configuration between its Go type and the
// document system hooks patch.
func toDoc(v any) (map[string]any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return doc, nil
}

func decodeDoc(doc map[string]any, v any) error {
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("the patched configuration doesn't read: %w", err)
	}
	return nil
}

// patchFirewall offers the firewall to system hooks.
func (m *Module) patchFirewall(ctx context.Context, p system.FirewallPolicy) (system.FirewallPolicy, []system.Effect, error) {
	svc := m.services()
	if svc == nil || svc.Hooks == nil || svc.Hooks.Registry == nil || len(svc.Hooks.Registry.For(PointRuleset, hooks.System)) == 0 {
		return p, nil, nil
	}
	doc, err := toDoc(p)
	if err != nil {
		return p, nil, err
	}
	res, err := svc.Hooks.PatchConfig(ctx, "nftables", "ruleset", doc)
	if err != nil {
		return p, nil, err
	}
	if len(res.Applied) == 0 {
		return p, nil, nil
	}
	var out system.FirewallPolicy
	if err := decodeDoc(res.Config, &out); err != nil {
		return p, nil, err
	}
	return out, res.Effects("nftables"), nil
}

// patchNetworkd offers the network configuration to system hooks.
func (m *Module) patchNetworkd(ctx context.Context, c system.NetworkConfig) (system.NetworkConfig, []system.Effect, error) {
	svc := m.services()
	if svc == nil || svc.Hooks == nil || svc.Hooks.Registry == nil || len(svc.Hooks.Registry.For(PointNetworkd, hooks.System)) == 0 {
		return c, nil, nil
	}
	doc, err := toDoc(c)
	if err != nil {
		return c, nil, err
	}
	res, err := svc.Hooks.PatchConfig(ctx, "networkd", "config", doc)
	if err != nil {
		return c, nil, err
	}
	if len(res.Applied) == 0 {
		return c, nil, nil
	}
	var out system.NetworkConfig
	if err := decodeDoc(res.Config, &out); err != nil {
		return c, nil, err
	}
	return out, res.Effects(system.NetworkdDir), nil
}

// providerTimeout bounds one call to a failover provider's API.
const providerTimeout = 30 * time.Second
