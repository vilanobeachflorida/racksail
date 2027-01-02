package home

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/zitadel/oidc/v3/pkg/oidc"
	"github.com/zitadel/oidc/v3/pkg/op"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The panel answers as an OpenID Connect provider below oidcPath. An app
// sends the browser to oidcAuthorize, which hands it to the sign-in step of
// the panel's own at oidcLogin; that step sends it back to the app with a
// code once the person is signed in and may use the app.
//
// Nothing is kept of a sign-in until someone finishes it: its ID carries
// it, sealed with a key of the provider's, so requests from anyone can't
// fill the panel's memory. A cookie set at oidcAuthorize ties it to the
// browser that started it, and only that browser finishes it and gets the
// code, so a link to a sign-in someone else started signs nobody in for
// them.
//
// An app may ask that nothing be shown (prompt=none), which answers it at
// once, signed in or with login_required; or that the person have proved
// who they are lately (prompt=login, max_age), which sends someone signed
// in longer ago to confirm it's them first, at oidcConfirm. The grant that
// gives someone the app is their consent, and the person signed in to the
// panel the account, so prompt=consent and prompt=select_account ask for
// nothing more.
const (
	oidcPath      = "/api/v1/home/oidc"
	oidcAuthorize = oidcPath + "/authorize"
	oidcLogin     = oidcPath + "/login"
	// oidcConfirm is the module's screen where someone confirms it's them
	// before an app that asked for it signs them in.
	oidcConfirm = "/home/sign-in/confirm"
)

// How long what the provider hands out lasts, and how much of it it keeps.
const (
	// authRequestLife is how long someone has to sign in once an app sent
	// them, and codeLife how long the app then has to trade the code.
	authRequestLife = 10 * time.Minute
	codeLife        = 5 * time.Minute
	accessTokenLife = time.Hour
	idTokenLife     = time.Hour
	// maxPending bounds the codes waiting for their apps and the tokens
	// kept, so many sign-ins can't fill the panel's memory; each person
	// keeps their newest maxCodesEach codes and maxTokensEach tokens at
	// most, so nobody fills it with sign-ins of their own and keeps
	// everyone else out.
	maxPending    = 10_000
	maxCodesEach  = 16
	maxTokensEach = 64
	// maxSealed bounds a sign-in's sealed ID, which grows with the state,
	// nonce and redirect address the app sends.
	maxSealed = 8192
	// maxForm bounds the forms apps and browsers send, whose largest parts
	// are tokens and signed assertions. The library also reads forms with
	// files in them, and writes the files to the disk, which nothing that is
	// sent here has.
	maxForm = 64 << 10
)

// browserCookie ties the sign-ins a browser starts to it, for the paths of
// the provider alone. Its value is random, made the first time.
const browserCookie = "racksail_oidc_browser"

var browserValue = lazyregexp.New(`^[A-Za-z0-9_-]{43}$`)

// panelBase is where browsers and apps reach the panel: its host name with
// HTTPS, which the edge serves it under, or its own address and port.
func (m *Module) panelBase() string {
	svc := m.services()
	if svc == nil {
		return ""
	}
	p := svc.Config.Panel
	if p.Hostname != "" && p.Hostname != "localhost" && !p.Insecure {
		return "https://" + p.Hostname
	}
	host, port, err := net.SplitHostPort(p.Listen)
	if err != nil {
		return ""
	}
	if p.Hostname != "" {
		host = p.Hostname
	} else if a, err := netip.ParseAddr(host); err != nil || a.IsUnspecified() {
		return ""
	}
	scheme := "https"
	if p.Insecure {
		scheme = "http"
	}
	if scheme == "https" && port == "443" || scheme == "http" && port == "80" {
		return scheme + "://" + host
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

// issuer is the provider's issuer URL, which apps are set up with.
func (m *Module) issuer() string {
	base := m.panelBase()
	if base == "" {
		base = "https://localhost"
	}
	return base + oidcPath
}

// oidcProvider is the panel's OpenID Connect provider for the apps people
// set up to sign in with Racksail.
type oidcProvider struct {
	m        *Module
	issuer   string
	provider *op.Provider
	storage  *oidcStorage
	// endpoints are the library's, below oidcPath; handler adds the
	// provider's own steps in front of them.
	endpoints http.Handler
	handler   http.Handler
}

// provider returns the OpenID Connect provider, made the first time it is
// needed with the keys the module keeps.
func (m *Module) provider(ctx context.Context) (*oidcProvider, error) {
	issuer := m.issuer()
	m.mu.Lock()
	p := m.oidc
	m.mu.Unlock()
	if p != nil && p.issuer == issuer {
		return p, nil
	}
	key, err := m.signingKey(ctx)
	if err != nil {
		return nil, err
	}
	crypto, err := m.moduleSecret(ctx, "oidc-token-key")
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(crypto))
	sealKey, err := hkdf.Key(sha256.New, []byte(crypto), nil, "racksail oidc sign-in requests", 32)
	if err != nil {
		return nil, err
	}
	storage, err := newOIDCStorage(m, key, sealKey)
	if err != nil {
		return nil, err
	}
	cfg := &op.Config{
		CryptoKey: sum, CodeMethodS256: true, AuthMethodPost: true,
		SupportedScopes: []string{oidc.ScopeOpenID, oidc.ScopeProfile, oidc.ScopeEmail, scopeGroups},
		SupportedClaims: []string{"sub", "aud", "exp", "iat", "iss", "auth_time", "nonce", "name", "preferred_username", "email", "email_verified", claimGroups},
	}
	opts := []op.Option{}
	if strings.HasPrefix(issuer, "http://") {
		opts = append(opts, op.WithAllowInsecure())
	}
	provider, err := op.NewProvider(cfg, storage, op.StaticIssuer(issuer), opts...)
	if err != nil {
		return nil, fmt.Errorf("starting the OpenID Connect provider: %w", err)
	}
	p = &oidcProvider{m: m, issuer: issuer, provider: provider, storage: storage, endpoints: http.StripPrefix(oidcPath, provider)}
	mux := http.NewServeMux()
	mux.HandleFunc(oidcAuthorize, p.authorize)
	mux.HandleFunc("GET "+oidcLogin, p.login)
	mux.Handle(oidcPath+"/", p.endpoints)
	p.handler = mux
	m.mu.Lock()
	m.oidc = p
	m.mu.Unlock()
	return p, nil
}

// ServeOIDC answers the provider's endpoints and its sign-in step, which
// anyone may ask, while the module is on.
func (m *Module) ServeOIDC(w http.ResponseWriter, r *http.Request) {
	svc := m.services()
	if svc != nil && svc.Modules != nil && !svc.Modules.Enabled(m.Manifest().ID) {
		http.NotFound(w, r)
		return
	}
	if r.ContentLength > maxForm {
		http.Error(w, "The form is larger than any this takes.", http.StatusRequestEntityTooLarge)
		return
	}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxForm)
	}
	p, err := m.provider(r.Context())
	if err != nil {
		if svc != nil && svc.Log != nil {
			svc.Log.Error("answering for the OpenID Connect provider", "error", err)
		}
		http.Error(w, "The sign-in service isn't available.", http.StatusServiceUnavailable)
		return
	}
	p.handler.ServeHTTP(w, r)
}

// The scope and claim of a person's roles.
const (
	scopeGroups = "groups"
	claimGroups = "groups"
)

// signingKey is the RSA key ID tokens are signed with, which the module
// makes once and keeps among its secrets.
func (m *Module) signingKey(ctx context.Context) (*rsa.PrivateKey, error) {
	m.secretMu.Lock()
	defer m.secretMu.Unlock()
	const name = "oidc-signing-key"
	if pemKey, err := m.keptSecret(ctx, name); err != nil {
		return nil, err
	} else if pemKey != "" {
		block, _ := pem.Decode([]byte(pemKey))
		if block == nil {
			return nil, errors.New("the OpenID Connect signing key doesn't read")
		}
		k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, err
		}
		rk, ok := k.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("the OpenID Connect signing key isn't an RSA key")
		}
		return rk, nil
	}
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return nil, err
	}
	encoded := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	if err := m.putSecret(ctx, name, encoded); err != nil {
		return nil, err
	}
	return k, nil
}

// authorize is where an app sends a browser to sign in. The library reads
// the request and starts the sign-in with the value of the browser's
// cookie, made the first time the browser comes, so only this browser
// finishes it. A browser posting the request from another site doesn't
// send the cookie, since it is SameSite=Lax, and gets a new value, which
// leaves sign-ins it started before to be started again.
func (p *oidcProvider) authorize(w http.ResponseWriter, r *http.Request) {
	value := ""
	if c, err := r.Cookie(browserCookie); err == nil && browserValue.MatchString(c.Value) {
		value = c.Value
	} else {
		value = newBrowserValue()
	}
	http.SetCookie(w, &http.Cookie{
		Name: browserCookie, Value: value, Path: oidcPath, MaxAge: int(authRequestLife / time.Second),
		HttpOnly: true, Secure: auth.ClientFrom(r.Context()).Secure || r.TLS != nil, SameSite: http.SameSiteLaxMode,
	})
	p.endpoints.ServeHTTP(w, r.WithContext(withBrowser(r.Context(), value)))
}

func newBrowserValue() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

type browserKey struct{}

// withBrowser carries the value of the browser's cookie to the storage,
// which seals it into the sign-in the request starts.
func withBrowser(ctx context.Context, value string) context.Context {
	return context.WithValue(ctx, browserKey{}, value)
}

func browserFrom(ctx context.Context) (string, bool) {
	v, ok := ctx.Value(browserKey{}).(string)
	return v, ok && v != ""
}

// browserHash is what a sign-in keeps of its browser's cookie.
func browserHash(value string) []byte {
	sum := sha256.Sum256([]byte(value))
	return sum[:]
}

// login is where a browser comes once an app asked it to sign in: signed in
// to the panel and allowed to use the app, the person goes back to the app
// with a code; not signed in, to the panel's screens, which come back here.
// It goes on only for the browser that started the sign-in.
func (p *oidcProvider) login(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	q := r.URL.Query()
	req, ok := p.storage.open(q.Get("id"), time.Now())
	if !ok {
		http.Error(w, "This sign-in expired. Start it again from the app.", http.StatusBadRequest)
		return
	}
	if !req.startedBy(r) {
		http.Error(w, "This sign-in was started in another browser. Start it again from the app in this one.", http.StatusForbidden)
		return
	}
	// The app may have gone, or its addresses changed, since the sign-in
	// started; an address it no longer has isn't trusted with a code or an
	// error, so neither goes back before the app's addresses are checked.
	client, err := p.storage.clientResource(ctx, req.clientID)
	if errors.Is(err, errNotFound) {
		http.Error(w, "The app this sign-in started from isn't set up to sign in here any more.", http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, "This sign-in can't go on right now. Try again in a moment.", http.StatusServiceUnavailable)
		return
	}
	if err := op.ValidateAuthReqRedirectURI(&oidcClient{spec: client.Spec}, req.redirectURI, req.responseType); err != nil {
		http.Error(w, "The app no longer takes people back to where this sign-in started. Start it again from the app.", http.StatusBadRequest)
		return
	}
	silent := slices.Contains(req.prompt, oidc.PromptNone)
	actor, signedIn := auth.ActorFrom(ctx)
	if !signedIn || actor.Pending != "" || actor.Type != auth.ActorUser {
		// The panel's session cookie is strict, so a browser coming from
		// the app's site doesn't send it; coming again from this page, it
		// does.
		if !signedIn && q.Get("again") == "" && crossSite(r) {
			q.Set("again", "1")
			refresh(w, oidcLogin+"?"+q.Encode())
			return
		}
		switch {
		case silent && signedIn && actor.Type == auth.ActorUser:
			op.AuthRequestError(w, r, req, oidc.ErrInteractionRequired().WithDescription("the person has something to do in the panel first"), p.provider)
		case silent:
			op.AuthRequestError(w, r, req, oidc.ErrLoginRequired().WithDescription("the person isn't signed in"), p.provider)
		default:
			http.Redirect(w, r, "/#continue="+url.QueryEscape(oidcLogin+"?"+url.Values{"id": {req.id}}.Encode()), http.StatusSeeOther)
		}
		return
	}
	// An app that knows who signs in, from an ID token it had, signs in
	// nobody else.
	if req.hint != "" && req.hint != string(actor.ID) {
		op.AuthRequestError(w, r, req, oidc.ErrLoginRequired().WithDescription("someone else is signed in"), p.provider)
		return
	}
	if err := p.allowed(ctx, actor, client); err != nil {
		denied := oidc.ErrAccessDenied().WithDescription("%s", i18n.From(err).Message)
		op.AuthRequestError(w, r, req, denied, p.provider)
		return
	}
	now := time.Now()
	authTime, amr, fresh := authentication(actor, req, now)
	if !fresh {
		switch {
		case silent:
			op.AuthRequestError(w, r, req, oidc.ErrLoginRequired().WithDescription("the person signed in too long ago"), p.provider)
		case q.Get("cancel") != "":
			op.AuthRequestError(w, r, req, oidc.ErrLoginRequired().WithDescription("the person didn't confirm it's them"), p.provider)
		default:
			http.Redirect(w, r, oidcConfirm+"?"+url.Values{"id": {req.id}}.Encode(), http.StatusSeeOther)
		}
		return
	}
	done, err := p.storage.complete(req, actor, authTime, amr, now)
	if err != nil {
		op.AuthRequestError(w, r, req, err, p.provider)
		return
	}
	svc := p.m.services()
	publish(ctx, svc, events.Event{
		Type: EventAppSignIn, Subject: client.ID, Kind: OIDCClient.Name(), Scope: client.Scope, Actor: actor,
		Message: actor.Name + " signed in to " + client.Spec.Name + ".",
	}, SignInData{App: client.Spec.Name, ClientID: client.Spec.ClientID, Username: actor.Name})
	// The code goes back to the app from here, through this browser; the
	// library's own callback hands out none.
	op.AuthResponse(done, p.provider, w, r.WithContext(op.ContextWithIssuer(ctx, p.issuer)))
}

// allowed says whether someone may sign in to an app: they need the
// permission on it, and the validate hooks of home.oidc.sign_in may still
// refuse them.
func (p *oidcProvider) allowed(ctx context.Context, actor *auth.Actor, client *store.Object[OIDCClientSpec, OIDCClientStatus]) error {
	svc := p.m.services()
	if svc == nil || svc.Authorizer == nil {
		return i18n.ErrForbidden.New()
	}
	if err := svc.Authorizer.Authorize(ctx, actor, PermSignIn, auth.Target{Scope: client.Scope, Object: client.ID}); err != nil {
		return err
	}
	if svc.Hooks != nil {
		return svc.Hooks.Check(ctx, PointSignIn, actor, SignInData{App: client.Spec.Name, ClientID: client.Spec.ClientID, Username: actor.Name})
	}
	return nil
}

// authentication is when and how the person behind a sign-in last proved
// who they are, as the app learns it: when they signed in to the panel,
// with the methods of RFC 8176 that did it; or, when the sign-in asks for
// a more recent proof than that, when they last confirmed it's them,
// whose way the panel doesn't keep. fresh says whether either is recent
// enough for the sign-in's prompt=login or max_age.
func authentication(actor *auth.Actor, req *authRequest, now time.Time) (at time.Time, amr []string, fresh bool) {
	at, amr = actor.SignedInAt, signInMethods(actor)
	if req.maxAge == nil || req.recent(at, now) {
		return at, amr, true
	}
	if req.recent(actor.SteppedUpAt, now) {
		return actor.SteppedUpAt, nil, true
	}
	return at, amr, false
}

// recent reports whether proving who they are at t is recent enough for a
// sign-in: after the app asked, or within its max_age. prompt=login is a
// max_age of 0.
func (a *authRequest) recent(t, now time.Time) bool {
	switch {
	case t.IsZero():
		return false
	case !t.Before(a.started):
		return true
	}
	return a.maxAge != nil && now.Sub(t) <= time.Duration(*a.maxAge)*time.Second
}

// signInMethods names how someone signed in to the panel as RFC 8176 does:
// pwd for a password, hwk for a passkey, otp for an authenticator app's
// code or a recovery code, and mfa once two steps did it, an add-on's
// second step or another provider's sign-in among them. A browser the
// person trusts proves nothing of itself, and a setup or invitation link,
// or someone viewing the panel as the person, has no name there, so an app
// learns nothing of those.
func signInMethods(actor *auth.Actor) []string {
	if actor.Impersonator != "" {
		return nil
	}
	var out []string
	add := func(method string) {
		if !slices.Contains(out, method) {
			out = append(out, method)
		}
	}
	steps := 0
	switch m := actor.SignInMethod; {
	case m == "password":
		add("pwd")
		steps++
	case m == "passkey":
		add("hwk")
		steps++
	case strings.HasPrefix(m, "provider:"):
		steps++
	}
	switch f := actor.SecondFactor; {
	case f == "totp" || f == "recovery":
		add("otp")
		steps++
	case f == "passkey":
		add("hwk")
		steps++
	case strings.HasPrefix(f, "mfa:"):
		steps++
	}
	if steps > 1 {
		add("mfa")
	}
	return out
}

// crossSite reports whether the browser came from another site, which
// keeps the panel's strict session cookie from the request.
func crossSite(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	return site == "" || site == "cross-site"
}

// refresh answers with a page that goes on to target at once, from the
// panel's own page.
func refresh(w http.ResponseWriter, target string) {
	link := html.EscapeString(target)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, "<!doctype html><html lang=\"en\"><head><meta charset=\"utf-8\"><meta http-equiv=\"refresh\" content=\"0;url=%s\">"+
		"<title>Signing in</title></head><body><p><a href=\"%s\">Continue signing in</a></p></body></html>\n", link, link)
}

// oidcStorage is what the provider keeps: the sign-ins people finished,
// until their apps trade the codes, and the access tokens it handed out, in
// memory, since both last minutes; the apps are the module's resources, and
// the signing key one of its secrets. Sign-ins nobody finished yet are kept
// nowhere, since their IDs carry them.
type oidcStorage struct {
	m   *Module
	key *rsa.PrivateKey
	kid string
	// sealer seals the sign-ins that started into their IDs.
	sealer cipher.AEAD

	mu sync.Mutex
	// requests are the finished sign-ins by ID, codes their IDs by code,
	// and pendingOf each person's, oldest first.
	requests  map[string]*authRequest
	codes     map[string]string
	pendingOf map[store.ID][]string
	// tokens are the access tokens by ID, and tokensOf each person's,
	// oldest first.
	tokens   map[string]*accessToken
	tokensOf map[store.ID][]string
}

func newOIDCStorage(m *Module, key *rsa.PrivateKey, sealKey []byte) (*oidcStorage, error) {
	der, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	sum := sha256.Sum256(der)
	block, err := aes.NewCipher(sealKey)
	if err != nil {
		return nil, err
	}
	sealer, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &oidcStorage{
		m: m, key: key, kid: hex.EncodeToString(sum[:8]), sealer: sealer,
		requests: map[string]*authRequest{}, codes: map[string]string{}, pendingOf: map[store.ID][]string{},
		tokens: map[string]*accessToken{}, tokensOf: map[store.ID][]string{},
	}, nil
}

// authRequest is a sign-in: one that started, as its sealed ID carries it,
// or one someone finished, which the storage keeps under an ID of its own
// until the app trades its code.
type authRequest struct {
	id, clientID, redirectURI, state, nonce string
	responseType                            oidc.ResponseType
	responseMode                            oidc.ResponseMode
	scopes                                  []string
	challenge                               *oidc.CodeChallenge
	// browser is the hash of the cookie of the browser that started it.
	browser []byte
	// prompt and maxAge are what the app asked of the person, and hint who
	// it expects, from an ID token it had; started is when it asked.
	prompt  []string
	maxAge  *uint
	hint    string
	started time.Time
	subject string
	// person is who stands behind the sign-in, whoever impersonates the
	// subject or the subject themselves, whose share of what the storage
	// keeps it counts against.
	person store.ID
	code   string
	// authTime and amr are when and how the person last proved who they
	// are.
	authTime time.Time
	amr      []string
	done     bool
	expires  time.Time
}

func (a *authRequest) GetID() string                         { return a.id }
func (a *authRequest) GetACR() string                        { return "" }
func (a *authRequest) GetAMR() []string                      { return slices.Clone(a.amr) }
func (a *authRequest) GetAudience() []string                 { return []string{a.clientID} }
func (a *authRequest) GetAuthTime() time.Time                { return a.authTime }
func (a *authRequest) GetClientID() string                   { return a.clientID }
func (a *authRequest) GetCodeChallenge() *oidc.CodeChallenge { return a.challenge }
func (a *authRequest) GetNonce() string                      { return a.nonce }
func (a *authRequest) GetRedirectURI() string                { return a.redirectURI }
func (a *authRequest) GetResponseType() oidc.ResponseType    { return a.responseType }
func (a *authRequest) GetResponseMode() oidc.ResponseMode    { return a.responseMode }
func (a *authRequest) GetScopes() []string                   { return a.scopes }
func (a *authRequest) GetState() string                      { return a.state }
func (a *authRequest) GetSubject() string                    { return a.subject }
func (a *authRequest) Done() bool                            { return a.done }

// startedBy reports whether a request comes from the browser that started
// the sign-in.
func (a *authRequest) startedBy(r *http.Request) bool {
	c, err := r.Cookie(browserCookie)
	if err != nil || !browserValue.MatchString(c.Value) || len(a.browser) == 0 {
		return false
	}
	return subtle.ConstantTimeCompare(browserHash(c.Value), a.browser) == 1
}

// sealedRequest is a sign-in that started, as its ID carries it.
type sealedRequest struct {
	ClientID     string            `json:"c"`
	RedirectURI  string            `json:"r"`
	State        string            `json:"s,omitempty"`
	Nonce        string            `json:"n,omitempty"`
	ResponseType oidc.ResponseType `json:"t"`
	ResponseMode oidc.ResponseMode `json:"m,omitempty"`
	Scopes       []string          `json:"o,omitempty"`
	// Challenge is the PKCE challenge, always S256.
	Challenge string   `json:"h,omitempty"`
	Browser   []byte   `json:"b"`
	Prompt    []string `json:"p,omitempty"`
	MaxAge    *uint    `json:"a,omitempty"`
	Hint      string   `json:"u,omitempty"`
	// Started is in milliseconds, so a proof a moment before the app asked
	// doesn't pass for one after.
	Started int64 `json:"i"`
	Expires int64 `json:"e"`
}

// sealLabel is what every sealed sign-in is bound to besides its contents.
var sealLabel = []byte("racksail oidc sign-in")

// seal makes a sign-in that started into its ID, which only the provider
// reads and nobody can change.
func (s *oidcStorage) seal(a *authRequest) (string, error) {
	sr := sealedRequest{
		ClientID: a.clientID, RedirectURI: a.redirectURI, State: a.state, Nonce: a.nonce,
		ResponseType: a.responseType, ResponseMode: a.responseMode, Scopes: a.scopes,
		Browser: a.browser, Prompt: a.prompt, MaxAge: a.maxAge, Hint: a.hint,
		Started: a.started.UnixMilli(), Expires: a.expires.Unix(),
	}
	if a.challenge != nil {
		sr.Challenge = a.challenge.Challenge
	}
	plain, err := json.Marshal(sr)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, s.sealer.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(s.sealer.Seal(nonce, nonce, plain, sealLabel)), nil
}

// open reads a sign-in that started back from its ID, while it lasts.
func (s *oidcStorage) open(id string, now time.Time) (*authRequest, bool) {
	if id == "" || len(id) > maxSealed {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(id)
	n := s.sealer.NonceSize()
	if err != nil || len(raw) < n {
		return nil, false
	}
	plain, err := s.sealer.Open(nil, raw[:n], raw[n:], sealLabel)
	if err != nil {
		return nil, false
	}
	var sr sealedRequest
	if err := json.Unmarshal(plain, &sr); err != nil {
		return nil, false
	}
	expires := time.Unix(sr.Expires, 0)
	if !now.Before(expires) {
		return nil, false
	}
	a := &authRequest{
		id: id, clientID: sr.ClientID, redirectURI: sr.RedirectURI, state: sr.State, nonce: sr.Nonce,
		responseType: sr.ResponseType, responseMode: sr.ResponseMode, scopes: sr.Scopes,
		browser: sr.Browser, prompt: sr.Prompt, maxAge: sr.MaxAge, hint: sr.Hint,
		started: time.UnixMilli(sr.Started), expires: expires,
	}
	if sr.Challenge != "" {
		a.challenge = &oidc.CodeChallenge{Challenge: sr.Challenge, Method: oidc.CodeChallengeMethodS256}
	}
	return a, true
}

// accessToken is an access token the provider handed out.
type accessToken struct {
	id, clientID, subject string
	person                store.ID
	audience, scopes      []string
	expires               time.Time
}

func newSecretID() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// personOf is who stands behind what an actor does.
func personOf(actor *auth.Actor) store.ID {
	if actor.Impersonator != "" {
		return actor.Impersonator
	}
	return actor.ID
}

// without takes id out of a person's list, if it is there, dropping the
// person once they have nothing left.
func without(lists map[store.ID][]string, person store.ID, id string) {
	list := slices.DeleteFunc(lists[person], func(x string) bool { return x == id })
	if len(list) == 0 {
		delete(lists, person)
		return
	}
	lists[person] = list
}

// dropRequest forgets a finished sign-in and its code. The caller holds
// s.mu, as for dropToken and prune.
func (s *oidcStorage) dropRequest(id string) {
	r, ok := s.requests[id]
	if !ok {
		return
	}
	delete(s.requests, id)
	if r.code != "" {
		delete(s.codes, r.code)
	}
	without(s.pendingOf, r.person, id)
}

// dropToken forgets an access token.
func (s *oidcStorage) dropToken(id string) {
	t, ok := s.tokens[id]
	if !ok {
		return
	}
	delete(s.tokens, id)
	without(s.tokensOf, t.person, id)
}

// prune drops what expired.
func (s *oidcStorage) prune(now time.Time) {
	for id, r := range s.requests {
		if !now.Before(r.expires) {
			s.dropRequest(id)
		}
	}
	for id, t := range s.tokens {
		if !now.Before(t.expires) {
			s.dropToken(id)
		}
	}
}

// complete keeps a sign-in someone finished, under an ID of its own, until
// its app trades the code, making room among the person's own first.
// authTime and amr are when and how they last proved who they are.
func (s *oidcStorage) complete(started *authRequest, actor *auth.Actor, authTime time.Time, amr []string, now time.Time) (*authRequest, error) {
	done := *started
	done.id, done.subject, done.person = newSecretID(), string(actor.ID), personOf(actor)
	done.authTime, done.amr, done.done, done.expires = authTime.UTC(), slices.Clone(amr), true, now.Add(codeLife)
	if authTime.IsZero() {
		done.authTime = time.Time{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune(now)
	for len(s.pendingOf[done.person]) >= maxCodesEach {
		oldest := s.pendingOf[done.person][0]
		s.dropRequest(oldest)
		without(s.pendingOf, done.person, oldest)
	}
	if len(s.requests) >= maxPending {
		return nil, oidc.ErrServerError().WithDescription("too many sign-ins are under way; try again in a few minutes")
	}
	s.requests[done.id] = &done
	s.pendingOf[done.person] = append(s.pendingOf[done.person], done.id)
	return &done, nil
}

// clientResource reads the app with a client ID.
func (s *oidcStorage) clientResource(ctx context.Context, clientID string) (*store.Object[OIDCClientSpec, OIDCClientStatus], error) {
	svc := s.m.services()
	if svc == nil {
		return nil, errors.New("the home module isn't started")
	}
	objs, _, err := OIDCClient.List(ctx, svc.Store, store.Query{Index: map[string]string{"clientId": clientID}, Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(objs) == 0 || objs[0].Deleted() || objs[0].Spec.ClientID != clientID {
		return nil, errNotFound
	}
	return objs[0], nil
}

// errNotFound is what the provider hears of an app or a sign-in that isn't
// there.
var errNotFound = notFound{}

type notFound struct{}

func (notFound) Error() string { return "not found" }
func (notFound) IsNotFound()   {}

// CreateAuthRequest starts a sign-in for the browser whose cookie the
// request carries, keeping nothing: the sign-in's ID carries it.
func (s *oidcStorage) CreateAuthRequest(ctx context.Context, req *oidc.AuthRequest, userID string) (op.AuthRequest, error) {
	// PKCE is S256 alone, since a plain challenge is the verifier itself,
	// and an app without a secret has nothing else to prove itself with.
	if req.CodeChallenge != "" && req.CodeChallengeMethod != oidc.CodeChallengeMethodS256 {
		return nil, oidc.ErrInvalidRequest().WithDescription("use PKCE with code_challenge_method S256")
	}
	if req.CodeChallenge == "" {
		client, err := s.clientResource(ctx, req.ClientID)
		if err != nil {
			return nil, err
		}
		if client.Spec.Public {
			return nil, oidc.ErrInvalidRequest().WithDescription("an app without a secret must use PKCE with code_challenge_method S256")
		}
	}
	browser, ok := browserFrom(ctx)
	if !ok {
		return nil, oidc.ErrInvalidRequest().WithDescription("start signing in at " + oidcAuthorize)
	}
	// The library turned prompt=login into a max_age of 0 already, and
	// userID is whom the request's id_token_hint names.
	now := time.Now()
	a := &authRequest{
		clientID: req.ClientID, redirectURI: req.RedirectURI, state: req.State, nonce: req.Nonce,
		responseType: req.ResponseType, responseMode: req.ResponseMode, scopes: slices.Clone([]string(req.Scopes)),
		browser: browserHash(browser), prompt: slices.Clone([]string(req.Prompt)), maxAge: req.MaxAge, hint: userID,
		started: now, expires: now.Add(authRequestLife),
	}
	if req.CodeChallenge != "" {
		a.challenge = &oidc.CodeChallenge{Challenge: req.CodeChallenge, Method: req.CodeChallengeMethod}
	}
	id, err := s.seal(a)
	if err != nil {
		return nil, err
	}
	if len(id) > maxSealed {
		return nil, oidc.ErrInvalidRequest().WithDescription("the state, nonce and redirect address are too long")
	}
	a.id = id
	return a, nil
}

// AuthRequestByID finds nothing: the provider hands out codes from its own
// sign-in step alone, to the browser that started the sign-in, so the
// library's callback, which would hand one to anyone with a finished
// sign-in's ID, has none to give.
func (s *oidcStorage) AuthRequestByID(ctx context.Context, id string) (op.AuthRequest, error) {
	return nil, errNotFound
}

func (s *oidcStorage) AuthRequestByCode(ctx context.Context, code string) (op.AuthRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.codes[code]
	if !ok {
		return nil, errNotFound
	}
	r, ok := s.requests[id]
	if !ok || !time.Now().Before(r.expires) {
		return nil, errNotFound
	}
	return r, nil
}

func (s *oidcStorage) SaveAuthCode(ctx context.Context, id, code string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.requests[id]
	if !ok {
		return errNotFound
	}
	if r.code != "" {
		delete(s.codes, r.code)
	}
	r.code = code
	s.codes[code] = id
	return nil
}

func (s *oidcStorage) DeleteAuthRequest(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropRequest(id)
	return nil
}

func (s *oidcStorage) CreateAccessToken(ctx context.Context, req op.TokenRequest) (string, time.Time, error) {
	now := time.Now()
	t := &accessToken{
		id: newSecretID(), subject: req.GetSubject(), person: store.ID(req.GetSubject()),
		audience: slices.Clone(req.GetAudience()), scopes: slices.Clone(req.GetScopes()), expires: now.Add(accessTokenLife),
	}
	if a, ok := req.(*authRequest); ok {
		t.clientID, t.person = a.clientID, a.person
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune(now)
	for len(s.tokensOf[t.person]) >= maxTokensEach {
		oldest := s.tokensOf[t.person][0]
		s.dropToken(oldest)
		without(s.tokensOf, t.person, oldest)
	}
	if len(s.tokens) >= maxPending {
		return "", time.Time{}, oidc.ErrServerError().WithDescription("too many tokens are in use")
	}
	s.tokens[t.id] = t
	s.tokensOf[t.person] = append(s.tokensOf[t.person], t.id)
	return t.id, t.expires, nil
}

// errNoRefresh is what the provider says of refresh tokens, which it hands
// out none of: apps sign in again, which takes no input while the panel's
// session lasts.
var errNoRefresh = oidc.ErrUnsupportedGrantType().WithDescription("this provider hands out no refresh tokens")

func (s *oidcStorage) CreateAccessAndRefreshTokens(ctx context.Context, req op.TokenRequest, current string) (string, string, time.Time, error) {
	return "", "", time.Time{}, errNoRefresh
}

func (s *oidcStorage) TokenRequestByRefreshToken(ctx context.Context, token string) (op.RefreshTokenRequest, error) {
	return nil, op.ErrInvalidRefreshToken
}

func (s *oidcStorage) TerminateSession(ctx context.Context, userID, clientID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, t := range s.tokens {
		if t.subject == userID && (clientID == "" || t.clientID == clientID) {
			s.dropToken(id)
		}
	}
	return nil
}

func (s *oidcStorage) RevokeToken(ctx context.Context, tokenOrID, userID, clientID string) *oidc.Error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tokens[tokenOrID]
	if !ok {
		return nil
	}
	if t.clientID != clientID {
		return oidc.ErrInvalidClient().WithDescription("the token was handed to another app")
	}
	s.dropToken(tokenOrID)
	return nil
}

func (s *oidcStorage) GetRefreshTokenInfo(ctx context.Context, clientID, token string) (string, string, error) {
	return "", "", op.ErrInvalidRefreshToken
}

// signing is the provider's key as op signs with it.
type signing struct {
	key *rsa.PrivateKey
	id  string
}

func (k signing) SignatureAlgorithm() jose.SignatureAlgorithm { return jose.RS256 }
func (k signing) Key() any                                    { return k.key }
func (k signing) ID() string                                  { return k.id }

// public is the provider's public key as apps check tokens with it.
type public struct {
	key *rsa.PublicKey
	id  string
}

func (k public) ID() string                         { return k.id }
func (k public) Algorithm() jose.SignatureAlgorithm { return jose.RS256 }
func (k public) Use() string                        { return "sig" }
func (k public) Key() any                           { return k.key }

func (s *oidcStorage) SigningKey(ctx context.Context) (op.SigningKey, error) {
	return signing{key: s.key, id: s.kid}, nil
}

func (s *oidcStorage) SignatureAlgorithms(ctx context.Context) ([]jose.SignatureAlgorithm, error) {
	return []jose.SignatureAlgorithm{jose.RS256}, nil
}

func (s *oidcStorage) KeySet(ctx context.Context) ([]op.Key, error) {
	return []op.Key{public{key: &s.key.PublicKey, id: s.kid}}, nil
}

func (s *oidcStorage) GetClientByClientID(ctx context.Context, clientID string) (op.Client, error) {
	obj, err := s.clientResource(ctx, clientID)
	if err != nil {
		return nil, err
	}
	return &oidcClient{spec: obj.Spec}, nil
}

// AuthorizeClientIDSecret checks the secret an app signs in with. An empty
// one never matches, whatever the app's is.
func (s *oidcStorage) AuthorizeClientIDSecret(ctx context.Context, clientID, secret string) error {
	if secret == "" {
		return oidc.ErrInvalidClient()
	}
	obj, err := s.clientResource(ctx, clientID)
	if err != nil {
		return oidc.ErrInvalidClient()
	}
	if obj.Spec.Public || obj.Spec.Secret == "" {
		return oidc.ErrInvalidClient().WithDescription("the app is public and has no secret")
	}
	svc := s.m.services()
	want, err := secretOf(ctx, svc.Secrets, obj.Spec.Secret)
	if err != nil {
		return err
	}
	if want == "" || subtle.ConstantTimeCompare([]byte(want), []byte(secret)) != 1 {
		return oidc.ErrInvalidClient()
	}
	return nil
}

func (s *oidcStorage) SetUserinfoFromScopes(ctx context.Context, info *oidc.UserInfo, userID, clientID string, scopes []string) error {
	return nil
}

// SetUserinfoFromRequest fills in what an ID token says of the person.
func (s *oidcStorage) SetUserinfoFromRequest(ctx context.Context, info *oidc.UserInfo, req op.IDTokenRequest, scopes []string) error {
	return s.userinfo(ctx, info, req.GetSubject(), req.GetClientID(), scopes)
}

func (s *oidcStorage) SetUserinfoFromToken(ctx context.Context, info *oidc.UserInfo, tokenID, subject, origin string) error {
	s.mu.Lock()
	t, ok := s.tokens[tokenID]
	s.mu.Unlock()
	if !ok || time.Now().After(t.expires) {
		return oidc.ErrAccessDenied().WithDescription("the token expired")
	}
	return s.userinfo(ctx, info, t.subject, t.clientID, t.scopes)
}

func (s *oidcStorage) SetIntrospectionFromToken(ctx context.Context, intro *oidc.IntrospectionResponse, tokenID, subject, clientID string) error {
	s.mu.Lock()
	t, ok := s.tokens[tokenID]
	s.mu.Unlock()
	if !ok || time.Now().After(t.expires) || t.clientID != clientID {
		return oidc.ErrAccessDenied()
	}
	var info oidc.UserInfo
	if err := s.userinfo(ctx, &info, t.subject, t.clientID, t.scopes); err != nil {
		return err
	}
	intro.SetUserInfo(&info)
	intro.Active, intro.Scope, intro.ClientID = true, t.scopes, t.clientID
	intro.Expiration = oidc.FromTime(t.expires)
	return nil
}

// userinfo is what an app learns of a person: who they are with the
// profile scope, their email address with the email scope and their roles
// with the groups scope. A person turned off or no longer allowed to use
// the app is refused.
func (s *oidcStorage) userinfo(ctx context.Context, info *oidc.UserInfo, subject, clientID string, scopes []string) error {
	svc := s.m.services()
	if svc == nil || svc.Identity == nil {
		return oidc.ErrServerError()
	}
	user, err := svc.Identity.User(ctx, store.ID(subject))
	if err != nil || user.Disabled {
		return oidc.ErrAccessDenied().WithDescription("the person can't sign in any more")
	}
	client, err := s.clientResource(ctx, clientID)
	if err != nil {
		return oidc.ErrAccessDenied().WithDescription("the app isn't set up any more")
	}
	actor := &auth.Actor{Type: auth.ActorUser, ID: user.ID, Name: user.Username, Grants: user.Grants}
	if err := svc.Authorizer.Authorize(ctx, actor, PermSignIn, auth.Target{Scope: client.Scope, Object: client.ID}); err != nil {
		return oidc.ErrAccessDenied().WithDescription("the person may not use the app any more")
	}
	info.Subject = subject
	for _, scope := range scopes {
		switch scope {
		case oidc.ScopeProfile:
			info.PreferredUsername, info.Name = user.Username, user.Name
		case oidc.ScopeEmail:
			info.Email = user.Email
		case scopeGroups:
			info.AppendClaims(claimGroups, rolesOn(user.Grants, client.ID))
		}
	}
	return nil
}

// rolesOn are a person's roles that reach a resource of the server's: those
// of their grants on the whole server, or on the resource itself.
func rolesOn(grants []auth.Grant, id store.ID) []string {
	out := []string{}
	for _, g := range grants {
		if g.Object != "" && g.Object != id || g.Object == "" && g.Scope.Level != store.ScopeServer {
			continue
		}
		if !slices.Contains(out, string(g.Role)) {
			out = append(out, string(g.Role))
		}
	}
	return out
}

func (s *oidcStorage) GetPrivateClaimsFromScopes(ctx context.Context, userID, clientID string, scopes []string) (map[string]any, error) {
	return nil, nil
}

func (s *oidcStorage) GetKeyByIDAndClientID(ctx context.Context, keyID, clientID string) (*jose.JSONWebKey, error) {
	return nil, errNotFound
}

func (s *oidcStorage) ValidateJWTProfileScopes(ctx context.Context, userID string, scopes []string) ([]string, error) {
	return nil, oidc.ErrUnsupportedGrantType()
}

func (s *oidcStorage) Health(ctx context.Context) error { return nil }

// oidcClient is an app as the provider sees it.
type oidcClient struct{ spec OIDCClientSpec }

func (c *oidcClient) GetID() string                    { return c.spec.ClientID }
func (c *oidcClient) RedirectURIs() []string           { return slices.Clone(c.spec.RedirectURIs) }
func (c *oidcClient) PostLogoutRedirectURIs() []string { return slices.Clone(c.spec.LogoutURIs) }

// ApplicationType is web for an app that keeps a secret, native for a
// public one that comes back to an app's own scheme or to loopback, and a
// browser's otherwise.
func (c *oidcClient) ApplicationType() op.ApplicationType {
	if !c.spec.Public {
		return op.ApplicationTypeWeb
	}
	for _, u := range c.spec.RedirectURIs {
		if !strings.HasPrefix(u, "https://") {
			return op.ApplicationTypeNative
		}
	}
	return op.ApplicationTypeUserAgent
}

func (c *oidcClient) AuthMethod() oidc.AuthMethod {
	if c.spec.Public {
		return oidc.AuthMethodNone
	}
	return oidc.AuthMethodBasic
}

func (c *oidcClient) ResponseTypes() []oidc.ResponseType {
	return []oidc.ResponseType{oidc.ResponseTypeCode}
}
func (c *oidcClient) GrantTypes() []oidc.GrantType { return []oidc.GrantType{oidc.GrantTypeCode} }
func (c *oidcClient) LoginURL(id string) string    { return oidcLogin + "?id=" + url.QueryEscape(id) }
func (c *oidcClient) AccessTokenType() op.AccessTokenType {
	return op.AccessTokenTypeBearer
}
func (c *oidcClient) IDTokenLifetime() time.Duration { return idTokenLife }
func (c *oidcClient) DevMode() bool                  { return false }
func (c *oidcClient) RestrictAdditionalIdTokenScopes() func([]string) []string {
	return func(scopes []string) []string { return scopes }
}
func (c *oidcClient) RestrictAdditionalAccessTokenScopes() func([]string) []string {
	return func(scopes []string) []string { return scopes }
}
func (c *oidcClient) IsScopeAllowed(scope string) bool     { return scope == scopeGroups }
func (c *oidcClient) IDTokenUserinfoClaimsAssertion() bool { return true }
func (c *oidcClient) ClockSkew() time.Duration             { return 0 }

// checkRedirect checks where an app takes people back to: HTTPS, or for a
// public app its own scheme or a loopback address; never with a fragment.
func checkRedirect(raw string, public bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Fragment != "" || strings.ContainsAny(raw, " \t\r\n") {
		return errors.New("use an absolute URL without a fragment, such as https://app.example.com/callback")
	}
	switch u.Scheme {
	case "https":
		if u.Host == "" {
			return errors.New("give the app's host")
		}
		return nil
	case "http":
		host := u.Hostname()
		if a, err := netip.ParseAddr(host); public && (host == "localhost" || err == nil && a.IsLoopback()) {
			return nil
		}
		return errors.New("use https; plain http only works for an app on this computer")
	}
	if !public {
		return errors.New("an app with a secret takes people back to an https address")
	}
	if strings.Contains(u.Scheme, ".") || len(u.Scheme) > 2 {
		return nil
	}
	return errors.New("use https, or the app's own scheme such as com.example.app")
}
