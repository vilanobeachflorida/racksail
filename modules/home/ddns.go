package home

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"slices"
)

// ErrCarrierNAT means the address the internet sees is in the shared range
// carriers use for their own NAT, so nothing outside can reach the home
// network through it and dynamic DNS can't help.
var ErrCarrierNAT = errors.New("the internet connection is behind carrier-grade NAT")

var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")

// ParsePublicIP reads the answer of an address echo service: one address
// and nothing else. want is 4 or 6, the family that was asked for.
func ParsePublicIP(body []byte, want int) (netip.Addr, error) {
	body = bytes.TrimSpace(body)
	if len(body) == 0 || len(body) > 64 {
		return netip.Addr{}, errors.New("the address service gave no usable answer")
	}
	addr, err := netip.ParseAddr(string(body))
	if err != nil {
		return netip.Addr{}, fmt.Errorf("the address service answered %q: %w", body, err)
	}
	addr = addr.Unmap()
	if addr.Zone() != "" {
		return netip.Addr{}, fmt.Errorf("the address service answered a scoped address %s", addr)
	}
	switch {
	case want == 4 && !addr.Is4(), want == 6 && !addr.Is6():
		return netip.Addr{}, fmt.Errorf("asked for an IPv%d address, got %s", want, addr)
	case carrierNAT.Contains(addr):
		return addr, ErrCarrierNAT
	case !addr.IsGlobalUnicast() || addr.IsPrivate():
		return netip.Addr{}, fmt.Errorf("%s is not a public address", addr)
	}
	return addr, nil
}

// DDNSChanges compares the addresses a name points at with those seen now
// and says which to add and which to remove. Families that weren't seen
// are left alone, so an IPv6 outage doesn't delete the AAAA record.
func DDNSChanges(current, seen []netip.Addr) (add, remove []netip.Addr) {
	seenFamily := map[bool]bool{}
	for _, a := range seen {
		seenFamily[a.Is4()] = true
		if !slices.Contains(current, a) {
			add = append(add, a)
		}
	}
	for _, a := range current {
		if seenFamily[a.Is4()] && !slices.Contains(seen, a) {
			remove = append(remove, a)
		}
	}
	return add, remove
}
