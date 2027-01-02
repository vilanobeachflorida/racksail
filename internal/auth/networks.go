package auth

import (
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"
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
// it; an IPv4 address has none, nor has the server's own ::1, and wide isn't
// valid then. An address that doesn't read has neither.
func Networks(ip string) (near, wide netip.Prefix) {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return netip.Prefix{}, netip.Prefix{}
	}
	addr = addr.Unmap().WithZone("")
	if addr.Is4() || addr.IsLoopback() {
		return netip.PrefixFrom(addr, addr.BitLen()), netip.Prefix{}
	}
	near, _ = addr.Prefix(64)
	wide, _ = addr.Prefix(48)
	return near, wide
}

// Places are how many of something the panel gives people it doesn't know at
// once, such as connections: so many for one address, and so many in all.
// When none is left for the next one, somebody the panel waits for has to go,
// so nobody keeps others out by taking their time.
type Places struct {
	each, all int

	mu   sync.Mutex
	held map[*Place]struct{}
	by   map[netip.Prefix]*network
	// ending are how many lost their place and aren't gone yet.
	ending int
}

// network is one that places count for: how many it may have, and has, and
// how many of those who lost theirs aren't gone yet.
type network struct {
	prefix             netip.Prefix
	may, taken, ending int
}

// Place is one of them.
type Place struct {
	of *Places
	in []*network
	// end has whoever has the place go, now or as soon as they can, and ending
	// says that they had to.
	end    func(now bool)
	ending bool
	// idle is since when the panel waits for them, and nil while it is busy
	// for them.
	idle atomic.Pointer[time.Time]
}

// NewPlaces returns places none of which is taken.
func NewPlaces(each, all int) *Places {
	return &Places{each: each, all: all, held: map[*Place]struct{}{}, by: map[netip.Prefix]*network{}}
}

// Take takes a place for an address. When there is none left, in all or for
// the address, whoever the panel has waited for the longest loses theirs.
// Their end is called then, which mustn't wait for anything, and may come
// when they are just gone. Until they leave they still have what the place
// was for, so no more may lose theirs at once than there are places, and once
// it is half as many, the next ones have to go now rather than soon: whoever
// takes their time over that keeps nobody out. Take reports false when it is
// as many, and when the panel is busy for everyone who has a place.
func (p *Places) Take(ip string, end func(now bool)) (*Place, bool) {
	p.mu.Lock()
	at := &Place{of: p, in: p.networks(ip), end: end}
	var full *network
	if i := slices.IndexFunc(at.in, func(n *network) bool { return n.taken >= n.may }); i >= 0 {
		full = at.in[i]
	}
	var slow *Place
	var now bool
	if full != nil || len(p.held) >= p.all {
		if p.ending < p.all && (full == nil || full.ending < full.may) {
			slow = p.slowest(full)
		}
		if slow == nil {
			p.mu.Unlock()
			return nil, false
		}
		delete(p.held, slow)
		slow.count(-1, 1)
		now = p.ending > p.all/2 || slices.ContainsFunc(slow.in, func(n *network) bool { return n.ending > n.may/2 })
	}
	p.held[at] = struct{}{}
	for _, n := range at.in {
		n.taken++
		p.by[n.prefix] = n
	}
	p.mu.Unlock()
	if slow != nil {
		slow.end(now)
	}
	return at, true
}

// networks are those the places of an address count for, the smallest first.
// p.mu must be held.
func (p *Places) networks(ip string) []*network {
	near, wide := Networks(ip)
	find := func(prefix netip.Prefix, may int) *network {
		if n := p.by[prefix]; n != nil {
			return n
		}
		return &network{prefix: prefix, may: may}
	}
	if near.Addr().IsLoopback() {
		// A tunnel or a proxy on the server speaks for many.
		return []*network{find(near, p.each*WideShare/2)}
	}
	in := []*network{find(near, p.each)}
	if wide.IsValid() {
		in = append(in, find(wide, p.each*WideShare/2))
	}
	return in
}

// modestShare is how much of what it may have a network can take without
// losing it any sooner than others do: what a browser needs to open the
// panel, and more.
const modestShare = 0.25

// slowest returns the place of whoever the panel has waited for the longest,
// in a network or, without one, anywhere. For those whose network has more
// than a modest share, the time counts for as much more. It returns nil when
// the panel waits for nobody. p.mu must be held.
func (p *Places) slowest(in *network) *Place {
	now := time.Now()
	var out *Place
	var longest float64
	for at := range p.held {
		since := at.idle.Load()
		if since == nil || in != nil && !slices.Contains(at.in, in) {
			continue
		}
		share := modestShare
		for _, n := range at.in {
			share = max(share, float64(n.taken)/float64(n.may))
		}
		if waited := share * now.Sub(*since).Seconds(); out == nil || waited > longest {
			out, longest = at, waited
		}
	}
	return out
}

// count changes how many its networks have, and how many of those who lost
// their place aren't gone. The places' mu must be held.
func (at *Place) count(taken, ending int) {
	at.ending = ending > 0
	at.of.ending += ending
	for _, n := range at.in {
		n.taken += taken
		if n.ending += ending; n.taken == 0 && n.ending == 0 {
			delete(at.of.by, n.prefix)
		}
	}
}

// Taken is how many places are taken.
func (p *Places) Taken() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.held)
}

// Idle says since when the panel waits for whoever has the place, and Busy
// that it has something to do for them, as it has at first.
func (at *Place) Idle(since time.Time) { at.idle.Store(&since) }
func (at *Place) Busy()                { at.idle.Store(nil) }

// Leave gives the place back, or says that whoever lost it is gone.
func (at *Place) Leave() {
	at.of.mu.Lock()
	defer at.of.mu.Unlock()
	if _, ok := at.of.held[at]; ok {
		delete(at.of.held, at)
		at.count(-1, 0)
	} else if at.ending {
		at.count(0, -1)
	}
}
