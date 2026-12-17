package network

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"maps"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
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
	// owners are where the owners of openings belong, for the addresses an
	// account's openings are on.
	owners map[store.ID]ownerInfo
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
	if err := c.loadOwners(ctx, rd); err != nil {
		return nil, err
	}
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

// serverNetworks are the networks the server is on, as its addresses and
// routes record them, which a bridge's network must stay clear of.
func (c *netConfig) serverNetworks() []netip.Prefix {
	var out []netip.Prefix
	for _, a := range c.addresses {
		if ip, err := netip.ParseAddr(a.Spec.Address); err == nil {
			if p, err := ip.Unmap().Prefix(a.Spec.Prefix); err == nil {
				out = append(out, p)
			}
		}
	}
	for _, r := range c.routes {
		for _, s := range []string{r.Spec.Destination, r.Spec.Source} {
			if p, err := netip.ParsePrefix(s); err == nil && p.Bits() > 0 {
				out = append(out, p.Masked())
			}
		}
	}
	return out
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

// sharesMAC reports whether something Racksail makes on a network card has
// the card's MAC address: a VLAN always does, and a bridge that took it.
func (c *netConfig) sharesMAC(card InterfaceSpec) bool {
	if b := c.lanBridgeOver(card.Name, ""); b != nil && b.Spec.MAC == card.MAC {
		return true
	}
	return slices.ContainsFunc(c.ifaces, func(i *store.Object[InterfaceSpec, InterfaceStatus]) bool {
		return i.Spec.Type == TypeVLAN && i.Spec.Parent == card.Name
	})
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

// mainTable is the kernel's main routing table.
const mainTable = 254

// outboundRulePriority is where the routing rules of accounts' marked
// traffic start, ahead of the rules the kernel numbers itself.
const outboundRulePriority = 20000

// accountUser is what routing and the firewall need of an account: its
// Linux user and its name, which its slice is named by.
type accountUser struct {
	UID  int
	Slug string
}

// accountSlugPattern is how accounts are named, which outbound sets are
// named after.
var accountSlugPattern = lazyregexp.New(`^[a-z][a-z0-9]{2,15}$`)

// outboundSet names the set an account's slice adds its control group to,
// so the firewall marks what runs in it.
func outboundSet(slug string) string {
	if !accountSlugPattern.MatchString(slug) {
		return ""
	}
	return "out_" + slug
}

// slicePath is where a slice is in the cgroup tree: inside the slice each
// dash of its name extends, as systemd places it, such as
// racksail.slice/racksail-accounts.slice for racksail-accounts.slice.
func slicePath(name string) (path string, level int) {
	stem := strings.TrimSuffix(name, ".slice")
	parts := strings.Split(stem, "-")
	out := make([]string, len(parts))
	for i := range parts {
		out[i] = strings.Join(parts[:i+1], "-") + ".slice"
	}
	return strings.Join(out, "/"), len(out)
}

// networkd renders the systemd-networkd configuration of the interfaces,
// bonds, VLANs, bridges, addresses and routes, with the policy routing
// that sends each account's marked traffic out of its own gateway.
func (c *netConfig) networkd(accounts map[store.ID]accountUser) (system.NetworkConfig, error) {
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
			target.IAID = b.Spec.IAID
		}
		// A bridge and VLANs have the card's MAC address too, and files of
		// their own.
		f.MatchCards = f.MatchMAC != "" && c.sharesMAC(s)
		switch s.DHCP {
		case DHCPv4:
			target.DHCP = "ipv4"
		case DHCPv6:
			target.DHCP = "ipv6"
		case DHCPBoth:
			target.DHCP = "yes"
		}
		// Said either way, since networkd stops taking router advertisements
		// by default once the server forwards IPv6, as a NAT bridge with an
		// IPv6 network has it do, and the interface would lose its routes.
		acceptRA := true
		if s.AcceptRA != nil {
			acceptRA = *s.AcceptRA
		}
		target.IPv6AcceptRA = &acceptRA
		target.DNS = append(target.DNS, s.DNS...)
		target.Domains = append(target.Domains, s.Domains...)
	}
	for _, b := range c.bridges {
		s := b.Spec
		cfg.NetDevs = append(cfg.NetDevs, system.NetDev{Name: s.Name, Kind: "bridge", MACAddress: s.MAC, STP: s.STP})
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
	// its outbound address is in, when that network has one of its own. A
	// rule before it looks in the main table first for every route but the
	// default one, so what goes to the server's own networks and the routes
	// it has to others still goes the way it would.
	sources := slices.Sorted(maps.Keys(tables))
	priority := outboundRulePriority
	for _, o := range c.outbound(accounts) {
		for _, out := range []struct{ src, family string }{{o.SNAT4, "ipv4"}, {o.SNAT6, "ipv6"}} {
			if out.src == "" {
				continue
			}
			addr := netip.MustParseAddr(out.src)
			for _, source := range sources {
				table := tables[source]
				if !netip.MustParsePrefix(source).Contains(addr) {
					continue
				}
				if f := c.tableFile(files, table); f != nil {
					zero := 0
					f.Rules = append(f.Rules,
						system.RoutingPolicy{FwMark: o.Mark, Table: mainTable, SuppressPrefixLength: &zero, Family: out.family, Priority: priority},
						system.RoutingPolicy{FwMark: o.Mark, Table: table, Family: out.family, Priority: priority + 1})
					priority += 2
				}
				break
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
			return cmp.Or(cmp.Compare(a.Priority, b.Priority), cmp.Compare(a.Table, b.Table), cmp.Compare(a.From, b.From),
				cmp.Compare(a.FwMark, b.FwMark), cmp.Compare(a.Family, b.Family))
		})
		f.Rules = slices.CompactFunc(f.Rules, func(a, b system.RoutingPolicy) bool { return reflect.DeepEqual(a, b) })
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

// dhcpPool picks the addresses a bridge hands out, counted from its
// network's own: the upper half of the network, up to the last address
// before the broadcast one, and of one larger than a /16 the 65535 after
// its first 32768, as many as the DHCP server is given. The lower half,
// past the bridge's own first address, stays for fixed addresses, which
// is where an account's machines get theirs (dhcpRange).
func dhcpPool(p netip.Prefix) (offset, size int) {
	total := 1 << (32 - p.Bits())
	offset = min(max(2, total/2), 1<<15)
	size = min(total-offset-1, 1<<16-1)
	return offset, max(size, 1)
}

// dhcpRange is the run of addresses a bridge's DHCP server hands out on
// its IPv4 network, as dhcpPool picks them.
func dhcpRange(p netip.Prefix) capabilities.AddressRange {
	offset, size := dhcpPool(p)
	a := p.Masked().Addr().As4()
	base := binary.BigEndian.Uint32(a[:])
	at := func(n int) netip.Addr {
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], base+uint32(n))
		return netip.AddrFrom4(b)
	}
	return capabilities.AddressRange{First: at(offset), Last: at(offset + size - 1)}
}

func defaultRoute(v4 bool) string {
	if v4 {
		return "0.0.0.0/0"
	}
	return "::/0"
}

func isDefault(dst string) bool { return dst == "0.0.0.0/0" || dst == "::/0" }

// outbound lists the outbound addresses of accounts: their dedicated
// addresses marked outbound, one per family, with the interface each is on.
// What an account sends is marked by its user, and by its slice's control
// group, so what runs in the slice as other users is marked too.
func (c *netConfig) outbound(accounts map[store.ID]accountUser) []system.OutboundRule {
	byUID := map[int]*system.OutboundRule{}
	for _, a := range c.addresses {
		acct, ok := accounts[a.Spec.Owner]
		if !a.Spec.Outbound || !ok || acct.UID < system.AccountUIDMin || acct.UID > system.AccountUIDMax {
			continue
		}
		addr, err := netip.ParseAddr(a.Spec.Address)
		if err != nil {
			continue
		}
		o := byUID[acct.UID]
		if o == nil {
			o = &system.OutboundRule{UID: acct.UID, Mark: outboundMark(acct.UID)}
			if set := outboundSet(acct.Slug); set != "" {
				_, level := slicePath(system.AccountSlice(acct.Slug))
				o.Cgroups, o.CgroupLevel = set, level
			}
			byUID[acct.UID] = o
		}
		out := c.l3(a.Spec.Interface)
		if addr.Unmap().Is4() && o.SNAT4 == "" {
			o.SNAT4, o.Out4 = addr.Unmap().String(), out
		} else if addr.Is6() && !addr.Is4In6() && o.SNAT6 == "" {
			o.SNAT6, o.Out6 = addr.String(), out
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

// onInterface reports whether a network is one of an interface's own, as
// an address recorded on it gives it.
func (c *netConfig) onInterface(p netip.Prefix, name string) bool {
	for _, a := range c.addresses {
		if a.Spec.Interface != name {
			continue
		}
		if ip, err := netip.ParseAddr(a.Spec.Address); err == nil {
			if q, err := ip.Unmap().Prefix(a.Spec.Prefix); err == nil && q == p {
				return true
			}
		}
	}
	return false
}
