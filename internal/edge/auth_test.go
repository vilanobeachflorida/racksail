package edge

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// authPanel stands in for the panel's side of forward authentication: the
// check and where the browser comes back from signing in.
type authPanel struct {
	mu      sync.Mutex
	checks  []*http.Request
	signIns []*http.Request
}

func (p *authPanel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case strings.HasPrefix(r.URL.Path, "/check/"):
		p.checks = append(p.checks, r.Clone(context.Background()))
		cookie, _ := r.Cookie("racksail_edge")
		switch {
		case cookie != nil && cookie.Value == "alice":
			w.Header().Set("Remote-User", "alice")
			w.Header().Set("Remote-Groups", "owner,admin")
			w.WriteHeader(http.StatusOK)
		case cookie != nil && cookie.Value == "quiet":
			w.WriteHeader(http.StatusNoContent)
		case cookie != nil && cookie.Value == "bob":
			http.Error(w, "bob may not use this", http.StatusForbidden)
		default:
			http.SetCookie(w, &http.Cookie{Name: "racksail_edge", Value: "state", Path: "/"})
			http.Redirect(w, r, "https://panel.test/api/v1/edge/sign-in?state=state", http.StatusFound)
		}
	case strings.HasPrefix(r.URL.Path, "/signin/"):
		p.signIns = append(p.signIns, r.Clone(context.Background()))
		http.SetCookie(w, &http.Cookie{Name: "racksail_edge", Value: "alice", Path: "/"})
		http.Redirect(w, r, "/after", http.StatusSeeOther)
	default:
		http.NotFound(w, r)
	}
}

func (p *authPanel) asked() (checks, signIns []*http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.checks), slices.Clone(p.signIns)
}

// A route with forward authentication asks the panel about every request
// first: the panel's answer is the client's unless it is 2xx, which lets the
// request through with the headers about the person the panel sent and
// only those, and without the sign-in's cookie. Coming back from signing in
// goes to the panel unasked.
func TestForwardAuthentication(t *testing.T) {
	ctx := context.Background()
	panel := &authPanel{}
	panelSrv := httptest.NewServer(panel)
	defer panelSrv.Close()
	type seen struct {
		method, path, user, groups, cookie, body string
		// spelled are what came in the headers' spellings with underscores.
		spelled string
	}
	var mu sync.Mutex
	var upstream []seen
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		upstream = append(upstream, seen{r.Method, r.URL.Path, r.Header.Get("Remote-User"), r.Header.Get("Remote-Groups"), r.Header.Get("Cookie"), string(body),
			r.Header.Get("Remote_User") + r.Header.Get("Remote_Groups")})
		mu.Unlock()
		io.WriteString(w, "the app")
	}))
	defer app.Close()
	last := func() seen {
		mu.Lock()
		defer mu.Unlock()
		if len(upstream) == 0 {
			return seen{}
		}
		return upstream[len(upstream)-1]
	}

	te := startEdge(t, Options{Dev: true})
	auth := &Auth{
		Panel: Upstream{Network: "tcp", Address: strings.TrimPrefix(panelSrv.URL, "http://")},
		Check: "/check/pub?kind=web", SignIn: "/.racksail/sign-in", SignInTo: "/signin/pub",
		Headers: []string{"Remote-User", "remote-groups"}, Cookie: "racksail_edge",
	}
	owner := store.NewID("app")
	proxy := Handler{Type: HandleProxy, Upstreams: []Upstream{{Network: "tcp", Address: strings.TrimPrefix(app.URL, "http://")}}}
	if err := te.admin.SetRoutes(ctx, owner, []Route{
		{ID: "web", Hosts: []string{"app.test"}, Handler: proxy, Auth: auth, Headers: []Header{{Name: "X-Frame-Options", Value: "DENY"}}},
		{ID: "console", Hosts: []string{"vm.test"}, Path: "/console", Handler: proxy, Auth: auth},
		{ID: "rules", Hosts: []string{"rules.test"}, Handler: proxy, Auth: auth, Rules: &Rules{
			Answers: []FixedAnswer{{Path: "/robots.txt", Body: "User-agent: *"}},
			Cache:   &CacheRule{TTL: time.Minute},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	c := te.client(t)
	do := func(method, url, cookie, body string, header http.Header) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(method, url, strings.NewReader(body))
		for k, v := range header {
			req.Header[k] = v
		}
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, url, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}

	// Someone not signed in gets the panel's answer, its cookie included,
	// and the app never hears of them.
	resp, _ := do("GET", "https://app.test/page?q=1", "", "", nil)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "https://panel.test/api/v1/edge/sign-in?state=state" ||
		!strings.Contains(resp.Header.Get("Set-Cookie"), "racksail_edge=state") {
		t.Fatalf("not signed in = %d %v", resp.StatusCode, resp.Header)
	}
	if resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("the route's headers go with the panel's answer too: %v", resp.Header)
	}
	if got := last(); got.path != "" {
		t.Fatalf("the app was asked: %+v", got)
	}
	checks, _ := panel.asked()
	if len(checks) != 1 {
		t.Fatalf("checks = %d", len(checks))
	}
	ask := checks[0]
	if ask.Method != "GET" || ask.URL.Path != "/check/pub" || ask.URL.RawQuery != "kind=web" || ask.Host != "app.test" ||
		ask.Header.Get("X-Forwarded-Method") != "GET" || ask.Header.Get("X-Forwarded-Uri") != "/page?q=1" || ask.Header.Get("X-Forwarded-Proto") != "https" {
		t.Errorf("the check = %s %s %s %v", ask.Method, ask.URL, ask.Host, ask.Header)
	}

	// Signed in, the request goes on with who the panel says the person
	// is, whatever the client claimed, and without the sign-in's cookie.
	// Underscores for the dashes are the same header to CGI, FastCGI and
	// WSGI servers, so those go too.
	forged := http.Header{"Remote-User": {"mallory"}, "Remote-Groups": {"admin"}, "Remote_User": {"mallory"}, "REMOTE_GROUPS": {"admin"}}
	resp, body := do("GET", "https://app.test/page", "theme=dark; racksail_edge=alice; lang=en", "", forged)
	if resp.StatusCode != http.StatusOK || body != "the app" || resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("signed in = %d %q %v", resp.StatusCode, body, resp.Header)
	}
	if got := last(); got.user != "alice" || got.groups != "owner,admin" || got.spelled != "" || strings.Contains(got.cookie, "racksail_edge") ||
		!strings.Contains(got.cookie, "theme=dark") || !strings.Contains(got.cookie, "lang=en") {
		t.Errorf("the app saw %+v", got)
	}
	checks, _ = panel.asked()
	if h := checks[len(checks)-1].Header; h.Get("Remote-User") != "" || h.Get("Remote-Groups") != "" {
		t.Errorf("the panel was told what the client claimed: %v", h)
	}
	// A request with a body keeps it and its method for the app; the panel
	// is asked with a GET that says what the request was.
	resp, _ = do("POST", "https://app.test/form", "racksail_edge=alice", "name=value", nil)
	if got := last(); resp.StatusCode != http.StatusOK || got.method != "POST" || got.body != "name=value" {
		t.Errorf("a POST = %d, the app saw %+v", resp.StatusCode, got)
	}
	checks, _ = panel.asked()
	if ask := checks[len(checks)-1]; ask.Method != "GET" || ask.Header.Get("X-Forwarded-Method") != "POST" || ask.ContentLength > 0 {
		t.Errorf("the check of a POST = %s %v", ask.Method, ask.Header)
	}
	// A 2xx without the headers lets the request through without the
	// client's.
	do("GET", "https://app.test/quiet", "racksail_edge=quiet", "", forged)
	if got := last(); got.path != "/quiet" || got.user != "" || got.groups != "" || got.spelled != "" {
		t.Errorf("the app saw %+v", got)
	}
	// Someone the panel refuses gets its refusal.
	if resp, body := do("GET", "https://app.test/secret", "racksail_edge=bob", "", nil); resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "bob may not") {
		t.Errorf("refused = %d %q", resp.StatusCode, body)
	}
	if got := last(); got.path == "/secret" {
		t.Error("the app was asked for a refused request")
	}

	// Coming back from signing in goes to the panel, with the query, under
	// the host it came to and without a check.
	before, _ := panel.asked()
	resp, _ = do("GET", "https://app.test/.racksail/sign-in?code=c0de", "racksail_edge=state", "", nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/after" || !strings.Contains(resp.Header.Get("Set-Cookie"), "racksail_edge=alice") {
		t.Errorf("signing in = %d %v", resp.StatusCode, resp.Header)
	}
	checks, signIns := panel.asked()
	if len(checks) != len(before) || len(signIns) != 1 || signIns[0].URL.Path != "/signin/pub" || signIns[0].URL.RawQuery != "code=c0de" || signIns[0].Host != "app.test" {
		t.Errorf("checks %d → %d, sign-ins %+v", len(before), len(checks), signIns)
	}
	// A route below a path takes the browser back below it.
	if resp, _ := do("GET", "https://vm.test/console/.racksail/sign-in?code=c0de", "", "", nil); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("signing in below a path = %d", resp.StatusCode)
	}
	if resp, _ := do("GET", "https://vm.test/console/.racksail/sign-in/more", "", "", nil); resp.StatusCode != http.StatusFound {
		t.Errorf("only the sign-in path itself goes to the panel unasked: %d", resp.StatusCode)
	}
	if _, signIns := panel.asked(); len(signIns) != 2 {
		t.Errorf("sign-ins = %d", len(signIns))
	}

	// The route's rules answer only for whom the panel lets in, so neither
	// a fixed answer nor a cached page goes to anyone else.
	if resp, body := do("GET", "https://rules.test/robots.txt", "", "", nil); resp.StatusCode != http.StatusFound || strings.Contains(body, "User-agent") {
		t.Errorf("a rule answered before the panel was asked: %d %q", resp.StatusCode, body)
	}
	if resp, body := do("GET", "https://rules.test/robots.txt", "racksail_edge=alice", "", nil); resp.StatusCode != http.StatusOK || body != "User-agent: *" {
		t.Errorf("a rule's answer once let in = %d %q", resp.StatusCode, body)
	}
	if resp, body := do("GET", "https://rules.test/cached", "racksail_edge=alice", "", nil); resp.StatusCode != http.StatusOK || body != "the app" {
		t.Fatalf("a page to cache = %d %q", resp.StatusCode, body)
	}
	if resp, body := do("GET", "https://rules.test/cached", "racksail_edge=bob", "", nil); resp.StatusCode != http.StatusForbidden || body == "the app" {
		t.Errorf("a cached page went to someone the panel refuses: %d %q", resp.StatusCode, body)
	}
}

// A panel without a socket is asked over HTTPS on its own port, and told
// the address the browser asked for there too: where people sign in and come
// back to hangs on it.
func TestForwardAuthenticationOverHTTPS(t *testing.T) {
	ctx := context.Background()
	panel := &authPanel{}
	panelSrv := httptest.NewTLSServer(panel)
	defer panelSrv.Close()
	te := startEdge(t, Options{Dev: true})
	if err := te.admin.SetRoutes(ctx, store.NewID("app"), []Route{{
		ID: "web", Hosts: []string{"app.test"}, Handler: Handler{Type: HandleRespond, Body: "the app"},
		Auth: &Auth{
			Panel: Upstream{Network: "tcp", Address: strings.TrimPrefix(panelSrv.URL, "https://"), TLS: true},
			Check: "/check/pub", SignIn: "/.racksail/sign-in", SignInTo: "/signin/pub", Headers: []string{"Remote-User"}, Cookie: "racksail_edge",
		},
	}}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	c := te.client(t)
	if resp, _ := get(t, c, "https://app.test/page"); resp.StatusCode != http.StatusFound {
		t.Errorf("not signed in = %d", resp.StatusCode)
	}
	if resp, _ := get(t, c, "https://app.test/.racksail/sign-in?code=c0de"); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("signing in = %d", resp.StatusCode)
	}
	checks, signIns := panel.asked()
	if len(checks) != 1 || checks[0].Host != "app.test" || len(signIns) != 1 || signIns[0].Host != "app.test" {
		t.Errorf("the panel was asked %+v, and to sign in %+v", checks, signIns)
	}
}

func TestAuthValidation(t *testing.T) {
	good := Auth{
		Panel: Upstream{Network: "unix", Address: "/run/racksail/panel.sock"},
		Check: "/_racksail/edge/check/pub_01h455vb4pex5vsknk084sn02q", SignIn: "/.racksail/sign-in", SignInTo: "/_racksail/edge/sign-in/pub_01h455vb4pex5vsknk084sn02q",
		Headers: []string{"Remote-User"}, Cookie: "racksail_edge",
	}
	route := func(a Auth) Route {
		return Route{ID: "web", Owner: store.NewID("app"), Hosts: []string{"app.test"}, Handler: Handler{Type: HandleRespond}, Auth: &a}
	}
	if err := route(good).Validate(); err != nil {
		t.Fatal(err)
	}
	tcp := good
	tcp.Panel = Upstream{Network: "tcp", Address: "127.0.0.1:8443", TLS: true}
	if err := route(tcp).Validate(); err != nil {
		t.Errorf("the panel's own port: %v", err)
	}
	bad := map[string]func(a *Auth){
		"a panel elsewhere":      func(a *Auth) { a.Panel = Upstream{Network: "tcp", Address: "203.0.113.5:8443"} },
		"a relative socket":      func(a *Auth) { a.Panel = Upstream{Network: "unix", Address: "panel.sock"} },
		"a weighted panel":       func(a *Auth) { a.Panel.Weight = 2 },
		"a check with a host":    func(a *Auth) { a.Check = "https://evil.test/check" },
		"a check with braces":    func(a *Auth) { a.Check = "/check/{env.SECRET}" },
		"a check going up":       func(a *Auth) { a.Check = "/check/../admin" },
		"a check with a newline": func(a *Auth) { a.Check = "/check\r\nX: y" },
		"signing in at the root": func(a *Auth) { a.SignIn = "/" },
		"no sign-in path":        func(a *Auth) { a.SignIn = "" },
		"a sign-in with braces":  func(a *Auth) { a.SignInTo = "/{http.request.uri}" },
		"a bad header":           func(a *Auth) { a.Headers = []string{"Remote User"} },
		"a bad cookie":           func(a *Auth) { a.Cookie = "racksail edge" },
		"too many headers":       func(a *Auth) { a.Headers = slices.Repeat([]string{"Remote-User"}, maxAuthHeaders+1) },
	}
	for name, change := range bad {
		a := good
		a.Headers = slices.Clone(good.Headers)
		change(&a)
		if err := route(a).Validate(); err == nil {
			t.Errorf("%s passed", name)
		}
	}
}

// A bundle route has one certificate for all its hosts, which the edge
// serves the route with and gives out, key and all, for the services that
// answer on those names; changing the hosts gets a new one.
func TestBundleCertificates(t *testing.T) {
	ctx := context.Background()
	te := startEdge(t, Options{Dev: true})
	owner := store.NewID("svccert")
	bundle := func(hosts ...string) []Route {
		return []Route{{ID: "certificate", Hosts: hosts, TLS: TLS{Mode: TLSBundle}, Handler: Handler{Type: HandleRespond, Code: http.StatusNotFound}}}
	}
	if err := te.admin.SetRoutes(ctx, owner, bundle("mail.example.test", "imap.example.test")); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	wait := func(names ...string) *x509.Certificate {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			out, err := te.admin.RouteCertificate(ctx, owner, "certificate")
			if err == nil {
				pair, err := tls.X509KeyPair([]byte(out.Certificate), []byte(out.Key))
				if err != nil {
					t.Fatalf("the exported key doesn't go with the certificate: %v", err)
				}
				if slices.Equal(sortedNames(pair.Leaf), names) {
					return pair.Leaf
				}
			} else if !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			if time.Now().After(deadline) {
				t.Fatalf("no certificate for %v: %v (%+v)", names, err, te.Certificates(ctx))
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	leaf := wait("imap.example.test", "mail.example.test")
	_, httpsAddr := te.Addrs()
	for _, name := range []string{"mail.example.test", "imap.example.test"} {
		conn, err := tls.Dial("tcp", httpsAddr, &tls.Config{ServerName: name, RootCAs: te.localRoots(t)})
		if err != nil {
			t.Fatalf("handshake for %s: %v", name, err)
		}
		if served := conn.ConnectionState().PeerCertificates[0]; !served.Equal(leaf) {
			t.Errorf("%s is served %v, not the bundle", name, served.DNSNames)
		}
		conn.Close()
	}
	listed := slices.IndexFunc(te.Certificates(ctx), func(c Certificate) bool { return c.Bundle == string(owner)+"/certificate" })
	if listed < 0 {
		t.Fatalf("certificates = %+v", te.Certificates(ctx))
	}
	if c := te.Certificates(ctx)[listed]; c.Status != CertValid || c.Source != "local" || len(c.Names) != 2 || !c.NotAfter.Equal(leaf.NotAfter) || !slices.Equal(c.Owners, []store.ID{owner}) {
		t.Errorf("the bundle is listed as %+v", c)
	}

	// New hosts, a new certificate; a route that goes takes its own.
	if err := te.admin.SetRoutes(ctx, owner, bundle("mail.example.test", "smtp.example.test", "imap.example.test")); err != nil {
		t.Fatal(err)
	}
	wait("imap.example.test", "mail.example.test", "smtp.example.test")
	if err := te.admin.DeleteRoutes(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := te.admin.RouteCertificate(ctx, owner, "certificate"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the certificate of a route that went = %v", err)
	}
	for _, hosts := range [][]string{{"*.example.test"}, {"127.0.0.1"}, {CatchAll}} {
		r := Route{ID: "certificate", Owner: owner, Hosts: hosts, TLS: TLS{Mode: TLSBundle}, Handler: Handler{Type: HandleRespond}}
		if err := r.Validate(); err == nil {
			t.Errorf("a bundle for %v passed", hosts)
		}
	}
}

func sortedNames(leaf *x509.Certificate) []string {
	names := slices.Clone(leaf.DNSNames)
	slices.Sort(names)
	return names
}

// The headers that say who someone is are removed in every spelling an
// upstream reads as the same.
func TestIdentityHeaderSpellings(t *testing.T) {
	got := spellings([]string{"Remote-User", "remote-groups", "X-Remote-Real-Name"})
	for _, want := range []string{"Remote-User", "Remote_user", "Remote-Groups", "Remote_groups", "X-Remote-Real-Name", "X_remote_real_name", "X-Remote_real-Name"} {
		if !slices.Contains(got, want) {
			t.Errorf("spellings has no %s: %v", want, got)
		}
	}
	if len(got) != 2+2+8 {
		t.Errorf("spellings = %v", got)
	}
	long := spellings([]string{"A-B-C-D-E-F-G"})
	if !slices.Equal(long, []string{"A-B-C-D-E-F-G", "A_b_c_d_e_f_g"}) {
		t.Errorf("a long name's spellings = %v", long)
	}
}

// The route that serves the panel under its hostname never passes on the
// paths that answer the edge alone, however they are spelled, so only the
// edge's own checks reach them over the panel's socket.
func TestPanelRouteHidesTheEdgesPaths(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var reached []string
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reached = append(reached, r.URL.Path)
		mu.Unlock()
		io.WriteString(w, "the panel")
	}))
	defer panel.Close()
	te := startEdge(t, Options{Dev: true})
	route, err := PanelRoute("panel.test", strings.TrimPrefix(panel.URL, "http://"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := te.admin.SetRoutes(ctx, PanelOwner, []Route{route}); err != nil {
		t.Fatal(err)
	}
	// The panel's route is passive, so a site has the edge serve it.
	if err := te.admin.SetRoutes(ctx, store.NewID("site"), []Route{{ID: "main", Hosts: []string{"site.test"}, Handler: Handler{Type: HandleRespond, Body: "a site"}}}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	c := te.client(t)
	get := func(url string) (int, string) {
		t.Helper()
		resp, err := c.Get(url)
		if err != nil {
			t.Fatalf("GET %s: %v", url, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	for _, path := range []string{"/_racksail/edge/check/pub_1", "/_RACKSAIL/Edge/sign-in/pub_1?code=x", "//_racksail/edge/check/pub_1", "/_racksail%2Fedge/check/pub_1"} {
		if status, body := get("https://panel.test" + path); status != http.StatusNotFound || body == "the panel" {
			t.Errorf("%s through the panel's route = %d %q", path, status, body)
		}
	}
	if status, body := get("https://panel.test/api/v1/health"); status != http.StatusOK || body != "the panel" {
		t.Errorf("the panel's API through its route = %d %q", status, body)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(reached, []string{"/api/v1/health"}) {
		t.Errorf("the panel was reached at %v", reached)
	}
}
