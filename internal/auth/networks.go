package auth

import (
	"net/netip"
	"sync"
)

// WideShare is how many times the limit of its near network the wide one of
// an address gets: several customers of a provider may share that.
const WideShare = 8

// Networks are what the requests of someone who isn't signed in are counted
// by, where the panel limits them: the addresses they can take as they like
// count as one.
//
// Near is an IPv4 address by itself, and the /64 of an IPv6 address, which
// one machine usually has for itself. Wide is the /48 of an IPv6 address,
// the most one customer of a provider usually gets, with 65,536 near ones in
// it; an IPv4 address has none, and wide isn't valid then. An address that
// doesn't read has neither.
func Networks(ip string) (near, wide netip.Prefix) {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return netip.Prefix{}, netip.Prefix{}
	}
	addr = addr.Unmap().WithZone("")
	if addr.Is4() {
		return netip.PrefixFrom(addr, 32), netip.Prefix{}
	}
	near, _ = addr.Prefix(64)
	wide, _ = addr.Prefix(48)
	return near, wide
}

// Places are how many of something the panel gives people it doesn't know at
// once, such as connections: so many for one address, and so many in all. An
// address gets the fewer the more are taken, and one as long as there is
// any, so a handful that take all they can get don't leave the next one
// without.
type Places struct {
	each, all int

	mu    sync.Mutex
	taken int
	by    map[netip.Prefix]int
}

// NewPlaces returns places none of which is taken.
func NewPlaces(each, all int) *Places {
	return &Places{each: each, all: all, by: map[netip.Prefix]int{}}
}

// Take takes a place for an address and returns what gives it back, which
// does so once however often it is called. It reports false when there is no
// place for the address.
func (p *Places) Take(ip string) (leave func(), ok bool) {
	near, wide := Networks(ip)
	p.mu.Lock()
	defer p.mu.Unlock()
	// Its share of what is left, rounded up.
	share := (p.each*(p.all-p.taken) + p.all - 1) / p.all
	if near.Addr().IsLoopback() {
		// A tunnel or a proxy on the server speaks for many.
		share *= WideShare / 2
	}
	if p.by[near] >= share || wide.IsValid() && p.by[wide] >= share*WideShare/2 {
		return nil, false
	}
	p.count(near, wide, 1)
	return sync.OnceFunc(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.count(near, wide, -1)
	}), true
}

// Taken is how many places are taken.
func (p *Places) Taken() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.taken
}

// count adds n to what is taken; p.mu must be held.
func (p *Places) count(near, wide netip.Prefix, n int) {
	p.taken += n
	networks := []netip.Prefix{near}
	if wide.IsValid() {
		networks = append(networks, wide)
	}
	for _, network := range networks {
		if p.by[network] += n; p.by[network] <= 0 {
			delete(p.by, network)
		}
	}
}
