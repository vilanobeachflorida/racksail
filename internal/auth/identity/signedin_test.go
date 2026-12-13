package identity

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// What acts for a person after the request that signed them in, such as
// the frame of an add-on's screen, asks the directory whether that sign-in
// still works: it stops with the session, however the session ends, and
// with the token, once it is revoked or expired; and asking doesn't keep a
// session from going idle.
func TestSignedIn(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	h.admin("ada")
	checker, ok := h.svc.Directory().(auth.SignInChecker)
	if !ok {
		t.Fatal("the directory of users doesn't say who is still signed in")
	}
	if checker.SignedIn(ctx, nil) {
		t.Error("nobody is signed in")
	}

	actor, secret := h.signIn("ada")
	if !checker.SignedIn(ctx, actor) {
		t.Fatal("a session just started")
	}
	// The person's own requests keep the session in use; asking doesn't,
	// since what asks, such as an add-on's screen that keeps calling its
	// routes, acts on its own.
	h.clock.add(25 * time.Minute)
	if _, err := h.authenticate(secret); err != nil {
		t.Fatalf("the session in use: %v", err)
	}
	for range 2 {
		h.clock.add(25 * time.Minute)
		if !checker.SignedIn(ctx, actor) {
			t.Fatal("a session in use went idle")
		}
	}
	h.clock.add(11 * time.Minute)
	if checker.SignedIn(ctx, actor) {
		t.Error("asking kept a session from going idle")
	}
	if _, err := h.authenticate(secret); err == nil {
		t.Error("the session idle for over an hour still works")
	}

	actor, _ = h.signIn("ada")
	if err := h.svc.SignOut(ctx, actor); err != nil {
		t.Fatal(err)
	}
	if checker.SignedIn(ctx, actor) {
		t.Error("a session its person signed out of")
	}
	actor, _ = h.signIn("ada")
	other, _ := h.signIn("ada")
	if _, err := h.svc.EndOtherSessions(ctx, actor); err != nil {
		t.Fatal(err)
	}
	if checker.SignedIn(ctx, other) || !checker.SignedIn(ctx, actor) {
		t.Error("ending the other sessions ends only theirs")
	}

	created, err := h.svc.CreateToken(ctx, actor, TokenInput{Name: "deploys"})
	if err != nil {
		t.Fatal(err)
	}
	token, err := h.bearer(created.Token, client.IP)
	if err != nil {
		t.Fatal(err)
	}
	if !checker.SignedIn(ctx, token) {
		t.Fatal("a token just made")
	}
	if err := h.svc.RevokeMyToken(ctx, actor, created.ID); err != nil {
		t.Fatal(err)
	}
	if checker.SignedIn(ctx, token) {
		t.Error("a revoked token")
	}
	soon := h.clock.now().Add(time.Hour)
	short, err := h.svc.CreateToken(ctx, actor, TokenInput{Name: "short", ExpiresAt: &soon})
	if err != nil {
		t.Fatal(err)
	}
	if token, err = h.bearer(short.Token, client.IP); err != nil {
		t.Fatal(err)
	}
	h.clock.add(2 * time.Hour)
	if checker.SignedIn(ctx, token) {
		t.Error("an expired token")
	}

	// Turned off, a person's sessions stop.
	h.user("bob", store.ServerScope(), auth.Grant{Role: auth.RoleReadOnly, Scope: store.ServerScope()})
	bob, _ := h.signIn("bob")
	if !checker.SignedIn(ctx, bob) {
		t.Fatal("bob's session")
	}
	if _, err := h.update(root(), bob.ID, func(s *UserSpec) { s.Disabled = true }); err != nil {
		t.Fatal(err)
	}
	if checker.SignedIn(ctx, bob) {
		t.Error("the session of someone turned off")
	}
	// Signed in without a session, as racksail dev signs its developer in,
	// there is nothing to sign out of.
	if !checker.SignedIn(ctx, &auth.Actor{Type: auth.ActorUser, ID: store.NewID(PrefixUser)}) {
		t.Error("a person signed in without a session")
	}
}

// announced waits a moment for Changed's channel to close.
func announced(t *testing.T, what string, changed <-chan struct{}) {
	t.Helper()
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		t.Errorf("%s wasn't announced", what)
	}
}

// What goes on acting for someone, as a live stream does, asks who they are
// now: nobody once what they signed in with stops working or they may no
// longer use the panel from where they act, and otherwise someone with the
// grants they would act with now. Changed says when to ask again.
func TestCurrent(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	h.admin("ada")
	shop := h.createAccount("shop", "")
	owner := auth.Grant{Role: auth.RoleOwner, Scope: store.AccountScope(shop)}
	h.user("bob", store.AccountScope(shop), owner)
	bob, _ := h.signIn("bob")
	now, err := h.svc.Current(ctx, bob)
	if err != nil || now == nil || !slices.EqualFunc(now.Grants, bob.Grants, auth.Grant.Equal) {
		t.Fatalf("bob as he signed in = %+v, %v", now, err)
	}
	created, err := h.svc.CreateToken(ctx, bob, TokenInput{Name: "deploys", Permissions: []string{"*.read"}})
	if err != nil {
		t.Fatal(err)
	}
	token, err := h.bearer(created.Token, client.IP)
	if err != nil {
		t.Fatal(err)
	}

	// Other grants are his from then on, and narrowed for his token.
	changed := h.svc.Changed()
	readOnly := auth.Grant{Role: auth.RoleReadOnly, Scope: store.AccountScope(shop)}
	if _, err := h.update(root(), bob.ID, func(s *UserSpec) { s.Grants = []auth.Grant{readOnly} }); err != nil {
		t.Fatal(err)
	}
	announced(t, "a change of bob's grants", changed)
	if now, err = h.svc.Current(ctx, bob); err != nil || now == nil || len(now.Grants) != 1 || now.Grants[0].Role != auth.RoleReadOnly {
		t.Errorf("bob once read-only = %+v, %v", now, err)
	}
	if now, err = h.svc.Current(ctx, token); err != nil || now == nil || len(now.Grants) != 1 ||
		now.Grants[0].Role != auth.RoleReadOnly || !slices.Equal(now.Grants[0].Limit, []string{"*.read"}) {
		t.Errorf("bob's token once he's read-only = %+v, %v", now, err)
	}

	// An address the sign-in policy keeps out is nobody's.
	changed = h.svc.Changed()
	h.svc.SetPolicy(SignInPolicySpec{AllowFrom: []string{"192.0.2.0/24"}})
	announced(t, "a new sign-in policy", changed)
	if now, _ := h.svc.Current(ctx, bob); now != nil {
		t.Errorf("bob from outside the allowed networks = %+v", now)
	}
	h.svc.SetPolicy(SignInPolicySpec{})

	changed = h.svc.Changed()
	if err := h.svc.RevokeMyToken(ctx, bob, created.ID); err != nil {
		t.Fatal(err)
	}
	announced(t, "revoking a token", changed)
	if now, _ := h.svc.Current(ctx, token); now != nil {
		t.Errorf("a revoked token = %+v", now)
	}

	changed = h.svc.Changed()
	if err := h.svc.SignOut(ctx, bob); err != nil {
		t.Fatal(err)
	}
	announced(t, "signing out", changed)
	if now, _ := h.svc.Current(ctx, bob); now != nil {
		t.Errorf("a session signed out of = %+v", now)
	}

	bob, _ = h.signIn("bob")
	changed = h.svc.Changed()
	if _, err := h.update(root(), bob.ID, func(s *UserSpec) { s.Disabled = true }); err != nil {
		t.Fatal(err)
	}
	announced(t, "turning bob off", changed)
	if now, _ := h.svc.Current(ctx, bob); now != nil {
		t.Errorf("someone turned off = %+v", now)
	}

	// Sessions also end by going idle, which nothing announces.
	ada, _ := h.signIn("ada")
	h.clock.add(61 * time.Minute)
	if now, _ := h.svc.Current(ctx, ada); now != nil {
		t.Errorf("a session idle for over an hour = %+v", now)
	}
	// Signed in without a session, there is nothing to end.
	dev := &auth.Actor{Type: auth.ActorUser, Name: "developer", Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}}
	if now, err := h.svc.Current(ctx, dev); err != nil || now != dev {
		t.Errorf("racksail dev's developer = %+v, %v", now, err)
	}
}

// What a person does through a session outside the panel's requests, such
// as typing in a terminal they opened, keeps the session from going idle
// as their requests do, but brings back no session that went idle or ended.
func TestRecordActivity(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	h.admin("ada")
	dir := h.svc.Directory()
	checker, recorder := dir.(auth.SignInChecker), dir.(auth.ActivityRecorder)
	actor, _ := h.signIn("ada")
	for range 3 {
		h.clock.add(40 * time.Minute)
		recorder.RecordActivity(ctx, actor)
		if !checker.SignedIn(ctx, actor) {
			t.Fatal("a session someone kept working in went idle")
		}
	}
	h.clock.add(61 * time.Minute)
	recorder.RecordActivity(ctx, actor)
	if checker.SignedIn(ctx, actor) {
		t.Error("working in a session brought it back once it was idle")
	}
	actor, _ = h.signIn("ada")
	if err := h.svc.SignOut(ctx, actor); err != nil {
		t.Fatal(err)
	}
	recorder.RecordActivity(ctx, actor)
	if checker.SignedIn(ctx, actor) {
		t.Error("working in a session brought it back once it was signed out of")
	}
	recorder.RecordActivity(ctx, nil)
}
