package home

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// directory is the panel's users as the provider asks for them.
type directory struct {
	mu    sync.Mutex
	users map[store.ID]auth.DirectoryUser
}

func (d *directory) User(ctx context.Context, id store.ID) (auth.DirectoryUser, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	u, ok := d.users[id]
	if !ok {
		return auth.DirectoryUser{}, store.ErrNotFound.New("what", string(id))
	}
	return u, nil
}

func (d *directory) Members(ctx context.Context, account store.ID) ([]auth.DirectoryUser, error) {
	return nil, nil
}

func (d *directory) SSHKeys(ctx context.Context, user store.ID) ([]auth.SSHKey, error) {
	return nil, nil
}

func (d *directory) set(u auth.DirectoryUser) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.users[u.ID] = u
}

// oidcEnv is the panel answering as an OpenID Connect provider over HTTP,
// with the people it knows signed in by the header the test sends, as the
// panel's session would sign them in.
type oidcEnv struct {
	*testEnv
	srv    *httptest.Server
	people *directory
	client *http.Client
	issuer string
}

const testSignedIn = "X-Test-Signed-In"

func newOIDCEnv(t *testing.T) *oidcEnv {
	t.Helper()
	te := newEnv(t)
	people := &directory{users: map[store.ID]auth.DirectoryUser{}}
	te.Services.Identity = people
	oe := &oidcEnv{testEnv: te, people: people}
	oe.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if id := r.Header.Get(testSignedIn); id != "" {
			u, err := people.User(ctx, store.ID(id))
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			ctx = auth.WithActor(ctx, &auth.Actor{Type: auth.ActorUser, ID: u.ID, Name: u.Username, Grants: u.Grants})
		}
		te.m.ServeOIDC(w, r.WithContext(ctx))
	}))
	t.Cleanup(oe.srv.Close)
	te.Services.Config.Panel.Hostname = ""
	te.Services.Config.Panel.Listen = oe.srv.Listener.Addr().String()
	te.Services.Config.Panel.Insecure = true
	oe.issuer = oe.srv.URL + oidcPath
	if got := te.m.issuer(); got != oe.issuer {
		t.Fatalf("the issuer is %s, not %s", got, oe.issuer)
	}
	oe.client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return oe
}

// do sends a request to the provider, signed in as user unless it's empty,
// from the panel's own pages.
func (oe *oidcEnv) do(t *testing.T, method, target, user string, form url.Values, header http.Header) *http.Response {
	t.Helper()
	if strings.HasPrefix(target, "/") {
		target = oe.srv.URL + target
	}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, target, body)
	if err != nil {
		t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if user != "" {
		req.Header.Set(testSignedIn, user)
	}
	resp, err := oe.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// sameSite is what a browser sends coming from the panel's own pages.
var sameSite = http.Header{"Sec-Fetch-Site": {"same-origin"}}

// authorize starts a sign-in as the app would and answers with where the
// provider sends the browser to sign in.
func (oe *oidcEnv) authorize(t *testing.T, clientID, redirect, challenge string) string {
	t.Helper()
	q := url.Values{
		"client_id": {clientID}, "redirect_uri": {redirect}, "response_type": {"code"},
		"scope": {"openid profile email groups"}, "state": {"st-1"}, "nonce": {"n-0S6"},
	}
	if challenge != "" {
		q.Set("code_challenge", challenge)
		q.Set("code_challenge_method", "S256")
	}
	resp := oe.do(t, http.MethodGet, oe.issuer+"/authorize?"+q.Encode(), "", nil, nil)
	login := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(login, oidcLogin+"?id=") {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("authorize answered %d to %q: %s", resp.StatusCode, login, body)
	}
	return login
}

func readJSON(t *testing.T, resp *http.Response, out any) {
	t.Helper()
	raw, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("%d %s: %v", resp.StatusCode, raw, err)
	}
}

// An app signs people in with the authorization code flow and PKCE: the
// person signs in to the panel, comes back to the app with a code, and the
// app gets an ID token the provider's keys verify and the person's details.
func TestOIDCCodeFlow(t *testing.T) {
	oe := newOIDCEnv(t)
	ctx := context.Background()
	wiki := store.NewID(OIDCClient.Info().Prefix)
	ann := auth.DirectoryUser{ID: store.NewID("user"), Username: "ann", Name: "Ann Lee", Email: "ann@example.com",
		Grants: []auth.Grant{{Role: auth.RoleCollaborator, Scope: store.ServerScope(), Object: wiki, Permissions: []auth.Permission{PermSignIn}}}}
	bob := auth.DirectoryUser{ID: store.NewID("user"), Username: "bob", Name: "Bob"}
	oe.people.set(ann)
	oe.people.set(bob)
	const redirect = "https://wiki.example.com/callback"
	oe.apply(t, "Let the wiki sign in with Racksail", create(t, OIDCClient.Name(), wiki,
		OIDCClientSpec{Name: "Wiki", ClientID: "wiki", RedirectURIs: []string{redirect}}, map[string]string{"secret": "wiki-client-secret"}))

	// What apps are set up with.
	var discovery map[string]any
	readJSON(t, oe.do(t, http.MethodGet, oe.issuer+"/.well-known/openid-configuration", "", nil, nil), &discovery)
	if discovery["issuer"] != oe.issuer || discovery["token_endpoint"] != oe.issuer+"/oauth/token" ||
		!slices.Contains(toStrings(discovery["code_challenge_methods_supported"]), "S256") || !slices.Contains(toStrings(discovery["scopes_supported"]), scopeGroups) {
		t.Errorf("discovery: %v", discovery)
	}
	var info OIDCInfo
	oe.getJSON(t, "/api/v1/home/oidc-provider", &info)
	if info.Issuer != oe.issuer || info.Token != discovery["token_endpoint"] || info.Keys != discovery["jwks_uri"] {
		t.Errorf("the provider's details: %+v", info)
	}

	verifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk-a-long-verifier"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	login := oe.authorize(t, "wiki", redirect, challenge)

	// Coming from the app's site, the panel's strict cookie isn't sent, so
	// the browser comes again from the panel's own page.
	resp := oe.do(t, http.MethodGet, login, "", nil, nil)
	page, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(page), "again=1") {
		t.Errorf("from the app's site: %d %s", resp.StatusCode, page)
	}
	// Not signed in to the panel, the browser goes to its sign-in, which
	// comes back here.
	resp = oe.do(t, http.MethodGet, login+"&again=1", "", nil, sameSite)
	if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || loc != "/#continue="+url.QueryEscape(login) {
		t.Errorf("not signed in: %d %s", resp.StatusCode, loc)
	}

	// Someone who may not use the app goes back to it refused.
	refused := oe.authorize(t, "wiki", redirect, challenge)
	resp = oe.do(t, http.MethodGet, refused, string(bob.ID), nil, sameSite)
	back, _ := url.Parse(resp.Header.Get("Location"))
	if back == nil || !strings.HasPrefix(back.String(), redirect) || back.Query().Get("error") != "access_denied" || back.Query().Get("state") != "st-1" {
		t.Errorf("bob: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Ann may, and comes back to the app with a code.
	resp = oe.do(t, http.MethodGet, login, string(ann.ID), nil, sameSite)
	callback := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(callback, oe.issuer+"/authorize/callback?id=") {
		t.Fatalf("ann's sign-in: %d %s", resp.StatusCode, callback)
	}
	resp = oe.do(t, http.MethodGet, callback, "", nil, nil)
	back, _ = url.Parse(resp.Header.Get("Location"))
	code := back.Query().Get("code")
	if !strings.HasPrefix(back.String(), redirect) || code == "" || back.Query().Get("state") != "st-1" {
		t.Fatalf("back to the app: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if got := oe.eventsOf(t, EventAppSignIn); len(got) != 1 || !strings.Contains(got[0], "ann signed in to Wiki") {
		t.Errorf("sign-ins: %v", got)
	}

	// The app trades the code for tokens with its secret and the verifier.
	exchange := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}, "code_verifier": {verifier}}
	basic := func(id, secret string) http.Header {
		raw := url.QueryEscape(id) + ":" + url.QueryEscape(secret)
		return http.Header{"Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte(raw))}}
	}
	resp = oe.do(t, http.MethodPost, oe.issuer+"/oauth/token", "", exchange, basic("wiki", "not-the-secret"))
	if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a wrong secret got %d", resp.StatusCode)
	}
	var tokens struct {
		AccessToken  string `json:"access_token"`
		TokenType    string `json:"token_type"`
		IDToken      string `json:"id_token"`
		RefreshToken string `json:"refresh_token"`
		Error        string `json:"error"`
	}
	readJSON(t, oe.do(t, http.MethodPost, oe.issuer+"/oauth/token", "", exchange, basic("wiki", "wiki-client-secret")), &tokens)
	if tokens.AccessToken == "" || tokens.IDToken == "" || !strings.EqualFold(tokens.TokenType, "bearer") || tokens.RefreshToken != "" {
		t.Fatalf("tokens: %+v", tokens)
	}
	// A code is traded once.
	var again struct {
		Error string `json:"error"`
	}
	readJSON(t, oe.do(t, http.MethodPost, oe.issuer+"/oauth/token", "", exchange, basic("wiki", "wiki-client-secret")), &again)
	if again.Error != "invalid_grant" {
		t.Errorf("trading the code again: %+v", again)
	}

	// The ID token is signed with the key the provider publishes.
	var keys jose.JSONWebKeySet
	readJSON(t, oe.do(t, http.MethodGet, oe.issuer+"/keys", "", nil, nil), &keys)
	signed, err := jose.ParseSigned(tokens.IDToken, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil || len(keys.Keys) != 1 {
		t.Fatalf("the ID token: %v, %d keys", err, len(keys.Keys))
	}
	payload, err := signed.Verify(keys.Keys[0].Key)
	if err != nil {
		t.Fatalf("the ID token doesn't verify: %v", err)
	}
	var claims map[string]any
	_ = json.Unmarshal(payload, &claims)
	if claims["iss"] != oe.issuer || claims["sub"] != string(ann.ID) || claims["nonce"] != "n-0S6" ||
		!slices.Contains(toStrings(claims["aud"]), "wiki") && claims["aud"] != "wiki" ||
		claims["preferred_username"] != "ann" || claims["email"] != "ann@example.com" || !slices.Equal(toStrings(claims[claimGroups]), []string{"collaborator"}) {
		t.Errorf("the ID token says %v", claims)
	}

	// The access token reads the person's details.
	bearer := http.Header{"Authorization": {"Bearer " + tokens.AccessToken}}
	var who map[string]any
	readJSON(t, oe.do(t, http.MethodGet, oe.issuer+"/userinfo", "", nil, bearer), &who)
	if who["sub"] != string(ann.ID) || who["name"] != "Ann Lee" || who["email"] != "ann@example.com" {
		t.Errorf("userinfo: %v", who)
	}

	// Once Ann is turned off, the token reads nothing.
	ann.Disabled = true
	oe.people.set(ann)
	if resp := oe.do(t, http.MethodGet, oe.issuer+"/userinfo", "", nil, bearer); resp.StatusCode < 400 {
		t.Errorf("a turned off person's token read %d", resp.StatusCode)
	}

	// A redirect the app wasn't set up with is refused before anyone signs
	// in.
	q := url.Values{"client_id": {"wiki"}, "redirect_uri": {"https://evil.example.net/cb"}, "response_type": {"code"}, "scope": {"openid"}}
	if resp := oe.do(t, http.MethodGet, oe.issuer+"/authorize?"+q.Encode(), "", nil, nil); strings.HasPrefix(resp.Header.Get("Location"), "https://evil.example.net") {
		t.Error("the provider sent the browser to a redirect it doesn't know")
	}

	// The signing key is kept, so tokens stay valid when the panel starts
	// again.
	key, err := oe.m.signingKey(ctx)
	if err != nil || !key.PublicKey.Equal(keys.Keys[0].Key) {
		t.Errorf("the signing key changed: %v", err)
	}
}

// A public app, such as one on a phone, has no secret and must use PKCE.
func TestOIDCPublicClient(t *testing.T) {
	oe := newOIDCEnv(t)
	app := store.NewID(OIDCClient.Info().Prefix)
	admin := auth.DirectoryUser{ID: oe.Admin.ID, Username: "admin", Grants: oe.Admin.Grants}
	oe.people.set(admin)
	const redirect = "com.example.app:/callback"
	oe.apply(t, "Let the phone app sign in", create(t, OIDCClient.Name(), app,
		OIDCClientSpec{Name: "Phone app", ClientID: "phone", Public: true, RedirectURIs: []string{redirect}}, nil))
	q := url.Values{"client_id": {"phone"}, "redirect_uri": {redirect}, "response_type": {"code"}, "scope": {"openid"}, "state": {"s"}}
	resp := oe.do(t, http.MethodGet, oe.issuer+"/authorize?"+q.Encode(), "", nil, nil)
	if loc := resp.Header.Get("Location"); strings.HasPrefix(loc, oidcLogin) {
		t.Errorf("a public app signed in without PKCE: %s", loc)
	}
	verifier := strings.Repeat("v", 50)
	sum := sha256.Sum256([]byte(verifier))
	login := oe.authorize(t, "phone", redirect, base64.RawURLEncoding.EncodeToString(sum[:]))
	resp = oe.do(t, http.MethodGet, login, string(admin.ID), nil, sameSite)
	resp = oe.do(t, http.MethodGet, resp.Header.Get("Location"), "", nil, nil)
	back, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || back.Query().Get("code") == "" {
		t.Fatalf("back to the app: %s", resp.Header.Get("Location"))
	}
	exchange := url.Values{"grant_type": {"authorization_code"}, "code": {back.Query().Get("code")}, "redirect_uri": {redirect}, "client_id": {"phone"}, "code_verifier": {verifier}}
	var tokens struct {
		IDToken string `json:"id_token"`
	}
	readJSON(t, oe.do(t, http.MethodPost, oe.issuer+"/oauth/token", "", exchange, nil), &tokens)
	if tokens.IDToken == "" {
		t.Error("the public app got no ID token")
	}
	// It can't use a secret it doesn't have.
	if _, err := oe.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{create(t, OIDCClient.Name(), "",
		OIDCClientSpec{Name: "Web app", ClientID: "web", RedirectURIs: []string{"http://wiki.example.com/cb"}}, map[string]string{"secret": "s3cret-s3cret-s3cret"})}}); err == nil {
		t.Error("an app with a secret was let back to plain http")
	}
}

func toStrings(v any) []string {
	var out []string
	switch v := v.(type) {
	case []any:
		for _, s := range v {
			if s, ok := s.(string); ok {
				out = append(out, s)
			}
		}
	case string:
		out = append(out, v)
	}
	return out
}
