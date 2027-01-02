package main

import (
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

const (
	// visitorsFor is how long after someone came from the internet the
	// panel counts as open to it. Programs that look for panels come by
	// every day.
	visitorsFor = 7 * 24 * time.Hour
	// visitorsEvery is how often it takes note of one.
	visitorsEvery = time.Hour
	// networksFor is how long it goes by the networks it found itself in.
	networksFor = time.Minute
)

// visitors knows whether people on the internet can open the panel, as they
// can when the server has an address there or a router passes the panel's
// port on: then a request came from a public address. Those of the networks
// the server is in don't count, as devices at home have a public IPv6
// address too. It starts over with the panel.
type visitors struct {
	now      func() time.Time
	networks func() []netip.Prefix

	mu sync.Mutex
	// first and last are when someone came first and most recently.
	first, last time.Time
	// own are the networks the server was in at looked.
	own    []netip.Prefix
	looked time.Time
}

func newVisitors() *visitors {
	return &visitors{now: time.Now, networks: ownNetworks}
}

// stranger reports whether an address is one on the internet, outside the
// networks the server is in.
func (v *visitors) stranger(addr netip.Addr) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.outside(addr, v.now())
}

// outside is stranger with v.mu held.
func (v *visitors) outside(addr netip.Addr, now time.Time) bool {
	if addr = addr.Unmap().WithZone(""); !system.PublicAddress(addr) {
		return false
	}
	if v.looked.IsZero() || now.Sub(v.looked) >= networksFor {
		v.own, v.looked = v.networks(), now
	}
	return !slices.ContainsFunc(v.own, func(n netip.Prefix) bool { return n.Contains(addr) })
}

// came takes note of the address a request came from.
func (v *visitors) came(ip string) {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.now()
	if !v.last.IsZero() && now.Sub(v.last) < visitorsEvery || !v.outside(addr, now) {
		return
	}
	if v.first.IsZero() || now.Sub(v.last) >= visitorsFor {
		v.first = now
	}
	v.last = now
}

// since says from when on people have come from the internet, and false when
// nobody has lately.
func (v *visitors) since() (time.Time, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.first, !v.last.IsZero() && v.now().Sub(v.last) < visitorsFor
}

// ownNetworks are the networks the server's addresses are in, as far as the
// other devices there are its people's too.
func ownNetworks() []netip.Prefix {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []netip.Prefix
	for _, i := range interfaces {
		addrs, err := i.Addrs()
		if err != nil {
			continue
		}
		var at []netip.Prefix
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			addr, ok := netip.AddrFromSlice(n.IP)
			bits, size := n.Mask.Size()
			if !ok || size == 0 {
				continue
			}
			// An IPv4 address may come as IPv6 writes it, with a mask of its
			// own length.
			if p := netip.PrefixFrom(addr.Unmap(), bits); p.IsValid() {
				at = append(at, p)
			}
		}
		out = append(out, networksOf(at)...)
	}
	return out
}

// networksOf are the server's own networks at an interface with these
// addresses. One with a public IPv4 address is at a provider's, whose other
// customers are its neighbors, in the same IPv6 network too at some. Only
// the server itself counts as its own there.
func networksOf(addrs []netip.Prefix) []netip.Prefix {
	atProvider := slices.ContainsFunc(addrs, func(p netip.Prefix) bool { return p.Addr().Is4() && system.PublicAddress(p.Addr()) })
	out := make([]netip.Prefix, len(addrs))
	for i, p := range addrs {
		if atProvider {
			p = netip.PrefixFrom(p.Addr(), p.Addr().BitLen())
		}
		out[i] = p.Masked()
	}
	return out
}
