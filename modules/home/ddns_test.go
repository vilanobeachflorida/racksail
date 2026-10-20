package home

import (
	"errors"
	"net/netip"
	"slices"
	"testing"
)

func TestParsePublicIP(t *testing.T) {
	for _, tc := range []struct {
		body string
		want int
		addr string
		err  error
		ok   bool
	}{
		{"203.0.113.7\n", 4, "203.0.113.7", nil, true},
		{"  2001:db8::1  ", 6, "2001:db8::1", nil, true},
		{"::ffff:198.51.100.2", 4, "198.51.100.2", nil, true},
		{"100.72.1.9", 4, "100.72.1.9", ErrCarrierNAT, false},
		{"192.168.1.10", 4, "", nil, false},
		{"127.0.0.1", 4, "", nil, false},
		{"fe80::1", 6, "", nil, false},
		{"203.0.113.7", 6, "", nil, false},
		{"<html>nope</html>", 4, "", nil, false},
		{"", 4, "", nil, false},
	} {
		addr, err := ParsePublicIP([]byte(tc.body), tc.want)
		if (err == nil) != tc.ok {
			t.Errorf("ParsePublicIP(%q) error = %v", tc.body, err)
			continue
		}
		if tc.err != nil && !errors.Is(err, tc.err) {
			t.Errorf("ParsePublicIP(%q) error = %v, want %v", tc.body, err, tc.err)
		}
		if tc.addr != "" && addr.String() != tc.addr {
			t.Errorf("ParsePublicIP(%q) = %s, want %s", tc.body, addr, tc.addr)
		}
	}
}

func TestDDNSChanges(t *testing.T) {
	a := netip.MustParseAddr
	current := []netip.Addr{a("203.0.113.7"), a("2001:db8::1")}

	add, remove := DDNSChanges(current, []netip.Addr{a("203.0.113.8")})
	if !slices.Equal(add, []netip.Addr{a("203.0.113.8")}) || !slices.Equal(remove, []netip.Addr{a("203.0.113.7")}) {
		t.Errorf("new IPv4 address: add %v, remove %v", add, remove)
	}

	add, remove = DDNSChanges(current, []netip.Addr{a("203.0.113.7"), a("2001:db8::1")})
	if len(add) != 0 || len(remove) != 0 {
		t.Errorf("nothing changed, yet add %v, remove %v", add, remove)
	}

	add, remove = DDNSChanges(nil, []netip.Addr{a("2001:db8::2")})
	if !slices.Equal(add, []netip.Addr{a("2001:db8::2")}) || len(remove) != 0 {
		t.Errorf("first update: add %v, remove %v", add, remove)
	}
}
