package phpapps

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// Magento's recipe closes, in its site's own rules, every path the Magento
// preset closes, which Magento's own nginx sample keeps everyone out of:
// the site's rules then show them, and they stay closed if the site's
// framework changes.
func TestMagentoRecipeClosesWhatThePresetCloses(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(appsDir, "magento-open-source", "recipe.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := recipes.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(r.Resources, func(res recipes.Resource) bool { return res.Kind == "web.site" })
	if i < 0 {
		t.Fatal("the recipe makes no site")
	}
	raw, err := json.Marshal(r.Resources[i].Spec)
	if err != nil {
		t.Fatal(err)
	}
	var site struct {
		Framework string `json:"framework"`
		Rules     struct {
			Access []web.AccessRule `json:"access"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(raw, &site); err != nil {
		t.Fatal(err)
	}
	closed := map[string]bool{}
	for _, a := range site.Rules.Access {
		if len(a.Allow) == 0 && slices.Contains(a.Deny, "0.0.0.0/0") && slices.Contains(a.Deny, "::/0") {
			closed[a.Path] = true
		}
	}
	p := slices.IndexFunc(web.Presets, func(p web.Preset) bool { return p.ID == site.Framework })
	if site.Framework != "magento" || p < 0 || len(web.Presets[p].Deny) == 0 {
		t.Fatalf("the site's framework is %q", site.Framework)
	}
	for _, path := range web.Presets[p].Deny {
		if !closed[path] {
			t.Errorf("the recipe's site leaves %s open", path)
		}
	}
	for _, path := range []string{"/media/customer", "/media/downloadable", "/media/import", "/media/custom_options", "/media/theme_customization/*/*.xml"} {
		if !closed[path] {
			t.Errorf("the recipe's site leaves %s open, which Magento's own nginx sample closes", path)
		}
	}
}
