package auth

import (
	"context"
	"sync"
	"time"
)

// Connections are those the panel holds at once: so many of strangers, and
// so many of people who are signed in, whom strangers take nothing away from.
// Once there is no place left for the next one, the panel hangs up on whoever
// it has waited for the longest.
type Connections struct{ strangers, people *Places }

// NewConnections returns connections none of which is open.
func NewConnections(strangers, people *Places) *Connections {
	return &Connections{strangers: strangers, people: people}
}

// Connection is one of them. Several requests may come over it at once, and
// while the panel works on none of them it waits for the client, also where
// the HTTP server answers one by itself. A nil one is a connection nobody
// counts, such as the edge's.
type Connection struct {
	of     *Connections
	ip     string
	hangUp func()

	mu            sync.Mutex
	place         *Place
	known, closed bool
	// working is how many of its requests the panel works on.
	working int
}

// Open counts a connection from an address, as a stranger's for now. Once
// another one needs its place, hangUp is called, which mustn't wait for
// anything. Open reports false when the panel works for everyone who has a
// place.
func (c *Connections) Open(ip string, hangUp func()) (*Connection, bool) {
	place, ok := c.strangers.Take(ip, func(bool) { hangUp() })
	if !ok {
		return nil, false
	}
	place.Idle(time.Now())
	return &Connection{of: c, ip: ip, hangUp: hangUp, place: place}, true
}

// Known counts the connection as one of somebody who is signed in from now
// on, as far as there is room among those.
func (c *Connection) Known() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.known || c.closed {
		return
	}
	place, ok := c.of.people.Take(c.ip, func(bool) { c.hangUp() })
	if !ok {
		return
	}
	if c.working == 0 {
		place.Idle(time.Now())
	}
	c.place.Leave()
	c.place, c.known = place, true
}

// Close gives the place back.
func (c *Connection) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.place.Leave()
}

// Errand is a request that came over a connection, for as long as the panel
// deals with it.
type Errand struct {
	on            *Connection
	working, over bool
}

// Begin says that the panel works on another request.
func (c *Connection) Begin() *Errand {
	if c == nil {
		return nil
	}
	e := &Errand{on: c}
	e.Busy()
	return e
}

// Idle says since when the panel waits for the client, Busy that it works on
// the request again, and Leave that it is done with it.
func (e *Errand) Idle(since time.Time) { e.set(false, false, since) }
func (e *Errand) Busy()                { e.set(true, false, time.Time{}) }
func (e *Errand) Leave()               { e.set(false, true, time.Now()) }

// HangUp closes the connection the request came over, and ends all others
// that came over it.
func (e *Errand) HangUp() {
	if e != nil {
		e.on.hangUp()
	}
}

func (e *Errand) set(working, over bool, since time.Time) {
	if e == nil {
		return
	}
	c := e.on
	c.mu.Lock()
	defer c.mu.Unlock()
	if e.over {
		return
	}
	e.over = over
	if e.working == working {
		return
	}
	e.working = working
	if working {
		if c.working++; c.working == 1 {
			c.place.Busy()
		}
	} else if c.working--; c.working == 0 {
		c.place.Idle(since)
	}
}

type connectionKey struct{}

// WithConnection adds the connection a request came over to its context, and
// ConnectionFrom returns it, or nil for one nobody counts.
func WithConnection(ctx context.Context, c *Connection) context.Context {
	return context.WithValue(ctx, connectionKey{}, c)
}

func ConnectionFrom(ctx context.Context) *Connection {
	c, _ := ctx.Value(connectionKey{}).(*Connection)
	return c
}
