package mailauth

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
)

// Why a sign-in was refused, as the service logs it. Clients only ever hear
// that it failed.
const (
	reasonUnknown   = "unknown user"
	reasonPassword  = "wrong password"
	reasonSuspended = "suspended"
	reasonLocked    = "locked after repeated failures"
	reasonService   = "not allowed for this service"
	reasonExpired   = "app password expired"
	reasonNoServer  = "mail server not set up"
	reasonListener  = "signs in on loopback only"
	reasonCyrusPort = "only Cyrus IMAP signs in there"
	reasonCyrusOnly = "signs in on Cyrus IMAP's port only"
	reasonSitesPort = "only the mail service signs in there"
	reasonSitesOnly = "signs in on the port for sites' mail only"
)

// Lockout says when repeated failures lock a name out for a while. The
// lock is per name: Postfix and Cyrus log the clients' addresses, which
// the network module's watchers ban in the firewall.
type Lockout struct {
	Failures int
	Window   time.Duration
	Duration time.Duration
}

// DefaultLockout locks a name for a quarter of an hour after ten failures
// in ten minutes.
var DefaultLockout = Lockout{Failures: 10, Window: 10 * time.Minute, Duration: 15 * time.Minute}

// Authenticator checks passwords against the data directory.
type Authenticator struct {
	Store   *Store
	Lockout Lockout
	Log     *slog.Logger
	// Now is the clock; time.Now when nil.
	Now func() time.Time

	mu       sync.Mutex
	failures map[string][]time.Time
	locked   map[string]time.Time
	// logins are when each mailbox, or app password, last signed in.
	logins map[string]time.Time
	// SitesToken is the password the service signs in to Postfix's port
	// for sites' mail with, as SitesSender, which it makes as it starts.
	SitesToken string
}

func (a *Authenticator) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *Authenticator) log() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.Default()
}

// dummy is checked for names nobody has, so a refusal takes as long either
// way. It's made the first time it's needed: hashing takes the memory a
// password hash does, which every process that only links this package
// would otherwise hold while it starts.
var dummy = sync.OnceValue(func() string {
	return HashPassword("racksail does not use this password", []byte("racksail-dummy-salt"))
})

// Listener says where a sign-in came in: the ports the world reaches, the
// loopback ones only the server's own processes reach, the loopback port
// Cyrus IMAP sends its mailboxes' mail through, where Cyrus alone signs
// in, or the loopback port the service sends sites' mail through, where
// the service alone signs in.
type Listener int

// Listeners.
const (
	Public Listener = iota
	Loopback
	Cyrus
	Sites
)

// Check reports whether password signs user in to service on a port the
// world reaches. user is an address; the administrator's and the panel's
// own names never sign in there.
func (a *Authenticator) Check(ctx context.Context, user, password, service string) bool {
	return a.CheckOn(ctx, Public, user, password, service)
}

// CheckOn reports whether password signs user in to service on a
// listener. The administrator and the panel's sender sign in on loopback
// alone, Cyrus's senders and the service on their own ports alone, where
// nobody else does, and failures never lock them: their passwords are long
// random secrets, and a lock anyone could trip would stop the mail tool,
// the panel's mail, the mailboxes' automatic replies and sites' mail.
func (a *Authenticator) CheckOn(ctx context.Context, on Listener, user, password, service string) bool {
	user = strings.ToLower(strings.TrimSpace(user))
	service = strings.ToLower(service)
	ok, reason, who := a.check(ctx, on, user, password, service)
	if ok {
		a.recordLogin(who)
		return true
	}
	a.log().Warn("mail sign-in refused", "user", user, "service", service, "reason", reason)
	return false
}

func (a *Authenticator) check(ctx context.Context, on Listener, user, password, service string) (bool, string, string) {
	if password == "" || len(password) > 4096 {
		return false, reasonPassword, ""
	}
	srv, err := a.Store.Server()
	if err != nil {
		a.log().Error("reading the mail server's settings", "error", err)
		return false, reasonNoServer, ""
	}
	internal := user == AdminUser || srv.Platform.Username != "" && user == srv.Platform.Username
	cyrus, isCyrus := srv.Cyrus.login(user)
	switch {
	case on == Sites && user != SitesSender:
		return false, reasonSitesPort, ""
	case user == SitesSender && on != Sites:
		return false, reasonSitesOnly, ""
	case user == SitesSender:
		if service != ServiceSMTP {
			return false, reasonService, ""
		}
		if a.SitesToken == "" || subtle.ConstantTimeCompare([]byte(password), []byte(a.SitesToken)) != 1 {
			return false, reasonPassword, ""
		}
		// Not a mailbox, so no sign-in time is kept.
		return true, "", ""
	case isCyrus && on != Cyrus:
		return false, reasonCyrusOnly, ""
	case on == Cyrus && !isCyrus:
		return false, reasonCyrusPort, ""
	case isCyrus:
		if service != ServiceSMTP {
			return false, reasonService, ""
		}
		return a.verifiedInternal(ctx, cyrus.Hash, password, user)
	case internal && on != Loopback:
		return false, reasonListener, ""
	case user == AdminUser:
		return a.verifiedInternal(ctx, srv.AdminHash, password, user)
	case internal:
		if service != ServiceSMTP {
			return false, reasonService, ""
		}
		return a.verifiedInternal(ctx, srv.Platform.Hash, password, user)
	}
	if a.isLocked(user) {
		return false, reasonLocked, ""
	}
	mb, found, err := a.Store.Mailbox(user)
	if err != nil {
		a.log().Error("reading a mailbox", "user", user, "error", err)
		return false, reasonUnknown, ""
	}
	if !found {
		_, _ = Verify(ctx, dummy(), password)
		a.failed(user)
		return false, reasonUnknown, ""
	}
	if suspended, err := a.Store.Suspended(mb); err != nil || suspended {
		return false, reasonSuspended, ""
	}
	if strings.HasPrefix(password, TokenPrefix) {
		if service != ServiceIMAP && service != ServiceSMTP && service != ServiceSieve {
			return false, reasonService, ""
		}
		if err := VerifyToken(srv.TokenKeys, password, user, a.now()); err != nil {
			a.failed(user)
			return false, reasonPassword, ""
		}
		return true, "", mb.Address
	}
	if mb.Hash != "" {
		ok, err := Verify(ctx, mb.Hash, password)
		if err != nil && !errors.Is(err, ErrUnknownScheme) {
			return false, err.Error(), ""
		}
		if ok {
			return true, "", mb.Address
		}
	}
	apps, err := a.Store.AppPasswords(user)
	if err != nil {
		a.log().Error("reading app passwords", "user", user, "error", err)
		return false, reasonUnknown, ""
	}
	if fp := Fingerprint(srv.FingerprintKey, password); srv.FingerprintKey != "" {
		for _, app := range apps {
			if subtle.ConstantTimeCompare([]byte(app.Fingerprint), []byte(fp)) != 1 {
				continue
			}
			if !app.Expires.IsZero() && a.now().After(app.Expires) {
				return false, reasonExpired, ""
			}
			if len(app.Services) > 0 && !slices.Contains(app.Services, service) {
				return false, reasonService, ""
			}
			if ok, _ := Verify(ctx, app.Hash, password); ok {
				return true, "", mb.Address + "#" + app.ID
			}
		}
	}
	a.failed(user)
	return false, reasonPassword, ""
}

// verifiedInternal checks the password of one of the server's own
// sign-ins, which counts no failures.
func (a *Authenticator) verifiedInternal(ctx context.Context, hash, password, user string) (bool, string, string) {
	if hash == "" {
		return false, reasonUnknown, ""
	}
	if ok, err := Verify(ctx, hash, password); err != nil || !ok {
		return false, reasonPassword, ""
	}
	return true, "", user
}

// Suspended reports whether a mailbox or its domain is suspended. A
// suspended account's domains are suspended through their own action.
func (s *Store) Suspended(mb *Mailbox) (bool, error) {
	if mb.Suspended {
		return true, nil
	}
	_, domain, _ := SplitAddress(mb.Address)
	d, ok, err := s.Domain(domain)
	if err != nil {
		return false, err
	}
	return ok && d.Suspended, nil
}

func (a *Authenticator) lockout() Lockout {
	if a.Lockout.Failures > 0 {
		return a.Lockout
	}
	return DefaultLockout
}

func (a *Authenticator) isLocked(user string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	until, ok := a.locked[user]
	if !ok {
		return false
	}
	if a.now().After(until) {
		delete(a.locked, user)
		return false
	}
	return true
}

// failed counts a failure for a name, locking it once there are too many.
func (a *Authenticator) failed(user string) {
	l := a.lockout()
	now := a.now()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failures == nil {
		a.failures, a.locked = map[string][]time.Time{}, map[string]time.Time{}
	}
	recent := slices.DeleteFunc(a.failures[user], func(t time.Time) bool { return now.Sub(t) > l.Window })
	recent = append(recent, now)
	if len(recent) >= l.Failures {
		a.locked[user] = now.Add(l.Duration)
		delete(a.failures, user)
		a.log().Warn("mail sign-in locked after repeated failures", "user", user, "until", now.Add(l.Duration).UTC())
	} else {
		a.failures[user] = recent
	}
	// A flood of names can't grow the map without bound.
	if len(a.failures) > 100_000 {
		clear(a.failures)
	}
}

func (a *Authenticator) recordLogin(who string) {
	if who == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.logins == nil {
		a.logins = map[string]time.Time{}
	}
	a.logins[who] = a.now().UTC().Truncate(time.Minute)
	delete(a.failures, strings.SplitN(who, "#", 2)[0])
}

// Logins returns when mailboxes and app passwords last signed in, by
// address, or address#app password ID.
func (a *Authenticator) Logins() map[string]time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[string]time.Time, len(a.logins))
	for k, v := range a.logins {
		out[k] = v
	}
	return out
}
