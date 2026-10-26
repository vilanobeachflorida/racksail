package marketplace

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// themeFiles fetches a theme item's package from its catalog, every file
// checked against the catalog's signed index: its theme.yaml and the files
// that refers to, by their paths in the package, which is the item's
// directory. The package is checked as an uploaded one is.
func themeFiles(ctx context.Context, cats *recipes.Catalogs, catalog store.ID, item string) (map[string][]byte, *theme.Package, error) {
	it, err := cats.Item(ctx, catalog, item)
	if err != nil {
		return nil, nil, err
	}
	refuse := func(reason string) error {
		return ErrThemePackage.New("catalog", it.CatalogTitle, "name", it.Name, "reason", oneLine(reason))
	}
	if it.Kind != recipes.KindTheme {
		return nil, nil, refuse("it is " + string(it.Kind) + ", not a theme")
	}
	dir := path.Dir(it.Path)
	read := func(p string) ([]byte, error) {
		return cats.File(ctx, it.Catalog, it.ID, path.Join(dir, p))
	}
	doc, err := read(theme.ThemeFile)
	if err != nil {
		if recipes.ErrNoItem.Is(err) {
			return nil, nil, refuse("its catalog lists no " + theme.ThemeFile + " for it")
		}
		return nil, nil, err
	}
	t, err := theme.Parse(doc)
	if err != nil {
		return nil, nil, refuse(err.Error())
	}
	files := map[string][]byte{theme.ThemeFile: doc}
	for _, p := range t.FilePaths() {
		data, err := read(p)
		if err != nil {
			if recipes.ErrNoItem.Is(err) {
				return nil, nil, refuse("its theme refers to " + p + ", which its catalog doesn't list")
			}
			return nil, nil, err
		}
		files[p] = data
	}
	pkg, err := theme.CheckPackage(files)
	if err != nil {
		return nil, nil, refuse(err.Error())
	}
	if pkg.Theme.ID != it.ID || pkg.Theme.Version != it.Version {
		return nil, nil, refuse("its theme is " + pkg.Theme.ID + " " + pkg.Theme.Version + ", not " + it.ID + " " + it.Version)
	}
	return files, pkg, nil
}

// oneLine joins the lines of what a check found, which reports every
// problem at once, into one reason.
func oneLine(reason string) string {
	var parts []string
	for _, line := range strings.Split(reason, "\n") {
		if line = strings.TrimSuffix(strings.TrimSpace(line), "."); line != "" {
			parts = append(parts, line)
		}
	}
	return strings.Join(parts, "; ")
}

// zipped packs a theme package as the zip archive the theme service takes.
// The files go in a fixed order, so the same package packs the same way.
func zipped(files map[string][]byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, p := range slices.Sorted(maps.Keys(files)) {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: p, Method: zip.Deflate})
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(files[p]); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// keepTheme fetches a theme item's package and has the theme service keep
// its files, which a core.theme that names them needs. Files are kept by
// their contents, so keeping them again changes nothing, and those no theme
// uses go after a while.
func keepTheme(ctx context.Context, svc *modules.Services, catalog store.ID, item string) (*themes.ThemeUpload, error) {
	if svc.Catalogs == nil || svc.Themes == nil {
		return nil, i18n.ErrUnavailable.New("what", "Installing themes")
	}
	files, _, err := themeFiles(ctx, svc.Catalogs, catalog, item)
	if err != nil {
		return nil, err
	}
	archive, err := zipped(files)
	if err != nil {
		return nil, err
	}
	return svc.Themes.Upload(ctx, archive, false)
}

// themeOf reads the id of the theme a core.theme spec holds.
func themeOf(spec themes.ThemeSpec) string {
	var t struct {
		ID string `json:"id"`
	}
	json.Unmarshal(spec.Theme, &t)
	return t.ID
}

// setThemeChange is the change that makes a theme the server's: a new
// core.theme, or the one there is with the theme and its files replaced.
// The brand name and the admin's custom CSS stay, since they aren't the
// theme's.
func setThemeChange(current *store.Object[themes.ThemeSpec, themes.ThemeStatus], up *themes.ThemeUpload, installation store.ID, item string) (changeset.Change, error) {
	spec := themes.ThemeSpec{Theme: up.Theme, Files: up.Files}
	labels := map[string]string{}
	if current != nil {
		spec.BrandName, spec.CustomCSS = current.Spec.BrandName, current.Spec.CustomCSS
		maps.Copy(labels, current.Labels)
	}
	labels[LabelInstallation], labels[LabelRecipe] = string(installation), item
	raw, err := json.Marshal(spec)
	if err != nil {
		return changeset.Change{}, err
	}
	if current == nil {
		return changeset.Change{Op: changeset.OpCreate, Kind: themes.Kind.Name(), ID: store.NewID(themes.Kind.Info().Prefix), Scope: store.ServerScope(), Spec: raw, Labels: labels}, nil
	}
	return changeset.Change{Op: changeset.OpUpdate, Kind: themes.Kind.Name(), ID: current.ID, Spec: raw, Labels: labels, Revision: current.Revision}, nil
}

// resetThemeChange is the change that takes an installed theme off the
// server: the server's theme goes, or, when it has a brand name or custom
// CSS, which are the admin's own, it goes back to Racksail's theme and
// keeps them.
func resetThemeChange(current *store.Object[themes.ThemeSpec, themes.ThemeStatus]) (changeset.Change, error) {
	if current.Spec.BrandName == "" && current.Spec.CustomCSS == "" {
		return changeset.Change{Op: changeset.OpDelete, Kind: themes.Kind.Name(), ID: current.ID, Revision: current.Revision}, nil
	}
	doc, err := json.Marshal(theme.Default())
	if err != nil {
		return changeset.Change{}, err
	}
	raw, err := json.Marshal(themes.ThemeSpec{Theme: doc, BrandName: current.Spec.BrandName, CustomCSS: current.Spec.CustomCSS})
	if err != nil {
		return changeset.Change{}, err
	}
	labels := maps.Clone(current.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	delete(labels, LabelInstallation)
	delete(labels, LabelRecipe)
	return changeset.Change{Op: changeset.OpUpdate, Kind: themes.Kind.Name(), ID: current.ID, Spec: raw, Labels: labels, Revision: current.Revision}, nil
}

// installedTheme returns the server's theme when it is still the one an
// installation set: labelled with it and holding its item's theme.
func installedTheme(ctx context.Context, rd store.Reader, installation store.ID, item string) (*store.Object[themes.ThemeSpec, themes.ThemeStatus], error) {
	current, err := themes.Of(ctx, rd, store.ServerScope())
	if err != nil || current == nil {
		return nil, err
	}
	if current.Labels[LabelInstallation] != string(installation) || themeOf(current.Spec) != item {
		return nil, nil
	}
	return current, nil
}

// ThemePreview is what the marketplace shows of a theme before it is
// installed: its name and colors in light and dark mode.
type ThemePreview struct {
	ID          string          `json:"id" doc:"The theme's id"`
	Name        string          `json:"name" doc:"The theme's name"`
	Version     string          `json:"version" doc:"The theme's version"`
	Author      string          `json:"author,omitempty" doc:"Who made it"`
	Description string          `json:"description,omitempty" doc:"What it is like, in its own words"`
	Light       json.RawMessage `json:"light" doc:"Its colors in light mode, as its theme.yaml sets them"`
	Dark        json.RawMessage `json:"dark" doc:"Its colors in dark mode, as its theme.yaml sets them"`
	Density     string          `json:"density,omitempty" doc:"How dense its controls and tables are"`
	Files       int             `json:"files" doc:"How many files it brings, such as logos and fonts"`
}

// previewOf describes a checked theme package.
func previewOf(pkg *theme.Package) (*ThemePreview, error) {
	light, err := json.Marshal(pkg.Theme.Tokens.Light)
	if err != nil {
		return nil, err
	}
	dark, err := json.Marshal(pkg.Theme.Tokens.Dark)
	if err != nil {
		return nil, err
	}
	return &ThemePreview{
		ID: pkg.Theme.ID, Name: pkg.Theme.Name, Version: pkg.Theme.Version, Author: pkg.Theme.Author, Description: pkg.Theme.Description,
		Light: light, Dark: dark, Density: pkg.Theme.Tokens.Density, Files: len(pkg.Files) - 1,
	}, nil
}
