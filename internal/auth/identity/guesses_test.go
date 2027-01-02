package identity

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// The server's log has the guesses of strangers, but only so many lines of
// them.
func TestGuessesDontFillTheLog(t *testing.T) {
	var out bytes.Buffer
	s := New(Options{Log: slog.New(slog.NewTextHandler(&out, nil))})
	for range 2000 {
		s.logFailure("ann", client)
	}
	if n := strings.Count(out.String(), `msg="sign-in failed" user=ann`); n < 500 || n > 650 {
		t.Errorf("2,000 guesses log %d lines", n)
	}
}

// someone is a browser at an address of its own, which keeps the cookie that
// says who signed in with it.
type someone struct {
	h     *harness
	ip    string
	known string
}

// visitor returns a browser at a new address, so no test runs into the limit
// each address has.
func (h *harness) visitor() *someone {
	return &someone{h: h, ip: "203.0." + itoa(rand.N(250)+1) + "." + itoa(rand.N(250)+1)}
}

func (v *someone) client() auth.Client {
	return auth.Client{IP: v.ip, UserAgent: client.UserAgent, Known: v.known}
}

func (v *someone) signIn(name, pw string) (*SignInResult, error) {
	res, err := v.h.svc.SignIn(context.Background(), SignInInput{Username: name, Password: pw}, "", v.client())
	v.keep(res)
	return res, err
}

func (v *someone) secondStep(res *SignInResult, method, code string) (*SignInResult, error) {
	res, err := v.h.svc.SecondStep(context.Background(), SecondStepInput{Challenge: res.Challenge, Method: method, Code: code}, v.client(), "")
	v.keep(res)
	return res, err
}

func (v *someone) keep(res *SignInResult) {
	if res != nil && res.Issued != nil && res.Issued.Known != "" {
		v.known = res.Issued.Known
	}
}

// lockOut has strangers guess at name until nobody gets in with its password
// any more.
func (h *harness) lockOut(name string) {
	h.t.Helper()
	for range DefaultPolicy().LockoutAttempts {
		if _, err := h.visitor().signIn(name, "not the password"); !auth.ErrBadCredentials.Is(err) {
			h.t.Fatalf("a stranger's guess = %v", err)
		}
	}
	if _, err := h.visitor().signIn(name, password); !auth.ErrLocked.Is(err) {
		h.t.Fatalf("the right password from a browser nobody knows, during the lockout = %v", err)
	}
}

// withTOTP gives a user an authenticator app and returns what makes its
// codes, one for each half minute the clock moves on.
func (h *harness) withTOTP(name string) func() string {
	h.t.Helper()
	ctx := context.Background()
	actor, _ := h.signIn(name)
	setup, err := h.svc.BeginTOTP(ctx, actor)
	if err != nil {
		h.t.Fatal(err)
	}
	code := func() string {
		h.t.Helper()
		h.clock.add(30 * time.Second)
		c, err := auth.TOTPCode(setup.Secret, h.clock.now())
		if err != nil {
			h.t.Fatal(err)
		}
		return c
	}
	if _, err := h.svc.ConfirmTOTP(ctx, actor, code()); err != nil {
		h.t.Fatal(err)
	}
	return code
}

// However many guesses come at once, no more are looked at than a lockout
// allows: each waits for those before it to be counted.
func TestGuessesTakeTurns(t *testing.T) {
	ctx := context.Background()
	attempts := DefaultPolicy().LockoutAttempts
	// race sends many guesses at once, and reports how many were looked at
	// and how many refused as locked out.
	race := func(t *testing.T, wrong, locked *i18n.Def, guess func(i int) error) {
		t.Helper()
		const sent = 40
		errs := make([]error, sent)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range sent {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs[i] = guess(i)
			}()
		}
		close(start)
		wg.Wait()
		var checked, refused int
		for _, err := range errs {
			switch {
			case wrong.Is(err):
				checked++
			case locked.Is(err):
				refused++
			default:
				t.Errorf("a guess = %v", err)
			}
		}
		if checked != attempts || refused != sent-attempts {
			t.Errorf("of %d guesses sent at once, %d were looked at and %d refused; want %d and %d", sent, checked, refused, attempts, sent-attempts)
		}
	}

	t.Run("signing in", func(t *testing.T) {
		h := newHarness(t)
		h.admin("ada")
		race(t, auth.ErrBadCredentials, auth.ErrLocked, func(int) error {
			_, err := h.visitor().signIn("ada", "not the password")
			return err
		})
	})
	t.Run("as nobody", func(t *testing.T) {
		h := newHarness(t)
		h.admin("ada")
		race(t, auth.ErrBadCredentials, auth.ErrLocked, func(int) error {
			_, err := h.visitor().signIn("nobody", "not the password")
			return err
		})
	})
	t.Run("the second step", func(t *testing.T) {
		h := newHarness(t)
		h.admin("ada")
		h.withTOTP("ada")
		// Each of them knows the password, and guesses at the code.
		var waiting []*SignInResult
		for range 40 {
			res, err := h.visitor().signIn("ada", password)
			if err != nil || res.Challenge == "" {
				t.Fatalf("the first step = %+v, %v", res, err)
			}
			waiting = append(waiting, res)
		}
		race(t, auth.ErrBadCode, auth.ErrLocked, func(i int) error {
			_, err := h.visitor().secondStep(waiting[i], "recovery", "not-a-code")
			return err
		})
	})
	t.Run("confirming it's them", func(t *testing.T) {
		h := newHarness(t)
		h.admin("ada")
		actor, _ := h.signIn("ada")
		race(t, auth.ErrWrongPassword, auth.ErrConfirmLocked, func(int) error {
			_, err := h.svc.StepUp(ctx, actor, StepUpInput{Password: "not the password"}, h.visitor().client(), "")
			return err
		})
	})
	t.Run("changing the password", func(t *testing.T) {
		h := newHarness(t)
		h.admin("ada")
		actor, _ := h.signIn("ada")
		race(t, auth.ErrWrongPassword, auth.ErrConfirmLocked, func(int) error {
			from := *actor
			from.IP = h.visitor().ip
			return h.svc.ChangePassword(ctx, &from, PasswordInput{Current: "not the password", New: "another long passphrase"})
		})
	})
}

func TestTurns(t *testing.T) {
	ctx := context.Background()
	s := newTurns()
	first, err := s.take(ctx, "ada")
	if err != nil {
		t.Fatal(err)
	}
	// Others go on meanwhile, and whoever gives up waiting leaves nothing
	// behind.
	other, err := s.take(ctx, "bob")
	if err != nil {
		t.Fatal(err)
	}
	other()
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.take(gone, "ada"); !errors.Is(err, context.Canceled) {
		t.Errorf("waiting after giving up = %v", err)
	}
	got := make(chan func())
	go func() {
		done, err := s.take(ctx, "ada")
		if err != nil {
			t.Error(err)
		}
		got <- done
	}()
	select {
	case <-got:
		t.Fatal("two have the same turn")
	case <-time.After(20 * time.Millisecond):
	}
	first()
	(<-got)()
	if len(s.m) != 0 {
		t.Errorf("%d turns are kept after everyone left", len(s.m))
	}
}

// Whoever keeps failing to sign in as a user locks out everyone who does,
// but not the browsers the user signed in with before.
func TestKnownBrowsersGetIn(t *testing.T) {
	h := newHarness(t)
	h.admin("ada")
	h.admin("bob")
	attempts := DefaultPolicy().LockoutAttempts
	home := h.visitor()
	if _, err := home.signIn("ada", password); err != nil || home.known == "" {
		t.Fatalf("the first sign-in = %v, and keeps %q", err, home.known)
	}

	h.lockOut("ada")
	if _, err := home.signIn("ada", "a typo"); !auth.ErrBadCredentials.Is(err) {
		t.Errorf("a typo in a browser ada uses = %v", err)
	}
	if _, err := home.signIn("ada", password); err != nil {
		t.Errorf("the right password there = %v", err)
	}

	// The same browser says nothing for anyone else.
	h.lockOut("bob")
	if _, err := home.signIn("bob", password); !auth.ErrLocked.Is(err) {
		t.Errorf("bob, in a browser only ada used = %v", err)
	}
	h.clock.add(DefaultPolicy().Lockout())
	if _, err := home.signIn("bob", password); err != nil {
		t.Fatal(err)
	}
	// It is then one of theirs as well as ada's.
	h.lockOut("ada")
	h.lockOut("bob")
	for _, name := range []string{"ada", "bob"} {
		if _, err := home.signIn(name, password); err != nil {
			t.Errorf("%s, in a browser both use = %v", name, err)
		}
	}

	// A browser has as many tries as everyone else has between them, and
	// once they are used up it is one of everyone else.
	h.clock.add(time.Hour)
	thief := &someone{h: h, ip: h.visitor().ip, known: home.known}
	for i := range 2 * attempts {
		if _, err := thief.signIn("ada", "a guess"); !auth.ErrBadCredentials.Is(err) {
			t.Fatalf("guess %d with a copied cookie = %v", i+1, err)
		}
		h.clock.add(attemptEvery)
	}
	if _, err := thief.signIn("ada", password); !auth.ErrLocked.Is(err) {
		t.Errorf("after that many = %v", err)
	}
	h.clock.add(DefaultPolicy().Lockout())
	if _, err := home.signIn("ada", password); err != nil {
		t.Errorf("the right password once the lockout is over = %v", err)
	}
}

// Someone who signed in with many browsers, as a colleague who knew the
// password did, gets no more out of them than a few are good for.
func TestKnownBrowsersShareALimit(t *testing.T) {
	h := newHarness(t)
	h.admin("ada")
	attempts := DefaultPolicy().LockoutAttempts
	var kept []*someone
	for range 2 * knownTries {
		v := h.visitor()
		if _, err := v.signIn("ada", password); err != nil {
			t.Fatal(err)
		}
		kept = append(kept, v)
	}
	h.lockOut("ada")
	checked := 0
	for _, v := range kept {
		for range attempts + 1 {
			_, err := v.signIn("ada", "a guess")
			if auth.ErrBadCredentials.Is(err) {
				checked++
			} else if !auth.ErrLocked.Is(err) {
				t.Fatal(err)
			}
		}
	}
	if want := attempts * knownTries; checked != want {
		t.Errorf("%d browsers had %d tries during a lockout, want %d", len(kept), checked, want)
	}
}

// The second step goes by what the first did: who got through it in a
// browser they know isn't stopped there by what strangers try.
func TestKnownBrowsersTakeTheSecondStep(t *testing.T) {
	h := newHarness(t)
	h.admin("ada")
	code := h.withTOTP("ada")
	home := h.visitor()
	res, err := home.signIn("ada", password)
	if err != nil {
		t.Fatal(err)
	}
	if home.known != "" {
		t.Error("the password alone made a browser one of ada's")
	}
	if _, err := home.secondStep(res, "totp", code()); err != nil || home.known == "" {
		t.Fatalf("the second step = %v, and keeps %q", err, home.known)
	}

	away := h.visitor()
	waiting, err := away.signIn("ada", password)
	if err != nil {
		t.Fatal(err)
	}
	h.lockOut("ada")
	if _, err := away.secondStep(waiting, "totp", code()); !auth.ErrLocked.Is(err) {
		t.Errorf("the second step elsewhere during a lockout = %v", err)
	}
	if res, err = home.signIn("ada", password); err != nil {
		t.Fatalf("the first step at home during a lockout = %v", err)
	}
	if _, err := home.secondStep(res, "totp", "000000"); !auth.ErrBadCode.Is(err) {
		t.Errorf("a wrong code at home = %v", err)
	}
	if _, err := home.secondStep(res, "totp", code()); err != nil {
		t.Errorf("the right one = %v", err)
	}
}

func TestMarks(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	ada, bob := h.admin("ada"), h.admin("bob")
	now := h.clock.now()
	cookie := h.svc.known(ctx, ada, auth.Client{})
	knows := func(u *User, cookie string) bool { return h.svc.knownAs(ctx, u, auth.Client{Known: cookie}) != "" }
	if !knows(ada, cookie) || knows(bob, cookie) || knows(nil, cookie) {
		t.Error("the mark is ada's alone")
	}

	// Nothing but what the panel made counts, and none of it can be
	// changed.
	raw, err := base64.RawURLEncoding.DecodeString(cookie)
	if err != nil || len(raw) != len(mark{}) {
		t.Fatalf("the cookie %q holds %d bytes, %v", cookie, len(raw), err)
	}
	for i := range raw {
		forged := append([]byte(nil), raw...)
		forged[i] ^= 1
		if knows(ada, base64.RawURLEncoding.EncodeToString(forged)) {
			t.Errorf("a mark with byte %d changed counts", i)
		}
	}
	for _, junk := range []string{"", ".", "....", "a", strings.Repeat("A", 43), strings.Repeat("x.", 5000), cookie + "x"} {
		if knows(ada, junk) {
			t.Errorf("%.20q counts", junk)
		}
	}
	// One user's key makes no marks of another's, nor does no key at all.
	if newMark(nil, now).of(nil) {
		t.Error("a mark made without a key counts")
	}

	// A browser keeps the marks of a few users, each one's latest.
	both := h.svc.known(ctx, bob, auth.Client{Known: cookie})
	if !knows(ada, both) || !knows(bob, both) {
		t.Error("bob's sign-in took ada's mark away")
	}
	again := h.svc.known(ctx, ada, auth.Client{Known: both})
	if n := strings.Count(again, ".") + 1; n != 2 || strings.Contains(again, cookie) || !knows(bob, again) {
		t.Errorf("signing in again leaves %d marks", n)
	}
	for i := range knownUsers {
		again = h.svc.known(ctx, h.admin("user"+itoa(i)), auth.Client{Known: again})
	}
	if n := strings.Count(again, ".") + 1; n != knownUsers || knows(ada, again) {
		t.Errorf("after %d more users it holds %d marks", knownUsers, n)
	}
	if len(again) > 250 {
		t.Errorf("the cookie has %d characters", len(again))
	}

	// Marks run out with the cookie.
	h.clock.add(auth.KnownFor - time.Minute)
	if !knows(ada, cookie) {
		t.Error("the mark ran out early")
	}
	h.clock.add(time.Minute)
	if knows(ada, cookie) {
		t.Error("the mark outlives the cookie")
	}
	if next := h.svc.known(ctx, bob, auth.Client{Known: cookie}); strings.Contains(next, ".") {
		t.Error("a mark that ran out is kept")
	}
}

// What is tried at signing in never stops someone who is signed in from
// confirming it's them, nor the other way around.
func TestConfirmingIsApartFromSigningIn(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	h.admin("ada")
	actor, _ := h.signIn("ada")
	confirm := func(pw string) error {
		_, err := h.svc.StepUp(ctx, actor, StepUpInput{Password: pw}, h.visitor().client(), "")
		return err
	}

	h.lockOut("ada")
	if err := confirm(password); err != nil {
		t.Errorf("confirming while strangers lock ada out = %v", err)
	}
	h.clock.add(DefaultPolicy().Lockout())
	before := h.eventTypes()["core.user.locked_out"]

	// Passwords and codes stop together, whatever they were for.
	for i := range DefaultPolicy().LockoutAttempts {
		var err error
		if i%2 == 0 {
			err = confirm("not the password")
		} else {
			err = h.svc.ChangePassword(ctx, actor, PasswordInput{Current: "not the password", New: "another long passphrase"})
		}
		if !auth.ErrWrongPassword.Is(err) {
			t.Fatalf("a wrong answer = %v", err)
		}
	}
	err := confirm(password)
	if !auth.ErrConfirmLocked.Is(err) {
		t.Fatalf("the right password after too many wrong ones = %v", err)
	}
	if p := i18n.From(err).Params; p["minutes"] != "15" || p["retryAfter"] != "900" {
		t.Errorf("its params = %v", p)
	}
	if n := h.eventTypes()["core.user.locked_out"]; n != before+1 {
		t.Errorf("%d events tell of it", n-before)
	}
	if _, err := h.visitor().signIn("ada", password); err != nil {
		t.Errorf("signing in meanwhile = %v", err)
	}
	h.clock.add(DefaultPolicy().Lockout())
	if err := confirm(password); err != nil {
		t.Errorf("confirming once it is over = %v", err)
	}
}

// A name that is locked out stays so until the panel starts again, whether
// anyone has it or not.
func TestLockoutsEndWithTheProcess(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	h.admin("ada")
	h.lockOut("ada")
	h.lockOut("nobody")
	// The next process has the same store, and remembers nothing else.
	next := New(h.svc.opts)
	next.startOver(ctx)
	h.svc = next
	for _, name := range []string{"ada", "nobody"} {
		if _, err := h.visitor().signIn(name, "not the password"); !auth.ErrBadCredentials.Is(err) {
			t.Errorf("%s after the panel started again = %v", name, err)
		}
	}
	waitFor(t, func() bool { return h.status(h.mustFind("ada")).LockedUntil == nil })
}

// How long a refusal takes doesn't say why, or by whom.
func TestRefusedSignInsTakeAsLong(t *testing.T) {
	h := newHarness(t)
	h.admin("ada")
	h.lockOut("ada")
	h.admin("bob")
	h.svc.opts.FailedAfter = 400 * time.Millisecond
	for _, name := range []string{"ada", "bob", "nobody"} {
		begun := time.Now()
		if _, err := h.visitor().signIn(name, "not the password"); err == nil {
			t.Fatal("a wrong password signs in")
		}
		if took := time.Since(begun); took < h.svc.opts.FailedAfter {
			t.Errorf("%s was refused after %v", name, took)
		}
	}
	// Nobody waits for someone who left.
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	begun := time.Now()
	h.svc.settle(gone, begun)
	if took := time.Since(begun); took > h.svc.opts.FailedAfter/2 {
		t.Errorf("the wait of someone who left took %v", took)
	}
}

// The panel works on only so many sign-ins at once, whoever sends them, and
// refuses the rest right away. Who signed in with a browser before gets in
// with it all the same.
func TestOnlySoManySignInsAtOnce(t *testing.T) {
	h := newHarness(t)
	h.admin("ada")
	ada := h.visitor()
	if _, err := ada.signIn("ada", password); err != nil {
		t.Fatal(err)
	}
	h.svc.signIns = auth.NewPlaces(2, 3)
	// Refused ones take a while, for which they count.
	h.svc.opts.FailedAfter = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wait := func(ip string, taken int) {
		t.Helper()
		wg.Go(func() {
			_, err := h.svc.SignIn(ctx, SignInInput{Username: "nobody", Password: "not the password"}, "", auth.Client{IP: ip})
			if !auth.ErrBadCredentials.Is(err) {
				t.Errorf("one the panel works on ends with %v", err)
			}
		})
		waitFor(t, func() bool { return h.svc.signIns.Taken() == taken })
	}
	wait("192.0.2.1", 1)
	wait("192.0.2.1", 2)
	from := func(ip, known string, most time.Duration) error {
		ctx, done := context.WithTimeout(ctx, most)
		defer done()
		_, err := h.svc.SignIn(ctx, SignInInput{Username: "ada", Password: password}, "", auth.Client{IP: ip, Known: known})
		return err
	}
	const long, short = 20 * time.Second, 200 * time.Millisecond
	if err := from("192.0.2.1", "", long); !i18n.ErrRateLimited.Is(err) || i18n.From(err).Params["retryAfter"] != "1" {
		t.Errorf("a third from an address = %v", err)
	}
	if err := from("192.0.2.2", "", long); err != nil {
		t.Errorf("the first from another = %v", err)
	}
	wait("192.0.2.2", 3)
	if err := from("192.0.2.3", "", long); !i18n.ErrRateLimited.Is(err) {
		t.Errorf("one more than there are places for = %v", err)
	}
	if err := from("192.0.2.3", ada.known, long); err != nil {
		t.Errorf("one from a browser she signed in with = %v", err)
	}
	// One that only says so is refused like any other, but as late as a wrong
	// password is, so nobody learns from it who is there: in an hour, or when
	// they no longer wait.
	begun := time.Now()
	err := from("192.0.2.3", strings.Replace(ada.known, ada.known[:4], "AAAA", 1), short)
	if took := time.Since(begun); !i18n.ErrRateLimited.Is(err) || took < short {
		t.Errorf("one from a browser that only says it is known = %v after %v", err, took)
	}
	waitFor(t, func() bool {
		h.svc.names.mu.Lock()
		defer h.svc.names.mu.Unlock()
		f := h.svc.names.find(triedAs(nil, "nobody"))
		return f != nil && f.count == 3
	})
	cancel()
	wg.Wait()
	if n := h.svc.signIns.Taken(); n != 0 {
		t.Errorf("once all are answered, %d count", n)
	}
	if _, err := h.visitor().signIn("ada", password); err != nil {
		t.Errorf("once there are places again = %v", err)
	}
}

// Enough failures in a row lock a name out. Those made during the lockout
// neither count nor push its end back.
func TestTriesLockOut(t *testing.T) {
	s := newTries()
	at := time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		after  time.Duration
		locked bool
		until  time.Duration
	}{
		{0, false, 0},
		{0, false, 0},
		{time.Minute, true, 61 * time.Minute},
		{30 * time.Minute, false, 61 * time.Minute},
		{61 * time.Minute, false, 0},
		{62 * time.Minute, false, 0},
		{63 * time.Minute, true, 123 * time.Minute},
	} {
		locked := s.failed("ada", 3, time.Hour, at.Add(tt.after))
		want := time.Time{}
		if tt.until > 0 {
			want = at.Add(tt.until)
		}
		if until := s.lockedUntil("ada"); locked != tt.locked || !until.Equal(want) {
			t.Errorf("a failure after %v = %v, locked until %v, want %v, %v", tt.after, locked, until, tt.locked, want)
		}
	}

	// Of many at the same moment, each counts, and one locks out.
	var wg sync.WaitGroup
	var lockouts atomic.Int32
	for range 12 {
		wg.Go(func() {
			if s.failed("bob", 5, time.Hour, at) {
				lockouts.Add(1)
			}
		})
	}
	wg.Wait()
	if n := lockouts.Load(); n != 1 {
		t.Errorf("12 failures at once lock out %d times", n)
	}
}

// What is tried under a name counts, and is forgotten, the same way whether
// or not anyone has it, so it doesn't say which names exist.
func TestNamesArentToldApart(t *testing.T) {
	h := newHarness(t)
	h.admin("ada")
	p := h.svc.Policy()
	answers := map[string][]i18n.Code{}
	try := func(n int) {
		for _, name := range []string{"ada", "nobody"} {
			for range n {
				_, err := h.visitor().signIn(name, "not the password")
				answers[name] = append(answers[name], i18n.From(err).Code)
			}
		}
	}
	try(p.LockoutAttempts - 1)
	// Someone tries so many other names that those are forgotten.
	for i := range maxTries {
		h.clock.add(time.Millisecond)
		h.svc.names.failed(triedAs(nil, "name"+itoa(i)), p.LockoutAttempts, p.Lockout(), h.clock.now())
	}
	try(p.LockoutAttempts + 1)
	if !slices.Equal(answers["ada"], answers["nobody"]) {
		t.Errorf("the name of a user answers %v, one nobody has %v", answers["ada"], answers["nobody"])
	}
	if last := answers["ada"][len(answers["ada"])-1]; last != auth.ErrLocked.Code {
		t.Errorf("the last one answers %s", last)
	}
}

// Whoever signs in has all their tries again.
func TestSigningInStartsOver(t *testing.T) {
	h := newHarness(t)
	h.admin("ada")
	for round := range 3 {
		for range h.svc.Policy().LockoutAttempts - 1 {
			if _, err := h.visitor().signIn("ada", "not the password"); !auth.ErrBadCredentials.Is(err) {
				t.Fatalf("round %d: a wrong password = %v", round+1, err)
			}
		}
		if _, err := h.visitor().signIn("ada", password); err != nil {
			t.Fatalf("round %d: the right one = %v", round+1, err)
		}
	}
}

func TestTriesMakeRoom(t *testing.T) {
	s := newTries()
	at := time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)
	// The first name is locked out for longer than the others take to come.
	s.failed("locked", 1, 24*time.Hour, at)
	for i := range maxTries + 4 {
		s.failed("name"+itoa(i), 2, time.Hour, at.Add(time.Duration(i+1)*100*time.Millisecond))
	}
	if len(s.m) != maxTries || s.open.Len()+s.shut.Len() != maxTries {
		t.Errorf("%d names are kept, %d in order", len(s.m), s.open.Len()+s.shut.Len())
	}
	for i := range 6 {
		if kept := s.find("name"+itoa(i)) != nil; kept != (i == 5) {
			t.Errorf("name%d is kept: %v", i, kept)
		}
	}
	if s.lockedUntil("locked").IsZero() {
		t.Error("a lockout was forgotten to make room for names that aren't locked out")
	}
	// A name that is kept counts on.
	now := at.Add(20 * time.Hour)
	s.failed("name5", 2, time.Hour, now)
	if until := s.lockedUntil("name5"); !until.Equal(now.Add(time.Hour)) {
		t.Errorf("name5 is locked until %v", until)
	}
	s.forget("name5")
	if until := s.lockedUntil("name5"); !until.IsZero() {
		t.Errorf("a name that signed in is locked until %v", until)
	}
	// Lockouts that are over go first, and when all are locked out, the
	// oldest of those.
	s.failed("name6", 2, time.Hour, now)
	s.failed("new", 2, time.Hour, now)
	s.failed("newer", 2, time.Hour, now.Add(5*time.Hour))
	if s.find("locked") != nil || s.find("name6") == nil || s.find("name7") == nil {
		t.Errorf("a lockout that is over is kept: %v, one that isn't: %v, and a failure: %v",
			s.find("locked") != nil, s.find("name6") != nil, s.find("name7") != nil)
	}
	for i := range maxTries {
		s.failed("other"+itoa(i), 1, time.Hour, now.Add(6*time.Hour))
	}
	s.failed("last", 1, time.Hour, now.Add(6*time.Hour))
	if len(s.m) != maxTries || s.open.Len() != 0 || s.find("other0") != nil || s.find("other1") == nil || s.find("last") == nil {
		t.Errorf("once all are locked out, %d are kept, %d of them open", len(s.m), s.open.Len())
	}
}

// Whoever has a large block of IPv6 addresses gets no more attempts out of
// it than a few smaller ones have.
func TestAttemptsByNetwork(t *testing.T) {
	c := &clock{t: time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)}
	l := newAttempts(c.now)
	taken := func(address func(i int) string) int {
		n := 0
		for i := range 1000 {
			if l.take(address(i)) == nil {
				n++
			}
		}
		return n
	}
	if n := taken(func(int) string { return "192.0.2.1" }); n != attemptBurst {
		t.Errorf("one address had %d attempts", n)
	}
	if n := taken(func(i int) string { return "2001:db8:1:1::" + itoa(i) }); n != attemptBurst {
		t.Errorf("one network had %d attempts", n)
	}
	if n := taken(func(i int) string { return "2001:db8:2:" + itoa(i) + "::1" }); n != attemptBurst*auth.WideShare {
		t.Errorf("one block of networks had %d attempts", n)
	}
	if err := l.take("2001:db8:2:ffff::1"); !i18n.ErrRateLimited.Is(err) || i18n.From(err).Params["retryAfter"] != "1" {
		t.Errorf("one more from there = %v", err)
	}
	if err := l.take("2001:db8:3::1"); err != nil {
		t.Errorf("one from another block = %v", err)
	}
	c.add(attemptEvery)
	if err := l.take("2001:db8:2:ffff::1"); err != nil {
		t.Errorf("once some time passed = %v", err)
	}
	c.add(time.Hour)
	l.prune()
	if len(l.buckets) != 0 {
		t.Errorf("%d networks are kept once they are like new", len(l.buckets))
	}
}

// However many addresses try something, only those that have less than all
// of their attempts are remembered, and they still are.
func TestAttemptsOfManyNetworks(t *testing.T) {
	c := &clock{t: time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)}
	l := newAttempts(c.now)
	for range attemptBurst {
		if err := l.take("192.0.2.1"); err != nil {
			t.Fatal(err)
		}
	}
	most := 0
	for i := range 50000 {
		if err := l.take(fmt.Sprintf("2001:db8:%x::1", i)); err != nil {
			t.Fatal(err)
		}
		if most = max(most, len(l.buckets)); i%1000 == 0 {
			c.add(time.Second)
		}
	}
	if most > 20000 {
		t.Errorf("%d networks were remembered at once", most)
	}
	c.add(attemptEvery - time.Second)
	for range attemptBurst {
		if l.take("192.0.2.1") != nil {
			return
		}
	}
	t.Error("an address that used up its attempts was forgotten")
}

// Anyone can start signing in with a passkey or at a provider and leave it
// at that. Only the latest ones wait for their second half, and those of
// people who are someone already don't count.
func TestSignInsNobodyFinishes(t *testing.T) {
	c := &clock{t: time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)}
	cs := newChallenges(c.now)
	second := cs.put(&challenge{user: "user_ada", purpose: "signin"})
	linking := cs.put(&challenge{purpose: "provider-step-up", session: "sess_ada"})
	first := cs.put(&challenge{purpose: "passkey-signin"})
	for range maxStarted - 1 {
		cs.put(&challenge{purpose: "provider"})
	}
	if _, err := cs.get(first, "passkey-signin"); err != nil {
		t.Errorf("the first of those there is room for = %v", err)
	}
	latest := ""
	for range maxStarted + 10 {
		latest = cs.put(&challenge{purpose: "passkey-signin"})
	}
	if _, err := cs.get(first, "passkey-signin"); !auth.ErrChallengeExpired.Is(err) {
		t.Errorf("the first, once there are too many = %v", err)
	}
	if _, err := cs.get(latest, "passkey-signin"); err != nil {
		t.Errorf("the latest = %v", err)
	}
	for secret, purpose := range map[string]string{second: "signin", linking: "provider-step-up"} {
		if _, err := cs.get(secret, purpose); err != nil {
			t.Errorf("%s of someone who is known = %v", purpose, err)
		}
	}
	if n := len(cs.m); n != maxStarted+2 {
		t.Errorf("%d are kept", n)
	}
}

// The audit log tells what a lockout refused from what was a wrong guess, so
// whoever acts on guesses, such as the firewall's bans, leaves it out.
func TestLockoutRefusalsSayWhy(t *testing.T) {
	h := newHarness(t)
	h.admin("ada")
	h.lockOut("ada")
	h.lockOut("nobody")
	refused := 0
	for _, r := range h.audit("auth.sign_in") {
		if r.Outcome == events.OutcomeDenied && r.Reason == auth.ReasonLockedOut {
			refused++
		}
	}
	if refused != 2 {
		t.Errorf("%d refusals give the lockout as their reason", refused)
	}
}
