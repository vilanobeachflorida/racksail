package auth

import (
	"fmt"
	"testing"
)

func TestNetworks(t *testing.T) {
	for _, tt := range []struct{ ip, near, wide string }{
		{"203.0.113.7", "203.0.113.7/32", "invalid Prefix"},
		{"::ffff:203.0.113.7", "203.0.113.7/32", "invalid Prefix"},
		{"2001:db8:1:2:3:4:5:6", "2001:db8:1:2::/64", "2001:db8:1::/48"},
		{"fe80::1%eth0", "fe80::/64", "fe80::/48"},
		{"", "invalid Prefix", "invalid Prefix"},
		{"nowhere", "invalid Prefix", "invalid Prefix"},
	} {
		if near, wide := Networks(tt.ip); near.String() != tt.near || wide.String() != tt.wide {
			t.Errorf("Networks(%q) = %s, %s", tt.ip, near, wide)
		}
	}
}

// take takes up to n places for the addresses ip gives, and returns what
// gives back those it got.
func take(p *Places, n int, ip func(i int) string) (left []func()) {
	for i := range n {
		if leave, ok := p.Take(ip(i)); ok {
			left = append(left, leave)
		}
	}
	return left
}

func TestPlaces(t *testing.T) {
	one := func(ip string) func(int) string { return func(int) string { return ip } }
	for _, tt := range []struct {
		who  string
		ip   func(i int) string
		want int
	}{
		{"an address", one("203.0.113.7"), 10},
		{"a /64", func(i int) string { return fmt.Sprintf("2001:db8:1:1::%x", i+1) }, 10},
		{"a /48", func(i int) string { return fmt.Sprintf("2001:db8:2:%x::1", i) }, 40},
		{"the server itself", one("127.0.0.1"), 40},
		{"an address that doesn't read", one("nowhere"), 10},
	} {
		// So many in all that the share of each stays whole.
		if n := len(take(NewPlaces(10, 100000), 1000, tt.ip)); n != tt.want {
			t.Errorf("%s takes %d places, want %d", tt.who, n, tt.want)
		}
	}

	// Ten could take all hundred places if each got its ten, whatever the
	// rest have. As it is, twice as many still leave the next one some.
	p := NewPlaces(10, 100)
	for i := range 200 {
		take(p, 50, one(fmt.Sprintf("198.51.100.%d", i)))
		leave, ok := p.Take("192.0.2.1")
		if ok {
			leave()
		} else if i < 20 {
			t.Fatalf("after %d greedy ones, with %d taken, there is no place left", i+1, p.Taken())
		}
	}
	if p.Taken() != 100 {
		t.Errorf("200 greedy ones take %d of 100 places", p.Taken())
	}

	// Each is given back once.
	p = NewPlaces(10, 200)
	left := append(take(p, 5, one("203.0.113.7")), take(p, 5, one("2001:db8::1"))...)
	for range 3 {
		for _, leave := range left {
			leave()
		}
	}
	if p.Taken() != 0 || len(p.by) != 0 {
		t.Errorf("once all are back, %d are taken, by %v", p.Taken(), p.by)
	}
}
