package network

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Once Racksail configures an interface, its file wins over the one that
// configured it before, so the interface would lose whatever that file gave
// it. Taking an interface over therefore starts from what it has: its
// static addresses become Racksail's to configure, and its gateways and
// routes are recorded, in the same change set, where the preview shows
// them. Addresses and routes DHCP and router advertisements give come back
// the same way, as long as the interface asks for them.

// errNoNetworkState says the server's interfaces couldn't be read to take
// one over.
var errNoNetworkState = errors.New("network: the server's interfaces couldn't be read")

// adoption is what taking an interface over adds to a change set.
type adoption struct {
	rd      store.Reader
	state   agent.NetworkState
	cfg     *netConfig
	changes []changeset.Change
	// planned are the addresses and routes the change set has, those the
	// takeover added included, so nothing is recorded twice.
	addresses map[string]bool
	routes    map[string]bool
}

// readNetwork reads the server's interfaces and routes as they are.
func (m *Module) readNetwork(ctx context.Context) (agent.NetworkState, error) {
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return agent.NetworkState{}, errNoServices
	}
	state, err := agent.GetNetworkState.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return agent.NetworkState{}, fmt.Errorf("%w: %w", errNoNetworkState, err)
	}
	return state, nil
}

// newAdoption reads what a takeover starts from: the server's interfaces
// and routes now, and the resources as the change set leaves them.
func (m *Module) newAdoption(ctx context.Context) (*adoption, error) {
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return nil, errNoServices
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		rd = svc.Store
	}
	state, err := m.readNetwork(ctx)
	if err != nil {
		return nil, err
	}
	cfg, err := loadConfig(ctx, rd)
	if err != nil {
		return nil, err
	}
	t := &adoption{rd: rd, state: state, cfg: cfg, addresses: map[string]bool{}, routes: map[string]bool{}}
	for _, r := range cfg.routes {
		t.routes[routeKey(r.Spec.Destination, r.Spec.Gateway, r.Spec.Source)] = true
	}
	return t, nil
}

// routeKey tells routes apart by where they go, through which gateway and
// for which source.
func routeKey(destination, gateway, source string) string {
	if gw, err := netip.ParseAddr(gateway); err == nil && (destination == "" || isDefault(destination)) {
		destination = defaultRoute(gw.Unmap().Is4())
	}
	return destination + " " + gateway + " " + source
}

// live returns the server's interface of that name.
func (t *adoption) live(name string) *system.Interface { return interfaceIn(t.state, name) }

// interfaceIn returns the interface of that name, or nil.
func interfaceIn(state agent.NetworkState, name string) *system.Interface {
	for i := range state.Interfaces {
		if state.Interfaces[i].Name == name {
			return &state.Interfaces[i]
		}
	}
	return nil
}

// dynamic reports which families of addresses DHCP or router
// advertisements gave an interface.
func dynamic(ifc *system.Interface) (v4, v6 bool) {
	for _, a := range ifc.Addresses {
		p, err := netip.ParsePrefix(a.CIDR)
		if err != nil || a.Scope != "global" || !a.Dynamic {
			continue
		}
		if p.Addr().Unmap().Is4() {
			v4 = true
		} else {
			v6 = true
		}
	}
	return v4, v6
}

// dhcpOf is what an interface asks DHCP for, by what it has from it now.
func dhcpOf(ifc *system.Interface) string {
	if v4, _ := dynamic(ifc); v4 {
		return DHCPv4
	}
	return DHCPNone
}

// adopt makes what the interface name has Racksail's, on onto: the
// interface itself, or the bond it becomes a port of. dhcp is what onto
// asks DHCP for, which an address from DHCP needs to come back.
func (t *adoption) adopt(name, onto, dhcp string) error {
	ifc := t.live(name)
	if ifc == nil {
		return nil
	}
	v4, v6 := dynamic(ifc)
	var prefixes []netip.Prefix
	static4 := t.hasStatic(onto, true)
	for _, a := range ifc.Addresses {
		p, err := netip.ParsePrefix(a.CIDR)
		if err != nil || a.Scope != "global" || p.Addr().IsLinkLocalUnicast() {
			continue
		}
		prefixes = append(prefixes, p)
		if a.Dynamic {
			continue
		}
		static4 = static4 || p.Addr().Unmap().Is4()
		if err := t.adoptAddress(p, onto); err != nil {
			return err
		}
	}
	// Without DHCP, nothing would give the address DHCP gave back.
	if v4 && dhcp != DHCPv4 && dhcp != DHCPBoth && !static4 {
		return ErrKeepDHCP.New("interface", name)
	}
	for _, r := range t.state.Routes {
		gw, err := netip.ParseAddr(r.Gateway)
		if err != nil || r.Interface != name || (r.Table != 0 && r.Table != mainTable) {
			continue
		}
		family4 := gw.Unmap().Is4()
		// DHCP and router advertisements give their gateways again.
		if (family4 && v4) || (!family4 && v6) {
			continue
		}
		dst := r.Destination
		if isDefault(dst) {
			dst = ""
		}
		key := routeKey(dst, gw.String(), "")
		if t.routes[key] {
			continue
		}
		onLink := family4 && !slices.ContainsFunc(prefixes, func(p netip.Prefix) bool { return p.Contains(gw.Unmap()) })
		spec := RouteSpec{Destination: dst, Gateway: gw.String(), Interface: onto, Metric: r.Metric, OnLink: onLink}
		raw, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		t.changes = append(t.changes, changeset.Change{Op: changeset.OpCreate, Kind: Route.Name(), Scope: store.ServerScope(), Spec: raw})
		t.routes[key] = true
	}
	return nil
}

// hasStatic reports whether Racksail configures an IPv4 address of its own
// on an interface, in the change set.
func (t *adoption) hasStatic(onto string, v4 bool) bool {
	for _, a := range t.cfg.addresses {
		if ip, err := netip.ParseAddr(a.Spec.Address); err == nil && !a.Spec.External && a.Spec.Interface == onto && ip.Unmap().Is4() == v4 {
			return true
		}
	}
	return false
}

// adoptAddress has Racksail configure an address on onto: the record of it
// stops being configured elsewhere, or one is made, shared when the server
// has no shared address of its family yet, and kept free otherwise.
func (t *adoption) adoptAddress(p netip.Prefix, onto string) error {
	ip := p.Addr().Unmap()
	if t.addresses[ip.String()] {
		return nil
	}
	t.addresses[ip.String()] = true
	for _, a := range t.cfg.addresses {
		have, err := netip.ParseAddr(a.Spec.Address)
		if err != nil || have.Unmap() != ip {
			continue
		}
		if !a.Spec.External && a.Spec.Interface == onto {
			return nil
		}
		spec := a.Spec
		spec.External, spec.Interface, spec.Prefix = false, onto, p.Bits()
		raw, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		t.changes = append(t.changes, changeset.Change{Op: changeset.OpUpdate, Kind: Address.Name(), ID: a.ID, Spec: raw, Revision: a.Revision})
		return nil
	}
	role := capabilities.AddressShared
	for _, a := range t.cfg.addresses {
		if have, err := netip.ParseAddr(a.Spec.Address); err == nil && a.Spec.Role == capabilities.AddressShared && have.Unmap().Is4() == ip.Is4() {
			role = capabilities.AddressReserved
		}
	}
	raw, err := json.Marshal(AddressSpec{Address: ip.String(), Prefix: p.Bits(), Interface: onto, Role: role})
	if err != nil {
		return err
	}
	t.changes = append(t.changes, changeset.Change{Op: changeset.OpCreate, Kind: Address.Name(), Scope: store.ServerScope(), Spec: raw})
	return nil
}

// configure takes over an interface Racksail doesn't configure yet, which
// something new is built on: it gets a resource of its own, asking DHCP
// for what it has from it now, and keeps its addresses and routes.
func (t *adoption) configure(name string) error {
	if t.cfg.iface(name) != nil {
		return nil
	}
	ifc := t.live(name)
	if ifc == nil {
		return ErrUplinkMissing.New("interface", name)
	}
	if ifc.Type != "ether" {
		return ErrCantTakeOver.New("interface", name, "type", ifc.Type)
	}
	spec := InterfaceSpec{Name: name, Type: TypeEthernet, DHCP: dhcpOf(ifc)}
	raw, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	t.changes = append(t.changes, changeset.Change{Op: changeset.OpCreate, Kind: Interface.Name(), Scope: store.ServerScope(), Spec: raw})
	t.cfg.ifaces = append(t.cfg.ifaces, &store.Object[InterfaceSpec, InterfaceStatus]{Spec: spec})
	return t.adopt(name, name, spec.DHCP)
}

// adoptForInterfaces takes over what new interfaces are made of: a card's
// own addresses and routes, a VLAN's parent, and the addresses and routes
// of a bond's cards, which move to the bond.
func (m *Module) adoptForInterfaces(ctx context.Context, c *hooks.Context) error {
	t, err := m.newAdoption(ctx)
	if err != nil {
		return err
	}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var spec InterfaceSpec
		if err := json.Unmarshal(ch.After, &spec); err != nil {
			return err
		}
		var from []string
		switch spec.Type {
		case TypeEthernet:
			name := spec.Name
			if spec.MAC != "" {
				for _, ifc := range t.state.Interfaces {
					if strings.EqualFold(ifc.MAC, spec.MAC) {
						name = ifc.Name
					}
				}
			}
			from = []string{name}
			err = t.adopt(name, spec.Name, spec.DHCP)
		case TypeVLAN:
			err = t.configure(spec.Parent)
		case TypeBond:
			from = spec.Members
			for _, member := range spec.Members {
				if err = t.adopt(member, spec.Name, spec.DHCP); err != nil {
					break
				}
			}
		}
		if err != nil {
			return err
		}
		// The DNS servers and domains the file it had named, unless the
		// change names its own.
		if len(from) > 0 && len(spec.DNS) == 0 && len(spec.Domains) == 0 {
			dns, domains, err := m.resolversOf(ctx, from)
			if err != nil {
				return err
			}
			if len(dns)+len(domains) > 0 {
				spec.DNS, spec.Domains = dns, domains
				raw, err := json.Marshal(spec)
				if err != nil {
					return err
				}
				c.ChangeSet.Changes[i].After = raw
			}
		}
	}
	return capabilities.Contribute(c.ChangeSet, t.changes)
}

// resolversOf asks the server which DNS servers and domains the files that
// configure the interfaces name, those of the first that names any.
func (m *Module) resolversOf(ctx context.Context, names []string) (dns, domains []string, err error) {
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return nil, nil, errNoServices
	}
	res, err := ReadLinkResolvers.Call(ctx, svc.Agent, LinkResolversInput{Interfaces: names}, agent.CallOptions{})
	if err != nil {
		return nil, nil, err
	}
	for _, name := range names {
		for _, l := range res.Links {
			if l.Interface == name {
				return l.DNS, l.Domains, nil
			}
		}
	}
	return nil, nil, nil
}

// adoptForBridges takes over the interface a bridge on the local network
// bridges: the interface gets a resource when Racksail doesn't configure it
// yet, its addresses and routes go on the bridge, and the bridge goes on
// with what the network knows the interface by, whether it is new or moves
// to another interface.
func (m *Module) adoptForBridges(ctx context.Context, c *hooks.Context) error {
	specs := map[int]BridgeSpec{}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		var spec, before BridgeSpec
		if err := json.Unmarshal(ch.After, &spec); err != nil {
			return err
		}
		if len(ch.Before) > 0 {
			if err := json.Unmarshal(ch.Before, &before); err != nil {
				return err
			}
			if spec.Mode == before.Mode && spec.Uplink == before.Uplink {
				continue
			}
			// What it had of the interface before goes with it.
			if spec.MAC == before.MAC && spec.IAID == before.IAID {
				spec.MAC, spec.IAID = "", 0
			}
		}
		specs[i] = spec
	}
	if len(specs) == 0 {
		return nil
	}
	t, err := m.newAdoption(ctx)
	if err != nil {
		return err
	}
	for _, i := range slices.Sorted(maps.Keys(specs)) {
		spec := specs[i]
		if spec.Mode == capabilities.BridgeLAN && spec.Uplink != "" {
			if err := t.configure(spec.Uplink); err != nil {
				return err
			}
			mac, iaid := identity(t.state, spec.Uplink)
			if spec.MAC == "" {
				spec.MAC = mac
			}
			if spec.IAID == 0 {
				spec.IAID = iaid
			}
		}
		raw, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		c.ChangeSet.Changes[i].After = raw
	}
	return capabilities.Contribute(c.ChangeSet, t.changes)
}

// identity is what the local network knows an interface by: its MAC
// address, and its number in what it asks DHCP servers. One that is in a
// bridge already doesn't ask itself; the bridge does.
func identity(state agent.NetworkState, name string) (mac string, iaid uint32) {
	ifc := interfaceIn(state, name)
	if ifc == nil {
		return "", 0
	}
	if hw, err := net.ParseMAC(ifc.MAC); err == nil && len(hw) == 6 {
		mac = hw.String()
	}
	iaid = ifc.IAID
	if bridge := interfaceIn(state, ifc.Master); iaid == 0 && bridge != nil {
		iaid = bridge.IAID
	}
	return mac, iaid
}
