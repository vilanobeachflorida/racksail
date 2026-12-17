package builder

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// resetCatalog makes the tables' index again, after a test changed them.
func resetCatalog() {
	catalogOnce = sync.Once{}
	theCatalog = nil
}

// withRelease adds a release to the tables, as a Racksail update that
// brings it does, until the test ends or restore is called.
func withRelease(t *testing.T, rel Release) (restore func()) {
	t.Helper()
	table := map[string]*[]Release{PHP: &phpReleases, Node: &nodeReleases, Python: &pythonReleases, Ruby: &rubyReleases}[rel.Runtime]
	saved := slices.Clone(*table)
	*table = append(*table, rel)
	resetCatalog()
	restore = func() {
		*table = saved
		resetCatalog()
	}
	t.Cleanup(restore)
	return restore
}

var php8499 = phpRelease("8.4.99", "tar.xz", strings.Repeat("ab", 32), 13800000, "bookworm", false)

// A recipe that names a line moves to the line's new release when an
// update of Racksail brings one, with its checks and rollback, while one
// pinned to a release stays on it.
func TestLinesFollowTheirNewestRelease(t *testing.T) {
	m := newModule()
	e := newEnv(t, m)
	line := createRecipe(t, e, RecipeSpec{Runtime: PHP, Version: "8.4", Extensions: []RecipeExtension{{Name: "intl"}}})
	pinned := createRecipe(t, e, RecipeSpec{Runtime: PHP, Version: "8.4.26", Extensions: []RecipeExtension{{Name: "gd"}}})
	first := getRecipe(t, e, line)
	newest, _ := LatestRelease(PHP, "8.4")
	if first.Spec.Version != "8.4" || first.Status.Version != newest.Version || first.Status.Active == nil {
		t.Fatalf("the line's recipe: %+v %+v", first.Spec, first.Status)
	}
	withRelease(t, php8499)
	for _, id := range []store.ID{line, pinned} {
		if err := e.Runner.Reconcile(context.Background(), id, nil); err != nil {
			t.Fatal(err)
		}
	}
	settleBuilds(t, e, m)
	moved := getRecipe(t, e, line)
	if moved.Status.Version != "8.4.99" || moved.Status.Active == nil || moved.Status.Active.Recipe.Version != "8.4.99" ||
		moved.Status.Previous == nil || moved.Status.Previous.Hash != first.Status.Active.Hash {
		t.Errorf("after the update: %+v", moved.Status)
	}
	if got := linkTarget(t, e, line); got != BundlePath(moved.Status.Hash) {
		t.Errorf("the line's link -> %q", got)
	}
	if kept := getRecipe(t, e, pinned); kept.Status.Version != "8.4.26" || kept.Status.Phase != store.PhaseReady {
		t.Errorf("the pinned recipe: %+v", kept.Status)
	}
}

// A line of Node.js is a major version, whose newest release is the one
// that's offered and built ahead. A recipe that names the minor version, too,
// stays on that.
func TestALineOfNodeIsAMajorVersion(t *testing.T) {
	saved := slices.Clone(nodeReleases)
	t.Cleanup(func() {
		nodeReleases = saved
		resetCatalog()
	})
	next := nodeReleases[0]
	if next.Version != "18.20.8" {
		t.Fatalf("the first release of Node.js is %s", next.Version)
	}
	next.Version = "18.21.0"
	nodeReleases = append(nodeReleases, next)
	resetCatalog()

	for version, want := range map[string]string{"18": "18.21.0", "18.20": "18.20.8", "18.20.8": "18.20.8"} {
		if rel, _ := ResolveRelease(Node, version); rel.Version != want {
			t.Errorf("Node.js %s is %s, want %s", version, rel.Version, want)
		}
		if problems := recipeProblems(RecipeSpec{Runtime: Node, Version: version}); len(problems) > 0 {
			t.Errorf("a recipe of Node.js %s: %+v", version, problems)
		}
	}
	majors := map[string]int{}
	for _, rel := range LatestReleases(Node) {
		majors[rel.Line()]++
		if rel.Version == "18.20.8" {
			t.Error("18.20.8 is offered beside 18.21.0")
		}
	}
	for line, n := range majors {
		if n != 1 {
			t.Errorf("%d releases of Node.js %s are offered", n, line)
		}
	}
	for _, offer := range Offers() {
		for _, v := range offer.Versions {
			if offer.Runtime == Node && strings.HasPrefix(v.Version, "18.") && (v.Line != "18" || v.Latest != (v.Version == "18.21.0")) {
				t.Errorf("the offer of Node.js 18: %+v", v)
			}
		}
	}
}

// A build in use stays in use when the tables no longer have its
// release, as after going back to an older Racksail: the recipe says it
// can't be built again, and the cleanup keeps its build.
func TestBuildsInUseOutliveTheirRelease(t *testing.T) {
	m := newModule()
	e := newEnv(t, m)
	restore := withRelease(t, php8499)
	id := createRecipe(t, e, RecipeSpec{Runtime: PHP, Version: "8.4.99"})
	built := getRecipe(t, e, id)
	if built.Status.Active == nil {
		t.Fatalf("status: %+v", built.Status)
	}
	restore()
	if err := e.Runner.Reconcile(context.Background(), id, nil); err != nil {
		t.Fatal(err)
	}
	obj := getRecipe(t, e, id)
	if obj.Status.Phase != store.PhaseDegraded || obj.Status.Code != ErrNotBuildable.Code || obj.Status.Active == nil || obj.Status.Active.Hash != built.Status.Active.Hash {
		t.Errorf("status: %+v", obj.Status)
	}
	if got := linkTarget(t, e, id); got != built.Status.Active.Path {
		t.Errorf("link -> %q", got)
	}
	if _, err := m.Clean(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Machine.Backend().Files.Stat(context.Background(), built.Status.Active.Path); err != nil {
		t.Error("the cleanup removed the build in use")
	}
}

// The preview of a recipe that compiles here says everything that takes:
// mmdebstrap, the user builds run as, the build root and the sources.
func TestThePreviewOfABuildSaysWhatItInstalls(t *testing.T) {
	m := newModule()
	e := newEnv(t, m)
	preview, err := e.Submit(t, changeset.Request{DryRun: true, Title: "Build", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Recipe.Name(), ID: store.NewID(Recipe.Info().Prefix), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, RecipeSpec{Runtime: PHP, Version: "5.6", Extensions: []RecipeExtension{{Name: "mysql"}}}),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, eff := range preview.Effects {
		got = append(got, string(eff.Type)+" "+eff.Action+" "+eff.Target)
	}
	all := strings.Join(got, "\n")
	for _, want := range []string{"package install mmdebstrap", "user create racksail-builder", "download download the Debian 8 build root", "download download php"} {
		if !strings.Contains(all, want) {
			t.Errorf("the preview lacks %q:\n%s", want, all)
		}
	}
}

// tableEntries are every release the tables have, and every PECL release
// they have for each PHP line.
func tableEntries() []string {
	var out []string
	for _, rt := range runtimeNames {
		for _, r := range Releases(rt) {
			out = append(out, rt+" "+r.Version)
		}
	}
	for _, rel := range LatestReleases(PHP) {
		for _, ext := range Extensions() {
			for _, b := range ext.Builds {
				if !b.inLines(rel.Line()) {
					continue
				}
				for _, p := range b.PECL {
					out = append(out, "pecl "+ext.Name+" "+rel.Line()+" "+p.Version)
				}
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Releases are only ever added to the tables: a recipe pinned to one, and
// its hash, must keep working after newer ones arrive. testdata/
// releases.txt lists every release and PECL release the tables have had;
// go test -update adds the new ones and never drops one.
func TestTablesOnlyGrow(t *testing.T) {
	path := filepath.Join("testdata", "releases.txt")
	have := tableEntries()
	var listed []string
	if data, err := os.ReadFile(path); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
				listed = append(listed, line)
			}
		}
	} else if !*update {
		t.Fatalf("%v (run go test -update to write it)", err)
	}
	for _, l := range listed {
		if !slices.Contains(have, l) {
			t.Errorf("%s left the tables; the recipes pinned to it would stop building, so releases are only ever added", l)
		}
	}
	if *update {
		all := append(slices.Clone(listed), have...)
		slices.Sort(all)
		all = slices.Compact(all)
		text := "# Every release and PECL release the builder's tables have had, which they keep.\n" + strings.Join(all, "\n") + "\n"
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, h := range have {
		if !slices.Contains(listed, h) {
			t.Errorf("%s isn't in testdata/releases.txt (run go test -update)", h)
		}
	}
}
