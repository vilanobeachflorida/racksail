package docs

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// repoFile is where the repository's files are on GitHub, which the site's
// pages link to, since their own links lead to other pages.
const repoFile = "https://github.com/vilanobeachflorida/racksail/blob/main/"

// TestDocumentationLicenseIsThere backs what the README and the community
// files say, that the documentation is licensed under CC BY 4.0: docs/LICENSE
// is that license, every document that says so links to it, the site's
// package says so too, and every page of the site shows it.
func TestDocumentationLicenseIsThere(t *testing.T) {
	license := read(t, "LICENSE")
	if !strings.HasPrefix(license, "Attribution 4.0 International\n") ||
		!strings.Contains(license, "Creative Commons Attribution 4.0 International Public License") {
		t.Error("docs/LICENSE isn't the Creative Commons Attribution 4.0 International license")
	}

	// Each document, with the links from it that lead to docs/LICENSE.
	documents := map[string][]string{
		"../README.md":       {"docs/LICENSE"},
		"../CONTRIBUTING.md": {"docs/LICENSE"},
		"../GOVERNANCE.md":   {"docs/LICENSE"},
		"README.md":          {"LICENSE"},
	}
	architecture, err := filepath.Glob("architecture/*.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range architecture {
		documents[doc] = []string{"../LICENSE"}
	}
	for _, p := range pages(t) {
		documents[p.file] = nil
	}
	var saying []string
	for doc, links := range documents {
		text := read(t, doc)
		if !strings.Contains(text, "CC BY 4.0") {
			continue
		}
		saying = append(saying, doc)
		if !slices.ContainsFunc(append(links, repoFile+"docs/LICENSE"), func(link string) bool {
			return strings.Contains(text, "]("+link+")")
		}) {
			t.Errorf("%s says the documentation is under CC BY 4.0 without linking to docs/LICENSE, which holds it", doc)
		}
	}
	if !slices.Contains(saying, "../README.md") {
		t.Errorf("the README no longer says what the documentation is licensed under; these do: %v", saying)
	}

	var pkg struct {
		License string `json:"license"`
	}
	if err := json.Unmarshal([]byte(read(t, "site/package.json")), &pkg); err != nil {
		t.Fatal(err)
	}
	if pkg.License != "CC-BY-4.0" {
		t.Errorf("the site's package.json says its license is %q, not the documentation's, CC-BY-4.0", pkg.License)
	}
	if !strings.Contains(read(t, "site/astro.config.mjs"), `Footer: "./src/components/Footer.astro"`) {
		t.Error("the site's pages don't use src/components/Footer.astro, which shows their license")
	}
	if !strings.Contains(read(t, "site/src/components/Footer.astro"), `href="https://creativecommons.org/licenses/by/4.0/"`) {
		t.Error("the site's footer doesn't link to CC BY 4.0, so its pages don't say what license they're under")
	}
}
