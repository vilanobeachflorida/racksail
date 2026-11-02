package shares

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// Samba locks share users out by the module's settings, and someone can
// let a user back in before the lockout ends; one turned off stays so.
func TestSambaLockout(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	in := SambaLockoutInput{Attempts: 10, Minutes: 15}
	if res, err := ApplySambaLockout.Call(ctx, c, in, agent.CallOptions{}); err != nil || res.Changed {
		t.Fatalf("without Samba = %+v, %v", res, err)
	}
	installSamba(t, c)
	if res, err := ApplySambaLockout.Call(ctx, c, in, agent.CallOptions{Check: true}); err != nil || !res.Changed {
		t.Fatalf("the check = %+v, %v", res, err)
	}
	if policies, _ := simReadPolicies(ctx, m); policies["bad lockout attempt"] != 0 {
		t.Fatal("the check set Samba's lockouts")
	}
	for i, want := range []bool{true, false} {
		if res, err := ApplySambaLockout.Call(ctx, c, in, agent.CallOptions{}); err != nil || res.Changed != want {
			t.Fatalf("setting the lockouts %d = %+v, %v", i, res, err)
		}
	}
	policies, err := simReadPolicies(ctx, m)
	if err != nil || policies["bad lockout attempt"] != 10 || policies["lockout duration"] != 15 || policies["reset count minutes"] != 15 {
		t.Errorf("Samba's policies = %v, %v", policies, err)
	}
	if res, err := ApplySambaLockout.Call(ctx, c, SambaLockoutInput{Attempts: 5, Minutes: 15}, agent.CallOptions{}); err != nil || !res.Changed {
		t.Errorf("fewer attempts = %+v, %v", res, err)
	}
	if policies, _ := simReadPolicies(ctx, m); policies["bad lockout attempt"] != 5 {
		t.Errorf("the attempts are %d", policies["bad lockout attempt"])
	}
	for _, bad := range []SambaLockoutInput{{Attempts: 2, Minutes: 15}, {Attempts: 101, Minutes: 15}, {Attempts: 10}, {Attempts: 10, Minutes: 1441}} {
		if bad.Validate() == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}

	// alice gave too many wrong passwords; bob did too, and is turned off.
	if err := simWritePassdb(ctx, m, []simAccount{
		{user: unixUser("alice"), password: "correct horse", locked: true, wrong: 10},
		{user: unixUser("bob"), password: "battery staple", disabled: true, locked: true, wrong: 4},
		{user: unixUser("carol"), password: "tr0ub4dor&3"},
		{user: unixUser("dave"), password: "hunter2hunter2", wrong: 2},
	}); err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{"alice", "bob", "dave"} {
		if res, err := ResetSambaLockout.Call(ctx, c, SambaUserName{User: unixUser(user)}, agent.CallOptions{}); err != nil || !res.Changed {
			t.Errorf("letting %s back in = %+v, %v", user, res, err)
		}
	}
	accts, err := simReadPassdb(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range accts {
		if a.locked || a.wrong != 0 || a.disabled != (a.user == unixUser("bob")) {
			t.Errorf("%s's account = %+v", a.user, a)
		}
	}
	for _, user := range []string{"alice", "carol", "erin"} {
		if res, err := ResetSambaLockout.Call(ctx, c, SambaUserName{User: unixUser(user)}, agent.CallOptions{}); err != nil || res.Changed {
			t.Errorf("letting %s back in again = %+v, %v", user, res, err)
		}
	}
}

// signedIn reports whether the WebDAV server signs a user in with a
// password.
func signedIn(t *testing.T, m *sim.Machine, user, password string) bool {
	t.Helper()
	st, err := loadSignIns(context.Background(), m.Backend().Files)
	if err != nil {
		t.Fatal(err)
	}
	hash, ok := st.active.get(user)
	return ok && bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// A share user locked out of WebDAV keeps their sign-in apart until the
// lockout ends by the server's clock, with a new password set meanwhile,
// and is let back in then, or sooner when someone says so.
func TestWebDAVLockouts(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	now := time.Date(2026, 10, 26, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	wait := func(d time.Duration) { mu.Lock(); defer mu.Unlock(); now = now.Add(d) }
	m := sim.New(sim.Options{Hostname: "nas", Clock: clock})
	c := agent.NewLocal(m.Backend(), nil)
	install(t, c, "apache2")
	ensure := func(in WebDAVUserInput) WebDAVUserResult {
		t.Helper()
		res, err := EnsureWebDAVUser.Call(ctx, c, in, agent.CallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	lock := func(user string, minutes int) WebDAVLockResult {
		t.Helper()
		res, err := LockWebDAVUser.Call(ctx, c, WebDAVLockInput{User: user, Minutes: minutes}, agent.CallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	ensure(WebDAVUserInput{User: "ann", Password: "first password", SetPassword: true})

	res := lock("ann", 15)
	if !res.Changed || !res.Until.Equal(now.Add(15*time.Minute)) || signedIn(t, m, "ann", "first password") {
		t.Fatalf("locking ann out = %+v", res)
	}
	if again := lock("ann", 5); again.Changed || !again.Until.Equal(res.Until) {
		t.Errorf("a shorter lockout on top = %+v; the longer one lasts", again)
	}
	// Her plans keep her out, and a new password waits with her sign-in.
	if r := ensure(WebDAVUserInput{User: "ann", Password: "first password"}); r.Changed || !r.LockedUntil.Equal(res.Until) {
		t.Errorf("her plan = %+v", r)
	}
	if r := ensure(WebDAVUserInput{User: "ann", Password: "second password", SetPassword: true}); !r.Changed || !r.LockedUntil.Equal(res.Until) {
		t.Errorf("a new password = %+v", r)
	}
	all := WebDAVUsersInput{Users: []WebDAVUserInput{{User: "ann", Password: "second password"}}}
	if r, err := EnsureWebDAVUsers.Call(ctx, c, all, agent.CallOptions{}); err != nil || r.Changed {
		t.Errorf("the shares' plan = %+v, %v", r, err)
	}
	if signedIn(t, m, "ann", "first password") || signedIn(t, m, "ann", "second password") {
		t.Fatal("ann signs in while she is locked out")
	}
	// Let back in sooner, with the new password.
	for i, want := range []bool{true, false} {
		if r, err := UnlockWebDAVUser.Call(ctx, c, WebDAVUserName{User: "ann"}, agent.CallOptions{}); err != nil || r.Changed != want {
			t.Fatalf("letting ann back in %d = %+v, %v", i, r, err)
		}
	}
	if !signedIn(t, m, "ann", "second password") {
		t.Error("ann doesn't sign in with her new password")
	}

	// The lockout ends with the server's clock.
	lock("ann", 15)
	wait(10 * time.Minute)
	rel, err := ReleaseWebDAVLocks.Call(ctx, c, agent.Empty{}, agent.CallOptions{})
	if err != nil || rel.Changed || len(rel.Locked) != 1 || rel.Locked[0].User != "ann" {
		t.Fatalf("ten minutes in = %+v, %v", rel, err)
	}
	wait(6 * time.Minute)
	if rel, err = ReleaseWebDAVLocks.Call(ctx, c, agent.Empty{}, agent.CallOptions{}); err != nil || !slices.Equal(rel.Released, []string{"ann"}) || len(rel.Locked) != 0 {
		t.Fatalf("after the lockout = %+v, %v", rel, err)
	}
	if !signedIn(t, m, "ann", "second password") || fileThere(ctx, m, webdavLockedFile) {
		t.Error("ann isn't let back in, or the lockouts' file stays")
	}
	// Her own plan lets her back in too, once the lockout ended.
	lock("ann", 1)
	wait(2 * time.Minute)
	if r := ensure(WebDAVUserInput{User: "ann", Password: "second password"}); !r.Changed || !r.LockedUntil.IsZero() || !signedIn(t, m, "ann", "second password") {
		t.Errorf("her plan after the lockout = %+v", r)
	}
	// Turned off while locked out, nothing of her sign-in is kept.
	lock("ann", 15)
	if r := ensure(WebDAVUserInput{User: "ann", Disabled: true}); !r.Changed {
		t.Errorf("turning her off = %+v", r)
	}
	if st, err := loadSignIns(ctx, m.Backend().Files); err != nil || len(st.active) != 0 || len(st.locked) != 0 {
		t.Errorf("her sign-ins = %+v, %v", st, err)
	}
	// Nobody without a sign-in is locked out, and removing a user removes
	// the sign-in their lockout keeps.
	if r := lock("ben", 15); r.Changed || !r.Until.IsZero() {
		t.Errorf("locking out ben, who has no sign-in = %+v", r)
	}
	ensure(WebDAVUserInput{User: "ann", Password: "second password"})
	lock("ann", 15)
	if r, err := DeleteWebDAVUser.Call(ctx, c, WebDAVUserName{User: "ann"}, agent.CallOptions{}); err != nil || !r.Changed || fileThere(ctx, m, webdavLockedFile) {
		t.Errorf("removing ann = %+v, %v", r, err)
	}
	for _, bad := range []WebDAVLockInput{{User: "Ann", Minutes: 15}, {User: "ann"}, {User: "ann", Minutes: 1441}} {
		if bad.Validate() == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
}

// The share users' plans, the shares' and the lockouts change the sign-in
// files at the same time; none loses what another did.
func TestWebDAVSignInsTakeTurns(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	install(t, c, "apache2")
	var wg sync.WaitGroup
	users := []string{"ann", "ben", "cat", "dan", "eve", "fay"}
	for i, u := range users {
		wg.Add(1)
		go func() {
			defer wg.Done()
			in := WebDAVUserInput{User: u, Password: u + "'s password", SetPassword: true}
			var err error
			if i%2 == 0 {
				_, err = EnsureWebDAVUser.Call(ctx, c, in, agent.CallOptions{})
			} else {
				_, err = EnsureWebDAVUsers.Call(ctx, c, WebDAVUsersInput{Users: []WebDAVUserInput{in}}, agent.CallOptions{})
			}
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	for _, u := range users {
		if !signedIn(t, m, u, u+"'s password") {
			t.Errorf("%s's sign-in was lost", u)
		}
	}
}

// logWrongPassword logs what Apache logs when a share user gives a wrong
// password.
func logWrongPassword(m *sim.Machine, user string) {
	m.Log(webdavAppUnit, system.PriorityInfo, fmt.Sprintf(`[auth_basic:error] AH01617: user %s: authentication failure for "/Media/": Password Mismatch`, user))
}

func TestParseWrongPassword(t *testing.T) {
	for line, want := range map[string]string{
		`[auth_basic:error] AH01617: user alice: authentication failure for "/Media/": Password Mismatch`: "alice",
		`[auth_basic:error] AH01618: user mallory not found: /Media/`:                                     "",
		`[authz_core:error] AH01630: client denied: AH01617: user alice: authentication failure for "/"`:  "",
		`[auth_basic:error] AH01617: user Alice: authentication failure for "/Media/": Password Mismatch`: "",
		`[auth_basic:error] AH01617: user alice x: authentication failure for "/Media/"`:                  "",
	} {
		if got, ok := parseWrongPassword(line); got != want || ok != (want != "") {
			t.Errorf("%s: %q, %v", line, got, ok)
		}
	}
}

// Wrong passwords given over WebDAV lock a share user out once they are as
// many as the settings allow, which an event says; letting them back in,
// or the end of the lockout, gives them their sign-in back. Samba gets the
// same settings for its own lockouts.
func TestSignInWatch(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	// The test drives the watcher itself.
	if err := te.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	server := store.ServerScope()
	alice, bob, media := store.NewID("shuser"), store.NewID("shuser"), store.NewID("share")
	te.apply(t, "Media",
		create(t, User.Name(), alice, server, UserSpec{Name: "alice"}, map[string]string{"password": "correct horse"}),
		create(t, User.Name(), bob, server, UserSpec{Name: "bob"}, map[string]string{"password": "battery staple"}),
		create(t, Share.Name(), media, server, ShareSpec{Name: "Media", Protocols: Protocols{SMB: true, WebDAV: true},
			Access: []Grant{{User: alice, Access: AccessWrite}, {User: bob, Access: AccessRead}}}, nil))
	te.makeVolumes(t, media)
	te.setSettings(t, map[string]any{"lockoutAttempts": 3, "lockoutMinutes": 10})
	if err := te.Runner.Reconcile(ctx, media, nil); err != nil {
		t.Fatal(err)
	}
	te.Settle(t)
	if policies, err := simReadPolicies(ctx, te.Machine); err != nil || policies["bad lockout attempt"] != 3 || policies["lockout duration"] != 10 {
		t.Errorf("Samba's lockouts = %v, %v", policies, err)
	}

	w := te.m.signIns
	poll := func() {
		t.Helper()
		if err := w.poll(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// What was logged before the watcher started counts for nothing.
	for range 3 {
		logWrongPassword(te.Machine, "alice")
	}
	poll()
	if !signsIn(t, te, "alice", "correct horse") {
		t.Fatal("wrong passwords from before the watcher started locked alice out")
	}
	for range 3 {
		logWrongPassword(te.Machine, "alice")
	}
	logWrongPassword(te.Machine, "bob")
	logWrongPassword(te.Machine, "bob")
	te.Machine.Log(webdavAppUnit, system.PriorityInfo, `[auth_basic:error] AH01618: user mallory not found: /Media/`)
	poll()
	u := te.user(t, alice)
	if !u.Status.LockedUntil.After(time.Now()) || signsIn(t, te, "alice", "correct horse") {
		t.Fatalf("alice isn't locked out: %+v", u.Status)
	}
	if !signsIn(t, te, "bob", "battery staple") || !te.user(t, bob).Status.LockedUntil.IsZero() {
		t.Error("bob, who gave two wrong passwords, is locked out")
	}
	if got := te.events(t, alice); !slices.Contains(got, EventUserLockedOut) {
		t.Errorf("alice's events = %v", got)
	}
	// Her own reconcile keeps her out, and says until when.
	if err := te.Runner.Reconcile(ctx, alice, nil); err != nil {
		t.Fatal(err)
	}
	if got := te.user(t, alice).Status.LockedUntil; !got.Equal(u.Status.LockedUntil) || signsIn(t, te, "alice", "correct horse") {
		t.Errorf("after her reconcile alice is locked until %v", got)
	}
	// Someone lets her back in.
	te.apply(t, "Let alice in", action(User.Name(), alice, actionUnlock, nil))
	if !signsIn(t, te, "alice", "correct horse") || !te.user(t, alice).Status.LockedUntil.IsZero() {
		t.Error("letting alice back in didn't")
	}
	if got := te.events(t, alice); !slices.Contains(got, "shares.user.unlocked") {
		t.Errorf("alice's events = %v", got)
	}

	// Locked out again, the lockout ends when the server says so.
	for range 3 {
		logWrongPassword(te.Machine, "alice")
	}
	poll()
	if signsIn(t, te, "alice", "correct horse") {
		t.Fatal("alice isn't locked out again")
	}
	st, err := loadSignIns(ctx, te.Machine.Backend().Files)
	if err != nil || len(st.locked) != 1 {
		t.Fatalf("the lockouts = %+v, %v", st.locked, err)
	}
	// As if the lockout's minutes went by.
	expired := strings.Replace(string(st.locked.render()), fmt.Sprint(st.locked[0].Until.Unix()), fmt.Sprint(time.Now().Add(-time.Minute).Unix()), 1)
	if err := te.Machine.Backend().Files.WriteFile(ctx, webdavLockedFile, []byte(expired), signInMode, rootOwner); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	w.released = time.Time{}
	w.mu.Unlock()
	poll()
	if !signsIn(t, te, "alice", "correct horse") || !te.user(t, alice).Status.LockedUntil.IsZero() {
		t.Error("alice isn't let back in once her lockout ended")
	}

	// Nothing is watched while no share is reached over WebDAV.
	te.apply(t, "SMB alone", change(t, Share.Name(), media, ShareSpec{Name: "Media", Protocols: Protocols{SMB: true},
		Access: []Grant{{User: alice, Access: AccessWrite}, {User: bob, Access: AccessRead}}}, nil))
	poll()
	if w.started || w.cursor != "" {
		t.Error("the watcher still reads the WebDAV server's log")
	}
}

// The lockouts' health check says wrong passwords given over WebDAV lock
// nobody out once the watcher has failed to read the WebDAV server's log
// for a minute, and no sooner, and stops once a read works again.
func TestSignInWatchHealth(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	w := newSignInWatch(New())
	w.now = func() time.Time { return now }
	if err := w.healthy(ctx, nil); err != nil {
		t.Fatalf("a watcher that never read anything: %v", err)
	}
	gone := errors.New("the journal is gone")
	w.noteResult(gone)
	now = now.Add(30 * time.Second)
	w.noteResult(gone)
	if err := w.healthy(ctx, nil); err != nil {
		t.Errorf("after 30 seconds of failed reads: %v", err)
	}
	now = now.Add(time.Minute)
	if err := w.healthy(ctx, nil); !errors.Is(err, gone) || !strings.Contains(err.Error(), "since 2026-11-01T12:00:00Z") {
		t.Errorf("after a minute and a half of failed reads: %v", err)
	}
	w.noteResult(nil)
	if err := w.healthy(ctx, nil); err != nil {
		t.Errorf("once a read works: %v", err)
	}
	// A failure after that counts from when it happened.
	w.noteResult(gone)
	if err := w.healthy(ctx, nil); err != nil {
		t.Errorf("right after a new failure: %v", err)
	}
}
