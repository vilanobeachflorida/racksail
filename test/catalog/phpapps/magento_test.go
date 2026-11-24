package phpapps

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// Given an OpenSearch user, Magento's installer turns OpenSearch's
// authentication on and signs in as that user, with the password read from
// the site's environment inside the installer's own process, off every
// command line. Without one it leaves authentication off and is given no
// password for it.
func TestMagentoSignsInToOpenSearch(t *testing.T) {
	php := needPHP(t)
	r := readRecipe(t, "magento-open-source")
	var call string
	for _, sc := range commandsOf(t, r) {
		for _, cmd := range sc.commands {
			for _, code := range phpCode(t, r, cmd) {
				for _, use := range runWithUse.FindAllString(code, -1) {
					if strings.Contains(use, `"setup:install"`) {
						call = runDef.FindString(code) + "\n" + runWithDef.FindString(code) + "\n" + use
					}
				}
			}
		}
	}
	if call == "" {
		t.Fatal("the recipe runs no installer")
	}
	env := map[string]string{"DB_PASSWORD": "db-secret", "MAGENTO_ADMIN_PASSWORD": "admin-secret", "MAGENTO_SEARCH_PASSWORD": "search-secret"}
	signsIn := func(a string) bool {
		return strings.HasPrefix(a, "--opensearch-username=") || strings.HasPrefix(a, "--opensearch-password=")
	}
	for _, user := range []string{"", "magento"} {
		env["MAGENTO_SEARCH_USER"] = user
		_, argv, cmdline := runInstaller(t, php, r.ID, call, env)
		if user == "" {
			if !slices.Contains(argv, "--opensearch-enable-auth=0") || slices.ContainsFunc(argv, signsIn) {
				t.Errorf("without a user the installer got %q", argv)
			}
		} else {
			for _, want := range []string{"--opensearch-enable-auth=1", "--opensearch-username=magento", "--opensearch-password=search-secret"} {
				if !slices.Contains(argv, want) {
					t.Errorf("with a user the installer got %q, without %s", argv, want)
				}
			}
		}
		for _, secret := range []string{"db-secret", "admin-secret", "search-secret"} {
			if strings.Contains(cmdline, secret) {
				t.Errorf("the installer's command line shows %s", secret)
			}
		}
	}
}
