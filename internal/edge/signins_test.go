package edge

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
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

func TestParseSignInFailure(t *testing.T) {
	var text, js bytes.Buffer
	for _, h := range []slog.Handler{slog.NewTextHandler(&text, nil), slog.NewJSONHandler(&js, nil)} {
		e := &Edge{log: slog.New(h)}
		r := httptest.NewRequest(http.MethodPost, "https://Blog.Example.com/wp-login.php", nil)
		r.RemoteAddr = "[2001:db8::66]:4242"
		w := &signInWatch{kind: "login", status: http.StatusOK}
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
