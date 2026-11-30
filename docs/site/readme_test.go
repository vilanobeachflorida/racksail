package site

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// siteAddress is where the site is published, as astro.config.mjs's site
// and base say.
const siteAddress = "https://vilanobeachflorida.github.io/racksail/"

var (
	readmeLink = regexp.MustCompile(`\]\(([^)\s]+)\)|\b(?:href|src)="([^"]+)"`)
	siteConfig = regexp.MustCompile(`(?m)^\s*(site|base): "([^"]+)",$`)
)

// TestReadmeLinksLeadSomewhere follows the README's links: those into the
// repository lead to a file or directory in it, and those into the site
// to one of its pages.
func TestReadmeLinksLeadSomewhere(t *testing.T) {
	config, err := os.ReadFile("astro.config.mjs")
	if err != nil {
		t.Fatal(err)
	}
	published := map[string]string{}
	for _, m := range siteConfig.FindAllStringSubmatch(string(config), -1) {
		published[m[1]] = m[2]
	}
	if got := published["site"] + published["base"] + "/"; got != siteAddress {
		t.Fatalf("astro.config.mjs publishes the site at %s, not %s", got, siteAddress)
	}
	readme, err := os.ReadFile(filepath.Join(repoRoot, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	links := readmeLink.FindAllStringSubmatch(string(readme), -1)
	if len(links) == 0 {
		t.Fatal("found no links in the README")
	}
	for _, m := range links {
		link := m[1] + m[2]
		switch {
		case strings.HasPrefix(link, siteAddress):
			slug, _, _ := strings.Cut(strings.TrimPrefix(link, siteAddress), "#")
			if !sitePage(slug) {
				t.Errorf("the README links to %s, which isn't a page of the site", link)
			}
		case strings.Contains(link, "://"), strings.HasPrefix(link, "mailto:"), strings.HasPrefix(link, "#"):
		default:
			file, _, _ := strings.Cut(link, "#")
			if _, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(file))); err != nil {
				t.Errorf("the README links to %s, which isn't in the repository", link)
			}
		}
	}
}

// sitePage reports whether the site has a page at slug, a path below the
// site's address such as "install/requirements/".
func sitePage(slug string) bool {
	slug = strings.Trim(slug, "/")
	if slug == "" {
		slug = "index"
	}
	for _, ext := range []string{".md", ".mdx"} {
		if _, err := fs.Stat(Pages, path.Join("src/content/docs", slug+ext)); err == nil {
			return true
		}
	}
	return false
}
