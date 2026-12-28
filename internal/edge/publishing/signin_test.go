package publishing

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// people stands in for the panel's directory of users and what they signed
// in with.
type people struct {
	mu       sync.Mutex
	users    map[store.ID]auth.DirectoryUser
	sessions map[string]bool
}

func (p *people) User(ctx context.Context, id store.ID) (auth.DirectoryUser, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	u, ok := p.users[id]
	if !ok {
		return auth.DirectoryUser{}, store.ErrNotFound.New("what", "The user")
	}
	return u, nil
}

func (p *people) Members(ctx context.Context, account store.ID) ([]auth.DirectoryUser, error) {
	return nil, nil
}

func (p *people) SSHKeys(ctx context.Context, user store.ID) ([]auth.SSHKey, error) { return nil, nil }

func (p *people) SignedIn(ctx context.Context, actor *auth.Actor) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sessions[actor.SessionID]
}

func (p *people) signOut(session string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.sessions, session)
}

// browser keeps the cookies of the hosts it visits, as one would for the
// test, which calls the panel's handlers itself.
type browser struct{ cookies map[string]map[string]string }

func (b *browser) keep(host string, resp *http.Response) {
	if b.cookies == nil {
		b.cookies = map[string]map[string]string{}
	}
	if b.cookies[host] == nil {
		b.cookies[host] = map[string]string{}
	}
	for _, c := range resp.Cookies() {
		b.cookies[host][c.Name] = c.Value
	}
}

func (b *browser) send(host string, req *http.Request) {
	for name, value := range b.cookies[host] {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}
}

// signInEnv is a publication with the panel's sign-in in front, and the
// panel's people.
type signInEnv struct {
	*testEnv
	pub    *publication
	people *people
	alice  *auth.Actor
	bob    *auth.Actor
	now    time.Time
	api    http.Handler
	panel  http.Handler
}

func newSignInEnv(t *testing.T, path string) *signInEnv {
	t.Helper()
	p := web("web", capabilities.EdgePanel)
	p.Host, p.Path = "media.example.org", path
	return newSignInEnvFor(t, "server.example.test", p)
}

// newSignInEnvFor is newSignInEnv on a server with the given hostname, for
// the publication given.
func newSignInEnvFor(t *testing.T, hostname string, p capabilities.EdgePublication) *signInEnv {
	t.Helper()
	te := newEnv(t, hostname, nil)
	scope := te.Account(t)
	app := te.newApp(t, scope, appSpec{Publications: []capabilities.EdgePublication{p}})
	e := &signInEnv{testEnv: te, pub: te.publications(t, app)["web"], now: time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)}
	alice := auth.DirectoryUser{ID: store.NewID("user"), Username: "alice", Name: "Alice Liddell", Email: "alice@example.org",
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: scope}}}
	bob := auth.DirectoryUser{ID: store.NewID("user"), Username: "bob", Name: "Bob", Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: te.Account(t)}}}
	e.people = &people{users: map[store.ID]auth.DirectoryUser{alice.ID: alice, bob.ID: bob}, sessions: map[string]bool{"alice-session": true, "bob-session": true}}
	e.alice = &auth.Actor{Type: auth.ActorUser, ID: alice.ID, Name: "alice", Grants: alice.Grants, SessionID: "alice-session"}
	e.bob = &auth.Actor{Type: auth.ActorUser, ID: bob.ID, Name: "bob", Grants: bob.Grants, SessionID: "bob-session"}
	s := te.service
	s.opts.Users, s.opts.SignedIn, s.opts.Sessions = e.people, e.people, NewMemorySessions()
	s.opts.Now = func() time.Time { return e.now }
	// The API signs the request in as the actor a test names.
	e.api = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		switch r.Header.Get("X-Test-Actor") {
		case "alice":
			ctx = auth.WithActor(ctx, e.alice)
		case "bob":
			ctx = auth.WithActor(ctx, e.bob)
		}
		if r.URL.Path == StartPath {
			s.SignIn().ServeHTTP(w, r.WithContext(ctx))
			return
		}
		http.NotFound(w, r)
	})
	e.panel = s.Handler(e.api)
	return e
}

// edgePeer is the edge as the panel's socket sees it, without an address.
const edgePeer = "@"

// overSocket has a request reach the panel over its socket, as the edge's
// do.
func overSocket(req *http.Request) *http.Request {
	req.RemoteAddr = edgePeer
	return req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, &net.UnixAddr{Name: "/run/racksail/panel.sock", Net: "unix"}))
}

// edgeAsks is the check the edge makes for a request of the browser's.
func (e *signInEnv) edgeAsks(b *browser, method, uri string) *http.Response {
	return e.edgeAsksAt(b, e.pub, "media.example.org", method, uri)
}

// edgeAsksAt is the check the edge makes for a request of the browser's to
// a publication, whose route says where, at a host the browser reached it
// at. Browsers keep cookies by host, whatever the port.
func (e *signInEnv) edgeAsksAt(b *browser, pub *publication, at, method, uri string) *http.Response {
	r, err := e.service.route(pub)
	if err != nil {
		panic(err)
	}
	req := overSocket(httptest.NewRequest(http.MethodGet, r.Auth.Check, nil))
	req.Host = at
	req.Header.Set("X-Forwarded-Method", method)
	req.Header.Set("X-Forwarded-Uri", uri)
	req.Header.Set("X-Forwarded-Proto", "https")
	b.send(edge.NormalizeHost(at), req)
	w := httptest.NewRecorder()
	e.panel.ServeHTTP(w, req)
	resp := w.Result()
	b.keep(edge.NormalizeHost(at), resp)
	return resp
}

// visitPanel is the browser on the panel's host.
func (e *signInEnv) visitPanel(b *browser, target, actor string, header http.Header) *http.Response {
	return e.visitPanelAt("panel.example.test", target, actor, header)
}

// visitPanelAt is a browser at one of the panel's hosts.
func (e *signInEnv) visitPanelAt(at, target, actor string, header http.Header) *http.Response {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Host = at
	for k, v := range header {
		req.Header[k] = v
	}
	if actor != "" {
		req.Header.Set("X-Test-Actor", actor)
	}
	w := httptest.NewRecorder()
	e.panel.ServeHTTP(w, req)
	return w.Result()
}

// comeBack is the browser coming back to the publication's host from
// signing in, which the edge passes to the panel.
func (e *signInEnv) comeBack(b *browser, location string) *http.Response {
	return e.comeBackTo(b, e.pub, location)
}

func (e *signInEnv) comeBackTo(b *browser, pub *publication, location string) *http.Response {
	u, _ := url.Parse(location)
	req := overSocket(httptest.NewRequest(http.MethodGet, CallbackPrefix+string(pub.ID)+"?"+u.RawQuery, nil))
	req.Host = u.Host
	req.Header.Set("X-Forwarded-Proto", "https")
	b.send(u.Hostname(), req)
	w := httptest.NewRecorder()
	e.panel.ServeHTTP(w, req)
	resp := w.Result()
	b.keep(u.Hostname(), resp)
	return resp
}

// The way in: the edge's check sends a browser without a sign-in to the
// panel, which, once the person is signed in there, sends it back with a
// one-time code the panel trades for the publication's cookie; from then
// on the check lets its requests through with who the person is, until
// they sign out of the panel.
func TestSigningInToAPublication(t *testing.T) {
	e := newSignInEnv(t, "")
	b := &browser{}
	resp := e.edgeAsks(b, http.MethodGet, "/library?sort=new")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("not signed in = %d", resp.StatusCode)
	}
	start, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || start.Host != "panel.example.test" || start.Path != StartPath {
		t.Fatalf("sent to %s", resp.Header.Get("Location"))
	}
	q := start.Query()
	state := b.cookies["media.example.org"][CookieName]
	if q.Get("publication") != string(e.pub.ID) || q.Get("to") != "https://media.example.org/library?sort=new" || q.Get("state") != state || !strings.HasPrefix(state, statePrefix) {
		t.Errorf("start = %v, state cookie %q", q, state)
	}
	// Another request before signing in keeps the state, so the code it
	// gets goes with this browser whichever request it came from.
	e.edgeAsks(b, http.MethodGet, "/favicon.ico")
	if b.cookies["media.example.org"][CookieName] != state {
		t.Error("the state changed")
	}
	// Only a browser finding its way to a page is sent to sign in.
	if resp := e.edgeAsks(b, http.MethodPost, "/api/items"); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a POST without a sign-in = %d", resp.StatusCode)
	}

	// Not signed in to the panel: a browser from another site comes again
	// from the panel's own page, whose strict cookie it then sends; still
	// not signed in, it goes to the panel's screens, which come back.
	resp = e.visitPanel(b, start.RequestURI(), "", http.Header{"Sec-Fetch-Site": {"cross-site"}})
	page := readBody(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(page, `http-equiv="refresh"`) || !strings.Contains(page, "again=1") {
		t.Fatalf("from another site = %d %s", resp.StatusCode, page)
	}
	resp = e.visitPanel(b, start.RequestURI()+"&again=1", "", http.Header{"Sec-Fetch-Site": {"same-origin"}})
	if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || loc != "/#continue="+url.QueryEscape(start.RequestURI()) {
		t.Fatalf("not signed in = %d %s", resp.StatusCode, loc)
	}
	// Someone who may not use the app isn't let in.
	if resp := e.visitPanel(b, start.RequestURI(), "bob", nil); resp.StatusCode != http.StatusForbidden {
		t.Errorf("bob = %d", resp.StatusCode)
	}

	resp = e.visitPanel(b, start.RequestURI(), "alice", nil)
	back := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(back, "https://media.example.org"+SignInPath+"?code=") {
		t.Fatalf("signed in = %d %s", resp.StatusCode, back)
	}
	resp = e.comeBack(b, back)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/library?sort=new" {
		t.Fatalf("coming back = %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		cookie = c
	}
	if cookie == nil || !strings.HasPrefix(cookie.Value, tokenPrefix) || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/" {
		t.Fatalf("the publication's cookie = %+v", cookie)
	}
	// A code is good once.
	if resp := e.comeBack(&browser{cookies: map[string]map[string]string{"media.example.org": {CookieName: state}}}, back); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a code used again = %d", resp.StatusCode)
	}

	resp = e.edgeAsks(b, http.MethodGet, "/library")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Remote-User") != "alice" || resp.Header.Get("Remote-Email") != "alice@example.org" ||
		resp.Header.Get("Remote-Name") != "Alice Liddell" || resp.Header.Get("Remote-Groups") != "owner" {
		t.Fatalf("signed in = %d %v", resp.StatusCode, resp.Header)
	}
	if resp := e.edgeAsks(b, http.MethodPost, "/api/items"); resp.StatusCode != http.StatusOK {
		t.Errorf("a POST once signed in = %d", resp.StatusCode)
	}

	// Signing out of the panel ends it, once what the check found is old.
	e.people.signOut("alice-session")
	if resp := e.edgeAsks(b, http.MethodGet, "/library"); resp.StatusCode != http.StatusOK {
		t.Errorf("right after signing out, what the check found holds: %d", resp.StatusCode)
	}
	e.now = e.now.Add(verdictLife)
	if resp := e.edgeAsks(b, http.MethodGet, "/library"); resp.StatusCode != http.StatusFound {
		t.Errorf("after signing out = %d", resp.StatusCode)
	}
}

// A code is the browser's that went to sign in, for the publication's host
// it went from, and leads back to a page of the publication only.
func TestSignInCodesStayWithTheirBrowser(t *testing.T) {
	e := newSignInEnv(t, "/console")
	victim, attacker := &browser{}, &browser{}
	resp := e.edgeAsks(attacker, http.MethodGet, "/console/")
	start, _ := url.Parse(resp.Header.Get("Location"))
	back := e.visitPanel(attacker, start.RequestURI(), "alice", nil).Header.Get("Location")
	if !strings.HasPrefix(back, "https://media.example.org/console"+SignInPath) {
		t.Fatalf("back to %s", back)
	}
	// The victim's browser has a state of its own, or none.
	e.edgeAsks(victim, http.MethodGet, "/console/")
	if resp := e.comeBack(victim, back); resp.StatusCode != http.StatusBadRequest || len(resp.Cookies()) != 0 {
		t.Errorf("someone else's code = %d %v", resp.StatusCode, resp.Cookies())
	}
	// Another host, even with the browser's state, isn't the code's.
	back = e.visitPanel(attacker, start.RequestURI(), "alice", nil).Header.Get("Location")
	if resp := e.comeBack(attacker, strings.Replace(back, "media.example.org", "evil.example.org", 1)); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a code at another host = %d", resp.StatusCode)
	}
	// Somewhere other than a page of the publication isn't where a sign-in
	// leads.
	for _, to := range []string{
		"https://evil.example.org/console/", "http://media.example.org/console/", "https://media.example.org/admin",
		"https://media.example.org//evil.example.org/console", "https://user@media.example.org/console", "javascript:alert(1)",
	} {
		q := start.Query()
		q.Set("to", to)
		if resp := e.visitPanel(attacker, StartPath+"?"+q.Encode(), "alice", nil); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("to %s = %d %s", to, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	// A cookie of the path is the path's.
	resp = e.comeBack(attacker, e.visitPanel(attacker, start.RequestURI(), "alice", nil).Header.Get("Location"))
	if c := resp.Cookies(); resp.StatusCode != http.StatusSeeOther || len(c) != 1 || c[0].Path != "/console" || resp.Header.Get("Location") != "/console/" {
		t.Errorf("coming back below a path = %d %v %s", resp.StatusCode, c, resp.Header.Get("Location"))
	}
}

// The check answers only for publications with the panel's sign-in in
// front, and a sign-in only for its own publication.
func TestChecksStayWithTheirPublication(t *testing.T) {
	e := newSignInEnv(t, "")
	b := &browser{}
	start, _ := url.Parse(e.edgeAsks(b, http.MethodGet, "/").Header.Get("Location"))
	e.comeBack(b, e.visitPanel(b, start.RequestURI(), "alice", nil).Header.Get("Location"))
	token := b.cookies["media.example.org"][CookieName]
	// The same cookie at another publication, such as one below a path of
	// the same host, is no sign-in there, and stays one here.
	other := *e.pub
	other.ID = store.NewID("pub")
	if v, err := e.service.verify(context.Background(), token, &other); err != nil || v != nil {
		t.Errorf("another publication's sign-in = %+v, %v", v, err)
	}
	if v, err := e.service.verify(context.Background(), token, e.pub); err != nil || v == nil || !v.allowed {
		t.Errorf("the sign-in at its own publication = %+v, %v", v, err)
	}
	// One that expired is forgotten.
	e.now = e.now.Add(sessionLife)
	if v, err := e.service.verify(context.Background(), token, e.pub); err != nil || v != nil {
		t.Errorf("an expired sign-in = %+v, %v", v, err)
	}
	if _, err := e.service.opts.Sessions.Get(context.Background(), hashOf(token)); !store.ErrNotFound.Is(err) {
		t.Errorf("the expired session = %v", err)
	}
	req := overSocket(httptest.NewRequest(http.MethodGet, CheckPrefix+"pub_01h455vb4pex5vsknk084sn02q", nil))
	w := httptest.NewRecorder()
	e.panel.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("a publication that isn't = %d", w.Code)
	}
	// Only the edge asks: over the socket, or, when the panel has none and
	// the edge reaches it on its port, from this machine; anyone else
	// reaching the panel's port, loopback peers such as sandboxed sites
	// included while it has its socket, is answered as if nothing were
	// there.
	checkFrom := func(peer string) int {
		req := httptest.NewRequest(http.MethodGet, CheckPrefix+string(e.pub.ID), nil)
		req.Host, req.RemoteAddr = "media.example.org", peer
		req.Header.Set("X-Forwarded-Method", http.MethodGet)
		req.Header.Set("X-Forwarded-Uri", "/")
		w := httptest.NewRecorder()
		e.panel.ServeHTTP(w, req)
		return w.Code
	}
	peers := []string{"127.0.0.1:41234", "[::1]:41234", "203.0.113.9:41234", "[2001:db8::9]:41234"}
	for _, peer := range peers {
		if got := checkFrom(peer); got != http.StatusNotFound {
			t.Errorf("the check from %s while the panel has its socket = %d", peer, got)
		}
	}
	e.service.UsePanel(edge.Upstream{Network: "tcp", Address: "127.0.0.1:8443", TLS: true}, "https://panel.example.test")
	for peer, want := range map[string]int{peers[0]: http.StatusFound, peers[1]: http.StatusFound, peers[2]: http.StatusNotFound, peers[3]: http.StatusNotFound} {
		if got := checkFrom(peer); got != want {
			t.Errorf("the check from %s without the panel's socket = %d, want %d", peer, got, want)
		}
	}
	req = httptest.NewRequest(http.MethodGet, CallbackPrefix+string(e.pub.ID)+"?code="+strings.Repeat("a", 43), nil)
	req.RemoteAddr = "203.0.113.9:41234"
	w = httptest.NewRecorder()
	e.panel.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("coming back from elsewhere = %d", w.Code)
	}
	// Everything else goes to the API.
	w = httptest.NewRecorder()
	e.panel.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
	if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "Not published") {
		t.Errorf("the API's own = %d %s", w.Code, w.Body)
	}
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Each person has a few one-time codes under way at most, their newest, so
// one person's many sign-ins don't keep everyone else from signing in;
// the server's share still bounds them all.
func TestCodesPerPerson(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	c := newCodes()
	alice, bob := store.NewID("user"), store.NewID("user")
	grantOf := func(who store.ID) grant {
		return grant{publication: "pub_01h455vb4pex5vsknk084sn02q", actor: SessionActor{Type: auth.ActorUser, ID: who}, expires: now.Add(codeLife)}
	}
	var hashes []string
	for i := range 1000 {
		h := hashOf(newSecret(""))
		if !c.put(h, grantOf(alice), now) {
			t.Fatalf("code %d of one person was refused", i)
		}
		hashes = append(hashes, h)
	}
	if len(c.by) != maxCodesEach || len(c.of[alice]) != maxCodesEach {
		t.Fatalf("one person keeps %d codes under way, %d listed", len(c.by), len(c.of[alice]))
	}
	if _, ok := c.take(hashes[0], now); ok {
		t.Error("a person's oldest code still works once they have many newer ones")
	}
	if _, ok := c.take(hashes[len(hashes)-1], now); !ok {
		t.Error("a person's newest code doesn't work")
	}
	if !c.put(hashOf(newSecret("")), grantOf(bob), now) {
		t.Error("someone else can't sign in while one person signs in a lot")
	}
	// Someone impersonating others counts as themselves.
	admin := store.NewID("user")
	for range maxCodesEach + 4 {
		g := grantOf(store.NewID("user"))
		g.actor.Impersonator = admin
		c.put(hashOf(newSecret("")), g, now)
	}
	if len(c.of[admin]) != maxCodesEach {
		t.Errorf("codes under way by someone impersonating others = %d", len(c.of[admin]))
	}

	// The server's share is bounded, until the codes expire.
	full := newCodes()
	for i := range maxCodes {
		if !full.put(hashOf(newSecret("")), grantOf(store.NewID("user")), now) {
			t.Fatalf("code %d of the server's share was refused", i)
		}
	}
	if full.put(hashOf(newSecret("")), grantOf(bob), now) {
		t.Error("a code past the server's share was kept")
	}
	if len(full.of[bob]) != 0 {
		t.Error("a refused code is listed as under way")
	}
	if !full.put(hashOf(newSecret("")), grantOf(bob), now.Add(codeLife)) {
		t.Error("expired codes kept a new one out")
	}
	if len(full.by) != 1 || len(full.of) != 1 {
		t.Errorf("after the codes expired, %d codes of %d people are kept", len(full.by), len(full.of))
	}
}
