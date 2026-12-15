package docs

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// officialRecipes reads the recipes of the official catalog, in catalog/,
// by their items' ids.
func officialRecipes(t *testing.T) map[string]*recipes.Recipe {
	t.Helper()
	files, err := filepath.Glob("../catalog/*/*/recipe.yaml")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*recipes.Recipe{}
	for _, file := range files {
		// The tool's fixtures aren't the catalog's items.
		if strings.HasPrefix(filepath.ToSlash(file), "../catalog/tool/") {
			continue
		}
		r, err := recipes.Parse([]byte(read(t, file)))
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		out[r.ID] = r
	}
	if len(out) == 0 {
		t.Fatal("found no recipes in catalog/")
	}
	return out
}

// kindWords are how the pages call each kind of item.
var kindWords = map[recipes.ItemKind]string{
	recipes.KindApp: "app", recipes.KindRuntime: "runtime", recipes.KindService: "service", recipes.KindStack: "stack",
	recipes.KindDNSTemplate: "DNS template", recipes.KindAutomation: "automation", recipes.KindTuningPreset: "tuning preset",
	recipes.KindModel: "model", recipes.KindTheme: "theme", recipes.KindAddon: "add-on",
}

var (
	// officialItemPath is an item of the official catalog named by its path
	// in the API, as the catalog's and the marketplace's operations name it.
	officialItemPath = regexp.MustCompile(`/(?:catalog|marketplace)/items/official/([A-Za-z0-9._-]+)`)
	// describedItem is how the catalogs page shows that the API names a
	// catalog by its name: an item of the official catalog by its path, and
	// what it says that describes.
	describedItem = regexp.MustCompile("`GET /api/v1/catalog/items/official/([^`]+)` describes the official catalog's ([^.]+)\\.")
	// requestBody is the JSON object a page's curl command sends.
	requestBody = regexp.MustCompile(`-d '(\{[^']*\})'`)
	// idPlaceholder is how the pages write a resource's ID, such as
	// dbserver_..., which stands for any resource with the prefix.
	idPlaceholder = regexp.MustCompile(`^([a-z][a-z0-9]*)_\.\.\.$`)
)

// TestPagesNameTheOfficialItemsTheyMean holds the pages to the official
// catalog wherever they name one of its items: by its path in the API,
// where the catalogs page also says what the item is, in a request that
// names the catalog, and in an example of installing it, whose inputs must
// be ones its recipe takes. An install example that names an item the
// official catalog has is held to it whatever catalog it names, since that
// is the catalog readers have. The tuning presets are named after the apps
// they tune, so the catalogs page once said wordpress, the WordPress
// tuning preset, described the WordPress app, wordpress-site, and the page
// on recipes installed the preset with the app's inputs.
func TestPagesNameTheOfficialItemsTheyMean(t *testing.T) {
	official := officialRecipes(t)
	installs := 0
	for _, p := range pages(t) {
		for _, m := range officialItemPath.FindAllStringSubmatch(p.body, -1) {
			// Models' ids have dots, and a sentence may end after one.
			if id := strings.TrimRight(m[1], "."); official[id] == nil {
				t.Errorf("%s names %s of the official catalog, which has no such item", p.file, id)
			}
		}
		for _, at := range requestBody.FindAllStringSubmatchIndex(p.body, -1) {
			raw := p.body[at[2]:at[3]]
			if !strings.Contains(raw, `"item"`) {
				continue
			}
			var body struct {
				Catalog string         `json:"catalog"`
				Item    string         `json:"item"`
				Inputs  map[string]any `json:"inputs"`
			}
			if err := json.Unmarshal([]byte(raw), &body); err != nil {
				t.Errorf("%s sends a body that isn't JSON: %v\n%s", p.file, err, raw)
				continue
			}
			r, ok := official[body.Item]
			if !ok {
				if body.Catalog == "official" {
					t.Errorf("%s names the item %s of the official catalog, which has no such item", p.file, body.Item)
				}
				continue
			}
			command := p.body[:at[0]]
			if i := strings.LastIndex(command, "curl "); i >= 0 {
				command = command[i:]
			}
			if !strings.Contains(command, "/catalog/install") {
				continue
			}
			installs++
			values := map[string]any{}
			for name, v := range body.Inputs {
				if s, ok := v.(string); ok {
					if m := idPlaceholder.FindStringSubmatch(s); m != nil {
						v = string(store.NewID(m[1]))
					}
				}
				values[name] = v
			}
			if _, err := r.Values(values); err != nil {
				t.Errorf("%s installs %s, the official catalog's %s %s, with inputs its recipe doesn't take: %v",
					p.file, body.Item, r.Name, kindWords[r.Kind], err)
			}
		}
	}
	if installs == 0 {
		t.Error("found no example of installing an item of the official catalog on the pages")
	}

	m := describedItem.FindStringSubmatch(read(t, page("recipes/catalogs")))
	if m == nil {
		t.Fatal("the catalogs page no longer shows the API naming a catalog by its name with an item of the official catalog")
	}
	if r, ok := official[m[1]]; ok {
		if is := r.Name + " " + kindWords[r.Kind]; m[2] != is {
			t.Errorf("the catalogs page says %s describes the official catalog's %s; it describes its %s", m[1], m[2], is)
		}
	}
}

var (
	// appCount is how the README and the pages say how many apps the
	// official catalog has.
	appCount = regexp.MustCompile(`more than (\d+) apps`)
	// listedApps is a row of the marketplace page's table of what is in the
	// official catalog: what its apps are for, and their names.
	listedApps = regexp.MustCompile(`(?m)^\| ([^|]+) \| ([^|]+) \|$`)
)

// TestPagesCountAndNameTheCatalogsApps holds what the README and the pages
// say of the official catalog's apps to the catalog: it has more of them
// than they say, and each one the marketplace page lists has that name
// there, which is the one to search for.
func TestPagesCountAndNameTheCatalogsApps(t *testing.T) {
	names := map[string]bool{}
	for _, r := range officialRecipes(t) {
		if r.Kind == recipes.KindApp {
			names[r.Name] = true
		}
	}
	texts := map[string]string{"README.md": read(t, "../README.md")}
	for _, p := range pages(t) {
		texts[p.file] = p.body
	}
	counted := 0
	for file, text := range texts {
		for _, m := range appCount.FindAllStringSubmatch(text, -1) {
			counted++
			if n, err := strconv.Atoi(m[1]); err != nil || len(names) <= n {
				t.Errorf("%s says the catalog has %s, and it has %d", file, m[0], len(names))
			}
		}
	}
	if counted == 0 {
		t.Error("neither the README nor any page says how many apps the catalog has")
	}

	_, list, ok := strings.Cut(read(t, page("modules/marketplace")), "## What Racksail's catalog has\n")
	if !ok {
		t.Fatal("the marketplace page no longer says what Racksail's catalog has")
	}
	list, _, _ = strings.Cut(list, "\n## ")
	listed := map[string]bool{}
	for i, row := range listedApps.FindAllStringSubmatch(list, -1) {
		if i == 0 {
			continue // the table's headings
		}
		for _, name := range strings.Split(row[2], ", ") {
			if !names[name] {
				t.Errorf("the marketplace page lists %s for %q, and the catalog has no app of that name", name, row[1])
			}
			if listed[name] {
				t.Errorf("the marketplace page lists %s twice", name)
			}
			listed[name] = true
		}
	}
	if len(listed) == 0 {
		t.Error("found no apps in the marketplace page's table")
	}
}

// TestFormatExampleIsARecipe holds the recipe the format page shows to the
// parser, and its id to the official catalog's: an id is unique across a
// catalog, so an example of one kind with the id of another kind's item
// couldn't join it.
func TestFormatExampleIsARecipe(t *testing.T) {
	blocks := codeBlocks(read(t, page("recipes/format")), "yaml")
	if len(blocks) == 0 {
		t.Fatal("the format page shows no recipe")
	}
	r, err := recipes.Parse([]byte(blocks[0]))
	if err != nil {
		t.Fatalf("the format page's recipe isn't one the panel reads: %v", err)
	}
	if other, ok := officialRecipes(t)[r.ID]; ok && other.Kind != r.Kind {
		t.Errorf("the format page's %s %s has the id of the official catalog's %s %s", r.Name, kindWords[r.Kind], other.Name, kindWords[other.Kind])
	}
}
