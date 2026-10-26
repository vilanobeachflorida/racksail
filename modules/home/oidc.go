package home

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/hex"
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
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The panel answers as an OpenID Connect provider below oidcPath, with the
// sign-in step of its own at oidcLogin.
const (
	oidcPath  = "/api/v1/home/oidc"
	oidcLogin = oidcPath + "/login"
)

// How long what the provider hands out lasts.
const (
	authRequestLife = 10 * time.Minute
	accessTokenLife = time.Hour
	idTokenLife     = time.Hour
	// maxPending bounds the sign-ins under way and the tokens kept, so
	// many requests can't fill the panel's memory.
	maxPending = 10_000
)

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
	handler  http.Handler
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
	storage := newOIDCStorage(m, key)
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
	p = &oidcProvider{m: m, issuer: issuer, provider: provider, storage: storage}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+oidcLogin, p.login)
	mux.Handle(oidcPath+"/", http.StripPrefix(oidcPath, provider))
	p.handler = mux
	m.mu.Lock()
	m.oidc = p
	m.mu.Unlock()
	return p, nil
}

// ServeOIDC answers the provider's endpoints and its sign-in step.
func (m *Module) ServeOIDC(w http.ResponseWriter, r *http.Request) {
	p, err := m.provider(r.Context())
	if err != nil {
		svc := m.services()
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

// login is where a browser comes once an app asked it to sign in: signed in
// to the panel and allowed to use the app, the person goes back to the app
// with a code; not signed in, to the panel's screens, which come back here.
func (p *oidcProvider) login(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	q := r.URL.Query()
	id := q.Get("id")
	req, ok := p.storage.request(id)
	if !ok {
		http.Error(w, "This sign-in expired. Start it again from the app.", http.StatusBadRequest)
		return
	}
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
		q.Del("again")
		http.Redirect(w, r, "/#continue="+url.QueryEscape(oidcLogin+"?"+q.Encode()), http.StatusSeeOther)
		return
	}
	client, err := p.storage.clientResource(ctx, req.clientID)
	if err != nil {
		op.AuthRequestError(w, r, req, oidc.ErrServerError().WithDescription("the app isn't set up any more"), p.provider)
		return
	}
	if err := p.allowed(ctx, actor, client); err != nil {
		denied := oidc.ErrAccessDenied().WithDescription("%s", i18n.From(err).Message)
		op.AuthRequestError(w, r, req, denied, p.provider)
		return
	}
	if !p.storage.complete(id, string(actor.ID), time.Now()) {
		http.Error(w, "This sign-in expired. Start it again from the app.", http.StatusBadRequest)
		return
	}
	svc := p.m.services()
	publish(ctx, svc, events.Event{
		Type: EventAppSignIn, Subject: client.ID, Kind: OIDCClient.Name(), Scope: client.Scope, Actor: actor,
		Message: actor.Name + " signed in to " + client.Spec.Name + ".",
	}, SignInData{App: client.Spec.Name, ClientID: client.Spec.ClientID, Username: actor.Name})
	back := op.AuthCallbackURL(p.provider)(op.ContextWithIssuer(ctx, p.issuer), id)
	http.Redirect(w, r, back, http.StatusSeeOther)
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

// oidcStorage is what the provider keeps: the sign-ins under way and the
// access tokens it handed out, in memory, since both last minutes; the apps
// are the module's resources, and the signing key one of its secrets.
type oidcStorage struct {
	m   *Module
	key *rsa.PrivateKey
	kid string

	mu       sync.Mutex
	requests map[string]*authRequest
	codes    map[string]string
	tokens   map[string]*accessToken
}

func newOIDCStorage(m *Module, key *rsa.PrivateKey) *oidcStorage {
	der, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	sum := sha256.Sum256(der)
	return &oidcStorage{
		m: m, key: key, kid: hex.EncodeToString(sum[:8]),
		requests: map[string]*authRequest{}, codes: map[string]string{}, tokens: map[string]*accessToken{},
	}
}

// authRequest is a sign-in under way.
type authRequest struct {
	id, clientID, redirectURI, state, nonce string
	responseType                            oidc.ResponseType
	responseMode                            oidc.ResponseMode
	scopes                                  []string
	challenge                               *oidc.CodeChallenge
	subject                                 string
	authTime                                time.Time
	done                                    bool
	expires                                 time.Time
}

func (a *authRequest) GetID() string                         { return a.id }
func (a *authRequest) GetACR() string                        { return "" }
func (a *authRequest) GetAMR() []string                      { return []string{"pwd"} }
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

// accessToken is an access token the provider handed out.
type accessToken struct {
	id, clientID, subject string
	audience, scopes      []string
	expires               time.Time
}

func newSecretID() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// prune drops what expired, and when the maps are still full, the oldest.
// The caller holds s.mu.
func (s *oidcStorage) prune(now time.Time) {
	for id, r := range s.requests {
		if now.After(r.expires) {
			delete(s.requests, id)
		}
	}
	for code, id := range s.codes {
		if _, ok := s.requests[id]; !ok {
			delete(s.codes, code)
		}
	}
	for id, t := range s.tokens {
		if now.After(t.expires) {
			delete(s.tokens, id)
		}
	}
}

func (s *oidcStorage) request(id string) (*authRequest, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.requests[id]
	if !ok || time.Now().After(r.expires) {
		return nil, false
	}
	return r, true
}

// complete marks a sign-in as done by a person.
func (s *oidcStorage) complete(id, subject string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.requests[id]
	if !ok || now.After(r.expires) {
		return false
	}
	r.subject, r.authTime, r.done = subject, now.UTC(), true
	return true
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
	now := time.Now()
	a := &authRequest{
		id: newSecretID(), clientID: req.ClientID, redirectURI: req.RedirectURI, state: req.State, nonce: req.Nonce,
		responseType: req.ResponseType, responseMode: req.ResponseMode, scopes: slices.Clone([]string(req.Scopes)),
		expires: now.Add(authRequestLife),
	}
	if req.CodeChallenge != "" {
		a.challenge = &oidc.CodeChallenge{Challenge: req.CodeChallenge, Method: req.CodeChallengeMethod}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune(now)
	if len(s.requests) >= maxPending {
		return nil, oidc.ErrServerError().WithDescription("too many sign-ins are under way; try again in a few minutes")
	}
	s.requests[a.id] = a
	return a, nil
}

func (s *oidcStorage) AuthRequestByID(ctx context.Context, id string) (op.AuthRequest, error) {
	if r, ok := s.request(id); ok {
		return r, nil
	}
	return nil, errNotFound
}

func (s *oidcStorage) AuthRequestByCode(ctx context.Context, code string) (op.AuthRequest, error) {
	s.mu.Lock()
	id, ok := s.codes[code]
	s.mu.Unlock()
	if !ok {
		return nil, errNotFound
	}
	return s.AuthRequestByID(ctx, id)
}

func (s *oidcStorage) SaveAuthCode(ctx context.Context, id, code string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.requests[id]; !ok {
		return errNotFound
	}
	s.codes[code] = id
	return nil
}

func (s *oidcStorage) DeleteAuthRequest(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.requests, id)
	for code, rid := range s.codes {
		if rid == id {
			delete(s.codes, code)
		}
	}
	return nil
}

func (s *oidcStorage) CreateAccessToken(ctx context.Context, req op.TokenRequest) (string, time.Time, error) {
	clientID := ""
	if a, ok := req.(*authRequest); ok {
		clientID = a.clientID
	}
	now := time.Now()
	t := &accessToken{
		id: newSecretID(), clientID: clientID, subject: req.GetSubject(),
		audience: slices.Clone(req.GetAudience()), scopes: slices.Clone(req.GetScopes()), expires: now.Add(accessTokenLife),
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune(now)
	if len(s.tokens) >= maxPending {
		return "", time.Time{}, oidc.ErrServerError().WithDescription("too many tokens are in use")
	}
	s.tokens[t.id] = t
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
			delete(s.tokens, id)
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
	delete(s.tokens, tokenOrID)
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

func (s *oidcStorage) AuthorizeClientIDSecret(ctx context.Context, clientID, secret string) error {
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
	if subtle.ConstantTimeCompare([]byte(want), []byte(secret)) != 1 {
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
