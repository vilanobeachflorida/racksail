package edge

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

var previewNames = map[string]string{"example.com": "example-com-p1.test", "www.example.com": "www-example-com-p1.test"}

func TestRewriteURLs(t *testing.T) {
	tests := []struct{ in, port, want string }{
		{`<a href="https://example.com/about">`, "", `<a href="https://example-com-p1.test/about">`},
		{`<a href="http://www.example.com">`, "", `<a href="https://www-example-com-p1.test">`},
		{`<img src="//example.com/logo.png">`, "", `<img src="//example-com-p1.test/logo.png">`},
		{`{"home":"https:\/\/example.com\/"}`, "", `{"home":"https:\/\/example-com-p1.test\/"}`},
		{`/wp-login.php?redirect_to=https%3A%2F%2Fexample.com%2Fwp-admin`, "", `/wp-login.php?redirect_to=https%3A%2F%2Fexample-com-p1.test%2Fwp-admin`},
		{`HTTPS://EXAMPLE.COM/`, "", `https://example-com-p1.test/`},
		{`https://example.com:8443/x`, "", `https://example-com-p1.test/x`},
		{`https://example.com/x`, "7443", `https://example-com-p1.test:7443/x`},
		// Longer names that start or end like the site's are someone else's.
		{`https://example.com.evil.test/ https://shop.example.com/ https://notexample.com/`, "", `https://example.com.evil.test/ https://shop.example.com/ https://notexample.com/`},
		{`mail me at someone@example.com`, "", `mail me at someone@example.com`},
		{`url(//example.com)`, "", `url(//example-com-p1.test)`},
		{`https://`, "", `https://`},
		{``, "", ``},
	}
	for _, tt := range tests {
		if got := string(RewriteURLs([]byte(tt.in), previewNames, tt.port)); got != tt.want {
			t.Errorf("RewriteURLs(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestHostOnlyCookie(t *testing.T) {
	for in, want := range map[string]string{
		"sid=1; Domain=.example.com; Path=/; Secure": "sid=1; Path=/; Secure",
		"sid=1; domain=example.com":                  "sid=1",
		"sid=1; Path=/":                              "sid=1; Path=/",
	} {
		if got := hostOnlyCookie(in); got != want {
			t.Errorf("hostOnlyCookie(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPreviewRouteValidation(t *testing.T) {
	owner := store.NewID("mig")
	preview := func(names map[string]string, hosts ...string) Route {
		return Route{ID: "preview", Owner: owner, Hosts: hosts, Handler: Handler{Type: HandlePreview, Preview: &Preview{Names: names}}}
	}
	good := preview(previewNames, "example-com-p1.test", "www-example-com-p1.test")
	if err := good.Validate(); err != nil {
		t.Fatalf("a preview of a site's names: %v", err)
	}
	bad := []Route{
		preview(nil, "a.test"),
		preview(map[string]string{"example.com": "p.test"}, "p.test", "q.test"),
		preview(map[string]string{"example.com": "p.test"}, "q.test"),
		preview(map[string]string{"example.com": "p.test", "www.example.com": "p.test"}, "p.test"),
		preview(map[string]string{"*.example.com": "p.test"}, "p.test"),
		preview(map[string]string{"example.com": "example.com"}, "example.com"),
		{ID: "x", Owner: owner, Hosts: []string{"a.test"}, Handler: Handler{Type: HandleRespond, Preview: &Preview{Names: map[string]string{"example.com": "a.test"}}}},
	}
	withRules := preview(map[string]string{"example.com": "p.test"}, "p.test")
	withRules.Headers = []Header{{Name: "X-A", Value: "1"}}
	bad = append(bad, withRules)
	for _, r := range bad {
		if err := r.Validate(); err == nil {
			t.Errorf("Validate(%+v) should fail", r.Handler.Preview)
		}
	}
}

// A preview shows a site as if its own name were asked for, and keeps the
// visitor in the preview: links, redirects and cookies in what the site
// answers point at the preview's names.
func TestPreviewServesTheSiteUnderItsOwnName(t *testing.T) {
	ctx := context.Background()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/old":
			http.Redirect(w, r, "https://www.example.com/new", http.StatusMovedPermanently)
		case "/data.json":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"url":"https:\/\/example.com\/data"}`)
		case "/image.png":
			w.Header().Set("Content-Type", "image/png")
			io.WriteString(w, "https://example.com/ stays in a picture")
		default:
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "1", Domain: "example.com", Path: "/"})
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			// The origin is written without its scheme, which the preview
			// would rewrite on the way back.
			fmt.Fprintf(w, `<p>host=%s origin=%s range=%q</p><a href="https://example.com/about">about</a>%s`,
				r.Host, strings.TrimPrefix(r.Header.Get("Origin"), "https://"), r.Header.Get("Range"), strings.Repeat(" ", 4096))
		}
	}))
	defer backend.Close()

	te := startEdge(t, Options{Dev: true})
	site, migration := store.NewID("site"), store.NewID("mig")
	upstream := []Upstream{{Network: "tcp", Address: strings.TrimPrefix(backend.URL, "http://")}}
	if err := te.admin.SetRoutes(ctx, site, []Route{{ID: "main", Hosts: []string{"example.com", "www.example.com"}, TLS: TLS{Mode: TLSOnDemand, Ask: true},
		Handler: Handler{Type: HandleProxy, Upstreams: upstream}}}); err != nil {
		t.Fatal(err)
	}
	if err := te.admin.SetRoutes(ctx, migration, []Route{{ID: "preview", Hosts: []string{"example-com-p1.test", "www-example-com-p1.test", "gone-p1.test"},
		Handler: Handler{Type: HandlePreview, Preview: &Preview{Names: map[string]string{
			"example.com": "example-com-p1.test", "www.example.com": "www-example-com-p1.test", "gone.example.com": "gone-p1.test",
		}}}}}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	c := te.client(t)

	req, _ := http.NewRequest(http.MethodGet, "https://example-com-p1.test/", nil)
	req.Header.Set("Origin", "https://example-com-p1.test")
	req.Header.Set("Range", "bytes=0-10")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Contains(body, []byte(`host=example.com origin=example.com range=""`)) {
		t.Errorf("the site should be asked as itself, for its whole answer: %s", body[:min(len(body), 200)])
	}
	if !bytes.Contains(body, []byte(`href="https://example-com-p1.test/about"`)) || bytes.Contains(body, []byte("https://example.com/")) {
		t.Errorf("links should point at the preview: %s", body[:min(len(body), 200)])
	}
	if cookie := resp.Header.Get("Set-Cookie"); strings.Contains(strings.ToLower(cookie), "domain=") || !strings.HasPrefix(cookie, "sid=1") {
		t.Errorf("cookies should be kept for the preview's name: %q", cookie)
	}
	if resp.Header.Get("X-Robots-Tag") == "" {
		t.Error("a preview should ask search engines to leave it alone")
	}

	if resp, _ := get(t, c, "https://example-com-p1.test/old"); resp.StatusCode != http.StatusMovedPermanently || resp.Header.Get("Location") != "https://www-example-com-p1.test/new" {
		t.Errorf("a redirect to another of the site's names should stay in the preview: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, b := get(t, c, "https://www-example-com-p1.test/data.json"); b != `{"url":"https:\/\/example-com-p1.test\/data"}` {
		t.Errorf("JSON should be rewritten too: %s", b)
	}
	if _, b := get(t, c, "https://example-com-p1.test/image.png"); b != "https://example.com/ stays in a picture" {
		t.Errorf("binary answers pass as they are: %s", b)
	}
	if resp, _ := get(t, c, "https://gone-p1.test/"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a preview of a name nothing serves = %d", resp.StatusCode)
	}
}

func FuzzRewriteURLs(f *testing.F) {
	for _, seed := range []string{
		`<a href="https://example.com/">`, `https:\/\/www.example.com`, `%2F%2Fexample.com`, `//example.com:80`, `http://`, `////`,
	} {
		f.Add([]byte(seed), "")
	}
	f.Fuzz(func(t *testing.T, text []byte, port string) {
		if len(port) > 5 || strings.ContainsAny(port, "/:%\\") {
			port = ""
		}
		once := RewriteURLs(text, previewNames, port)
		// What was rewritten stands for the preview, which isn't rewritten
		// again.
		if twice := RewriteURLs(once, previewNames, port); !bytes.Equal(once, twice) {
			t.Errorf("rewriting %q again changed it: %q, then %q", text, once, twice)
		}
		if out := RewriteURLs(text, nil, port); !bytes.Equal(out, text) {
			t.Errorf("without names nothing changes: %q became %q", text, out)
		}
	})
}
