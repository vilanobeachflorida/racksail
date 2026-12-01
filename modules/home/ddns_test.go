package home

import (
	"errors"
	"testing"
)

func TestParsePublicIP(t *testing.T) {
	for _, tc := range []struct {
		body     string
		want     int
		examples bool
		addr     string
		err      error
		ok       bool
	}{
		{"93.184.215.14\n", 4, false, "93.184.215.14", nil, true},
		{"  2a00:1450:4001:82a::200e  ", 6, false, "2a00:1450:4001:82a::200e", nil, true},
		{"::ffff:93.184.215.14", 4, false, "93.184.215.14", nil, true},
		{"100.72.1.9", 4, false, "100.72.1.9", errCarrierNAT, false},
		// The ranges set aside for examples reach nothing, except on the
		// simulated server, which is reached at them.
		{"203.0.113.7", 4, false, "", ErrAddressExample, false},
		{"203.0.113.7", 4, true, "203.0.113.7", nil, true},
		{"2001:db8::10", 6, true, "2001:db8::10", nil, true},
		{"2001:db8::10", 6, false, "", ErrAddressExample, false},
		// Private, loopback, link-local and the other special-purpose
		// ranges never are.
		{"192.168.1.10", 4, true, "", ErrAddressPrivate, false},
		{"127.0.0.1", 4, true, "", ErrAddressPrivate, false},
		{"fe80::1", 6, true, "", ErrAddressPrivate, false},
		{"fe80::1%eth0", 6, true, "", ErrAddressPrivate, false},
		{"198.18.0.1", 4, true, "", ErrAddressPrivate, false},
		{"240.0.0.9", 4, true, "", ErrAddressPrivate, false},
		{"192.0.0.8", 4, true, "", ErrAddressPrivate, false},
		{"0.1.2.3", 4, true, "", ErrAddressPrivate, false},
		{"64:ff9b::808:808", 6, true, "", ErrAddressPrivate, false},
		{"2002:c000:204::1", 6, true, "", ErrAddressPrivate, false},
		{"fd00::1", 6, true, "", ErrAddressPrivate, false},
		{"93.184.215.14", 6, false, "", ErrAddressFamily, false},
		{"<html>nope</html>", 4, false, "", ErrAddressUnusable, false},
		{"", 4, false, "", ErrAddressUnusable, false},
	} {
		addr, err := ParsePublicIP([]byte(tc.body), tc.want, tc.examples)
		if (err == nil) != tc.ok {
			t.Errorf("ParsePublicIP(%q) error = %v", tc.body, err)
			continue
		}
		// Each refusal has a code, which screens say in the person's language.
		if tc.err != nil && !errors.Is(err, tc.err) {
			t.Errorf("ParsePublicIP(%q) error = %v, want %v", tc.body, err, tc.err)
		}
		if tc.addr != "" && addr.String() != tc.addr {
			t.Errorf("ParsePublicIP(%q) = %s, want %s", tc.body, addr, tc.addr)
		}
	}
}

func FuzzParsePublicIP(f *testing.F) {
	for _, s := range []string{"203.0.113.7", "2001:db8::1", "100.64.0.1", "", "x"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		addr, err := ParsePublicIP(body, 4, false)
		if err == nil && (!addr.Is4() || addr.IsPrivate() || addr.IsLoopback() || inAny(unreachable, addr) || inAny(documentation, addr)) {
			t.Errorf("%q passed as %s", body, addr)
		}
	})
}
