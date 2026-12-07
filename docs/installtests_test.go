package docs

import (
	"os"
	"strings"
	"testing"
)

// installSuites are the tests through which make check installs the
// official catalog's apps and stacks: each suite's source, which names
// the items it installs, where the page on testing recipes says it is,
// and what the pages call the items it installs.
var installSuites = []struct {
	source, where string
	what          []string
}{
	{"../test/catalog/phpapps/phpapps_test.go", "`test/catalog/phpapps`", []string{"PHP app"}},
	{"../modules/marketplace/webapps_install_test.go", "`modules/marketplace`", []string{"web app", "starter", "stack"}},
	{"../catalog/tool/homeapps_test.go", "the catalog tool's own tests", []string{"for home servers"}},
}

// TestEveryAppAndStackIsInstalledByMakeCheck holds the pages that say
// make check installs every official app and stack to the suites that do,
// as the contributing page and the page on testing recipes once left out
// the web apps, starters and stacks the marketplace module installs.
func TestEveryAppAndStackIsInstalledByMakeCheck(t *testing.T) {
	recipes, contributing := read(t, page("recipes/testing")), read(t, page("community/contributing"))
	var sources []string
	for _, s := range installSuites {
		sources = append(sources, read(t, s.source))
		if !strings.Contains(recipes, s.where) {
			t.Errorf("the page on testing recipes doesn't say make check installs apps in %s", s.where)
		}
		for _, what := range s.what {
			for name, md := range map[string]string{"testing recipes": recipes, "contributing": contributing} {
				if !strings.Contains(md, what) {
					t.Errorf("the %s page doesn't name what %s installs: %s", name, s.source, what)
				}
			}
		}
	}
	for _, kind := range []string{"apps", "stacks"} {
		entries, err := os.ReadDir("../catalog/" + kind)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			installed := false
			for _, src := range sources {
				if strings.Contains(src, `"`+e.Name()+`"`) || strings.Contains(src, `"`+kind+"/"+e.Name()+`"`) {
					installed = true
				}
			}
			if !installed {
				t.Errorf("no install suite of make check installs %s/%s, which the pages say it installs", kind, e.Name())
			}
		}
	}
}
