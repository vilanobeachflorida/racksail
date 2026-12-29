// Package webterm carries the panel's terminals between a browser and the
// server: the ticket a person gets for a terminal they may open, and the
// WebSocket that joins it to the terminal for as long as it may stay open.
// The modules that offer terminals say who may open one, what opens and
// what keeps it open.
package webterm

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
)

// TicketTTL is how long a ticket waits to be used.
const TicketTTL = time.Minute

// Limits on tickets waiting, so nobody's many requests crowd out others'.
const (
	maxTicketsPerActor = 16
	maxTickets         = 1000
)

// Tickets are those waiting to be used, each for one terminal, which What
// says.
type Tickets[What any] struct {
	mu      sync.Mutex
	waiting map[string]waiting[What]
}

type waiting[What any] struct {
	actor   *auth.Actor
	what    What
	expires time.Time
}

// NewTickets returns a book without tickets.
func NewTickets[What any]() *Tickets[What] {
	return &Tickets[What]{waiting: map[string]waiting[What]{}}
}

// Issue keeps a ticket for the actor's session and returns its secret.
func (t *Tickets[What]) Issue(actor *auth.Actor, what What, now time.Time) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	mine := 0
	var oldest string
	for id, other := range t.waiting {
		if now.After(other.expires) {
			delete(t.waiting, id)
			continue
		}
		if SameSession(other.actor, actor) {
			mine++
			if oldest == "" || other.expires.Before(t.waiting[oldest].expires) {
				oldest = id
			}
		}
	}
	if mine >= maxTicketsPerActor && oldest != "" {
		delete(t.waiting, oldest)
	}
	for len(t.waiting) >= maxTickets {
		for id := range t.waiting {
			delete(t.waiting, id)
			break
		}
	}
	id := RandomToken()
	t.waiting[id] = waiting[What]{actor: actor, what: what, expires: now.Add(TicketTTL)}
	return id
}

// Take hands a ticket over once, to the session that asked for it.
func (t *Tickets[What]) Take(id string, actor *auth.Actor, now time.Time) (What, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tk, ok := t.waiting[id]
	if !ok || now.After(tk.expires) || !SameSession(tk.actor, actor) {
		var none What
		return none, false
	}
	delete(t.waiting, id)
	return tk.what, true
}

// SameSession reports whether two actors are one person in one session.
func SameSession(a, b *auth.Actor) bool {
	return a != nil && b != nil && a.Type == b.Type && a.ID == b.ID && a.SessionID == b.SessionID && a.Impersonator == b.Impersonator
}

// RandomToken returns a secret nobody can guess, in hexadecimal digits.
func RandomToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
