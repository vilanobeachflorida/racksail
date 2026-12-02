package browser

import (
	"encoding/json"
	"html"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/installer"
)

// german is a translation of some of the browser mode's words, for the
// tests.
var german = map[string]string{
	"installer.page.code_intro":    "Geben Sie den Code ein, den die Konsole des Servers zeigt.",
	"installer.page.sign_in_first": "Melden Sie sich mit dem Code an, den die Konsole des Servers zeigt.",
	"installer.page.row_language":  "Sprache",
	"installer.password.short":     "verwenden Sie mindestens {min} Zeichen",
	"installer.account.weak":       "Wählen Sie ein stärkeres Passwort: {problem}.",
	"installer.browser.signed_in":  "Ein Browser unter {address} hat sich angemeldet.",
	"installer.keyboard.de":        "Deutsch",
}

// pageWords are the words a page's script was sent.
func pageWords(t *testing.T, page string) map[string]string {
	t.Helper()
	_, rest, ok := strings.Cut(page, "const words = ")
	if !ok {
		t.Fatal("the page's script has no words")
	}
	data, _, _ := strings.Cut(rest, ";\n")
	var words map[string]string
	if err := json.Unmarshal([]byte(data), &words); err != nil {
		t.Fatalf("the page's words %q: %v", data, err)
	}
	return words
}

// The page and its answers speak the browser's language, what the console
// is told speaks the console's, and the installed system gets the language
// the page chose, else the console's.
func TestThePageSpeaksTheBrowsersLanguage(t *testing.T) {
	installer.Messages().Add("de", german)
	for k := range german {
		if installer.WordsFor("").T(k) == k {
			t.Fatalf("the test's translation has %s, which English doesn't", k)
		}
	}
	s := newServer(t, newEnv(t))
	s.Locale = "de-DE"
	h := s.Handler()
	alice := &client{t: t, h: h, addr: "192.0.2.50", lang: "en-US,en;q=0.9"}
	bob := &client{t: t, h: h, addr: "192.0.2.51", lang: "fr;q=0.2, de-CH, de;q=0.9"}

	page := alice.do("GET", "/", "", "").Body.String()
	if !strings.Contains(page, `<html lang="en" dir="ltr">`) || !strings.Contains(html.UnescapeString(page), "Type the code the server's console shows") {
		t.Errorf("the English page:\n%s", page)
	}
	page = bob.do("GET", "/", "", "").Body.String()
	if !strings.Contains(page, `<html lang="de" dir="ltr">`) || !strings.Contains(page, german["installer.page.code_intro"]) {
		t.Errorf("the German page:\n%s", page)
	}

	var problem map[string]string
	if code := bob.json("GET", "/api/machine", nil, &problem); code != http.StatusUnauthorized || problem["error"] != german["installer.page.sign_in_first"] {
		t.Errorf("signed out, in German = %d %v", code, problem)
	}
	if code := alice.json("GET", "/api/machine", nil, &problem); code != http.StatusUnauthorized || problem["error"] != "Sign in with the code the server's console shows." {
		t.Errorf("signed out, in English = %d %v", code, problem)
	}

	bob.signIn(s.Code())
	select {
	case line := <-s.Updates():
		if line != "Ein Browser unter 192.0.2.51 hat sich angemeldet." {
			t.Errorf("the console was told %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the console wasn't told of the sign-in")
	}
	page = bob.do("GET", "/", "", "").Body.String()
	if w := pageWords(t, page); w["installer.page.row_language"] != "Sprache" || w["installer.page.row_admin"] != "Admin" {
		t.Errorf("the German page's script has %q and %q", w["installer.page.row_language"], w["installer.page.row_admin"])
	}
	// The installed system's language is the console's to begin with, and
	// the layouts are named in the browser's.
	if !strings.Contains(page, `<option value="de-DE" selected>Deutsch</option>`) || !strings.Contains(page, `<option value="de">Deutsch</option>`) {
		t.Errorf("the German page's choices:\n%s", page)
	}
	// An English browser gets the page's words in English.
	if w := pageWords(t, (&client{t: t, h: h, addr: "192.0.2.51", lang: "en", cookie: bob.cookie}).do("GET", "/", "", "").Body.String()); w["installer.page.row_language"] != "Language" {
		t.Errorf("the English page's script has %q", w["installer.page.row_language"])
	}
	var strength map[string]any
	bob.json("POST", "/api/strength", map[string]string{"password": "short"}, &strength)
	if strength["problem"] != "verwenden Sie mindestens 10 Zeichen" {
		t.Errorf("strength = %v", strength)
	}
	var m machineView
	bob.json("GET", "/api/machine", nil, &m)
	weak := installRequest(m.Disks[0].Path)
	weak.Account.Password = "short"
	if code := bob.json("POST", "/api/review", weak, &problem); code != http.StatusUnprocessableEntity || problem["error"] != "Wählen Sie ein stärkeres Passwort: verwenden Sie mindestens 10 Zeichen." {
		t.Errorf("a weak password's review = %d %v", code, problem)
	}

	words := installer.WordsFor("de")
	for locale, want := range map[string]string{"fr-FR": "fr-FR", "": "de-DE", "xx-YY": "de-DE"} {
		req := installRequest(m.Disks[0].Path)
		req.Locale = locale
		a, err := s.answersFor(words, req)
		if err != nil || a.Locale != want {
			t.Errorf("the page chose %q: the installed system's language = %v, %v", locale, a, err)
		}
	}
	s.Locale = ""
	if a, err := s.answersFor(words, installRequest(m.Disks[0].Path)); err != nil || a.Locale != "en-US" {
		t.Errorf("without a choice, the installed system's language = %v, %v", a, err)
	}
}
