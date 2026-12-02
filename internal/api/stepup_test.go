package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// pickAccount is a provider with its own page that signs in whoever the
// query names, as picking an account at an OpenID Connect provider does.
type pickAccount struct{}

func (pickAccount) Method() auth.ProviderMethod { return auth.MethodRedirect }

func (pickAccount) Begin(ctx context.Context, callback string) (string, []byte, error) {
	return "https://idp.example/authorize?redirect_uri=" + url.QueryEscape(callback), []byte("nonce"), nil
}

func (pickAccount) Complete(ctx context.Context, state []byte, callback string, q url.Values) (*auth.ExternalIdentity, error) {
	if string(state) != "nonce" || q.Get("sub") == "" {
		return nil, auth.ErrBadCredentials.New()
	}
	return &auth.ExternalIdentity{Subject: q.Get("sub"), Username: q.Get("sub")}, nil
}

// Someone who signs in on an outside provider's page, and has no password
// here, confirms it's them there: before the panel opens for them too, as
// when their role needs a second step they've yet to set up.
func TestProviderPeopleConfirmOverTheAPI(t *testing.T) {
	s := newStack(t, RateLimit{})
	admin := s.setUp()
	admin.do("POST", "/api/v1/session/step-up", map[string]any{"password": testPassword}, nil)
	acct := s.openAccount(admin, "acme")
	if err := s.hooks.Register(hooks.Registration{
		Point: hooks.AuthProvider, Kind: hooks.Provide, Owner: "addon:corp-sso",
		Provider: &hooks.Provider{Name: "corp-sso", Title: "Corp sign-on", Open: func(context.Context, json.RawMessage) (any, error) { return pickAccount{}, nil }},
	}); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(identity.ProviderSpec{Capability: "identity", Provider: "corp-sso", Title: "Corp sign-on", Match: "username"})
	r := &store.Resource{Meta: store.Meta{ID: store.NewID("signprov"), Kind: identity.ProviderKind.Name(), Scope: store.ServerScope()}, Spec: raw}
	ctx := context.Background()
	if err := s.store.Write(ctx, store.WriteMeta{}, func(tx store.Tx) error { return tx.Create(ctx, r) }); err != nil {
		t.Fatal(err)
	}
	sso := r.ID
	home := map[string]any{"level": "account", "id": acct}
	resp := admin.do("POST", "/api/v1/core/users", map[string]any{"scope": home, "spec": map[string]any{
		"username": "olga", "grants": []map[string]any{{"role": "owner", "scope": home}},
	}}, nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("adding olga = %d %s", resp.StatusCode, bodyOf(resp))
	}
	s.finish("admin", changeSetOf(t, resp))
	s.identity.SetPolicy(identity.SignInPolicySpec{RequireTwoFactor: []auth.Role{auth.RoleOwner}})

	olga := s.browser()
	olga.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	olga.do("GET", "/api/v1/auth/providers/"+string(sso)+"/start", nil, nil)
	if resp := olga.do("GET", "/api/v1/auth/providers/"+string(sso)+"/callback?sub=olga", nil, nil); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("signing in at the provider = %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	var session Session
	olga.do("GET", "/api/v1/session", nil, &session)
	method := "redirect:" + string(sso)
	if session.Pending != identity.PendingTwoFactor || !slices.Equal(session.StepUpMethods, []string{method}) || session.StepUpTitles[method] != "Corp sign-on" {
		t.Fatalf("session = %+v", session)
	}
	if resp := olga.do("POST", "/api/v1/me/totp", nil, nil); resp.StatusCode != http.StatusForbidden || s.problem(resp) != auth.ErrStepUpRequired.Code {
		t.Fatalf("setting up an app before confirming = %d %s", resp.StatusCode, bodyOf(resp))
	}

	start := "/api/v1/session/step-up/providers/" + string(sso) + "/start"
	for _, back := range []string{"https://elsewhere.example/", "//elsewhere.example/", "/\\elsewhere.example/", "settings"} {
		if resp := olga.do("POST", start+"?back="+url.QueryEscape(back), nil, nil); resp.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("going back to %q = %d %s", back, resp.StatusCode, bodyOf(resp))
		}
	}

	// Signing in there as someone else goes back with what went wrong.
	var started LinkStart
	if resp := olga.do("POST", start+"?back="+url.QueryEscape("/settings/security?tab=sign-in#ignored"), nil, &started); resp.StatusCode != http.StatusOK ||
		!strings.HasPrefix(started.Location, "https://idp.example/authorize") {
		t.Fatalf("starting = %d %s", resp.StatusCode, bodyOf(resp))
	}
	resp = olga.do("GET", "/api/v1/auth/providers/"+string(sso)+"/callback?sub=mallory", nil, nil)
	if want := "/settings/security?tab=sign-in#step-up-error=" + string(auth.ErrSomeoneElse.Code) + "&provider=" + string(sso); resp.Header.Get("Location") != want {
		t.Errorf("back as someone else = %s, want %s", resp.Header.Get("Location"), want)
	}

	before := olga.cookie(auth.SessionCookie)
	olga.do("POST", start+"?back="+url.QueryEscape("/settings/security?tab=sign-in"), nil, nil)
	resp = olga.do("GET", "/api/v1/auth/providers/"+string(sso)+"/callback?sub=olga", nil, nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/settings/security?tab=sign-in#stepped-up=1" {
		t.Fatalf("back from confirming = %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if olga.cookie(auth.SessionCookie) == before {
		t.Error("confirming kept the session's secret")
	}
	if resp := olga.do("POST", "/api/v1/me/totp", nil, nil); resp.StatusCode != http.StatusOK {
		t.Errorf("setting up an app once confirmed = %d %s", resp.StatusCode, bodyOf(resp))
	}
	// A sign-in started after a trip to confirm that never came back goes
	// on as a sign-in.
	olga.do("POST", start+"?back="+url.QueryEscape("/web"), nil, nil)
	olga.do("GET", "/api/v1/auth/providers/"+string(sso)+"/start", nil, nil)
	if resp := olga.do("GET", "/api/v1/auth/providers/"+string(sso)+"/callback?sub=nobody", nil, nil); !strings.HasPrefix(resp.Header.Get("Location"), "/sign-in#error=") {
		t.Errorf("a sign-in that failed = %s", resp.Header.Get("Location"))
	}
}

// The session says how the person can confirm it's them, and starting a
// way they don't have starts nothing.
func TestStepUpMethodsOverTheAPI(t *testing.T) {
	s := newStack(t, RateLimit{})
	b := s.setUp()
	var session Session
	b.do("GET", "/api/v1/session", nil, &session)
	if !slices.Equal(session.StepUpMethods, []string{"password"}) || len(session.StepUpTitles) != 0 {
		t.Errorf("a password user's methods = %v %v", session.StepUpMethods, session.StepUpTitles)
	}
	if resp := b.do("POST", "/api/v1/session/step-up/mfa/signprov_01k7aaaaaaaaaaaaaaaaaaaaaa", nil, nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a second step nobody has = %d %s", resp.StatusCode, bodyOf(resp))
	}
	if resp := b.do("POST", "/api/v1/session/step-up/providers/signprov_01k7aaaaaaaaaaaaaaaaaaaaaa/start", nil, nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a provider nobody signs in with = %d %s", resp.StatusCode, bodyOf(resp))
	}
}
