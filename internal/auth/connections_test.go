package auth

import (
	"context"
	"slices"
	"testing"
	"time"
)

// wire is a connection of a test, which notes that it was hung up on.
type wire struct {
	*Connection
	gone bool
}

func open(t *testing.T, c *Connections, ip string) *wire {
	t.Helper()
	w := &wire{}
	var ok bool
	// As one of a server's, it closes once it is hung up on.
	if w.Connection, ok = c.Open(ip, func() { w.gone = true; w.Close() }); !ok {
		t.Fatalf("no room for %s", ip)
	}
	return w
}

// waiting is where the panel has waited for a connection for so long.
func (w *wire) waiting(d time.Duration) *wire {
	w.place.Idle(time.Now().Add(-d))
	return w
}

// Once there is no room, the panel hangs up on whoever it waits for, be it
// for a request or in the middle of one, and never on those it works for.
func TestConnectionsMakeRoom(t *testing.T) {
	c := NewConnections(NewPlaces(10, 4), NewPlaces(10, 10))
	idle := open(t, c, "192.0.2.1").waiting(time.Minute)
	worked := open(t, c, "192.0.2.2").waiting(time.Hour)
	errand := worked.Begin()
	slow := open(t, c, "192.0.2.3")
	stuck := slow.Begin()
	stuck.Idle(time.Now().Add(-30 * time.Second))
	both := open(t, c, "192.0.2.4").waiting(time.Hour)
	first, second := both.Begin(), both.Begin()
	first.Idle(time.Now().Add(-time.Hour))

	gone := func(when string, want ...*wire) {
		t.Helper()
		for name, w := range map[string]*wire{"the idle one": idle, "the one worked on": worked, "the slow one": slow, "the one with two requests": both} {
			if w.gone != slices.Contains(want, w) {
				t.Errorf("%s, %s is gone: %v", when, name, w.gone)
			}
		}
	}
	gone("at first")
	open(t, c, "192.0.2.5").Begin()
	gone("one later", idle)
	open(t, c, "192.0.2.6").Begin()
	gone("two later", idle, slow)
	if _, ok := c.Open("192.0.2.7", func() {}); ok {
		t.Error("there is room while the panel works for all of them")
	}
	second.Leave()
	open(t, c, "192.0.2.7").Begin()
	gone("once it waits for both requests", idle, slow, both)
	errand.Leave()
	open(t, c, "192.0.2.8")
	gone("once it is done with the other", idle, slow, both, worked)
}

// A request that is over doesn't count any more, whatever still goes on with
// what is left of it.
func TestErrandsEnd(t *testing.T) {
	c := NewConnections(NewPlaces(1, 1), NewPlaces(1, 1))
	w := open(t, c, "192.0.2.1")
	e := w.Begin()
	e.Busy()
	e.Leave()
	e.Busy()
	e.Leave()
	if w.working != 0 || w.place.idle.Load() == nil {
		t.Errorf("after its only request, the panel works on %d", w.working)
	}
	e = w.Begin()
	e.Idle(time.Now())
	e.Idle(time.Now())
	e.Leave()
	if w.working != 0 || w.place.idle.Load() == nil {
		t.Errorf("after one that waited at the end, the panel works on %d", w.working)
	}
	if e.HangUp(); !w.gone || c.strangers.Taken() != 0 {
		t.Errorf("a request that hangs up closes its connection: %v, and %d are left", w.gone, c.strangers.Taken())
	}
}

// Strangers take no places away from people who are signed in, who have
// their own, and as many as there are.
func TestConnectionsOfPeople(t *testing.T) {
	c := NewConnections(NewPlaces(2, 2), NewPlaces(2, 2))
	var people []*wire
	for range 2 {
		w := open(t, c, "192.0.2.1")
		e := w.Begin()
		w.Known()
		w.Known()
		e.Leave()
		people = append(people, w)
	}
	if c.strangers.Taken() != 0 || c.people.Taken() != 2 {
		t.Fatalf("two people have %d places, and strangers %d", c.people.Taken(), c.strangers.Taken())
	}
	for range 5 {
		open(t, c, "192.0.2.1")
	}
	for i, w := range people {
		if w.gone {
			t.Errorf("strangers had person %d go", i+1)
		}
	}

	// One more of them has the one go that was quiet for the longest.
	people[1].waiting(time.Minute)
	third := open(t, c, "192.0.2.1")
	third.Known()
	if people[0].gone || !people[1].gone || third.gone {
		t.Errorf("of three people with two places, these are gone: %v, %v, %v", people[0].gone, people[1].gone, third.gone)
	}
	if third.place.idle.Load() == nil {
		t.Error("the panel works for the third one without a request")
	}

	// Where the panel works for all of them, the next one stays a stranger.
	people[0].Begin()
	third.Begin()
	fourth := open(t, c, "192.0.2.1")
	fourth.Known()
	if fourth.gone || fourth.known || people[0].gone || third.gone {
		t.Error("there was room for a fourth one")
	}
	third.Close()
	fourth.Known()
	if !fourth.known {
		t.Error("there is still no room for a fourth one")
	}

	for _, w := range append(people, third, fourth) {
		w.Close()
		w.Known()
	}
	if n := c.people.Taken(); n != 0 {
		t.Errorf("once all are closed, %d have a place", n)
	}
}

func TestConnectionNobodyCounts(t *testing.T) {
	c := ConnectionFrom(context.Background())
	e := c.Begin()
	e.Idle(time.Now())
	e.Busy()
	c.Known()
	e.Leave()
	e.HangUp()
	c.Close()
	if got := ConnectionFrom(WithConnection(context.Background(), nil)); got != nil {
		t.Errorf("no connection = %v", got)
	}
}
