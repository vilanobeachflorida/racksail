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
	n := map[string]int{"node": 3, "bun": 2, "deno": 2, "uv": 2, "mysql": 2}[product]
	for i := range max(n, 1) {
		arch := []string{"x86_64-minimal", "aarch64", "source"}[i]
		r.Files = append(r.Files, vendors.File{
			URL:    "https://vendor.example/" + product + "-" + series + "/" + product + "-" + version + "-linux-glibc2.28-" + arch + ".tar.xz",
			SHA256: strings.Repeat(fmt.Sprintf("%x", 10+i), 64), Size: int64(700<<20 + i),
		})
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
	for _, name := range []string{"modules/databases/releases.go", "modules/databases/manifest.yaml", "modules/web/runtimes.go", "modules/builder/data_php.go", "modules/builder/data_runtimes.go"} {
		add(name)
	}
	for _, dir := range []string{"catalog/runtimes", "catalog/services", "catalog/apps/symfony", "catalog/apps/wordpress-site"} {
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
	return version[:strings.LastIndexAny(version, ".-")+1] + "990"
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

	item := func(name string) *recipes.Recipe {
		data, err := os.ReadFile(filepath.Join(f.out, filepath.FromSlash(name), recipeFile))
		if err != nil {
			t.Fatal(err)
		}
		r, err := recipes.Parse(data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return r
	}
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
		data, err := os.ReadFile(filepath.Join(f.out, "new", filepath.FromSlash(u.Tried), recipeFile))
		if err != nil {
			t.Error(err)
			continue
		}
		if strings.HasSuffix(u.Tried, "-trial") {
			made++
		}
		r, err := recipes.Parse(data)
		if err != nil {
			t.Errorf("%s: %v", u.Tried, err)
			continue
		}
		// Each module that pins a release has to install it, the builder
		// this very one.
		for _, m := range u.Modules {
			i := slices.IndexFunc(r.Resources, func(res recipes.Resource) bool { return strings.HasPrefix(res.Kind, m+".") })
			if usedBy[u.Item] == "" && i < 0 {
				t.Errorf("%s is tried with %s, which has nothing of the %s module", u.Item, u.Tried, m)
			} else if m == "builder" && r.Resources[i].Spec["version"] != u.To {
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
	found := map[string]verdict{"runtimes/deno-2": {Version: "2", Step: "installing Deno 2 2", Reason: "it is ill"}}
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
