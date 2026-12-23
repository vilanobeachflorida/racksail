package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/catalog/updates/vendors"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/builder"
)

// vendorLists are the vendors as a test has them: the newer releases of each
// line with how many days ago they came out, and those that can't be read or
// whose files are wrong.
type vendorLists struct {
	newer      map[string][]out
	unreadable map[string]bool
	wrong      map[string]bool
	checked    []string
}

type out struct {
	version string
	ago     int
}

func (v *vendorLists) Newer(_ context.Context, l vendors.Line) ([]vendors.Published, error) {
	if v.unreadable[l.ID] {
		return nil, errors.New("the vendor's list names no release of " + l.Name)
	}
	var found []vendors.Published
	for _, o := range v.newer[l.ID] {
		found = append(found, vendors.Published{Version: o.version, Date: clock.AddDate(0, 0, -o.ago)})
	}
	return found, nil
}

func (v *vendorLists) Check(_ context.Context, l vendors.Line, version string) (*vendors.Release, error) {
	v.checked = append(v.checked, l.ID+" "+version)
	if v.wrong[l.ID] {
		return nil, errors.New("the vendor's signature of it isn't good")
	}
	return released(l.ID, version), nil
}

// released is a release with as many files as the tables list of its line.
func released(line, version string) *vendors.Release {
	r := &vendors.Release{Line: line, Version: version}
	product, series, _ := strings.Cut(line, "-")
	if product == "percona" {
		product, series = "percona-server", strings.TrimPrefix(series, "server-")
	}
	n := map[string]int{"node": 3, "bun": 2, "deno": 2, "uv": 2, "mysql": 2, "restic": 2, "headscale": 2, "litestream": 2, "oha": 2, "llama": 2}[product]
	for i := range max(n, 1) {
		arch := []string{"x86_64-minimal", "aarch64", "source"}[i]
		r.Files = append(r.Files, vendors.File{
			URL:    "https://vendor.example/" + product + "-" + series + "/" + product + "-" + version + "-linux-glibc2.28-" + arch + ".tar.xz",
			SHA256: strings.Repeat(fmt.Sprintf("%x", 10+i), 64), Size: int64(700<<20 + i),
		})
	}
	if product == "pecl" {
		r.Files[0].PHP = [2]string{"5.4", ""}
	}
	return r
}

// tables commits the modules' tables of releases and the catalog's items of
// them to main, as the repository has them.
func (h *hub) tables() {
	h.t.Helper()
	files := map[string]string{"catalog/README.md": "Words.\n"}
	root := filepath.Join("..", "..")
	add := func(name string) {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			h.t.Fatal(err)
		}
		files[name] = string(data)
	}
	for _, name := range []string{
		"modules/databases/releases.go", "modules/databases/manifest.yaml", "modules/web/runtimes.go", "modules/builder/data_php.go", "modules/builder/data_runtimes.go",
		"modules/ai/software.go", "modules/ai/manifest.yaml", "modules/backups/software.go", "modules/backups/manifest.yaml",
		"modules/cluster/panelstandby.go", "modules/cluster/manifest.yaml", "modules/home/headscale.go", "modules/home/manifest.yaml",
		"modules/performance/ops_load.go", "modules/performance/manifest.yaml", "modules/shares/discovery.go", "modules/shares/manifest.yaml",
	} {
		add(name)
	}
	for _, dir := range []string{"catalog/runtimes", "catalog/services", "catalog/apps/symfony", "catalog/apps/wordpress-site", "catalog/" + trialModel} {
		err := filepath.WalkDir(filepath.Join(root, filepath.FromSlash(dir)), func(file string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				rel, _ := filepath.Rel(root, file)
				add(filepath.ToSlash(rel))
			}
			return err
		})
		if err != nil {
			h.t.Fatal(err)
		}
	}
	h.commit("main", 30, files)
}

// itemsScript writes the release of MySQL 8.4 that the table has into its
// item, as the databases module's tests do, and lists the modules it was run
// for.
var itemsScript = []string{"sh", "-c", `echo "$@" >>../items
	new=$(grep -o 'mysqlRelease("8[.]4", "[0-9.]*' modules/databases/releases.go | cut -d '"' -f 4)
	sed "s/installs MySQL [0-9.]*/installs MySQL $new/" catalog/services/mysql-8-4/recipe.yaml >../item && cat ../item >catalog/services/mysql-8-4/recipe.yaml`, "items"}

// releases runs the finder for the vendors' releases in a fresh checkout.
func (h *hub) releases(v *vendorLists, change func(f *finder)) ([]*update, *finder, error) {
	h.t.Helper()
	return h.find(func(f *finder) {
		f.lists, f.items, f.checks = v, itemsScript, [][]string{{"sh", "-c", `! grep -rn '"9[.]9[.]9"' modules || { echo "--- FAIL: TestReleases"; echo "    x_test.go:1: 9.9.9 is no release"; exit 1; }`}}
		if change != nil {
			change(f)
		}
	})
}

// pins are what the tables of a checkout pin, by the line.
func pins(t *testing.T, dir string) map[string]string {
	t.Helper()
	lines, err := vendors.Lines(dir)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]string{}
	for _, l := range lines {
		found[l.ID] = l.Pinned
	}
	return found
}

// next is a version that comes after one, with its last number far higher.
func next(version string) string {
	if strings.HasPrefix(version, "b") {
		// llama.cpp's is the number of the build.
		return version + "0"
	}
	return version[:strings.LastIndexAny(version, ".-")+1] + "990"
}

// readRecipe reads the recipe of an item the finder wrote.
func readRecipe(t *testing.T, f *finder, item string) *recipes.Recipe {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.out, filepath.FromSlash(item), recipeFile))
	if err != nil {
		t.Fatal(err)
	}
	r, err := recipes.Parse(data)
	if err != nil {
		t.Fatalf("%s: %v", item, err)
	}
	return r
}

func TestChoosing(t *testing.T) {
	for name, tt := range map[string]struct {
		newer []out
		now   bool
		want  string
		// due is in how many days its turn is, if it isn't now.
		due int
	}{
		"the newest":                            {newer: []out{{"3.2.1", 6}, {"3.2.0", 8}}, want: "3.2.1"},
		"one that came out just now":            {newer: []out{{"3.2.1", 2}, {"3.2.0", 8}}, want: "3.2.1", due: 3},
		"the newest that has settled":           {newer: []out{{"3.2.2", 1}, {"3.2.1", 6}, {"3.2.0", 15}}, want: "3.2.1"},
		"a major version waits longer":          {newer: []out{{"4.0.1", 10}}, want: "4.0.1", due: 4},
		"a major version":                       {newer: []out{{"4.0.1", 14}}, want: "4.0.1"},
		"a major version that has settled":      {newer: []out{{"4.0.2", 3}, {"4.0.1", 14}, {"4.0.0", 28}}, want: "4.0.1"},
		"the others come first":                 {newer: []out{{"4.0.1", 90}, {"3.2.0", 6}}, want: "3.2.0"},
		"the others come first, if they wait":   {newer: []out{{"4.0.1", 90}, {"3.2.0", 1}}, want: "3.2.0", due: 4},
		"by hand, without the wait":             {newer: []out{{"3.2.1", 0}, {"3.2.0", 8}}, now: true, want: "3.2.1"},
		"by hand, the others still come first":  {newer: []out{{"4.0.1", 90}, {"3.2.0", 0}}, now: true, want: "3.2.0"},
		"by hand, a major version with no wait": {newer: []out{{"4.0.1", 0}}, now: true, want: "4.0.1"},
	} {
		f := &finder{clock: clock, now: tt.now}
		v := &vendorLists{newer: map[string][]out{"": tt.newer}}
		l := vendors.Line{Pinned: "3.1.6"}
		newer, _ := v.Newer(t.Context(), l)
		got, due := f.choose(l, newer)
		if got.Version != tt.want {
			t.Errorf("%s: it takes %s, not %s", name, got.Version, tt.want)
		}
		if waits := due.After(clock); waits != (tt.due > 0) || waits && !due.Equal(clock.AddDate(0, 0, tt.due)) {
			t.Errorf("%s: its turn is %s, and it's %s", name, due, clock)
		}
	}
}

func TestFindingReleases(t *testing.T) {
	h := newHub(t)
	h.tables()
	now := pins(t, filepath.Join("..", ".."))
	// It failed three times, and this one twice as another release.
	h.git("switch", "--quiet", "--detach", "main")
	for line, failed := range map[string]string{"bun-1": "Update Bun to " + next(now["bun-1"]) + "\n\nWords.\n\nFailed: 3\nRun: https://example.com", "deno-2": "Update Deno to 2.0.1\n\nWords.\n\nFailed: 3"} {
		h.git("commit", "--quiet", "--allow-empty", "--message", failed)
		h.git("push", "--quiet", "origin", "HEAD:refs/heads/vendors/"+line)
	}
	h.git("switch", "--quiet", "main")
	node := strings.TrimSuffix(now["node-24"], now["node-24"][strings.LastIndex(now["node-24"], ".")+1:])
	v := &vendorLists{
		newer: map[string][]out{
			"php-8.4":     {{"8.4.990", 5}},
			"php-8.5":     {{"8.5.990", 4}},
			"python-3.15": {{"3.15.990", 9}},
			"bun-1":       {{next(now["bun-1"]), 9}},
			"deno-2":      {{next(now["deno-2"]), 9}},
			// There is another every other day, so it takes the newest that
			// has been out for some days.
			"uv-0.13": {{"0.13.996", 0}, {"0.13.995", 2}, {"0.13.994", 4}, {"0.13.993", 6}, {"0.13.992", 8}, {"0.13.991", 15}},
			// This one waits for that still.
			"node-24":    {{node + "992", 1}, {node + "991", 7}, {node + "990", 12}},
			"composer-2": {{next(now["composer-2"]), 6}},
			"mysql-8.4":  {{now["mysql-8.4"] + ".1", 20}},
		},
		unreadable: map[string]bool{"mysql-8.0": true},
		wrong:      map[string]bool{"composer-2": true},
	}
	output := filepath.Join(t.TempDir(), "output")
	t.Setenv("GITHUB_OUTPUT", output)
	updates, f, err := h.releases(v, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for i, line := range lines(updates) {
		got[updates[i].Item] = strings.TrimPrefix(line, updates[i].Item+" ")
	}
	for line, want := range map[string]string{
		"php-8.4":     "%s to 8.4.990 ready",
		"php-8.5":     "%s to 8.5.990 waits: waits until 21 March, 12:00 UTC",
		"php-8.3":     "%s to %[1]s newest",
		"python-3.15": "%s to 3.15.990 ready",
		"bun-1":       "%s to " + next(now["bun-1"]) + " waits: failed 3 times, so it waits for a person or the next release",
		"deno-2":      "%s to " + next(now["deno-2"]) + " ready",
		"uv-0.13":     "%s to 0.13.993 ready",
		"node-24":     "%s to " + node + "992 waits: waits until 22 March, 12:00 UTC",
		"composer-2":  "%s to " + next(now["composer-2"]) + " failed: checking its files: the vendor's signature of it isn't good",
		"mysql-8.4":   "%s to " + now["mysql-8.4"] + ".1 ready",
		"mysql-8.0":   "%s to  failed: looking for its releases: the vendor's list names no release of MySQL 8.0",
	} {
		if want = fmt.Sprintf(want, now[line]); got[line] != want {
			t.Errorf("%s: %s, want %s", line, got[line], want)
		}
	}
	// What has ended isn't looked at.
	if _, ok := got["php-7.4"]; ok || now["php-7.4"] == "" {
		t.Errorf("PHP 7.4 is at %q, and there are updates of %q", now["php-7.4"], got["php-7.4"])
	}
	if got, _ := os.ReadFile(output); string(got) != `trials=[{"item":"services/mysql-8-4","name":"mysql-8.4"},{"item":"runtimes/php-8-4-trial","name":"php-8.4"},{"item":"runtimes/python-3-15-trial","name":"python-3.15"},{"item":"runtimes/deno-2","name":"deno-2"},{"item":"runtimes/python-3-13","name":"uv-0.13"}]`+"\n" {
		t.Errorf("the workflow tries %s", got)
	}

	// The checkout has the new releases, and so does one that takes the
	// difference, as the server that tries them is built from.
	after := pins(t, h.checkout)
	for line, want := range map[string]string{"php-8.4": "8.4.990", "php-8.5": now["php-8.5"], "python-3.15": "3.15.990", "uv-0.13": "0.13.993", "mysql-8.4": now["mysql-8.4"] + ".1", "composer-2": now["composer-2"]} {
		if after[line] != want {
			t.Errorf("the tables have %s %s, not %s", line, after[line], want)
		}
	}
	other := filepath.Join(t.TempDir(), "other")
	h.run(h.work, "clone", "--quiet", h.origin, other)
	h.run(other, "apply", filepath.Join(f.out, pinsFile))
	if a, b := h.run(h.checkout, "diff"), h.run(other, "diff"); a != b || a == "" {
		t.Errorf("another checkout with the releases is different:\n%s\nand\n%s", a, b)
	}
	if data, _ := os.ReadFile(filepath.Join(filepath.Dir(h.checkout), "items")); string(data) != "./modules/builder ./modules/databases ./modules/web -args -update\n" {
		t.Errorf("the items were written with %q", data)
	}

	item := func(name string) *recipes.Recipe { return readRecipe(t, f, name) }
	// The catalog's own item is tried where the server has one release of
	// the line.
	if mysql := item("new/services/mysql-8-4"); mysql.Version != "8.4" || !strings.Contains(mysql.Description, "installs MySQL "+now["mysql-8.4"]+".1 ") {
		t.Errorf("MySQL 8.4 is tried with %s: %s", mysql.Version, mysql.Description)
	}
	// The builder has more than one, so it's one made for the trial, which
	// names the release.
	if python := item("new/runtimes/python-3-15-trial"); python.Version != "3.15.990" || len(python.Resources) != 1 || python.Resources[0].Spec["version"] != "3.15.990" {
		t.Errorf("Python 3.15 is tried with %+v", python)
	}
	php := item("new/runtimes/php-8-4-trial")
	if len(php.Resources) != 1 || php.Resources[0].Kind != "builder.recipe" || php.Version != "8.4.990" {
		t.Errorf("PHP 8.4 is tried with %+v", php)
	}
	spec := fmt.Sprint(php.Resources[0].Spec)
	for _, want := range []string{"version:8.4.990", "name:redis", "name:intl", "runtime:php"} {
		if !strings.Contains(spec, want) {
			t.Errorf("the trial's build of PHP has no %s: %s", want, spec)
		}
	}
	for _, name := range []string{"old", "new/runtimes/python-3-15", "new/runtimes/composer-2-trial"} {
		if _, err := os.Stat(filepath.Join(f.out, filepath.FromSlash(name))); !os.IsNotExist(err) {
			t.Errorf("there is %s: %v", name, err)
		}
	}
	if len(h.said) > 0 {
		t.Errorf("looking for releases changed GitHub: %q", h.said)
	}
}

// Each line whose releases the modules pin has something to try them with,
// which the catalog's rules allow.
func TestEveryLineHasATrial(t *testing.T) {
	h := newHub(t)
	h.tables()
	v := &vendorLists{newer: map[string][]out{}}
	for line, version := range pins(t, filepath.Join("..", "..")) {
		v.newer[line] = []out{{next(version), 9}}
	}
	updates, f, err := h.releases(v, nil)
	if err != nil {
		t.Fatal(err)
	}
	made := 0
	for _, u := range updates {
		if u.State != ready {
			t.Errorf("%s is %s: %s", u.Item, u.State, u.Note)
			continue
		}
		r := readRecipe(t, f, "new/"+u.Tried)
		// An item made for the trial is of the release, and the programs
		// that servers get along with Racksail are tried as an update, too.
		if strings.HasSuffix(u.Tried, trialSuffix) {
			made++
			if r.Version != u.To || u.Tried != madeFor(u) {
				t.Errorf("%s is tried with %s of version %s, not %s", u.Item, u.Tried, r.Version, u.To)
			}
		}
		if _, err := os.Stat(filepath.Join(f.out, "old", filepath.FromSlash(u.Tried))); (err == nil) != u.program() {
			t.Errorf("%s before %s: %v", u.Item, u.To, err)
		} else if err == nil && readRecipe(t, f, "old/"+u.Tried).Version != u.From {
			t.Errorf("%s before %s isn't %s", u.Item, u.To, u.From)
		}
		// Each module that pins a release has to install it, the builder
		// this very one.
		for _, m := range u.Modules {
			i := slices.IndexFunc(r.Resources, func(res recipes.Resource) bool { return strings.HasPrefix(res.Kind, m+".") })
			switch ext, isExtension := strings.CutPrefix(u.Item, "pecl-"); {
			case i < 0:
				if usedBy[u.Item] == "" {
					t.Errorf("%s is tried with %s, which has nothing of the %s module", u.Item, u.Tried, m)
				}
			case isExtension:
				for _, res := range r.Resources {
					if want := fmt.Sprint([]any{map[string]any{"name": ext, "version": u.To}}); fmt.Sprint(res.Spec["extensions"]) != want {
						t.Errorf("%s is tried with %s, which builds PHP with %v, not %s", u.Item, u.Tried, res.Spec["extensions"], want)
					}
				}
			case m == "builder" && r.Resources[i].Spec["version"] != u.To:
				t.Errorf("%s is tried with %s, which builds %v, not %s", u.Item, u.Tried, r.Resources[i].Spec["version"], u.To)
			}
		}
	}
	if made == 0 || made == len(updates) {
		t.Errorf("%d of %d trials are of items made for them", made, len(updates))
	}
	for line := range usedBy {
		if !slices.ContainsFunc(updates, func(u *update) bool { return u.Item == line }) {
			t.Errorf("no module pins releases of %s, which has an item that tries them", line)
		}
	}
}

// The panel takes what the items made for trials install: nothing else would
// tell, before a server is there to try them on, that a setting is
// misspelled or left out.
func TestThePanelTakesTheItemsMadeForTrials(t *testing.T) {
	root := filepath.Join("..", "..")
	lines, err := vendors.Lines(root)
	if err != nil {
		t.Fatal(err)
	}
	f := &finder{repo: repo{dir: root}}
	made := 0
	for _, l := range lines {
		u := &update{Item: l.ID, Name: l.Name, Modules: l.Modules()}
		if l.Ended || f.itemOf(u) != "" {
			continue
		}
		made++
		data, err := f.trialRecipe(u, l.Pinned)
		if err != nil {
			t.Errorf("%s: %v", l.ID, err)
			continue
		}
		r, err := recipes.Parse(data)
		if err != nil {
			t.Errorf("%s: %v", l.ID, err)
			continue
		}
		scope := store.ServerScope()
		if slices.ContainsFunc(r.Resources, func(res recipes.Resource) bool { return res.Kind == "web.site" }) {
			scope = store.AccountScope(store.NewID("acct"))
		}
		values, err := r.Values(r.Tests.Inputs)
		if err != nil {
			t.Errorf("%s: %v", l.ID, err)
			continue
		}
		req, err := r.Request(values, scope, store.Kinds())
		if err != nil {
			t.Errorf("%s: %v", l.ID, err)
			continue
		}
		for _, ch := range req.Changes {
			k, _ := store.Kinds().Get(ch.Kind)
			res := &store.Resource{Meta: store.Meta{ID: ch.ID, Kind: ch.Kind, Scope: scope, Labels: ch.Labels}, Spec: ch.Spec}
			if err := errors.Join(k.Default(t.Context(), res), k.Validate(t.Context(), res, nil)); err != nil {
				t.Errorf("%s: the panel refuses the %s %s: %v", l.ID, ch.Kind, ch.Spec, err)
			}
		}
	}
	if made < 40 {
		t.Errorf("only %d items are made for trials", made)
	}
}

// The programs that the modules install to do their work, and PHP's
// extensions, have no items in the catalog.
func TestFindingReleasesOfPrograms(t *testing.T) {
	h := newHub(t)
	h.tables()
	now := pins(t, filepath.Join("..", ".."))
	v := &vendorLists{newer: map[string][]out{}}
	for _, line := range []string{"restic", "headscale-0.29", "litestream", "oha", "llama-cpp", "wsdd", "pecl-redis", "pecl-igbinary"} {
		v.newer[line] = []out{{next(now[line]), 5}}
	}
	output := filepath.Join(t.TempDir(), "output")
	t.Setenv("GITHUB_OUTPUT", output)
	_, f, err := h.releases(v, nil)
	if err != nil {
		t.Fatal(err)
	}
	tries, _ := os.ReadFile(output)
	for _, want := range []string{
		`{"item":"runtimes/restic-trial","name":"restic"}`, `{"item":"runtimes/headscale-0-29-trial","name":"headscale-0.29"}`, `{"item":"runtimes/litestream-trial","name":"litestream"}`,
		`{"item":"runtimes/oha-trial","name":"oha"}`, `{"item":"models/llama-cpp-trial","name":"llama-cpp"}`, `{"item":"runtimes/wsdd-trial","name":"wsdd"}`,
		`{"item":"runtimes/pecl-redis-trial","name":"pecl-redis"}`, `{"item":"runtimes/pecl-igbinary-trial","name":"pecl-igbinary"}`,
	} {
		if !strings.Contains(string(tries), want) {
			t.Errorf("the workflow doesn't try %s but %s", want, tries)
		}
	}

	for _, at := range []string{"old/", "new/"} {
		version := func(line string) string { return map[string]string{"old/": now[line], "new/": next(now[line])}[at] }
		restic := readRecipe(t, f, at+"runtimes/restic-trial")
		if policy := restic.Resources[1]; restic.Version != version("restic") || policy.Kind != "backups.policy" || fmt.Sprint(policy.Spec["destinations"]) != "[${resources.destination.id}]" || restic.Resources[0].Name != "destination" {
			t.Errorf("%srestic is tried with %+v", at, restic)
		}
		litestream := readRecipe(t, f, at+"runtimes/litestream-trial")
		if len(litestream.Inputs) != 1 || litestream.Inputs[0].Kind != "cluster.server" || litestream.Tests.Inputs["server"] == nil || litestream.Resources[0].Spec["server"] != "${inputs.server}" {
			t.Errorf("%sLitestream is tried with %+v", at, litestream)
		}
		// llama.cpp runs a model of the catalog's, as its recipe has that.
		model, llama := readRecipe(t, &finder{out: filepath.Join(h.checkout, "catalog")}, trialModel), readRecipe(t, f, at+"models/llama-cpp-trial")
		if llama.Version != version("llama-cpp") || llama.ID != "llama-cpp-trial" || fmt.Sprint(llama.Resources) != fmt.Sprint(model.Resources) || fmt.Sprint(llama.Requires) != fmt.Sprint(model.Requires) {
			t.Errorf("%sllama.cpp is tried with %+v, and the model is %+v", at, llama, model)
		}
	}

	// An extension is built for the oldest and the newest PHP that the
	// release before it is for, as far as the new one is. The lines of PHP
	// that igbinary's newest release isn't built for keep another.
	lines, err := vendors.Lines(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []string{"redis", "igbinary"} {
		i := slices.IndexFunc(lines, func(l vendors.Line) bool { return l.ID == "pecl-"+item && len(l.PHP) > 0 })
		if i < 0 {
			t.Fatalf("the tables have no line of %s with its lines of PHP", item)
		}
		oldest := lines[i].PHP[0]
		var builds []string
		for _, res := range readRecipe(t, f, "new/runtimes/pecl-"+item+"-trial").Resources {
			builds = append(builds, fmt.Sprint(res.Spec["version"]))
		}
		php := builder.LatestReleases(builder.PHP)
		slices.SortFunc(php, func(a, b builder.Release) int { return vendors.Compare(a.Version, b.Version) })
		first, _ := builder.LatestRelease(builder.PHP, oldest)
		equal(t, "the PHP that "+item+" is built with", builds, []string{first.Version, php[len(php)-1].Version})
	}
	if _, err := os.Stat(filepath.Join(f.out, "old", "runtimes", "pecl-redis-trial")); !os.IsNotExist(err) {
		t.Errorf("an extension is tried as an update: %v", err)
	}
}

// A run can try the releases that are pinned instead, and changes nothing.
func TestTryingThePinnedReleases(t *testing.T) {
	h := newHub(t)
	h.tables()
	now := pins(t, filepath.Join("..", ".."))
	h.issues = []map[string]any{{"number": 1, "title": "Words", "body": releaseMark + "wsdd -->\nWords.", "user": map[string]string{"type": "Bot"}}}
	v := &vendorLists{newer: map[string][]out{"wsdd": {{next(now["wsdd"]), 90}}}, wrong: map[string]bool{"oha": true}}
	updates, f, err := h.releases(v, func(f *finder) {
		f.only, f.current = []string{"wsdd", "pecl-apcu", "mysql-8.4", "oha"}, true
	})
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "checked", v.checked, []string{"mysql-8.4 " + now["mysql-8.4"], "pecl-apcu " + now["pecl-apcu"], "oha " + now["oha"], "wsdd " + now["wsdd"]})
	if wsdd := readRecipe(t, f, "new/runtimes/wsdd-trial"); wsdd.Version != now["wsdd"] {
		t.Errorf("wsdd is tried at %s", wsdd.Version)
	}
	if _, err := os.Stat(filepath.Join(f.out, "old")); !os.IsNotExist(err) {
		t.Errorf("there is an earlier release: %v", err)
	}
	if info, err := os.Stat(filepath.Join(f.out, pinsFile)); err != nil || info.Size() > 0 || h.run(h.checkout, "status", "--porcelain") != "" {
		t.Errorf("there is something to pin: %v, %v\n%s", info, err, h.run(h.checkout, "status", "--porcelain"))
	}
	main := h.run(h.origin, "rev-parse", "main")
	if err := h.merger(f, updates).finish(t.Context(), map[string]verdict{
		"runtimes/wsdd-trial":      {Version: now["wsdd"], Passed: true},
		"services/mysql-8-4":       {Version: "8.4", Passed: true},
		"runtimes/pecl-apcu-trial": {Version: now["pecl-apcu"], Step: "installing it", Reason: "PHP doesn't load it"},
	}); err != nil {
		t.Fatal(err)
	}
	table := summary(slices.DeleteFunc(updates, func(u *update) bool { return u.State == waits }))
	equal(t, "the table", strings.Split(table, "\n"), []string{
		"| Item | Version | |",
		"|---|---|---|",
		"| MySQL 8.4 | " + now["mysql-8.4"] + " | Works |",
		"| PHP's apcu extension | " + now["pecl-apcu"] + " | Failed: installing it: PHP doesn't load it |",
		"| oha | " + now["oha"] + " | Failed: checking its files: the vendor's signature of it isn't good |",
		"| wsdd | " + now["wsdd"] + " | Works |",
		"",
	})
	if n := h.checked(); n != 0 || len(h.said) > 0 || h.run(h.origin, "rev-parse", "main") != main || h.run(h.origin, "for-each-ref", "refs/heads/vendors/") != "" {
		t.Errorf("the checks ran %d times, GitHub heard %q, and the branches are\n%s", n, h.said, h.run(h.origin, "for-each-ref"))
	}
}

func TestFindingReleasesOfSomeLines(t *testing.T) {
	h := newHub(t)
	h.tables()
	v := &vendorLists{newer: map[string][]out{"php-8.4": {{"8.4.990", 1}}, "php-8.5": {{"8.5.990", 9}}, "ruby-4.0": {{"4.0.990", 9}}}}
	// Asked for by hand, they go without the wait.
	updates, _, err := h.releases(v, func(f *finder) { f.only, f.now = []string{"php-8.4", "ruby-4.0"}, true })
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "checked", v.checked, []string{"php-8.4 8.4.990", "ruby-4.0 4.0.990"})
	for _, u := range updates {
		if u.Item == "php-8.5" && (u.State != waits || u.Note != "this run is for php-8.4, ruby-4.0 alone") {
			t.Errorf("PHP 8.5 is %s: %s", u.State, u.Note)
		}
	}
	if _, _, err := h.releases(v, func(f *finder) { f.only = []string{"php-8.4", "php-9.9"} }); err == nil || err.Error() != "no module pins releases of php-9.9" {
		t.Errorf("a line nothing pins: %v", err)
	}
	// What someone is at isn't mixed with the releases.
	_, _, err = h.releases(v, func(f *finder) {
		if err := os.WriteFile(filepath.Join(h.checkout, "modules", "web", "more.go"), []byte("package web\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	if err == nil || err.Error() != "modules/web has changes that aren't committed, and new releases go there" {
		t.Errorf("in a checkout with changes: %v", err)
	}
}

func TestMergingReleases(t *testing.T) {
	h := newHub(t)
	h.tables()
	now := pins(t, filepath.Join("..", ".."))
	bun, deno, uv, mysql := next(now["bun-1"]), next(now["deno-2"]), next(now["uv-0.13"]), next(now["mysql-8.4"])
	// Deno fails for the third time, and uv works this time.
	h.git("switch", "--quiet", "--detach", "main")
	for line, subject := range map[string]string{"deno-2": "Update Deno to " + deno, "uv-0.13": "Update uv to " + uv, "ruby-4.0": "Update Ruby 4.0 to 4.0.5"} {
		h.git("commit", "--quiet", "--allow-empty", "--message", subject+"\n\nWords.\n\nFailed: 2\nRun: https://example.com")
		h.git("push", "--quiet", "origin", "HEAD:refs/heads/vendors/"+line)
	}
	h.git("switch", "--quiet", "main")
	issue := func(n int, mark, about string) map[string]any {
		return map[string]any{"number": n, "title": "About " + about, "body": mark + about + " -->\nWords.", "user": map[string]string{"type": "Bot"}}
	}
	h.issues = []map[string]any{issue(1, releaseMark, "uv-0.13"), issue(2, releaseMark, "ruby-4.0"), issue(3, issueMark, "apps/lamp"), issue(4, releaseMark, "node-12"), issue(5, releaseMark, "mysql-8.0")}

	v := &vendorLists{
		newer: map[string][]out{
			"php-8.4": {{"8.4.990", 9}}, "python-3.15": {{"3.15.990", 9}}, "python-3.14": {{"3.14.990", 9}}, "python-3.13": {{"3.13.990", 9}},
			"bun-1": {{bun, 9}}, "deno-2": {{deno, 9}}, "uv-0.13": {{uv, 9}}, "mysql-8.4": {{mysql, 9}},
		},
		unreadable: map[string]bool{"mysql-8.0": true},
	}
	updates, f, err := h.releases(v, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Someone puts another release of Python 3.14 on main meanwhile.
	table := h.on("main", "modules/builder/data_runtimes.go")
	h.commit("main", 0, map[string]string{"modules/builder/data_runtimes.go": strings.Replace(table, `pythonRelease("`+now["python-3.14"], `pythonRelease("3.14.980`, 1)})

	m := h.merger(f, updates)
	m.items = itemsScript
	m.checks = [][]string{{"sh", "-c", `echo run >>../checks; ! grep -q '"3[.]13[.]990"' modules/builder/data_runtimes.go || { echo "--- FAIL: TestPython"; echo "    x_test.go:1: Python 3.13.990 is bad"; exit 1; }`}}
	found := map[string]verdict{"runtimes/deno-2": {Version: "2", Step: "installing Deno 2 2", Reason: "it is ill", Notes: []string{"Deno 2 1 doesn't work, so updating it wasn't tried: it was ill before"}}}
	for _, item := range []string{"services/mysql-8-4", "runtimes/php-8-4-trial", "runtimes/python-3-15-trial", "runtimes/python-3-14-trial", "runtimes/python-3-13-trial", "runtimes/python-3-13"} {
		found[item] = verdict{Version: "whatever", Passed: true}
	}
	if err := m.finish(t.Context(), found); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, u := range updates {
		got[u.Item] = string(u.State) + ": " + u.Note
	}
	for line, want := range map[string]string{
		"mysql-8.4": "merged: ", "php-8.4": "merged: ", "python-3.15": "merged: ", "uv-0.13": "merged: ", "ruby-4.0": "newest: ",
		"python-3.14": "waits: main's release changed while it was tried, so it's looked at again",
		"python-3.13": "failed: running the checks with it: TestPython fails: x_test.go:1: Python 3.13.990 is bad",
		"bun-1":       "waits: its trial ended before it got to the app, which says nothing about it",
		"deno-2":      "failed: installing Deno 2 2: it is ill",
	} {
		if got[line] != want {
			t.Errorf("%s is %s, want %s", line, got[line], want)
		}
	}

	// Each is on main as a commit of its own, with the items that go with it.
	fresh := h.clone()
	equal(t, "main's commits", strings.Split(h.run(h.checkout, "log", "-4", "--format=%s", "origin/main"), "\n"), []string{"Update uv to " + uv, "Update Python 3.15 to 3.15.990", "Update PHP 8.4 to 8.4.990", "Update MySQL 8.4 to " + mysql})
	equal(t, "what MySQL's commit changes", strings.Split(h.run(h.checkout, "show", "--format=", "--name-only", "origin/main~3"), "\n"), []string{"catalog/services/mysql-8-4/recipe.yaml", "modules/databases/releases.go"})
	on := pins(t, fresh.dir)
	for line, want := range map[string]string{"mysql-8.4": mysql, "php-8.4": "8.4.990", "python-3.15": "3.15.990", "python-3.14": "3.14.980", "python-3.13": now["python-3.13"], "uv-0.13": uv, "bun-1": now["bun-1"], "deno-2": now["deno-2"]} {
		if on[line] != want {
			t.Errorf("main has %s %s, not %s", line, on[line], want)
		}
	}

	// What failed is on a branch, which says how often it did.
	equal(t, "branches", strings.Split(h.run(h.checkout, "for-each-ref", "--format=%(refname:lstrip=3) %(contents:subject) %(contents:trailers:key=Failed,valueonly,separator=%2C)", "refs/remotes/origin/vendors/"), "\n"), []string{
		"vendors/deno-2 Update Deno to " + deno + " 3",
		"vendors/mysql-8.0 Look for newer releases of MySQL 8.0 1",
		"vendors/python-3.13 Update Python 3.13 to 3.13.990 1",
	})
	h.run(h.checkout, "switch", "--quiet", "--detach", "origin/vendors/deno-2")
	if on := pins(t, fresh.dir); on["deno-2"] != deno || on["uv-0.13"] != uv {
		t.Errorf("Deno's branch has Deno %s and uv %s", on["deno-2"], on["uv-0.13"])
	}
	if body := h.run(h.checkout, "log", "-1", "--format=%b"); !strings.Contains(body, "installing Deno 2 2: it is ill") || !strings.Contains(body, m.run) {
		t.Errorf("the commit on Deno's branch says\n%s", body)
	}

	var opened []string
	said := slices.DeleteFunc(slices.Clone(h.said), func(s string) bool {
		if strings.HasPrefix(s, "POST /issues {") {
			opened = append(opened, s)
			return true
		}
		return false
	})
	slices.Sort(said[3:])
	equal(t, "GitHub heard", said, []string{
		`POST /actions/workflows/catalog.yml/dispatches {"ref":"main"}`,
		`POST /actions/workflows/builds.yml/dispatches {"ref":"main"}`,
		`POST /actions/workflows/ci.yml/dispatches {"ref":"main"}`,
		`PATCH /issues/1 {"state":"closed"}`,
		`PATCH /issues/2 {"state":"closed"}`,
		`PATCH /issues/4 {"state":"closed"}`,
		`POST /issues/1/comments {"body":"Racksail installs uv ` + uv + ` now."}`,
		`POST /issues/2/comments {"body":"Racksail installs Ruby ` + now["ruby-4.0"] + `, the newest release there is."}`,
		`POST /issues/4/comments {"body":"The update is gone, so there is nothing left to do here."}`,
	})
	if len(opened) != 1 || !strings.Contains(opened[0], `"title":"Deno `+deno+` doesn't work"`) || !strings.Contains(opened[0], "from Deno "+now["deno-2"]+" to "+deno+". It was tried 3 times") ||
		!strings.Contains(opened[0], "What is on main failed in that trial as well") || !strings.Contains(opened[0], "\\n```\\nDeno 2 1 doesn't work, so updating it wasn't tried: it was ill before\\n```\\n") ||
		!strings.Contains(opened[0], "vendors.yml) with `deno-2` as the line") || !strings.Contains(opened[0], "`trial-deno-2`") {
		t.Errorf("the issues: %q", opened)
	}

	// The next run takes what failed up again, and counts on.
	v.newer = map[string][]out{"deno-2": {{deno, 9}}, "python-3.13": {{"3.13.990", 9}}, "bun-1": {{bun, 9}}}
	updates, _, err = h.releases(v, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range updates {
		got[u.Item] = fmt.Sprintf("%s, failed %d times", u.State, u.Failed)
	}
	for line, want := range map[string]string{"deno-2": "waits, failed 3 times", "python-3.13": "ready, failed 1 times", "bun-1": "ready, failed 0 times", "mysql-8.0": "failed, failed 1 times", "uv-0.13": "newest, failed 0 times"} {
		if got[line] != want {
			t.Errorf("the next run: %s is %s, want %s", line, got[line], want)
		}
	}
}

// A list that can't be read any more is looked at again each time, and an
// issue says so after the third.
func TestAListThatCantBeRead(t *testing.T) {
	h := newHub(t)
	h.tables()
	v := &vendorLists{unreadable: map[string]bool{"ruby-3.4": true}}
	for run := 1; run <= 4; run++ {
		updates, f, err := h.releases(v, nil)
		if err != nil {
			t.Fatal(err)
		}
		m := h.merger(f, updates)
		if err := m.finish(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		if want := map[bool]int{true: 0, false: 1}[run < 3]; len(h.said) != want {
			t.Fatalf("after %d runs GitHub heard %q", run, h.said)
		}
		if run == 3 && (!strings.Contains(h.said[0], `"title":"Nothing tells whether there is a newer Ruby 3.4"`) || !strings.Contains(h.said[0], "It looked 3 times")) {
			t.Errorf("the issue: %q", h.said)
		}
		h.said = nil
	}
	v.unreadable = nil
	h.issues = []map[string]any{{"number": 8, "title": "Words", "body": releaseMark + "ruby-3.4 -->\nWords.", "user": map[string]string{"type": "Bot"}}}
	updates, f, err := h.releases(v, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.merger(f, updates).finish(t.Context(), nil); err != nil || len(h.said) != 2 {
		t.Errorf("once it can be read, GitHub hears %q, %v", h.said, err)
	}
	if left := h.run(h.origin, "for-each-ref", "refs/heads/vendors/"); left != "" {
		t.Errorf("branches are left: %s", left)
	}
}

// One release that breaks the checks doesn't hold up the others.
func TestAReleaseThatBreaksTheChecks(t *testing.T) {
	h := newHub(t)
	h.tables()
	v := &vendorLists{newer: map[string][]out{"php-8.4": {{"8.4.990", 9}}, "python-3.14": {{"3.14.990", 9}}, "ruby-3.4": {{"3.4.990", 9}}}}
	updates, _, err := h.releases(v, func(f *finder) {
		f.checks = [][]string{{"sh", "-c", `! grep -q '"3[.]14[.]990"' modules/builder/data_runtimes.go || { echo "--- FAIL: TestReleases"; echo "    x_test.go:1: 3.14.990 is bad"; exit 1; }`}}
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range updates {
		want := map[string]state{"php-8.4": ready, "python-3.14": failed, "ruby-3.4": ready}[u.Item]
		if want != "" && u.State != want {
			t.Errorf("%s is %s: %s", u.Item, u.State, u.Note)
		}
	}
	if now := pins(t, h.checkout); now["php-8.4"] != "8.4.990" || now["python-3.14"] == "3.14.990" || now["ruby-3.4"] != "3.4.990" {
		t.Errorf("the checkout has %v", now)
	}
}
