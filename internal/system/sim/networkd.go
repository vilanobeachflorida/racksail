package sim

import (
	"fmt"
	"hash/fnv"
	"net"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// simulateNetworkd works out the interfaces and routes networkd gives the
// machine with Racksail's files: virtual devices from .netdev files, and
// for every interface the first .network file that matches it, by name,
// while interfaces no file of Racksail's matches keep what the installer
// configured.
func simulateNetworkd(files map[string][]byte) ([]system.Interface, []system.Route) {
	base, baseRoutes := baseNetwork()
	parsed := map[string]system.UnitFile{}
	names := make([]string, 0, len(files))
	for name, data := range files {
		u, err := system.ParseUnitFile(data)
		if err != nil {
			continue
		}
		parsed[name] = u
		names = append(names, name)
	}
	slices.Sort(names)

	ifaces := make([]system.Interface, 0, len(base)+len(files))
	next := 1
	for _, ifc := range base {
		ifc.Addresses = slices.Clone(ifc.Addresses)
		ifaces = append(ifaces, ifc)
		next = max(next, ifc.Index+1)
	}
	for _, name := range names {
		if !strings.HasSuffix(name, ".netdev") {
			continue
		}
		u := parsed[name]
		dev, kind := value(u, "NetDev", "Name"), value(u, "NetDev", "Kind")
		if dev == "" || slices.ContainsFunc(ifaces, func(i system.Interface) bool { return i.Name == dev }) {
			continue
		}
		typ := kind
		if kind == "dummy" {
			typ = "other"
		}
		mtu := 1500
		if v, err := strconv.Atoi(value(u, "NetDev", "MTUBytes")); err == nil {
			mtu = v
		}
		ifaces = append(ifaces, system.Interface{
			Name: dev, Index: next, MAC: firstOf(value(u, "NetDev", "MACAddress"), generatedMAC(dev)), MTU: mtu, Type: typ, Up: true, SetupState: "unmanaged",
		})
		next++
	}

	var routes []system.Route
	for i := range ifaces {
		ifc := &ifaces[i]
		file := ""
		for _, name := range names {
			if strings.HasSuffix(name, ".network") && matches(parsed[name], *ifc) {
				file = name
				break
			}
		}
		if file == "" {
			for _, r := range baseRoutes {
				if r.Interface == ifc.Name {
					routes = append(routes, r)
				}
			}
			continue
		}
		u := parsed[file]
		baseAddrs := baseAddresses(base, ifc.Name)
		ifc.NetworkFile, ifc.SetupState = path.Join(system.NetworkdDir, file), "configured"
		ifc.Master = ""
		if mtu, err := strconv.Atoi(value(u, "Link", "MTUBytes")); err == nil {
			ifc.MTU = mtu
		}
		if master := firstOf(value(u, "Network", "Bond"), value(u, "Network", "Bridge")); master != "" {
			// An interface in a bond or bridge carries no addresses itself.
			ifc.Master, ifc.Addresses = master, nil
			continue
		}
		ifc.Addresses = nil
		dhcp := value(u, "Network", "DHCP")
		ifc.IAID = 0
		if dhcp == "yes" || dhcp == "ipv4" {
			ifc.IAID = generatedIAID(ifc.Name)
			if v, err := strconv.ParseUint(value(u, "DHCPv4", "IAID"), 10, 32); err == nil {
				ifc.IAID = uint32(v)
			}
		}
		acceptRA := value(u, "Network", "IPv6AcceptRA") != "no"
		var static6 bool
		for _, a := range values(u, "Network", "Address") {
			p, err := netip.ParsePrefix(a)
			if err != nil {
				continue
			}
			ifc.Addresses = append(ifc.Addresses, system.Address{CIDR: p.String(), Scope: "global"})
			routes = append(routes, connected(p, ifc.Name))
			static6 = static6 || p.Addr().Is6()
		}
		// A lease is what the installer's configuration got for the same
		// interface, or for the first port of a bond or bridge. A DHCP
		// server tells who asks by the MAC address and the number, so
		// whatever asks with others gets another address.
		lease, same := baseAddrs, true
		if len(lease) == 0 {
			port := firstPort(ifaces, ifc.Name)
			lease = baseAddresses(base, port)
			same = ifc.IAID == generatedIAID(port) && slices.ContainsFunc(base, func(i system.Interface) bool { return i.Name == port && i.MAC == ifc.MAC })
		}
		for _, a := range lease {
			p, err := netip.ParsePrefix(a.CIDR)
			if err != nil || a.Scope != "global" {
				continue
			}
			if p.Addr().Is4() && !same {
				p = netip.PrefixFrom(anotherAddress(p), p.Bits())
			}
			v4 := p.Addr().Is4()
			if slices.ContainsFunc(ifc.Addresses, func(a system.Address) bool { return a.CIDR == p.String() }) {
				continue
			}
			// A static IPv6 address stands for what router advertisements
			// would give, which the simulation doesn't tell apart.
			if (v4 && (dhcp == "yes" || dhcp == "ipv4")) || (!v4 && !static6 && (dhcp == "yes" || dhcp == "ipv6" || acceptRA)) {
				ifc.Addresses = append(ifc.Addresses, system.Address{CIDR: p.String(), Scope: "global", Dynamic: true})
				routes = append(routes, connected(p, ifc.Name))
				if gw := baseGateway(baseRoutes, v4); gw != "" {
					metric := 100
					if !v4 {
						metric = 1024
					}
					routes = append(routes, system.Route{Destination: defaultDestination(v4), Gateway: gw, Interface: ifc.Name, Metric: metric})
				}
			}
		}
		if ll, ok := linkLocal(ifc.MAC); ok {
			ifc.Addresses = append(ifc.Addresses, system.Address{CIDR: ll, Scope: "link"})
		}
		for _, gw := range values(u, "Network", "Gateway") {
			addr, err := netip.ParseAddr(gw)
			if err != nil {
				continue
			}
			metric := 0
			if addr.Is6() {
				metric = 1024
			}
			routes = append(routes, system.Route{Destination: defaultDestination(addr.Is4()), Gateway: addr.String(), Interface: ifc.Name, Metric: metric})
		}
		for _, sec := range u.Sections {
			if sec.Name != "Route" {
				continue
			}
			r := system.Route{Interface: ifc.Name}
			for _, e := range sec.Entries {
				switch e.Key {
				case "Destination":
					r.Destination = e.Value
				case "Gateway":
					r.Gateway = e.Value
				case "Metric":
					r.Metric, _ = strconv.Atoi(e.Value)
				case "Table":
					r.Table, _ = strconv.Atoi(e.Value)
				}
			}
			if r.Destination != "" {
				routes = append(routes, r)
			}
		}
	}
	// Bonds, bridges and VLANs have a link while what they're built on has
	// one.
	for i := range ifaces {
		ifc := &ifaces[i]
		switch ifc.Type {
		case "bond", "bridge":
			ifc.Carrier, ifc.SpeedMbps = false, 0
			for _, port := range ifaces {
				if port.Master == ifc.Name && port.Carrier {
					ifc.Carrier = true
					if ifc.Type == "bond" {
						ifc.SpeedMbps += port.SpeedMbps
					} else {
						ifc.SpeedMbps = max(ifc.SpeedMbps, port.SpeedMbps)
					}
				}
			}
		case "vlan":
			parent := vlanParent(parsed, names, ifaces, ifc.Name)
			for _, p := range ifaces {
				if p.Name == parent {
					ifc.Carrier, ifc.SpeedMbps = p.Carrier, p.SpeedMbps
				}
			}
		}
	}
	return ifaces, routes
}

// value is the last value of a key in a section, as systemd reads it.
func value(u system.UnitFile, section, key string) string {
	v := values(u, section, key)
	if len(v) == 0 {
		return ""
	}
	return v[len(v)-1]
}

func values(u system.UnitFile, section, key string) []string {
	var out []string
	for _, sec := range u.Sections {
		if sec.Name != section {
			continue
		}
		for _, e := range sec.Entries {
			if e.Key == key {
				out = append(out, e.Value)
			}
		}
	}
	return out
}

func firstOf(list ...string) string {
	for _, s := range list {
		if s != "" {
			return s
		}
	}
	return ""
}

// matches reports whether a .network file's [Match] selects an interface.
func matches(u system.UnitFile, ifc system.Interface) bool {
	names := values(u, "Match", "Name")
	macs := values(u, "Match", "MACAddress")
	if len(names) == 0 && len(macs) == 0 {
		return false
	}
	for _, n := range names {
		found := false
		for _, glob := range strings.Fields(n) {
			if ok, _ := path.Match(glob, ifc.Name); ok {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	for _, m := range macs {
		if !slices.Contains(strings.Fields(m), ifc.MAC) {
			return false
		}
	}
	// "!*" is an interface of no kind, which network cards are.
	return value(u, "Match", "Kind") == "" || ifc.Type == "ether"
}

func baseAddresses(base []system.Interface, name string) []system.Address {
	for _, ifc := range base {
		if ifc.Name == name {
			return ifc.Addresses
		}
	}
	return nil
}

// firstPort is the first interface that is a port of a bond or bridge.
func firstPort(ifaces []system.Interface, master string) string {
	for _, ifc := range ifaces {
		if ifc.Master == master {
			return ifc.Name
		}
	}
	return ""
}

func vlanParent(parsed map[string]system.UnitFile, names []string, ifaces []system.Interface, vlan string) string {
	for _, name := range names {
		if !strings.HasSuffix(name, ".network") || !slices.Contains(values(parsed[name], "Network", "VLAN"), vlan) {
			continue
		}
		for _, ifc := range ifaces {
			if matches(parsed[name], ifc) {
				return ifc.Name
			}
		}
	}
	return ""
}

func baseGateway(routes []system.Route, v4 bool) string {
	for _, r := range routes {
		if r.Destination == defaultDestination(v4) && r.Gateway != "" {
			return r.Gateway
		}
	}
	return ""
}

func defaultDestination(v4 bool) string {
	if v4 {
		return "0.0.0.0/0"
	}
	return "::/0"
}

func connected(p netip.Prefix, ifc string) system.Route {
	metric := 0
	if p.Addr().Is6() {
		metric = 256
	}
	return system.Route{Destination: p.Masked().String(), Interface: ifc, Metric: metric}
}

// generatedMAC is the locally administered address a virtual device gets.
func generatedMAC(name string) string {
	h := fnv.New32a()
	h.Write([]byte(name))
	sum := h.Sum32()
	return fmt.Sprintf("2a:%02x:%02x:%02x:%02x:%02x", byte(sum>>24), byte(sum>>16), byte(sum>>8), byte(sum), byte(len(name)))
}

// generatedIAID is the number networkd makes of an interface's name to ask
// DHCP servers with.
func generatedIAID(name string) uint32 {
	h := fnv.New32a()
	h.Write([]byte(name))
	return h.Sum32()
}

// anotherAddress is what a DHCP server gives something it doesn't know, in
// the network of an address that is taken.
func anotherAddress(taken netip.Prefix) netip.Addr {
	a := taken.Addr().As4()
	a[3] ^= 0x80
	return netip.AddrFrom4(a)
}

// linkLocal is the IPv6 link-local address derived from a MAC address.
func linkLocal(mac string) (string, bool) {
	hw, err := net.ParseMAC(mac)
	if err != nil || len(hw) != 6 {
		return "", false
	}
	b := [16]byte{0xfe, 0x80}
	b[8], b[9], b[10], b[11], b[12] = hw[0]^0x02, hw[1], hw[2], 0xff, 0xfe
	b[13], b[14], b[15] = hw[3], hw[4], hw[5]
	return netip.PrefixFrom(netip.AddrFrom16(b), 64).String(), true
}
