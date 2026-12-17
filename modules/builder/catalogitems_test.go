package builder

import (
	"context"
	"encoding/json"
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

	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/recipes/recipestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The official catalog has an item for each line of each runtime,
// catalog/runtimes/<runtime>-<line>. The lines the web module installs
// itself, such as PHP from packages.sury.org, are its items; the builder's
// are the lines only it can make, such as PHP 5.4 or Ruby 3.4, whose recipe
// is the line's popular build, which Racksail's registry has prebuilt: for
// PHP, with the extensions most sites need. An item names its line and the
// extensions, and no release of either, since the catalog reaches servers
// before the Racksail that knows a new release does, and they would refuse
// an item that names one. Each builds the newest releases it knows, and
// moves to the next ones with the update of Racksail that brings them. The
// items are written from the builder's tables: go test -update rewrites
// them, after the web module's are written, since the builder leaves the
// lines the catalog has other items for to those.

const catalogRuntimes = "../../catalog/runtimes"

// builderHeader starts every item the builder's tables write.
const builderHeader = "# Written from the builder's tables by go test ./modules/builder -update; edit those instead.\n"

// phpIcon is the icon of the PHP items: an elephant-free badge in PHP's
// purple with a pair of angle brackets.
const phpIcon = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
  <ellipse cx="12" cy="12" rx="11" ry="7.5" fill="#777BB4"/>
  <ellipse cx="12" cy="12" rx="10" ry="6.5" fill="none" stroke="#4F5B93" stroke-width=".75"/>
  <path d="M9.5 8.5 6 12l3.5 3.5M14.5 8.5 18 12l-3.5 3.5" fill="none" stroke="#FFFFFF" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round"/>
  <path d="m12.9 7.8-1.8 8.4" stroke="#E2E4EF" stroke-width="1.5" stroke-linecap="round"/>
</svg>
`

// legacyPolicy is what happens to the sites on a line past its end of
// life, as the web module treats the builds of such a line.
const legacyPolicy = "it stays available for the sites that can't leave it yet, which run in the strictest sandbox, with the " +
	"web application firewall blocking attacks whatever their own setting, and a warning in the panel."

// lineEnds are the days upstream stops fixing the lines whose items the
// builder writes, from each project's published schedule, by item. The
// items name the day, or say it came, as of recipestest.ItemsAsOf rather
// than the day the tests run, so what they say holds whatever the day.
var lineEnds = map[string]string{
	"php-5-4":     "2015-09-03",
	"php-5-5":     "2016-07-21",
	"python-3-15": "2031-10-31",
	"ruby-3-1":    "2025-03-26",
	"ruby-3-2":    "2026-03-31",
	"ruby-3-4":    "2028-03-31",
	"ruby-4-0":    "2029-03-31",
}

// lineEnd says whether a release's line reached its end of life as of
// recipestest.ItemsAsOf, and when it does.
func lineEnd(t *testing.T, rel Release) (ended bool, day string) {
	t.Helper()
	eol, ok := lineEnds[itemID(rel)]
	if !ok {
		t.Fatalf("%s has no end of life; add the day upstream stops fixing the line to lineEnds", itemID(rel))
	}
	ended, err := recipestest.Ended(eol)
	if err != nil {
		t.Fatalf("%s: %v", itemID(rel), err)
	}
	if day, err = recipestest.Day(eol); err != nil {
		t.Fatalf("%s: %v", itemID(rel), err)
	}
	return ended, day
}

// endOfLife is what an item says of its line's end of life: that it came,
// and what that means for the sites on it, or when it comes and what it
// will mean, which stays true past it.
func endOfLife(t *testing.T, rel Release, title string) (ended bool, sentence string) {
	t.Helper()
	ended, day := lineEnd(t, rel)
	if ended {
		return true, fmt.Sprintf(" %s reached its end of life on %s: upstream no longer fixes it, even for security, and %s", title, day, legacyPolicy)
	}
	return false, " The server gets the newest release of the line that its Racksail knows, and moves to the next one when an update of " +
		"Racksail brings it; a site keeps the build its settings name until they name the new one. " +
		fmt.Sprintf("Upstream fixes %s until its end of life on %s; past that %s", title, day, legacyPolicy)
}

// popularBuild returns the popular build of a release, for PHP the one with
// the most extensions.
func popularBuild(t *testing.T, rel Release) RecipeContent {
	t.Helper()
	var found RecipeContent
	for _, c := range PopularRecipes() {
		if c.Runtime == rel.Runtime && c.Version == rel.Version && (found.Version == "" || len(c.Extensions) > len(found.Extensions)) {
			found = c
		}
	}
	if found.Version == "" {
		t.Fatalf("%s %s has no popular build", rel.Runtime, rel.Version)
	}
	return found
}

func renderPHPItem(t *testing.T, rel Release) string {
	t.Helper()
	deb, _ := Debian(rel.Debian)
	line := rel.Line()
	var names []string
	for _, e := range popularBuild(t, rel).Extensions {
		names = append(names, e.Name)
	}
	summary, version := "PHP "+line+" with the extensions most sites need, prebuilt and signed for amd64 and arm64.", line
	ended, eol := endOfLife(t, rel, "PHP "+line)
	if ended {
		summary, version = "PHP "+line+", at its end of life, with the extensions the applications that still need it use.", rel.Version
	}
	description := fmt.Sprintf("PHP %s with %s, besides the extensions every build has. The builder downloads it prebuilt and "+
		"signed by Racksail's builds workflow, or compiles it on the server in a Debian %s build root.",
		version, recipestest.JoinWords(names), deb.Version) + eol
	var b strings.Builder
	b.WriteString(builderHeader)
	b.WriteString("format: 1\nkind: runtime\n")
	fmt.Fprintf(&b, "id: %s\nname: PHP %s\nversion: %q\n", itemID(rel), line, line)
	fmt.Fprintf(&b, "summary: %s\n", summary)
	b.WriteString("description: >-\n" + recipestest.Fold(description, "  ", 110))
	b.WriteString("license: PHP-3.01\nlicenseClass: open-source\nhomepage: https://www.php.net/\nsource: https://github.com/php/php-src\n")
	b.WriteString("icon: icon.svg\ncategories: [php]\nmaintainers: [{name: Racksail maintainers, github: vilanobeachflorida}]\n")
	b.WriteString("requires:\n  modules: [builder]\n")
	b.WriteString("resources:\n  - name: php\n    kind: builder.recipe\n    spec:\n      runtime: php\n")
	fmt.Fprintf(&b, "      version: %q\n      extensions:\n", line)
	for _, name := range names {
		fmt.Fprintf(&b, "        - {name: %s}\n", name)
	}
	b.WriteString("health:\n  - {type: resource, target: php}\ntests:\n  timeoutSeconds: 3600\n")
	return b.String()
}

// buildFacts are what the items of a runtime besides PHP say about it.
// They wear the icon of the web module's items of the runtime.
type buildFacts struct {
	License, Homepage, Source, Categories, From string
}

var builtRuntimes = map[string]buildFacts{
	Node: {
		License: "MIT", Homepage: "https://nodejs.org/", Source: "https://github.com/nodejs/node", Categories: "[nodejs, javascript]",
		From: "the project's own binaries, checked against the checksum list the Node.js release keys sign",
	},
	Python: {
		License: "Python-2.0", Homepage: "https://www.python.org/", Source: "https://github.com/python/cpython", Categories: "[python]",
		From: "python.org's sources",
	},
	Ruby: {
		License: "BSD-2-Clause", Homepage: "https://www.ruby-lang.org/", Source: "https://github.com/ruby/ruby", Categories: "[ruby]",
		From: "the sources on cache.ruby-lang.org, under the BSD-2-Clause license Ruby is offered under besides its own",
	},
}

func renderBuildItem(t *testing.T, rel Release) string {
	t.Helper()
	f, ok := builtRuntimes[rel.Runtime]
	if !ok {
		t.Fatalf("the catalog doesn't know how to describe %s; add it to builtRuntimes", rel.Runtime)
	}
	c := popularBuild(t, rel)
	deb, _ := Debian(rel.Debian)
	line := rel.Line()
	title := runtimeTitles[rel.Runtime] + " " + line
	with := ""
	if slices.Contains(c.Flags, "yjit") {
		with = " with the YJIT just-in-time compiler"
	}
	summary, version := title+", a line sites get from the builder, prebuilt and signed for amd64 and arm64.", line
	ended, eol := endOfLife(t, rel, title)
	if ended {
		summary, version = title+", at its end of life, for the sites and apps that still need it.", rel.Version
	}
	description := fmt.Sprintf("%s %s%s, from %s. The builder downloads it prebuilt and signed by Racksail's builds workflow, "+
		"or builds it on the server in a Debian %s build root, into an immutable versioned directory under /opt/racksail/runtimes/.",
		runtimeTitles[rel.Runtime], version, with, f.From, deb.Version) + eol
	var b strings.Builder
	b.WriteString(builderHeader)
	b.WriteString("format: 1\nkind: runtime\n")
	fmt.Fprintf(&b, "id: %s\nname: %s\nversion: %q\n", itemID(rel), title, line)
	fmt.Fprintf(&b, "summary: %s\n", summary)
	b.WriteString("description: >-\n" + recipestest.Fold(description, "  ", 110))
	fmt.Fprintf(&b, "license: %s\nlicenseClass: open-source\nhomepage: %s\nsource: %s\n", f.License, f.Homepage, f.Source)
	fmt.Fprintf(&b, "icon: icon.svg\ncategories: %s\nmaintainers: [{name: Racksail maintainers, github: vilanobeachflorida}]\n", f.Categories)
	b.WriteString("requires:\n  modules: [builder]\n")
	fmt.Fprintf(&b, "resources:\n  - name: %s\n    kind: builder.recipe\n    spec:\n      runtime: %s\n      version: %q\n", rel.Runtime, rel.Runtime, line)
	if len(c.Flags) > 0 {
		fmt.Fprintf(&b, "      flags: [%s]\n", strings.Join(c.Flags, ", "))
	}
	fmt.Fprintf(&b, "health:\n  - {type: resource, target: %s}\ntests:\n  timeoutSeconds: 3600\n", rel.Runtime)
	return b.String()
}

// othersItem reports whether the catalog has an item of that id which the
// builder's tables didn't write, such as the web module's item of a line
// it installs itself from packages.sury.org: the builder leaves the line
// to it.
func othersItem(t *testing.T, id string) bool {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(catalogRuntimes, id, "recipe.yaml"))
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return !strings.HasPrefix(string(data), builderHeader)
}

// builderLines are the newest releases of the lines whose items the
// builder writes: those the catalog has no other item for.
func builderLines(t *testing.T) []Release {
	t.Helper()
	var out []Release
	for _, rt := range runtimeNames {
		for _, rel := range LatestReleases(rt) {
			if !othersItem(t, itemID(rel)) {
				out = append(out, rel)
			}
		}
	}
	return out
}

func itemID(rel Release) string {
	return rel.Runtime + "-" + strings.ReplaceAll(rel.Line(), ".", "-")
}

func renderItem(t *testing.T, rel Release) (recipe, icon string) {
	t.Helper()
	if rel.Runtime == PHP {
		return renderPHPItem(t, rel), phpIcon
	}
	return renderBuildItem(t, rel), runtimeIcon(t, rel.Runtime)
}

// runtimeIcon is the icon the catalog's other items of a runtime wear,
// such as the web module's items of the Python lines it installs itself,
// which the builder's items of the runtime wear too.
func runtimeIcon(t *testing.T, runtime string) string {
	t.Helper()
	entries, err := os.ReadDir(catalogRuntimes)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), runtime+"-") || !othersItem(t, e.Name()) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(catalogRuntimes, e.Name(), "icon.svg"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	t.Fatalf("the catalog has no %s item besides the builder's to take an icon from (run go test ./modules/web -update first)", runtimeTitles[runtime])
	return ""
}

// TestTheCatalogHasThePopularBuildOfEveryLineOnlyTheBuilderMakes writes or
// checks the builder's items, and removes, or reports, an item it wrote
// for a line it doesn't make any more, or one the web module installs now.
func TestTheCatalogHasThePopularBuildOfEveryLineOnlyTheBuilderMakes(t *testing.T) {
	lines := builderLines(t)
	if !slices.ContainsFunc(lines, func(rel Release) bool { return rel.Runtime == PHP }) {
		t.Error("the catalog has other items for every PHP line the builder makes, so the builder has no PHP item to write")
	}
	ids := map[string]bool{}
	for _, rel := range lines {
		ids[itemID(rel)] = true
	}
	for id := range lineEnds {
		if !ids[id] {
			t.Errorf("lineEnds has an end of life for %s, which is no line the builder writes an item for", id)
		}
	}
	var items []recipestest.Item
	for _, rel := range lines {
		id := itemID(rel)
		want, icon := renderItem(t, rel)
		r, err := recipes.Parse([]byte(want))
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if len(r.Resources) != 1 || r.Resources[0].Kind != Recipe.Name() {
			t.Fatalf("%s: resources %+v", id, r.Resources)
		}
		items = append(items, recipestest.Item{ID: id, Recipe: want, Icon: icon})
	}
	recipestest.Writer{Dir: catalogRuntimes, Header: builderHeader, Command: "go test ./modules/builder -update", Update: *update}.Sync(t, items)
}

// The builder's tables mark the releases of a line its items write end of
// life once the line's end came as of the items' day, and not before, so
// what an item says of the line holds for the builds it makes: the web
// module treats the sites on a marked build as the item says. When the
// catalog workflow moves the day past a line's end, this asks for the
// tables to be marked with the items.
func TestTheTablesMarkTheLinesTheItemsSayEnded(t *testing.T) {
	for _, rel := range builderLines(t) {
		ended, day := lineEnd(t, rel)
		for _, r := range Releases(rel.Runtime) {
			if r.Line() == rel.Line() && r.EndOfLife != ended {
				t.Errorf("as of %s, %s %s reached its end of life on %s: %v, but the builder's tables mark %s end of life: %v",
					recipestest.ItemsAsOf, runtimeTitles[rel.Runtime], rel.Line(), day, ended, r.Version, r.EndOfLife)
			}
		}
	}
}

// Every item the builder writes installs on a simulated server: the
// builder makes the line's popular build, and the build is in place when
// the item's resource check looks.
func TestCatalogBuildsInstall(t *testing.T) {
	for _, rel := range builderLines(t) {
		id := itemID(rel)
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile(filepath.Join(catalogRuntimes, id, "recipe.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			r, err := recipes.Parse(data)
			if err != nil {
				t.Fatal(err)
			}
			e := newEnv(t, newModule())
			values, err := r.Values(r.Tests.Inputs)
			if err != nil {
				t.Fatal(err)
			}
			req, err := r.Request(values, store.ServerScope(), e.Kinds)
			if err != nil {
				t.Fatal(err)
			}
			// Servers with an older Racksail have to take the item, too, and
			// they don't know the releases that came since.
			var asks RecipeSpec
			if err := json.Unmarshal(req.Changes[0].Spec, &asks); err != nil {
				t.Fatal(err)
			}
			if !IsLine(asks.Runtime, asks.Version) || slices.ContainsFunc(asks.Extensions, func(x RecipeExtension) bool { return x.Version != "" }) {
				t.Errorf("the item names a release: %+v", asks)
			}
			cs := e.MustApply(t, req)
			e.Settle(t)
			built := getRecipe(t, e, cs.Changes[0].ID)
			if built.Status.Phase != store.PhaseReady || built.Status.Active == nil {
				t.Fatalf("the build is %s: %s", built.Status.Phase, built.Status.Message)
			}
			if _, err := e.Machine.Backend().Files.Stat(context.Background(), built.Status.Active.Path); err != nil {
				t.Errorf("the build isn't in place: %v", err)
			}
			if built.Spec.Runtime != rel.Runtime || built.Spec.Version != rel.Line() || r.Version != rel.Line() || built.Labels["racksail.com/recipe"] != id {
				t.Errorf("item %s builds %s %s, labelled %v", r.Version, built.Spec.Runtime, built.Spec.Version, built.Labels)
			}
			if want := popularBuild(t, rel); built.Status.Hash != want.Hash() {
				t.Errorf("built %s, which isn't the build the registry has, %s", built.Status.Active.Recipe.Title(), want.Title())
			}
			for _, hc := range r.Health {
				if hc.Type != recipes.HealthResource || hc.Target != r.Resources[0].Name {
					t.Errorf("a %s check of %s, which a build has nothing to answer", hc.Type, hc.Target)
				}
			}
		})
	}
}

// An item installed when the catalog still named the release it built is
// upgraded to the one that names the line. That builds nothing again, and
// from then on it moves by itself when an update of Racksail brings the
// line's next release.
func TestInstalledItemsMoveToTheirLine(t *testing.T) {
	const id = "python-3-15"
	ctx := context.Background()
	newest, _ := LatestRelease(Python, "3.15")
	item, err := os.ReadFile(filepath.Join(catalogRuntimes, id, "recipe.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	before := strings.ReplaceAll(string(item), `version: "3.15"`, fmt.Sprintf("version: %q", newest.Version))
	if strings.Count(before, newest.Version) != 2 {
		t.Fatalf("the item doesn't name its line twice:\n%s", item)
	}
	files := fstest.MapFS{id + ".yaml": {Data: []byte(before)}}
	var engine *recipes.Engine
	m := newModule()
	e := modulestest.New(t, modulestest.Options{
		Kinds: []store.Kind{recipes.InstallationKind, recipes.ServerInstallationKind},
		Reconcilers: func(svc *modules.Services) []reconcile.Reconciler {
			engine = recipes.NewEngine(recipes.EngineOptions{
				Store: svc.Store, Kinds: svc.Kinds, Logger: slog.New(slog.DiscardHandler),
				ModuleRecipes: func(module string) (fs.FS, bool) { return files, module == "builder" },
				ModuleOn:      func(module string) bool { return svc.Modules.State(module).IsOn() },
			})
			return engine.Reconcilers()
		},
	}, modulestest.StandIn("network"), modulestest.StandIn("web"), m)
	e.TurnOn(t, "builder")
	req, err := engine.InstallRequest(ctx, recipes.InstallInput{Source: recipes.Source{Module: "builder", Item: id}, Scope: store.ServerScope()})
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, req)
	settleBuilds(t, e, m)
	inst, err := engine.Installation(ctx, req.Changes[0].ID)
	if err != nil || len(inst.Spec.Resources) != 1 {
		t.Fatalf("the installation: %+v, %v", inst, err)
	}
	recipe := inst.Spec.Resources[0].ID
	first := getRecipe(t, e, recipe)
	if first.Spec.Version != newest.Version || first.Status.Active == nil {
		t.Fatalf("the item as it was made %+v, %+v", first.Spec, first.Status)
	}

	files[id+".yaml"] = &fstest.MapFile{Data: item}
	if req, err = engine.UpgradeRequest(ctx, inst.ID, recipes.UpgradeInput{}); err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, req)
	settleBuilds(t, e, m)
	line := getRecipe(t, e, recipe)
	if line.Spec.Version != "3.15" || line.Status.Phase != store.PhaseReady || line.Status.Active == nil || line.Status.Active.Hash != first.Status.Active.Hash || line.Status.Previous != nil {
		t.Fatalf("after the upgrade: %+v, %+v", line.Spec, line.Status)
	}

	withRelease(t, pythonRelease("3.15.99", "trixie", false, strings.Repeat("ab", 32), 26000000))
	if err := e.Runner.Reconcile(ctx, recipe, nil); err != nil {
		t.Fatal(err)
	}
	settleBuilds(t, e, m)
	if moved := getRecipe(t, e, recipe); moved.Status.Version != "3.15.99" || moved.Status.Active == nil || moved.Status.Active.Recipe.Version != "3.15.99" {
		t.Errorf("after the update of Racksail: %+v", moved.Status)
	}
	if _, err := engine.UpgradeRequest(ctx, inst.ID, recipes.UpgradeInput{}); !errors.Is(err, recipes.ErrNoUpgrade) {
		t.Errorf("the item offers another upgrade: %v", err)
	}
}
