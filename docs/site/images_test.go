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

var image = regexp.MustCompile(`!\[([^\]]*)\]\(([^)\s]+)\)`)

// screenshots holds what screenshots/take.mjs takes of the panel.
const screenshots = "src/assets/screenshots"

// TestImagesAreThere checks every image the pages and the README show:
// the file is there, and its alternative text says what it shows. The
// pages' images are under src/assets, where the site's build optimizes
// them, and every screenshot is shown somewhere.
func TestImagesAreThere(t *testing.T) {
	shown := map[string]bool{}
	check := func(file, text, dir string) {
		for _, m := range image.FindAllStringSubmatch(text, -1) {
			alt, src := m[1], m[2]
			if strings.Contains(src, "://") {
				t.Errorf("%s shows the image %s from elsewhere; the site serves its own", file, src)
				continue
			}
			target := path.Clean(path.Join(dir, src))
			if len(strings.Fields(alt)) < 3 {
				t.Errorf("%s shows %s with the alternative text %q, which doesn't say what it shows", file, src, alt)
			}
			if _, err := os.Stat(filepath.FromSlash(target)); err != nil {
				t.Errorf("%s shows %s, which isn't there", file, src)
				continue
			}
			shown[target] = true
		}
	}
	err := fs.WalkDir(Pages, "src/content/docs", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		text := page(t, p)
		check(p, text, path.Dir(p))
		for _, m := range image.FindAllStringSubmatch(text, -1) {
			if !strings.HasPrefix(path.Clean(path.Join(path.Dir(p), m[2])), "src/assets/") {
				t.Errorf("%s shows %s, which isn't under src/assets, where the build optimizes images", p, m[2])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	readme, err := os.ReadFile(filepath.Join(repoRoot, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	// The README's images are relative to the repository, and this
	// package is docs/site in it.
	for _, m := range image.FindAllStringSubmatch(string(readme), -1) {
		check("README.md", m[0], repoRoot)
		if rel, ok := strings.CutPrefix(path.Clean(path.Join(repoRoot, m[2])), repoRoot+"/docs/site/"); ok {
			shown[rel] = true
		}
	}
	entries, err := os.ReadDir(screenshots)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("there are no screenshots")
	}
	for _, e := range entries {
		if p := screenshots + "/" + e.Name(); !shown[p] {
			t.Errorf("%s isn't shown on any page or in the README; show it, or stop screenshots/take.mjs taking it", p)
		}
	}
}
