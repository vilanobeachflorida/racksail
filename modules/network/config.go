package network

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// netConfig is everything the module renders from: its resources as the
// store holds them, or as a change set being planned leaves them.
type netConfig struct {
	settings  *store.Object[SettingsSpec, SettingsStatus]
	firewall  *store.Object[FirewallSpec, FirewallStatus]
	ifaces    []*store.Object[InterfaceSpec, InterfaceStatus]
	addresses []*store.Object[AddressSpec, AddressStatus]
	routes    []*store.Object[RouteSpec, RouteStatus]
	bridges   []*store.Object[BridgeSpec, BridgeStatus]
	openings  []*store.Object[OpeningSpec, OpeningStatus]
}

// listAll lists every resource of a kind that isn't being deleted.
func listAll[S, T any](ctx context.Context, rd store.Reader, kind *store.KindOf[S, T]) ([]*store.Object[S, T], error) {
	var out []*store.Object[S, T]
	q := store.Query{Limit: store.MaxLimit}
	for {
		page, next, err := kind.List(ctx, rd, q)
		if err != nil {
			return nil, err
		}
		for _, obj := range page {
			if !obj.Deleted() {
				out = append(out, obj)
			}
		}
		if next == "" {
			return out, nil
		}
		q.Cursor = next
	}
}

// loadConfig reads the module's resources.
func loadConfig(ctx context.Context, rd store.Reader) (*netConfig, error) {
	c := &netConfig{}
	settings, err := listAll(ctx, rd, Settings)
	if err != nil {
		return nil, err
	}
	if len(settings) > 0 {
		c.settings = settings[0]
	}
	firewalls, err := listAll(ctx, rd, Firewall)
	if err != nil {
		return nil, err
	}
	if len(firewalls) > 0 {
		c.firewall = firewalls[0]
	}
	if c.ifaces, err = listAll(ctx, rd, Interface); err != nil {
		return nil, err
	}
	if c.addresses, err = listAll(ctx, rd, Address); err != nil {
		return nil, err
	}
	if c.routes, err = listAll(ctx, rd, Route); err != nil {
		return nil, err
	}
	if c.bridges, err = listAll(ctx, rd, Bridge); err != nil {
		return nil, err
	}
	if c.openings, err = listAll(ctx, rd, Opening); err != nil {
		return nil, err
	}
	slices.SortFunc(c.ifaces, func(a, b *store.Object[InterfaceSpec, InterfaceStatus]) int {
		return cmp.Compare(a.Spec.Name, b.Spec.Name)
	})
	slices.SortFunc(c.bridges, func(a, b *store.Object[BridgeSpec, BridgeStatus]) int { return cmp.Compare(a.Spec.Name, b.Spec.Name) })
	slices.SortFunc(c.addresses, func(a, b *store.Object[AddressSpec, AddressStatus]) int {
		return compareAddresses(a.Spec.Address, b.Spec.Address)
	})
	slices.SortFunc(c.routes, func(a, b *store.Object[RouteSpec, RouteStatus]) int {
		return cmp.Or(cmp.Compare(a.Spec.Source, b.Spec.Source), cmp.Compare(a.Spec.Destination, b.Spec.Destination),
			cmp.Compare(a.Spec.Gateway, b.Spec.Gateway), cmp.Compare(a.Spec.Interface, b.Spec.Interface), cmp.Compare(a.ID, b.ID))
	})
	slices.SortFunc(c.openings, func(a, b *store.Object[OpeningSpec, OpeningStatus]) int {
		return cmp.Compare(a.Spec.Owner, b.Spec.Owner)
	})
	return c, nil
}

// compareAddresses orders addresses IPv4 first, then by value.
func compareAddresses(a, b string) int {
	x, errX := netip.ParseAddr(a)
	y, errY := netip.ParseAddr(b)
	if errX != nil || errY != nil {
		return cmp.Compare(a, b)
	}
	return x.Unmap().Compare(y.Unmap())
}

func (c *netConfig) iface(name string) *store.Object[InterfaceSpec, InterfaceStatus] {
	for _, i := range c.ifaces {
		if i.Spec.Name == name {
			return i
		}
	}
	return nil
}

func (c *netConfig) bridge(name string) *store.Object[BridgeSpec, BridgeStatus] {
	for _, b := range c.bridges {
		if b.Spec.Name == name {
			return b
		}
	}
	return nil
}

// configures reports whether Racksail configures an interface or bridge of
// that name, so addresses and routes can go on it.
func (c *netConfig) configures(name string) bool {
	return c.iface(name) != nil || c.bridge(name) != nil
}

// bondOf returns the bond an interface is a member of, other than except.
func (c *netConfig) bondOf(name string, except store.ID) string {
	for _, i := range c.ifaces {
		if i.ID != except && i.Spec.Type == TypeBond && slices.Contains(i.Spec.Members, name) {
			return i.Spec.Name
		}
	}
	return ""
}

// lanBridgeOver returns the lan bridge that bridges an interface.
func (c *netConfig) lanBridgeOver(name string, except store.ID) *store.Object[BridgeSpec, BridgeStatus] {
	for _, b := range c.bridges {
		if b.ID != except && b.Spec.Mode == capabilities.BridgeLAN && b.Spec.Uplink == name {
			return b
		}
	}
	return nil
}

// portOwner says what already uses an interface as one of its ports: a
// bond it is a member of, or a bridge that bridges it.
func (c *netConfig) portOwner(name string, except store.ID) string {
	if bond := c.bondOf(name, except); bond != "" {
		return bond
	}
	if b := c.lanBridgeOver(name, except); b != nil {
		return b.Spec.Name
	}
	return ""
}

// l3 is where an interface's addresses and routes go: the lan bridge that
// bridges it, or the interface itself.
func (c *netConfig) l3(name string) string {
	if b := c.lanBridgeOver(name, ""); b != nil {
		return b.Spec.Name
	}
	return name
}

// fileStem names an interface's networkd files.
func fileStem(name string) string { return strings.ToLower(name) }

// sourceTables numbers the routing tables of source routes: one table per
// source network, in order, so policy routing is the same however often
// it is planned.
func (c *netConfig) sourceTables() map[string]int {
	var sources []string
	for _, r := range c.routes {
		if r.Spec.Source == "" {
			continue
		}
		if p, err := netip.ParsePrefix(r.Spec.Source); err == nil && !slices.Contains(sources, p.Masked().String()) {
			sources = append(sources, p.Masked().String())
		}
	}
	slices.Sort(sources)
	out := make(map[string]int, len(sources))
	for i, s := range sources {
		out[s] = sourceTableBase + i
	}
	return out
}

// sourceTableBase is the first routing table source routes get.
const sourceTableBase = 1000

// outboundMarkBase is added to an account's UID to mark what it sends.
const outboundMarkBase uint32 = 0x52000000

func outboundMark(uid int) uint32 { return outboundMarkBase + uint32(uid) }

// networkd renders the systemd-networkd configuration of the interfaces,
// bonds, VLANs, bridges, addresses and routes, with the policy routing
// that sends each account's marked traffic out of its own gateway.
func (c *netConfig) networkd(accounts map[store.ID]int) (system.NetworkConfig, error) {
	var cfg system.NetworkConfig
	files := map[string]*system.NetworkFile{}
	file := func(name string) *system.NetworkFile {
		f, ok := files[name]
		if !ok {
			f = &system.NetworkFile{Name: fileStem(name), MatchName: name}
			files[name] = f
		}
		return f
	}
	for _, i := range c.ifaces {
		s := i.Spec
		switch s.Type {
		case TypeBond:
			cfg.NetDevs = append(cfg.NetDevs, system.NetDev{Name: s.Name, Kind: "bond", BondMode: s.BondMode, TransmitHashPolicy: s.HashPolicy, MTU: s.MTU})
			for _, m := range s.Members {
				f := file(m)
				f.Bond, f.Optional = s.Name, true
			}
		case TypeVLAN:
			cfg.NetDevs = append(cfg.NetDevs, system.NetDev{Name: s.Name, Kind: "vlan", VLANID: s.VLAN, MTU: s.MTU})
			parent := file(s.Parent)
			parent.VLANs = append(parent.VLANs, s.Name)
		}
		f := file(s.Name)
		if s.Type == TypeEthernet && s.MAC != "" {
			f.MatchName, f.MatchMAC = "", s.MAC
		}
		f.MTU, f.Optional = s.MTU, s.Optional
		target := f
		if b := c.lanBridgeOver(s.Name, ""); b != nil {
			f.Bridge = b.Spec.Name
			target = file(b.Spec.Name)
		}
		switch s.DHCP {
		case DHCPv4:
			target.DHCP = "ipv4"
		case DHCPv6:
			target.DHCP = "ipv6"
		case DHCPBoth:
			target.DHCP = "yes"
		}
		target.IPv6AcceptRA = s.AcceptRA
		target.DNS = append(target.DNS, s.DNS...)
		target.Domains = append(target.Domains, s.Domains...)
	}
	for _, b := range c.bridges {
		s := b.Spec
		cfg.NetDevs = append(cfg.NetDevs, system.NetDev{Name: s.Name, Kind: "bridge", STP: s.STP})
		f := file(s.Name)
		if s.Mode == capabilities.BridgeLAN {
			if c.iface(s.Uplink) == nil {
				return cfg, ErrInterfaceUnknown.New("interface", s.Uplink)
			}
			continue
		}
		f.ConfigureWithoutCarrier = true
		for _, sub := range s.Subnets {
			p, err := netip.ParsePrefix(sub)
			if err != nil {
				return cfg, fmt.Errorf("bridge %s: subnet %q: %w", s.Name, sub, system.ErrInvalid)
			}
			f.Addresses = append(f.Addresses, netip.PrefixFrom(p.Addr().Next(), p.Bits()).String())
			if p.Addr().Is4() {
				offset, size := dhcpPool(p)
				f.DHCPServer = &system.DHCPServer{PoolOffset: offset, PoolSize: size}
			} else {
				f.IPv6Prefixes = append(f.IPv6Prefixes, p.Masked().String())
			}
		}
	}
	for _, a := range c.addresses {
		// An interface Racksail doesn't configure keeps what configures it;
		// a file of Racksail's with only an address would take it over.
		if a.Spec.External || !c.configures(a.Spec.Interface) {
			continue
		}
		addr, err := netip.ParseAddr(a.Spec.Address)
		if err != nil {
			continue
		}
		f := file(c.l3(a.Spec.Interface))
		f.Addresses = append(f.Addresses, netip.PrefixFrom(addr.Unmap(), a.Spec.Prefix).String())
	}
	tables := c.sourceTables()
	for _, r := range c.routes {
		s := r.Spec
		gw, err := netip.ParseAddr(s.Gateway)
		if err != nil || !c.configures(s.Interface) {
			continue
		}
		f := file(c.l3(s.Interface))
		dst := s.Destination
		if dst == "" {
			dst = defaultRoute(gw.Unmap().Is4())
		}
		if s.Source != "" {
			src, err := netip.ParsePrefix(s.Source)
			if err != nil {
				continue
			}
			table := tables[src.Masked().String()]
			// The gateway of a block with its own is reached on the link,
			// as the source's table has no other route to it.
			f.Routes = append(f.Routes, system.NetworkRoute{Destination: dst, Gateway: gw.String(), GatewayOnLink: true, Table: table, Metric: s.Metric})
			rule := system.RoutingPolicy{From: src.Masked().String(), Table: table}
			if !slices.Contains(f.Rules, rule) {
				f.Rules = append(f.Rules, rule)
			}
			continue
		}
		if isDefault(dst) && !s.OnLink && s.Metric == 0 {
			f.Gateways = append(f.Gateways, gw.String())
			continue
		}
		f.Routes = append(f.Routes, system.NetworkRoute{Destination: dst, Gateway: gw.String(), GatewayOnLink: s.OnLink, Metric: s.Metric})
	}
	// An account's marked traffic leaves through the gateway of the network
	// its outbound address is in, when that network has one of its own.
	for _, o := range c.outbound(accounts) {
		for _, src := range []string{o.SNAT4, o.SNAT6} {
			if src == "" {
				continue
			}
			addr := netip.MustParseAddr(src)
			for source, table := range tables {
				if p := netip.MustParsePrefix(source); p.Contains(addr) {
					if f := c.tableFile(files, table); f != nil {
						f.Rules = append(f.Rules, system.RoutingPolicy{FwMark: o.Mark, Table: table})
					}
				}
			}
		}
	}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		f := files[n]
		// The same resources render the same files, whatever order they
		// were read in.
		slices.SortFunc(f.Addresses, func(a, b string) int {
			return compareAddresses(strings.Split(a, "/")[0], strings.Split(b, "/")[0])
		})
		slices.SortFunc(f.Gateways, compareAddresses)
		slices.SortStableFunc(f.Routes, func(a, b system.NetworkRoute) int {
			return cmp.Or(cmp.Compare(a.Table, b.Table), cmp.Compare(a.Destination, b.Destination), cmp.Compare(a.Gateway, b.Gateway))
		})
		slices.SortFunc(f.Rules, func(a, b system.RoutingPolicy) int {
			return cmp.Or(cmp.Compare(a.Table, b.Table), cmp.Compare(a.From, b.From), cmp.Compare(a.FwMark, b.FwMark))
		})
		f.Rules = slices.Compact(f.Rules)
		cfg.Networks = append(cfg.Networks, *f)
	}
	slices.SortFunc(cfg.NetDevs, func(a, b system.NetDev) int { return cmp.Compare(a.Name, b.Name) })
	return cfg, nil
}

// tableFile returns the file whose routes fill a routing table.
func (c *netConfig) tableFile(files map[string]*system.NetworkFile, table int) *system.NetworkFile {
	for _, f := range files {
		for _, r := range f.Routes {
			if r.Table == table {
				return f
			}
		}
	}
	return nil
}

// dhcpPool picks the addresses a bridge hands out: past the first few,
// which stay for the server and for addresses set by hand, up to the last
// one before the broadcast address.
func dhcpPool(p netip.Prefix) (offset, size int) {
	total := 1 << (32 - p.Bits())
	offset = min(10, max(2, total/4))
	size = total - offset - 1
	return offset, max(size, 1)
}

func defaultRoute(v4 bool) string {
	if v4 {
		return "0.0.0.0/0"
	}
	return "::/0"
}

func isDefault(dst string) bool { return dst == "0.0.0.0/0" || dst == "::/0" }

// outbound lists the outbound addresses of accounts: their dedicated
// addresses marked outbound, one per family, by the account's UID.
func (c *netConfig) outbound(accounts map[store.ID]int) []system.OutboundRule {
	byUID := map[int]*system.OutboundRule{}
	for _, a := range c.addresses {
		uid, ok := accounts[a.Spec.Owner]
		if !a.Spec.Outbound || !ok || uid < system.AccountUIDMin || uid > system.AccountUIDMax {
			continue
		}
		addr, err := netip.ParseAddr(a.Spec.Address)
		if err != nil {
			continue
		}
		o := byUID[uid]
		if o == nil {
			o = &system.OutboundRule{UID: uid, Mark: outboundMark(uid)}
			byUID[uid] = o
		}
		if addr.Unmap().Is4() && o.SNAT4 == "" {
			o.SNAT4 = addr.Unmap().String()
		} else if addr.Is6() && !addr.Is4In6() && o.SNAT6 == "" {
			o.SNAT6 = addr.String()
		}
	}
	out := make([]system.OutboundRule, 0, len(byUID))
	for _, o := range byUID {
		out = append(out, *o)
	}
	slices.SortFunc(out, func(a, b system.OutboundRule) int { return cmp.Compare(a.UID, b.UID) })
	return out
}

// fingerprint identifies a rendered networkd configuration, so the module
// can tell which one someone kept or which one was rolled back.
func fingerprint(files map[string][]byte) string {
	sum := sha256.Sum256(system.RenderedNetworkd(files))
	return hex.EncodeToString(sum[:16])
}

// privateAddress finds which of the server's addresses NAT maps a public
// one to, so openings that name the address the world reaches still match
// what arrives.
func (c *netConfig) privateAddress(public netip.Addr) netip.Addr {
	for _, a := range c.addresses {
		if pub, err := netip.ParseAddr(a.Spec.Public); err == nil && pub.Unmap() == public.Unmap() {
			if addr, err := netip.ParseAddr(a.Spec.Address); err == nil {
				return addr.Unmap()
			}
		}
	}
	return public.Unmap()
}

// networkAddress is how the capability shows an address.
func networkAddress(a *store.Object[AddressSpec, AddressStatus]) capabilities.NetworkAddress {
	out := capabilities.NetworkAddress{
		ID: a.ID, Prefix: a.Spec.Prefix, Interface: a.Spec.Interface, Role: a.Spec.Role, Owner: a.Spec.Owner, ReverseName: a.Spec.ReverseName,
	}
	if ip, err := netip.ParseAddr(a.Spec.Address); err == nil {
		out.IP = ip.Unmap()
	}
	if pub, err := netip.ParseAddr(a.Spec.Public); err == nil {
		out.Public = pub.Unmap()
	}
	return out
}

// portSpec is how a port or range is written in a firewall rule.
func portSpec(port, to uint16) string {
	if to != 0 && to != port {
		return strconv.Itoa(int(port)) + "-" + strconv.Itoa(int(to))
	}
	return strconv.Itoa(int(port))
}
