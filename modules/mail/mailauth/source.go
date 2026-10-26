package mailauth

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"

	"github.com/vilanobeachflorida/racksail/internal/hooks"
)

// sharedSpace is what isn't the internet though not private either:
// carrier-grade NAT and "this network".
var sharedSpace = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("0.0.0.0/8")}

// Resolver finds the addresses of a name; net.DefaultResolver's
// LookupNetIP when nil.
type Resolver func(ctx context.Context, host string) ([]netip.Addr, error)

// SourceAddress resolves the host of a server mail is copied from, when
// the copy connects, and checks every address it has: never this server,
// by hooks.SourceAddress against own, its addresses, nor a private
// network unless private allows one. The copy connects to the address
// returned, which a second lookup can't change.
func SourceAddress(ctx context.Context, host string, private bool, own []netip.Addr, lookup Resolver) (netip.Addr, error) {
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{a}
	} else {
		if lookup == nil {
			lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
				return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			}
		}
		if addrs, err = lookup(ctx, host); err != nil {
			return netip.Addr{}, fmt.Errorf("looking up %s: %w", host, err)
		}
	}
	if len(addrs) == 0 {
		return netip.Addr{}, fmt.Errorf("%s has no address", host)
	}
	// Every address must do, or a name could lead elsewhere the next time.
	for _, a := range addrs {
		a = a.Unmap().WithZone("")
		if err := hooks.SourceAddress(a, own); err != nil {
			return netip.Addr{}, err
		}
		if !private && (a.IsPrivate() || inShared(a)) {
			return netip.Addr{}, fmt.Errorf("%s is on a private network, which only the server's admins may copy from", a)
		}
	}
	return addrs[0].Unmap().WithZone(""), nil
}

func inShared(a netip.Addr) bool {
	for _, p := range sharedSpace {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// OwnAddresses are this server's addresses, which a copy never connects to.
func OwnAddresses() ([]netip.Addr, error) {
	list, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, a := range list {
		if p, err := netip.ParsePrefix(a.String()); err == nil {
			out = append(out, p.Addr().Unmap())
		}
	}
	if len(out) == 0 {
		return nil, errors.New("the server has no addresses")
	}
	return out, nil
}
