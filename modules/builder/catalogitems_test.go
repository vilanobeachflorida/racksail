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

// The official catalog has an item for each PHP line, catalog/runtimes/
// php-<line>. The lines packages.sury.org carries are the web module's
// items, which install its packages; the builder's are the older lines
// only it can make, whose recipe is the line's popular build: the
// extensions most sites need, which Racksail's registry has prebuilt. The
// items are written from the builder's tables, so a new patch release in
// the tables is a new version of its item: go test -update rewrites them.

const catalogRuntimes = "../../catalog/runtimes"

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
	b.WriteString("# Written from the builder's tables by go test ./modules/builder -update; edit those instead.\n")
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

// suryLine reports whether sites get a PHP line from packages.sury.org,
// whose item the web module writes.
func suryLine(line string) bool {
	for _, info := range web.Runtimes {
		if info.Name == web.RuntimePHP {
			return slices.ContainsFunc(info.Lines, func(l web.Line) bool { return l.Version == line })
		}
	}
	return false
}

func TestTheCatalogHasThePopularBuildOfEveryPHPLine(t *testing.T) {
	built := 0
	for _, rel := range LatestReleases(PHP) {
		if suryLine(rel.Line()) {
			continue
		}
		built++
		id := "php-" + strings.ReplaceAll(rel.Line(), ".", "-")
		dir := filepath.Join(catalogRuntimes, id)
		want := renderPHPItem(t, rel)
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
			if err := os.WriteFile(filepath.Join(dir, "icon.svg"), []byte(phpIcon), 0o644); err != nil {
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
		if icon, err := os.ReadFile(filepath.Join(dir, "icon.svg")); err != nil || string(icon) != phpIcon {
			t.Errorf("%s/icon.svg isn't the PHP items' icon (run go test -update): %v", id, err)
		}
	}
	if built == 0 {
		t.Error("packages.sury.org carries every PHP line the builder makes, so the builder has no PHP item to write")
	}
}

// Every PHP item the builder writes installs on a simulated server: the
// builder makes the line's popular build, and the build is in place when
// the item's resource check looks.
func TestCatalogPHPBuildsInstall(t *testing.T) {
	for _, rel := range LatestReleases(PHP) {
		if suryLine(rel.Line()) {
			continue
		}
		id := "php-" + strings.ReplaceAll(rel.Line(), ".", "-")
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
			if built.Spec.Version != rel.Version || built.Labels["racksail.com/recipe"] != id {
				t.Errorf("built PHP %s, labelled %v", built.Spec.Version, built.Labels)
			}
			for _, hc := range r.Health {
				if hc.Type != recipes.HealthResource || hc.Target != r.Resources[0].Name {
					t.Errorf("a %s check of %s, which a build has nothing to answer", hc.Type, hc.Target)
				}
			}
		})
	}
}
