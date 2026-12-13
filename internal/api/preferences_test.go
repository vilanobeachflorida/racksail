package api

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// What a person chooses in the panel follows them to every browser they
// sign in on, how it looks and how it works for them, with the language of
// their profile.
func TestPreferencesFollowThePerson(t *testing.T) {
	s := newStack(t, RateLimit{})
	b := s.setUp()
	prefs := map[string]any{
		"mode": "dark", "density": "compact", "timeZone": "America/Argentina/Buenos_Aires", "hourCycle": "h23",
		"letterShortcuts": false, "rememberRecent": true,
	}
	if resp := b.do("PUT", "/api/v1/session/preferences", prefs, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("keeping preferences = %d %s", resp.StatusCode, bodyOf(resp))
	}
	if resp := b.do("POST", "/api/v1/session/step-up", map[string]any{"password": testPassword}, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("step-up = %d %s", resp.StatusCode, bodyOf(resp))
	}
	if resp := b.do("PUT", "/api/v1/me", map[string]any{"name": "Ada", "locale": "pt-BR"}, nil); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("changing the profile = %d %s", resp.StatusCode, bodyOf(resp))
	}

	other := s.browser()
	if resp := other.do("POST", "/api/v1/auth/sign-in", map[string]any{"username": "ada", "password": testPassword}, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("sign-in = %d %s", resp.StatusCode, bodyOf(resp))
	}
	var session Session
	other.do("GET", "/api/v1/session", nil, &session)
	p := session.Preferences
	if p == nil || p.Mode != "dark" || p.Density != "compact" || p.Contrast != "" || p.TimeZone != "America/Argentina/Buenos_Aires" ||
		p.HourCycle != "h23" || p.LetterShortcuts == nil || *p.LetterShortcuts || p.RememberRecent == nil || !*p.RememberRecent {
		t.Errorf("preferences in another browser = %+v", p)
	}
	if session.User.Locale != "pt-BR" {
		t.Errorf("language in another browser = %q", session.User.Locale)
	}

	// A new set replaces the one before, and what's left out goes back to
	// the UI's defaults.
	if resp := other.do("PUT", "/api/v1/session/preferences", map[string]any{"mode": "light"}, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("keeping preferences = %d %s", resp.StatusCode, bodyOf(resp))
	}
	var after Session
	b.do("GET", "/api/v1/session", nil, &after)
	if p := after.Preferences; p == nil || p.Mode != "light" || p.Density != "" || p.TimeZone != "" || p.LetterShortcuts != nil {
		t.Errorf("preferences after another browser's change = %+v", p)
	}

	// Values the UI has no use for are refused, and nothing changes.
	for _, bad := range []map[string]any{
		{"hourCycle": "h24"}, {"timeZone": "Europe/Lisbon; rm"}, {"timeZone": "/etc/passwd"}, {"letterShortcuts": "no"}, {"colour": "red"},
	} {
		if resp := b.do("PUT", "/api/v1/session/preferences", bad, nil); resp.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("%v = %d %s", bad, resp.StatusCode, bodyOf(resp))
		}
	}
	var kept Session
	b.do("GET", "/api/v1/session", nil, &kept)
	if p := kept.Preferences; p == nil || p.Mode != "light" {
		t.Errorf("preferences after refused changes = %+v", p)
	}
}

// Every display preference the panel keeps does what it says through the
// stylesheet the theme renders, which the browser applies them to as
// attributes on the root element. The first value of each is the default,
// which sets no attribute. A value that only overrides the system's
// setting, standard contrast or all motion, works by turning off the block
// that follows the system; every other has a block of its own.
func TestEveryPreferenceHasCSS(t *testing.T) {
	def := theme.Default()
	css := def.CSS()
	attributes := map[string]string{"mode": "data-theme", "contrast": "data-contrast", "density": "data-density", "textSize": "data-text-size", "motion": "data-motion"}
	overrides := map[string][]string{"contrast": {"standard"}, "motion": {"full"}}
	found := 0
	typ := reflect.TypeFor[Preferences]()
	for i := range typ.NumField() {
		f := typ.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		attr, ok := attributes[name]
		if !ok {
			continue
		}
		found++
		values := strings.Split(f.Tag.Get("enum"), ",")
		if len(values) < 2 {
			t.Errorf("%s takes %v, which leaves nothing to choose", name, values)
			continue
		}
		for _, v := range values[1:] {
			sel := "[" + attr + "=\"" + v + "\"]"
			if slices.Contains(overrides[name], v) {
				sel = ":root:not([" + attr + "])"
			}
			if !strings.Contains(css, sel) {
				t.Errorf("%s %q has no CSS: the stylesheet lacks %s", name, v, sel)
			}
		}
	}
	if found != len(attributes) {
		t.Errorf("Preferences has %d of the %d display preferences", found, len(attributes))
	}
}
