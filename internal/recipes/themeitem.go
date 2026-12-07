package recipes

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/packaging/spdx"
)

// Limits of a catalog's items, which every panel that offers one fetches.
// The catalog tool holds every item to them.
const (
	MaxItemFiles     = 64
	MaxItemFileBytes = 2 << 20
	MaxItemBytes     = 8 << 20
)

// RecipeFile is an item's recipe, in its directory.
const RecipeFile = "recipe.yaml"

// MaxThemeItemFiles is the most files the theme of a catalog's item refers
// to, since the item's directory holds its theme.yaml, recipe and icon too.
const MaxThemeItemFiles = MaxItemFiles - 3

// ThemeItem is what a theme's catalog item says besides the theme itself:
// what every item of a catalog carries, as a theme's recipe has it.
type ThemeItem struct {
	// Summary is the one line the catalog lists the theme with.
	Summary     string
	Description string
	Homepage    string
	Source      string
	Categories  []string
	// Maintainers look after the item; at least one has a GitHub account,
	// so problems reach someone.
	Maintainers  []Maintainer
	LicenseClass LicenseClass
}

// ItemProblem is one reason a theme can't be a catalog item: the field of
// the item it's about, such as summary or maintainers, or theme for the
// theme and its files, and why.
type ItemProblem struct {
	Field  string
	Reason string
}

// ItemProblems are every reason a theme can't be a catalog item, found at
// once.
type ItemProblems []ItemProblem

func (p ItemProblems) Error() string {
	lines := make([]string, len(p))
	for i, pr := range p {
		lines[i] = pr.Field + ": " + pr.Reason
	}
	return strings.Join(lines, "\n")
}

var (
	categoryName = lazyregexp.New(`^[a-z0-9-]+$`)
	githubLogin  = lazyregexp.New(`^[A-Za-z0-9-]+$`)
)

// ThemeItemDir is the directory of a theme's item in a catalog.
func ThemeItemDir(id string) string { return "themes/" + id }

// ThemeItemFiles lays out a theme package, its theme.yaml and the files that
// refers to by their paths, as an item of a catalog's themes: the package's
// files with the item's recipe and an icon drawn in the theme's colors, by
// their paths in the item's directory. The package is checked as the panel
// checks an uploaded one, and the item as the catalog tool checks every
// item, so what it lays out is ready for a catalog. It returns the recipe
// too.
func ThemeItemFiles(files map[string][]byte, item ThemeItem) (map[string][]byte, *Recipe, error) {
	var probs ItemProblems
	add := func(field, format string, args ...any) {
		probs = append(probs, ItemProblem{Field: field, Reason: fmt.Sprintf(format, args...)})
	}
	pkg, err := theme.CheckPackage(files)
	if err != nil {
		var joined interface{ Unwrap() []error }
		if errors.As(err, &joined) {
			for _, e := range joined.Unwrap() {
				add("theme", "%v", e)
			}
		} else {
			add("theme", "%v", err)
		}
	}
	checkThemeItem(item, add)
	if pkg != nil {
		checkItemLicense(pkg.Theme.License, item.LicenseClass, add)
	}
	if len(probs) > 0 {
		return nil, nil, probs
	}

	t := &pkg.Theme
	icon := "icon.svg"
	for i := 2; pkg.Files[icon] != nil; i++ {
		icon = fmt.Sprintf("icon-%d.svg", i)
	}
	drawn, err := t.Icon()
	if err != nil {
		return nil, nil, err
	}
	r := Recipe{
		Format: 1, Kind: KindTheme, ID: t.ID, Name: t.Name, Version: t.Version,
		Summary: item.Summary, Description: item.Description, License: t.License, LicenseClass: item.LicenseClass,
		Homepage: item.Homepage, Source: item.Source, Icon: icon, Categories: item.Categories, Maintainers: item.Maintainers,
		// The theme itself is ready once a panel installed it and checked
		// its contrast, which takes moments.
		Health: []HealthCheck{{Type: HealthResource, Target: t.ID}},
		Tests:  Tests{TimeoutSeconds: 60},
	}
	var doc bytes.Buffer
	enc := yaml.NewEncoder(&doc)
	enc.SetIndent(2)
	if err := enc.Encode(r); err != nil {
		return nil, nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, nil, err
	}
	// The recipe is read back as a catalog reads it, so a theme whose
	// name or version the recipe's schema refuses is refused here too.
	parsed, err := Parse(doc.Bytes())
	if err != nil {
		return nil, nil, ItemProblems{{Field: "theme", Reason: err.Error()}}
	}

	out := map[string][]byte{RecipeFile: doc.Bytes(), icon: drawn}
	for p, data := range pkg.Files {
		out[p] = data
	}
	total := 0
	for p, data := range out {
		total += len(data)
		if len(data) > MaxItemFileBytes {
			add("theme", "%s is %d bytes; files of a catalog's items are at most %d", p, len(data), MaxItemFileBytes)
		}
	}
	if len(out) > MaxItemFiles {
		add("theme", "the item would have %d files; a catalog's items have at most %d", len(out), MaxItemFiles)
	}
	if total > MaxItemBytes {
		add("theme", "the item would hold %d bytes; a catalog's items hold at most %d", total, MaxItemBytes)
	}
	if len(probs) > 0 {
		return nil, nil, probs
	}
	return out, parsed, nil
}

// checkThemeItem checks what an item says besides the theme, as the
// catalog's recipe schema and tool do. Its links are held to http and
// https too, the addresses a catalog's visitors can follow safely.
func checkThemeItem(item ThemeItem, add func(field, format string, args ...any)) {
	switch n := utf8.RuneCountInString(item.Summary); {
	case strings.TrimSpace(item.Summary) == "":
		add("summary", "the catalog lists the theme with a summary, one line about it")
	case strings.ContainsAny(item.Summary, "\r\n"):
		add("summary", "a summary is one line")
	case n > 160:
		add("summary", "the summary has %d characters; it has at most 160", n)
	}
	if len(item.Categories) > 5 {
		add("categories", "an item has at most 5 categories, not %d", len(item.Categories))
	}
	for i, c := range item.Categories {
		switch {
		case !categoryName.MatchString(c):
			add("categories", "%q isn't a category: categories are lowercase letters, digits and hyphens, such as dark or high-contrast", c)
		case slices.Contains(item.Categories[:i], c):
			add("categories", "%s is there twice", c)
		}
	}
	switch {
	case len(item.Maintainers) == 0:
		add("maintainers", "an item names its maintainers, at least one of them with a GitHub account")
	case !slices.ContainsFunc(item.Maintainers, func(m Maintainer) bool { return m.GitHub != "" }):
		add("maintainers", "needs at least one maintainer with a GitHub account, so problems reach someone")
	}
	for _, m := range item.Maintainers {
		if strings.TrimSpace(m.Name) == "" {
			add("maintainers", "every maintainer has a name")
		}
		if m.GitHub != "" && !githubLogin.MatchString(m.GitHub) {
			add("maintainers", "%q isn't a GitHub account: write its login, such as octocat", m.GitHub)
		}
	}
	if !slices.Contains([]LicenseClass{OpenSource, FreeToUse, Proprietary}, item.LicenseClass) {
		add("licenseClass", "the license class is open-source, free-to-use or proprietary")
	}
	for field, link := range map[string]string{"homepage": item.Homepage, "source": item.Source} {
		if link == "" {
			continue
		}
		if u, err := url.Parse(link); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			add(field, "%q isn't an http or https address", link)
		}
	}
}

// checkItemLicense holds an item labelled open source to licenses the Open
// Source Initiative approved, as the catalog tool does.
func checkItemLicense(license string, class LicenseClass, add func(field, format string, args ...any)) {
	expr, err := spdx.Parse(license)
	if err != nil {
		add("theme", "its license: %v", err)
		return
	}
	if class != OpenSource {
		return
	}
	for _, l := range spdx.Licenses(expr) {
		if !spdx.OSIApproved(l.ID) {
			add("licenseClass", "is open-source, but the theme's license %s isn't one the Open Source Initiative approved; choose free-to-use or proprietary, or correct the theme's license", l.ID)
		}
	}
}

// ThemeItemArchive is a zip archive of a theme's item, its files under the
// item's directory in a catalog, so unpacking it at a catalog's root puts
// it in place.
func ThemeItemArchive(id string, files map[string][]byte, modified time.Time) ([]byte, error) {
	dir := ThemeItemDir(id)
	names := make([]string, 0, len(files))
	for p := range files {
		names = append(names, p)
	}
	sort.Strings(names)
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, p := range names {
		f, err := w.CreateHeader(&zip.FileHeader{Name: path.Join(dir, p), Method: zip.Deflate, Modified: modified.UTC()})
		if err != nil {
			return nil, err
		}
		if _, err := f.Write(files[p]); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
