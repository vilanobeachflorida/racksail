package edge

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/fcgi"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// syncBuffer is a log the edge and the test share.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) lines() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Split(strings.TrimSpace(s.b.String()), "\n")
}

// rpcFaults is what WordPress's XML-RPC server answers a multicall whose
// sign-ins all failed.
func rpcFaults(n int) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><methodResponse><params><param><value><array><data>`)
	for range n {
		b.WriteString("<value><struct><member><name>faultCode</name><value><int>403</int></value></member>" +
			"<member><name>faultString</name><value><string>Incorrect username or password.</string></value></member></struct></value>\n")
	}
	b.WriteString(strings.Repeat(" ", 600))
	b.WriteString("</data></array></value></param></params></methodResponse>")
	return b.String()
}

func TestTheEdgeLogsFailedWordPressSignIns(t *testing.T) {
	ctx := context.Background()
	wordpress := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/wp-login.php" && r.FormValue("pwd") == "right":
			http.Redirect(w, r, "/wp-admin/", http.StatusFound)
		case r.URL.Path == "/wp-login.php":
			io.WriteString(w, "<form>The password you entered is incorrect.</form>")
		case r.URL.Path == "/xmlrpc.php":
			w.Header().Set("Content-Type", "text/xml; charset=UTF-8")
			io.WriteString(w, rpcFaults(3))
		default:
			io.WriteString(w, "a page")
		}
	}))
	defer wordpress.Close()
	log := &syncBuffer{}
	te := startEdge(t, Options{Dev: true, Log: slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelError}))})
	routes := []Route{{ID: "blog", Hosts: []string{"blog.test"}, Handler: Handler{Type: HandleProxy, Upstreams: []Upstream{{Network: "tcp", Address: strings.TrimPrefix(wordpress.URL, "http://")}}}}}
	if err := te.admin.SetRoutes(ctx, store.NewID("site"), routes); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	c := te.client(t)
	post := func(path, body string) *http.Response {
		req, _ := http.NewRequest(http.MethodPost, "https://blog.test"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept-Encoding", "gzip")
		resp, err := c.Transport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp
	}
	if resp := post("/wp-login.php", "log=admin&pwd=wrong"); resp.StatusCode != http.StatusOK {
		t.Fatalf("a failed sign-in answered %d", resp.StatusCode)
	}
	post("/wp-login.php", "log=admin&pwd=right")
	// An XML-RPC answer goes out uncompressed, so its faults can be read.
	if resp := post("/xmlrpc.php", "<methodCall><methodName>system.multicall</methodName></methodCall>"); resp.Header.Get("Content-Encoding") != "" {
		t.Errorf("an XML-RPC answer was compressed: %v", resp.Header)
	}
	post("/contact", "name=x")

	var failures []SignInFailure
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		failures = nil
		for _, line := range log.lines() {
			if f, ok := ParseSignInFailure(line); ok {
				failures = append(failures, f)
			}
		}
		if len(failures) >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The line is there whatever level the log is kept at.
	if len(failures) != 2 {
		t.Fatalf("failed sign-ins logged = %+v\n%s", failures, strings.Join(log.lines(), "\n"))
	}
	loopback := netip.MustParseAddr("127.0.0.1")
	if f := failures[0]; f.App != AppWordPress || f.Client != loopback || f.Host != "blog.test" || f.Failures != 1 {
		t.Errorf("the failed sign-in = %+v", f)
	}
	// Each sign-in a multicall tried counts.
	if f := failures[1]; f.Failures != 3 {
		t.Errorf("the failed XML-RPC sign-ins = %+v", f)
	}
}

// A page of another site can have its visitors' browsers send sign-ins that
// fail. The line the bans count isn't written for those, and past so many
// the edge sends no more of them on, which is all that saying one is such a
// page gets someone who guesses.
func TestOtherSitesPagesGetNobodyBanned(t *testing.T) {
	var asked atomic.Int32
	wordpress := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.FormValue("pwd") == "right" {
			http.Redirect(w, r, "/wp-admin/", http.StatusFound)
			return
		}
		io.WriteString(w, "<form>The password you entered is incorrect.</form>")
	}))
	defer wordpress.Close()
	log := &syncBuffer{}
	te := startEdge(t, Options{Dev: true, Log: slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelError}))})
	routes := []Route{{ID: "blog", Hosts: []string{"blog.test"}, Handler: Handler{Type: HandleProxy, Upstreams: []Upstream{{Network: "tcp", Address: strings.TrimPrefix(wordpress.URL, "http://")}}}}}
	if err := te.admin.SetRoutes(context.Background(), store.NewID("site"), routes); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	c := te.client(t)
	post := func(from, password string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, "https://blog.test/wp-login.php", strings.NewReader("log=admin&pwd="+password))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", from)
		resp, err := c.Transport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp
	}
	// One that works takes nothing away.
	for range 2 * foreignAtOnce {
		if resp := post("cross-site", "right"); resp.StatusCode != http.StatusFound {
			t.Fatalf("signing in from another site answered %d", resp.StatusCode)
		}
	}
	for i := range foreignAtOnce {
		if resp := post([]string{"cross-site", "same-site"}[i%2], "wrong"); resp.StatusCode != http.StatusOK {
			t.Fatalf("failure %d from another site answered %d", i+1, resp.StatusCode)
		}
	}
	before := asked.Load()
	if resp := post("cross-site", "right"); resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "360" {
		t.Errorf("one more answered %d %v", resp.StatusCode, resp.Header)
	}
	if asked.Load() != before {
		t.Error("the site was asked about it")
	}
	// The site's own sign-in page is as good as ever, and what fails there
	// counts for the bans.
	if resp := post("same-origin", "wrong"); resp.StatusCode != http.StatusOK {
		t.Errorf("a failure at the site's own page answered %d", resp.StatusCode)
	}
	if resp := post("same-origin", "right"); resp.StatusCode != http.StatusFound {
		t.Errorf("signing in at the site's own page answered %d", resp.StatusCode)
	}
	failures := 0
	for _, line := range log.lines() {
		if _, ok := ParseSignInFailure(line); ok {
			failures++
		}
	}
	if failures != 1 {
		t.Errorf("the bans hear of %d failures", failures)
	}
}

func TestForeignSignIns(t *testing.T) {
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	f := newForeignSignIns()
	f.now = func() time.Time { return now }
	// guess has one that fails so many times after another, and returns how
	// many got through.
	guess := func(ip string, n, failures int) (through int) {
		t.Helper()
		for range n {
			if f.begin(netip.MustParseAddr(ip)) {
				through++
				f.end(netip.MustParseAddr(ip), failures)
			}
		}
		return through
	}
	if got := guess("203.0.113.7", 100, 1); got != 10 {
		t.Errorf("%d that fail get through", got)
	}
	if got := guess("203.0.113.8", 100, 0); got != 100 {
		t.Errorf("%d that work get through", got)
	}
	// One XML-RPC call can try many.
	if got := guess("203.0.113.9", 100, 4); got != 3 {
		t.Errorf("%d calls that fail four times get through", got)
	}
	// A whole IPv6 network counts as one.
	if got := guess("2001:db8::1", 100, 1) + guess("2001:db8::2", 100, 1); got != 10 {
		t.Errorf("%d from one network get through", got)
	}
	now = now.Add(time.Hour)
	if got := guess("203.0.113.7", 100, 1); got != 10 {
		t.Errorf("%d get through an hour later", got)
	}
	// However many are sent at once, each counts from its start.
	at := netip.MustParseAddr("203.0.113.10")
	started := 0
	for range 100 {
		if f.begin(at) {
			started++
		}
	}
	if started != 10 {
		t.Errorf("%d at once get through", started)
	}
	// It counts for only so many networks, and for new ones once the others'
	// time has passed.
	for i := range 2 * maxForeign {
		guess(netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)}).String(), 1, 1)
	}
	if len(f.by) != maxForeign || guess("203.0.113.11", 1, 1) != 0 {
		t.Errorf("it counts for %d networks", len(f.by))
	}
	now = now.Add(2 * time.Hour)
	if got := guess("203.0.113.11", 100, 1); got != 10 || len(f.by) > 10 {
		t.Errorf("%d get through later, and it counts for %d networks", got, len(f.by))
	}
}

func TestFromElsewhere(t *testing.T) {
	for _, c := range []struct {
		site, origin string
		want         bool
	}{
		{"", "", false},
		{"same-origin", "https://blog.example.com", false},
		{"none", "", false},
		{"cross-site", "https://blog.example.com", true},
		{"same-site", "https://shop.example.com", true},
		{"", "https://blog.example.com", false},
		{"", "https://Blog.Example.com", false},
		{"", "https://blog.example.com:8443", true},
		{"", "https://shop.example.com", true},
		{"", "null", true},
		{"", "::", true},
	} {
		r := httptest.NewRequest(http.MethodPost, "https://blog.example.com/wp-login.php", nil)
		if c.site != "" {
			r.Header.Set("Sec-Fetch-Site", c.site)
		}
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if got := fromElsewhere(r); got != c.want {
			t.Errorf("site %q and origin %q = %v", c.site, c.origin, got)
		}
	}
}

// However an address leads PHP to a script, what fails there counts.
func TestSignInsAtEveryAddressOfAScript(t *testing.T) {
	dir := shortTemp(t)
	root := filepath.Join(dir, "app")
	if err := os.MkdirAll(filepath.Join(root, "blog"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"index.php", "wp-login.php", "blog/wp-login.php", "xmlrpc.php"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("<?php"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sock := filepath.Join(dir, "php.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go fcgi.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		script := strings.TrimPrefix(fcgi.ProcessEnv(r)["SCRIPT_FILENAME"], root)
		w.Header().Set("X-Script", script)
		if script == "/xmlrpc.php" {
			_, _ = io.WriteString(w, "<name>faultCode</name><value><int>403</int></value>")
		}
	}))
	log := &syncBuffer{}
	te := startEdge(t, Options{Dev: true, Log: slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelError}))})
	if err := te.admin.SetRoutes(t.Context(), store.NewID("site"), []Route{{ID: "php", Hosts: []string{"php.test"},
		Handler: Handler{Type: HandleFastCGI, Root: root, Upstreams: []Upstream{{Network: "unix", Address: sock}}}}}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	failures := func() (n int) {
		for _, line := range log.lines() {
			if _, ok := ParseSignInFailure(line); ok {
				n++
			}
		}
		return n
	}
	c := te.client(t)
	for _, tt := range []struct{ path, script string }{
		{"/wp-login.php", "/wp-login.php"},
		{"/wp-login.php/", "/wp-login.php"},
		{"/wp-login.php/x", "/wp-login.php"},
		{"/wp-login.php/x.php", "/wp-login.php"},
		{"/wp-login.php%2Fx", "/wp-login.php"},
		{"/blog/wp-login.php/x", "/blog/wp-login.php"},
		{"/xmlrpc.php/x", "/xmlrpc.php"},
		{"/wp-login.phpx", "/index.php"},
		{"/index.php/wp-login.php", "/index.php"},
		{"/a/post", "/index.php"},
	} {
		before, want := failures(), 0
		if tt.script != "/index.php" {
			want = 1
		}
		resp, err := c.Post("https://php.test"+tt.path, "application/x-www-form-urlencoded", strings.NewReader("log=admin&pwd=wrong"))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if got := resp.Header.Get("X-Script"); got != tt.script {
			t.Errorf("%s runs %q, want %s", tt.path, got, tt.script)
		}
		got := 0
		for deadline := time.Now().Add(5 * time.Second); got < want && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			got = failures() - before
		}
		if got = failures() - before; got != want {
			t.Errorf("%s runs %s, and %d failed sign-ins are logged, want %d", tt.path, tt.script, got, want)
		}
	}
}

// A route whose upstream asks for HTTP sign-ins, as WebDAV does, has the
// edge log each request whose credentials the upstream refused, since the
// upstream sees every request come from the edge. Requests without
// credentials, which clients send first to learn they need them, don't
// count, and nothing there counts as a WordPress sign-in.
func TestTheEdgeLogsFailedHTTPSignIns(t *testing.T) {
	ctx := context.Background()
	webdav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "alice" || pass != "right" {
			w.Header().Set("WWW-Authenticate", `Basic realm="Shares"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		io.WriteString(w, "a file")
	}))
	defer webdav.Close()
	log := &syncBuffer{}
	te := startEdge(t, Options{Dev: true, Log: slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelError}))})
	upstream := []Upstream{{Network: "tcp", Address: strings.TrimPrefix(webdav.URL, "http://")}}
	routes := []Route{{ID: "webdav", Hosts: []string{"files.test"}, SignIns: AppWebDAV, Handler: Handler{Type: HandleProxy, Upstreams: upstream}}}
	if err := te.admin.SetRoutes(ctx, store.NewID("publication"), routes); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	c := te.client(t)
	send := func(method, path, user, pass string) int {
		req, _ := http.NewRequest(method, "https://files.test"+path, nil)
		if user != "" {
			req.SetBasicAuth(user, pass)
		}
		resp, err := c.Transport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := send("PROPFIND", "/Media/", "", ""); code != http.StatusUnauthorized {
		t.Fatalf("a request without credentials answered %d", code)
	}
	if code := send("PROPFIND", "/Media/", "alice", "wrong"); code != http.StatusUnauthorized {
		t.Fatalf("a request with the wrong password answered %d", code)
	}
	send("GET", "/Media/film.mkv", "alice", "right")
	send("POST", "/wp-login.php", "", "")
	send("GET", "/Media/", "mallory", "guess")

	var failures []SignInFailure
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		failures = nil
		for _, line := range log.lines() {
			if f, ok := ParseSignInFailure(line); ok {
				failures = append(failures, f)
			}
		}
		if len(failures) >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(failures) != 2 {
		t.Fatalf("failed sign-ins logged = %+v\n%s", failures, strings.Join(log.lines(), "\n"))
	}
	for _, f := range failures {
		if f.App != AppWebDAV || f.Client != netip.MustParseAddr("127.0.0.1") || f.Host != "files.test" || f.Failures != 1 {
			t.Errorf("the failed HTTP sign-in = %+v", f)
		}
	}
}

func TestRoutesNameOnlySignInsTheEdgeWatches(t *testing.T) {
	r := Route{ID: "webdav", Owner: store.NewID("publication"), Hosts: []string{"files.test"}, SignIns: AppWebDAV,
		Handler: Handler{Type: HandleProxy, Upstreams: []Upstream{{Network: "unix", Address: "/run/racksail-webdav/edge.sock"}}}}
	if err := r.Validate(); err != nil {
		t.Fatalf("a WebDAV route was refused: %v", err)
	}
	r.SignIns = "ldap"
	if err := r.Validate(); err == nil {
		t.Error("a route named sign-ins the edge doesn't watch")
	}
}

func TestParseSignInFailure(t *testing.T) {
	var text, js bytes.Buffer
	for _, h := range []slog.Handler{slog.NewTextHandler(&text, nil), slog.NewJSONHandler(&js, nil)} {
		e := &Edge{log: slog.New(h)}
		r := httptest.NewRequest(http.MethodPost, "https://Blog.Example.com/wp-login.php", nil)
		r.RemoteAddr = "[2001:db8::66]:4242"
		w := &signInWatch{app: AppWordPress, kind: "login", status: http.StatusOK}
		e.logSignIns(r, w)
	}
	for _, line := range []string{text.String(), js.String()} {
		f, ok := ParseSignInFailure(line)
		if !ok || f.Client != netip.MustParseAddr("2001:db8::66") || f.Host != "blog.example.com" || f.Failures != 1 || f.App != AppWordPress {
			t.Errorf("ParseSignInFailure(%q) = %+v, %v", line, f, ok)
		}
	}
	for _, line := range []string{
		`time=2026-10-19T10:00:00Z level=INFO msg="handled request" client=203.0.113.7`,
		`{"msg":"web sign-in failed","client":"not an address"}`,
		`msg="web sign-in failed" client=fe80::1%eth0`,
		`{"msg":`,
		"",
	} {
		if f, ok := ParseSignInFailure(line); ok {
			t.Errorf("ParseSignInFailure(%q) = %+v", line, f)
		}
	}
	if f, ok := ParseSignInFailure(fmt.Sprintf(`msg=%q client=203.0.113.7 failures=999999`, SignInFailedMessage)); !ok || f.Failures != 1000 {
		t.Errorf("a huge count = %+v, %v", f, ok)
	}
}

func FuzzParseSignInFailure(f *testing.F) {
	f.Add(`time=2026-10-19T10:00:00Z level=WARN msg="web sign-in failed" app=wordpress client=203.0.113.7 host=blog.test failures=1`)
	f.Add(`{"msg":"web sign-in failed","client":"203.0.113.7","failures":3}`)
	f.Fuzz(func(t *testing.T, line string) {
		if s, ok := ParseSignInFailure(line); ok && (!s.Client.IsValid() || s.Client.Is4In6() || s.Failures < 1 || s.Failures > 1000) {
			t.Fatalf("%q gave %+v", line, s)
		}
	})
}
