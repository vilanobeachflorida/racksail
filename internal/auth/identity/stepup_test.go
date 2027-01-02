package identity

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// signsInAs is a provider with its own page that signs in whoever the
// query says, as a person picking an account at an OpenID Connect
// provider would.
type signsInAs struct{}

func (signsInAs) Method() auth.ProviderMethod { return auth.MethodRedirect }

func (signsInAs) Begin(ctx context.Context, callback string) (string, []byte, error) {
	return "https://idp.example/authorize?redirect_uri=" + url.QueryEscape(callback), []byte("nonce"), nil
}

func (signsInAs) Complete(ctx context.Context, state []byte, callback string, q url.Values) (*auth.ExternalIdentity, error) {
	if string(state) != "nonce" || q.Get("sub") == "" {
		return nil, auth.ErrBadCredentials.New()
	}
	return &auth.ExternalIdentity{Subject: q.Get("sub"), Email: q.Get("sub") + "@example.test"}, nil
}

// freshSignsInAs is signsInAs that can ask for a new sign-in, as the
// OpenID Connect add-on does with prompt=login, and says when the person
// signed in: as the query's at says, the moment they come back after a new
// sign-in it asked for, or nothing when the query says it's silent.
type freshSignsInAs struct{ now func() time.Time }

func (freshSignsInAs) Method() auth.ProviderMethod { return auth.MethodRedirect }

func (freshSignsInAs) Begin(ctx context.Context, callback string) (string, []byte, error) {
	return signsInAs{}.Begin(ctx, callback)
}

func (freshSignsInAs) BeginFresh(ctx context.Context, callback string) (string, []byte, error) {
	return "https://idp.example/authorize?prompt=login&redirect_uri=" + url.QueryEscape(callback), []byte("fresh"), nil
}

func (p freshSignsInAs) Complete(ctx context.Context, state []byte, callback string, q url.Values) (*auth.ExternalIdentity, error) {
	if string(state) != "nonce" && string(state) != "fresh" {
		return nil, auth.ErrBadCredentials.New()
	}
	id, err := signsInAs{}.Complete(ctx, []byte("nonce"), callback, q)
	if err != nil {
		return nil, err
	}
	switch {
	case q.Get("silent") != "":
	case q.Get("at") != "":
		at, err := time.Parse(time.RFC3339, q.Get("at"))
		if err != nil {
			return nil, err
		}
		id.SignedInAt = at
	case string(state) == "fresh":
		id.SignedInAt = p.now()
	}
	return id, nil
}

// People who sign in through an outside directory have no password here.
// They confirm it's them with their password there, and a password sent
// for here, which nothing could match, isn't held against them.
func TestDirectoryPeopleConfirmWithTheirDirectory(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	shop := h.createAccount("shop", "")
	h.provide(hooks.AuthProvider, "ldap", func(json.RawMessage) (any, error) { return ldap{secret: "x"}, nil })
	dir := h.connect(ProviderSpec{
		Capability: "identity", Provider: "ldap", Title: "Company directory",
		Match: "username", NewUsers: true, NewUserGrants: []auth.Grant{{Role: auth.RoleReadOnly, Scope: store.AccountScope(shop)}},
	})
	res, err := h.svc.SignIn(ctx, SignInInput{Username: "carol", Password: "directory pass x"}, "", client)
	if err != nil || res.Issued == nil {
		t.Fatalf("signing in through the directory = %+v, %v", res, err)
	}
	carol := h.actor(res.Issued.Secret)

	methods := h.svc.StepUpMethods(ctx, carol)
	if !slices.Equal(methods, []string{"directory:" + string(dir)}) {
		t.Fatalf("methods = %v", methods)
	}
	if titles := h.svc.StepUpTitles(ctx, methods); titles["directory:"+string(dir)] != "Company directory" {
		t.Errorf("titles = %v", titles)
	}

	// However often she sends one, a password for here locks nobody out.
	for range DefaultPolicy().LockoutAttempts + 1 {
		if _, err := h.svc.StepUp(ctx, carol, StepUpInput{Password: "directory pass x"}, client, ""); !auth.ErrNoPassword.Is(err) {
			t.Fatalf("a password for here = %v", err)
		}
	}
	if u := h.get(carol.ID); u.Locked(h.clock.now()) {
		t.Fatal("passwords nothing checked locked her out")
	}
	if _, err := h.svc.SignIn(ctx, SignInInput{Username: "carol", Password: "directory pass x"}, "", client); err != nil {
		t.Errorf("signing in through the directory after them = %v", err)
	}

	// The directory checks hers, and a wrong one counts as when signing in.
	if _, err := h.svc.StepUp(ctx, carol, StepUpInput{Provider: dir, Password: "guess"}, client, ""); !auth.ErrWrongPassword.Is(err) {
		t.Errorf("a wrong directory password = %v", err)
	}
	failed := h.audit("auth.step_up")
	if len(failed) != 1 || failed[0].Outcome != events.OutcomeFailed || failed[0].Reason != "wrong password at Company directory" {
		t.Errorf("the failure isn't audited: %+v", failed)
	}
	issued, err := h.svc.StepUp(ctx, carol, StepUpInput{Provider: dir, Password: "directory pass x"}, client, "")
	if err != nil || issued == nil || !issued.Session.SteppedUpAt.Equal(h.clock.now()) {
		t.Fatalf("the directory password = %+v, %v", issued, err)
	}
	if !h.svc.SteppedUp(h.actor(issued.Secret)) {
		t.Error("the session isn't confirmed")
	}
	if _, err := h.authenticate(res.Issued.Secret); err == nil {
		t.Error("the cookie from before still works")
	}

	// Only a directory she signs in with checks it.
	other := h.connect(ProviderSpec{Capability: "identity", Provider: "ldap", Title: "Another directory"})
	if _, err := h.svc.StepUp(ctx, h.actor(issued.Secret), StepUpInput{Provider: other, Password: "directory pass x"}, client, ""); !store.ErrNotFound.Is(err) {
		t.Errorf("a directory she isn't linked to = %v", err)
	}
}

// People who sign in on an outside provider's page confirm it's them by
// signing in there again, as themselves.
func TestRedirectPeopleConfirmOnTheProvidersPage(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	h.provide(hooks.AuthProvider, "oidc", func(json.RawMessage) (any, error) { return signsInAs{}, nil })
	sso := h.connect(ProviderSpec{Capability: "identity", Provider: "oidc", Title: "Single sign-on", Match: "email"})
	shop := h.createAccount("shop", "")
	callback := "https://panel.example.test/api/v1/auth/providers/" + string(sso) + "/callback"
	signIn := func(name string) (*auth.Actor, string) {
		t.Helper()
		if _, err := h.create(root(), store.AccountScope(shop), UserSpec{Username: name, Email: name + "@example.test",
			Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: store.AccountScope(shop)}}}); err != nil {
			t.Fatal(err)
		}
		_, state, err := h.svc.BeginProviderSignIn(ctx, sso, callback, false, "", client)
		if err != nil {
			t.Fatal(err)
		}
		res, err := h.svc.CompleteProviderSignIn(ctx, state, callback, url.Values{"sub": {name}}, "", client)
		if err != nil || res.Issued == nil {
			t.Fatalf("signing in as %s = %+v, %v", name, res, err)
		}
		return h.actor(res.Issued.Secret), res.Issued.Secret
	}
	ada, secret := signIn("ada")
	signIn("bob")

	methods := h.svc.StepUpMethods(ctx, ada)
	if !slices.Equal(methods, []string{"redirect:" + string(sso)}) {
		t.Fatalf("methods = %v", methods)
	}
	if titles := h.svc.StepUpTitles(ctx, methods); titles["redirect:"+string(sso)] != "Single sign-on" {
		t.Errorf("titles = %v", titles)
	}

	// Signing in there as someone else confirms nothing.
	_, state, err := h.svc.BeginStepUpRedirect(ctx, ada, sso, callback, client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.CompleteProviderSignIn(ctx, state, callback, url.Values{"sub": {"bob"}}, "", client); !auth.ErrSomeoneElse.Is(err) {
		t.Errorf("signing in there as bob = %v", err)
	}
	if h.svc.SteppedUp(h.actor(secret)) {
		t.Fatal("signing in as someone else confirmed the session")
	}

	h.clock.add(time.Minute)
	to, state, err := h.svc.BeginStepUpRedirect(ctx, ada, sso, callback, client)
	if err != nil || !strings.HasPrefix(to, "https://idp.example/authorize") {
		t.Fatalf("begin = %q, %v", to, err)
	}
	ret, err := h.svc.CompleteProviderSignIn(ctx, state, callback, url.Values{"sub": {"ada"}}, "", client)
	if err != nil || !ret.SteppedUp || ret.SignInResult != nil || ret.Reissued == nil || string(ret.Reissued.Session.ID) != ada.SessionID {
		t.Fatalf("back from the provider = %+v, %v", ret, err)
	}
	if !ret.Reissued.Session.SteppedUpAt.Equal(h.clock.now()) || !h.svc.SteppedUp(h.actor(ret.Reissued.Secret)) {
		t.Error("the session isn't confirmed")
	}
	if _, err := h.authenticate(secret); err == nil {
		t.Error("the cookie from before still works")
	}
	if _, err := h.svc.CompleteProviderSignIn(ctx, state, callback, url.Values{"sub": {"ada"}}, "", client); !auth.ErrChallengeExpired.Is(err) {
		t.Errorf("a state counts once: %v", err)
	}
	var outcomes []events.Outcome
	for _, r := range h.audit("auth.step_up") {
		outcomes = append(outcomes, r.Outcome)
	}
	if !slices.Contains(outcomes, events.OutcomeFailed) || !slices.Contains(outcomes, events.OutcomeSuccess) {
		t.Errorf("audited outcomes = %v", outcomes)
	}

	// Only a provider she signs in with can confirm it.
	h.provide(hooks.AuthProvider, "other", func(json.RawMessage) (any, error) { return signsInAs{}, nil })
	other := h.connect(ProviderSpec{Capability: "identity", Provider: "other", Title: "Another provider"})
	if _, _, err := h.svc.BeginStepUpRedirect(ctx, ada, other, callback, client); !store.ErrNotFound.Is(err) {
		t.Errorf("a provider she isn't linked to = %v", err)
	}
}

// Confirming it's the person on a provider's page asks a provider that can
// for a new sign-in, so a session they still have there, as in a browser
// left open, doesn't confirm it for them. A provider that says when they
// signed in must say it was since they left for its page.
func TestConfirmingOnAProvidersPageTakesANewSignIn(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	h.provide(hooks.AuthProvider, "oidc", func(json.RawMessage) (any, error) { return freshSignsInAs{now: h.clock.now}, nil })
	sso := h.connect(ProviderSpec{Capability: "identity", Provider: "oidc", Title: "Single sign-on", Match: "email"})
	shop := h.createAccount("shop", "")
	if _, err := h.create(root(), store.AccountScope(shop), UserSpec{Username: "ada", Email: "ada@example.test",
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: store.AccountScope(shop)}}}); err != nil {
		t.Fatal(err)
	}
	callback := "https://panel.example.test/api/v1/auth/providers/" + string(sso) + "/callback"

	// Signing in asks for nothing more than usual.
	to, state, err := h.svc.BeginProviderSignIn(ctx, sso, callback, false, "", client)
	if err != nil || strings.Contains(to, "prompt=login") {
		t.Fatalf("begin signing in = %q, %v", to, err)
	}
	res, err := h.svc.CompleteProviderSignIn(ctx, state, callback, url.Values{"sub": {"ada"}}, "", client)
	if err != nil || res.Issued == nil {
		t.Fatalf("signing in = %+v, %v", res, err)
	}
	ada, secret := h.actor(res.Issued.Secret), res.Issued.Secret
	startedAt := h.clock.now()
	h.clock.add(time.Hour)

	for _, tc := range []struct {
		name  string
		query url.Values
	}{
		{"a sign-in from before", url.Values{"at": {startedAt.Format(time.RFC3339)}}},
		{"a sign-in from the future", url.Values{"at": {h.clock.now().Add(time.Hour).Format(time.RFC3339)}}},
		{"not saying when", url.Values{"silent": {"1"}}},
	} {
		to, state, err := h.svc.BeginStepUpRedirect(ctx, ada, sso, callback, client)
		if err != nil || !strings.Contains(to, "prompt=login") {
			t.Fatalf("%s: begin = %q, %v", tc.name, to, err)
		}
		tc.query.Set("sub", "ada")
		if _, err := h.svc.CompleteProviderSignIn(ctx, state, callback, tc.query, "", client); !auth.ErrNotSignedInAgain.Is(err) {
			t.Errorf("%s = %v", tc.name, err)
		}
	}
	if h.svc.SteppedUp(h.actor(secret)) {
		t.Fatal("a sign-in from before confirmed the session")
	}
	if f := h.svc.names.m[triedAs(h.get(ada.ID), "ada")]; f != nil {
		t.Errorf("providers' answers counted %d failures against her", f.count)
	}
	// The log keeps the same failure once, with how often it repeated.
	if failed := h.audit("auth.step_up"); len(failed) != 1 || failed[0].Outcome != events.OutcomeFailed || failed[0].Repeats != 2 {
		t.Errorf("audited = %+v", failed)
	}

	// Signed in again since she left, within how far clocks may be apart,
	// it's her.
	_, state, err = h.svc.BeginStepUpRedirect(ctx, ada, sso, callback, client)
	if err != nil {
		t.Fatal(err)
	}
	early := url.Values{"sub": {"ada"}, "at": {h.clock.now().Add(-time.Minute).Format(time.RFC3339)}}
	ret, err := h.svc.CompleteProviderSignIn(ctx, state, callback, early, "", client)
	if err != nil || !ret.SteppedUp || !h.svc.SteppedUp(h.actor(ret.Reissued.Secret)) {
		t.Fatalf("a new sign-in = %+v, %v", ret, err)
	}

	// A provider that can't ask for a new sign-in confirms it as before,
	// but not with a sign-in it says is from before.
	h.provide(hooks.AuthProvider, "plain", func(json.RawMessage) (any, error) { return plainSignsInAs{freshSignsInAs{now: h.clock.now}}, nil })
	plain := h.connect(ProviderSpec{Capability: "identity", Provider: "plain", Title: "Plain sign-on", Match: "email"})
	_, state, err = h.svc.BeginProviderSignIn(ctx, plain, callback, false, "", client)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.CompleteProviderSignIn(ctx, state, callback, url.Values{"sub": {"ada"}}, "", client); err != nil {
		t.Fatalf("signing in at the plain provider = %v", err)
	}
	h.clock.add(time.Hour)
	to, state, err = h.svc.BeginStepUpRedirect(ctx, ada, plain, callback, client)
	if err != nil || strings.Contains(to, "prompt=login") {
		t.Fatalf("begin at the plain provider = %q, %v", to, err)
	}
	old := url.Values{"sub": {"ada"}, "at": {startedAt.Format(time.RFC3339)}}
	if _, err := h.svc.CompleteProviderSignIn(ctx, state, callback, old, "", client); !auth.ErrNotSignedInAgain.Is(err) {
		t.Errorf("a sign-in it says is from before = %v", err)
	}
	_, state, err = h.svc.BeginStepUpRedirect(ctx, ada, plain, callback, client)
	if err != nil {
		t.Fatal(err)
	}
	if ret, err := h.svc.CompleteProviderSignIn(ctx, state, callback, url.Values{"sub": {"ada"}}, "", client); err != nil || !ret.SteppedUp {
		t.Errorf("a provider that doesn't say when = %+v, %v", ret, err)
	}
}

// plainSignsInAs can't ask for a new sign-in.
type plainSignsInAs struct{ p freshSignsInAs }

func (plainSignsInAs) Method() auth.ProviderMethod { return auth.MethodRedirect }

func (p plainSignsInAs) Begin(ctx context.Context, callback string) (string, []byte, error) {
	return p.p.Begin(ctx, callback)
}

func (p plainSignsInAs) Complete(ctx context.Context, state []byte, callback string, q url.Values) (*auth.ExternalIdentity, error) {
	return p.p.Complete(ctx, state, callback, q)
}

// A second step from an add-on confirms it's the person too, and waiting
// for them to approve counts against nobody.
func TestSecondStepsFromAddonsConfirmItsYou(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	p := &push{}
	h.provide(hooks.AuthMFA, "push", func(json.RawMessage) (any, error) { return p, nil })
	id := h.connect(ProviderSpec{Capability: "mfa", Provider: "push", Title: "Phone approval"})
	h.admin("ada")
	actor, _ := h.signIn("ada")
	ceremony, _, err := h.svc.BeginMFA(ctx, actor, id, client)
	if err != nil {
		t.Fatal(err)
	}
	p.approved = true
	if err := h.svc.FinishMFA(ctx, actor, ceremony, ""); err != nil {
		t.Fatal(err)
	}
	p.approved = false

	methods := h.svc.StepUpMethods(ctx, actor)
	if !slices.Equal(methods, []string{"password", "mfa:" + string(id)}) {
		t.Fatalf("methods = %v", methods)
	}
	if titles := h.svc.StepUpTitles(ctx, methods); titles["mfa:"+string(id)] != "Phone approval" || len(titles) != 1 {
		t.Errorf("titles = %v", titles)
	}
	ceremony, ch, err := h.svc.BeginStepUpMFA(ctx, actor, id, client)
	if err != nil || ch.Prompt == "" {
		t.Fatalf("begin = %+v, %v", ch, err)
	}
	for range DefaultPolicy().LockoutAttempts + 1 {
		if _, err := h.svc.StepUp(ctx, actor, StepUpInput{Ceremony: ceremony}, client, ""); !auth.ErrPending.Is(err) {
			t.Fatalf("before approving = %v", err)
		}
	}
	p.approved = true
	issued, err := h.svc.StepUp(ctx, actor, StepUpInput{Ceremony: ceremony}, client, "")
	if err != nil || issued == nil || !h.svc.SteppedUp(h.actor(issued.Secret)) {
		t.Fatalf("approved = %+v, %v", issued, err)
	}
	if _, err := h.svc.StepUp(ctx, actor, StepUpInput{Ceremony: ceremony}, client, ""); err == nil {
		t.Error("a ceremony confirms once")
	}
	if records := h.audit("auth.step_up"); len(records) != 1 || records[0].Summary != "Confirm it's them with Phone approval" {
		t.Errorf("audit = %+v", records)
	}

	// One they don't have on starts nothing.
	if err := h.svc.DisableMFA(ctx, h.actor(issued.Secret), id); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.svc.BeginStepUpMFA(ctx, h.actor(issued.Secret), id, client); !store.ErrNotFound.Is(err) {
		t.Errorf("a second step that's off = %v", err)
	}
}

// Starting a second step from an add-on may send the person a code or a
// push each time, so every start, to confirm it's them, to turn one on or
// during a sign-in, counts as a try from the address, as starting the other
// ways to confirm it does; past the burst nothing more is sent.
func TestStartingChecksCountsAsTries(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	p := &push{}
	h.provide(hooks.AuthMFA, "push", func(json.RawMessage) (any, error) { return p, nil })
	id := h.connect(ProviderSpec{Capability: "mfa", Provider: "push", Title: "Phone approval"})
	h.admin("ada")
	actor, _ := h.signIn("ada")
	ceremony, _, err := h.svc.BeginMFA(ctx, actor, id, client)
	if err != nil {
		t.Fatal(err)
	}
	p.approved = true
	if err := h.svc.FinishMFA(ctx, actor, ceremony, ""); err != nil {
		t.Fatal(err)
	}

	from := auth.Client{IP: "203.0.113.9"}
	before := p.sent
	started := 0
	for ; started <= attemptBurst; started++ {
		if _, _, err := h.svc.BeginStepUpMFA(ctx, actor, id, from); err != nil {
			if !i18n.ErrRateLimited.Is(err) {
				t.Fatalf("start %d = %v", started+1, err)
			}
			break
		}
	}
	if started != attemptBurst || p.sent-before != attemptBurst {
		t.Errorf("%d starts went ahead and %d pushes were sent, of a burst of %d", started, p.sent-before, attemptBurst)
	}
	if _, _, err := h.svc.BeginMFA(ctx, actor, id, from); !i18n.ErrRateLimited.Is(err) {
		t.Errorf("turning one on from the address = %v", err)
	}
	if _, err := h.svc.BeginSecondStepMFA(ctx, "made-up", id, from); !i18n.ErrRateLimited.Is(err) {
		t.Errorf("a second step while signing in from the address = %v", err)
	}
	if _, _, err := h.svc.BeginStepUpPasskey(ctx, actor, origin, from); !i18n.ErrRateLimited.Is(err) {
		t.Errorf("a passkey from the address = %v", err)
	}
	if _, _, err := h.svc.BeginStepUpRedirect(ctx, actor, store.NewID("sp"), "https://panel.example.test/cb", from); !i18n.ErrRateLimited.Is(err) {
		t.Errorf("a provider's page from the address = %v", err)
	}
	if _, _, err := h.svc.BeginLinkMine(ctx, actor, store.NewID("sp"), "https://panel.example.test/cb", from); !i18n.ErrRateLimited.Is(err) {
		t.Errorf("linking from the address = %v", err)
	}
	if p.sent-before != attemptBurst {
		t.Errorf("%d pushes were sent past the limit", p.sent-before-attemptBurst)
	}
	if _, _, err := h.svc.BeginStepUpMFA(ctx, actor, id, client); err != nil {
		t.Errorf("from another address = %v", err)
	}
	h.clock.add(attemptEvery)
	if _, _, err := h.svc.BeginStepUpMFA(ctx, actor, id, from); err != nil {
		t.Errorf("once the address may try again = %v", err)
	}
}
