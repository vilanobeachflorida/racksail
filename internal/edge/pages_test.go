package edge

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// The edge's own pages are in the visitor's language and the look of the
// route they answer for: a site's maintenance page with its marks filled
// in, its error template for what goes wrong, and Racksail's own where no
// route answers, which doesn't repeat the name asked for.
func TestPagesInTheVisitorsLanguageAndTheRoutesLook(t *testing.T) {
	german, err := loadMessages(fstest.MapFS{
		"messages/en.json": {Data: mustRead(t, "messages/en.json")},
		"messages/de.json": {Data: []byte(`{"edge.page.maintenance.title": "Bald zurück", "edge.page.not_found.title": "Nicht gefunden"}`)},
		"messages/ar.json": {Data: []byte(`{"edge.page.not_found.title": "غير موجود"}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	saved := pageMessages
	pageMessages = func() (*i18n.Catalog, error) { return german, nil }
	t.Cleanup(func() { pageMessages = saved })

	look, err := ErrorTemplate(&theme.Package{Theme: theme.Default()}, "Acme Hosting")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(look, MarkTitle) || !strings.Contains(look, MarkLang) || !strings.Contains(look, "Acme Hosting") {
		t.Fatalf("the error template lost its marks or brand:\n%s", look)
	}
	ctx := context.Background()
	te := startEdge(t, Options{Dev: true})
	owner := store.NewID("site")
	maintenance := "<html lang=\"" + MarkLang + "\"><h1>" + MarkTitle + "</h1><p>Moving to a new host.</p></html>"
	if err := te.Table().SetRoutes(ctx, owner, []Route{
		{ID: "down", Hosts: []string{"down.test"}, TLS: TLS{Mode: TLSOff}, Handler: Handler{Type: HandleRespond, Body: "up"},
			Rules: &Rules{Maintenance: &MaintenanceRule{Body: maintenance, RetryAfter: 60}}},
		{ID: "files", Hosts: []string{"files.test"}, TLS: TLS{Mode: TLSOff}, Handler: Handler{Type: HandleStatic, Root: t.TempDir()},
			Rules: &Rules{ErrorTemplate: look}},
	}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	c := te.client(t)
	ask := func(url, lang string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, url, nil)
		req.Header.Set("Accept-Language", lang)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, string(b)
	}

	resp, body := ask("http://down.test/", "de-DE,de;q=0.9,en;q=0.5")
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "60" || resp.Header.Get("Content-Language") != "de" ||
		body != `<html lang="de"><h1>Bald zurück</h1><p>Moving to a new host.</p></html>` {
		t.Errorf("the maintenance page in German: %d %v\n%s", resp.StatusCode, resp.Header, body)
	}
	if _, body := ask("http://down.test/", "fr"); !strings.Contains(body, "<h1>Back soon</h1>") || !strings.Contains(body, `lang="en"`) {
		t.Errorf("a language without words falls back to English:\n%s", body)
	}
	// A page that shows no ID keeps none in the access log either.
	if visits := logged(t, te, owner, "down.test", 2); slices.ContainsFunc(visits, func(e AccessEntry) bool { return e.Page != "" }) {
		t.Errorf("the maintenance page's visits: %+v", visits)
	}

	resp, body = ask("http://files.test/missing", "de")
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "Nicht gefunden") || !strings.Contains(body, "Acme Hosting") ||
		!strings.Contains(body, "There&#39;s nothing at this address.") || !strings.Contains(body, "files.test") || strings.Contains(body, "@@racksail") {
		t.Errorf("a missing file in the route's look: %d\n%s", resp.StatusCode, body)
	}
	// The page's ID is in the site's access log, where its owner finds it.
	id := pageIDIn.FindStringSubmatch(body)
	if id == nil {
		t.Fatalf("the page shows no ID:\n%s", body)
	}
	if entries := logged(t, te, owner, id[1], 1); len(entries) != 1 || entries[0].Path != "/missing" || entries[0].Page != id[1] {
		t.Errorf("the access log for the page %s: %+v", id[1], entries)
	}

	if _, body := ask("http://files.test/missing", "ar"); !strings.Contains(body, `lang="ar" dir="rtl"`) || !strings.Contains(body, "غير موجود") {
		t.Errorf("a page in a language written right to left:\n%s", body)
	}

	// No access log keeps a name no route serves, so its page has no ID,
	// and it names no site; nothing is left standing between the two.
	resp, body = ask("http://nowhere.test/", "en")
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "No site here") || !strings.Contains(body, "Racksail") ||
		strings.Contains(body, "nowhere.test") || strings.Contains(body, "@@racksail") || pageIDIn.MatchString(body) ||
		strings.Contains(pageStyles.ReplaceAllString(body, ""), "·") {
		t.Errorf("a name no route serves: %d\n%s", resp.StatusCode, body)
	}
}

// pageIDIn finds the ID in a page of Racksail's error template.
var pageIDIn = regexp.MustCompile(`<code>([a-z2-7]{10})</code>`)

// pageStyles finds a page's style elements, which visitors don't read.
var pageStyles = regexp.MustCompile(`(?s)<style>.*?</style>`)

// logged waits for at least n entries of an owner's access log that grep
// finds, as the edge logs a request once it has answered it.
func logged(t *testing.T, te *testEdge, owner store.ID, grep string, n int) []AccessEntry {
	t.Helper()
	var entries []AccessEntry
	for deadline := time.Now().Add(5 * time.Second); len(entries) < n && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		var err error
		if entries, err = te.AccessLog(owner, AccessQuery{Grep: grep}); err != nil {
			t.Fatal(err)
		}
	}
	return entries
}

func mustRead(t *testing.T, name string) []byte {
	t.Helper()
	data, err := messageFiles.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// Every page has its words in English, and a translation holds only keys
// English has, so one that names a page the edge doesn't answer with, or
// a misspelt key, is left out rather than shown.
func TestPagesHaveTheirWords(t *testing.T) {
	words, err := Messages()
	if err != nil {
		t.Fatal(err)
	}
	for _, page := range []string{
		PageNoSite, PageNoPreview, PageMisconfigured, PageNotFound, PageForbidden, PageUnavailable, PageError,
		PageBadRequest, PagePassword, PageMethod, PageTooLarge,
		PageBots, PageRateLimited, PageFirewall, PageAddress, PageHotlink, PageMaintenance, PageSuspended,
	} {
		for _, part := range []string{"title", "message"} {
			key := "edge.page." + page + "." + part
			if got := words.Message(i18n.English, key, nil); got == key || got == "" {
				t.Errorf("%s has no words", key)
			}
		}
	}

	c, err := loadMessages(fstest.MapFS{
		"messages/en.json": {Data: mustRead(t, "messages/en.json")},
		"messages/fr.json": {Data: []byte(`{"edge.page.not_found.title": "Introuvable", "edge.page.not_fund.title": "Introuvable"}`)},
		"messages/de.json": {Data: []byte(`{"edge.page.not_found.title": "Nicht gefunden"}`)},
	})
	if err == nil || !strings.Contains(err.Error(), "edge.page.not_fund.title") {
		t.Errorf("a translation with a key English doesn't have: %v", err)
	}
	if got := c.Locales(); !slices.Equal(got, []i18n.Locale{"de", i18n.English}) {
		t.Errorf("the catalog has %v, not German and English alone", got)
	}
}

// A route's handler that fails gets a page that names the problem, from
// its status, and says what to do: a request ID to give whoever runs the
// site where the page shows one, and nothing about an ID where it doesn't.
func TestFailedRequestsSayWhatWentWrong(t *testing.T) {
	for status, want := range map[int]string{
		http.StatusBadRequest: PageBadRequest, http.StatusUnauthorized: PagePassword, http.StatusForbidden: PageForbidden,
		http.StatusNotFound: PageNotFound, http.StatusGone: PageNotFound, http.StatusMethodNotAllowed: PageMethod,
		http.StatusRequestEntityTooLarge: PageTooLarge, http.StatusTooManyRequests: PageRateLimited,
		http.StatusConflict: PageBadRequest, http.StatusInternalServerError: PageError, http.StatusBadGateway: PageUnavailable,
		http.StatusServiceUnavailable: PageUnavailable, http.StatusGatewayTimeout: PageUnavailable, http.StatusInsufficientStorage: PageError,
	} {
		if got := pageFor(status); got != want {
			t.Errorf("%d gets the %s page, not %s", status, got, want)
		}
	}

	hash, _ := bcrypt.GenerateFromPassword([]byte("secret"), bcrypt.MinCost)
	look, err := ErrorTemplate(&theme.Package{Theme: theme.Default()}, "Acme Hosting")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	te := startEdge(t, Options{Dev: true})
	owner := store.NewID("site")
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "thanks.html"), []byte("<p>Thanks</p>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := te.Table().SetRoutes(ctx, owner, []Route{
		{ID: "files", Hosts: []string{"files.test"}, TLS: TLS{Mode: TLSOff}, Handler: Handler{Type: HandleStatic, Root: root},
			Rules: &Rules{ErrorTemplate: look, Protected: []ProtectedPath{{Path: "/staff", Users: []BasicUser{{Username: "jo", Hash: string(hash)}}}}}},
	}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	c := te.client(t)
	ask := func(method, url string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(method, url, strings.NewReader("name=jo"))
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	const quote = "give whoever runs the site the request ID on this page"
	// A form sent to a page that is only a file.
	resp, body := ask(http.MethodPost, "http://files.test/thanks.html")
	if resp.StatusCode != http.StatusMethodNotAllowed || !strings.Contains(body, "This address can&#39;t take what was sent") ||
		!strings.Contains(body, "If a form on the site brought you here, "+quote) || !pageIDIn.MatchString(body) {
		t.Errorf("a form sent to a file: %d\n%s", resp.StatusCode, body)
	}
	// A password dialog closed without signing in.
	resp, body = ask(http.MethodGet, "http://files.test/staff/")
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") == "" ||
		!strings.Contains(body, "This page needs a password") || strings.Contains(body, quote) {
		t.Errorf("a page behind a password: %d %v\n%s", resp.StatusCode, resp.Header, body)
	}

	// A look without the request ID gives the page no ID to quote, so its
	// words don't ask for one.
	const bare = "<html lang=\"" + MarkLang + "\"><h1>" + MarkTitle + "</h1><p>" + MarkMessage + "</p></html>"
	r, _ := http.NewRequest(http.MethodGet, "http://files.test/", nil)
	if page, _ := fillPage(bare, r, http.StatusInternalServerError, PageError, ""); !strings.Contains(page, "The site ran into an error") ||
		!strings.Contains(page, "Try again in a moment.</p>") {
		t.Errorf("an error page without an ID:\n%s", page)
	}
	if page, _ := fillPage(look, r, http.StatusInternalServerError, PageError, "k3j2h4g5f6"); !strings.Contains(page, "Try again in a moment. If it keeps happening, "+quote+".") {
		t.Errorf("an error page with an ID:\n%s", page)
	}
}

// Routes without an error template of their own, such as the panel's and
// what the panel publishes, and names no route serves, wear the look the
// panel sets for the server, rules that refuse a request included, and
// the edge keeps it across a restart. A route with its own template keeps
// it, the routing table says what the panel sent, and an empty look is
// Racksail's again.
func TestTheServersLookForRoutesWithoutTheirOwn(t *testing.T) {
	ctx := context.Background()
	server, err := ErrorTemplate(&theme.Package{Theme: theme.Default()}, "Server Brand")
	if err != nil {
		t.Fatal(err)
	}
	host, err := ErrorTemplate(&theme.Package{Theme: theme.Default()}, "Reseller Brand")
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(shortTemp(t), "state")
	te := startEdge(t, Options{Dev: true, StateDir: state})
	owner := store.NewID("site")
	if err := te.Table().SetRoutes(ctx, owner, []Route{
		{ID: "bare", Hosts: []string{"bare.test"}, TLS: TLS{Mode: TLSOff}, Handler: Handler{Type: HandleStatic, Root: t.TempDir()}},
		{ID: "ruled", Hosts: []string{"ruled.test"}, TLS: TLS{Mode: TLSOff}, Handler: Handler{Type: HandleRespond, Body: "up"},
			Rules: &Rules{Access: []AccessRule{{Deny: []string{"127.0.0.0/8", "::1/128"}}}}},
		{ID: "own", Hosts: []string{"own.test"}, TLS: TLS{Mode: TLSOff}, Handler: Handler{Type: HandleStatic, Root: t.TempDir()},
			Rules: &Rules{ErrorTemplate: host}},
	}); err != nil {
		t.Fatal(err)
	}
	te.waitRunning(t, true)
	get := func(te *testEdge, url string) (int, string) {
		t.Helper()
		resp, err := te.client(t).Get(url)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(b)
	}
	wears := func(te *testEdge, url string, status int, brand string, words ...string) {
		t.Helper()
		code, body := get(te, url)
		if code != status || !strings.Contains(body, brand) || strings.Contains(body, "@@racksail") {
			t.Errorf("%s = %d in a look other than %s's:\n%s", url, code, brand, body)
		}
		for _, w := range words {
			if !strings.Contains(body, w) {
				t.Errorf("%s doesn't say %q:\n%s", url, w, body)
			}
		}
		for _, other := range []string{"Server Brand", "Reseller Brand", "Racksail"} {
			if other != brand && strings.Contains(body, other) {
				t.Errorf("%s wears %s's look along with %s's:\n%s", url, other, brand, body)
			}
		}
	}
	wears(te, "http://bare.test/missing", http.StatusNotFound, "Racksail", "Not found")
	wears(te, "http://ruled.test/", http.StatusForbidden, "Racksail", "Your address can&#39;t open this page.")

	if err := te.admin.SetLook(ctx, server); err != nil {
		t.Fatal(err)
	}
	wears(te, "http://bare.test/missing", http.StatusNotFound, "Server Brand", "Not found")
	wears(te, "http://nowhere.test/", http.StatusNotFound, "Server Brand", "No site here")
	wears(te, "http://ruled.test/", http.StatusForbidden, "Server Brand", "Your address can&#39;t open this page.")
	wears(te, "http://own.test/missing", http.StatusNotFound, "Reseller Brand", "Not found")
	routes, err := te.admin.Routes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range routes {
		if (r.ID == "bare" && r.Rules != nil) || (r.ID == "ruled" && r.Rules.ErrorTemplate != "") {
			t.Errorf("the routing table lists the look in route %s: %+v", r.ID, r.Rules)
		}
	}
	if err := te.admin.SetLook(ctx, strings.Repeat("x", MaxPage+1)); err == nil {
		t.Error("a look larger than a page was taken")
	}
	if err := te.Table().SetLook(ctx, "\xff\xfe"); err == nil {
		t.Error("a look that isn't UTF-8 was taken")
	}

	te.stop()
	again := startEdge(t, Options{Dev: true, StateDir: state})
	// The edge runs once it has restored its routes, after the look.
	again.waitRunning(t, true)
	if again.Table().Look() != server {
		t.Fatal("the edge lost the server's look across a restart")
	}
	wears(again, "http://bare.test/missing", http.StatusNotFound, "Server Brand", "Not found")

	// The panel's look set before the edge ran wins over the one it kept.
	again.stop()
	early := startEdge(t, Options{Dev: true, StateDir: state}, func(e *Edge) {
		if err := e.Table().SetLook(ctx, ""); err != nil {
			t.Fatal(err)
		}
	})
	early.waitRunning(t, true)
	wears(early, "http://bare.test/missing", http.StatusNotFound, "Racksail", "Not found")
	wears(early, "http://ruled.test/", http.StatusForbidden, "Racksail", "Your address can&#39;t open this page.")
	early.stop()
	if _, err := os.Stat(filepath.Join(state, lookFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Racksail's look leaves no file behind: %v", err)
	}

	// A kept look that can't be read doesn't keep the sites from coming
	// back, in Racksail's look.
	if err := os.WriteFile(filepath.Join(state, lookFile), []byte("{not json"), 0o640); err != nil {
		t.Fatal(err)
	}
	broken := startEdge(t, Options{Dev: true, StateDir: state})
	broken.waitRunning(t, true)
	if broken.Table().Look() != "" {
		t.Errorf("the edge took a look it couldn't read: %q", broken.Table().Look())
	}
	wears(broken, "http://bare.test/missing", http.StatusNotFound, "Racksail", "Not found")
}
