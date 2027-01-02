package identity

import (
	"context"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
)

// What is tried under a name counts in one of three places, so that what
// strangers try keeps nobody from what is theirs:
//
//   - with everyone's. Enough of them in a row lock the name out. They count
//     the same way, and are forgotten the same way, whether or not anyone
//     has the name, so nothing says which names exist.
//   - with those of a browser its user signed in with before (known.go),
//     which a lockout of the name leaves alone. Once it used up its own, it
//     is like any other.
//   - with those in sessions that are open already, where someone confirms
//     it's them or changes their password.

// turns has requests that guess at the same thing wait for each other, so
// each knows what came of those before it. Checked side by side, many sent
// at once would all pass before the first one counted.
type turns struct {
	mu sync.Mutex
	m  map[string]*turn
}

type turn struct {
	// busy is full while someone has the turn.
	busy chan struct{}
	// users are who has it and who waits for it.
	users int
}

func newTurns() *turns { return &turns{m: map[string]*turn{}} }

// take waits for the turn at key and returns what ends it.
func (t *turns) take(ctx context.Context, key string) (func(), error) {
	t.mu.Lock()
	at, ok := t.m[key]
	if !ok {
		at = &turn{busy: make(chan struct{}, 1)}
		t.m[key] = at
	}
	at.users++
	t.mu.Unlock()
	leave := func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if at.users--; at.users == 0 {
			delete(t.m, key)
		}
	}
	select {
	case at.busy <- struct{}{}:
		return func() {
			<-at.busy
			leave()
		}, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

// triedAs is what everyone's tries under a name count by: the user who has
// it, or the name while nobody does. Whoever gets a name starts over.
func triedAs(u *User, name string) string {
	if u != nil {
		return "user:" + string(u.ID)
	}
	return "name:" + name
}

// maxTries is how many names a tries keeps the failures of.
const maxTries = 10000

// tries counts what failed by name, in memory. Enough in a row lock a name
// out for a while.
type tries struct {
	mu sync.Mutex
	m  map[string]*failures
}

type failures struct {
	count int
	// until is when the lockout ends, and last when something failed last.
	until, last time.Time
}

func newTries() *tries { return &tries{m: map[string]*failures{}} }

// lockedUntil says when the lockout of a name ends.
func (t *tries) lockedUntil(name string) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	if f, ok := t.m[name]; ok {
		return f.until
	}
	return time.Time{}
}

// failed counts one more failure of a name. The attempts-th in a row locks it
// out until now plus lockout, which failed reports; failures while a lockout
// lasts don't count and never shorten it. When there are too many names, the
// one that failed longest ago makes room, one that is locked out only when
// all are: whoever wants a lockout forgotten would have to lock out as many
// names as there is room for.
func (t *tries) failed(name string, attempts int, lockout time.Duration, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	f, ok := t.m[name]
	if !ok {
		if len(t.m) >= maxTries {
			var oldest string
			var at *failures
			for n, other := range t.m {
				if at == nil || other.before(at, now) {
					oldest, at = n, other
				}
			}
			delete(t.m, oldest)
		}
		f = &failures{}
		t.m[name] = f
	}
	f.last = now
	if now.Before(f.until) {
		return false
	}
	f.count++
	if f.count < attempts {
		f.until = time.Time{}
		return false
	}
	f.count, f.until = 0, now.Add(lockout)
	return true
}

// before reports whether f makes room before other does.
func (f *failures) before(other *failures, now time.Time) bool {
	if a, b := now.Before(f.until), now.Before(other.until); a != b {
		return b
	}
	return f.last.Before(other.last)
}

// forget starts a name over.
func (t *tries) forget(name string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.m, name)
}

// lane is where what is tried under a name counts: with everyone's, or with
// those of a browser the name's user signed in with before.
type lane struct{ name, browser string }

func (l lane) key() string {
	if l.browser != "" {
		return "browser:" + l.browser
	}
	return "name:" + l.name
}

// laneOf returns where what a browser tries under a name counts now. The
// browsers a user signed in with have only so many tries between them, for
// someone who kept many.
func (s *Service) laneOf(name, browser string) lane {
	now := s.now()
	if browser == "" || now.Before(s.browsers.lockedUntil(browser)) || now.Before(s.browsers.lockedUntil("name:"+name)) {
		return lane{name: name}
	}
	return lane{name: name, browser: browser}
}

// knownTries is how many browsers' tries those a user signed in with have
// between them.
const knownTries = 5

// guess waits for the turn of whoever tries something under a name, and
// returns where it counts and what ends the turn.
func (s *Service) guess(ctx context.Context, name, browser string) (lane, func(), error) {
	for {
		l := s.laneOf(name, browser)
		done, err := s.turns.take(ctx, l.key())
		if err != nil {
			return lane{}, nil, err
		}
		// The browser's own tries may have run out while this one waited.
		if s.laneOf(name, browser) == l {
			return l, done, nil
		}
		done()
	}
}

// failed counts a failed attempt against a user where it counts, and locks
// them out once everyone's reach the policy's limit. None made during a
// lockout ends it.
func (s *Service) failed(ctx context.Context, u *User, l lane, client auth.Client) {
	p, now := s.Policy(), s.now()
	s.logFailure(u.Username, client)
	if l.browser != "" {
		s.browsers.failed(l.browser, p.LockoutAttempts, p.Lockout(), now)
		s.browsers.failed("name:"+l.name, p.LockoutAttempts*knownTries, p.Lockout(), now)
		return
	}
	if !s.names.failed(triedAs(u, u.Username), p.LockoutAttempts, p.Lockout(), now) {
		return
	}
	u.LockedUntil = now.Add(p.Lockout())
	if err := s.opts.Store.LockOut(ctx, u.ID, u.LockedUntil); err != nil {
		s.opts.Log.Warn("recording a lockout", "user", u.ID, "error", err)
	}
	s.refresh(u.ID, auth.ReasonLockedOut)
	s.publish(ctx, UserLockedOut, u, signInActor(u, u.Username, client), u.Username+" was locked out after failed sign-ins.",
		UserEvent{Username: u.Username, IP: client.IP, Device: DescribeAgent(client.UserAgent)})
	s.alert(ctx, u, "Your user was locked out",
		"Someone failed to sign in as "+u.Username+" "+itoa(p.LockoutAttempts)+" times in a row, last from "+client.IP+
			". Signing in with a password is blocked for "+count(p.LockoutMinutes, "minute", "minutes")+
			", except in browsers you signed in with before; passkeys still work. If it wasn't you, make sure your password is a strong one that you use nowhere else.",
		events.SeverityWarning)
}

// confirming waits for the turn of someone who is signed in to say who they
// are once more, with their password or a code. It returns the user as they
// are by then, and what ends the turn. Too many wrong answers in a row stop
// that for a while, in all of the user's sessions, and nothing else.
func (s *Service) confirming(ctx context.Context, u *User) (*User, func(), error) {
	done, err := s.turns.take(ctx, "confirm:"+string(u.ID))
	if err != nil {
		return nil, nil, err
	}
	if until := s.confirms.lockedUntil(string(u.ID)); s.now().Before(until) {
		done()
		return nil, nil, s.lockedError(auth.ErrConfirmLocked, until)
	}
	if u, err = s.User(ctx, u.ID); err != nil {
		done()
		return nil, nil, err
	}
	return u, done, nil
}

// notConfirmed counts a wrong answer of someone who is signed in, and tells
// the user when it was one too many: whoever it is has a session of theirs.
func (s *Service) notConfirmed(ctx context.Context, u *User, client auth.Client) {
	p := s.Policy()
	s.logFailure(u.Username, client)
	if !s.confirms.failed(string(u.ID), p.LockoutAttempts, p.Lockout(), s.now()) {
		return
	}
	s.publish(ctx, UserLockedOut, u, signInActor(u, u.Username, client), u.Username+" gave too many wrong answers while signed in, and can't confirm it's them for a while.",
		UserEvent{Username: u.Username, Detail: "while signed in", IP: client.IP, Device: DescribeAgent(client.UserAgent)})
	s.alert(ctx, u, "Wrong passwords while signed in as you",
		"Someone signed in as "+u.Username+" gave a wrong password or code "+itoa(p.LockoutAttempts)+" times in a row where the panel asks to confirm it's you, last from "+client.IP+
			". Passwords and codes don't count there for "+count(p.LockoutMinutes, "minute", "minutes")+
			"; passkeys still work. If it wasn't you, sign out everywhere else from your security settings and change your password.",
		events.SeverityWarning)
}

// unlock ends the lockouts of a user, wherever what was tried counted.
func (s *Service) unlock(ctx context.Context, u *User) error {
	s.confirms.forget(string(u.ID))
	s.browsers.forget("name:" + u.Username)
	s.names.forget(triedAs(u, u.Username))
	return s.opts.Store.Unlock(ctx, u.ID)
}
