package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
)

// What people change about how they sign in isn't a change set, but takes
// dryRun and an Idempotency-Key all the same: a dry run checks the request
// and changes nothing, and a repeat with the first request's key answers
// as it did without doing it again, even once what it was about is gone.
func TestChangesOutsideThePipelineTakeDryRunAndAKey(t *testing.T) {
	ctx := context.Background()
	s := newStack(t, RateLimit{})
	b := s.setUp()
	if resp := b.do("POST", "/api/v1/session/step-up", map[string]any{"password": testPassword}, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("step-up = %d %s", resp.StatusCode, bodyOf(resp))
	}
	var created identity.CreatedToken
	if resp := b.do("POST", "/api/v1/me/tokens", map[string]any{"name": "ci"}, &created); resp.StatusCode != http.StatusCreated {
		t.Fatalf("a token = %d %s", resp.StatusCode, bodyOf(resp))
	}
	tokens := func() int {
		t.Helper()
		list, err := s.identity.Store().Tokens(ctx, created.User)
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	revoke := "/api/v1/me/tokens/" + string(created.ID)
	if resp := b.do("DELETE", revoke+"?dryRun=true", nil, nil); resp.StatusCode != http.StatusNoContent || tokens() != 1 {
		t.Errorf("a dry run of revoking = %d %s, %d tokens", resp.StatusCode, bodyOf(resp), tokens())
	}
	if resp := b.do("DELETE", "/api/v1/me/tokens/tok_01jq0000000000000000000000?dryRun=true", nil, nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a dry run of revoking a token there isn't = %d %s", resp.StatusCode, bodyOf(resp))
	}
	b.header.Set("Idempotency-Key", "revoke-ci")
	for range 2 {
		if resp := b.do("DELETE", revoke, nil, nil); resp.StatusCode != http.StatusNoContent || tokens() != 0 {
			t.Errorf("revoking with a key = %d %s, %d tokens", resp.StatusCode, bodyOf(resp), tokens())
		}
	}
	b.header.Del("Idempotency-Key")
	if resp := b.do("DELETE", revoke, nil, nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("revoking again without the key = %d %s", resp.StatusCode, bodyOf(resp))
	}

	// Signing out everywhere else, retried, answers as it did and signs out
	// nobody who signed in since.
	elsewhere := func() *browser {
		t.Helper()
		other := s.browser()
		if resp := other.do("POST", "/api/v1/auth/sign-in", map[string]any{"username": "ada", "password": testPassword}, nil); resp.StatusCode != http.StatusOK {
			t.Fatalf("sign-in = %d %s", resp.StatusCode, bodyOf(resp))
		}
		return other
	}
	signedIn := func(other *browser) bool {
		return other.do("GET", "/api/v1/session", nil, nil).StatusCode == http.StatusOK
	}
	first := elsewhere()
	var ended endedOutput
	if resp := b.do("POST", "/api/v1/me/sessions/end-others?dryRun=true", nil, &ended.Body); resp.StatusCode != http.StatusOK || ended.Body.Ended != 1 || !signedIn(first) {
		t.Errorf("a dry run of signing out elsewhere = %d %s", resp.StatusCode, bodyOf(resp))
	}
	b.header.Set("Idempotency-Key", "end-others")
	if resp := b.do("POST", "/api/v1/me/sessions/end-others", nil, &ended.Body); resp.StatusCode != http.StatusOK || ended.Body.Ended != 1 || signedIn(first) {
		t.Errorf("signing out elsewhere = %d %s", resp.StatusCode, bodyOf(resp))
	}
	second := elsewhere()
	ended.Body.Ended = 0
	if resp := b.do("POST", "/api/v1/me/sessions/end-others", nil, &ended.Body); resp.StatusCode != http.StatusOK || ended.Body.Ended != 1 || !signedIn(second) {
		t.Errorf("signing out elsewhere again with the key = %d %s, signed in since: %v", resp.StatusCode, bodyOf(resp), signedIn(second))
	}
	b.header.Del("Idempotency-Key")

	// A dry run of keeping preferences keeps none.
	if resp := b.do("PUT", "/api/v1/session/preferences?dryRun=true", map[string]any{"mode": "dark"}, nil); resp.StatusCode != http.StatusNoContent {
		t.Errorf("a dry run of keeping preferences = %d %s", resp.StatusCode, bodyOf(resp))
	}
	var session Session
	b.do("GET", "/api/v1/session", nil, &session)
	if session.Preferences != nil && session.Preferences.Mode == "dark" {
		t.Errorf("a dry run kept preferences: %+v", session.Preferences)
	}
}
