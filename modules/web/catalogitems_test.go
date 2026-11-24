package web

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/recipes/recipestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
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
	// Summary and From describe a line, Ended a line past its end of
	// life; %s is the line. NoEnd says, of a line whose title is %s, that
	// its project publishes no end of life for it, for the runtimes whose
	// lines have none in the table.
	Summary, Ended, From string
	NoEnd                string
	Icon                 string
}

var itemFacts = map[string]runtimeFacts{
	RuntimePHP: {
		License: "PHP-3.01", Homepage: "https://www.php.net/", Source: "https://github.com/php/php-src", Categories: "[php]",
		Summary: "PHP %s from packages.sury.org, the PHP-FPM the server's sites run on.",
		Ended:   "PHP %s, at its end of life, from packages.sury.org for the sites that still run on it.",
		From: "PHP %s as packages.sury.org builds it for Debian, the repository that carries every PHP line side by side: " +
			"PHP-FPM and the command line, with %s. The server's package updates bring the line's patch releases.",
		Icon: phpItemIcon,
	},
	RuntimeNode: {
		License: "MIT", Homepage: "https://nodejs.org/", Source: "https://github.com/nodejs/node", Categories: "[nodejs, javascript]",
		Summary: "Node.js %s, a long-term support line, from nodejs.org's signed releases.",
		Ended:   "Node.js %s, at its end of life, from nodejs.org's signed releases for the sites that still run on it.",
		From: "Node.js %s from nodejs.org's release archives, checked against the checksum list the Node.js release keys sign, " +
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
		Ended:   "Python %s, at its end of life, installed through uv for the sites and apps that still run on it.",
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
		Ended:   "Ruby %s, at its end of life, from Debian's packages for the sites and apps that still run on it.",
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
		Ended:   "Bun %s, at its end of life, from its pinned release archive for the sites that still run on it.",
		From: "Bun %s, the JavaScript runtime, bundler and package manager, from its release archives on GitHub, pinned by " +
			"checksum: the newest release of the line Racksail knows, and a newer one with a newer Racksail.",
		NoEnd: "No end of life is published for %s: Bun fixes only its newest release.",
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
		Ended:   "Deno %s, at its end of life, from its pinned release archive for the sites that still run on it.",
		From: "Deno %s, the JavaScript and TypeScript runtime, from its release archives on GitHub, pinned by checksum: " +
			"the newest release of the line Racksail knows, and a newer one with a newer Racksail.",
		NoEnd: "No end of life is published for %s: Deno fixes its newest releases.",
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

// version is the item's version: the line, whose patch releases the
// server takes on its own, from the package repository, uv or the pins of
// the Racksail it runs. An upgrade of the item is a new revision of its
// recipe, which never moves the runtime to another release.
func (it runtimeItem) version() string { return it.Line.Version }

// runtimeHeader starts every item the runtimes table writes.
const runtimeHeader = "# Written from the web module's runtimes by go test ./modules/web -update; edit those instead.\n"

// legacyPolicy is what happens to the sites on a line past its end of
// life, as the module's legacy policy has it.
const legacyPolicy = "it stays available for the sites that can't leave it yet, which run in the strictest sandbox, with the " +
	"web application firewall blocking attacks whatever their own setting, and a warning in the panel."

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
		description = fmt.Sprintf(f.From, it.Line.Version, recipestest.JoinWords(exts))
	default:
		description = fmt.Sprintf(f.From, it.Line.Version)
	}
	description += " Sites on " + title + " run on it as on one the web module installs for them. It stays installed " +
		"while the item is, whether or not a site uses it. Uninstalling the item removes it when no site runs on it, and " +
		"otherwise leaves it to the sites, which keep it until the last of them moves to another version."
	summary := fmt.Sprintf(f.Summary, it.Line.Version)
	if it.Line.EOL != "" {
		// What an item says of the line's end of life holds whatever the day:
		// a line that ended by the items' day says so, and one whose end
		// comes later says when, which stays true past it.
		day, err := recipestest.Day(it.Line.EOL)
		if err != nil {
			t.Fatal(err)
		}
		ended, err := recipestest.Ended(it.Line.EOL)
		if err != nil {
			t.Fatal(err)
		}
		if ended {
			summary = fmt.Sprintf(f.Ended, it.Line.Version)
			description += fmt.Sprintf(" %s reached its end of life on %s: upstream no longer fixes it, even for security, and %s",
				title, day, legacyPolicy)
		} else {
			description += fmt.Sprintf(" Upstream fixes %s until its end of life on %s; past that %s", title, day, legacyPolicy)
		}
	} else {
		if f.NoEnd == "" {
			t.Fatalf("%s has no end of life; give the line its end in the runtimes table, or say in itemFacts that none is published", it.ID)
		}
		description += " " + fmt.Sprintf(f.NoEnd, title)
	}
	var b strings.Builder
	b.WriteString(runtimeHeader)
	b.WriteString("format: 1\nkind: runtime\n")
	fmt.Fprintf(&b, "id: %s\nname: %s\nversion: %q\n", it.ID, title, it.version())
	fmt.Fprintf(&b, "summary: %s\n", summary)
	b.WriteString("description: >-\n" + recipestest.Fold(description, "  ", 110))
	fmt.Fprintf(&b, "license: %s\nlicenseClass: open-source\nhomepage: %s\nsource: %s\n", f.License, f.Homepage, f.Source)
	fmt.Fprintf(&b, "icon: icon.svg\ncategories: %s\nmaintainers: [{name: Racksail maintainers, github: vilanobeachflorida}]\n", f.Categories)
	b.WriteString("requires:\n  modules: [web]\n")
	fmt.Fprintf(&b, "resources:\n  - name: %s\n    kind: %s\n    spec:\n      name: %s\n      version: %q\n", it.Info.Name, Runtime.Name(), it.Info.Name, it.Line.Version)
	fmt.Fprintf(&b, "health:\n  - {type: resource, target: %s}\n", it.Info.Name)
	b.WriteString("upgrade:\n  strategy: in-place\ntests:\n  timeoutSeconds: 900\n")
	return b.String()
}

// TestTheCatalogHasEveryRuntimeLine writes or checks the items, and
// removes those of lines the table no longer has. Items of the builder's
// lines, written from its own tables, are left to it.
func TestTheCatalogHasEveryRuntimeLine(t *testing.T) {
	var items []recipestest.Item
	for _, it := range runtimeItems() {
		want := renderRuntimeItem(t, it)
		r, err := recipes.Parse([]byte(want))
		if err != nil {
			t.Fatalf("%s: %v", it.ID, err)
		}
		if _, err := r.Values(r.Tests.Inputs); err != nil {
			t.Fatalf("%s: %v", it.ID, err)
		}
		items = append(items, recipestest.Item{ID: it.ID, Recipe: want, Icon: itemFacts[it.Info.Name].Icon})
	}
	recipestest.Writer{Dir: catalogRuntimes, Header: runtimeHeader, Command: "go test ./modules/web -update", Update: *update}.Sync(t, items)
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

// runtimeItemEnv is the panel with the recipe engine, which installs,
// upgrades and uninstalls the catalog's items as the marketplace does,
// asking the modules what still uses what it would remove, as the panel
// does. Here the items come from the module rather than from a catalog,
// which the engine treats alike: the module's files map can take a new
// revision of an item.
func runtimeItemEnv(t *testing.T, ids ...string) (*testEnv, *recipes.Engine, fstest.MapFS) {
	t.Helper()
	files := fstest.MapFS{}
	for _, id := range ids {
		data, err := os.ReadFile(filepath.Join(catalogRuntimes, id, "recipe.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		files[id+".yaml"] = &fstest.MapFile{Data: data}
	}
	var engine *recipes.Engine
	var te *testEnv
	te = newTestEnvWith(t, testEnvOptions{
		Kinds: []store.Kind{recipes.InstallationKind, recipes.ServerInstallationKind},
		Reconcilers: func(svc *modules.Services) []reconcile.Reconciler {
			engine = recipes.NewEngine(recipes.EngineOptions{
				Store: svc.Store, Kinds: svc.Kinds, Logger: slog.New(slog.DiscardHandler),
				ModuleRecipes: func(id string) (fs.FS, bool) { return files, id == "web" },
				ModuleOn:      func(id string) bool { return svc.Modules.State(id).IsOn() },
				InUse: func(ctx context.Context, r *store.Resource) (bool, error) {
					return modules.InUseOf(te.Registry)(ctx, r)
				},
			})
			return engine.Reconcilers()
		},
	})
	return te, engine, files
}

// installRuntimeItem installs an item through the engine and returns its
// installation and the runtime it holds.
func installRuntimeItem(t *testing.T, te *testEnv, engine *recipes.Engine, id string) (inst, rt store.ID) {
	t.Helper()
	req, err := engine.InstallRequest(context.Background(), recipes.InstallInput{Source: recipes.Source{Module: "web", Item: id}, Scope: store.ServerScope()})
	if err != nil {
		t.Fatal(err)
	}
	if want := "Install " + readRuntimeItem(t, id).Name; req.Title != want {
		t.Errorf("the install is called %q, not %q", req.Title, want)
	}
	te.MustApply(t, req)
	inst = req.Changes[0].ID
	obj, err := engine.Installation(context.Background(), inst)
	if err != nil {
		t.Fatal(err)
	}
	if len(obj.Spec.Resources) != 1 || obj.Spec.Resources[0].Kind != Runtime.Name() {
		t.Fatalf("the installation holds %+v", obj.Spec.Resources)
	}
	return inst, obj.Spec.Resources[0].ID
}

// runtimesOf lists the runtimes of a runtime that aren't deleted.
func runtimesOf(t *testing.T, te *testEnv, name string) []*store.Object[RuntimeSpec, RuntimeStatusFull] {
	t.Helper()
	all, _, err := Runtime.List(context.Background(), te.Store, store.Query{Kind: Runtime.Name(), Limit: store.MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(all, func(rt *store.Object[RuntimeSpec, RuntimeStatusFull]) bool {
		return rt.Deleted() || rt.Spec.Name != name
	})
}

// gone reports whether a resource was removed: deleted and purged, or on
// its way.
func gone(t *testing.T, te *testEnv, id store.ID) bool {
	t.Helper()
	res, err := te.Store.Get(context.Background(), id)
	if errors.Is(err, store.ErrNotFound) {
		return true
	}
	if err != nil {
		t.Fatal(err)
	}
	return res.Deleted()
}

func deleteSite(t *testing.T, te *testEnv, id store.ID) {
	t.Helper()
	te.MustApply(t, changeset.Request{Title: "Delete a site", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Site.Name(), ID: id}}})
}

// A runtime an item installed stays while the item is installed, though
// no site runs on it, serves the sites that come to run on it and keeps
// what they asked for through an upgrade of the item. Uninstalling the
// item leaves it to the sites that run on it, which keep it until the last
// of them goes; removing the module with its data takes it with them.
func TestRuntimeItemsStayWhileInstalled(t *testing.T) {
	ctx := context.Background()
	te, engine, files := runtimeItemEnv(t, "php-8-4")
	inst, rtID := installRuntimeItem(t, te, engine, "php-8-4")
	if rt := runtimeObject(t, te, rtID); rt.Status.Phase != store.PhaseReady || rt.Labels[installationLabel] != string(inst) {
		t.Fatalf("the runtime is %s, labelled %v: %s", rt.Status.Phase, rt.Labels, rt.Status.Message)
	}
	static := te.create(t, SiteSpec{Name: "docs", Domains: []SiteDomain{{Name: "docs.example.com"}}, Stack: StackStatic}, nil)
	if gone(t, te, rtID) {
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

	// A new revision of the item rewrites the runtime from its recipe, which
	// sets neither the sites' extensions nor the ref the runtime is found
	// by; both stay, and the next site on the line runs on it too.
	files["php-8-4.yaml"] = &fstest.MapFile{Data: recipestest.NextRevision(t, files["php-8-4.yaml"].Data)}
	req, err := engine.UpgradeRequest(ctx, inst, recipes.UpgradeInput{})
	if err != nil {
		t.Fatal(err)
	}
	if req.Title != "Upgrade PHP 8.4" {
		t.Errorf("the upgrade is called %q", req.Title)
	}
	te.MustApply(t, req)
	rt := runtimeObject(t, te, rtID)
	if rt.Spec.Ref != "php/8.4" || !slices.Contains(rt.Spec.Extensions, "redis") || rt.Status.Phase != store.PhaseReady || rt.Labels[installationLabel] != string(inst) {
		t.Fatalf("after the upgrade, the item's PHP is %s with %+v, labelled %v", rt.Status.Phase, rt.Spec, rt.Labels)
	}
	blog := te.create(t, SiteSpec{Name: "blog", Domains: []SiteDomain{{Name: "blog.example.com"}}, Stack: StackPHP, Runtime: RuntimeRef{Version: "8.4"},
		PHP: PHPSettings{Extensions: []string{"apcu"}}}, nil)
	if blog.Status.Phase != store.PhaseReady {
		t.Fatalf("the second PHP site is %s: %s", blog.Status.Phase, blog.Status.Message)
	}
	if php := runtimesOf(t, te, RuntimePHP); len(php) != 1 || php[0].ID != rtID || !slices.Contains(php[0].Spec.Extensions, "apcu") {
		t.Fatalf("the PHP sites don't share the item's PHP: %d PHP runtimes", len(php))
	}
	remove, err := te.Manager.RemoveRequest(ctx, "web", "web", false)
	if err != nil {
		t.Fatal(err)
	}
	remove.DryRun = true
	if _, err := te.Submit(t, remove); err != nil {
		t.Fatalf("removing the module with its data: %v", err)
	}

	// Uninstalling the item while sites run on its runtime leaves the
	// runtime to them, detached from the item.
	req, err = engine.UninstallRequest(ctx, inst, recipes.UninstallInput{})
	if err != nil {
		t.Fatal(err)
	}
	if ch := req.Changes[0]; ch.ID != rtID || ch.Op != changeset.OpUpdate || ch.Labels["racksail.com/kept-from"] != "php-8-4" {
		t.Fatalf("uninstalling the item from under its sites does %s to %s, labelled %v", ch.Op, ch.ID, ch.Labels)
	}
	te.MustApply(t, req)
	rt = runtimeObject(t, te, rtID)
	if rt.Deleted() || rt.Status.Phase != store.PhaseReady || rt.Labels[installationLabel] != "" || !slices.Contains(rt.Spec.Extensions, "apcu") {
		t.Fatalf("after the uninstall, the sites' PHP is %s with %+v, labelled %v", rt.Status.Phase, rt.Spec, rt.Labels)
	}
	if !gone(t, te, inst) {
		t.Error("the uninstall kept the installation")
	}

	// From then on the runtime is the sites' as if one of them had
	// installed it: it stays while one of them runs on it.
	deleteSite(t, te, shop.ID)
	deleteSite(t, te, static.ID)
	if gone(t, te, rtID) {
		t.Fatal("a PHP site going removed the PHP another runs on")
	}
	deleteSite(t, te, blog.ID)
	if !gone(t, te, rtID) {
		t.Fatal("the last PHP site going kept the PHP the item left to the sites")
	}
}

// Uninstalling an item no site uses removes its runtime. When a site
// comes to run on the runtime after the uninstall was prepared, applying
// it is refused rather than remove the runtime from under the site, and
// uninstalling again leaves the runtime to the site.
func TestRuntimeItemUninstallsLookAtTheSitesAgain(t *testing.T) {
	ctx := context.Background()
	te, engine, _ := runtimeItemEnv(t, "php-8-3", "node-24")
	inst, rtID := installRuntimeItem(t, te, engine, "php-8-3")
	stale, err := engine.UninstallRequest(ctx, inst, recipes.UninstallInput{})
	if err != nil {
		t.Fatal(err)
	}
	if ch := stale.Changes[0]; ch.ID != rtID || ch.Op != changeset.OpDelete {
		t.Fatalf("uninstalling an item no site uses does %s to %s", ch.Op, ch.ID)
	}
	shop := te.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackPHP, Runtime: RuntimeRef{Version: "8.3"}}, nil)
	if shop.Status.Phase != store.PhaseReady {
		t.Fatalf("the PHP site is %s: %s", shop.Status.Phase, shop.Status.Message)
	}
	if _, err := te.Submit(t, stale); !errors.Is(err, ErrRuntimeInUse) || !strings.Contains(i18n.From(err).Message, "Sites run on PHP 8.3 now") {
		t.Fatalf("removing the runtime from under the site that came to it: %v", err)
	}
	if gone(t, te, rtID) {
		t.Fatal("the refused uninstall removed the runtime")
	}
	req, err := engine.UninstallRequest(ctx, inst, recipes.UninstallInput{})
	if err != nil {
		t.Fatal(err)
	}
	te.MustApply(t, req)
	if gone(t, te, rtID) || !gone(t, te, inst) {
		t.Fatal("uninstalling again didn't leave the runtime to the site")
	}

	node, nodeID := installRuntimeItem(t, te, engine, "node-24")
	req, err = engine.UninstallRequest(ctx, node, recipes.UninstallInput{})
	if err != nil {
		t.Fatal(err)
	}
	te.MustApply(t, req)
	if !gone(t, te, nodeID) {
		t.Fatal("uninstalling an item no site uses kept its runtime")
	}
}

// The refusal names the runtime as people know it.
func TestRuntimeInUseNamesTheRuntime(t *testing.T) {
	for _, c := range []struct {
		spec RuntimeSpec
		def  *i18n.Def
		want string
	}{
		{RuntimeSpec{Name: RuntimePHP, Version: "8.4"}, ErrRuntimeInUse, "Sites run on PHP 8.4 now."},
		{RuntimeSpec{Name: RuntimeGit, Version: "debian"}, ErrRuntimeInUse, "Sites run on Git now."},
		{RuntimeSpec{Name: RuntimePHP, Version: "8.4", Build: "0123456789abcdef0123"}, ErrBuildInUse, "Sites run on the PHP build 0123456789ab now."},
		{RuntimeSpec{Name: "erlang", Version: "27"}, ErrRuntimeInUse, "Sites run on erlang 27 now."},
	} {
		err := runtimeInUse(c.spec)
		if !errors.Is(err, c.def) || !strings.HasPrefix(i18n.From(err).Message, c.want) {
			t.Errorf("%+v: %v", c.spec, err)
		}
	}
	// Only runtimes are the module's to say whether sites use.
	te := newTestEnv(t)
	if used, err := te.mod.InUse(context.Background(), &store.Resource{Meta: store.Meta{Kind: Site.Name()}}); used || err != nil {
		t.Errorf("a site is in use: %v, %v", used, err)
	}
}

// Removing the module with its data deletes the runtime an item installed
// along with the sites on it, in whatever order the change set lists them,
// and uninstalling the item afterwards has nothing of the module's left to
// check.
func TestRemovingTheModuleTakesItemRuntimes(t *testing.T) {
	ctx := context.Background()
	te, engine, _ := runtimeItemEnv(t, "node-24")
	inst, rtID := installRuntimeItem(t, te, engine, "node-24")
	te.create(t, SiteSpec{Name: "app", Domains: []SiteDomain{{Name: "app.example.com"}}, Stack: StackNode, Runtime: RuntimeRef{Version: "24"}}, nil)
	req, err := te.Manager.RemoveRequest(ctx, "web", "web", false)
	if err != nil {
		t.Fatal(err)
	}
	te.MustApply(t, req)
	if !gone(t, te, rtID) {
		t.Fatal("removing the module with its data kept the item's runtime")
	}
	req, err = engine.UninstallRequest(ctx, inst, recipes.UninstallInput{})
	if err != nil {
		t.Fatal(err)
	}
	te.MustApply(t, req)
}

// Installing an item for a line a site installed already takes over the
// site's runtime, with the extensions it has, rather than fail on it: the
// installation holds it from then on, and it stays when the site goes. A
// second install can't take it from the first, so it fails on the line as
// an install of a line installed already always has.
func TestRuntimeItemsTakeOverTheirLine(t *testing.T) {
	ctx := context.Background()
	te, engine, _ := runtimeItemEnv(t, "php-8-3")
	shop := te.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackPHP, Runtime: RuntimeRef{Version: "8.3"},
		PHP: PHPSettings{Extensions: []string{"redis"}}}, nil)
	before := runtimesOf(t, te, RuntimePHP)
	if len(before) != 1 {
		t.Fatalf("the site installed %d PHP runtimes", len(before))
	}
	inst, rtID := installRuntimeItem(t, te, engine, "php-8-3")
	if rtID != before[0].ID {
		t.Fatalf("the item made %s rather than take over the site's %s", rtID, before[0].ID)
	}
	rt := runtimeObject(t, te, rtID)
	if rt.Labels[installationLabel] != string(inst) || rt.Spec.Ref != "php/8.3" || !slices.Contains(rt.Spec.Extensions, "redis") || rt.Status.Phase != store.PhaseReady {
		t.Fatalf("the runtime taken over is %s with %+v, labelled %v", rt.Status.Phase, rt.Spec, rt.Labels)
	}
	if php := runtimesOf(t, te, RuntimePHP); len(php) != 1 {
		t.Fatalf("%d PHP runtimes after the item took over the line", len(php))
	}
	deleteSite(t, te, shop.ID)
	if gone(t, te, rtID) {
		t.Fatal("the site going removed the runtime the item took over")
	}

	req, err := engine.InstallRequest(ctx, recipes.InstallInput{Source: recipes.Source{Module: "web", Item: "php-8-3"}, Scope: store.ServerScope()})
	if err != nil {
		t.Fatal(err)
	}
	if req.Changes[1].Op != changeset.OpCreate {
		t.Fatalf("a second install of the item takes over %s, which the first holds", req.Changes[1].ID)
	}
	if _, err := te.Submit(t, req); !errors.Is(err, ErrRuntimeTaken) || !strings.Contains(i18n.From(err).Message, "php/8.3") {
		t.Fatalf("a second install of the item: %v", err)
	}
	if php := runtimesOf(t, te, RuntimePHP); len(php) != 1 || php[0].ID != rtID || php[0].Labels[installationLabel] != string(inst) {
		t.Fatalf("after the second install, %d PHP runtimes", len(php))
	}
}
