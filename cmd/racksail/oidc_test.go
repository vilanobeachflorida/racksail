package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/config"
)

// The home module's OpenID Connect provider answers apps through the
// panel's own API server: its discovery document, and its token endpoint
// for an app that runs in the browser and posts from its own site, whose
// request the PKCE verifier or code signs in rather than the panel's
// session. Other changes from other sites' pages are still refused.
func TestOIDCProviderThroughThePanel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := shortTemp(t)
	t.Setenv("XDG_DATA_HOME", dir)
	cfg, err := config.Dev(dir, config.DevAddresses{Panel: "127.0.0.1:0", EdgeHTTP: "127.0.0.1:0", EdgeHTTPS: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := newDevServer(ctx, cfg, dir, false, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer d.close(context.Background())
	dev, err := d.core.identity.Developer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	apiServer, err := d.core.apiServer(identity.DevAuthenticator{Service: d.core.identity, User: dev}, true)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(apiServer.Handler())
	defer srv.Close()
	defer apiServer.Close()

	// It answers only once the module is on.
	discover := func() *http.Response {
		t.Helper()
		resp, err := http.Get(srv.URL + "/api/v1/home/oidc/.well-known/openid-configuration")
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	resp := discover()
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("with the module off, discovery answered %d", resp.StatusCode)
	}
	resp, err = http.Post(srv.URL+"/api/v1/modules/home/actions/turn_on", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	answer, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		t.Fatalf("turning the module on answered %d %s", resp.StatusCode, answer)
	}
	resp = discover()
	for until := time.Now().Add(30 * time.Second); resp.StatusCode == http.StatusNotFound && time.Now().Before(until); resp = discover() {
		resp.Body.Close()
		time.Sleep(20 * time.Millisecond)
	}
	var discovery struct {
		Issuer        string `json:"issuer"`
		TokenEndpoint string `json:"token_endpoint"`
	}
	err = json.NewDecoder(resp.Body).Decode(&discovery)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || !strings.HasSuffix(discovery.Issuer, "/api/v1/home/oidc") ||
		!strings.HasSuffix(discovery.TokenEndpoint, "/api/v1/home/oidc/oauth/token") {
		t.Fatalf("discovery answered %d: %+v, %v", resp.StatusCode, discovery, err)
	}

	fromApp := func(method, path string, body string, contentType string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Origin", "https://app.example.com")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {"not-a-code"}, "client_id": {"no-such-app"},
		"redirect_uri": {"https://app.example.com/callback"}, "code_verifier": {strings.Repeat("v", 43)},
	}
	resp = fromApp(http.MethodPost, "/api/v1/home/oidc/oauth/token", form.Encode(), "application/x-www-form-urlencoded")
	var refused struct {
		Error string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&refused); err != nil || refused.Error == "" ||
		resp.StatusCode == http.StatusForbidden || resp.StatusCode < 400 || resp.StatusCode >= 500 {
		t.Errorf("the token endpoint answered a browser app with %d %+v, %v", resp.StatusCode, refused, err)
	}

	resp = fromApp(http.MethodPut, "/api/v1/me", `{"name":"Someone else"}`, "application/json")
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("another site's page changed the developer's profile: %d", resp.StatusCode)
	}

	// A browser an app sends to sign in gets the cookie that ties its
	// sign-ins to it, for the provider's paths alone; the library's own
	// callback hands out no code, and a sign-in the panel didn't seal is
	// refused.
	q := url.Values{"client_id": {"no-such-app"}, "redirect_uri": {"https://app.example.com/callback"}, "response_type": {"code"}, "scope": {"openid"}}
	resp = fromApp(http.MethodGet, "/api/v1/home/oidc/authorize?"+q.Encode(), "", "")
	var browser *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "racksail_oidc_browser" {
			browser = c
		}
	}
	if browser == nil || browser.Path != "/api/v1/home/oidc" || !browser.HttpOnly || browser.SameSite != http.SameSiteLaxMode || len(browser.Value) != 43 {
		t.Errorf("the authorize endpoint set %+v", resp.Cookies())
	}
	// An app may post the same request from its own site's form, which
	// the panel's check against other sites' pages lets through to the
	// provider, as OpenID Connect asks.
	resp = fromApp(http.MethodPost, "/api/v1/home/oidc/authorize", q.Encode(), "application/x-www-form-urlencoded")
	if resp.StatusCode == http.StatusForbidden || !slices.ContainsFunc(resp.Cookies(), func(c *http.Cookie) bool { return c.Name == "racksail_oidc_browser" }) {
		t.Errorf("an app's posted sign-in answered %d with %+v", resp.StatusCode, resp.Cookies())
	}
	for _, path := range []string{"/api/v1/home/oidc/authorize/callback?id=0a1b2c", "/api/v1/home/oidc/login?id=0a1b2c"} {
		resp = fromApp(http.MethodGet, path, "", "")
		if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusBadRequest || strings.Contains(loc, "code=") {
			t.Errorf("%s answered %d %s", path, resp.StatusCode, loc)
		}
	}
}
