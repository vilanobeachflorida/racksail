package site

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

// TestPackagesAreTheSites checks that every npm package the site installs
// is one it is built with: imported by its configuration or its pages, or
// run by its scripts. make docs and CI's docs job install every one, as
// they once installed Playwright for the screenshots, which load it from
// the end-to-end suites, where it is pinned already.
func TestPackagesAreTheSites(t *testing.T) {
	data, err := os.ReadFile("package.json")
	if err != nil {
		t.Fatal(err)
	}
	var pkg struct {
		Scripts         map[string]string `json:"scripts"`
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		t.Fatal(err)
	}
	var sources []string
	for _, f := range []string{"astro.config.mjs", "tsconfig.json"} {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		sources = append(sources, string(data))
	}
	err = filepath.WalkDir("src", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !slices.Contains([]string{".ts", ".mjs", ".js", ".astro", ".md", ".mdx", ".css"}, filepath.Ext(p)) {
			return err
		}
		data, err := os.ReadFile(p)
		sources = append(sources, string(data))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var scripts []string
	for _, s := range pkg.Scripts {
		scripts = append(scripts, s)
	}
	for _, deps := range []map[string]string{pkg.Dependencies, pkg.DevDependencies} {
		for name := range deps {
			imported := regexp.MustCompile(`["']` + regexp.QuoteMeta(name) + `["'/]`)
			run := regexp.MustCompile(`(^|[\s&;])` + regexp.QuoteMeta(name) + `(\s|$)`)
			if !slices.ContainsFunc(sources, imported.MatchString) && !slices.ContainsFunc(scripts, run.MatchString) {
				t.Errorf("the site installs %s, which neither its configuration, its pages nor its scripts use", name)
			}
		}
	}
}
