package identity

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// SignInInput is a sign-in with a username and password.
type SignInInput struct {
	Username string `json:"username" maxLength:"254" doc:"The username"`
	Password string `json:"password" maxLength:"1024" doc:"The password"`
	// Remember keeps the session when the browser closes.
	Remember bool `json:"remember,omitempty" doc:"Stay signed in when the browser closes, until the session's time is up"`
}

// SignInResult is how far signing in got: signed in, or waiting for a
// second step.
type SignInResult struct {
	Issued *Issued
	// Challenge identifies the sign-in while it waits for a second step.
	Challenge string
	// Methods are the second steps the person can take: totp, passkey,
	// recovery and mfa:<name>.
	Methods []string
	// Titles name the methods add-ons provide, by method, for the screen
	// that offers them.
	Titles map[string]string
	User   *User
}

// LoginAttempt is what login policies at auth.login.validate decide on.
type LoginAttempt struct {
	User      store.ID `json:"user"`
	Username  string   `json:"username"`
	Method    string   `json:"method" doc:"password, passkey, provider:<name>, setup or invite"`
	IP        string   `json:"ip"`
	UserAgent string   `json:"userAgent"`
	// Grants are the user's, for policies that only let some roles in.
	Grants []auth.Grant `json:"grants"`
}

// signInActor is how an attempt shows in the audit log before anyone is
// signed in.
func signInActor(u *User, username string, client auth.Client) *auth.Actor {
	a := &auth.Actor{Type: auth.ActorUser, Name: username, Source: auth.SourceUI, IP: client.IP}
	if u != nil {
		a.ID, a.User, a.Name = u.ID, u.ID, u.Username
	}
	return a
}

// SignIn signs someone in with a username and password. When their user
// takes a second step, and the browser isn't trusted to skip it, the result
// carries a challenge instead of a session. deviceSecret is the browser's
// trusted-device cookie, if it has one.
func (s *Service) SignIn(ctx context.Context, in SignInInput, deviceSecret string, client auth.Client) (*SignInResult, error) {
	if err := s.limiter.take(client.IP); err != nil {
		return nil, err
	}
	if !loopback(client.IP) && !Allowed(s.Policy().Networks(), client.IP) {
		return nil, auth.ErrAddressNotAllowed.New("address", client.IP, "what", "the panel")
	}
	begun, username := time.Now(), NormalizeUsername(in.Username)
	leave, err := s.queue(ctx, username, client, begun)
	if err != nil {
		return nil, err
	}
	defer leave()
	first, err := s.firstStep(ctx, username, in.Password, client)
	if err != nil {
		if auth.ErrBadCredentials.Is(err) || auth.ErrLocked.Is(err) {
			s.settle(ctx, begun)
		}
		return nil, err
	}
	return s.afterFirstStep(ctx, first, in.Remember, deviceSecret, client)
}

// How many sign-ins the panel works on at once: from one address, and
// altogether. It checks two passwords at a time, so more would only wait, and
// keep everyone else who isn't signed in from being answered.
const (
	signInsEach = 16
	signInsAll  = 128
)

// queue has a sign-in that began at begun take its place among those the
// panel works on, and returns what gives it back, or an error when there is
// none left. Browsers the user signed in with before need none, so they get
// in however many strangers try to.
func (s *Service) queue(ctx context.Context, username string, client auth.Client, begun time.Time) (func(), error) {
	if at, ok := s.signIns.Take(client.IP, func(bool) {}); ok {
		return at.Leave, nil
	}
	if client.Known != "" {
		u, err := s.named(ctx, username)
		if err != nil {
			return nil, err
		}
		if s.laneOf(username, s.knownAs(ctx, u, client)).browser != "" {
			return func() {}, nil
		}
		// Looking that up takes longer for a name somebody has.
		s.settle(ctx, begun)
	}
	return nil, i18n.ErrRateLimited.New("retryAfter", "1")
}

// firstStep is the first step of a sign-in that checked out: who it is, how
// they signed in, and the browser they use, when they signed in with it
// before.
type firstStep struct {
	user    *User
	method  string
	browser string
}

// firstStep checks a username and password.
func (s *Service) firstStep(ctx context.Context, username, password string, client auth.Client) (firstStep, error) {
	u, err := s.named(ctx, username)
	if err != nil {
		return firstStep{}, err
	}
	l, done, err := s.guess(ctx, username, s.knownAs(ctx, u, client))
	if err != nil {
		return firstStep{}, err
	}
	defer done()
	// What was tried while this one waited for its turn counts.
	if u, err = s.named(ctx, username); err != nil {
		return firstStep{}, err
	}
	// A lockout stops passwords whoever checks them, the panel or an
	// outside directory, and names nobody has as well, so it doesn't say
	// which exist.
	if locked := s.names.lockedUntil(triedAs(u, username)); l.browser == "" && s.now().Before(locked) {
		s.audit(ctx, signInActor(u, username, client), events.SignInAction, idOf(u), homeScope(u), events.OutcomeDenied, auth.ReasonLockedOut, "Sign in as "+username)
		return firstStep{}, s.lockedError(auth.ErrLocked, locked)
	}
	if u == nil || u.PasswordHash == "" {
		// People who sign in through an outside directory have no password
		// here; nobody else gets told whether the name exists.
		linked, perr := s.signInWithProviders(ctx, username, password, u)
		if perr != nil {
			if !auth.ErrBadCredentials.Is(perr) {
				return firstStep{}, perr
			}
			// No password was checked here, which takes as long as checking
			// one, so the answer doesn't say whether the name exists or has
			// a password.
			auth.WasteTime(ctx, password)
			s.audit(ctx, signInActor(u, username, client), events.SignInAction, idOf(u), homeScope(u), events.OutcomeFailed, "wrong username or password", "Sign in as "+username)
			if u != nil {
				s.failed(ctx, u, l, client)
			} else {
				p := s.Policy()
				s.names.failed(triedAs(nil, username), p.LockoutAttempts, p.Lockout(), s.now())
				s.logFailure(username, client)
			}
			return firstStep{}, auth.ErrBadCredentials.New()
		}
		// The directory may know them by another name than the panel does.
		if u == nil {
			s.names.forget(triedAs(nil, username))
		}
		name := linked.user.Username
		l = s.laneOf(name, s.knownAs(ctx, linked.user, client))
		if locked := s.names.lockedUntil(triedAs(linked.user, name)); l.browser == "" && s.now().Before(locked) {
			s.audit(ctx, signInActor(linked.user, name, client), events.SignInAction, linked.user.ID, linked.user.Home, events.OutcomeDenied, auth.ReasonLockedOut, "Sign in as "+name)
			return firstStep{}, s.lockedError(auth.ErrLocked, locked)
		}
		return firstStep{user: linked.user, method: linked.method, browser: l.browser}, nil
	}
	ok, rehash, err := auth.VerifyPassword(ctx, u.PasswordHash, password)
	if errors.Is(err, auth.ErrHashFormat) {
		// A hash nothing can check is a password nobody can use, and
		// refusing it takes as long as checking one.
		s.opts.Log.Warn("a user's password hash is in a format Racksail doesn't read", "user", u.ID)
		auth.WasteTime(ctx, password)
		ok, err = false, nil
	}
	if err != nil {
		return firstStep{}, err
	}
	if !ok {
		s.audit(ctx, signInActor(u, username, client), events.SignInAction, u.ID, u.Home, events.OutcomeFailed, "wrong password", "Sign in as "+username)
		s.failed(ctx, u, l, client)
		return firstStep{}, auth.ErrBadCredentials.New()
	}
	if rehash {
		if hash, err := auth.HashPassword(ctx, password); err == nil {
			if err := s.opts.Store.SetPassword(ctx, u.ID, hash, u.MustChangePassword, u.PasswordChangedAt); err != nil {
				s.opts.Log.Warn("replacing a password hash", "user", u.ID, "error", err)
			}
		}
	}
	return firstStep{user: u, method: "password", browser: l.browser}, nil
}

// named returns the user of a name, or nil when nobody has it.
func (s *Service) named(ctx context.Context, username string) (*User, error) {
	u, err := s.userByName(ctx, username)
	if store.ErrNotFound.Is(err) {
		return nil, nil
	}
	return u, err
}

// settle has a sign-in that was refused, and began at begun, take as long as
// any other that was. Asking an outside directory about a password takes
// longer than checking one here, which would say who has one here.
func (s *Service) settle(ctx context.Context, begun time.Time) {
	wait := time.NewTimer(s.opts.FailedAfter - time.Since(begun))
	defer wait.Stop()
	select {
	case <-wait.C:
	case <-ctx.Done():
	}
}

func idOf(u *User) store.ID {
	if u == nil {
		return ""
	}
	return u.ID
}

func homeScope(u *User) store.Scope {
	if u == nil {
		return store.ServerScope()
	}
	return u.Home
}

// lockedError says how long a lockout lasts: in minutes for people, and in
// seconds for the answer's Retry-After header, as rate limits say it.
func (s *Service) lockedError(err *i18n.Def, until time.Time) error {
	left := until.Sub(s.now())
	minutes := max(int(math.Ceil(left.Minutes())), 1)
	seconds := max(int(math.Ceil(left.Seconds())), 1)
	return err.New("minutes", itoa(minutes), "retryAfter", itoa(seconds))
}

// logFailure logs a failed sign-in, for those who watch the server's logs;
// the network module's bans go by the audit log.
func (s *Service) logFailure(username string, client auth.Client) {
	s.sparing.Warn("sign-in failed", "user", username, "address", client.IP)
}

// afterFirstStep goes on once the first step checked out: the login
// policies, then a second step or the session.
func (s *Service) afterFirstStep(ctx context.Context, first firstStep, remember bool, deviceSecret string, client auth.Client) (*SignInResult, error) {
	u, method := first.user, first.method
	if err := s.admit(ctx, u, method, client); err != nil {
		return nil, err
	}
	factors := s.secondFactors(ctx, u)
	if len(factors) > 0 {
		if d := s.trustedDevice(ctx, u, deviceSecret, client); d != nil {
			issued, err := s.signedIn(ctx, u, method, "device", remember, client)
			return &SignInResult{Issued: issued, User: u}, err
		}
		secret := s.challenges.put(&challenge{user: u.ID, purpose: "signin", method: method, persistent: remember, browser: first.browser})
		return &SignInResult{Challenge: secret, Methods: factors, Titles: s.methodTitles(ctx, factors), User: u}, nil
	}
	issued, err := s.signedIn(ctx, u, method, "", remember, client)
	return &SignInResult{Issued: issued, User: u}, err
}

// admit applies what keeps a user out even with the right credentials: a
// user turned off, the allowlists and login policies at
// auth.login.validate.
func (s *Service) admit(ctx context.Context, u *User, method string, client auth.Client) error {
	actor := signInActor(u, u.Username, client)
	if u.Disabled {
		s.audit(ctx, actor, events.SignInAction, u.ID, u.Home, events.OutcomeDenied, "the user is turned off", "Sign in as "+u.Username)
		return auth.ErrDisabled.New()
	}
	if err := s.checkAddress(u, client.IP); err != nil {
		s.audit(ctx, actor, events.SignInAction, u.ID, u.Home, events.OutcomeDenied, i18n.From(err).Message, "Sign in as "+u.Username)
		return err
	}
	if s.opts.Hooks != nil {
		attempt := LoginAttempt{User: u.ID, Username: u.Username, Method: method, IP: client.IP, UserAgent: client.UserAgent, Grants: u.Clone().Grants}
		if err := s.opts.Hooks.Check(ctx, hooks.AuthLoginValidate, actor, attempt); err != nil {
			s.audit(ctx, actor, events.SignInAction, u.ID, u.Home, events.OutcomeDenied, i18n.From(err).Message, "Sign in as "+u.Username)
			return err
		}
	}
	return nil
}

// methodTitles names the methods providers give, from their providers'
// titles: second steps add-ons provide (mfa:<id>), and outside providers
// people sign in with (directory:<id> and redirect:<id>).
func (s *Service) methodTitles(ctx context.Context, methods []string) map[string]string {
	var out map[string]string
	for _, m := range methods {
		kind, id, ok := strings.Cut(m, ":")
		if !ok {
			continue
		}
		capability := "identity"
		if kind == "mfa" {
			capability = "mfa"
		}
		p, err := s.provider(ctx, store.ID(id), capability)
		if err != nil {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[m] = p.Spec.Title
	}
	return out
}

// secondFactors lists the second steps u has set up.
func (s *Service) secondFactors(ctx context.Context, u *User) []string {
	var out []string
	if u.TOTP {
		out = append(out, "totp")
	}
	if keys, err := s.opts.Store.Passkeys(ctx, u.ID); err == nil && len(keys) > 0 {
		out = append(out, "passkey")
	}
	if methods, err := s.opts.Store.MFAMethods(ctx, u.ID); err == nil {
		for _, m := range methods {
			out = append(out, "mfa:"+m.Method)
		}
	}
	if len(out) > 0 {
		if n, err := s.opts.Store.RecoveryCodesLeft(ctx, u.ID); err == nil && n > 0 {
			out = append(out, "recovery")
		}
	}
	return out
}

// PasswordAlone reports whether a user's password is all it takes to sign in
// as them, from anywhere: they have one here, no second step, and no list of
// where they, or everyone, may sign in from.
func (s *Service) PasswordAlone(ctx context.Context, user store.ID) (bool, error) {
	u, err := s.User(ctx, user)
	if err != nil {
		return false, err
	}
	return u.PasswordHash != "" && len(u.AllowFrom) == 0 && len(s.Policy().AllowFrom) == 0 && len(s.secondFactors(ctx, u)) == 0, nil
}

// trustedDevice returns the browser's trusted device, when it belongs to u
// and hasn't expired.
func (s *Service) trustedDevice(ctx context.Context, u *User, secret string, client auth.Client) *Device {
	if secret == "" || !strings.HasPrefix(secret, auth.DevicePrefix) || s.Policy().RememberDeviceDays == 0 {
		return nil
	}
	d, err := s.opts.Store.DeviceByHash(ctx, auth.HashSecret(secret))
	if err != nil || d.User != u.ID || s.now().After(d.ExpiresAt) {
		return nil
	}
	if err := s.opts.Store.TouchDevice(ctx, d.ID, s.now(), client.IP); err != nil {
		s.opts.Log.Warn("recording a trusted browser's use", "device", d.ID, "error", err)
	}
	return d
}

// signedIn starts a session for someone who got through every step, clears
// their failed attempts, records it and sends the sign-in alert.
func (s *Service) signedIn(ctx context.Context, u *User, method, factor string, persistent bool, client auth.Client) (*Issued, error) {
	newDevice := s.newDevice(ctx, u, factor, client)
	issued, err := s.issue(ctx, u, method, factor, persistent, client, nil)
	if err != nil {
		return nil, err
	}
	s.names.forget(triedAs(u, u.Username))
	if err := s.opts.Store.RecordSignIn(ctx, u.ID, s.now(), client.IP); err != nil {
		s.opts.Log.Warn("recording a sign-in", "user", u.ID, "error", err)
	}
	if browser := s.knownAs(ctx, u, client); browser != "" {
		s.browsers.forget(browser)
		s.browsers.forget("name:" + u.Username)
	}
	issued.Known = s.known(ctx, u, client)
	s.refresh(u.ID, "signed in")
	actor := signInActor(u, u.Username, client)
	how := method
	if factor != "" {
		how += " and " + factor
	}
	s.audit(ctx, actor, events.SignInAction, u.ID, u.Home, events.OutcomeSuccess, "", "Sign in with "+how+" from "+DescribeAgent(client.UserAgent))
	s.publish(ctx, UserSignedIn, u, actor, u.Username+" signed in.", SignInEvent{
		Username: u.Username, Method: method, SecondFactor: factor, IP: client.IP, Device: DescribeAgent(client.UserAgent), NewDevice: newDevice,
	})
	switch s.Policy().SignInAlerts {
	case "every":
		s.signInAlert(ctx, u, client)
	case "new-device":
		if newDevice {
			s.signInAlert(ctx, u, client)
		}
	}
	return issued, nil
}

// newDevice reports whether someone signs in from a browser and address
// their user hasn't been seen with.
func (s *Service) newDevice(ctx context.Context, u *User, factor string, client auth.Client) bool {
	if factor == "device" || u.LastSignInIP == client.IP {
		return false
	}
	if u.LastSignInAt.IsZero() {
		// The first sign-in ever isn't news.
		return false
	}
	sessions, err := s.opts.Store.Sessions(ctx, u.ID)
	if err != nil {
		return false
	}
	agent := DescribeAgent(client.UserAgent)
	for _, x := range sessions {
		if x.IP == client.IP && DescribeAgent(x.UserAgent) == agent {
			return false
		}
	}
	return true
}

func (s *Service) signInAlert(ctx context.Context, u *User, client auth.Client) {
	s.alert(ctx, u, "New sign-in to your account",
		u.Username+" signed in from "+DescribeAgent(client.UserAgent)+" at "+client.IP+", "+s.now().Format(time.RFC1123)+
			". If it wasn't you, change your password and sign out everywhere else from your security settings.",
		events.SeverityNotice)
}

// SecondStepInput is the second step of a sign-in.
type SecondStepInput struct {
	Challenge string `json:"challenge" doc:"The challenge the first step answered with"`
	// Method is totp, recovery, passkey or mfa:<name>.
	Method string `json:"method" pattern:"^(totp|recovery|passkey|mfa:[a-z0-9_]+)$" doc:"The second step: totp, recovery, passkey or mfa:<name>"`
	// Code is the authenticator app's code, a recovery code, or the
	// response an add-on's method asks for.
	Code string `json:"code,omitempty" maxLength:"64" doc:"The code from the authenticator app, a recovery code, or what an add-on's method asked for"`
	// Credential is the browser's answer to a passkey request, as
	// PublicKeyCredential.toJSON() gives it.
	Credential json.RawMessage `json:"credential,omitempty" doc:"The passkey's answer, as the browser's PublicKeyCredential.toJSON() gives it"`
	// Trust lets this browser skip the second step for a while.
	Trust bool `json:"trust,omitempty" doc:"Trust this browser, so it skips the second step for the days the sign-in policy says"`
}

// SecondStep finishes a sign-in that waited for a second step. Wrong codes
// count towards the user's lockout, and a challenge takes five at most.
func (s *Service) SecondStep(ctx context.Context, in SecondStepInput, client auth.Client, origin string) (*SignInResult, error) {
	if err := s.limiter.take(client.IP); err != nil {
		return nil, err
	}
	c, err := s.challenges.get(in.Challenge, "signin")
	if err != nil {
		return nil, err
	}
	u, err := s.User(ctx, c.user)
	if err != nil {
		s.challenges.drop(in.Challenge)
		return nil, auth.ErrChallengeExpired.New()
	}
	// Passkeys can't be guessed, so they go on during a lockout, and need
	// no turn.
	l := s.laneOf(u.Username, c.browser)
	if in.Method != "passkey" {
		var done func()
		if l, done, err = s.guess(ctx, u.Username, c.browser); err != nil {
			return nil, err
		}
		defer done()
		if u, err = s.User(ctx, c.user); err != nil {
			return nil, auth.ErrChallengeExpired.New()
		}
		if locked := s.names.lockedUntil(triedAs(u, u.Username)); l.browser == "" && s.now().Before(locked) {
			return nil, s.lockedError(auth.ErrLocked, locked)
		}
	}
	var factor string
	switch {
	case in.Method == "totp":
		err = s.checkTOTP(ctx, u, in.Code)
		factor = "totp"
	case in.Method == "recovery":
		err = s.useRecoveryCode(ctx, u, in.Code, client)
		factor = "recovery"
	case in.Method == "passkey":
		var data []byte
		if data, err = s.challenges.takeData(in.Challenge, "signin"); err == nil {
			_, err = s.finishPasskey(ctx, u, data, in.Credential, origin)
		}
		factor = "passkey"
	case strings.HasPrefix(in.Method, "mfa:"):
		err = s.verifyMFA(ctx, u, in.Challenge, strings.TrimPrefix(in.Method, "mfa:"), in.Code)
		factor = in.Method
	default:
		return nil, i18n.Invalid(i18n.Field("method", i18n.ErrBadValue, "reason", "use totp, recovery, passkey or mfa:<name>"))
	}
	if auth.ErrPending.Is(err) {
		return nil, err
	}
	if err != nil {
		s.challenges.fail(in.Challenge)
		s.audit(ctx, signInActor(u, u.Username, client), events.SignInAction, u.ID, u.Home, events.OutcomeFailed, "wrong "+in.Method, "Sign in as "+u.Username)
		s.failed(ctx, u, l, client)
		return nil, err
	}
	// Of two answers to the same challenge, only one signs in.
	if !s.challenges.consume(in.Challenge) {
		return nil, auth.ErrChallengeExpired.New()
	}
	if err := s.admit(ctx, u, c.method, client); err != nil {
		return nil, err
	}
	issued, err := s.signedIn(ctx, u, c.method, factor, c.persistent, client)
	if err != nil {
		return nil, err
	}
	if in.Trust {
		if err := s.trust(ctx, u, issued, client); err != nil {
			return nil, err
		}
	}
	return &SignInResult{Issued: issued, User: u}, nil
}

// trust remembers the browser, so it skips the second step until the
// policy's days run out.
func (s *Service) trust(ctx context.Context, u *User, issued *Issued, client auth.Client) error {
	days := s.Policy().RememberDevice()
	if days == 0 {
		return nil
	}
	now := s.now()
	secret := auth.NewSecret(auth.DevicePrefix)
	d := &Device{
		ID: store.NewID(PrefixDevice), User: u.ID, Hash: auth.HashSecret(secret), Name: DescribeAgent(client.UserAgent), IP: client.IP,
		CreatedAt: now, LastUsedAt: now, ExpiresAt: now.Add(days),
	}
	if err := s.opts.Store.AddDevice(ctx, d); err != nil {
		return err
	}
	issued.DeviceSecret, issued.DeviceExpires = secret, d.ExpiresAt
	return nil
}

// useRecoveryCode signs someone in with one of their recovery codes, which
// then no longer works, and tells them how many are left.
func (s *Service) useRecoveryCode(ctx context.Context, u *User, code string, client auth.Client) error {
	key, err := s.recoveryKey(ctx, u.ID, false)
	if err != nil {
		return err
	}
	if key == nil {
		return auth.ErrBadCode.New()
	}
	ok, err := s.opts.Store.UseRecoveryCode(ctx, u.ID, auth.KeyedCodeHash(key, code))
	if err != nil {
		return err
	}
	if !ok {
		return auth.ErrBadCode.New()
	}
	left, _ := s.opts.Store.RecoveryCodesLeft(ctx, u.ID)
	s.publish(ctx, UserRecoveryUsed, u, signInActor(u, u.Username, client), u.Username+" signed in with a recovery code.",
		UserEvent{Username: u.Username, Detail: itoa(left) + " left", IP: client.IP, Device: DescribeAgent(client.UserAgent)})
	s.alert(ctx, u, "A recovery code was used",
		"Someone signed in as "+u.Username+" with a recovery code from "+client.IP+". You have "+itoa(left)+
			" left. If it wasn't you, change your password and make new recovery codes.", events.SeverityWarning)
	return nil
}
