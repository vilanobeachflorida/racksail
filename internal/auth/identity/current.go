package identity

import (
	"context"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Current is the actor as signing in again with what it signed in with,
// its session or API token, would make it now: nil once that no longer
// works (SignedIn) or its person may no longer use the panel from where it
// acts, and otherwise with the grants it would act with, which may have
// changed since. What goes on acting for someone after the request that
// signed them in, as a live stream does, asks it, and asks again when
// Changed says to. What can't be read just now is the error, never nil,
// so the asker can tell a busy database from the person signing out. Like
// SignedIn, asking isn't the session's activity.
func (s *Service) Current(ctx context.Context, actor *auth.Actor) (*auth.Actor, error) {
	if ok, err := s.stillSignedIn(ctx, actor); err != nil || !ok {
		return nil, err
	}
	person := actor.Person()
	if person == "" {
		return actor, nil
	}
	u, err := s.User(ctx, person)
	if store.ErrNotFound.Is(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if u.Disabled || s.checkAddress(u, actor.IP) != nil {
		return nil, nil
	}
	now := actor.Clone()
	switch actor.Type {
	case auth.ActorUser:
		now.Grants = u.Clone().Grants
		if actor.Impersonator != "" {
			// Where they may sign in from is the viewer's as much as the
			// user's.
			by, err := s.User(ctx, actor.Impersonator)
			if store.ErrNotFound.Is(err) {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			if s.checkAddress(by, actor.IP) != nil {
				return nil, nil
			}
		}
	case auth.ActorToken:
		t, err := s.opts.Store.Token(ctx, actor.ID)
		if store.ErrNotFound.Is(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		nets, _ := ParseNetworks(t.AllowFrom)
		if !Allowed(nets, actor.IP) {
			return nil, nil
		}
		if now.Grants, err = s.tokenGrants(ctx, u, t); err != nil {
			return nil, err
		}
	}
	return now, nil
}

// Changed returns a channel that is closed the next time what Current
// answers may change other than with time: a session or API token ended,
// a user changed or the sign-in policy did. Sessions also end by expiring
// or going idle, which nothing announces, so what follows sign-ins asks
// Current every so often too.
func (s *Service) Changed() <-chan struct{} {
	return s.changes.next()
}

// changes is closed and replaced at every change Changed announces.
type changes struct {
	mu sync.Mutex
	ch chan struct{}
}

func (c *changes) next() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ch == nil {
		c.ch = make(chan struct{})
	}
	return c.ch
}

func (c *changes) announce() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ch != nil {
		close(c.ch)
		c.ch = nil
	}
}

// endingStore is the service's store, which announces every session and
// token it ends, however the service came to end it: signing out, ending
// sessions, revoking tokens, helping someone back in or turning them off.
type endingStore struct {
	Store
	changes *changes
}

func (e endingStore) DeleteSession(ctx context.Context, id store.ID) error {
	defer e.changes.announce()
	return e.Store.DeleteSession(ctx, id)
}

func (e endingStore) DeleteSessions(ctx context.Context, user, keep store.ID) (int, error) {
	defer e.changes.announce()
	return e.Store.DeleteSessions(ctx, user, keep)
}

func (e endingStore) DeleteToken(ctx context.Context, user, id store.ID) error {
	defer e.changes.announce()
	return e.Store.DeleteToken(ctx, user, id)
}

func (e endingStore) DeleteTokens(ctx context.Context, user store.ID) (int, error) {
	defer e.changes.announce()
	return e.Store.DeleteTokens(ctx, user)
}
