package edge

import (
	"context"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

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

	// No access log keeps a name no route serves, so its page has no ID.
	resp, body = ask("http://nowhere.test/", "en")
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "No site here") || !strings.Contains(body, "Racksail") ||
		strings.Contains(body, "nowhere.test") || strings.Contains(body, "@@racksail") || pageIDIn.MatchString(body) {
		t.Errorf("a name no route serves: %d\n%s", resp.StatusCode, body)
	}
}

// pageIDIn finds the ID in a page of Racksail's error template.
var pageIDIn = regexp.MustCompile(`<code>([a-z2-7]{10})</code>`)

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
