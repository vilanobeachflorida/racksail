package publishing

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"go.yaml.in/yaml/v3"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// Every message the sign-in pages say is in the English catalog, and the
// catalog holds nothing else.
func TestSignInMessages(t *testing.T) {
	c, err := Messages()
	if err != nil {
		t.Fatal(err)
	}
	english, err := os.ReadFile("messages/en.json")
	if err != nil {
		t.Fatal(err)
	}
	var have map[string]string
	if err := json.Unmarshal(english, &have); err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	key := regexp.MustCompile(`"(edge\.signin\.[a-z_.]+)"`)
	for _, file := range []string{"signin.go", "pages.go"} {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range key.FindAllStringSubmatch(string(src), -1) {
			used[m[1]] = true
			if _, ok := have[m[1]]; !ok {
				t.Errorf("%s says %s, which messages/en.json doesn't have", file, m[1])
			}
		}
	}
	for k := range have {
		if !used[k] {
			t.Errorf("messages/en.json has %s, which nothing says", k)
		}
		if got := c.Message(i18n.English, k, map[string]any{"host": "media.example.org"}); got == "" || got == k {
			t.Errorf("%s reads as %q", k, got)
		}
	}
}

// A translation with words English doesn't have is left out, and said so.
func TestSignInTranslationsAreChecked(t *testing.T) {
	files := fstest.MapFS{
		"messages/en.json":    {Data: []byte(`{"edge.signin.continue": "Continue"}`)},
		"messages/de.json":    {Data: []byte(`{"edge.signin.continue": "Weiter"}`)},
		"messages/fr.json":    {Data: []byte(`{"edge.signin.continuer": "Continuer"}`)},
		"messages/xx_YY.json": {Data: []byte(`{}`)},
	}
	c, err := loadMessages(files)
	if err == nil || !strings.Contains(err.Error(), "fr.json has edge.signin.continuer") || !strings.Contains(err.Error(), "xx_YY.json isn't named after a locale") {
		t.Errorf("checking the translations = %v", err)
	}
	if got := c.Locales(); !slices.Equal(got, []i18n.Locale{"de", "en"}) {
		t.Errorf("languages = %v", got)
	}
}

// The pages people see while signing in speak their browser's language,
// and wear the theme of whoever hosts what the publication belongs to.
func TestSignInPagesSpeakAndDress(t *testing.T) {
	e := newSignInEnv(t, "")
	// Someone not signed in at a script's request is told to sign in.
	refused := func(accept string) *http.Response {
		t.Helper()
		b := &browser{}
		req := overSocket(newCheck(e))
		req.Header.Set("X-Forwarded-Method", http.MethodPost)
		if accept != "" {
			req.Header.Set("Accept-Language", accept)
		}
		resp := serve(e.panel, req)
		b.keep("media.example.org", resp)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("a script's request without a sign-in = %d", resp.StatusCode)
		}
		return resp
	}
	resp := refused("")
	body := readBody(t, resp)
	if !strings.Contains(body, "<h1>Sign in first</h1>") || !strings.Contains(body, `lang="en"`) || !strings.Contains(body, "Racksail") ||
		!strings.Contains(body, "media.example.org") || resp.Header.Get("Content-Language") != "en" {
		t.Errorf("the page in Racksail's own look:\n%s", body)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") {
		t.Errorf("the page's policy = %q", csp)
	}

	// The browser's language, where there is a translation.
	c, err := loadMessages(fstest.MapFS{
		"messages/en.json": {Data: mustRead(t, "messages/en.json")},
		"messages/de.json": {Data: []byte(`{"edge.signin.sign_in_first.title": "Zuerst anmelden", "edge.signin.sign_in_first": "Melde dich am Panel an."}`)},
		"messages/ar.json": {Data: []byte(`{"edge.signin.sign_in_first.title": "سجّل الدخول أولاً"}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	e.service.catalog = c
	if body := readBody(t, refused("de-DE,de;q=0.9,en;q=0.5")); !strings.Contains(body, "<h1>Zuerst anmelden</h1>") || !strings.Contains(body, `lang="de"`) {
		t.Errorf("the page in German:\n%s", body)
	}
	if body := readBody(t, refused("ar")); !strings.Contains(body, `dir="rtl"`) {
		t.Errorf("the page in Arabic runs left to right:\n%s", body)
	}

	// The server's theme, with its name.
	data, err := os.ReadFile("../../../catalog/themes/compact/theme.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var raw any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	spec, _ := json.Marshal(themes.ThemeSpec{Theme: mustMarshal(t, raw), BrandName: "Acme Hosting"})
	e.MustApply(t, changeset.Request{Title: "Brand the server", Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: themes.Kind.Name(), Scope: store.ServerScope(), Spec: spec}}})
	if body := readBody(t, refused("")); !strings.Contains(body, "Acme Hosting") || strings.Contains(body, "Racksail") || !strings.Contains(body, "#0062CC") {
		t.Errorf("the page in the server's theme:\n%s", body)
	}
}

func newCheck(e *signInEnv) *http.Request {
	req, _ := http.NewRequest(http.MethodGet, "http://panel"+CheckPrefix+string(e.pub.ID), nil)
	req.Host = "media.example.org"
	req.Header.Set("X-Forwarded-Uri", "/")
	return req
}

func serve(h http.Handler, req *http.Request) *http.Response {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Result()
}

func mustRead(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustMarshal(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
