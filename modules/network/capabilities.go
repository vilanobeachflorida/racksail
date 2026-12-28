package network

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"strconv"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// addressAllocation implements network.addresses.
type addressAllocation struct{ m *Module }

var _ capabilities.AddressAllocation = (*addressAllocation)(nil)

func family(a netip.Addr) int {
	if a.Unmap().Is4() {
		return 4
	}
	return 6
}

// Addresses implements capabilities.AddressAllocation.
func (a *addressAllocation) Addresses(ctx context.Context, rd store.Reader, f capabilities.AddressFilter) ([]capabilities.NetworkAddress, error) {
	list, err := listAll(ctx, rd, Address)
	if err != nil {
		return nil, err
	}
	var out []capabilities.NetworkAddress
	for _, obj := range list {
		na := networkAddress(obj)
		if !na.IP.IsValid() {
			continue
		}
		if (f.Role == "" || na.Role == f.Role) && (f.Family == 0 || family(na.IP) == f.Family) && (!f.Free || na.Owner == "") {
			out = append(out, na)
		}
	}
	sortAddresses(out)
	return out, nil
}

func sortAddresses(list []capabilities.NetworkAddress) {
	slices.SortStableFunc(list, func(x, y capabilities.NetworkAddress) int {
		return cmp.Or(family(x.IP)-family(y.IP), x.IP.Compare(y.IP))
	})
}

// For implements capabilities.AddressAllocation: the addresses dedicated
// to the owner, or else to the account or reseller it belongs to, and
// otherwise the shared ones.
func (a *addressAllocation) For(ctx context.Context, rd store.Reader, owner capabilities.Owner) ([]capabilities.NetworkAddress, error) {
	list, err := listAll(ctx, rd, Address)
	if err != nil {
		return nil, err
	}
	info := ownerInfo{Scope: owner.Scope}
	if owner.Scope.Level == store.ScopeAccount {
		if acct, err := account.Kind.Get(ctx, rd, owner.Scope.ID); err == nil {
			info.Reseller = acct.Spec.Reseller
		}
	}
	var out []capabilities.NetworkAddress
	for _, obj := range reachedBy(list, reachCandidates(owner.ID, info)) {
		out = append(out, networkAddress(obj))
	}
	sortAddresses(out)
	return out, nil
}

// free reports whether an address can be dedicated.
func free(obj *store.Object[AddressSpec, AddressStatus]) bool {
	return obj.Spec.Role == capabilities.AddressDedicated && obj.Spec.Owner == ""
}

// Assign implements capabilities.AddressAllocation: it dedicates the
// address asked for, or the first free one of the family, IPv4 first.
func (a *addressAllocation) Assign(ctx context.Context, rd store.Reader, req capabilities.AddressRequest) (capabilities.AddressPlan, error) {
	if err := req.Owner.Validate(); err != nil {
		return capabilities.AddressPlan{}, err
	}
	role := req.Role
	switch role {
	case "":
		role = capabilities.AddressDedicated
	case capabilities.AddressDedicated, capabilities.AddressMail:
	default:
		return capabilities.AddressPlan{}, fmt.Errorf("network: an address is dedicated or a mail address, not %s", role)
	}
	list, err := listAll(ctx, rd, Address)
	if err != nil {
		return capabilities.AddressPlan{}, err
	}
	var pick *store.Object[AddressSpec, AddressStatus]
	if req.Address.IsValid() {
		for _, obj := range list {
			if ip, err := netip.ParseAddr(obj.Spec.Address); err == nil && ip.Unmap() == req.Address.Unmap() {
				pick = obj
				break
			}
		}
		if pick == nil || (!free(pick) && pick.Spec.Owner != req.Owner.ID) {
			return capabilities.AddressPlan{}, ErrNotFree.New("address", req.Address.String())
		}
	} else {
		// An address already the owner's is kept.
		for _, obj := range list {
			ip, err := netip.ParseAddr(obj.Spec.Address)
			if err == nil && obj.Spec.Owner == req.Owner.ID && obj.Spec.Role == role && (req.Family == 0 || family(ip) == req.Family) {
				return capabilities.AddressPlan{Addresses: []capabilities.NetworkAddress{networkAddress(obj)}}, nil
			}
		}
		for _, obj := range list {
			ip, err := netip.ParseAddr(obj.Spec.Address)
			if err == nil && free(obj) && (req.Family == 0 || family(ip) == req.Family) {
				pick = obj
				break
			}
		}
		if pick == nil {
			return capabilities.AddressPlan{}, ErrNoFreeAddress.New()
		}
	}
	spec := pick.Spec
	spec.Owner, spec.Role = req.Owner.ID, role
	if spec == pick.Spec {
		return capabilities.AddressPlan{Addresses: []capabilities.NetworkAddress{networkAddress(pick)}}, nil
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return capabilities.AddressPlan{}, err
	}
	next := *pick
	next.Spec = spec
	return capabilities.AddressPlan{
		Changes:   []changeset.Change{{Op: changeset.OpUpdate, Kind: Address.Name(), ID: pick.ID, Spec: raw, Revision: pick.Revision}},
		Addresses: []capabilities.NetworkAddress{networkAddress(&next)},
	}, nil
}

// Release implements capabilities.AddressAllocation: the owner's addresses
// become free to dedicate again.
func (a *addressAllocation) Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	list, err := listAll(ctx, rd, Address)
	if err != nil {
		return nil, err
	}
	var out []changeset.Change
	for _, obj := range list {
		if obj.Spec.Owner != owner {
			continue
		}
		spec := obj.Spec
		spec.Owner, spec.Role, spec.Outbound = "", capabilities.AddressDedicated, false
		raw, err := json.Marshal(spec)
		if err != nil {
			return nil, err
		}
		out = append(out, changeset.Change{Op: changeset.OpUpdate, Kind: Address.Name(), ID: obj.ID, Spec: raw, Revision: obj.Revision})
	}
	return out, nil
}

// bridgeAllocation implements network.bridges.
type bridgeAllocation struct{ m *Module }

var (
	_ capabilities.BridgeAllocation = (*bridgeAllocation)(nil)
	_ capabilities.BridgeLeaver     = (*bridgeAllocation)(nil)
	_ capabilities.LANUplinks       = (*bridgeAllocation)(nil)
)

// networkBridge describes a bridge as network.bridges answers it, with the
// addresses its DHCP server hands out, as the bridge's file has it.
func networkBridge(b *store.Object[BridgeSpec, BridgeStatus]) capabilities.NetworkBridge {
	out := capabilities.NetworkBridge{ID: b.ID, Name: b.Spec.Name, Mode: b.Spec.Mode, Uplink: b.Spec.Uplink, Users: slices.Clone(b.Spec.Users)}
	for _, s := range b.Spec.Subnets {
		if p, err := netip.ParsePrefix(s); err == nil {
			out.Subnets = append(out.Subnets, p)
			if b.Spec.Mode != capabilities.BridgeLAN && p.Addr().Is4() {
				out.Leases = append(out.Leases, dhcpRange(p))
			}
		}
	}
	return out
}

// Bridges implements capabilities.BridgeAllocation.
func (a *bridgeAllocation) Bridges(ctx context.Context, rd store.Reader) ([]capabilities.NetworkBridge, error) {
	list, err := listAll(ctx, rd, Bridge)
	if err != nil {
		return nil, err
	}
	out := make([]capabilities.NetworkBridge, 0, len(list))
	for _, b := range list {
		out = append(out, networkBridge(b))
	}
	return out, nil
}

// Ensure implements capabilities.BridgeAllocation: an owner joins a bridge
// of the mode it asks for, or a new one is made for it.
func (a *bridgeAllocation) Ensure(ctx context.Context, rd store.Reader, req capabilities.BridgeRequest) (capabilities.BridgePlan, error) {
	if err := req.Owner.Validate(); err != nil {
		return capabilities.BridgePlan{}, err
	}
	switch req.Mode {
	case capabilities.BridgeLAN, capabilities.BridgeNAT, capabilities.BridgeIsolated:
	default:
		return capabilities.BridgePlan{}, fmt.Errorf("network: bridge mode %q", req.Mode)
	}
	cfg, err := loadConfig(ctx, rd)
	if err != nil {
		return capabilities.BridgePlan{}, err
	}
	uplink := req.Uplink
	if req.Mode == capabilities.BridgeLAN {
		if uplink, err = lanUplink(cfg, uplink); err != nil {
			return capabilities.BridgePlan{}, err
		}
	}
	for _, b := range cfg.bridges {
		if b.Spec.Mode != req.Mode || (req.Mode == capabilities.BridgeLAN && b.Spec.Uplink != uplink) {
			continue
		}
		if req.IPv6 && req.Mode != capabilities.BridgeLAN && !hasV6(b.Spec.Subnets) {
			continue
		}
		if slices.Contains(b.Spec.Users, req.Owner.ID) {
			return capabilities.BridgePlan{Bridge: networkBridge(b)}, nil
		}
		if req.Mode != capabilities.BridgeLAN {
			same, err := sharesBridge(ctx, rd, b, req.Owner)
			if err != nil {
				return capabilities.BridgePlan{}, err
			}
			if !same {
				continue
			}
		}
		spec := b.Spec
		spec.Users = append(slices.Clone(spec.Users), req.Owner.ID)
		raw, err := json.Marshal(spec)
		if err != nil {
			return capabilities.BridgePlan{}, err
		}
		next := *b
		next.Spec = spec
		return capabilities.BridgePlan{
			Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Bridge.Name(), ID: b.ID, Spec: raw, Revision: b.Revision}},
			Bridge:  networkBridge(&next),
		}, nil
	}
	taken, err := takenBridges(ctx, rd)
	if err != nil {
		return capabilities.BridgePlan{}, err
	}
	spec := BridgeSpec{Name: nextBridgeName(taken.names), Mode: req.Mode, Users: []store.ID{req.Owner.ID}, Auto: true}
	if req.Mode == capabilities.BridgeLAN {
		spec.Uplink = uplink
		// The bridge goes on with what the network knows the interface by,
		// as one somebody adds does (adoptForBridges): this module's hooks
		// don't see a bridge another module's hook adds.
		state, err := a.m.readNetwork(ctx)
		if err != nil {
			return capabilities.BridgePlan{}, err
		}
		spec.MAC, spec.IAID = identity(state, uplink)
	} else {
		// Neither another bridge's network nor one the server is on.
		inUse := append(slices.Clone(taken.subnets), cfg.serverNetworks()...)
		sub, ok := freeSubnet(inUse)
		if !ok {
			return capabilities.BridgePlan{}, ErrNoSubnet.New()
		}
		spec.Subnets = []string{sub.String()}
		if req.IPv6 {
			spec.Subnets = append(spec.Subnets, ulaSubnet(cfg, inUse).String())
		}
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return capabilities.BridgePlan{}, err
	}
	id := store.NewID(Bridge.Info().Prefix)
	obj := &store.Object[BridgeSpec, BridgeStatus]{Meta: store.Meta{ID: id, Kind: Bridge.Name(), Scope: store.ServerScope()}, Spec: spec}
	return capabilities.BridgePlan{
		Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Bridge.Name(), ID: id, Scope: store.ServerScope(), Spec: raw}},
		Bridge:  networkBridge(obj),
	}, nil
}

// LANUplink implements capabilities.LANUplinks: the interface Ensure would
// bridge for a lan bridge asked for with uplink.
func (a *bridgeAllocation) LANUplink(ctx context.Context, rd store.Reader, uplink string) (string, bool, error) {
	cfg, err := loadConfig(ctx, rd)
	if err != nil {
		return "", false, err
	}
	name, err := lanUplink(cfg, uplink)
	if ErrNoUplink.Is(err) || ErrInterfaceUnknown.Is(err) {
		return "", false, nil
	}
	return name, err == nil, err
}

// lanUplink is the interface a lan bridge asked for with uplink bridges:
// the default route's when it names none, and one a bridge on the local
// network has already or Racksail configures, which the bridge can take
// over.
func lanUplink(cfg *netConfig, uplink string) (string, error) {
	if uplink == "" {
		if uplink = defaultUplink(cfg); uplink == "" {
			return "", ErrNoUplink.New()
		}
	}
	for _, b := range cfg.bridges {
		if b.Spec.Mode == capabilities.BridgeLAN && b.Spec.Uplink == uplink {
			return uplink, nil
		}
	}
	if cfg.iface(uplink) == nil {
		return "", ErrInterfaceUnknown.New("interface", uplink)
	}
	return uplink, nil
}

// Release implements capabilities.BridgeAllocation: the owner leaves its
// bridges, and a bridge made for its users goes with the last of them.
func (a *bridgeAllocation) Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	list, err := listAll(ctx, rd, Bridge)
	if err != nil {
		return nil, err
	}
	var out []changeset.Change
	for _, b := range list {
		if !slices.Contains(b.Spec.Users, owner) {
			continue
		}
		change, err := leaveBridge(b, owner)
		if err != nil {
			return nil, err
		}
		out = append(out, change)
	}
	return out, nil
}

// Leave implements capabilities.BridgeLeaver: the owner leaves one of its
// bridges and stays on the others, and the bridge goes with the last of
// its users when it was made for them. A bridge the owner isn't on, or
// that is gone, needs no change.
func (a *bridgeAllocation) Leave(ctx context.Context, rd store.Reader, owner, bridge store.ID) ([]changeset.Change, error) {
	b, err := Bridge.Get(ctx, rd, bridge)
	if store.ErrNotFound.Is(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if b.Deleted() || !slices.Contains(b.Spec.Users, owner) {
		return nil, nil
	}
	change, err := leaveBridge(b, owner)
	if err != nil {
		return nil, err
	}
	return []changeset.Change{change}, nil
}

// leaveBridge is the change that takes an owner off a bridge: the bridge
// without it, or the bridge's delete when Racksail made it for its users
// and the owner was the last of them.
func leaveBridge(b *store.Object[BridgeSpec, BridgeStatus], owner store.ID) (changeset.Change, error) {
	spec := b.Spec
	spec.Users = slices.DeleteFunc(slices.Clone(spec.Users), func(id store.ID) bool { return id == owner })
	if len(spec.Users) == 0 && spec.Auto {
		return changeset.Change{Op: changeset.OpDelete, Kind: Bridge.Name(), ID: b.ID}, nil
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return changeset.Change{}, err
	}
	return changeset.Change{Op: changeset.OpUpdate, Kind: Bridge.Name(), ID: b.ID, Spec: raw, Revision: b.Revision}, nil
}

// defaultUplink is the interface the default route leaves through, when
// Racksail configures it.
func defaultUplink(cfg *netConfig) string {
	for _, r := range cfg.routes {
		if r.Spec.Source == "" && (r.Spec.Destination == "" || isDefault(r.Spec.Destination)) && cfg.iface(r.Spec.Interface) != nil {
			return r.Spec.Interface
		}
	}
	// An interface that takes its gateway from DHCP has no route resource.
	for _, i := range cfg.ifaces {
		if i.Spec.DHCP == DHCPv4 || i.Spec.DHCP == DHCPBoth {
			return i.Spec.Name
		}
	}
	return ""
}

func hasV6(subnets []string) bool {
	for _, s := range subnets {
		if p, err := netip.ParsePrefix(s); err == nil && p.Addr().Is6() {
			return true
		}
	}
	return false
}

// takenNames are the names and networks of every bridge, those being
// deleted included, so a new one never takes what one still has.
type takenNames struct {
	names   []string
	subnets []netip.Prefix
}

func takenBridges(ctx context.Context, rd store.Reader) (takenNames, error) {
	var t takenNames
	q := store.Query{Kind: Bridge.Name(), IncludeDeleted: true, Limit: store.MaxLimit}
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return t, err
		}
		for _, r := range page.Items {
			b, err := Bridge.Decode(r)
			if err != nil {
				continue
			}
			t.names = append(t.names, b.Spec.Name)
			for _, s := range b.Spec.Subnets {
				if p, err := netip.ParsePrefix(s); err == nil {
					t.subnets = append(t.subnets, p)
				}
			}
		}
		if page.Next == "" {
			return t, nil
		}
		q.Cursor = page.Next
	}
}

func nextBridgeName(taken []string) string {
	for n := 0; ; n++ {
		name := "rsbr" + strconv.Itoa(n)
		if !slices.Contains(taken, name) {
			return name
		}
	}
}

// bridgeRanges are where bridges get their networks, a /24 each: from
// 10.64.0.0/10 first, then the other private ranges, for servers on
// networks of those.
var bridgeRanges = []netip.Prefix{
	netip.MustParsePrefix("10.64.0.0/10"), netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("192.168.0.0/16"),
}

// freeSubnet picks the first /24 of the bridges' ranges that overlaps
// nothing taken.
func freeSubnet(taken []netip.Prefix) (netip.Prefix, bool) {
	for _, r := range bridgeRanges {
		first := v4int(r.Addr())
		for n := uint32(0); n < 1<<(24-r.Bits()); n++ {
			p := netip.PrefixFrom(v4addr(uint64(first)+uint64(n)<<8), 24)
			if !slices.ContainsFunc(taken, func(t netip.Prefix) bool { return t.Overlaps(p) }) {
				return p, true
			}
		}
	}
	return netip.Prefix{}, false
}

// ulaSubnet is an IPv6 network for a bridge: a /64 of the server's own
// unique local prefix, whose global ID comes from its firewall's ID, so it
// differs from every other server's.
func ulaSubnet(cfg *netConfig, taken []netip.Prefix) netip.Prefix {
	seed := "racksail"
	if cfg.firewall != nil {
		seed = string(cfg.firewall.ID)
	}
	sum := sha256.Sum256([]byte(seed))
	var b [16]byte
	b[0] = 0xfd
	copy(b[1:6], sum[:5])
	for n := 0; n < 1<<16; n++ {
		b[6], b[7] = byte(n>>8), byte(n)
		p := netip.PrefixFrom(netip.AddrFrom16(b), 64)
		if !slices.ContainsFunc(taken, func(t netip.Prefix) bool { return t.Overlaps(p) }) {
			return p
		}
	}
	return netip.PrefixFrom(netip.AddrFrom16(b), 64)
}

// firewallOpenings implements network.firewall.
type firewallOpenings struct{ m *Module }

var (
	_ capabilities.FirewallOpenings    = (*firewallOpenings)(nil)
	_ capabilities.AllFirewallOpenings = (*firewallOpenings)(nil)
)

// AllOpenings implements capabilities.AllFirewallOpenings.
func (f *firewallOpenings) AllOpenings(ctx context.Context, rd store.Reader) (map[store.ID][]capabilities.FirewallOpening, error) {
	list, err := listAll(ctx, rd, Opening)
	if err != nil {
		return nil, err
	}
	out := map[store.ID][]capabilities.FirewallOpening{}
	for _, o := range list {
		if len(o.Spec.Openings) > 0 {
			out[o.Spec.Owner] = append(out[o.Spec.Owner], o.Spec.Openings...)
		}
	}
	fw, err := singleton(ctx, rd, Firewall)
	if err != nil || fw == nil || fw.Deleted() {
		return out, err
	}
	for _, f := range fw.Spec.Forwards {
		lo, hi, ok := portRange(f.Ports)
		to, err := netip.ParseAddr(f.Address)
		if !ok || err != nil {
			continue
		}
		o := capabilities.FirewallOpening{
			Name: f.Name, Protocol: f.Protocol, Port: uint16(lo), Description: "A forward of the firewall",
			Forward: &capabilities.PortForward{Address: to, Port: uint16(f.Port)},
		}
		if hi != lo {
			o.ToPort = uint16(hi)
		}
		for _, s := range f.To {
			if p, ok := parseAddrOrPrefix(s); ok {
				o.To = append(o.To, p.Addr())
			}
		}
		out[fw.ID] = append(out[fw.ID], o)
	}
	return out, nil
}

func openingOf(ctx context.Context, rd store.Reader, owner store.ID) (*store.Object[OpeningSpec, OpeningStatus], error) {
	page, _, err := Opening.List(ctx, rd, store.Query{Index: map[string]string{"owner": string(owner)}, Limit: 1})
	if err != nil {
		return nil, err
	}
	for _, o := range page {
		if !o.Deleted() {
			return o, nil
		}
	}
	return nil, nil
}

// Open implements capabilities.FirewallOpenings.
func (f *firewallOpenings) Open(ctx context.Context, rd store.Reader, req capabilities.OpeningsRequest) ([]changeset.Change, error) {
	if err := req.Owner.Validate(); err != nil {
		return nil, err
	}
	if problems := checkOpenings(req.Openings); len(problems) > 0 {
		for i := range req.Openings {
			if why, ok := problems[i]; ok {
				return nil, fmt.Errorf("network: opening %d of %s: %s", i, req.Owner.ID, why)
			}
		}
	}
	if problems := checkRoutes(req.Routes); len(problems) > 0 {
		for i := range req.Routes {
			if why, ok := problems[i]; ok {
				return nil, fmt.Errorf("network: route %d of %s: %s", i, req.Owner.ID, why)
			}
		}
	}
	if len(req.Openings) == 0 && len(req.Routes) == 0 {
		return f.Close(ctx, rd, req.Owner.ID)
	}
	existing, err := openingOf(ctx, rd, req.Owner.ID)
	if err != nil {
		return nil, err
	}
	// An owner that only routes still lists its openings, as none.
	spec := OpeningSpec{Owner: req.Owner.ID, OwnerKind: req.Owner.Kind, Openings: append([]capabilities.FirewallOpening{}, req.Openings...)}
	if len(req.Routes) > 0 {
		spec.Routes = slices.Clone(req.Routes)
	}
	if existing != nil && reflect.DeepEqual(existing.Spec, spec) {
		return nil, nil
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return []changeset.Change{{Op: changeset.OpUpdate, Kind: Opening.Name(), ID: existing.ID, Spec: raw, Revision: existing.Revision}}, nil
	}
	return []changeset.Change{{
		Op: changeset.OpCreate, Kind: Opening.Name(), ID: store.NewID(Opening.Info().Prefix), Scope: store.ServerScope(),
		Spec: raw, Labels: req.Owner.Labels(nil),
	}}, nil
}

// Close implements capabilities.FirewallOpenings.
func (f *firewallOpenings) Close(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	existing, err := openingOf(ctx, rd, owner)
	if err != nil || existing == nil {
		return nil, err
	}
	return []changeset.Change{{Op: changeset.OpDelete, Kind: Opening.Name(), ID: existing.ID}}, nil
}

// Openings implements capabilities.FirewallOpenings.
func (f *firewallOpenings) Openings(ctx context.Context, rd store.Reader, owner store.ID) ([]capabilities.FirewallOpening, error) {
	existing, err := openingOf(ctx, rd, owner)
	if err != nil || existing == nil {
		return nil, err
	}
	return slices.Clone(existing.Spec.Openings), nil
}

// monitoringTargets implements monitoring.targets for what the network
// module runs: the firewall, its boot copy and the brute-force watchers.
type monitoringTargets struct{ m *Module }

var _ capabilities.MonitoringTargets = (*monitoringTargets)(nil)

// Targets implements capabilities.MonitoringTargets.
func (t *monitoringTargets) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	fw, err := singleton(ctx, rd, Firewall)
	if err != nil {
		return nil, err
	}
	target := capabilities.MonitoringTarget{Name: "Firewall", Scope: store.ServerScope(), Units: []string{system.FirewallBootUnitName}}
	if fw != nil {
		target.Resource, target.Kind = fw.ID, Firewall.Name()
	}
	return []capabilities.MonitoringTarget{target}, nil
}

// Collect implements capabilities.MonitoringTargets.
func (t *monitoringTargets) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	svc := t.m.services()
	if svc == nil {
		return nil, errNoServices
	}
	var out []capabilities.MetricSample
	bans, err := t.m.bans.list(ctx)
	if err != nil {
		return nil, err
	}
	perJail := map[string]int{}
	for _, b := range bans {
		perJail[b.Jail]++
	}
	for _, jail := range append(slices.Clone(watchedJails), JailManual) {
		out = append(out, capabilities.MetricSample{
			Name: "racksail_network_bans", Help: "Addresses the firewall bans now, by what banned them.",
			Labels: map[string]string{"jail": jail}, Value: float64(perJail[jail]),
		})
	}
	out = append(out,
		capabilities.MetricSample{Name: "racksail_network_bans_total", Help: "Bans made since the panel started.", Counter: true, Value: float64(t.m.bans.total.Load())},
		capabilities.MetricSample{Name: "racksail_network_failing_addresses", Help: "Addresses whose failed sign-ins are being counted towards a ban.", Value: float64(t.m.bans.failuresNow())},
	)
	addresses, err := listAll(ctx, svc.Store, Address)
	if err != nil {
		return nil, err
	}
	roles := map[capabilities.AddressRole]int{}
	listed := 0
	for _, a := range addresses {
		roles[a.Spec.Role]++
		if a.Status.Listed {
			listed++
		}
	}
	for _, role := range []capabilities.AddressRole{capabilities.AddressShared, capabilities.AddressDedicated, capabilities.AddressNameserver, capabilities.AddressMail, capabilities.AddressReserved} {
		out = append(out, capabilities.MetricSample{
			Name: "racksail_network_addresses", Help: "The server's addresses, by role.", Labels: map[string]string{"role": string(role)}, Value: float64(roles[role]),
		})
	}
	out = append(out, capabilities.MetricSample{Name: "racksail_network_addresses_listed", Help: "Addresses a DNS blocklist listed at the last check.", Value: float64(listed)})
	pending := 0.0
	if st, err := agent.GetNetworkChange.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{}); err == nil && st.Pending != nil {
		pending = 1
	}
	out = append(out, capabilities.MetricSample{Name: "racksail_network_change_pending", Help: "Whether a network change waits to be kept.", Value: pending})
	if fw, err := singleton(ctx, svc.Store, Firewall); err == nil && fw != nil && fw.Status.Countries != nil {
		blocked := 0
		for _, n := range fw.Status.Countries.Blocked {
			blocked += n
		}
		out = append(out, capabilities.MetricSample{Name: "racksail_network_blocked_country_networks", Help: "Networks blocked for the blocked countries.", Value: float64(blocked)})
	}
	return out, nil
}
