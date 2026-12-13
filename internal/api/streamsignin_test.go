package api

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// quickRechecks has streams ask about their sign-in soon after the panel's
// identity announces a change, rather than a second later.
func quickRechecks(t *testing.T) {
	before := recheckSettle
	recheckSettle = 10 * time.Millisecond
	t.Cleanup(func() { recheckSettle = before })
}

// follow opens a live stream with client, signed in as sign says, waits
// until it is ready and returns a channel closed once it ends.
func (s *stack) follow(client *http.Client, path string, sign func(*http.Request)) <-chan struct{} {
	s.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, s.http.URL+path, nil)
	if sign != nil {
		sign(req)
	}
	resp, err := client.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		s.t.Fatalf("%s = %d %s", path, resp.StatusCode, bodyOf(resp))
	}
	r := bufio.NewReader(resp.Body)
	if line, err := r.ReadString('\n'); err != nil || !strings.HasPrefix(line, ": connected") {
		s.t.Fatalf("%s = %q, %v", path, line, err)
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		io.Copy(io.Discard, r)
	}()
	return ended
}

func endsSoon(t *testing.T, what string, ended <-chan struct{}) {
	t.Helper()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Errorf("%s went on", what)
	}
}

func goesOn(t *testing.T, what string, ended <-chan struct{}) {
	t.Helper()
	select {
	case <-ended:
		t.Errorf("%s ended", what)
	case <-time.After(300 * time.Millisecond):
	}
}

// A live stream acts for whoever opened it, so it lasts only as long as
// they could open it again: revoking the token it was opened with or
// signing out of its session ends it at once, and nobody else's streams.
// Modules' own streams end the same way.
func TestStreamsEndWithTheirSignIn(t *testing.T) {
	s := newStack(t, RateLimit{})
	quickRechecks(t)
	ada := s.setUp()
	ada.do("POST", "/api/v1/session/step-up", map[string]any{"password": testPassword}, nil)
	var token identity.CreatedToken
	if resp := ada.do("POST", "/api/v1/me/tokens", map[string]any{"name": "follow"}, &token); resp.StatusCode != http.StatusCreated {
		t.Fatalf("token = %d %s", resp.StatusCode, bodyOf(resp))
	}
	bearer := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token.Token) }
	paths := []string{"/api/v1/events/stream", "/api/v1/resources/stream", "/api/v1/inbox/stream"}
	var byToken []<-chan struct{}
	for _, p := range paths {
		byToken = append(byToken, s.follow(http.DefaultClient, p, bearer))
	}
	r := httptest.NewRequest(http.MethodGet, "/api/v1/session", nil)
	bearer(r)
	actor, err := s.identity.Authenticate(auth.WithClient(context.Background(), auth.Client{IP: "127.0.0.1"}), r)
	if err != nil {
		t.Fatal(err)
	}
	module, stop := Following(context.WithValue(auth.WithActor(context.Background(), actor), followingKey{}, s.server.following))
	defer stop()
	inBrowser := s.follow(ada.client, "/api/v1/events/stream", nil)

	if resp := ada.do("DELETE", "/api/v1/me/tokens/"+string(token.ID), nil, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("revoking = %d %s", resp.StatusCode, bodyOf(resp))
	}
	for i, ended := range byToken {
		endsSoon(t, paths[i]+" with a revoked token", ended)
	}
	endsSoon(t, "a module's stream with a revoked token", module.Done())
	// It says why, as a terminal tells whoever opened it as it closes.
	if cause := context.Cause(module); !errors.Is(cause, ErrSignInEnded) {
		t.Errorf("a module's stream with a revoked token ended with %v", cause)
	}
	goesOn(t, "ada's stream in her browser", inBrowser)

	if resp := ada.do("POST", "/api/v1/auth/sign-out", nil, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("signing out = %d %s", resp.StatusCode, bodyOf(resp))
	}
	endsSoon(t, "the stream of a session signed out of", inBrowser)
}

// A stream also follows its person: once their grants change it ends, and
// opened again it sends what the grants they have now let them see; once
// they are turned off it ends for good.
func TestStreamsFollowTheirPerson(t *testing.T) {
	s := newStack(t, RateLimit{})
	quickRechecks(t)
	admin := s.setUp()
	admin.do("POST", "/api/v1/session/step-up", map[string]any{"password": testPassword}, nil)
	var opened OpenedAccount
	admin.do("POST", "/api/v1/core/accounts/open", map[string]any{"slug": "acme", "name": "Acme", "owner": map[string]any{"username": "owen"}}, &opened)
	s.finish("admin", opened.ChangeSet)
	acct := opened.ChangeSet.Changes[0].ID
	owen := s.browser()
	if resp := owen.do("POST", "/api/v1/auth/links/use", map[string]any{"code": opened.Link.Code, "password": "an owner's own passphrase"}, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("owen signing in = %d %s", resp.StatusCode, bodyOf(resp))
	}
	stream := s.follow(owen.client, "/api/v1/events/stream", nil)
	change := func(what string, edit func(*identity.UserSpec)) {
		t.Helper()
		u := admin.user(opened.Owner.ID)
		spec := u.Spec
		edit(&spec)
		resp := admin.do("PUT", "/api/v1/core/users/"+string(u.ID), map[string]any{"spec": spec, "revision": u.Revision}, nil)
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("%s = %d %s", what, resp.StatusCode, bodyOf(resp))
		}
		s.finish("admin", changeSetOf(t, resp))
	}
	// Ada's own stream follows her, whose grants don't change.
	theAdmin := s.follow(admin.client, "/api/v1/events/stream", nil)

	change("making owen read-only", func(spec *identity.UserSpec) {
		spec.Grants = []auth.Grant{{Role: auth.RoleReadOnly, Scope: store.AccountScope(acct)}}
	})
	endsSoon(t, "owen's stream once he was made read-only", stream)
	goesOn(t, "the admin's stream", theAdmin)
	stream = s.follow(owen.client, "/api/v1/events/stream", nil)
	goesOn(t, "owen's stream opened again", stream)

	change("turning owen off", func(spec *identity.UserSpec) { spec.Disabled = true })
	endsSoon(t, "owen's stream once he was turned off", stream)
	req, _ := http.NewRequest(http.MethodGet, s.http.URL+"/api/v1/events/stream", nil)
	resp, err := owen.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("owen opening it again = %d", resp.StatusCode)
	}
}
