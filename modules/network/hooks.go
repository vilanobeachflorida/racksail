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

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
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
	PointFailover hooks.Point = "provide.failover-ip"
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
			Security: true, Failure: hooks.Block, Label: "Don't shut out whoever makes the change",
			OnValidate: func(ctx context.Context, c *hooks.Context) error { return m.checkLockout(c) },
		},
	}
	for _, op := range []string{"create", "update", "delete"} {
		out = append(out, hooks.Registration{
			Point: hooks.KindPoint(Address.Name(), op, changeset.StagePlan), Kind: hooks.Modify, Owner: hookOwner,
			Failure: hooks.Allow, Label: "Keep the DNS records of addresses",
			OnModify: func(ctx context.Context, c *hooks.Context) error { return m.addressRecords(ctx, svc, c) },
		})
	}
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

// checkLockout refuses a firewall change that would shut out the address
// the person making it is connected from: a deny list or a rule of their
// own that catches it. Their session would end with nobody there to undo
// it.
func (m *Module) checkLockout(c *hooks.Context) error {
	ip, ok := actorIP(c.Actor)
	if !ok || c.Actor.Type == auth.ActorSystem || c.Change == nil || ip.IsLoopback() {
		return nil
	}
	var spec FirewallSpec
	if err := json.Unmarshal(c.Change.After, &spec); err != nil {
		return nil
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
	return nil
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
// list, or dropping a ban set needs core.override.
func rulesetService() hooks.ConfigService {
	return hooks.ConfigService{
		Point:       PointRuleset,
		Description: "Patches to the firewall before it is checked and applied: open, allowFrom, denyFrom, bans, blockSets, rateLimits, forward, masquerade, outbound, forwards, rules and services, as system.FirewallPolicy describes them.",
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
			keepsAll("bans", "The ban sets the watchers fill"),
			keepsAll("blockSets", "Blocked networks such as countries"),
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
