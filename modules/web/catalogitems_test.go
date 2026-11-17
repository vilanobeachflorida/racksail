package web

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The official catalog has a runtime item for every line sites can run
// on, catalog/runtimes/<runtime>-<line>, whose recipe installs the runtime
// the way the module installs it for sites: PHP from packages.sury.org,
// Node.js, Bun and Deno from their vendors' archives, Python through uv
// and Ruby from Debian. The items are written from the runtimes table, so
// a line added there is a new item and a line dropped goes: go test
// -update rewrites them. PHP lines packages.sury.org doesn't carry are the
// builder's items.

const catalogRuntimes = "../../catalog/runtimes"

// runtimeFacts are what the items say about each runtime besides its
// lines.
type runtimeFacts struct {
	License, Homepage, Source string
	Categories                string
	// Summary and From describe a line; %s is the line or the release.
	Summary, From string
	Icon          string
}

var itemFacts = map[string]runtimeFacts{
	RuntimePHP: {
		License: "PHP-3.01", Homepage: "https://www.php.net/", Source: "https://github.com/php/php-src", Categories: "[php]",
		Summary: "PHP %s from packages.sury.org, the PHP-FPM the server's sites run on.",
		From: "PHP %s as packages.sury.org builds it for Debian, the repository that carries every PHP line side by side: " +
			"PHP-FPM and the command line, with %s. The server's package updates bring the line's patch releases.",
		Icon: phpItemIcon,
	},
	RuntimeNode: {
		License: "MIT", Homepage: "https://nodejs.org/", Source: "https://github.com/nodejs/node", Categories: "[nodejs, javascript]",
		Summary: "Node.js %s, a long-term support line, from nodejs.org's signed releases.",
		From: "Node.js %s from nodejs.org's release archive, checked against the checksum list the Node.js release keys sign, " +
			"into an immutable versioned directory. The line's patch releases follow as nodejs.org publishes them.",
		Icon: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
  <path d="M12 1.5 21.1 6.75v10.5L12 22.5l-9.1-5.25V6.75z" fill="#5FA04E"/>
  <path d="M12 5.2 17.9 8.6v6.8L12 18.8l-5.9-3.4V8.6z" fill="none" stroke="#FFFFFF" stroke-width="1.6" stroke-linejoin="round"/>
  <path d="M12 9.4v5.2" stroke="#FFFFFF" stroke-width="1.6" stroke-linecap="round"/>
</svg>
`,
	},
	RuntimePython: {
		License: "Python-2.0", Homepage: "https://www.python.org/", Source: "https://github.com/python/cpython", Categories: "[python]",
		Summary: "Python %s, installed through uv for the sites and apps that run on it.",
		From: "Python %s as uv installs it from the python-build-standalone builds, into an immutable versioned directory, " +
			"with the newest patch release of the line the server's uv knows.",
		Icon: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
  <rect x="2" y="2" width="12" height="12" rx="4" fill="#3776AB"/>
  <rect x="10" y="10" width="12" height="12" rx="4" fill="#FFD43B"/>
  <circle cx="6.5" cy="6.5" r="1.4" fill="#FFFFFF"/>
  <circle cx="17.5" cy="17.5" r="1.4" fill="#3776AB"/>
</svg>
`,
	},
	RuntimeRuby: {
		License: "BSD-2-Clause", Homepage: "https://www.ruby-lang.org/", Source: "https://github.com/ruby/ruby", Categories: "[ruby]",
		Summary: "Ruby %s from Debian's packages, for the sites and apps that run on it.",
		From: "Ruby %s from Debian 13's packages, with RubyGems and Bundler, under the BSD-2-Clause license Ruby is offered " +
			"under besides its own. Debian's security updates bring its fixes.",
		Icon: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
  <path d="M7 3h10l5 6-10 12L2 9z" fill="#CC342D"/>
  <path d="M2 9h20M7 3l5 18M17 3l-5 18M7 3l-1 6M17 3l1 6" fill="none" stroke="#F4B6B2" stroke-width=".9" stroke-linejoin="round"/>
</svg>
`,
	},
	RuntimeBun: {
		License: "MIT", Homepage: "https://bun.sh/", Source: "https://github.com/oven-sh/bun", Categories: "[javascript, typescript]",
		Summary: "Bun %s, the all-in-one JavaScript runtime, from its pinned release archive.",
		From: "Bun %s, the JavaScript runtime, bundler and package manager, from its release archive on GitHub, pinned by " +
			"its checksum. A newer release comes with a newer Racksail.",
		Icon: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
  <path d="M2.5 15.5C2.5 9.6 6.8 5 12 5s9.5 4.6 9.5 10.5c0 2.2-2.1 3.5-9.5 3.5s-9.5-1.3-9.5-3.5z" fill="#FBF0DF" stroke="#3B3024" stroke-width="1.2"/>
  <circle cx="9" cy="13" r="1.1" fill="#3B3024"/>
  <circle cx="15" cy="13" r="1.1" fill="#3B3024"/>
  <path d="M10.6 15.2c.8.7 2 .7 2.8 0" fill="none" stroke="#3B3024" stroke-width="1" stroke-linecap="round"/>
</svg>
`,
	},
	RuntimeDeno: {
		License: "MIT", Homepage: "https://deno.com/", Source: "https://github.com/denoland/deno", Categories: "[javascript, typescript]",
		Summary: "Deno %s, the JavaScript and TypeScript runtime, from its pinned release archive.",
		From: "Deno %s, the JavaScript and TypeScript runtime, from its release archive on GitHub, pinned by its checksum. " +
			"A newer release comes with a newer Racksail.",
		Icon: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
  <circle cx="12" cy="12" r="10.5" fill="#1E1E1E"/>
  <path d="M5 17.5c1.6-4.8 4.7-7.4 8.6-7.4 2.6 0 4.5 1.3 5.4 3.4" fill="none" stroke="#FFFFFF" stroke-width="1.6" stroke-linecap="round"/>
  <circle cx="14.5" cy="7.5" r="1.2" fill="#FFFFFF"/>
</svg>
`,
	},
}

// phpItemIcon is the PHP items' icon, the same badge the builder's PHP
// items wear.
const phpItemIcon = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
  <ellipse cx="12" cy="12" rx="11" ry="7.5" fill="#777BB4"/>
  <ellipse cx="12" cy="12" rx="10" ry="6.5" fill="none" stroke="#4F5B93" stroke-width=".75"/>
  <path d="M9.5 8.5 6 12l3.5 3.5M14.5 8.5 18 12l-3.5 3.5" fill="none" stroke="#FFFFFF" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round"/>
  <path d="m12.9 7.8-1.8 8.4" stroke="#E2E4EF" stroke-width="1.5" stroke-linecap="round"/>
</svg>
`

// runtimeItem is one line's item.
type runtimeItem struct {
	ID   string
	Info RuntimeInfo
	Line Line
}

// runtimeItems lists an item for every line of every runtime sites run
// on; tools come with the sites and stacks that use them.
func runtimeItems() []runtimeItem {
	var out []runtimeItem
	for _, info := range Runtimes {
		if info.Tool {
			continue
		}
		for _, l := range info.Lines {
			out = append(out, runtimeItem{ID: info.Name + "-" + strings.ReplaceAll(l.Version, ".", "-"), Info: info, Line: l})
		}
	}
	return out
}

// version is what the item installs: the release a pinned line installs,
// or the line, whose patch releases come from the repository or uv.
func (it runtimeItem) version() string {
	if it.Line.Patch != "" {
		return it.Line.Patch
	}
	return it.Line.Version
}

// joinWords lists words as a sentence does.
func joinWords(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// foldText folds text into lines of at most width characters, indented.
func foldText(text, indent string, width int) string {
	var b strings.Builder
	line := indent
	for _, w := range strings.Fields(text) {
		if len(line) > len(indent) && len(line)+1+len(w) > width {
			b.WriteString(strings.TrimRight(line, " ") + "\n")
			line = indent
		}
		if len(line) > len(indent) {
			line += " "
		}
		line += w
	}
	b.WriteString(line + "\n")
	return b.String()
}

func renderRuntimeItem(t *testing.T, it runtimeItem) string {
	t.Helper()
	f, ok := itemFacts[it.Info.Name]
	if !ok {
		t.Fatalf("the catalog doesn't know how to describe %s; add it to itemFacts", it.Info.Name)
	}
	title := it.Info.Title + " " + it.Line.Version
	var description string
	switch it.Info.Name {
	case RuntimePHP:
		var exts []string
		for _, p := range phpPackages(it.Line.Version) {
			if ext := strings.TrimPrefix(p, "php"+it.Line.Version+"-"); ext != "fpm" && ext != "cli" && ext != "common" {
				exts = append(exts, ext)
			}
		}
		description = fmt.Sprintf(f.From, it.Line.Version, joinWords(exts))
	default:
		description = fmt.Sprintf(f.From, it.version())
	}
	description += " Sites on " + title + " run on it as on one the web module installs for them. It stays installed " +
		"while the item is, whether or not a site uses it, and the item uninstalls once no site runs on it."
	if it.Line.EOL != "" {
		eol, err := time.Parse(time.DateOnly, it.Line.EOL)
		if err != nil {
			t.Fatal(err)
		}
		description += fmt.Sprintf(" Upstream fixes %s until %s. Past that it stays available for the sites that can't leave it "+
			"yet, which run in the strictest sandbox with a warning in the panel.", title, eol.Format("2 January 2006"))
	}
	var b strings.Builder
	b.WriteString("# Written from the web module's runtimes by go test ./modules/web -update; edit those instead.\n")
	b.WriteString("format: 1\nkind: runtime\n")
	fmt.Fprintf(&b, "id: %s\nname: %s\nversion: %q\n", it.ID, title, it.version())
	fmt.Fprintf(&b, "summary: %s\n", fmt.Sprintf(f.Summary, it.Line.Version))
	b.WriteString("description: >-\n" + foldText(description, "  ", 110))
	fmt.Fprintf(&b, "license: %s\nlicenseClass: open-source\nhomepage: %s\nsource: %s\n", f.License, f.Homepage, f.Source)
	fmt.Fprintf(&b, "icon: icon.svg\ncategories: %s\nmaintainers: [{name: Racksail maintainers, github: vilanobeachflorida}]\n", f.Categories)
	b.WriteString("requires:\n  modules: [web]\n")
	fmt.Fprintf(&b, "resources:\n  - name: %s\n    kind: %s\n    spec:\n      name: %s\n      version: %q\n", it.Info.Name, Runtime.Name(), it.Info.Name, it.Line.Version)
	fmt.Fprintf(&b, "health:\n  - {type: resource, target: %s}\n", it.Info.Name)
	b.WriteString("upgrade:\n  strategy: in-place\ntests:\n  timeoutSeconds: 900\n")
	return b.String()
}

func TestTheCatalogHasEveryRuntimeLine(t *testing.T) {
	ours := map[string]bool{}
	for _, it := range runtimeItems() {
		ours[it.ID] = true
		dir := filepath.Join(catalogRuntimes, it.ID)
		want := renderRuntimeItem(t, it)
		r, err := recipes.Parse([]byte(want))
		if err != nil {
			t.Fatalf("%s: %v", it.ID, err)
		}
		if _, err := r.Values(r.Tests.Inputs); err != nil {
			t.Fatalf("%s: %v", it.ID, err)
		}
		icon := itemFacts[it.Info.Name].Icon
		if *update {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "recipe.yaml"), []byte(want), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "icon.svg"), []byte(icon), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		got, err := os.ReadFile(filepath.Join(dir, "recipe.yaml"))
		if err != nil {
			t.Errorf("%v (run go test -update to write it)", err)
			continue
		}
		if string(got) != want {
			t.Errorf("%s/recipe.yaml isn't what the runtimes table says now (run go test -update):\n%s", it.ID, want)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "icon.svg")); err != nil || string(got) != icon {
			t.Errorf("%s/icon.svg isn't the %s items' icon (run go test -update): %v", it.ID, it.Info.Title, err)
		}
	}
	// An item of a runtime this module installs, for a line it no longer
	// has, goes with the line.
	entries, err := os.ReadDir(catalogRuntimes)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() || ours[e.Name()] {
			continue
		}
		data, err := os.ReadFile(filepath.Join(catalogRuntimes, e.Name(), "recipe.yaml"))
		if err != nil || !strings.HasPrefix(string(data), "# Written from the web module's runtimes") {
			continue
		}
		if *update {
			if err := os.RemoveAll(filepath.Join(catalogRuntimes, e.Name())); err != nil {
				t.Fatal(err)
			}
			continue
		}
		t.Errorf("%s is the item of a line sites can't use any more (run go test -update to remove it)", e.Name())
	}
}

// readRuntimeItem reads and parses an item as the catalog has it.
func readRuntimeItem(t *testing.T, id string) *recipes.Recipe {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(catalogRuntimes, id, "recipe.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := recipes.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func runtimeObject(t *testing.T, te *testEnv, id store.ID) *store.Object[RuntimeSpec, RuntimeStatusFull] {
	t.Helper()
	res, err := te.Store.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := Runtime.Decode(res)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

// Every item installs its runtime on a simulated server, and the runtime
// passes the item's health checks.
func TestCatalogRuntimesInstall(t *testing.T) {
	for _, it := range runtimeItems() {
		t.Run(it.ID, func(t *testing.T) {
			t.Parallel()
			r := readRuntimeItem(t, it.ID)
			if r.Kind != recipes.KindRuntime || len(r.Resources) != 1 || r.Resources[0].Kind != Runtime.Name() {
				t.Fatalf("kind %s, resources %+v", r.Kind, r.Resources)
			}
			te := newTestEnv(t)
			values, err := r.Values(r.Tests.Inputs)
			if err != nil {
				t.Fatal(err)
			}
			req, err := r.Request(values, store.ServerScope(), te.Kinds)
			if err != nil {
				t.Fatal(err)
			}
			cs := te.MustApply(t, req)
			rt := runtimeObject(t, te, cs.Changes[0].ID)
			if rt.Status.Phase != store.PhaseReady || !rt.Status.Installed {
				t.Fatalf("the runtime is %s: %s", rt.Status.Phase, rt.Status.Message)
			}
			if rt.Spec.Name != it.Info.Name || rt.Spec.Version != it.Line.Version || rt.Spec.Ref != runtimeRef(it.Info.Name, it.Line.Version, "") {
				t.Errorf("the runtime: %+v", rt.Spec)
			}
			if it.Line.Patch != "" && rt.Status.Patch != it.Line.Patch {
				t.Errorf("installed %s %s, not %s", it.Info.Title, rt.Status.Patch, it.Line.Patch)
			}
			if got := rt.Status.Legacy; got != it.Line.Legacy(time.Now()) {
				t.Errorf("legacy %v, though the line's end of life is %q", got, it.Line.EOL)
			}
			if rt.Labels["racksail.com/recipe"] != it.ID {
				t.Errorf("the runtime's labels: %v", rt.Labels)
			}
			if len(r.Health) == 0 {
				t.Fatal("no health checks")
			}
			for _, hc := range r.Health {
				if hc.Type != recipes.HealthResource || hc.Target != r.Resources[0].Name {
					t.Errorf("a %s check of %s, which a runtime has nothing to answer", hc.Type, hc.Target)
				}
			}
		})
	}
}

// installItem installs an item as the recipe engine does, with a server
// installation that lists what it created and labels it.
func installItem(t *testing.T, te *testEnv, id string) (inst, rt store.ID) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(catalogRuntimes, id, "recipe.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := recipes.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	values, err := r.Values(r.Tests.Inputs)
	if err != nil {
		t.Fatal(err)
	}
	req, err := r.Request(values, store.ServerScope(), te.Kinds)
	if err != nil {
		t.Fatal(err)
	}
	inst = store.NewID(recipes.ServerInstallationKind.Info().Prefix)
	spec := recipes.InstallationSpec{
		Source: recipes.SourceModule, Module: "web", Item: r.ID, ItemKind: r.Kind, Name: r.Name, Version: r.Version,
		License: r.License, LicenseClass: r.LicenseClass, RecipeSHA256: fmt.Sprintf("%x", sha256.Sum256(data)), Recipe: string(data),
	}
	for i, ch := range req.Changes {
		ch.Labels[installationLabel] = string(inst)
		req.Changes[i] = ch
		spec.Resources = append(spec.Resources, recipes.InstalledResource{Name: r.Resources[i].Name, Kind: ch.Kind, ID: ch.ID})
	}
	req.Changes = append([]changeset.Change{{
		Op: changeset.OpCreate, Kind: recipes.ServerInstallationKind.Info().Name, ID: inst, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, spec), Labels: map[string]string{"racksail.com/recipe": r.ID},
	}}, req.Changes...)
	te.MustApply(t, req)
	return inst, spec.Resources[0].ID
}

// uninstall asks to remove an installation and what it created, as
// uninstalling the item does.
func uninstall(te *testEnv, t *testing.T, inst, rt store.ID) error {
	t.Helper()
	_, err := te.Submit(t, changeset.Request{Title: "Uninstall", Changes: []changeset.Change{
		{Op: changeset.OpDelete, Kind: recipes.ServerInstallationKind.Info().Name, ID: inst},
		{Op: changeset.OpDelete, Kind: Runtime.Name(), ID: rt},
	}})
	return err
}

// A runtime an item installed stays while the item is installed, though
// no site runs on it, serves the sites that come to run on it, and stays
// for them when the item is uninstalled from under them.
func TestRuntimeItemsStayWhileInstalled(t *testing.T) {
	te := newTestEnvWith(t, testEnvOptions{Kinds: []store.Kind{recipes.ServerInstallationKind}})
	inst, rtID := installItem(t, te, "php-8-4")
	if rt := runtimeObject(t, te, rtID); rt.Status.Phase != store.PhaseReady {
		t.Fatalf("the runtime is %s: %s", rt.Status.Phase, rt.Status.Message)
	}
	static := te.create(t, SiteSpec{Name: "docs", Domains: []SiteDomain{{Name: "docs.example.com"}}, Stack: StackStatic}, nil)
	if rt := runtimeObject(t, te, rtID); rt.Deleted() {
		t.Fatal("a site that needs no PHP removed the PHP the item installed")
	}
	shop := te.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackPHP, Runtime: RuntimeRef{Version: "8.4"},
		PHP: PHPSettings{Extensions: []string{"redis"}}}, nil)
	if shop.Status.Phase != store.PhaseReady {
		t.Fatalf("the PHP site is %s: %s", shop.Status.Phase, shop.Status.Message)
	}
	if rt := runtimeObject(t, te, rtID); !slices.Contains(rt.Spec.Extensions, "redis") {
		t.Fatalf("the site's extension isn't on the item's PHP: %v", rt.Spec.Extensions)
	}
	// Upgrading the item writes its recipe's spec, which has none of the
	// sites' extensions; they stay.
	rt := runtimeObject(t, te, rtID)
	te.MustApply(t, changeset.Request{Title: "Upgrade PHP 8.4", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Runtime.Name(), ID: rtID, Revision: rt.Revision,
		Spec: modulestest.JSON(t, RuntimeSpec{Name: RuntimePHP, Version: "8.4"}), Labels: rt.Labels,
	}}})
	if rt := runtimeObject(t, te, rtID); !slices.Contains(rt.Spec.Extensions, "redis") || rt.Status.Phase != store.PhaseReady {
		t.Fatalf("after the upgrade, the item's PHP is %s with %v", rt.Status.Phase, rt.Spec.Extensions)
	}
	all, _, err := Runtime.List(context.Background(), te.Store, store.Query{Kind: Runtime.Name(), Limit: store.MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	php := slices.DeleteFunc(all, func(rt *store.Object[RuntimeSpec, RuntimeStatusFull]) bool {
		return rt.Deleted() || rt.Spec.Name != RuntimePHP
	})
	if len(php) != 1 || php[0].ID != rtID {
		t.Fatalf("the PHP site runs on its own PHP instead of the item's: %d PHP runtimes", len(php))
	}

	err = uninstall(te, t, inst, rtID)
	var ie *i18n.Error
	if !errors.As(err, &ie) || !strings.Contains(ie.Message, "Sites still run on PHP 8.4") {
		t.Fatalf("uninstalling the item from under a site: %v", err)
	}
	if rt := runtimeObject(t, te, rtID); rt.Deleted() {
		t.Fatal("the refused uninstall removed the runtime")
	}

	te.MustApply(t, changeset.Request{Title: "Delete the shop", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Site.Name(), ID: shop.ID}}})
	te.MustApply(t, changeset.Request{Title: "Delete the docs", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Site.Name(), ID: static.ID}}})
	if rt := runtimeObject(t, te, rtID); rt.Deleted() {
		t.Fatal("the last PHP site going removed the PHP the item installed")
	}
	if err := uninstall(te, t, inst, rtID); err != nil {
		t.Fatalf("uninstalling the item once no site needs it: %v", err)
	}
	// Once removed from the server, the runtime is purged.
	if res, err := te.Store.Get(context.Background(), rtID); err == nil && !res.Deleted() {
		t.Fatal("uninstalling the item kept its runtime")
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
}
