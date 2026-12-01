package recipestest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
)

func TestFold(t *testing.T) {
	got := Fold("PHP 8.4 as packages.sury.org builds it, with mysql, pgsql and opcache.", "  ", 30)
	want := "  PHP 8.4 as packages.sury.org\n  builds it, with mysql, pgsql\n  and opcache.\n"
	if got != want {
		t.Errorf("folded:\n%s\nnot:\n%s", got, want)
	}
	// A word longer than the width has a line of its own.
	if got := Fold("see https://packages.sury.org/php/ first", "  ", 20); got != "  see\n  https://packages.sury.org/php/\n  first\n" {
		t.Errorf("a long word folds as:\n%s", got)
	}
}

func TestJoinWords(t *testing.T) {
	for _, c := range []struct {
		words []string
		want  string
	}{
		{nil, ""},
		{[]string{"curl"}, "curl"},
		{[]string{"curl", "gd"}, "curl and gd"},
		{[]string{"curl", "gd", "intl"}, "curl, gd and intl"},
	} {
		if got := JoinWords(c.words); got != c.want {
			t.Errorf("%v joins as %q, not %q", c.words, got, c.want)
		}
	}
}

// What the items say of an end of life depends on ItemsAsOf alone: an end
// before that day came, and one on the day or after it didn't yet. The
// cases count from ItemsAsOf, which the catalog workflow moves daily.
func TestEnded(t *testing.T) {
	asOf, err := time.Parse(time.DateOnly, ItemsAsOf)
	if err != nil {
		t.Fatalf("ItemsAsOf isn't a date: %v", err)
	}
	day := func(days int) string { return asOf.AddDate(0, 0, days).Format(time.DateOnly) }
	for eol, want := range map[string]bool{"2015-09-03": true, day(-365): true, day(-1): true, ItemsAsOf: false, day(1): false, day(365): false} {
		got, err := Ended(eol)
		if err != nil || got != want {
			t.Errorf("an end of life on %s ended as of %s: %v, %v", eol, ItemsAsOf, got, err)
		}
	}
	if _, err := Ended("31 December 2026"); err == nil {
		t.Error("a date written out was taken")
	}
	if day, err := Day("2026-12-31"); err != nil || day != "31 December 2026" {
		t.Errorf("the day is %q, %v", day, err)
	}
}

// recorder keeps what Sync reports rather than fail the test: the errors,
// and what stopped it, when something did.
type recorder struct {
	testing.TB
	errs    []string
	stopped string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

func (r *recorder) Fatalf(format string, args ...any) {
	r.stopped = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func (r *recorder) Fatal(args ...any) {
	r.stopped = fmt.Sprint(args...)
	runtime.Goexit()
}

// record runs Sync with a recorder, in a goroutine of its own for stopping
// to end, and gives the recorder.
func record(t *testing.T, w Writer, items []Item) *recorder {
	t.Helper()
	r := &recorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Sync(r, items)
	}()
	<-done
	return r
}

func writeItem(t *testing.T, dir, id, recipe string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, id), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id, "recipe.yaml"), []byte(recipe), 0o644); err != nil {
		t.Fatal(err)
	}
}

const header = "# Written from the tables; edit those instead.\n"

// item is a runtime item at a version, as a writer renders it.
func item(version, summary string) Item {
	return Item{ID: "php-8-4", Icon: "<svg/>", Recipe: header + `format: 1
kind: runtime
id: php-8-4
name: PHP 8.4
version: "` + version + `"
summary: ` + summary + `
description: PHP from packages.sury.org.
license: PHP-3.01
licenseClass: open-source
homepage: https://www.php.net/
source: https://github.com/php/php-src
icon: icon.svg
categories: [php]
maintainers: [{name: Racksail maintainers, github: vilanobeachflorida}]
resources:
  - name: php
    kind: web.runtime
    spec: {name: php, version: "8.4"}
health:
  - {type: resource, target: php}
tests:
  timeoutSeconds: 900
`}
}

// A writer writes its items and removes those it wrote that the tables no
// longer have, and leaves alone what another writer wrote or someone keeps
// by hand; checking reports what differs.
func TestWriterSync(t *testing.T) {
	dir := t.TempDir()
	writeItem(t, dir, "php-7-4", header+"id: php-7-4\n")
	writeItem(t, dir, "php-5-4", "# Written from the builder's tables.\nid: php-5-4\n")
	writeItem(t, dir, "rabbitmq-4", "id: rabbitmq-4\n")
	items := []Item{item("8.4", "PHP 8.4.")}
	w := Writer{Dir: dir, Header: header, Command: "go test -update", Update: true, History: AsTheyAre(dir)}
	w.Sync(t, items)
	for id, there := range map[string]bool{"php-8-4": true, "php-7-4": false, "php-5-4": true, "rabbitmq-4": true} {
		if _, err := os.Stat(filepath.Join(dir, id)); (err == nil) != there {
			t.Errorf("%s is there: %v", id, err == nil)
		}
	}
	if icon, err := os.ReadFile(filepath.Join(dir, "php-8-4", "icon.svg")); err != nil || string(icon) != "<svg/>" {
		t.Errorf("the icon is %q, %v", icon, err)
	}

	w.Update = false
	r := record(t, w, items)
	if len(r.errs) != 0 || r.stopped != "" {
		t.Fatalf("the items just written don't check: %q %s", r.errs, r.stopped)
	}
	writeItem(t, dir, "php-7-4", header+"id: php-7-4\n")
	r = record(t, w, []Item{item("8.4", "PHP 8.4, the default.")})
	if len(r.errs) != 2 || !strings.Contains(r.errs[0], "php-8-4/recipe.yaml isn't what the tables say") ||
		!strings.Contains(r.errs[1], "php-7-4 is an item the tables don't have any more (run go test -update to remove it)") {
		t.Errorf("checking reports %q", r.errs)
	}
}

// A recipe that changes at the same version is written as its next
// revision, so panels that installed it find the upgrade; writing it again
// unchanged keeps the revision, and a new version starts again.
func TestWriterRevisions(t *testing.T) {
	dir := t.TempDir()
	w := Writer{Dir: dir, Header: header, Command: "go test -update", Update: true, History: AsTheyAre(dir)}
	revision := func() int {
		t.Helper()
		return revisionOf(t, dir, "php-8-4")
	}
	for i, c := range []struct {
		version, summary string
		want             int
	}{
		{"8.4", "PHP 8.4.", 0},
		{"8.4", "PHP 8.4.", 0},
		{"8.4", "PHP 8.4, the default.", 1},
		{"8.4", "PHP 8.4, the default.", 1},
		{"8.4", "PHP 8.4.", 2},
		{"8.5", "PHP 8.4.", 0},
	} {
		w.Sync(t, []Item{item(c.version, c.summary)})
		if got := revision(); got != c.want {
			t.Errorf("write %d of %s %q is revision %d, not %d", i, c.version, c.summary, got, c.want)
		}
	}
	w.Update = false
	if r := record(t, w, []Item{item("8.5", "PHP 8.4.")}); len(r.errs) != 0 || r.stopped != "" {
		t.Errorf("the item as written doesn't check: %q %s", r.errs, r.stopped)
	}
}

func TestNextRevision(t *testing.T) {
	data := []byte(item("8.4", "PHP 8.4.").Recipe)
	for want := 1; want <= 3; want++ {
		data = NextRevision(t, data)
		r, err := recipes.Parse(data)
		if err != nil || r.Revision != want || r.Version != "8.4" {
			t.Fatalf("the next revision is %d at %s: %v", r.Revision, r.Version, err)
		}
	}
	if _, err := WithRevision("id: php-8-4\n", 2); err == nil {
		t.Error("a recipe without a version took a revision")
	}
}

// revisionOf reads the revision of an item's recipe as written.
func revisionOf(t *testing.T, dir, id string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, id, "recipe.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := recipes.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return r.Revision
}

// repo is a git repository of its own in a temporary directory, with
// nothing of the user's or the system's git configuration.
type repo struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T) repo {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git isn't installed")
	}
	// A hook that runs the tests points these at its own repository.
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_COMMON_DIR"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// The tests run as they would outside CI, wherever they run, unless
	// they say otherwise.
	t.Setenv("GITHUB_ACTIONS", "")
	r := repo{t: t, dir: t.TempDir()}
	r.git("init", "--quiet", "--initial-branch", "main")
	return r
}

func (r repo) git(args ...string) {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.dir, "-c", "user.name=Racksail", "-c", "user.email=dev@racksail.test"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func (r repo) commit(message string) {
	r.t.Helper()
	r.git("add", "--all")
	r.git("commit", "--quiet", "--message", message)
}

// Revisions count from the recipe as main published it, where the branch
// left main: writing the items again before a commit keeps the revision,
// so do more commits on the branch, and an item new on the branch has
// none. A checkout without main counts from HEAD.
func TestWriterCountsRevisionsFromMain(t *testing.T) {
	r := newRepo(t)
	dir := filepath.Join(r.dir, "catalog", "runtimes")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	w := Writer{Dir: dir, Header: header, Command: "go test -update", Update: true}
	newer := item("8.5", "PHP 8.5.")
	newer.ID = "php-8-5"
	newer.Recipe = strings.ReplaceAll(newer.Recipe, "php-8-4", "php-8-5")
	for i, c := range []struct {
		step    func()
		summary string
		items   []Item
		want    map[string]int
	}{
		{nil, "PHP 8.4.", nil, map[string]int{"php-8-4": 0}},
		{func() { r.commit("Add PHP 8.4"); r.git("switch", "--quiet", "--create", "words") }, "PHP 8.4.", nil, map[string]int{"php-8-4": 0}},
		{nil, "PHP 8.4, the default.", nil, map[string]int{"php-8-4": 1}},
		{nil, "PHP 8.4, the line new sites get.", nil, map[string]int{"php-8-4": 1}},
		{func() { r.commit("Say which line sites get") }, "PHP 8.4, the default.", []Item{newer}, map[string]int{"php-8-4": 1, "php-8-5": 0}},
		{func() { r.commit("Add PHP 8.5") }, "PHP 8.4, the default.", []Item{{ID: newer.ID, Icon: newer.Icon, Recipe: strings.Replace(newer.Recipe, "summary: PHP 8.5.", "summary: PHP 8.5, the newest.", 1)}},
			map[string]int{"php-8-4": 1, "php-8-5": 0}},
		{func() { r.commit("Say PHP 8.5 is the newest"); r.git("branch", "--move", "main", "trunk") }, "PHP 8.4, the default.", nil, map[string]int{"php-8-4": 1}},
		{nil, "PHP 8.4.", nil, map[string]int{"php-8-4": 2}},
	} {
		if c.step != nil {
			c.step()
		}
		w.Sync(t, append([]Item{item("8.4", c.summary)}, c.items...))
		for id, want := range c.want {
			if got := revisionOf(t, dir, id); got != want {
				t.Errorf("write %d: %s is revision %d, not %d", i, id, got, want)
			}
		}
	}
	w.Update = false
	if rec := record(t, w, []Item{item("8.4", "PHP 8.4.")}); len(rec.errs) != 0 || rec.stopped != "" {
		t.Errorf("the items as written don't check: %q %s", rec.errs, rec.stopped)
	}
}

// Revisions count from the newest commit HEAD shares with main,
// origin/main or upstream/main, so a local main behind the remote's
// doesn't take them back; a HEAD further on than all of them stops the
// writer rather than take its revision back.
func TestWriterCountsRevisionsFromTheNewestMain(t *testing.T) {
	r := newRepo(t)
	dir := filepath.Join(r.dir, "catalog", "runtimes")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	w := Writer{Dir: dir, Header: header, Command: "go test -update", Update: true}
	written := func(summary string, want int) {
		t.Helper()
		w.Sync(t, []Item{item("8.4", summary)})
		if got := revisionOf(t, dir, "php-8-4"); got != want {
			t.Errorf("%q is revision %d, not %d", summary, got, want)
		}
	}
	for i, summary := range []string{"PHP 8.4.", "PHP 8.4, the default.", "PHP 8.4, the line new sites get."} {
		written(summary, i)
		r.commit("Say " + summary)
	}
	r.git("update-ref", "refs/remotes/origin/main", "HEAD")
	r.git("switch", "--quiet", "--create", "words")
	r.git("branch", "--force", "main", "HEAD~2")
	written("PHP 8.4, the line new sites get.", 2)
	written("PHP 8.4, for new sites.", 3)

	r.git("update-ref", "-d", "refs/remotes/origin/main")
	stopped := record(t, w, []Item{item("8.4", "PHP 8.4, for new sites.")}).stopped
	if !strings.Contains(stopped, "php-8-4 is at revision 2 at HEAD, further on than main as this checkout knows it") ||
		!strings.Contains(stopped, "fetch main and write the items again") {
		t.Errorf("behind main, the writer stops with %q", stopped)
	}

	r.git("update-ref", "refs/remotes/upstream/main", "HEAD")
	written("PHP 8.4, for new sites.", 3)
	w.Update = false
	if rec := record(t, w, []Item{item("8.4", "PHP 8.4, for new sites.")}); len(rec.errs) != 0 || rec.stopped != "" {
		t.Errorf("the item as written doesn't check: %q %s", rec.errs, rec.stopped)
	}
}

// In GitHub Actions, a checkout without main stops the writer rather than
// count from HEAD, as a shallow one would: new content written on a branch
// at a revision main already published would pass, and panels that
// installed that revision would never be offered it.
func TestWriterCountsRevisionsFromMainInCI(t *testing.T) {
	r := newRepo(t)
	t.Setenv("GITHUB_ACTIONS", "true")
	dir := filepath.Join(r.dir, "catalog", "runtimes")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	w := Writer{Dir: dir, Header: header, Command: "go test -update", Update: true}
	w.Sync(t, []Item{item("8.4", "PHP 8.4.")})
	r.commit("Add PHP 8.4")
	r.git("switch", "--quiet", "--create", "words")
	w.Sync(t, []Item{item("8.4", "PHP 8.4, the default.")})
	r.commit("Say which line sites get")
	if got := revisionOf(t, dir, "php-8-4"); got != 1 {
		t.Errorf("with main there, the item is revision %d, not 1", got)
	}

	r.git("branch", "--move", "main", "trunk")
	stopped := record(t, w, []Item{item("8.4", "PHP 8.4, the line new sites get.")}).stopped
	if !strings.Contains(stopped, "none of main, origin/main and upstream/main") || !strings.Contains(stopped, "fetch-depth: 0") {
		t.Errorf("without main, the writer stops with %q", stopped)
	}
	if got := revisionOf(t, dir, "php-8-4"); got != 1 {
		t.Errorf("stopped, the writer still wrote revision %d", got)
	}

	r.git("update-ref", "refs/remotes/origin/main", "trunk")
	w.Sync(t, []Item{item("8.4", "PHP 8.4, the line new sites get.")})
	if got := revisionOf(t, dir, "php-8-4"); got != 1 {
		t.Errorf("with origin/main there, the item is revision %d, not 1", got)
	}
}
