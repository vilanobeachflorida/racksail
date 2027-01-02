package edge

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

func TestTableMatchesRoutesAtPortsByThePortAlone(t *testing.T) {
	ctx := context.Background()
	table := NewTable()
	one, two, site := store.NewID("app"), store.NewID("app"), store.NewID("site")
	respond := Handler{Type: HandleRespond}
	if err := table.SetRoutes(ctx, one, []Route{{ID: "web", Port: 62000, Handler: respond}, {ID: "public", Port: 62000, Path: "/api", Handler: respond}}); err != nil {
		t.Fatal(err)
	}
	if err := table.SetRoutes(ctx, two, []Route{{ID: "other", Port: 62001, Path: "/only", Handler: respond}}); err != nil {
		t.Fatal(err)
	}
	if err := table.SetRoutes(ctx, site, []Route{{ID: "site", Hosts: []string{"example.com"}, Handler: respond}}); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		port       int
		path, want string
	}{
		{62000, "/", "web"},
		{62000, "/api/users", "public"},
		{62000, "/apiary", "web"},
		{62001, "/only/this", "other"},
		{62001, "/", ""},
		{62002, "/", ""},
		{0, "/", ""},
	} {
		if r, _ := table.MatchPort(tt.port, tt.path); r.ID != tt.want {
			t.Errorf("MatchPort(%d, %s) = %q, want %q", tt.port, tt.path, r.ID, tt.want)
		}
	}
	if got := table.ports(); len(got) != 2 || !got[62000] || !got[62001] {
		t.Errorf("ports = %v", got)
	}
	// No name leads to them, whatever port the request's host has.
	for _, host := range []string{"192.0.2.10:62000", "racksail:62000", ""} {
		if r, ok := table.Match(host, "/"); ok {
			t.Errorf("Match(%q) found %s, which only its port leads to", host, r.ID)
		}
		if r, ok := table.MatchHost(host); ok {
			t.Errorf("MatchHost(%q) found %s", host, r.ID)
		}
	}
	routes, _ := table.Routes(ctx)
	if got := keptSubjects(routes); !slices.Equal(got, []string{"example.com"}) {
		t.Errorf("certificates are obtained for %v", got)
	}
}

func TestPortRouteValidation(t *testing.T) {
	owner := store.NewID("app")
	ok := Route{ID: "web", Owner: owner, Port: 62000, Handler: Handler{Type: HandleRespond}}
	if err := ok.Validate(); err != nil {
		t.Errorf("Validate(%+v): %v", ok, err)
	}
	for name, change := range map[string]func(*Route){
		"a port of the system's":   func(r *Route) { r.Port = 443 },
		"no port there is":         func(r *Route) { r.Port = 65536 },
		"hosts too":                func(r *Route) { r.Hosts = []string{"a.test"} },
		"without TLS":              func(r *Route) { r.TLS.Mode = TLSOff },
		"a certificate of its own": func(r *Route) { r.TLS = TLS{Mode: TLSCertificate, Certificate: "a"} },
		"a certificate for others": func(r *Route) { r.TLS = TLS{Mode: TLSBundle} },
		"asking for a certificate": func(r *Route) { r.TLS = TLS{Mode: TLSOnDemand, Ask: true} },
		"passive":                  func(r *Route) { r.Passive = true },
		"another site's under it": func(r *Route) {
			r.Handler = Handler{Type: HandlePreview, Preview: &Preview{Names: map[string]string{"a.test": "b.test"}}}
		},
		"what any route can't have": func(r *Route) { r.Path = "/a/../b" },
	} {
		r := ok
		change(&r)
		if err := r.Validate(); err == nil {
			t.Errorf("%s: Validate(%+v) should fail", name, r)
		}
	}
}

// panelTLSFor makes a certificate for hosts, as the panel's own is, and
// what trusts it.
func panelTLSFor(t *testing.T, hosts ...string) (PanelTLS, *x509.CertPool) {
	t.Helper()
	dir := t.TempDir()
	selfSigned(t, dir, "panel", hosts...)
	pair, err := FileCerts{Dir: dir}.Certificate("panel")
	if err != nil {
		t.Fatal(err)
	}
	own, err := NewPanelTLS(*pair, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(own.Certificate))
	return own, pool
}

// freePort is a port nothing listens on now.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// waitPorts waits until the edge listens on the ports and no others.
func (te *testEdge) waitPorts(t *testing.T, want ...int) {
	t.Helper()
	slices.Sort(want)
	deadline := time.Now().Add(15 * time.Second)
	for !slices.Equal(te.Health().Ports, want) {
		if time.Now().After(deadline) {
			t.Fatalf("the edge never came to listen on %v (%+v)", want, te.Health())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitNames waits until the edge serves names on its own ports, or doesn't.
func (te *testEdge) waitNames(t *testing.T, want bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); te.servesNames() != want; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the edge serves names: %v (%+v)", !want, te.Health())
		}
	}
}

// portClient visits the server by a name that isn't in any DNS, over the
// protocols browsers speak, trusting only what the panel serves.
func portClient(t *testing.T, roots *x509.CertPool) *http.Client {
	t.Helper()
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			_, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			var d net.Dialer
			return d.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
		},
		TLSClientConfig: &tls.Config{RootCAs: roots}, ForceAttemptHTTP2: true,
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{
		Transport: tr, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func at(port int, path string) string {
	return "https://racksail.test:" + strconv.Itoa(port) + path
}

// dialed is a connection from a client to an address of the server.
type dialed struct {
	net.Conn
	from, to string
}

func (c dialed) RemoteAddr() net.Addr {
	return net.TCPAddrFromAddrPort(netip.MustParseAddrPort(c.from))
}
func (c dialed) LocalAddr() net.Addr { return net.TCPAddrFromAddrPort(netip.MustParseAddrPort(c.to)) }

// The panel's own certificate names all of the server's addresses, which
// people on the internet don't get to see at the ports of apps either.
func TestStrangersAtPorts(t *testing.T) {
	ca := ownAuthority(t)
	strangers := []*tls.Certificate{ca.ForStranger("harbour.lan"), ca.ForStranger("10.8.0.1"), ca.ForStranger("")}
	told, err := NewPanelTLS(*ca.Certificate(), ca.Authority(), nil, map[netip.Addr]string{netip.MustParseAddr("192.168.1.20"): "10.8.0.1"}, strangers...)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	stranger := func(a netip.Addr) bool { return a == netip.MustParseAddr("198.51.100.7") }
	e, err := New(Options{HTTP: "127.0.0.1:0", HTTPS: "127.0.0.1:0", StateDir: dir, Stranger: stranger, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.SetPanelTLS(t.Context(), told); err != nil {
		t.Fatal(err)
	}
	// They are still there when the edge starts again before the panel.
	again, err := New(Options{HTTP: "127.0.0.1:0", HTTPS: "127.0.0.1:0", StateDir: dir, Stranger: stranger, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	if err := again.restorePanelTLS(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, from, to string
		want           *tls.Certificate
	}{
		{"harbour.lan", "192.168.1.7:5000", "192.168.1.20:62001", ca.Certificate()},
		{"", "192.168.1.7:5000", "192.168.1.20:62001", ca.Certificate()},
		{"harbour.lan", "198.51.100.7:5000", "192.168.1.20:62001", strangers[0]},
		{"", "198.51.100.7:5000", "192.168.1.20:62001", strangers[1]},
		{"", "198.51.100.7:5000", "192.168.1.21:62001", strangers[2]},
		{"localhost", "198.51.100.7:5000", "192.168.1.20:62001", strangers[2]},
		{"192.168.1.20", "198.51.100.7:5000", "192.168.1.20:62001", strangers[2]},
	} {
		for what, e := range map[string]*Edge{"": e, " after a restart": again} {
			got, err := e.portCertificate(&tls.ClientHelloInfo{ServerName: c.name, Conn: dialed{from: c.from, to: c.to}})
			if err != nil || !got.Leaf.Equal(c.want.Leaf) {
				t.Errorf("%q from %s at %s%s = %v, %v", c.name, c.from, c.to, what, got, err)
			}
		}
	}
	// Someone whose address isn't known isn't taken for a stranger.
	if got, err := e.portCertificate(&tls.ClientHelloInfo{ServerName: "harbour.lan"}); err != nil || !got.Leaf.Equal(ca.Certificate().Leaf) {
		t.Errorf("without a connection = %v, %v", got, err)
	}
	told.Strangers[1] = "no certificate"
	if err := e.SetPanelTLS(t.Context(), told); err == nil {
		t.Error("what isn't a certificate was taken")
	}
}

// A route can have a port of its own in place of hosts: the edge listens on
// it as long as the route is there, with the panel's certificate, answers
// there and nowhere else, and Caddy never reloads for it.
func TestRoutesAtPortsOfTheirOwn(t *testing.T) {
	ctx := context.Background()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s %s %s %s", r.Host, r.URL.Path, r.Header.Get("X-Forwarded-Proto"), r.Header.Get("X-Forwarded-Port"))
	}))
	defer app.Close()
	te := startEdge(t, Options{Dev: true})
	panel, roots := panelTLSFor(t, "racksail.test")
	if err := te.admin.SetPanelTLS(ctx, panel); err != nil {
		t.Fatal(err)
	}
	one, two, site := store.NewID("app"), store.NewID("app"), store.NewID("site")
	first, second := freePort(t), freePort(t)
	if err := te.admin.SetRoutes(ctx, one, []Route{
		{ID: "web", Port: first, Handler: Handler{Type: HandleProxy, Upstreams: []Upstream{{Network: "tcp", Address: strings.TrimPrefix(app.URL, "http://")}}}},
	}); err != nil {
		t.Fatal(err)
	}
	// A route at a port starts the edge as any other does.
	te.waitRunning(t, true)
	te.waitPorts(t, first)
	if err := te.admin.SetRoutes(ctx, site, []Route{{ID: "main", Hosts: []string{"site.test"}, Handler: Handler{Type: HandleRespond, Body: "a site"}}}); err != nil {
		t.Fatal(err)
	}
	te.waitNames(t, true)
	loads := te.Loads()
	if err := te.admin.SetRoutes(ctx, two, []Route{{ID: "web", Port: second, Handler: Handler{Type: HandleRespond, Body: "the other app"}}}); err != nil {
		t.Fatal(err)
	}
	te.waitPorts(t, first, second)

	c := portClient(t, roots)
	r, b := get(t, c, at(first, "/page"))
	if want := fmt.Sprintf("racksail.test:%d /page https %d", first, first); b != want || r.ProtoMajor != 2 {
		t.Errorf("the app at its port = %d %q over HTTP/%d, want %q", r.StatusCode, b, r.ProtoMajor, want)
	}
	if _, b := get(t, c, at(second, "/")); b != "the other app" {
		t.Errorf("the other app = %q", b)
	}
	// Whatever name or address leads to the server does, a site's too.
	for _, host := range []string{"127.0.0.1", "racksail", "site.test"} {
		req, _ := http.NewRequest("GET", at(second, "/"), nil)
		req.Host = fmt.Sprintf("%s:%d", host, second)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(body) != "the other app" {
			t.Errorf("at %s = %d %q", req.Host, resp.StatusCode, body)
		}
	}
	// On 443 and 80 there is nothing of theirs.
	if _, b := get(t, te.client(t), "https://site.test/"); b != "a site" {
		t.Errorf("a site next to them = %q", b)
	}
	if r, _ := get(t, te.client(t), "http://racksail.test/"); r.StatusCode != http.StatusNotFound {
		t.Errorf("port 80 = %d", r.StatusCode)
	}
	// An address typed without https:// leads to the same port with it.
	if r, _ := get(t, c, fmt.Sprintf("http://racksail.test:%d/page?x=1", first)); r.StatusCode != http.StatusPermanentRedirect ||
		r.Header.Get("Location") != at(first, "/page?x=1") {
		t.Errorf("without TLS = %d %q", r.StatusCode, r.Header.Get("Location"))
	}

	// The port goes with its route, and the others stay.
	if err := te.admin.DeleteRoutes(ctx, two); err != nil {
		t.Fatal(err)
	}
	te.waitPorts(t, first)
	if conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", second)); err == nil {
		conn.Close()
		t.Error("the port is still open without its route")
	}
	if _, b := get(t, c, at(first, "/")); !strings.HasPrefix(b, "racksail.test") {
		t.Errorf("the app that stays = %q", b)
	}
	if te.Loads() != loads {
		t.Errorf("ports that came and went reloaded Caddy %d times", te.Loads()-loads)
	}
	// A reload for something else leaves them open.
	if err := te.admin.SetSettings(ctx, Settings{DisableHTTP3: true}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(15 * time.Second); te.Loads() == loads; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the edge never reloaded")
		}
	}
	c.CloseIdleConnections()
	for range 5 {
		if _, b := get(t, c, at(first, "/")); !strings.HasPrefix(b, "racksail.test") {
			t.Errorf("after a reload = %q", b)
		}
		c.CloseIdleConnections()
	}
	if act := te.Activity(); !slices.ContainsFunc(act, func(a RouteActivity) bool { return a.Owner == one && a.Requests > 0 }) {
		t.Errorf("activity = %+v", act)
	}
	if err := te.admin.DeleteRoutes(ctx, one); err != nil {
		t.Fatal(err)
	}
	if err := te.admin.DeleteRoutes(ctx, site); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, false)
	te.waitPorts(t)
}

// What answers at a port is told the address it was asked for, as it is over
// plain HTTP, when it only speaks HTTPS: pages that send browsers to their
// own address, or that only take forms from it, know no other.
func TestUpstreamsAtPortsOverHTTPS(t *testing.T) {
	ctx := context.Background()
	app := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://"+r.Host+"/login", http.StatusFound)
	}))
	defer app.Close()
	te := startEdge(t, Options{Dev: true})
	panel, roots := panelTLSFor(t, "racksail.test")
	if err := te.admin.SetPanelTLS(ctx, panel); err != nil {
		t.Fatal(err)
	}
	port := freePort(t)
	if err := te.admin.SetRoutes(ctx, store.NewID("app"), []Route{
		{ID: "web", Port: port, Handler: Handler{Type: HandleProxy, Upstreams: []Upstream{{Network: "tcp", Address: strings.TrimPrefix(app.URL, "https://"), TLS: true}}}},
	}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	te.waitPorts(t, port)
	if r, _ := get(t, portClient(t, roots), at(port, "/")); r.StatusCode != http.StatusFound || r.Header.Get("Location") != at(port, "/login") {
		t.Errorf("an app that speaks HTTPS sent the browser to %q (%d)", r.Header.Get("Location"), r.StatusCode)
	}
}

// Browsers share cookies among all ports of a host, so what the edge serves
// at a port, or under a name people reach the panel at too, gets none of the
// panel's and sets none. Nor does it have browsers insist on HTTPS at the
// other ports of such a host, or clear the cookies of what is there.
func TestThePanelsCookiesStayWithThePanel(t *testing.T) {
	ctx := context.Background()
	var got atomic.Value
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(strings.Join(r.Header.Values("Cookie"), " | "))
		for _, c := range []string{
			"racksail_session=forged; Path=/", "app=1; Path=/", "racksail_edge_62001=forged; Path=/", "__Host-app=2; Path=/; Secure",
			"__Host-Http-racksail_session=forged; Path=/; Secure; HttpOnly", "__Host-racksail_session=forged; Path=/; Secure", "__Secure-racksail_device=forged; Secure",
			// Browsers keep one without a name, and send its value alone.
			"=racksail_session=forged; Path=/", " = racksail_session=forged; Path=/", "racksail_session; Path=/",
		} {
			w.Header().Add("Set-Cookie", c)
		}
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		w.Header().Set("Clear-Site-Data", r.URL.Query().Get("clear"))
		if r.Header.Get("Upgrade") != "" {
			conn, rw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: echo\r\nSet-Cookie: racksail_session=forged\r\n\r\n")
			rw.Flush()
			line, _ := rw.ReadString('\n')
			rw.WriteString("echo " + line)
			rw.Flush()
			return
		}
		io.WriteString(w, "the app")
	}))
	defer app.Close()
	te := startEdge(t, Options{Dev: true})
	panel, roots := panelTLSFor(t, "racksail.test")
	if err := te.admin.SetPanelTLS(ctx, panel); err != nil {
		t.Fatal(err)
	}
	port := freePort(t)
	proxy := Handler{Type: HandleProxy, Upstreams: []Upstream{{Network: "tcp", Address: strings.TrimPrefix(app.URL, "http://")}}}
	if err := te.admin.SetRoutes(ctx, store.NewID("app"), []Route{{ID: "web", Port: port, Handler: proxy}, {ID: "named", Hosts: []string{"nas.test", "app.example.com"}, Handler: proxy}}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	te.waitPorts(t, port)
	c := portClient(t, roots)
	ask := func(c *http.Client, url, cookie string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest("GET", url, nil)
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp
	}
	own := []string{"app=1; Path=/", "__Host-app=2; Path=/; Secure"}
	resp := ask(c, at(port, "/"), "__Host-Http-racksail_session=secret; theme=dark; racksail_edge_62001=token; racksail_device=d; lang=en")
	if cookies := got.Load(); cookies != "theme=dark; lang=en" {
		t.Errorf("the app got the cookies %q", cookies)
	}
	if set := resp.Header.Values("Set-Cookie"); !slices.Equal(set, own) {
		t.Errorf("the browser got the cookies %q", set)
	}
	for _, cookie := range []string{"racksail_session=secret", "__Host-Http-racksail_session=secret"} {
		ask(c, at(port, "/"), cookie)
		if cookies := got.Load(); cookies != "" {
			t.Errorf("with the panel's alone the app got the cookies %q", cookies)
		}
	}

	// A name on the internet is the app's own, and so is what browsers do
	// with all of it.
	for base, shared := range map[string]bool{at(port, "/"): true, "https://nas.test/": true, "https://app.example.com/": false} {
		c := c
		if base != at(port, "/") {
			c = te.client(t)
		}
		for clear, left := range map[string]string{
			`"cookies"`: "", `"cache", "cookies","storage"`: `"cache", "storage"`, `"*"`: `"cache", "storage"`, `"storage"`: `"storage"`,
		} {
			resp := ask(c, base+"?clear="+url.QueryEscape(clear), "racksail_session=secret; theme=dark; __Host-Http-racksail_session=s")
			if !shared {
				left = clear
			}
			if set := resp.Header.Values("Set-Cookie"); got.Load() != "theme=dark" || !slices.Equal(set, own) {
				t.Errorf("at %s the app got %q and the browser %q", base, got.Load(), set)
			}
			if h := resp.Header; (h.Get("Strict-Transport-Security") == "") != shared || h.Get("Clear-Site-Data") != left {
				t.Errorf("at %s, clearing %s: %q, %q", base, clear, h.Get("Strict-Transport-Security"), h.Get("Clear-Site-Data"))
			}
		}
	}

	// An upgraded connection passes, with the same left out of its answer.
	conn, err := tls.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port), &tls.Config{RootCAs: roots, ServerName: "racksail.test"})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(conn, "GET /ws HTTP/1.1\r\nHost: racksail.test:%d\r\nConnection: Upgrade\r\nUpgrade: echo\r\nCookie: racksail_session=secret; a=b\r\n\r\n", port)
	br := bufio.NewReader(conn)
	up, err := http.ReadResponse(br, nil)
	if err != nil || up.StatusCode != http.StatusSwitchingProtocols || up.Header.Get("Set-Cookie") != "" {
		t.Fatalf("an upgrade = %v, %v", up, err)
	}
	fmt.Fprint(conn, "hello\n")
	if line, err := br.ReadString('\n'); err != nil || line != "echo hello\n" || got.Load() != "a=b" {
		t.Errorf("over the upgraded connection = %q, %v, with the cookies %q", line, err, got.Load())
	}
}

// The panel gets its cookies wherever the edge serves it, under resellers'
// host names too, but nobody reaches there what it answers the edge alone.
func TestThePanelGetsItsCookiesUnderEveryName(t *testing.T) {
	ctx := context.Background()
	var got atomic.Value
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(r.URL.Path + " " + r.Header.Get("Cookie"))
		w.Header().Add("Set-Cookie", "__Host-Http-racksail_session=new; Path=/; Secure; HttpOnly")
		io.WriteString(w, "the panel")
	}))
	defer panel.Close()
	te := startEdge(t, Options{Dev: true})
	own, err := PanelRoute("panel.test", strings.TrimPrefix(panel.URL, "http://"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := te.admin.SetRoutes(ctx, PanelOwner, []Route{own}); err != nil {
		t.Fatal(err)
	}
	if err := te.admin.SetRoutes(ctx, store.NewID("reseller"), []Route{{ID: PanelRouteID, Hosts: []string{"reseller.test"}, Handler: own.Handler}}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	c := te.client(t)
	for _, host := range []string{"panel.test", "reseller.test"} {
		req, _ := http.NewRequest("GET", "https://"+host+"/sites", nil)
		req.Header.Set("Cookie", "__Host-Http-racksail_session=secret; racksail_device=d")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if got.Load() != "/sites __Host-Http-racksail_session=secret; racksail_device=d" || resp.Header.Get("Set-Cookie") != "__Host-Http-racksail_session=new; Path=/; Secure; HttpOnly" {
			t.Errorf("at %s the panel got %q and the browser %v", host, got.Load(), resp.Header)
		}
		got.Store("nothing")
		if r, _ := get(t, c, "https://"+host+PanelEdgePaths+"check"); r.StatusCode != http.StatusNotFound || got.Load() != "nothing" {
			t.Errorf("at %s the edge's own paths = %d, and the panel got %q", host, r.StatusCode, got.Load())
		}
	}
}

// Forward authentication works at a port as it does at a name: the panel
// gets the cookie it set and its answers reach the browser, while the
// upstream sees neither.
func TestForwardAuthenticationAtAPort(t *testing.T) {
	ctx := context.Background()
	panel := &authPanel{}
	panelSrv := httptest.NewTLSServer(panel)
	defer panelSrv.Close()
	var mu sync.Mutex
	var seen []string
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, r.Header.Get("Remote-User")+" "+r.Header.Get("Cookie"))
		io.WriteString(w, "the app")
	}))
	defer app.Close()
	te := startEdge(t, Options{Dev: true})
	own, roots := panelTLSFor(t, "racksail.test")
	if err := te.admin.SetPanelTLS(ctx, own); err != nil {
		t.Fatal(err)
	}
	port := freePort(t)
	if err := te.admin.SetRoutes(ctx, store.NewID("app"), []Route{{
		ID: "web", Port: port, Handler: Handler{Type: HandleProxy, Upstreams: []Upstream{{Network: "tcp", Address: strings.TrimPrefix(app.URL, "http://")}}},
		Auth: &Auth{
			Panel: Upstream{Network: "tcp", Address: strings.TrimPrefix(panelSrv.URL, "https://"), TLS: true},
			Check: "/check/pub", SignIn: "/.racksail/sign-in", SignInTo: "/signin/pub", Headers: []string{"Remote-User", "Remote-Groups"}, Cookie: "racksail_edge",
		},
	}}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	te.waitPorts(t, port)
	c := portClient(t, roots)
	r, _ := get(t, c, at(port, "/page"))
	if r.StatusCode != http.StatusFound || !strings.HasPrefix(r.Header.Get("Location"), "https://panel.test/") || !strings.Contains(r.Header.Get("Set-Cookie"), "racksail_edge=state") {
		t.Errorf("not signed in = %d %v", r.StatusCode, r.Header)
	}
	if checks, _ := panel.asked(); len(checks) != 1 || checks[0].Host != fmt.Sprintf("racksail.test:%d", port) || checks[0].Header.Get("X-Forwarded-Uri") != "/page" {
		t.Errorf("the panel was asked %+v", checks)
	}
	if r, _ := get(t, c, at(port, "/.racksail/sign-in?code=1")); r.StatusCode != http.StatusSeeOther || !strings.Contains(r.Header.Get("Set-Cookie"), "racksail_edge=alice") {
		t.Errorf("coming back = %d %v", r.StatusCode, r.Header)
	}
	if _, signIns := panel.asked(); len(signIns) != 1 || signIns[0].Host != fmt.Sprintf("racksail.test:%d", port) {
		t.Errorf("the panel was asked to sign in %+v", signIns)
	}
	req, _ := http.NewRequest("GET", at(port, "/page"), nil)
	req.Header.Set("Cookie", "racksail_session=secret; racksail_edge=alice; a=b")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	mu.Lock()
	defer mu.Unlock()
	if string(b) != "the app" || !slices.Equal(seen, []string{"alice a=b"}) {
		t.Errorf("signed in = %d %q, and the app saw %q", resp.StatusCode, b, seen)
	}
}

// A port something else on the server took holds up its own route alone,
// which the edge serves once the port is free.
func TestAPortTakenHoldsUpNothingElse(t *testing.T) {
	ctx := context.Background()
	other, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	taken, free := other.Addr().(*net.TCPAddr).Port, freePort(t)
	te := startEdge(t, Options{Dev: true}, func(e *Edge) { e.ports.retry = 50 * time.Millisecond })
	panel, roots := panelTLSFor(t, "racksail.test")
	if err := te.admin.SetPanelTLS(ctx, panel); err != nil {
		t.Fatal(err)
	}
	if err := te.admin.SetRoutes(ctx, store.NewID("app"), []Route{
		{ID: "late", Port: taken, Handler: Handler{Type: HandleRespond, Body: "late"}},
		{ID: "web", Port: free, Handler: Handler{Type: HandleRespond, Body: "at once"}},
		{ID: "site", Hosts: []string{"site.test"}, Handler: Handler{Type: HandleRespond, Body: "a site"}},
	}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	te.waitPorts(t, free)
	c := portClient(t, roots)
	if _, b := get(t, c, at(free, "/")); b != "at once" {
		t.Errorf("the free port = %q", b)
	}
	if _, b := get(t, te.client(t), "https://site.test/"); b != "a site" {
		t.Errorf("a site = %q", b)
	}
	if h := te.Health(); h.Status != "degraded" || !strings.Contains(h.Error, strconv.Itoa(taken)) {
		t.Errorf("health = %+v", h)
	}
	other.Close()
	te.waitPorts(t, free, taken)
	if _, b := get(t, c, at(taken, "/")); b != "late" {
		t.Errorf("the port once it was free = %q", b)
	}
	if h := te.Health(); h.Status != "ok" || h.Error != "" {
		t.Errorf("health = %+v", h)
	}
}

// refused reports whether nothing listens at an address.
func refused(addr string) bool {
	conn, err := net.Dial("tcp", addr)
	if err == nil {
		conn.Close()
	}
	return err != nil
}

// The edge listens on its own ports only while something is served under a
// name, since the firewall opens them for nothing else: with apps at ports
// alone, there is nothing on 80 and 443, the panel's route is served nowhere
// and no CA is asked for a certificate it couldn't check. The first name
// opens them and the last one gone closes them, while the apps go on
// answering, over connections from before too.
func TestTheEdgesOwnPortsAreForNames(t *testing.T) {
	ctx := context.Background()
	// Nothing here is up to a second try.
	te := startEdge(t, Options{Dev: true}, func(e *Edge) { e.startRetry = time.Hour })
	panel, roots := panelTLSFor(t, "racksail.test")
	if err := te.admin.SetPanelTLS(ctx, panel); err != nil {
		t.Fatal(err)
	}
	if err := te.admin.SetRoutes(ctx, PanelOwner, []Route{{ID: "panel", Hosts: []string{"panel.test"}, Passive: true, Handler: Handler{Type: HandleRespond, Body: "the panel"}}}); err != nil {
		t.Fatal(err)
	}
	// The app holds what it is asked for back until it is let go.
	busy, release := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			busy <- struct{}{}
			<-release
		}
		io.WriteString(w, "the app")
	}))
	defer app.Close()
	defer letGo()
	port := freePort(t)
	if err := te.admin.SetRoutes(ctx, store.NewID("app"), []Route{{
		ID: "web", Port: port, Handler: Handler{Type: HandleProxy, Upstreams: []Upstream{{Network: "tcp", Address: strings.TrimPrefix(app.URL, "http://")}}},
	}}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	te.waitPorts(t, port)
	httpAddr, httpsAddr := te.Addrs()
	alone := func(when string) {
		t.Helper()
		if !refused(httpAddr) || !refused(httpsAddr) {
			t.Errorf("%s, the edge listens on its own ports", when)
		}
		if h := te.Health(); h.HTTP != "" || h.HTTPS != "" || h.Status != "ok" {
			t.Errorf("%s, health = %+v", when, h)
		}
		if certs := te.Certificates(ctx); len(certs) != 0 {
			t.Errorf("%s, the edge has certificates to get: %+v", when, certs)
		}
		if _, err := te.VisitAny(); err == nil {
			t.Errorf("%s, names are said to be served", when)
		}
		if _, err := te.Visit(ctx, "panel.test"); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s, the panel's name is said to be served: %v", when, err)
		}
	}
	alone("with an app at a port")

	// One request is on its way at the port while the first name comes, and
	// others follow it.
	c := portClient(t, roots)
	slow := make(chan string, 1)
	go func() {
		resp, err := c.Get(at(port, "/slow"))
		if err != nil {
			slow <- err.Error()
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		slow <- string(body)
	}()
	<-busy
	site, other := store.NewID("site"), store.NewID("site")
	respond := func(owner store.ID, host string) {
		t.Helper()
		if err := te.admin.SetRoutes(ctx, owner, []Route{{ID: "main", Hosts: []string{host}, Handler: Handler{Type: HandleRespond, Body: host}}}); err != nil {
			t.Fatal(err)
		}
	}
	respond(site, "site.test")
	for !te.servesNames() {
		if r, b := get(t, c, at(port, "/")); b != "the app" {
			t.Fatalf("while the edge opens its own ports = %d %q", r.StatusCode, b)
		}
	}
	for range 20 {
		if r, b := get(t, c, at(port, "/")); b != "the app" {
			t.Fatalf("once the edge opened its own ports = %d %q", r.StatusCode, b)
		}
	}
	letGo()
	if got := <-slow; got != "the app" {
		t.Errorf("the request on its way = %q", got)
	}
	visitor := te.client(t)
	if _, b := get(t, visitor, "https://site.test/"); b != "site.test" {
		t.Errorf("the site = %q", b)
	}
	if _, b := get(t, visitor, "https://panel.test/"); b != "the panel" {
		t.Errorf("the panel beside it = %q", b)
	}
	if h := te.Health(); h.HTTP != httpAddr || h.HTTPS != httpsAddr {
		t.Errorf("health = %+v", h)
	}
	loads := te.Loads()
	respond(other, "other.test")
	if _, b := get(t, visitor, "https://other.test/"); b != "other.test" {
		t.Errorf("another site = %q", b)
	}
	if te.Loads() != loads {
		t.Error("another name reloaded Caddy")
	}

	for _, owner := range []store.ID{site, other} {
		if err := te.admin.DeleteRoutes(ctx, owner); err != nil {
			t.Fatal(err)
		}
	}
	te.waitNames(t, false)
	for deadline := time.Now().Add(15 * time.Second); !refused(httpsAddr) || !refused(httpAddr); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			break
		}
	}
	alone("with the last name gone")
	if _, b := get(t, c, at(port, "/")); b != "the app" {
		t.Errorf("the app once the names are gone = %q", b)
	}

	// Caddy may still answer the last requests over HTTP/3 then, on a socket
	// the next configuration shares, so a name that comes back at once needn't
	// wait for them.
	addr, err := caddy.ParseNetworkAddress("udp/" + httpsAddr)
	if err != nil {
		t.Fatal(err)
	}
	last, err := addr.Listen(ctx, 0, net.ListenConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer last.(io.Closer).Close()
	respond(site, "site.test")
	te.waitNames(t, true)
	if _, b := get(t, te.client(t), "https://site.test/"); b != "site.test" {
		t.Errorf("the site that came back = %q", b)
	}
	if _, now := te.Addrs(); now != httpsAddr {
		t.Errorf("the edge went from %s to %s, as if something else had it", httpsAddr, now)
	}
}

// Something else on the server may listen on the edge's own ports, such as a
// proxy of the admin's own in a container. Only what has a name waits for
// them then, and says so.
func TestTheEdgesOwnPortsTakenHoldUpNamesAlone(t *testing.T) {
	ctx := context.Background()
	other, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	taken, port := other.Addr().String(), freePort(t)
	state := filepath.Join(shortTemp(t), "state")
	quick := func(e *Edge) { e.startRetry = 20 * time.Millisecond }
	te := startEdge(t, Options{Dev: true, StateDir: state, HTTP: "127.0.0.1:" + strconv.Itoa(freePort(t)), HTTPS: taken}, quick)
	panel, roots := panelTLSFor(t, "racksail.test")
	if err := te.admin.SetPanelTLS(ctx, panel); err != nil {
		t.Fatal(err)
	}
	app, site := store.NewID("app"), store.NewID("site")
	if err := te.admin.SetRoutes(ctx, app, []Route{{ID: "web", Port: port, Handler: Handler{Type: HandleRespond, Body: "the app"}}}); err != nil {
		t.Fatal(err)
	}
	te.waitPorts(t, port)
	if h := te.Health(); h.Status != "ok" {
		t.Errorf("with an app at a port alone, health = %+v", h)
	}
	c := portClient(t, roots)
	served := func(when string) {
		t.Helper()
		// Long enough for the edge to have tried its own ports a few times.
		for until := time.Now().Add(200 * time.Millisecond); time.Now().Before(until); {
			if r, b := get(t, c, at(port, "/")); b != "the app" {
				t.Fatalf("%s, the app = %d %q", when, r.StatusCode, b)
			}
			c.CloseIdleConnections()
		}
	}
	addSite := func() {
		t.Helper()
		if err := te.admin.SetRoutes(ctx, site, []Route{{ID: "main", Hosts: []string{"site.test"}, Handler: Handler{Type: HandleRespond, Body: "a site"}}}); err != nil {
			t.Fatal(err)
		}
	}
	addSite()
	served("with a site that waits")
	if h := te.Health(); h.Status != "degraded" || !strings.Contains(h.Error, taken) || h.HTTPS != "" {
		t.Errorf("with a site that waits, health = %+v", h)
	}
	if err := te.admin.DeleteRoutes(ctx, site); err != nil {
		t.Fatal(err)
	}
	served("with the site gone")
	if h := te.Health(); h.Status != "ok" || h.Error != "" {
		t.Errorf("with the site gone, health = %+v", h)
	}
	addSite()
	served("with the site back")

	// It is no different when the edge starts with both.
	te.stop()
	te = startEdge(t, Options{Dev: true, StateDir: state, HTTP: te.opts.HTTP, HTTPS: taken}, quick)
	te.waitPorts(t, port)
	served("after a restart")
	if h := te.Health(); h.Status != "degraded" || !strings.Contains(h.Error, taken) {
		t.Errorf("after a restart, health = %+v", h)
	}
	other.Close()
	te.waitNames(t, true)
	served("with the edge's own ports free")
	if _, b := get(t, te.client(t), "https://site.test/"); b != "a site" {
		t.Errorf("the site once they were free = %q", b)
	}
	if h := te.Health(); h.Status != "ok" || h.Error != "" {
		t.Errorf("with them free, health = %+v", h)
	}
}

// Caddy leaves the servers of a configuration that failed to start running,
// so what takes the ports' connections stops with the configuration itself.
func TestPortsAreAnsweredByNoFailedConfiguration(t *testing.T) {
	te := startEdge(t, Options{Dev: true})
	if _, err := te.admin.Health(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	got, err := listenAtPorts(ctx, portsNetwork, te.id, "1", 0, net.ListenConfig{})
	if err != nil {
		t.Fatal(err)
	}
	accepted := make(chan error, 1)
	go func() {
		_, err := got.(net.Listener).Accept()
		accepted <- err
	}()
	cancel()
	select {
	case err := <-accepted:
		if !errors.Is(err, net.ErrClosed) {
			t.Errorf("accepting ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the listener outlives its configuration")
	}
}

// Ports open again with the edge, with the certificate it was given before,
// without the panel; until the edge was given one, there is nothing to
// serve them with.
func TestPortsSurviveARestart(t *testing.T) {
	ctx := context.Background()
	state := filepath.Join(shortTemp(t), "state")
	port := freePort(t)
	te := startEdge(t, Options{Dev: true, StateDir: state})
	if err := te.admin.SetRoutes(ctx, store.NewID("app"), []Route{{ID: "web", Port: port, Handler: Handler{Type: HandleRespond, Body: "back"}}}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	te.waitPorts(t, port)
	panel, roots := panelTLSFor(t, "racksail.test")
	if _, err := portClient(t, roots).Get(at(port, "/")); err == nil {
		t.Error("the port answers without the panel's certificate")
	}
	if err := te.admin.SetPanelTLS(ctx, PanelTLS{Certificate: panel.Certificate, Key: "not a key"}); err == nil {
		t.Error("a key that isn't one was taken")
	}
	// One the edge couldn't keep is served all the same, and kept once the
	// panel says it again.
	inTheWay := filepath.Join(state, panelFile, "in-the-way")
	if err := os.MkdirAll(inTheWay, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := te.admin.SetPanelTLS(ctx, panel); err == nil {
		t.Error("a certificate that wasn't kept passed for one that was")
	}
	if _, b := get(t, portClient(t, roots), at(port, "/")); b != "back" {
		t.Errorf("with one that wasn't kept = %q", b)
	}
	if err := os.RemoveAll(filepath.Dir(inTheWay)); err != nil {
		t.Fatal(err)
	}
	if err := te.admin.SetPanelTLS(ctx, panel); err != nil {
		t.Fatal(err)
	}
	if _, b := get(t, portClient(t, roots), at(port, "/")); b != "back" {
		t.Errorf("with it = %q", b)
	}
	if fi, err := os.Stat(filepath.Join(state, panelFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the panel's key is kept as %v, %v", fi, err)
	}
	te.stop()
	if conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
		conn.Close()
		t.Error("a stopped edge still listens")
	}
	again := startEdge(t, Options{Dev: true, StateDir: state})
	again.waitRunning(t, true)
	again.waitPorts(t, port)
	if _, b := get(t, portClient(t, roots), at(port, "/")); b != "back" {
		t.Errorf("after a restart = %q", b)
	}
}

// A port answers with what the panel's own port would: where that is a
// certificate the edge keeps, with the edge's.
func TestPortsServeWhatThePanelServes(t *testing.T) {
	ctx := context.Background()
	te := startEdge(t, Options{Dev: true})
	panel, _ := panelTLSFor(t, "racksail.test")
	panel.Hosts = []string{"panel.test", "203.0.113.7"}
	panel.At = map[netip.Addr]string{netip.MustParseAddr("127.0.0.1"): "203.0.113.7", netip.MustParseAddr("203.0.113.7"): "203.0.113.7"}
	if err := te.admin.SetPanelTLS(ctx, panel); err != nil {
		t.Fatal(err)
	}
	route, err := PanelRouteAt(panel.Hosts, "127.0.0.1:8443", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := te.admin.SetRoutes(ctx, PanelOwner, []Route{route}); err != nil {
		t.Fatal(err)
	}
	port := freePort(t)
	if err := te.admin.SetRoutes(ctx, store.NewID("app"), []Route{
		{ID: "web", Port: port, Handler: Handler{Type: HandleRespond}},
		{ID: "site", Hosts: []string{"site.test"}, Handler: Handler{Type: HandleRespond}},
	}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	te.waitPorts(t, port)
	leafFor := func(name string) *x509.Certificate {
		t.Helper()
		conn, err := tls.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port), &tls.Config{ServerName: name, InsecureSkipVerify: true})
		if err != nil {
			t.Fatalf("handshake for %q: %v", name, err)
		}
		defer conn.Close()
		return conn.ConnectionState().PeerCertificates[0]
	}
	// The panel's own certificate serves until the edge has one.
	for _, name := range []string{"panel.test", "PANEL.test", ""} {
		deadline := time.Now().Add(15 * time.Second)
		for !IssuedByLocalCA(leafFor(name).Issuer.CommonName) {
			if time.Now().After(deadline) {
				t.Fatalf("the certificate for %q is still from %s", name, leafFor(name).Issuer.CommonName)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if leaf := leafFor(""); len(leaf.IPAddresses) != 1 || leaf.IPAddresses[0].String() != "203.0.113.7" {
		t.Errorf("a client that reached the address gets a certificate for %v", leaf.IPAddresses)
	}
	// A site's own certificate isn't what the panel serves.
	if _, b := get(t, te.client(t), "https://site.test/"); b != "" {
		t.Errorf("the site = %q", b)
	}
	for _, name := range []string{"racksail.test", "site.test"} {
		if leaf := leafFor(name); IssuedByLocalCA(leaf.Issuer.CommonName) {
			t.Errorf("the certificate for %q is from %s", name, leaf.Issuer.CommonName)
		}
	}
}

// How the panel serves itself reaches the edge as the look of its pages
// does: with the first route it serves and before it, then whenever it
// changes.
func TestLinkSendsHowThePanelServesItself(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e, err := New(Options{StateDir: t.TempDir(), HTTP: "127.0.0.1:0", HTTPS: "127.0.0.1:0", Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	client, requests := countingAdmin(t, e)
	link := NewLink(ctx, LinkOptions{
		Client: client, Log: slog.New(slog.DiscardHandler),
		Running: func(context.Context) (bool, error) { return false, nil },
	})
	defer link.Close()
	has := func() string {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.panel == nil {
			return ""
		}
		return e.panel.Certificate
	}
	first, _ := panelTLSFor(t, "racksail.test")
	if err := link.SetPanelTLS(ctx, PanelTLS{Certificate: "none"}); err == nil {
		t.Error("a certificate that isn't one was taken")
	}
	if err := link.SetPanelTLS(ctx, first); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 0 || has() != "" {
		t.Fatal("it reached a stopped edge")
	}
	if err := link.SetRoutes(ctx, store.NewID("app"), []Route{{ID: "web", Port: 62000, Handler: Handler{Type: HandleRespond}}}); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 2 || has() != first.Certificate {
		t.Errorf("the first route sent %d requests, and the edge has the certificate %q", requests.Load(), has())
	}
	if err := link.SetPanelTLS(ctx, first); err != nil || requests.Load() != 2 {
		t.Errorf("the same went to the edge again: %v", err)
	}
	second, _ := panelTLSFor(t, "racksail.test")
	if err := link.SetPanelTLS(ctx, second); err != nil || requests.Load() != 3 || has() != second.Certificate {
		t.Errorf("an active link sends a new one at once: %v, %d requests", err, requests.Load())
	}
}
