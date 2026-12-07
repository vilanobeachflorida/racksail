package main

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// The item a panel lays out for a theme, unpacked at a catalog's root,
// passes every check the tool makes, and its files are indexed.
func TestPanelThemeItem(t *testing.T) {
	th := theme.Default()
	th.ID, th.Name, th.Version = "acme-blue", "Acme Blue", "1.2.0"
	th.Assets = theme.Assets{LogoLight: "logo.svg", Mark: "icon.svg"}
	th.Templates = theme.Templates{Error: "pages/error.html"}
	doc, err := th.YAML()
	if err != nil {
		t.Fatal(err)
	}
	page, err := theme.DefaultTemplate(theme.TemplateError)
	if err != nil {
		t.Fatal(err)
	}
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><rect width="10" height="10" fill="#01214F"/></svg>`)
	files, r, err := recipes.ThemeItemFiles(map[string][]byte{
		theme.ThemeFile: doc, "logo.svg": svg, "icon.svg": svg, "pages/error.html": []byte(page),
	}, recipes.ThemeItem{
		Summary: "Acme's blues", Categories: []string{"blue"}, LicenseClass: recipes.OpenSource,
		Maintainers: []recipes.Maintainer{{Name: "Ada", GitHub: "ada"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	archive, err := recipes.ThemeItemArchive(th.ID, files, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	root := copyTree(t, fixture)
	unzip(t, archive, root)

	c, err := Load(root)
	if err != nil {
		t.Fatalf("the catalog with the panel's item: %v", err)
	}
	it, ok := c.Item(th.ID)
	if !ok {
		t.Fatal("the catalog has no item acme-blue")
	}
	if it.Recipe.Icon != r.Icon || it.Recipe.Kind != recipes.KindTheme {
		t.Errorf("the item's recipe = %+v", it.Recipe)
	}
	for name := range files {
		if _, ok := it.File(name); !ok {
			t.Errorf("the index leaves out %s", name)
		}
	}
}

// unzip unpacks an archive into dir, as someone adding the item does.
func unzip(t *testing.T, data []byte, dir string) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(dir, filepath.FromSlash(f.Name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
