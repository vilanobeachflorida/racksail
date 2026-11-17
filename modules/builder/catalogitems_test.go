package builder

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// The official catalog has an item for each line of each runtime,
// catalog/runtimes/<runtime>-<line>. The lines the web module installs
// itself, such as PHP from packages.sury.org, are its items; the builder's
// are the lines only it can make, such as PHP 5.4 or Ruby 3.4, whose recipe
// is the line's popular build, which Racksail's registry has prebuilt: for
// PHP, with the extensions most sites need. The items are written from the
// builder's tables, so a new patch release in the tables is a new version
// of its item: go test -update rewrites them.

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

// wrap folds text into lines of at most width characters, indented.
func wrap(text, indent string, width int) string {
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

func joinNames(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// popularPHP returns the popular build of a PHP release with the most
// extensions.
func popularPHP(t *testing.T, version string) RecipeContent {
	t.Helper()
	var found RecipeContent
	for _, c := range PopularRecipes() {
		if c.Runtime == PHP && c.Version == version && len(c.Extensions) > len(found.Extensions) {
			found = c
		}
	}
	if found.Version == "" {
		t.Fatalf("PHP %s has no popular build", version)
	}
	return found
}

func renderPHPItem(t *testing.T, rel Release) string {
	t.Helper()
	c := popularPHP(t, rel.Version)
	p, err := planBuild(c, AMD64)
	if err != nil {
		t.Fatal(err)
	}
	deb, _ := Debian(rel.Debian)
	line := rel.Line()
	var names []string
	for _, e := range c.Extensions {
		names = append(names, e.Name)
	}
	summary := "PHP " + line + " with the extensions most sites need, prebuilt and signed for amd64 and arm64."
	description := fmt.Sprintf("PHP %s with %s, besides the extensions every build has. The builder downloads it prebuilt and "+
		"signed by Racksail's builds workflow, or compiles it on the server in a Debian %s build root.",
		rel.Version, joinNames(names), deb.Version)
	if rel.EndOfLife {
		summary = "PHP " + line + ", at its end of life, with the extensions the applications that still need it use."
		description += " PHP " + line + " is at its end of life: upstream no longer fixes it, even for security. It stays " +
			"available for the sites that can't leave it yet, which run in the strictest sandbox with a warning in the panel."
	} else {
		description += " Upgrading the item moves its recipe to the line's newest patch release; a site keeps the build " +
			"its settings name until they name the new one."
	}
	var b strings.Builder
	b.WriteString(builderHeader)
	b.WriteString("format: 1\nkind: runtime\n")
	fmt.Fprintf(&b, "id: php-%s\nname: PHP %s\nversion: %q\n", strings.ReplaceAll(line, ".", "-"), line, rel.Version)
	fmt.Fprintf(&b, "summary: %s\n", summary)
	b.WriteString("description: >-\n" + wrap(description, "  ", 110))
	b.WriteString("license: PHP-3.01\nlicenseClass: open-source\nhomepage: https://www.php.net/\nsource: https://github.com/php/php-src\n")
	b.WriteString("icon: icon.svg\ncategories: [php]\nmaintainers: [{name: Racksail maintainers, github: vilanobeachflorida}]\n")
	b.WriteString("requires:\n  modules: [builder]\n")
	b.WriteString("resources:\n  - name: php\n    kind: builder.recipe\n    spec:\n      runtime: php\n")
	fmt.Fprintf(&b, "      version: %q\n      extensions:\n", c.Version)
	for _, e := range c.Extensions {
		if e.Version != "" {
			fmt.Fprintf(&b, "        - {name: %s, version: %q}\n", e.Name, e.Version)
		} else {
			fmt.Fprintf(&b, "        - {name: %s}\n", e.Name)
		}
	}
	b.WriteString("downloads:\n")
	for _, s := range p.Sources {
		fmt.Fprintf(&b, "  - {url: %q, sha256: %s, size: %d}\n", s.URL, s.SHA256, s.Size)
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

// popularBuild returns the popular build of a release of a runtime
// besides PHP.
func popularBuild(t *testing.T, rel Release) RecipeContent {
	t.Helper()
	for _, c := range PopularRecipes() {
		if c.Runtime == rel.Runtime && c.Version == rel.Version {
			return c
		}
	}
	t.Fatalf("%s %s has no popular build", rel.Runtime, rel.Version)
	return RecipeContent{}
}

func renderBuildItem(t *testing.T, rel Release) string {
	t.Helper()
	f, ok := builtRuntimes[rel.Runtime]
	if !ok {
		t.Fatalf("the catalog doesn't know how to describe %s; add it to builtRuntimes", rel.Runtime)
	}
	c := popularBuild(t, rel)
	p, err := planBuild(c, AMD64)
	if err != nil {
		t.Fatal(err)
	}
	deb, _ := Debian(rel.Debian)
	title := runtimeTitles[rel.Runtime] + " " + itemLine(rel)
	with := ""
	if slices.Contains(c.Flags, "yjit") {
		with = " with the YJIT just-in-time compiler"
	}
	summary := title + ", a line sites get from the builder, prebuilt and signed for amd64 and arm64."
	description := fmt.Sprintf("%s %s%s, from %s. The builder downloads it prebuilt and signed by Racksail's builds workflow, "+
		"or builds it on the server in a Debian %s build root, into an immutable versioned directory under /opt/racksail/runtimes/.",
		runtimeTitles[rel.Runtime], rel.Version, with, f.From, deb.Version)
	if rel.EndOfLife {
		summary = title + ", at its end of life, for the sites and apps that still need it."
		description += " " + title + " is at its end of life: upstream no longer fixes it, even for security. It stays " +
			"available for the sites that can't leave it yet, which run in the strictest sandbox with a warning in the panel."
	} else {
		description += " Upgrading the item moves its recipe to the line's newest patch release; a site keeps the build " +
			"its settings name until they name the new one."
	}
	var b strings.Builder
	b.WriteString(builderHeader)
	b.WriteString("format: 1\nkind: runtime\n")
	fmt.Fprintf(&b, "id: %s\nname: %s\nversion: %q\n", itemID(rel), title, rel.Version)
	fmt.Fprintf(&b, "summary: %s\n", summary)
	b.WriteString("description: >-\n" + wrap(description, "  ", 110))
	fmt.Fprintf(&b, "license: %s\nlicenseClass: open-source\nhomepage: %s\nsource: %s\n", f.License, f.Homepage, f.Source)
	fmt.Fprintf(&b, "icon: icon.svg\ncategories: %s\nmaintainers: [{name: Racksail maintainers, github: vilanobeachflorida}]\n", f.Categories)
	b.WriteString("requires:\n  modules: [builder]\n")
	fmt.Fprintf(&b, "resources:\n  - name: %s\n    kind: builder.recipe\n    spec:\n      runtime: %s\n      version: %q\n", rel.Runtime, rel.Runtime, c.Version)
	if len(c.Flags) > 0 {
		fmt.Fprintf(&b, "      flags: [%s]\n", strings.Join(c.Flags, ", "))
	}
	b.WriteString("downloads:\n")
	for _, s := range p.Sources {
		fmt.Fprintf(&b, "  - {url: %q, sha256: %s, size: %d}\n", s.URL, s.SHA256, s.Size)
	}
	fmt.Fprintf(&b, "health:\n  - {type: resource, target: %s}\ntests:\n  timeoutSeconds: 3600\n", rel.Runtime)
	return b.String()
}

// webLine reports whether the web module installs a line of a runtime
// itself, such as PHP from packages.sury.org, and writes its item.
func webLine(runtime, line string) bool {
	for _, info := range web.Runtimes {
		if info.Name == runtime {
			return slices.ContainsFunc(info.Lines, func(l web.Line) bool { return l.Version == line })
		}
	}
	return false
}

// builderLines are the newest releases of the lines whose items the
// builder writes.
func builderLines() []Release {
	var out []Release
	for _, rt := range runtimeNames {
		for _, rel := range LatestReleases(rt) {
			if !webLine(rt, itemLine(rel)) {
				out = append(out, rel)
			}
		}
	}
	return out
}

func itemID(rel Release) string {
	return rel.Runtime + "-" + strings.ReplaceAll(itemLine(rel), ".", "-")
}

// itemLine is the line a release's item is for, as sites name it: the
// major version for Node.js, whose even majors are its lines, and the
// minor version for the others.
func itemLine(rel Release) string {
	if rel.Runtime == Node {
		major, _, _ := strings.Cut(rel.Version, ".")
		return major
	}
	return rel.Line()
}

func renderItem(t *testing.T, rel Release) (recipe, icon string) {
	t.Helper()
	if rel.Runtime == PHP {
		return renderPHPItem(t, rel), phpIcon
	}
	return renderBuildItem(t, rel), webIcon(t, rel.Runtime)
}

// webIcon is the icon of the web module's items of a runtime, as the
// catalog has it.
func webIcon(t *testing.T, runtime string) string {
	t.Helper()
	for _, info := range web.Runtimes {
		if info.Name != runtime || len(info.Lines) == 0 {
			continue
		}
		line := info.Lines[len(info.Lines)-1].Version
		data, err := os.ReadFile(filepath.Join(catalogRuntimes, runtime+"-"+strings.ReplaceAll(line, ".", "-"), "icon.svg"))
		if err != nil {
			t.Fatalf("the web module's %s items have no icon yet (run go test ./modules/web -update first): %v", info.Title, err)
		}
		return string(data)
	}
	t.Fatalf("the web module has no items of %s to take an icon from", runtime)
	return ""
}

func TestTheCatalogHasThePopularBuildOfEveryLineOnlyTheBuilderMakes(t *testing.T) {
	lines := builderLines()
	if !slices.ContainsFunc(lines, func(rel Release) bool { return rel.Runtime == PHP }) {
		t.Error("the web module installs every PHP line the builder makes, so the builder has no PHP item to write")
	}
	for _, rel := range lines {
		id := itemID(rel)
		dir := filepath.Join(catalogRuntimes, id)
		want, icon := renderItem(t, rel)
		r, err := recipes.Parse([]byte(want))
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if len(r.Resources) != 1 || r.Resources[0].Kind != Recipe.Name() {
			t.Fatalf("%s: resources %+v", id, r.Resources)
		}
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
			t.Errorf("%s/recipe.yaml isn't what the builder's tables say now (run go test -update):\n%s", id, want)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "icon.svg")); err != nil || string(got) != icon {
			t.Errorf("%s/icon.svg isn't the %s items' icon (run go test -update): %v", id, runtimeTitles[rel.Runtime], err)
		}
	}
	// An item the builder wrote for a line it doesn't make any more, or
	// one the web module installs now, goes with the line.
	ours := map[string]bool{}
	for _, rel := range lines {
		ours[itemID(rel)] = true
	}
	entries, err := os.ReadDir(catalogRuntimes)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() || ours[e.Name()] {
			continue
		}
		data, err := os.ReadFile(filepath.Join(catalogRuntimes, e.Name(), "recipe.yaml"))
		if err != nil || !strings.HasPrefix(string(data), builderHeader) {
			continue
		}
		if *update {
			if err := os.RemoveAll(filepath.Join(catalogRuntimes, e.Name())); err != nil {
				t.Fatal(err)
			}
			continue
		}
		t.Errorf("%s is the builder's item of a line it doesn't make any more (run go test -update to remove it)", e.Name())
	}
}

// Every item the builder writes installs on a simulated server: the
// builder makes the line's popular build, and the build is in place when
// the item's resource check looks.
func TestCatalogBuildsInstall(t *testing.T) {
	for _, rel := range builderLines() {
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
			cs := e.MustApply(t, req)
			e.Settle(t)
			built := getRecipe(t, e, cs.Changes[0].ID)
			if built.Status.Phase != store.PhaseReady || built.Status.Active == nil {
				t.Fatalf("the build is %s: %s", built.Status.Phase, built.Status.Message)
			}
			if _, err := e.Machine.Backend().Files.Stat(context.Background(), built.Status.Active.Path); err != nil {
				t.Errorf("the build isn't in place: %v", err)
			}
			if built.Spec.Runtime != rel.Runtime || built.Spec.Version != rel.Version || built.Labels["racksail.com/recipe"] != id {
				t.Errorf("built %s %s, labelled %v", built.Spec.Runtime, built.Spec.Version, built.Labels)
			}
			for _, hc := range r.Health {
				if hc.Type != recipes.HealthResource || hc.Target != r.Resources[0].Name {
					t.Errorf("a %s check of %s, which a build has nothing to answer", hc.Type, hc.Target)
				}
			}
		})
	}
}
