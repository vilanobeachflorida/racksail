package linux

import (
	"errors"
	"net"
	"net/netip"
	"testing"
)

// Downloads reach public addresses only, and not the server's own public
// ones, whose services the firewall may keep from everyone else.
func TestOwnAddress(t *testing.T) {
	list := func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: net.ParseIP("203.0.113.10"), Mask: net.CIDRMask(24, 32)},
			&net.IPNet{IP: net.ParseIP("2001:db8::10"), Mask: net.CIDRMask(64, 128)},
		}, nil
	}
	for addr, want := range map[string]bool{"203.0.113.10": true, "::ffff:203.0.113.10": true, "2001:db8::10": true, "203.0.113.11": false} {
		if got := ownAddress(netip.MustParseAddr(addr), list); got != want {
			t.Errorf("ownAddress(%s) = %v", addr, got)
		}
	}
	if !ownAddress(netip.MustParseAddr("198.51.100.1"), func() ([]net.Addr, error) { return nil, errors.New("no interfaces") }) {
		t.Error("an address counts as public while the server's own can't be listed")
	}
	if err := publicOnly("tcp", "10.0.0.1:443", nil); !errors.Is(err, errNotPublic) {
		t.Errorf("a private address: %v", err)
	}
}
