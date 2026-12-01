package home

import (
	"bytes"
	"errors"
	"net/netip"
	"slices"
	"strconv"
)

// errCarrierNAT means the address the internet sees is in the shared range
// carriers use for their own NAT, so nothing outside can reach the home
// network through it and dynamic DNS can't help.
var errCarrierNAT = errors.New("the internet connection is behind carrier-grade NAT")

var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")

// unreachable are the special-purpose ranges whose addresses the internet
// can't reach, from IANA's registries, beyond those netip already knows as
// private, loopback, link-local or multicast. A name pointing at one would
// lead nowhere.
var unreachable = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2002::/16"),
}

// documentation are the ranges set aside for examples. The simulated server
// is reached at them, so only its answers may carry them.
var documentation = []netip.Prefix{
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("2001:db8::/32"),
}

func inAny(prefixes []netip.Prefix, a netip.Addr) bool {
	return slices.ContainsFunc(prefixes, func(p netip.Prefix) bool { return p.Contains(a) })
}

// ParsePublicIP reads the answer of an address echo service: one address
// and nothing else. want is 4 or 6, the family that was asked for. An
// address the internet can't reach is refused, and one in carriers' own NAT
// range comes back with errCarrierNAT. Documentation addresses pass only
// with examples, as the simulated server answers with them. What it
// refuses comes with a code, so screens say why in the person's language.
func ParsePublicIP(body []byte, want int, examples bool) (netip.Addr, error) {
	body = bytes.TrimSpace(body)
	if len(body) == 0 || len(body) > 64 {
		return netip.Addr{}, ErrAddressUnusable.New()
	}
	addr, err := netip.ParseAddr(string(body))
	if err != nil {
		// What the service answered, a busy page say, isn't for the screen.
		return netip.Addr{}, ErrAddressUnusable.Wrap(err)
	}
	addr = addr.Unmap()
	switch {
	case want == 4 && !addr.Is4(), want == 6 && !addr.Is6():
		return netip.Addr{}, ErrAddressFamily.New("family", strconv.Itoa(want), "address", addr.String())
	case carrierNAT.Contains(addr):
		return addr, errCarrierNAT
	case addr.Zone() != "" || !addr.IsGlobalUnicast() || addr.IsPrivate() || inAny(unreachable, addr):
		return netip.Addr{}, ErrAddressPrivate.New("address", addr.String())
	case !examples && inAny(documentation, addr):
		return netip.Addr{}, ErrAddressExample.New("address", addr.String())
	}
	return addr, nil
}
