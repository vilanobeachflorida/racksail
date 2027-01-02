package auth

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestNetworks(t *testing.T) {
	for _, tt := range []struct{ ip, near, wide string }{
		{"203.0.113.7", "203.0.113.7/32", "invalid Prefix"},
		{"::ffff:203.0.113.7", "203.0.113.7/32", "invalid Prefix"},
		{"2001:db8:1:2:3:4:5:6", "2001:db8:1:2::/64", "2001:db8:1::/48"},
		{"fe80::1%eth0", "fe80::/64", "fe80::/48"},
		{"127.0.0.1", "127.0.0.1/32", "invalid Prefix"},
		{"::1", "::1/128", "invalid Prefix"},
		{"", "invalid Prefix", "invalid Prefix"},
		{"nowhere", "invalid Prefix", "invalid Prefix"},
	} {
		if near, wide := Networks(tt.ip); near.String() != tt.near || wide.String() != tt.wide {
			t.Errorf("Networks(%q) = %s, %s", tt.ip, near, wide)
		}
	}
}

// take takes up to n places for the addresses ip gives, whose owners the
// panel is busy for, and returns those it got.
func take(p *Places, n int, ip func(i int) string) (got []*Place) {
	for i := range n {
		if at, ok := p.Take(ip(i), func(bool) {}); ok {
			got = append(got, at)
		}
	}
	return got
}

func one(ip string) func(int) string { return func(int) string { return ip } }

func TestPlaces(t *testing.T) {
	for _, tt := range []struct {
		who  string
		ip   func(i int) string
		want int
	}{
		{"an address", one("203.0.113.7"), 10},
		{"a /64", func(i int) string { return fmt.Sprintf("2001:db8:1:1::%x", i+1) }, 10},
		{"a /48", func(i int) string { return fmt.Sprintf("2001:db8:2:%x::1", i) }, 40},
		{"the server itself", one("127.0.0.1"), 40},
		{"the server itself over IPv6", one("::1"), 40},
		{"an address that doesn't read", one("nowhere"), 10},
		{"everyone", func(i int) string { return fmt.Sprintf("198.51.%d.%d", i/250, i%250) }, 100},
	} {
		p := NewPlaces(10, 100)
		got := take(p, 1000, tt.ip)
		if len(got) != tt.want || p.Taken() != tt.want {
			t.Errorf("%s gets %d places, and %d are taken, want %d", tt.who, len(got), p.Taken(), tt.want)
		}
		// Each is given back once.
		for range 3 {
			for _, at := range got {
				at.Leave()
			}
		}
		if p.Taken() != 0 || len(p.by) != 0 {
			t.Errorf("once all of %s are gone, %d are taken, by %v", tt.who, p.Taken(), p.by)
		}
	}
}

// Whoever keeps the panel waiting makes room once there is no more, and
// nobody else does.
func TestSlowOnesMakeRoom(t *testing.T) {
	now := time.Now()
	var gone []string
	p := NewPlaces(4, 8)
	places := map[string]*Place{}
	come := func(name, ip string, waited time.Duration) bool {
		t.Helper()
		gone = nil
		at, ok := p.Take(ip, func(bool) { gone = append(gone, name) })
		if !ok {
			return false
		}
		if waited > 0 {
			at.Idle(now.Add(-waited))
		}
		places[name] = at
		return true
	}
	expect := func(what string, ok bool, want ...string) {
		t.Helper()
		if !ok || !slices.Equal(gone, want) {
			t.Errorf("%s: %v, and %v have to go, want %v", what, ok, gone, want)
		}
	}
	const a, b, c, d = "203.0.113.1", "203.0.113.2", "203.0.113.3", "203.0.113.4"
	come("a1", a, time.Minute)
	come("a2", a, 2*time.Minute)
	come("a3", a, 0)
	come("a4", a, 30*time.Second)
	come("b1", b, time.Hour)
	expect("a fifth of an address that has four", come("a5", a, time.Second), "a2")
	come("c1", c, 2*time.Hour)
	come("c2", c, 0)
	expect("the last there is room for", come("c3", c, 0))
	// With three of its four, c's hours count for more than b's with one.
	expect("one more", come("d1", d, 0), "c1")
	// A minute of a's four is still less than an hour of b's one.
	expect("another", come("d2", d, 0), "b1")
	expect("another", come("d3", d, 0), "a1")
	expect("another", come("d4", d, 0), "a4")
	places["a5"].Busy()
	if come("b2", b, 0) {
		t.Errorf("%v have to go though the panel is busy for everyone", gone)
	}
	if p.Taken() != 8 {
		t.Errorf("%d of 8 places are taken", p.Taken())
	}

	// Those who lost theirs have none to give back.
	for _, name := range []string{"a1", "a2", "a4", "b1", "c1"} {
		places[name].Leave()
		places[name].Leave()
	}
	if p.Taken() != 8 {
		t.Errorf("%d of 8 places are left after others gave theirs back twice", p.Taken())
	}
	for _, at := range places {
		at.Leave()
	}
	if p.Taken() != 0 || len(p.by) != 0 {
		t.Errorf("once all are gone, %d are taken, by %v", p.Taken(), p.by)
	}
}

// Whoever lost their place has what it was for until they are gone. So no more
// lose theirs at once than there are places, or than an address may have, and
// from half as many on they have to hurry.
func TestThoseWhoLinger(t *testing.T) {
	const a, b, c = "203.0.113.1", "203.0.113.2", "203.0.113.3"
	p := NewPlaces(2, 4)
	var gone []*Place
	var hurry bool
	come := func(ip string) bool {
		hurry = false
		var at *Place
		at, ok := p.Take(ip, func(now bool) { gone, hurry = append(gone, at), now })
		if ok {
			at.Idle(time.Now())
		}
		return ok
	}
	for i, tt := range []struct {
		ip    string
		ok    bool
		gone  int
		hurry bool
	}{
		{a, true, 0, false}, {a, true, 0, false},
		// Two of a's have to go for two more, and nobody is gone yet.
		{a, true, 1, false}, {a, true, 2, true}, {a, false, 2, false},
		// Others still come, until as many linger as there are places.
		{b, true, 2, false}, {b, true, 2, false}, {b, true, 3, true},
		{c, true, 4, true}, {c, false, 4, false}, {b, false, 4, false},
	} {
		if ok := come(tt.ip); ok != tt.ok || len(gone) != tt.gone || hurry != tt.hurry {
			t.Errorf("%d: one from %s comes: %v, %d had to go, the last in a hurry: %v, want %v, %d and %v",
				i+1, tt.ip, ok, len(gone), hurry, tt.ok, tt.gone, tt.hurry)
		}
	}
	for _, at := range gone {
		at.Leave()
	}
	if !come(c) || hurry || !come(a) || hurry {
		t.Error("nobody else comes once those who had to go are gone, or they have to hurry")
	}
	if p.Taken() != 4 {
		t.Errorf("%d of 4 places are taken", p.Taken())
	}
}

// However many addresses someone has, and takes all they can with, the next
// one gets what they need, and keeps it until as many others came as there
// are places.
func TestPlacesLastForNewcomers(t *testing.T) {
	for who, ip := range map[string]func(i int) string{
		"hundreds of addresses": func(i int) string { return fmt.Sprintf("198.51.%d.%d", i%3, i%250) },
		"dozens of networks":    func(i int) string { return fmt.Sprintf("2001:db8:%x:%x::1", i%40, i) },
	} {
		p := NewPlaces(256, 2048)
		more := func(n int) {
			for i := range n {
				var at *Place
				at, ok := p.Take(ip(i), func(bool) { at.Leave() })
				if ok {
					at.Idle(time.Now())
				}
			}
		}
		more(20_000)
		cut := 0
		for i := range 50 {
			at, ok := p.Take("192.0.2.1", func(bool) { cut++ })
			if !ok {
				t.Fatalf("with %d places taken by %s, a newcomer gets %d", p.Taken(), who, i)
			}
			at.Idle(time.Now())
		}
		more(2048 - 50)
		if cut > 0 || p.Taken() != 2048 {
			t.Errorf("%s: %d of the newcomer's had to go, and %d places are taken", who, cut, p.Taken())
		}
	}
}
