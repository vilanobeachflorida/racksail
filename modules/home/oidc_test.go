package home

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/zitadel/oidc/v3/pkg/oidc"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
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

// browser is a browser of its own, which keeps the cookies the provider
// sets.
func (oe *oidcEnv) browser(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Jar: jar, CheckRedirect: oe.client.CheckRedirect}
}

// do sends a request to the provider as an app would, with no cookies,
// signed in as user unless it's empty.
func (oe *oidcEnv) do(t *testing.T, method, target, user string, form url.Values, header http.Header) *http.Response {
	t.Helper()
	return oe.send(t, oe.client, method, target, user, form, header)
}

// send sends a request to the provider from a browser, signed in as user
// unless it's empty.
func (oe *oidcEnv) send(t *testing.T, c *http.Client, method, target, user string, form url.Values, header http.Header) *http.Response {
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
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// sameSite is what a browser sends coming from the panel's own pages.
var sameSite = http.Header{"Sec-Fetch-Site": {"same-origin"}}

// authorize starts a sign-in in a browser, as the app would send it, and
// answers with where the provider sends the browser to sign in.
func (oe *oidcEnv) authorize(t *testing.T, b *http.Client, clientID, redirect, challenge string) string {
	t.Helper()
	q := url.Values{
		"client_id": {clientID}, "redirect_uri": {redirect}, "response_type": {"code"},
		"scope": {"openid profile email groups"}, "state": {"st-1"}, "nonce": {"n-0S6"},
	}
	if challenge != "" {
		q.Set("code_challenge", challenge)
		q.Set("code_challenge_method", "S256")
	}
	resp := oe.send(t, b, http.MethodGet, oe.issuer+"/authorize?"+q.Encode(), "", nil, nil)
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
		OIDCClientSpec{Name: "Wiki", ClientID: "wiki", RedirectURIs: []string{redirect}}, map[string]string{"secret": "wiki-client-secret-0123456789abcdef"}))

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
	annBrowser := oe.browser(t)
	login := oe.authorize(t, annBrowser, "wiki", redirect, challenge)

	// Coming from the app's site, the panel's strict cookie isn't sent, so
	// the browser comes again from the panel's own page.
	resp := oe.send(t, annBrowser, http.MethodGet, login, "", nil, nil)
	page, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(page), "again=1") {
		t.Errorf("from the app's site: %d %s", resp.StatusCode, page)
	}
	// Not signed in to the panel, the browser goes to its sign-in, which
	// comes back here.
	resp = oe.send(t, annBrowser, http.MethodGet, login+"&again=1", "", nil, sameSite)
	if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || loc != "/#continue="+url.QueryEscape(login) {
		t.Errorf("not signed in: %d %s", resp.StatusCode, loc)
	}

	// Someone who may not use the app goes back to it refused.
	bobBrowser := oe.browser(t)
	refused := oe.authorize(t, bobBrowser, "wiki", redirect, challenge)
	resp = oe.send(t, bobBrowser, http.MethodGet, refused, string(bob.ID), nil, sameSite)
	back, _ := url.Parse(resp.Header.Get("Location"))
	if back == nil || !strings.HasPrefix(back.String(), redirect) || back.Query().Get("error") != "access_denied" || back.Query().Get("state") != "st-1" {
		t.Errorf("bob: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Ann may, and her browser goes back to the app with a code.
	resp = oe.send(t, annBrowser, http.MethodGet, login, string(ann.ID), nil, sameSite)
	back, _ = url.Parse(resp.Header.Get("Location"))
	code := back.Query().Get("code")
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(back.String(), redirect) || code == "" || back.Query().Get("state") != "st-1" {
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
	readJSON(t, oe.do(t, http.MethodPost, oe.issuer+"/oauth/token", "", exchange, basic("wiki", "wiki-client-secret-0123456789abcdef")), &tokens)
	if tokens.AccessToken == "" || tokens.IDToken == "" || !strings.EqualFold(tokens.TokenType, "bearer") || tokens.RefreshToken != "" {
		t.Fatalf("tokens: %+v", tokens)
	}
	// A code is traded once.
	var again struct {
		Error string `json:"error"`
	}
	readJSON(t, oe.do(t, http.MethodPost, oe.issuer+"/oauth/token", "", exchange, basic("wiki", "wiki-client-secret-0123456789abcdef")), &again)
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
	phone := oe.browser(t)
	login := oe.authorize(t, phone, "phone", redirect, base64.RawURLEncoding.EncodeToString(sum[:]))
	resp = oe.send(t, phone, http.MethodGet, login, string(admin.ID), nil, sameSite)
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
		OIDCClientSpec{Name: "Web app", ClientID: "web", RedirectURIs: []string{"http://wiki.example.com/cb"}}, map[string]string{"secret": "s3cret-s3cret-s3cret-s3cret-s3cret"})}}); err == nil {
		t.Error("an app with a secret was let back to plain http")
	}
}

// An app's secret is long enough that guessing it is hopeless, and an app
// that sends none, or an empty one, never signs in with it.
func TestOIDCClientSecrets(t *testing.T) {
	oe := newOIDCEnv(t)
	for _, short := range []string{"wiki", "s3cret-s3cret-s3cret", strings.Repeat(" ", 40) + "padded"} {
		_, err := oe.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{create(t, OIDCClient.Name(), "",
			OIDCClientSpec{Name: "Wiki", ClientID: "wiki", RedirectURIs: []string{"https://wiki.example.com/callback"}}, map[string]string{"secret": short})}})
		e := i18n.From(err)
		if e == nil || !slices.ContainsFunc(e.Fields, func(f i18n.FieldError) bool { return f.Path == "spec.secret" }) {
			t.Errorf("a secret of %d characters: %v", len(short), err)
		}
	}
	oe.wikiApp(t)
	p, err := oe.m.provider(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	storage := p.storage
	for _, secret := range []string{"", "wiki-client-secret"} {
		if err := storage.AuthorizeClientIDSecret(context.Background(), "wiki", secret); err == nil {
			t.Errorf("the app signed in with %q", secret)
		}
	}
	if err := storage.AuthorizeClientIDSecret(context.Background(), "wiki", "wiki-client-secret-0123456789abcdef"); err != nil {
		t.Errorf("the app's own secret: %v", err)
	}
	empty := http.Header{"Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte("wiki:"))}}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {"some-code"}, "redirect_uri": {"https://wiki.example.com/callback"}}
	if resp := oe.do(t, http.MethodPost, oe.issuer+"/oauth/token", "", form, empty); resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusBadRequest {
		t.Errorf("an empty secret got %d", resp.StatusCode)
	}
}

// wikiApp sets up an app ann may sign in to, and answers with the PKCE
// challenge its sign-ins use.
func (oe *oidcEnv) wikiApp(t *testing.T, people ...auth.DirectoryUser) (redirect, challenge string) {
	t.Helper()
	wiki := store.NewID(OIDCClient.Info().Prefix)
	for _, p := range people {
		p.Grants = append(p.Grants, auth.Grant{Role: auth.RoleCollaborator, Scope: store.ServerScope(), Object: wiki, Permissions: []auth.Permission{PermSignIn}})
		oe.people.set(p)
	}
	redirect = "https://wiki.example.com/callback"
	oe.apply(t, "Let the wiki sign in with Racksail", create(t, OIDCClient.Name(), wiki,
		OIDCClientSpec{Name: "Wiki", ClientID: "wiki", RedirectURIs: []string{redirect}}, map[string]string{"secret": "wiki-client-secret-0123456789abcdef"}))
	sum := sha256.Sum256([]byte(strings.Repeat("w", 50)))
	return redirect, base64.RawURLEncoding.EncodeToString(sum[:])
}

// codeOf is the code a browser went back to the app with, or empty.
func codeOf(resp *http.Response) string {
	back, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		return ""
	}
	return back.Query().Get("code")
}

// A sign-in is finished only by the browser that started it, which alone
// gets the code: a link to a sign-in someone else started signs nobody in
// for them, and nothing hands out a code without that browser.
func TestOIDCSignInStaysWithItsBrowser(t *testing.T) {
	oe := newOIDCEnv(t)
	ann := auth.DirectoryUser{ID: store.NewID("user"), Username: "ann"}
	redirect, challenge := oe.wikiApp(t, ann)

	// Eve starts a sign-in to the wiki and gets Ann, signed in to the
	// panel, to open its link, from a browser with no sign-in of its own
	// and from one that started its own.
	eve := oe.browser(t)
	lure := oe.authorize(t, eve, "wiki", redirect, challenge)
	annBrowser := oe.browser(t)
	for _, own := range []bool{false, true} {
		if own {
			oe.authorize(t, annBrowser, "wiki", redirect, challenge)
		}
		resp := oe.send(t, annBrowser, http.MethodGet, lure, string(ann.ID), nil, sameSite)
		if resp.StatusCode != http.StatusForbidden || resp.Header.Get("Location") != "" {
			t.Errorf("Ann's browser finished Eve's sign-in (own sign-in %v): %d %s", own, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	if resp := oe.do(t, http.MethodGet, lure, string(ann.ID), nil, sameSite); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a browser without the cookie finished a sign-in: %d", resp.StatusCode)
	}
	if got := oe.eventsOf(t, EventAppSignIn); len(got) != 0 {
		t.Errorf("sign-ins: %v", got)
	}

	// The library's callback hands out no code for the sign-in, to Eve or
	// to anyone else.
	started, _ := url.Parse(lure)
	id := started.Query().Get("id")
	for _, c := range []*http.Client{eve, annBrowser, oe.client} {
		if resp := oe.send(t, c, http.MethodGet, oe.issuer+"/authorize/callback?id="+url.QueryEscape(id), "", nil, nil); codeOf(resp) != "" {
			t.Errorf("the callback handed out a code: %s", resp.Header.Get("Location"))
		}
	}

	// Ann's own sign-in goes back to the app with a code, and still the
	// callback has none to give for it.
	mine := oe.authorize(t, annBrowser, "wiki", redirect, challenge)
	resp := oe.send(t, annBrowser, http.MethodGet, mine, string(ann.ID), nil, sameSite)
	if codeOf(resp) == "" {
		t.Fatalf("Ann's sign-in: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	p, err := oe.m.provider(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	p.storage.mu.Lock()
	finished := []string{}
	for id := range p.storage.requests {
		finished = append(finished, id)
	}
	p.storage.mu.Unlock()
	if len(finished) != 1 {
		t.Fatalf("the provider keeps %d sign-ins", len(finished))
	}
	minesURL, _ := url.Parse(mine)
	for _, id := range append(finished, minesURL.Query().Get("id")) {
		if resp := oe.send(t, annBrowser, http.MethodGet, oe.issuer+"/authorize/callback?id="+url.QueryEscape(id), "", nil, nil); codeOf(resp) != "" {
			t.Errorf("the callback handed out a code for a finished sign-in: %s", resp.Header.Get("Location"))
		}
	}

	// A sign-in whose ID was changed, or whose time ran out, signs nobody
	// in.
	b := []byte(id)
	b[len(b)/2] = map[bool]byte{true: 'A', false: 'B'}[b[len(b)/2] != 'A']
	if resp := oe.send(t, eve, http.MethodGet, oidcLogin+"?id="+string(b), string(ann.ID), nil, sameSite); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a changed sign-in: %d", resp.StatusCode)
	}
	var eveValue string
	issuerURL, _ := url.Parse(oe.issuer + "/")
	for _, c := range eve.Jar.Cookies(issuerURL) {
		if c.Name == browserCookie {
			eveValue = c.Value
		}
	}
	if !browserValue.MatchString(eveValue) {
		t.Fatalf("Eve's browser has no cookie of the provider's: %q", eveValue)
	}
	old, err := p.storage.seal(&authRequest{
		clientID: "wiki", redirectURI: redirect, responseType: "code", browser: browserHash(eveValue),
		challenge: &oidc.CodeChallenge{Challenge: challenge, Method: oidc.CodeChallengeMethodS256}, expires: time.Now().Add(-time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp := oe.send(t, eve, http.MethodGet, oidcLogin+"?id="+old, string(ann.ID), nil, sameSite); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("an expired sign-in: %d", resp.StatusCode)
	}

	// An address the app stopped taking people back to while a sign-in
	// was under way gets neither a code nor an error.
	moving := oe.authorize(t, annBrowser, "wiki", redirect, challenge)
	apps, _, err := OIDCClient.List(context.Background(), oe.Store, store.Query{Index: map[string]string{"clientId": "wiki"}})
	if err != nil || len(apps) != 1 {
		t.Fatalf("the wiki: %v", err)
	}
	moved := apps[0].Spec
	moved.RedirectURIs = []string{"https://wiki.example.com/oidc/callback"}
	oe.apply(t, "Move the wiki's callback", changeset.Change{Op: changeset.OpUpdate, Kind: OIDCClient.Name(), ID: apps[0].ID, Spec: mustJSON(moved)})
	if resp := oe.send(t, annBrowser, http.MethodGet, moving, string(ann.ID), nil, sameSite); resp.StatusCode != http.StatusBadRequest || resp.Header.Get("Location") != "" {
		t.Errorf("a sign-in to a moved app: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
}

// Nothing is kept of a sign-in until someone finishes it, and each person
// keeps only their newest codes and tokens, so nobody fills the provider's
// memory and keeps everyone else from signing in.
func TestOIDCKeepsLittle(t *testing.T) {
	oe := newOIDCEnv(t)
	ann := auth.DirectoryUser{ID: store.NewID("user"), Username: "ann"}
	bob := auth.DirectoryUser{ID: store.NewID("user"), Username: "bob"}
	redirect, challenge := oe.wikiApp(t, ann, bob)
	p, err := oe.m.provider(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	kept := func() (requests, codes, anns int) {
		p.storage.mu.Lock()
		defer p.storage.mu.Unlock()
		return len(p.storage.requests), len(p.storage.codes), len(p.storage.pendingOf[ann.ID])
	}

	for range 50 {
		oe.authorize(t, oe.client, "wiki", redirect, challenge)
	}
	if r, c, _ := kept(); r != 0 || c != 0 {
		t.Fatalf("sign-ins nobody finished left %d requests and %d codes", r, c)
	}

	// Ann finishes more sign-ins than she may have codes waiting; her
	// oldest stop working.
	annBrowser := oe.browser(t)
	var codes []string
	for range maxCodesEach + 4 {
		login := oe.authorize(t, annBrowser, "wiki", redirect, challenge)
		code := codeOf(oe.send(t, annBrowser, http.MethodGet, login, string(ann.ID), nil, sameSite))
		if code == "" {
			t.Fatal("Ann's sign-in got no code")
		}
		codes = append(codes, code)
	}
	if r, c, anns := kept(); r != maxCodesEach || c != maxCodesEach || anns != maxCodesEach {
		t.Errorf("the provider keeps %d sign-ins, %d codes, %d of Ann's", r, c, anns)
	}
	trade := func(code string) string {
		var out struct {
			IDToken string `json:"id_token"`
			Error   string `json:"error"`
		}
		form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}, "code_verifier": {strings.Repeat("w", 50)}}
		basic := http.Header{"Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte("wiki:wiki-client-secret-0123456789abcdef"))}}
		readJSON(t, oe.do(t, http.MethodPost, oe.issuer+"/oauth/token", "", form, basic), &out)
		if out.IDToken != "" {
			return ""
		}
		return out.Error
	}
	if got := trade(codes[0]); got != "invalid_grant" {
		t.Errorf("Ann's oldest code traded: %q", got)
	}
	if got := trade(codes[len(codes)-1]); got != "" {
		t.Errorf("Ann's newest code didn't trade: %s", got)
	}

	// Bob signs in all the same.
	bobBrowser := oe.browser(t)
	login := oe.authorize(t, bobBrowser, "wiki", redirect, challenge)
	if code := codeOf(oe.send(t, bobBrowser, http.MethodGet, login, string(bob.ID), nil, sameSite)); code == "" || trade(code) != "" {
		t.Error("Bob couldn't sign in")
	}

	// Each person keeps their newest tokens.
	ctx := context.Background()
	first := ""
	for i := range maxTokensEach + 3 {
		id, _, err := p.storage.CreateAccessToken(ctx, &authRequest{clientID: "wiki", subject: string(ann.ID), person: ann.ID, scopes: []string{"openid"}})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = id
		}
	}
	p.storage.mu.Lock()
	_, kept0 := p.storage.tokens[first]
	anns := len(p.storage.tokensOf[ann.ID])
	p.storage.mu.Unlock()
	if kept0 || anns != maxTokensEach {
		t.Errorf("Ann keeps %d tokens, the first among them: %v", anns, kept0)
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
