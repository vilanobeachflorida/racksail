package theme

import (
	"strings"
	"testing"
)

// A theme's icon is drawn in its own colors, as #RRGGBB whatever the
// theme wrote, and passes the checks every SVG of a theme does.
func TestIcon(t *testing.T) {
	th := Default()
	th.Tokens.Light.Brand = "#0b5fffcc"
	th.Tokens.Dark.Accent = "#a1b2c3"
	icon, err := th.Icon()
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckSVG(icon); err != nil {
		t.Fatalf("the icon fails the SVG checks: %v\n%s", err, icon)
	}
	doc := string(icon)
	for _, want := range []string{`fill="#0B5FFF"`, `fill="#A1B2C3"`, `stroke="` + string(mustHex(t, th.Tokens.Light.BorderStrong)) + `"`} {
		if !strings.Contains(doc, want) {
			t.Errorf("the icon has no %s:\n%s", want, doc)
		}
	}
	if strings.Contains(doc, "%!") {
		t.Errorf("the icon misses a color:\n%s", doc)
	}

	th.Tokens.Dark.Surface = "dark grey"
	if _, err := th.Icon(); err == nil {
		t.Error("a theme whose colors don't parse got an icon")
	}
}

func mustHex(t *testing.T, c Color) Color {
	t.Helper()
	rgb, err := c.Parse()
	if err != nil {
		t.Fatal(err)
	}
	return rgb.Hex()
}
