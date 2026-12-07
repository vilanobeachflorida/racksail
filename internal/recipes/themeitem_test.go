package recipes

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/theme"
)

const itemLogo = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><rect width="10" height="10" fill="#01214F"/></svg>`

// itemPackage is a theme package with a logo and an error page, as
// theme.CheckPackage reads one; change adjusts the theme first.
func itemPackage(t *testing.T, change func(th *theme.Theme, files map[string][]byte)) map[string][]byte {
	t.Helper()
	th := theme.Default()
	th.ID, th.Name, th.Version, th.License = "acme", "Acme", "2.1.0", "MIT"
	th.Assets = theme.Assets{LogoLight: "logo.svg"}
	th.Templates = theme.Templates{Error: "error.html"}
	page, err := theme.DefaultTemplate(theme.TemplateError)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{"logo.svg": []byte(itemLogo), "error.html": []byte(page)}
	if change != nil {
		change(&th, files)
	}
	doc, err := th.YAML()
	if err != nil {
		t.Fatal(err)
	}
	files[theme.ThemeFile] = doc
	return files
}

func goodItem() ThemeItem {
	return ThemeItem{
		Summary: "Acme's colors, in both modes", Description: "The theme Acme's panels wear.", Homepage: "https://acme.example/theme",
		Categories: []string{"corporate", "blue"}, Maintainers: []Maintainer{{Name: "Ada", GitHub: "ada"}, {Name: "Acme design team"}},
		LicenseClass: OpenSource,
	}
}

// A theme package becomes an item ready for a catalog: the package's
// files, the recipe a catalog reads, and an icon in the theme's colors.
func TestThemeItemFiles(t *testing.T) {
	files, r, err := ThemeItemFiles(itemPackage(t, nil), goodItem())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for p := range files {
		names = append(names, p)
	}
	slices.Sort(names)
	if want := []string{"error.html", "icon.svg", "logo.svg", RecipeFile, theme.ThemeFile}; !slices.Equal(names, want) {
		t.Fatalf("the item's files = %v, want %v", names, want)
	}
	if r.Kind != KindTheme || r.ID != "acme" || r.Name != "Acme" || r.Version != "2.1.0" || r.License != "MIT" || r.LicenseClass != OpenSource ||
		r.Icon != "icon.svg" || r.Summary != goodItem().Summary || len(r.Maintainers) != 2 || !slices.Equal(r.Categories, []string{"corporate", "blue"}) ||
		r.Homepage != "https://acme.example/theme" || len(r.Health) != 1 || r.Health[0].Type != HealthResource || r.Health[0].Target != "acme" {
		t.Errorf("the recipe = %+v", r)
	}
	if again, err := Parse(files[RecipeFile]); err != nil || again.ID != "acme" {
		t.Errorf("the recipe.yaml reads back as %+v, %v", again, err)
	}
	if err := theme.CheckSVG(files["icon.svg"]); err != nil {
		t.Errorf("the icon: %v", err)
	}
	if _, err := theme.CheckPackage(withoutCatalogFiles(files, r)); err != nil {
		t.Errorf("the item's theme package: %v", err)
	}

	// A theme that has an icon.svg of its own keeps it, and the item's
	// icon takes another name.
	files, r, err = ThemeItemFiles(itemPackage(t, func(th *theme.Theme, files map[string][]byte) {
		th.Assets.Mark = "icon.svg"
		files["icon.svg"] = []byte(itemLogo)
	}), goodItem())
	if err != nil {
		t.Fatal(err)
	}
	if r.Icon != "icon-2.svg" || string(files["icon.svg"]) != itemLogo || files["icon-2.svg"] == nil {
		t.Errorf("a theme with an icon.svg: the recipe's icon is %s, and the theme's icon.svg is %q", r.Icon, files["icon.svg"])
	}
}

func withoutCatalogFiles(files map[string][]byte, r *Recipe) map[string][]byte {
	out := map[string][]byte{}
	for p, data := range files {
		if p != RecipeFile && p != r.Icon {
			out[p] = data
		}
	}
	return out
}

// Everything that keeps a theme out of a catalog is found at once, with
// the field it's about.
func TestThemeItemProblems(t *testing.T) {
	cases := map[string]struct {
		change func(th *theme.Theme, files map[string][]byte)
		item   func(it *ThemeItem)
		fields []string
	}{
		"no summary":             {item: func(it *ThemeItem) { it.Summary = "  " }, fields: []string{"summary"}},
		"a summary of two lines": {item: func(it *ThemeItem) { it.Summary = "Blue\nand white" }, fields: []string{"summary"}},
		"a long summary":         {item: func(it *ThemeItem) { it.Summary = strings.Repeat("é", 161) }, fields: []string{"summary"}},
		"six categories":         {item: func(it *ThemeItem) { it.Categories = []string{"a", "b", "c", "d", "e", "f"} }, fields: []string{"categories"}},
		"a category in capitals": {item: func(it *ThemeItem) { it.Categories = []string{"Dark"} }, fields: []string{"categories"}},
		"a category twice":       {item: func(it *ThemeItem) { it.Categories = []string{"dark", "dark"} }, fields: []string{"categories"}},
		"no maintainers":         {item: func(it *ThemeItem) { it.Maintainers = nil }, fields: []string{"maintainers"}},
		"nobody on GitHub":       {item: func(it *ThemeItem) { it.Maintainers = []Maintainer{{Name: "Ada"}} }, fields: []string{"maintainers"}},
		"a GitHub address":       {item: func(it *ThemeItem) { it.Maintainers[0].GitHub = "https://github.com/ada" }, fields: []string{"maintainers"}},
		"a maintainer without a name": {item: func(it *ThemeItem) { it.Maintainers = append(it.Maintainers, Maintainer{GitHub: "bob"}) },
			fields: []string{"maintainers"}},
		"no license class":        {item: func(it *ThemeItem) { it.LicenseClass = "" }, fields: []string{"licenseClass"}},
		"a homepage over ftp":     {item: func(it *ThemeItem) { it.Homepage = "ftp://acme.example/" }, fields: []string{"homepage"}},
		"a source without a host": {item: func(it *ThemeItem) { it.Source = "https:///theme" }, fields: []string{"source"}},
		"open source under a license the OSI didn't approve": {
			change: func(th *theme.Theme, files map[string][]byte) { th.License = "CC-BY-NC-4.0" }, fields: []string{"licenseClass"},
		},
		"a license that isn't an SPDX expression": {
			change: func(th *theme.Theme, files map[string][]byte) { th.License = "MIT AND (" }, fields: []string{"theme"},
		},
		"a file the theme refers to that's missing": {
			change: func(th *theme.Theme, files map[string][]byte) { delete(files, "logo.svg") }, fields: []string{"theme"},
		},
		"a file the theme doesn't use": {
			change: func(th *theme.Theme, files map[string][]byte) { files["extra.svg"] = []byte(itemLogo) }, fields: []string{"theme"},
		},
		"more files than a catalog's items have": {
			change: func(th *theme.Theme, files map[string][]byte) {
				th.Assets.Illustrations = map[string]string{}
				for i := range MaxItemFiles {
					p := fmt.Sprintf("art/%d.svg", i)
					th.Assets.Illustrations[fmt.Sprintf("art%d", i)] = p
					files[p] = []byte(itemLogo)
				}
			},
			fields: []string{"theme"},
		},
		"more bytes than a catalog's items hold": {
			change: func(th *theme.Theme, files map[string][]byte) {
				th.Tokens.Typography.Sans = theme.Font{Family: "Acme Sans"}
				for i := range 4 {
					p := fmt.Sprintf("fonts/%d.woff2", i)
					th.Tokens.Typography.Sans.Files = append(th.Tokens.Typography.Sans.Files, p)
					files[p] = append([]byte("wOF2"), make([]byte, MaxItemFileBytes-4)...)
				}
			},
			fields: []string{"theme"},
		},
		"everything at once": {
			change: func(th *theme.Theme, files map[string][]byte) { delete(files, "logo.svg") },
			item:   func(it *ThemeItem) { it.Summary, it.Maintainers, it.LicenseClass = "", nil, "free" },
			fields: []string{"theme", "summary", "maintainers", "licenseClass"},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			it := goodItem()
			if c.item != nil {
				c.item(&it)
			}
			_, _, err := ThemeItemFiles(itemPackage(t, c.change), it)
			var probs ItemProblems
			if !errors.As(err, &probs) {
				t.Fatalf("ThemeItemFiles = %v, want the item's problems", err)
			}
			var fields []string
			for _, p := range probs {
				if p.Reason == "" {
					t.Errorf("a problem with %s has no reason", p.Field)
				}
				if !slices.Contains(fields, p.Field) {
					fields = append(fields, p.Field)
				}
			}
			if !slices.Equal(fields, c.fields) {
				t.Errorf("the problems are about %v, want %v: %v", fields, c.fields, err)
			}
		})
	}
}

// The archive unpacks at a catalog's root with the item in its place.
func TestThemeItemArchive(t *testing.T) {
	files, _, err := ThemeItemFiles(itemPackage(t, nil), goodItem())
	if err != nil {
		t.Fatal(err)
	}
	modified := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	data, err := ThemeItemArchive("acme", files, modified)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(rc)
		rc.Close()
		p := strings.TrimPrefix(f.Name, ThemeItemDir("acme")+"/")
		if !bytes.Equal(got, files[p]) {
			t.Errorf("%s doesn't hold the item's %s", f.Name, p)
		}
		if !f.Modified.Equal(modified) {
			t.Errorf("%s was modified at %v", f.Name, f.Modified)
		}
	}
	want := []string{"themes/acme/error.html", "themes/acme/icon.svg", "themes/acme/logo.svg", "themes/acme/recipe.yaml", "themes/acme/theme.yaml"}
	if !slices.Equal(names, want) {
		t.Errorf("the archive holds %v, want %v", names, want)
	}
}
