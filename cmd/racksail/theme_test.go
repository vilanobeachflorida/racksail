package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// A theme package on disk is laid out as a catalog item under a catalog's
// root, and an item already there is never overwritten.
func TestThemeCatalogItem(t *testing.T) {
	pkg, catalog := t.TempDir(), t.TempDir()
	th := theme.Default()
	th.ID, th.Name, th.Version = "acme", "Acme", "1.4.0"
	th.Assets = theme.Assets{LogoLight: "logo.svg"}
	doc, err := th.YAML()
	if err != nil {
		t.Fatal(err)
	}
	for p, data := range map[string]string{
		theme.ThemeFile: string(doc), "logo.svg": `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"><rect width="1" height="1"/></svg>`,
	} {
		if err := os.WriteFile(filepath.Join(pkg, p), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"theme", "catalog-item", pkg, "--out", catalog, "--summary", "Acme's colors", "--license-class", "open-source",
		"--maintainer", "Ada Lovelace <ada>", "--maintainer", "Acme design", "--category", "blue"}
	out, err := run(t, args...)
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	dir := filepath.Join(catalog, "themes", "acme")
	if !strings.Contains(out, "Laid out Acme 1.4.0 in "+dir) {
		t.Errorf("the command said %q", out)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := []string{"icon.svg", "logo.svg", "recipe.yaml", "theme.yaml"}; !slices.Equal(names, want) {
		t.Errorf("the item holds %v, want %v", names, want)
	}
	data, err := os.ReadFile(filepath.Join(dir, recipes.RecipeFile))
	if err != nil {
		t.Fatal(err)
	}
	r, err := recipes.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if want := []recipes.Maintainer{{Name: "Ada Lovelace", GitHub: "ada"}, {Name: "Acme design"}}; !slices.Equal(r.Maintainers, want) || r.Version != "1.4.0" {
		t.Errorf("the recipe = %+v", r)
	}

	if _, err := run(t, args...); err == nil || !strings.Contains(err.Error(), "already there") {
		t.Errorf("laying out the item again = %v", err)
	}

	// A theme that refers to no files may come as its JSON alone, and its
	// item holds it as YAML.
	bare := theme.Default()
	bare.ID, bare.Name = "bare", "Bare"
	doc, err = bare.JSON()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "bare.json")
	if err := os.WriteFile(file, doc, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := run(t, "theme", "catalog-item", file, "--out", catalog, "--summary", "Bare", "--license-class", "open-source", "--maintainer", "Ada <ada>"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	data, err = os.ReadFile(filepath.Join(catalog, "themes", "bare", theme.ThemeFile))
	if err != nil {
		t.Fatal(err)
	}
	if again, err := theme.Parse(data); err != nil || again.ID != "bare" || strings.HasPrefix(strings.TrimSpace(string(data)), "{") {
		t.Errorf("the item's theme.yaml = %s, %v", data, err)
	}
	if _, err := run(t, "theme", "catalog-item", pkg, "--out", t.TempDir(), "--license-class", "open-source", "--maintainer", "Ada <ada>"); err == nil ||
		!strings.Contains(err.Error(), "summary") {
		t.Errorf("an item without a summary = %v", err)
	}
	if _, err := run(t, "theme", "catalog-item", pkg, "--summary", "Acme", "--license-class", "open-source", "--maintainer", "Ada <ada> <lovelace>"); err == nil ||
		!strings.Contains(err.Error(), "--maintainer") {
		t.Errorf("a maintainer with two logins = %v", err)
	}
}
