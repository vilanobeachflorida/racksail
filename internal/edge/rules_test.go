package edge

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

func TestRulesValidation(t *testing.T) {
	hash, _ := bcrypt.GenerateFromPassword([]byte("secret"), bcrypt.MinCost)
	good := Rules{
		Bots:          &BotPolicy{AI: BotBlock, Other: BotLimit, Limit: 30, UserAgents: BotUserAgents{AI: []string{"Helper-User", "kangaroo bot", "Fetcher/2"}, Search: []string{"FindItBot"}}},
		Access:        []AccessRule{{Path: "/admin", Allow: []string{"10.0.0.0/8", "2001:db8::1"}}},
		WAF:           WAFBlock,
		Maintenance:   &MaintenanceRule{Body: "<p>Back soon</p>", Page: PageSuspended, AllowFrom: []string{"203.0.113.7"}, RetryAfter: 600},
		Answers:       []FixedAnswer{{Path: "/robots.txt", Body: "User-agent: *\nDisallow:"}},
		Redirects:     []RedirectRule{{From: "/old/*", To: "https://example.com{uri}", Code: 302}},
		Rewrites:      []RewriteRule{{From: "/blog/*", To: "/index.php?{query}"}},
		Protected:     []ProtectedPath{{Path: "/staff", Users: []BasicUser{{Username: "jo", Hash: string(hash)}}}},
		Hotlink:       &HotlinkRule{Extensions: []string{"jpg", "png"}, Allow: []string{"*.example.com"}},
		CORS:          &CORSRule{Origins: []string{"https://app.example.com"}, Methods: []string{"GET"}, Credentials: true, MaxAge: 600},
		Cache:         &CacheRule{TTL: time.Minute, BypassCookies: []string{"wordpress_logged_in_"}, Exclude: []string{"/wp-admin"}},
		ErrorPages:    []ErrorPage{{Status: 404, Body: "<h1>Gone</h1>"}},
		ErrorTemplate: "<h1>" + MarkTitle + "</h1>",
	}
	if err := good.Validate(); err != nil {
		t.Fatalf("valid rules refused: %v", err)
	}
	bad := map[string]Rules{
		"bot action":        {Bots: &BotPolicy{AI: "maybe"}},
		"short bot name":    {Bots: &BotPolicy{UserAgents: BotUserAgents{AI: []string{"ab"}}}},
		"bot name on lines": {Bots: &BotPolicy{UserAgents: BotUserAgents{AI: []string{"Helper\nDisallow: /"}}}},
		"bot name spaced":   {Bots: &BotPolicy{UserAgents: BotUserAgents{Other: []string{"Helper "}}}},
		"many bot names":    {Bots: &BotPolicy{UserAgents: BotUserAgents{Search: slices.Repeat([]string{"FindItBot"}, maxBotUserAgents+1)}}},
		"empty access":      {Access: []AccessRule{{Path: "/x"}}},
		"address":           {Access: []AccessRule{{Deny: []string{"not-an-ip"}}}},
		"firewall":          {WAF: "loud"},
		"answer wildcard":   {Answers: []FixedAnswer{{Path: "/*.txt", Body: "x"}}},
		"placeholder":       {Redirects: []RedirectRule{{From: "/a", To: "/b{env.HOME}"}}},
		"stray brace":       {Redirects: []RedirectRule{{From: "/a", To: "/b}"}}},
		"redirect status":   {Redirects: []RedirectRule{{From: "/a", To: "/b", Code: 200}}},
		"rewrite elsewhere": {Rewrites: []RewriteRule{{From: "/a", To: "https://evil.example"}}},
		"plain password":    {Protected: []ProtectedPath{{Path: "/a", Users: []BasicUser{{Username: "jo", Hash: "secret"}}}}},
		"no users":          {Protected: []ProtectedPath{{Path: "/a"}}},
		"file type":         {Hotlink: &HotlinkRule{Extensions: []string{"*.jpg"}}},
		"any with cookies":  {CORS: &CORSRule{Origins: []string{"*"}, Credentials: true}},
		"cache forever":     {Cache: &CacheRule{TTL: 30 * 24 * time.Hour}},
		"error status":      {ErrorPages: []ErrorPage{{Status: 302, Body: "x"}}},
		"climbing path":     {Access: []AccessRule{{Path: "/a/../b", Deny: []string{"10.0.0.1"}}}},
		"page's words":      {Maintenance: &MaintenanceRule{Body: "x", Page: "holiday"}},
		"large template":    {ErrorTemplate: strings.Repeat("x", maxRuleBody+1)},
	}
	for name, r := range bad {
		if err := r.Validate(); err == nil {
			t.Errorf("%s: Validate should refuse %+v", name, r)
		}
	}
	route := Route{ID: "main", Owner: store.NewID("site"), Hosts: []string{"a.test"}, Handler: Handler{Type: HandleRespond}, Rules: &Rules{WAF: "loud"}}
	if err := route.Validate(); err == nil {
		t.Error("a route with bad rules should be refused")
	}
}

func TestClassifyBot(t *testing.T) {
	for ua, want := range map[string]BotClass{
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0 Safari/537.36": BotHuman,
		"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; GPTBot/1.2)":                                  BotAI,
		"Mozilla/5.0 (compatible; PerplexityBot/1.0; +https://perplexity.ai/perplexitybot)":                           BotAI,
		"Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)":                                    BotSearch,
		"Mozilla/5.0 (compatible; bingbot/2.0; +http://www.bing.com/bingbot.htm)":                                     BotSearch,
		"curl/8.5.0": BotOther,
		"":           BotOther,
		"Mozilla/5.0 (compatible; AhrefsBot/7.0; +http://ahrefs.com/robot/)": BotOther,
	} {
		if got := ClassifyBot(ua); got != want {
			t.Errorf("ClassifyBot(%q) = %s, want %s", ua, got, want)
		}
	}
}

// Names a site adds to a class count clients whose user agents hold them,
// whatever the case, before the edge's own lists: one the lists take for a
// person or another class moves to the class it was added to, and the rest
// are told apart as before.
func TestClassifyBotWithAddedNames(t *testing.T) {
	added := BotUserAgents{AI: []string{"HELPER-USER", "ExampleCrawler"}, Search: []string{"FindItBot"}, Other: []string{"googlebot"}}
	for ua, want := range map[string]BotClass{
		"Helper-User/1.0; +helper-user@example.com": BotAI,
		"Mozilla/5.0 AppleWebKit/537.36 (KHTML, like Gecko; compatible; ExampleCrawler/1.0; +https://example.com/bot)": BotAI,
		"Mozilla/5.0 (compatible; FindItBot/3.1)":                                                                     BotSearch,
		"Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)":                                    BotOther,
		"Mozilla/5.0 (compatible; GPTBot/1.2)":                                                                        BotAI,
		"Mozilla/5.0 (compatible; bingbot/2.0; +http://www.bing.com/bingbot.htm)":                                     BotSearch,
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0 Safari/537.36": BotHuman,
		"": BotOther,
	} {
		if got := added.Classify(ua); got != want {
			t.Errorf("Classify(%q) = %s, want %s", ua, got, want)
		}
	}
	if got := (BotUserAgents{}).Classify("Helper-User/1.0"); got != BotHuman {
		t.Errorf("without names added, a client the lists don't know is %s", got)
	}
}

func TestWindowLimiter(t *testing.T) {
	l := newWindowLimiter(2, time.Hour)
	for i := 0; i < 2; i++ {
		if _, ok := l.allow("a"); !ok {
			t.Fatalf("request %d should pass", i)
		}
	}
	if wait, ok := l.allow("a"); ok || wait <= 0 {
		t.Errorf("the third request should wait, got %v %v", wait, ok)
	}
	if _, ok := l.allow("b"); !ok {
		t.Error("another key has its own window")
	}
}

func TestRulesAtTheEdge(t *testing.T) {
	ctx := context.Background()
	hits := 0
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/boom":
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, "stack trace")
		case "/cached":
			hits++
			w.Header().Set("Cache-Control", "public, max-age=60")
			fmt.Fprintf(w, "rendered %d", hits)
		case "/private":
			w.Header().Set("Cache-Control", "private")
			io.WriteString(w, "yours")
		default:
			fmt.Fprintf(w, "backend saw %s?%s", r.URL.Path, r.URL.RawQuery)
		}
	}))
	defer backend.Close()
	hash, _ := bcrypt.GenerateFromPassword([]byte("open sesame"), bcrypt.MinCost)
	te := startEdge(t, Options{Dev: true})
	owner := store.NewID("site")
	rules := &Rules{
		Bots:       &BotPolicy{AI: BotBlock, UserAgents: BotUserAgents{AI: []string{"Helper-User"}}},
		Access:     []AccessRule{{Path: "/intranet", Deny: []string{"127.0.0.0/8", "::1"}}},
		Answers:    []FixedAnswer{{Path: "/robots.txt", Body: "User-agent: GPTBot\nDisallow: /"}},
		Redirects:  []RedirectRule{{From: "/old/*", To: "https://new.test{uri}"}},
		Rewrites:   []RewriteRule{{From: "/pretty/*", To: "/index.php?route={path}"}},
		Protected:  []ProtectedPath{{Path: "/staff", Realm: "Staff", Users: []BasicUser{{Username: "jo", Hash: string(hash)}}}},
		Hotlink:    &HotlinkRule{Extensions: []string{"png"}},
		CORS:       &CORSRule{Origins: []string{"https://app.test"}, Methods: []string{"GET", "POST"}, MaxAge: 600},
		Cache:      &CacheRule{TTL: time.Minute, BypassCookies: []string{"session"}},
		ErrorPages: []ErrorPage{{Status: 500, Body: "<h1>Our fault</h1>"}},
	}
	if err := te.Table().SetRoutes(ctx, owner, []Route{{
		ID: "main", Hosts: []string{"site.test"}, TLS: TLS{Mode: TLSOff}, Rules: rules,
		Handler: Handler{Type: HandleProxy, Upstreams: []Upstream{{Network: "tcp", Address: strings.TrimPrefix(backend.URL, "http://")}}},
	}}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	c := te.client(t)
	do := func(method, path string, header http.Header) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(method, "http://site.test"+path, nil)
		for k, vs := range header {
			req.Header[k] = vs
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}

	if resp, body := do("GET", "/hello", nil); resp.StatusCode != 200 || body != "backend saw /hello?" {
		t.Errorf("plain request: %d %q", resp.StatusCode, body)
	}
	if resp, _ := do("GET", "/", http.Header{"User-Agent": {"GPTBot/1.2"}}); resp.StatusCode != http.StatusForbidden {
		t.Errorf("AI crawlers are blocked: %d", resp.StatusCode)
	}
	if resp, _ := do("GET", "/added", http.Header{"User-Agent": {"Helper-User/1.0; +helper-user@example.com"}}); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a crawler the site adds to the AI class is blocked: %d", resp.StatusCode)
	}
	if resp, _ := do("GET", "/intranet/page", nil); resp.StatusCode != http.StatusForbidden {
		t.Errorf("denied addresses get 403: %d", resp.StatusCode)
	}
	if resp, body := do("GET", "/robots.txt", nil); resp.StatusCode != 200 || !strings.Contains(body, "GPTBot") {
		t.Errorf("robots.txt: %d %q", resp.StatusCode, body)
	}
	if resp, _ := do("GET", "/old/page?x=1", nil); resp.StatusCode != http.StatusMovedPermanently || resp.Header.Get("Location") != "https://new.test/old/page?x=1" {
		t.Errorf("redirect: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, body := do("GET", "/pretty/about", nil); body != "backend saw /index.php?route=%2Fpretty%2Fabout" {
		t.Errorf("rewrite: %q", body)
	}
	if resp, _ := do("GET", "/staff/list", nil); resp.StatusCode != http.StatusUnauthorized || !strings.Contains(resp.Header.Get("WWW-Authenticate"), "Staff") {
		t.Errorf("protected path without a password: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
	req, _ := http.NewRequest("GET", "http://site.test/staff/list", nil)
	req.SetBasicAuth("jo", "open sesame")
	if resp, err := c.Do(req); err != nil || resp.StatusCode != 200 {
		t.Errorf("protected path with the password: %v %v", resp, err)
	} else {
		resp.Body.Close()
	}
	if resp, _ := do("GET", "/logo.png", http.Header{"Referer": {"https://thief.test/page"}}); resp.StatusCode != http.StatusForbidden {
		t.Errorf("hotlinked file: %d", resp.StatusCode)
	}
	if resp, _ := do("GET", "/logo.png", http.Header{"Referer": {"http://site.test/page"}}); resp.StatusCode != 200 {
		t.Errorf("the site's own pages may embed it: %d", resp.StatusCode)
	}
	if resp, _ := do("GET", "/logo.png", nil); resp.StatusCode != 200 {
		t.Errorf("opening the file directly: %d", resp.StatusCode)
	}
	if resp, _ := do("OPTIONS", "/api", http.Header{"Origin": {"https://app.test"}, "Access-Control-Request-Method": {"POST"}}); resp.StatusCode != http.StatusNoContent ||
		resp.Header.Get("Access-Control-Allow-Origin") != "https://app.test" || resp.Header.Get("Access-Control-Max-Age") != "600" {
		t.Errorf("preflight: %d %v", resp.StatusCode, resp.Header)
	}
	if resp, _ := do("GET", "/api", http.Header{"Origin": {"https://app.test"}}); resp.Header.Get("Access-Control-Allow-Origin") != "https://app.test" {
		t.Errorf("CORS header on an answer: %v", resp.Header)
	}
	if resp, _ := do("GET", "/api", http.Header{"Origin": {"https://other.test"}}); resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("an origin not allowed gets no CORS header: %v", resp.Header)
	}
	if resp, body := do("GET", "/boom", nil); resp.StatusCode != 500 || body != "<h1>Our fault</h1>" {
		t.Errorf("error page: %d %q", resp.StatusCode, body)
	}

	_, first := do("GET", "/cached", nil)
	resp, second := do("GET", "/cached", nil)
	if first != "rendered 1" || second != "rendered 1" || resp.Header.Get("X-Cache") != "HIT" {
		t.Errorf("cache: %q then %q (%s)", first, second, resp.Header.Get("X-Cache"))
	}
	if _, body := do("GET", "/cached", http.Header{"Cookie": {"session=abc"}}); body != "rendered 2" {
		t.Errorf("signed-in visitors bypass the cache: %q", body)
	}
	do("GET", "/private", nil)
	if resp, _ := do("GET", "/private", nil); resp.Header.Get("X-Cache") == "HIT" {
		t.Error("private answers are never cached")
	}
	if n, err := te.admin.PurgeCache(ctx, owner, []string{"/cached"}); err != nil || n != 1 {
		t.Errorf("purge: %d, %v", n, err)
	}
	if _, body := do("GET", "/cached", nil); body != "rendered 3" {
		t.Errorf("after the purge the application answers again: %q", body)
	}

	entries, err := te.admin.AccessLog(ctx, owner, AccessQuery{Grep: "robots"})
	if err != nil || len(entries) != 1 || entries[0].Status != 200 || entries[0].Route != "main" {
		t.Fatalf("access log: %+v, %v", entries, err)
	}
	blocked, err := te.admin.AccessLog(ctx, owner, AccessQuery{Errors: true, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var sawBot, sawAdded bool
	for _, e := range blocked {
		if e.Bot == string(BotAI) && e.Status == http.StatusForbidden {
			sawBot = true
		}
		if e.Path == "/added" {
			sawAdded = e.Bot == string(BotAI)
		}
		if e.Status < 400 {
			t.Errorf("only errors were asked for: %+v", e)
		}
	}
	if !sawBot {
		t.Errorf("the blocked crawler is in the log: %+v", blocked)
	}
	if !sawAdded {
		t.Errorf("the crawler the site added is in the log in the AI class: %+v", blocked)
	}
}

func TestMaintenanceAndFirewall(t *testing.T) {
	ctx := context.Background()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "app") }))
	defer backend.Close()
	te := startEdge(t, Options{Dev: true})
	up := []Upstream{{Network: "tcp", Address: strings.TrimPrefix(backend.URL, "http://")}}
	if err := te.Table().SetRoutes(ctx, store.NewID("site"), []Route{
		{ID: "down", Hosts: []string{"down.test"}, TLS: TLS{Mode: TLSOff}, Handler: Handler{Type: HandleProxy, Upstreams: up},
			Rules: &Rules{Maintenance: &MaintenanceRule{Body: "<p>Back {soon}</p>", RetryAfter: 300}}},
		{ID: "staff", Hosts: []string{"staff.test"}, TLS: TLS{Mode: TLSOff}, Handler: Handler{Type: HandleProxy, Upstreams: up},
			Rules: &Rules{Maintenance: &MaintenanceRule{Body: "down", AllowFrom: []string{"127.0.0.1", "::1"}}}},
		{ID: "guarded", Hosts: []string{"guarded.test"}, TLS: TLS{Mode: TLSOff}, Handler: Handler{Type: HandleProxy, Upstreams: up},
			Rules: &Rules{WAF: WAFBlock}},
		{ID: "watched", Hosts: []string{"watched.test"}, TLS: TLS{Mode: TLSOff}, Handler: Handler{Type: HandleProxy, Upstreams: up},
			Rules: &Rules{WAF: WAFDetect}},
	}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	c := te.client(t)
	resp, body := get(t, c, "http://down.test/")
	if resp.StatusCode != http.StatusServiceUnavailable || body != "<p>Back {soon}</p>" || resp.Header.Get("Retry-After") != "300" {
		t.Errorf("maintenance: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	if resp, body := get(t, c, "http://staff.test/"); resp.StatusCode != 200 || body != "app" {
		t.Errorf("allowed addresses get through maintenance: %d %q", resp.StatusCode, body)
	}
	attack := "/?id=1%27%20OR%20%271%27%3D%271%27%20UNION%20SELECT%20password%20FROM%20users--"
	if resp, _ := get(t, c, "http://guarded.test"+attack); resp.StatusCode != http.StatusForbidden {
		t.Errorf("the firewall in block mode refuses an injection: %d", resp.StatusCode)
	}
	if resp, body := get(t, c, "http://guarded.test/ordinary?page=2"); resp.StatusCode != 200 || body != "app" {
		t.Errorf("ordinary requests pass the firewall: %d %q", resp.StatusCode, body)
	}
	if resp, _ := get(t, c, "http://watched.test"+attack); resp.StatusCode != 200 {
		t.Errorf("detect mode only logs: %d", resp.StatusCode)
	}
	entries, err := te.AccessLog(store.ID(""), AccessQuery{})
	if err == nil || entries != nil {
		t.Error("reading the log of no owner should fail")
	}
}
