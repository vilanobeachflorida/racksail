package capabilitiestest

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Addresses is a fake of network.addresses.
type Addresses struct {
	// Err, when set, is what every call answers.
	Err error

	mu        sync.Mutex
	addresses []capabilities.NetworkAddress
	requests  []capabilities.AddressRequest
	// failover is the provider account routing each failover address, and
	// moves what Route and TakeOver were asked.
	failover map[store.ID]store.ID
	moves    []string
}

var (
	_ capabilities.AddressAllocation = (*Addresses)(nil)
	_ capabilities.AddressFailover   = (*Addresses)(nil)
)

// Failover makes an address one that a provider account routes, or with
// no provider one that none does.
func (a *Addresses) Failover(address, provider store.ID) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failover == nil {
		a.failover = map[store.ID]store.ID{}
	}
	if provider == "" {
		delete(a.failover, address)
		return
	}
	a.failover[address] = provider
}

// FailoverMoves returns what Route and TakeOver were asked, in order: "route
// <address> <provider>" and "take-over <address>".
func (a *Addresses) FailoverMoves() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.moves)
}

// FailoverProvider implements capabilities.AddressFailover.
func (a *Addresses) FailoverProvider(ctx context.Context, rd store.Reader, address store.ID) (store.ID, bool, error) {
	if a.Err != nil {
		return "", false, a.Err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	p, ok := a.failover[address]
	return p, ok, nil
}

// Route implements capabilities.AddressFailover. The fake routes the
// address at once, as applying the change would, and returns no change.
func (a *Addresses) Route(ctx context.Context, rd store.Reader, address, provider store.ID) ([]changeset.Change, error) {
	if a.Err != nil {
		return nil, a.Err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	cur, ok := a.failover[address]
	if !ok {
		return nil, fmt.Errorf("%s isn't a failover address", address)
	}
	if cur != provider {
		a.failover[address] = provider
		a.moves = append(a.moves, "route "+string(address)+" "+string(provider))
	}
	return nil, nil
}

// TakeOver implements capabilities.AddressFailover, recording the take
// over and returning no change.
func (a *Addresses) TakeOver(ctx context.Context, rd store.Reader, address store.ID) ([]changeset.Change, error) {
	if a.Err != nil {
		return nil, a.Err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.failover[address]; !ok {
		return nil, fmt.Errorf("%s isn't a failover address", address)
	}
	a.moves = append(a.moves, "take-over "+string(address))
	return nil, nil
}

// NewAddresses returns a fake with the addresses given, or without any a
// shared IPv4 and IPv6 address, 203.0.113.10 and 2001:db8::10, and a free
// one to dedicate, 203.0.113.20.
func NewAddresses(addresses ...capabilities.NetworkAddress) *Addresses {
	if len(addresses) == 0 {
		addresses = []capabilities.NetworkAddress{
			{ID: store.NewID("ip"), IP: netip.MustParseAddr("203.0.113.10"), Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared},
			{ID: store.NewID("ip"), IP: netip.MustParseAddr("2001:db8::10"), Prefix: 64, Interface: "eth0", Role: capabilities.AddressShared},
			{ID: store.NewID("ip"), IP: netip.MustParseAddr("203.0.113.20"), Prefix: 24, Interface: "eth0", Role: capabilities.AddressDedicated},
		}
	}
	return &Addresses{addresses: addresses}
}

// Requests lists what Assign was asked, in order.
func (a *Addresses) Requests() []capabilities.AddressRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.requests)
}

func family(ip netip.Addr) int {
	if ip.Is4() {
		return 4
	}
	return 6
}

// Addresses implements capabilities.AddressAllocation.
func (a *Addresses) Addresses(ctx context.Context, rd store.Reader, f capabilities.AddressFilter) ([]capabilities.NetworkAddress, error) {
	if a.Err != nil {
		return nil, a.Err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []capabilities.NetworkAddress
	for _, addr := range a.addresses {
		if (f.Role == "" || addr.Role == f.Role) && (f.Family == 0 || family(addr.IP) == f.Family) && (!f.Free || addr.Owner == "") {
			out = append(out, addr)
		}
	}
	return out, nil
}

// For implements capabilities.AddressAllocation: the owner's own
// addresses, those of its scope's owner, or the shared ones, IPv4 first.
func (a *Addresses) For(ctx context.Context, rd store.Reader, owner capabilities.Owner) ([]capabilities.NetworkAddress, error) {
	if a.Err != nil {
		return nil, a.Err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []capabilities.NetworkAddress
	for _, want := range []store.ID{owner.ID, owner.Scope.ID} {
		for _, addr := range a.addresses {
			if want != "" && addr.Owner == want {
				out = append(out, addr)
			}
		}
		if len(out) > 0 {
			break
		}
	}
	if len(out) == 0 {
		for _, addr := range a.addresses {
			if addr.Role == capabilities.AddressShared {
				out = append(out, addr)
			}
		}
	}
	slices.SortStableFunc(out, func(x, y capabilities.NetworkAddress) int { return family(x.IP) - family(y.IP) })
	return out, nil
}

// Assign implements capabilities.AddressAllocation.
func (a *Addresses) Assign(ctx context.Context, rd store.Reader, req capabilities.AddressRequest) (capabilities.AddressPlan, error) {
	if a.Err != nil {
		return capabilities.AddressPlan{}, a.Err
	}
	if err := req.Owner.Validate(); err != nil {
		return capabilities.AddressPlan{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.requests = append(a.requests, req)
	for i, addr := range a.addresses {
		free := addr.Role == capabilities.AddressDedicated && addr.Owner == ""
		if req.Address.IsValid() && addr.IP == req.Address && !free {
			return capabilities.AddressPlan{}, fmt.Errorf("%s isn't free to dedicate", req.Address)
		}
		if free && (!req.Address.IsValid() || addr.IP == req.Address) && (req.Family == 0 || family(addr.IP) == req.Family) {
			addr.Owner = req.Owner.ID
			if req.Role == capabilities.AddressMail {
				addr.Role = capabilities.AddressMail
			}
			a.addresses[i] = addr
			return capabilities.AddressPlan{Addresses: []capabilities.NetworkAddress{addr}}, nil
		}
	}
	return capabilities.AddressPlan{}, errors.New("no address is free to dedicate")
}

// Release implements capabilities.AddressAllocation.
func (a *Addresses) Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	if a.Err != nil {
		return nil, a.Err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, addr := range a.addresses {
		if addr.Owner == owner {
			addr.Owner, addr.Role = "", capabilities.AddressDedicated
			a.addresses[i] = addr
		}
	}
	return nil, nil
}

// Bridges is a fake of network.bridges.
type Bridges struct {
	// Err, when set, is what every call answers.
	Err error
	// NoUplink says the server has no interface to bridge onto the local
	// network, as when Racksail configures none with the default route:
	// a new lan bridge is refused.
	NoUplink bool

	mu      sync.Mutex
	bridges []capabilities.NetworkBridge
	// apart is the scope a separate bridge is kept for, by its ID.
	apart map[store.ID]store.Scope
	// next numbers the next bridge, never one a bridge had before, so a
	// bridge made after another went never takes a name or subnet still
	// in use.
	next int
}

var (
	_ capabilities.BridgeAllocation = (*Bridges)(nil)
	_ capabilities.BridgeLeaver     = (*Bridges)(nil)
	_ capabilities.LANUplinks       = (*Bridges)(nil)
)

// errNoUplink is the fake's refusal of a lan bridge while NoUplink is set.
var errNoUplink = errors.New("the server has no interface to bridge onto the local network")

// NewBridges returns a fake without bridges.
func NewBridges() *Bridges { return &Bridges{} }

// LANUplink implements capabilities.LANUplinks: eth0 unless another
// interface is named, and none while NoUplink is set, but for one a lan
// bridge has already.
func (b *Bridges) LANUplink(ctx context.Context, rd store.Reader, uplink string) (string, bool, error) {
	if b.Err != nil {
		return "", false, b.Err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lanUplink(uplink)
}

func (b *Bridges) lanUplink(uplink string) (string, bool, error) {
	if uplink == "" {
		uplink = "eth0"
	}
	if !b.NoUplink {
		return uplink, true, nil
	}
	for _, br := range b.bridges {
		if br.Mode == capabilities.BridgeLAN && br.Uplink == uplink {
			return uplink, true, nil
		}
	}
	return "", false, nil
}

// Bridges implements capabilities.BridgeAllocation.
func (b *Bridges) Bridges(ctx context.Context, rd store.Reader) ([]capabilities.NetworkBridge, error) {
	if b.Err != nil {
		return nil, b.Err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.bridges), nil
}

// Ensure implements capabilities.BridgeAllocation: owners asking for the
// same mode and uplink share a bridge, and a separate one is shared only
// by the owners of one account or reseller.
func (b *Bridges) Ensure(ctx context.Context, rd store.Reader, req capabilities.BridgeRequest) (capabilities.BridgePlan, error) {
	if b.Err != nil {
		return capabilities.BridgePlan{}, b.Err
	}
	if err := req.Owner.Validate(); err != nil {
		return capabilities.BridgePlan{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	uplink := req.Uplink
	if req.Mode == capabilities.BridgeLAN {
		var ok bool
		if uplink, ok, _ = b.lanUplink(uplink); !ok {
			return capabilities.BridgePlan{}, errNoUplink
		}
	}
	var scope store.Scope
	if req.Separate && req.Owner.Scope.Level != store.ScopeServer {
		if req.Mode == capabilities.BridgeLAN {
			return capabilities.BridgePlan{}, errors.New("a bridge on the local network can't be kept apart for one account")
		}
		scope = req.Owner.Scope
	}
	for i, br := range b.bridges {
		if br.Mode == req.Mode && br.Uplink == uplink && b.apart[br.ID] == scope {
			if !slices.Contains(br.Users, req.Owner.ID) {
				br.Users = append(br.Users, req.Owner.ID)
				b.bridges[i] = br
			}
			return capabilities.BridgePlan{Bridge: br}, nil
		}
	}
	switch req.Mode {
	case capabilities.BridgeLAN, capabilities.BridgeNAT, capabilities.BridgeIsolated:
	default:
		return capabilities.BridgePlan{}, fmt.Errorf("bridge mode %q", req.Mode)
	}
	// Subnets come from 10.64.0.0/10, a /24 for each bridge.
	if b.next >= 64*256 {
		return capabilities.BridgePlan{}, errors.New("the fake made every bridge it has subnets for")
	}
	n := b.next
	b.next++
	br := capabilities.NetworkBridge{
		ID: store.NewID("br"), Name: fmt.Sprintf("rsbr%d", n), Mode: req.Mode, Uplink: uplink, Users: []store.ID{req.Owner.ID},
	}
	if scope != (store.Scope{}) {
		if b.apart == nil {
			b.apart = map[store.ID]store.Scope{}
		}
		b.apart[br.ID] = scope
	}
	switch req.Mode {
	case capabilities.BridgeNAT, capabilities.BridgeIsolated:
		// Its DHCP server hands out the upper half of the network, as the
		// network module's does, and the lower half is for fixed addresses.
		network := [4]byte{10, byte(64 + n/256), byte(n % 256), 0}
		br.Subnets = []netip.Prefix{netip.PrefixFrom(netip.AddrFrom4(network), 24)}
		first, last := network, network
		first[3], last[3] = 128, 254
		br.Leases = []capabilities.AddressRange{{First: netip.AddrFrom4(first), Last: netip.AddrFrom4(last)}}
		if req.IPv6 {
			br.Subnets = append(br.Subnets, netip.MustParsePrefix(fmt.Sprintf("fd00:64:%x::/64", n)))
		}
	}
	b.bridges = append(b.bridges, br)
	return capabilities.BridgePlan{Bridge: br}, nil
}

// Release implements capabilities.BridgeAllocation.
func (b *Bridges) Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	if b.Err != nil {
		return nil, b.Err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	kept := b.bridges[:0]
	for _, br := range b.bridges {
		br.Users = slices.DeleteFunc(br.Users, func(id store.ID) bool { return id == owner })
		if len(br.Users) > 0 {
			kept = append(kept, br)
		}
	}
	b.bridges = kept
	return nil, nil
}

// Leave implements capabilities.BridgeLeaver.
func (b *Bridges) Leave(ctx context.Context, rd store.Reader, owner, bridge store.ID) ([]changeset.Change, error) {
	if b.Err != nil {
		return nil, b.Err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	kept := b.bridges[:0]
	for _, br := range b.bridges {
		if br.ID == bridge {
			br.Users = slices.DeleteFunc(br.Users, func(id store.ID) bool { return id == owner })
		}
		if len(br.Users) > 0 {
			kept = append(kept, br)
		}
	}
	b.bridges = kept
	return nil, nil
}

// Firewall is a fake of network.firewall.
type Firewall struct {
	// Err, when set, is what every call answers.
	Err error

	mu       sync.Mutex
	openings map[store.ID][]capabilities.FirewallOpening
	routes   map[store.ID][]capabilities.FirewallRoute
}

var (
	_ capabilities.FirewallOpenings    = (*Firewall)(nil)
	_ capabilities.AllFirewallOpenings = (*Firewall)(nil)
)

// AllOpenings implements capabilities.AllFirewallOpenings.
func (f *Firewall) AllOpenings(ctx context.Context, rd store.Reader) (map[store.ID][]capabilities.FirewallOpening, error) {
	if f.Err != nil {
		return nil, f.Err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[store.ID][]capabilities.FirewallOpening, len(f.openings))
	for owner, list := range f.openings {
		out[owner] = slices.Clone(list)
	}
	return out, nil
}

// NewFirewall returns a fake with nothing open.
func NewFirewall() *Firewall {
	return &Firewall{openings: map[store.ID][]capabilities.FirewallOpening{}, routes: map[store.ID][]capabilities.FirewallRoute{}}
}

// Open implements capabilities.FirewallOpenings.
func (f *Firewall) Open(ctx context.Context, rd store.Reader, req capabilities.OpeningsRequest) ([]changeset.Change, error) {
	if f.Err != nil {
		return nil, f.Err
	}
	if err := req.Owner.Validate(); err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, o := range req.Openings {
		switch {
		case o.Name == "" || names[o.Name]:
			return nil, fmt.Errorf("the openings of %s need names of their own", req.Owner.ID)
		case o.Protocol != "tcp" && o.Protocol != "udp":
			return nil, fmt.Errorf("opening %s: protocol %q", o.Name, o.Protocol)
		case o.Port == 0 || o.ToPort != 0 && o.ToPort < o.Port:
			return nil, fmt.Errorf("opening %s: ports %d to %d", o.Name, o.Port, o.ToPort)
		}
		names[o.Name] = true
	}
	ifaces := map[string]bool{}
	for _, r := range req.Routes {
		if r.Interface == "" || ifaces[r.Interface] || len(r.Networks) == 0 {
			return nil, fmt.Errorf("the routes of %s need interfaces of their own and networks", req.Owner.ID)
		}
		ifaces[r.Interface] = true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(req.Openings) == 0 {
		delete(f.openings, req.Owner.ID)
	} else {
		f.openings[req.Owner.ID] = slices.Clone(req.Openings)
	}
	if len(req.Routes) == 0 {
		delete(f.routes, req.Owner.ID)
	} else {
		f.routes[req.Owner.ID] = slices.Clone(req.Routes)
	}
	return nil, nil
}

// Close implements capabilities.FirewallOpenings.
func (f *Firewall) Close(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	if f.Err != nil {
		return nil, f.Err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.openings, owner)
	delete(f.routes, owner)
	return nil, nil
}

// Openings implements capabilities.FirewallOpenings.
func (f *Firewall) Openings(ctx context.Context, rd store.Reader, owner store.ID) ([]capabilities.FirewallOpening, error) {
	if f.Err != nil {
		return nil, f.Err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.openings[owner]), nil
}

// Routes lists what an owner routes through the server.
func (f *Firewall) Routes(owner store.ID) []capabilities.FirewallRoute {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.routes[owner])
}

// Opened reports whether anything has a port open for a protocol.
func (f *Firewall) Opened(protocol string, port uint16) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, list := range f.openings {
		for _, o := range list {
			last := o.ToPort
			if last == 0 {
				last = o.Port
			}
			if o.Protocol == protocol && port >= o.Port && port <= last {
				return true
			}
		}
	}
	return false
}
