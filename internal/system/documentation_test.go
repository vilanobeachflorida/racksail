package system

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Where Racksail's documentation is published, and its repository.
const (
	docsSite   = "https://vilanobeachflorida.github.io/racksail/"
	repository = "https://github.com/vilanobeachflorida/racksail"
)

// Every unit the system layer renders links documentation Racksail serves,
// so systemctl help leads somewhere: a page of the published docs that the
// site has, or the repository.
func TestUnitsLinkDocumentationRacksailServes(t *testing.T) {
	units := map[string][]byte{"FirewallBootUnit": FirewallBootUnit()}
	goldens, err := filepath.Glob(filepath.Join("testdata", "*.golden"))
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range goldens {
		data, err := os.ReadFile(g)
		if err != nil {
			t.Fatal(err)
		}
		units[g] = data
	}
	links := 0
	for name, unit := range units {
		for _, line := range strings.Split(string(unit), "\n") {
			value, ok := strings.CutPrefix(line, "Documentation=")
			if !ok {
				continue
			}
			for _, link := range strings.Fields(value) {
				links++
				if link == repository || strings.HasPrefix(link, repository+"/") {
					continue
				}
				page, ok := strings.CutPrefix(link, docsSite)
				if !ok {
					t.Errorf("%s links %s, which isn't Racksail's documentation", name, link)
					continue
				}
				source := filepath.Join("..", "..", "docs", "site", "src", "content", "docs", filepath.FromSlash(strings.TrimSuffix(page, "/")))
				_, md := os.Stat(source + ".md")
				_, mdx := os.Stat(source + ".mdx")
				if md != nil && mdx != nil {
					t.Errorf("%s links %s, a page the documentation doesn't have", name, link)
				}
			}
		}
	}
	if links == 0 {
		t.Fatal("found no documentation links to check")
	}
}
