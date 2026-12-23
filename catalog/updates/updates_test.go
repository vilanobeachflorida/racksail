package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// clock is when the tests run the command.
var clock = time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC)

// recipe is an app's recipe at a version, with the digest of its image made
// of one digit over and over.
func recipe(id, version, digest string) string {
	return fmt.Sprintf(`format: 1
kind: app
id: %[1]s
name: %[2]s
# renovate: datasource=docker depName=ghcr.io/example/%[1]s
version: "%[3]s"
summary: The app %[1]s.
license: MIT
licenseClass: open-source
icon: icon.svg
categories: [media]
maintainers: [{name: Racksail maintainers, github: vilanobeachflorida}]
requires: {modules: [containers]}
resources:
  - name: app
    kind: containers.app
    spec:
      name: %[1]s
      # renovate: datasource=docker depName=ghcr.io/example/%[1]s
      image: ghcr.io/example/%[1]s:%[3]s
      digest: sha256:%[4]s
      updates: {policy: manual}
health:
  - {type: resource, target: app, timeoutSeconds: 300}
upgrade: {strategy: in-place, notes: Nothing to do.}
tests: {timeoutSeconds: 900}
`, id, strings.ToUpper(id[:1])+id[1:], version, strings.Repeat(digest, 64))
}

// hub is GitHub as far as the command uses it: a repository people and
// Renovate push to, the checkout the command runs in, and the API.
type hub struct {
	t *testing.T
	// origin is the repository, work where the test commits, and checkout
	// what the command runs in.
	origin, work, checkout string
	*github

	mu sync.Mutex
	// pulls, appeared, failures and issues are what the API tells of: pull
	// requests by branch, how many days ago a branch did, failed tries by
	// commit, and open issues.
	pulls    map[string]int
	appeared map[string]int
	failures map[string]int
	issues   []map[string]any
	// said is what the command told the API, in order.
	said []string
}

func newHub(t *testing.T) *hub {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git isn't installed")
	}
	// A hook that runs the tests points these at its own repository.
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_COMMON_DIR"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	dir := t.TempDir()
	// After a push, Git packs a repository's objects in the background, and
	// a clone made meanwhile fails when a file it is about to copy goes. The
	// repository pushed to reads files alone, not settings in the
	// environment.
	config := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(config, []byte("[maintenance]\n\tauto = false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// The command writes to these in GitHub Actions, where the tests run too.
	t.Setenv("GITHUB_OUTPUT", "")
	t.Setenv("GITHUB_STEP_SUMMARY", "")
	h := &hub{
		t: t, origin: filepath.Join(dir, "origin.git"), work: filepath.Join(dir, "work"), checkout: filepath.Join(dir, "checkout"),
		pulls: map[string]int{}, appeared: map[string]int{}, failures: map[string]int{},
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	h.github = &github{client: srv.Client(), api: srv.URL, repo: "example/racksail", token: "ghs_test"}
	h.run(dir, "init", "--quiet", "--bare", "--initial-branch", "main", h.origin)
	h.run(dir, "init", "--quiet", "--initial-branch", "main", h.work)
	h.git("remote", "add", "origin", h.origin)
	return h
}

// run runs git in a directory, and git in the one the test commits in.
func (h *hub) run(dir string, args ...string) string {
	h.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=Renovate", "-c", "user.email=bot@renovateapp.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		h.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func (h *hub) git(args ...string) string {
	h.t.Helper()
	return h.run(h.work, args...)
}

// commit commits files some days before the command runs, pushes them to a
// branch and returns the commit. An empty text removes the file.
func (h *hub) commit(branch string, daysAgo int, files map[string]string) string {
	h.t.Helper()
	for name, text := range files {
		file := filepath.Join(h.work, filepath.FromSlash(name))
		if text == "" {
			if err := os.Remove(file); err != nil {
				h.t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			h.t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			h.t.Fatal(err)
		}
	}
	at := clock.AddDate(0, 0, -daysAgo).Format(time.RFC3339)
	h.t.Setenv("GIT_AUTHOR_DATE", at)
	h.t.Setenv("GIT_COMMITTER_DATE", at)
	h.git("add", "--all")
	h.git("commit", "--quiet", "--message", "Change "+branch)
	h.git("push", "--quiet", "--force", "origin", "HEAD:refs/heads/"+branch)
	return h.git("rev-parse", "HEAD")
}

// branch commits files on a new branch off main, as Renovate does, and
// goes back to main.
func (h *hub) branch(name string, daysAgo int, files map[string]string) string {
	h.t.Helper()
	h.git("switch", "--quiet", "--detach", "main")
	commit := h.commit(name, daysAgo, files)
	h.git("switch", "--quiet", "main")
	return commit
}

// app is an item's files.
func app(id, version, digest string) map[string]string {
	return map[string]string{
		"catalog/apps/" + id + "/recipe.yaml": recipe(id, version, digest),
		"catalog/apps/" + id + "/icon.svg":    `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"><path d="M0 0h1v1z"/></svg>`,
	}
}

// clone makes the checkout the command runs in, as it is on GitHub now.
func (h *hub) clone() repo {
	h.t.Helper()
	if err := os.RemoveAll(h.checkout); err != nil {
		h.t.Fatal(err)
	}
	h.run(h.work, "clone", "--quiet", h.origin, h.checkout)
	return repo{dir: h.checkout}
}

// on reads a file from a branch on GitHub, "" when it isn't there.
func (h *hub) on(branch, file string) string {
	h.t.Helper()
	out, err := repo{dir: h.origin}.git(h.t.Context(), "show", branch+":"+file)
	if err != nil {
		return ""
	}
	return out
}

func (h *hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer ghs_test" {
		http.Error(w, "who are you?", http.StatusUnauthorized)
		return
	}
	at, ok := strings.CutPrefix(r.URL.Path, "/repos/example/racksail")
	if !ok {
		http.NotFound(w, r)
		return
	}
	answer := func(v any) { json.NewEncoder(w).Encode(v) }
	if r.Method != http.MethodGet {
		body, _ := io.ReadAll(r.Body)
		h.said = append(h.said, r.Method+" "+at+" "+string(body))
		answer(map[string]any{})
		return
	}
	switch {
	case at == "/pulls":
		out := []map[string]any{{"number": 99, "head": map[string]any{"ref": "renovate/lamp-in-the-catalog", "repo": map[string]any{"full_name": "someone/racksail"}}}}
		for branch, n := range h.pulls {
			out = append(out, map[string]any{"number": n, "head": map[string]any{"ref": branch, "repo": map[string]any{"full_name": h.repo}}})
		}
		answer(out)
	case at == "/activity" && r.URL.Query().Get("activity_type") == "branch_creation":
		out := []map[string]any{}
		branch := strings.TrimPrefix(r.URL.Query().Get("ref"), "refs/heads/")
		if ago, ok := h.appeared[branch]; ok {
			out = append(out, map[string]any{"ref": "refs/heads/" + branch, "timestamp": clock.AddDate(0, 0, -ago)})
		}
		answer(out)
	case at == "/issues":
		answer(h.issues)
	case strings.HasPrefix(at, "/commits/") && path.Base(at) == "statuses":
		out := []map[string]string{{"context": "renovate/stability-days", "state": "failure"}, {"context": statusName, "state": "success"}}
		for range h.failures[strings.Split(at, "/")[2]] {
			out = append(out, map[string]string{"context": statusName, "state": "failure"})
		}
		answer(out)
	default:
		http.NotFound(w, r)
	}
}

// catalogTool builds the catalog's own command, once for all tests.
var catalogTool = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "racksail-updates-test-")
	if err != nil {
		return "", err
	}
	tool := filepath.Join(dir, "tool")
	out, err := exec.Command("go", "build", "-o", tool, "../tool").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, out)
	}
	return tool, nil
})

func TestMain(m *testing.M) {
	code := m.Run()
	if tool, err := catalogTool(); err == nil {
		os.RemoveAll(filepath.Dir(tool))
	}
	os.Exit(code)
}

// find runs the finder in a fresh checkout.
func (h *hub) find(change func(f *finder)) ([]*update, *finder, error) {
	h.t.Helper()
	tool, err := catalogTool()
	if err != nil {
		h.t.Fatal(err)
	}
	f := &finder{repo: h.clone(), hub: h.github, tool: tool, out: filepath.Join(h.t.TempDir(), "updates"), clock: clock, log: io.Discard}
	if change != nil {
		change(f)
	}
	var out bytes.Buffer
	if err := findTo(h.t.Context(), f, &out); err != nil {
		return nil, f, err
	}
	data, err := os.ReadFile(filepath.Join(f.out, updatesFile))
	if err != nil {
		h.t.Fatal(err)
	}
	var updates []*update
	if err := json.Unmarshal(data, &updates); err != nil {
		h.t.Fatal(err)
	}
	return updates, f, nil
}

// lines tells what became of updates, a line for each.
func lines(updates []*update) []string {
	var out []string
	for _, u := range updates {
		out = append(out, strings.TrimSuffix(fmt.Sprintf("%s %s to %s %s: %s", u.Item, u.From, u.To, u.State, u.Note), ": "))
	}
	return out
}

func equal(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestFindingUpdates(t *testing.T) {
	h := newHub(t)
	h.commit("main", 30, map[string]string{"go.mod": "module example\n"})
	for _, a := range []struct {
		id  string
		ago int
	}{
		{"clock", 10}, {"lamp", 20}, {"shelf", 10}, {"door", 10}, {"desk", 10}, {"radio", 10}, {"kettle", 10}, {"gone", 10}, {"stove", 10}, {"fan", 10}, {"cloudflared", 10},
		{"table", 30}, {"vase", 30},
	} {
		files := app(a.id, "1.3.0", "a")
		if a.id == "door" {
			files["catalog/apps/door/recipe.yaml"] = withRevision(recipe("door", "1.3.0", "a"), 2)
		}
		h.commit("main", a.ago, files)
	}
	with := func(id, version, digest string) map[string]string {
		return map[string]string{"catalog/apps/" + id + "/recipe.yaml": recipe(id, version, digest)}
	}
	h.branch("renovate/go-modules", 6, map[string]string{"go.mod": "module example\n\ngo 1.26\n"})
	// Its version is out for days.
	h.branch("renovate/shelf-in-the-catalog", 6, with("shelf", "1.4.0", "b"))
	// This one isn't, however long the lamp went without one, and the pull
	// request of that name is someone else's.
	h.branch("renovate/lamp-in-the-catalog", 1, with("lamp", "1.4.0", "b"))
	h.appeared["renovate/lamp-in-the-catalog"] = 3
	// Nor is this, but the clock has waited for one long enough, as there
	// is a newer one every few days.
	h.branch("renovate/clock-in-the-catalog", 1, with("clock", "1.4.0", "b"))
	h.appeared["renovate/clock-in-the-catalog"] = 14
	// New major versions wait longer, but not forever either.
	h.branch("renovate/major-table-in-the-catalog", 6, with("table", "2.0.0", "b"))
	h.appeared["renovate/major-table-in-the-catalog"] = 20
	h.branch("renovate/major-vase-in-the-catalog", 1, with("vase", "2.0.0", "b"))
	h.appeared["renovate/major-vase-in-the-catalog"] = 28
	// Two for one item: the one someone asked for is first.
	h.branch("renovate/stove-in-the-catalog", 8, with("stove", "1.4.0", "b"))
	h.branch("renovate/major-stove-in-the-catalog", 0, with("stove", "2.0.0", "b"))
	h.pulls["renovate/major-stove-in-the-catalog"] = 12
	// New images at the version the door had, and at its revision.
	h.branch("renovate/door-rebuilt-in-the-catalog", 6, map[string]string{"catalog/apps/door/recipe.yaml": withRevision(recipe("door", "1.3.0", "b"), 2)})
	h.branch("renovate/desk-in-the-catalog", 6, with("desk", "1.4.0", "b"))
	h.branch("renovate/radio-in-the-catalog", 6, map[string]string{"catalog/apps/radio/recipe.yaml": recipe("radio", "1.4.0", "b"), "catalog/apps/radio/icon.svg": "<svg/>"})
	h.failures[h.branch("renovate/kettle-in-the-catalog", 6, with("kettle", "1.4.0", "b"))] = 3
	h.branch("renovate/gone-in-the-catalog", 6, with("gone", "1.4.0", "b"))
	h.branch("renovate/fan-in-the-catalog", 6, with("fan", "1.4.0", "b"))
	h.branch("renovate/cloudflared-in-the-catalog", 6, with("cloudflared", "1.4.0", "b"))
	// Main went on: the desk changed at the same place, the fan already has
	// its update, and the last item is gone. The shelf changed elsewhere.
	h.commit("main", 3, map[string]string{
		"catalog/apps/desk/recipe.yaml":   recipe("desk", "1.3.5", "c"),
		"catalog/apps/fan/recipe.yaml":    recipe("fan", "1.4.0", "b"),
		"catalog/apps/shelf/recipe.yaml":  strings.Replace(recipe("shelf", "1.3.0", "a"), "timeoutSeconds: 900", "timeoutSeconds: 1200", 1),
		"catalog/apps/gone/recipe.yaml":   "",
		"catalog/apps/gone/icon.svg":      "",
		"catalog/maintenance.yaml":        "{}\n",
		"docs/something-the-apps-lack.md": "Words.\n",
	})

	output := filepath.Join(t.TempDir(), "output")
	t.Setenv("GITHUB_OUTPUT", output)
	updates, f, err := h.find(nil)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "updates", lines(updates), []string{
		"apps/clock 1.3.0 to 1.4.0 ready",
		"apps/cloudflared 1.3.0 to 1.4.0 waits: waits until 28 March, 12:00 UTC",
		"apps/desk 1.3.5 to 1.3.5 waits: main's recipe changed at the same place, so Renovate makes the branch again",
		"apps/door 1.3.0 to 1.3.0 ready",
		"apps/kettle 1.3.0 to 1.4.0 waits: failed 3 times, so it waits for a person or the next version",
		"apps/lamp 1.3.0 to 1.4.0 waits: waits until 24 March, 12:00 UTC",
		"apps/radio 1.3.0 to 1.4.0 waits: its branch changes more than the recipe, so it takes a person",
		"apps/shelf 1.3.0 to 1.4.0 ready",
		"apps/stove 1.3.0 to 2.0.0 ready",
		"apps/stove 1.3.0 to 1.4.0 waits: comes after the item's other update",
		"apps/table 1.3.0 to 2.0.0 waits: waits until 28 March, 12:00 UTC",
		"apps/vase 1.3.0 to 2.0.0 ready",
	})
	if got, _ := os.ReadFile(output); string(got) != `trials=[{"item":"apps/clock","name":"clock"},{"item":"apps/door","name":"door"},{"item":"apps/shelf","name":"shelf"},{"item":"apps/stove","name":"stove"},{"item":"apps/vase","name":"vase"}]`+"\n" {
		t.Errorf("the workflow tries %s", got)
	}
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(f.out, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	// An update goes on what main has now, and an item is whole.
	if got, want := read("new/apps/shelf/recipe.yaml"), strings.Replace(recipe("shelf", "1.4.0", "b"), "timeoutSeconds: 900", "timeoutSeconds: 1200", 1); got != want {
		t.Errorf("the shelf's recipe becomes\n%s", got)
	}
	if got := read("old/apps/shelf/recipe.yaml"); got != h.on("main", "catalog/apps/shelf/recipe.yaml") {
		t.Errorf("the shelf's recipe was\n%s", got)
	}
	if read("new/apps/shelf/icon.svg") != read("old/apps/shelf/icon.svg") {
		t.Error("the shelf's icon changed")
	}
	if got := read("new/apps/door/recipe.yaml"); got != withRevision(recipe("door", "1.3.0", "b"), 3) {
		t.Errorf("the door's recipe becomes\n%s", got)
	}
	if updates[8].Pull != 12 || updates[5].Pull != 0 || updates[4].Failed != 3 {
		t.Errorf("updates = %+v %+v %+v", updates[8], updates[5], updates[4])
	}
	if len(h.said) > 0 {
		t.Errorf("looking for updates changed GitHub: %q", h.said)
	}

	// Asked for by hand, one is taken alone, waiting or not.
	for _, name := range []string{"kettle", "apps/kettle"} {
		updates, _, err = h.find(func(f *finder) { f.only, f.now = []string{name}, true })
		if err != nil || len(updates) != 12 || updates[4].State != ready || updates[7].State != waits || updates[7].Note != "this run is for "+name+" alone" {
			t.Errorf("updates = %q, %v", lines(updates), err)
		}
	}
	updates, _, err = h.find(func(f *finder) { f.only, f.now = []string{"lamp", "apps/kettle"}, true })
	if err != nil || updates[4].State != ready || updates[5].State != ready || updates[7].Note != "this run is for lamp, apps/kettle alone" {
		t.Errorf("updates = %q, %v", lines(updates), err)
	}
	if updates, _, err = h.find(func(f *finder) { f.only = []string{"lamp"} }); err != nil || updates[5].Note != "waits until 24 March, 12:00 UTC" {
		t.Errorf("updates = %q, %v", lines(updates), err)
	}
	if _, _, err = h.find(func(f *finder) { f.only = []string{"lamp", "apps/none"} }); err == nil || err.Error() != "no branch of Renovate's updates apps/none" {
		t.Errorf("an item without an update: %v", err)
	}
	updates, _, err = h.find(func(f *finder) { f.now = true })
	if err != nil || updates[1].State != untriable || updates[1].Note != "goes without a trial: its tunnel needs the token of a real one" || updates[5].State != ready {
		t.Errorf("updates = %q, %v", lines(updates), err)
	}
}

// What can't be made into a recipe the catalog takes fails before its trial,
// and the others go on.
func TestFindingAnUpdateThatBreaksTheRules(t *testing.T) {
	h := newHub(t)
	for _, id := range []string{"lamp", "shelf"} {
		h.commit("main", 10, app(id, "1.3.0", "a"))
	}
	h.branch("renovate/lamp-in-the-catalog", 6, map[string]string{"catalog/apps/lamp/recipe.yaml": strings.Replace(recipe("lamp", "1.4.0", "b"), "licenseClass: open-source", "licenseClass: nonsense", 1)})
	h.branch("renovate/shelf-in-the-catalog", 6, map[string]string{"catalog/apps/shelf/recipe.yaml": recipe("shelf", "1.4.0", "b")})
	updates, _, err := h.find(nil)
	if err != nil || len(updates) != 2 || updates[0].State != failed || !strings.Contains(updates[0].Note, "licenseClass") || updates[1].State != ready {
		t.Errorf("updates = %q, %v", lines(updates), err)
	}
}

// merger makes a merger for updates, whose checks fail when main holds a
// recipe with a digest of only the letter f.
func (h *hub) merger(f *finder, updates []*update) *merger {
	return &merger{
		checkout: checkout{repo: h.clone(), dir: f.out, log: io.Discard, checks: [][]string{{"sh", "-c", `echo run >>../checks
			! grep -rq "sha256:ffff" catalog || { echo "--- FAIL: TestDigests (0.00s)"; echo "    --- FAIL: TestDigests/all (0.00s)"; echo "        digests_test.go:7: one is all f"; exit 1; }`}}},
		hub: h.github, updates: updates,
		page: "https://github.com/example/racksail", run: "https://github.com/example/racksail/actions/runs/7",
	}
}

// checked counts how often the checks ran, and starts counting again.
func (h *hub) checked() int {
	file := filepath.Join(filepath.Dir(h.checkout), "checks")
	data, _ := os.ReadFile(file)
	os.Remove(file)
	return bytes.Count(data, []byte("run"))
}

func TestMergingUpdates(t *testing.T) {
	h := newHub(t)
	commits := map[string]string{}
	for _, id := range []string{"clock", "cloudflared", "desk", "door", "fan", "lamp", "radio", "shelf"} {
		h.commit("main", 10, app(id, "1.3.0", "a"))
	}
	for id, digest := range map[string]string{"clock": "b", "cloudflared": "b", "desk": "b", "fan": "f", "lamp": "b", "radio": "b", "shelf": "b"} {
		commits[id] = h.branch("renovate/"+id+"-in-the-catalog", 20, map[string]string{"catalog/apps/" + id + "/recipe.yaml": recipe(id, "1.4.0", digest)})
	}
	commits["door"] = h.branch("renovate/door-in-the-catalog", 20, map[string]string{"catalog/apps/door/recipe.yaml": recipe("door", "1.3.0", "b")})
	h.pulls["renovate/clock-in-the-catalog"] = 12
	h.failures[commits["lamp"]] = 2
	h.failures[commits["desk"]] = 2
	issue := func(n int, item, author string) map[string]any {
		return map[string]any{"number": n, "title": "About " + item, "body": issueMark + item + " -->\nWords.", "user": map[string]string{"type": author}}
	}
	h.issues = []map[string]any{issue(1, "apps/clock", "Bot"), issue(2, "apps/lamp", "Bot"), issue(3, "apps/gone", "Bot"), issue(4, "apps/gone", "User"), issue(5, "apps/radio", "Bot")}

	updates, f, err := h.find(nil)
	if err != nil {
		t.Fatal(err)
	}
	// The desk changes on main while the others are tried, and Renovate has
	// another version of the door by then.
	h.commit("main", 0, map[string]string{"catalog/apps/desk/recipe.yaml": recipe("desk", "1.3.1", "c")})
	next := h.branch("renovate/door-in-the-catalog", 0, map[string]string{"catalog/apps/door/recipe.yaml": recipe("door", "1.5.0", "b")})

	m := h.merger(f, updates)
	found := map[string]verdict{"apps/lamp": {Item: "apps/lamp", Version: "1.4.0", Step: "installing Lamp 1.4.0", Reason: "the container lamp is exited:\n``` @someone"}}
	for _, id := range []string{"clock", "desk", "door", "fan", "shelf"} {
		found["apps/"+id] = verdict{Item: "apps/" + id, Version: map[bool]string{true: "1.3.0", false: "1.4.0"}[id == "door"], Passed: true}
	}
	if err := m.finish(t.Context(), found); err != nil {
		t.Fatal(err)
	}
	equal(t, "updates", lines(updates), []string{
		"apps/clock 1.3.0 to 1.4.0 merged",
		"apps/cloudflared 1.3.0 to 1.4.0 merged: goes without a trial: its tunnel needs the token of a real one",
		"apps/desk 1.3.0 to 1.4.0 waits: main's recipe changed while it was tried, so it's tried again",
		"apps/door 1.3.0 to 1.3.0 merged",
		"apps/fan 1.3.0 to 1.4.0 failed: running the checks with it: TestDigests/all fails: digests_test.go:7: one is all f",
		"apps/lamp 1.3.0 to 1.4.0 failed: installing Lamp 1.4.0: the container lamp is exited:\n``` @someone",
		"apps/radio 1.3.0 to 1.4.0 waits: its trial ended before it got to the app, which says nothing about it",
		"apps/shelf 1.3.0 to 1.4.0 merged",
	})
	for id, want := range map[string]string{
		"clock": recipe("clock", "1.4.0", "b"), "cloudflared": recipe("cloudflared", "1.4.0", "b"), "desk": recipe("desk", "1.3.1", "c"),
		"door": withRevision(recipe("door", "1.3.0", "b"), 1), "fan": recipe("fan", "1.3.0", "a"), "lamp": recipe("lamp", "1.3.0", "a"), "shelf": recipe("shelf", "1.4.0", "b"),
	} {
		if got := h.on("main", "catalog/apps/"+id+"/recipe.yaml"); got != want {
			t.Errorf("main's %s is\n%s", id, got)
		}
	}
	log := strings.Split(h.run(h.origin, "log", "-4", "--format=%an <%ae>: %s | %b", "main"), "\n")
	who := "github-actions[bot] <41898282+github-actions[bot]@users.noreply.github.com>: "
	tried := " | Tried on a server of its own:\nhttps://github.com/example/racksail/actions/runs/7"
	equal(t, "main's commits", slices.DeleteFunc(log, func(l string) bool { return l == "" }), strings.Split(who+"Update Shelf to 1.4.0"+tried+"\n"+
		who+"Update the images of Door 1.3.0"+tried+"\n"+
		who+"Update Cloudflared to 1.4.0 | Not tried on a server, as its tunnel needs the token of a real one.\n"+
		who+"Update Clock to 1.4.0"+tried, "\n"))
	// All together, main alone, then the halves down to the fan: clock and
	// cloudflared, the other three, the door, the last two, fan and shelf.
	// The four with the fan fail, and so run twice.
	if n := h.checked(); n != 12 {
		t.Errorf("the checks ran %d times", n)
	}

	on := map[string]string{}
	for _, line := range strings.Split(h.run(h.origin, "log", "-4", "--format=%H %s", "main"), "\n") {
		sha, subject, _ := strings.Cut(line, " ")
		on[subject] = sha
	}
	status := func(id, subject string) string {
		return `POST /statuses/` + commits[id] + ` {"context":"catalog/update","description":"On main as ` + on[subject][:10] + `","state":"success","target_url":"https://github.com/example/racksail/commit/` + on[subject] + `"}`
	}
	var said, issues []string
	for _, s := range h.said {
		if strings.HasPrefix(s, "PATCH /issues/2 ") {
			issues = append(issues, s)
			continue
		}
		said = append(said, s)
	}
	// The issues that close come in any order.
	slices.Sort(said[8:])
	equal(t, "GitHub heard", said, []string{
		`POST /actions/workflows/catalog.yml/dispatches {"ref":"main"}`,
		status("clock", "Update Clock to 1.4.0"),
		`POST /issues/12/comments {"body":"This is on main as ` + on["Update Clock to 1.4.0"] + `."}`,
		status("cloudflared", "Update Cloudflared to 1.4.0"),
		status("door", "Update the images of Door 1.3.0"),
		`POST /statuses/` + commits["fan"] + ` {"context":"catalog/update","description":"running the checks with it: TestDigests/all fails: digests_test.go:7: one is all f","state":"failure","target_url":"https://github.com/example/racksail/actions/runs/7"}`,
		"POST /statuses/" + commits["lamp"] + ` {"context":"catalog/update","description":"installing Lamp 1.4.0: the container lamp is exited: ` + "```" + ` @someone","state":"failure","target_url":"https://github.com/example/racksail/actions/runs/7"}`,
		status("shelf", "Update Shelf to 1.4.0"),
		`PATCH /issues/1 {"state":"closed"}`,
		`PATCH /issues/3 {"state":"closed"}`,
		`POST /issues/1/comments {"body":"Clock 1.4.0 is in the catalog."}`,
		`POST /issues/3/comments {"body":"The update is gone, so there is nothing left to do here."}`,
	})
	if len(issues) != 1 || !strings.Contains(issues[0], `"title":"Lamp 1.4.0 doesn't work"`) || !strings.Contains(issues[0], "tried 3 times") ||
		!strings.Contains(issues[0], "\\n````\\ninstalling Lamp 1.4.0: the container lamp is exited: ``` @someone\\n````\\n") || !strings.Contains(issues[0], "`trial-lamp`") || strings.Contains(issues[0], "What is on main failed") {
		t.Errorf("the issue about the lamp: %q", issues)
	}

	// What is on main leaves no branch, unless Renovate pushed another
	// version there.
	var left []string
	for _, line := range strings.Split(h.run(h.origin, "for-each-ref", "--format=%(objectname) %(refname:short)", "refs/heads/renovate/"), "\n") {
		_, name, _ := strings.Cut(line, " ")
		left = append(left, name)
		if name == "renovate/door-in-the-catalog" && !strings.HasPrefix(line, next) {
			t.Errorf("the door's branch is at %s", line)
		}
	}
	equal(t, "branches", left, []string{"renovate/desk-in-the-catalog", "renovate/door-in-the-catalog", "renovate/fan-in-the-catalog", "renovate/lamp-in-the-catalog", "renovate/radio-in-the-catalog"})
}

// Someone may push to main while the checks run. The updates then go on top
// of that, checked again.
func TestMergingWhileMainMoves(t *testing.T) {
	h := newHub(t)
	for _, id := range []string{"lamp", "shelf"} {
		h.commit("main", 10, app(id, "1.3.0", "a"))
		h.branch("renovate/"+id+"-in-the-catalog", 6, map[string]string{"catalog/apps/" + id + "/recipe.yaml": recipe(id, "1.4.0", "b")})
	}
	updates, f, err := h.find(nil)
	if err != nil {
		t.Fatal(err)
	}
	m := h.merger(f, updates)
	// The first run of the checks takes so long that main moves.
	push := fmt.Sprintf(`[ -e ../moved ] || { touch ../moved; cd %q && git commit --quiet --allow-empty -m Meanwhile && git push --quiet origin main; }`, h.work)
	m.checks = append(m.checks, []string{"sh", "-c", "export GIT_AUTHOR_NAME=A GIT_AUTHOR_EMAIL=a@example.com GIT_COMMITTER_NAME=A GIT_COMMITTER_EMAIL=a@example.com; " + push})
	passed := map[string]verdict{"apps/lamp": {Version: "1.4.0", Passed: true}, "apps/shelf": {Version: "1.4.0", Passed: true, Notes: []string{"Shelf 1.3.0 doesn't install"}}}
	if err := m.finish(t.Context(), passed); err != nil {
		t.Fatal(err)
	}
	equal(t, "updates", lines(updates), []string{"apps/lamp 1.3.0 to 1.4.0 merged", "apps/shelf 1.3.0 to 1.4.0 merged: Shelf 1.3.0 doesn't install"})
	equal(t, "main", strings.Split(h.run(h.origin, "log", "-3", "--format=%s", "main"), "\n"), []string{"Update Shelf to 1.4.0", "Update Lamp to 1.4.0", "Meanwhile"})
	if n := h.checked(); n != 2 {
		t.Errorf("the checks ran %d times", n)
	}
}

// A check that fails by chance doesn't hold an update up.
func TestMergingAfterACheckFailedOnce(t *testing.T) {
	h := newHub(t)
	h.commit("main", 10, app("lamp", "1.3.0", "a"))
	h.branch("renovate/lamp-in-the-catalog", 6, map[string]string{"catalog/apps/lamp/recipe.yaml": recipe("lamp", "1.4.0", "b")})
	updates, f, err := h.find(nil)
	if err != nil {
		t.Fatal(err)
	}
	m := h.merger(f, updates)
	m.checks = [][]string{{"sh", "-c", `echo run >>../checks; [ "$(grep -c run ../checks)" -gt 1 ] || { echo "--- FAIL: TestX"; echo "    x_test.go:1: too slow"; exit 1; }`}}
	if err := m.finish(t.Context(), map[string]verdict{"apps/lamp": {Version: "1.4.0", Passed: true}}); err != nil {
		t.Fatal(err)
	}
	equal(t, "updates", lines(updates), []string{"apps/lamp 1.3.0 to 1.4.0 merged"})
	if n := h.checked(); n != 2 {
		t.Errorf("the checks ran %d times", n)
	}
}

// Trouble that isn't an update's own is nobody's failure but the run's.
func TestMergingInTrouble(t *testing.T) {
	h := newHub(t)
	h.commit("main", 10, app("lamp", "1.3.0", "a"))
	commit := h.branch("renovate/lamp-in-the-catalog", 6, map[string]string{"catalog/apps/lamp/recipe.yaml": recipe("lamp", "1.4.0", "b")})
	passed := map[string]verdict{"apps/lamp": {Version: "1.4.0", Passed: true}}
	for _, tc := range []struct {
		name   string
		found  map[string]verdict
		change func(m *merger)
		want   string
	}{
		{"no trial got to its app", nil, nil, "none of the 1 trials got as far as its app"},
		{"a verdict on another version", map[string]verdict{"apps/lamp": {Version: "1.3.9", Passed: true}}, nil, "none of the 1 trials got as far as its app"},
		{"main fails its own checks", passed, func(m *merger) { m.checks = [][]string{{"sh", "-c", "echo no; exit 1"}} }, "the checks fail on main without any update, so none goes there: sh -c echo no; exit 1: exit status 1: no"},
		{"main takes no pushes", passed, func(*merger) {
			if err := os.WriteFile(filepath.Join(h.origin, "hooks", "pre-receive"), []byte("#!/bin/sh\necho not today\nexit 1\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, "not today"},
	} {
		updates, f, err := h.find(nil)
		if err != nil {
			t.Fatal(err)
		}
		m := h.merger(f, updates)
		if tc.change != nil {
			tc.change(m)
		}
		if err := m.finish(t.Context(), tc.found); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.name, err)
		}
		if h.run(h.origin, "rev-parse", "renovate/lamp-in-the-catalog") != commit || len(h.said) > 0 || updates[0].State == merged || updates[0].State == failed {
			t.Errorf("%s: GitHub heard %q of %q", tc.name, h.said, lines(updates))
		}
	}
}

// A run can try what the catalog has now instead. It says what works, and
// changes nothing, whatever updates and issues there are.
func TestTryingTheCatalogAsItIs(t *testing.T) {
	h := newHub(t)
	h.commit("main", 12, map[string]string{
		"catalog/README.md":                "Words.\n",
		"catalog/themes/dusk/recipe.yaml":  "kind: theme\n",
		"catalog/services/ice/recipe.yaml": recipe("ice", "8.1.0", "a"),
	})
	for _, id := range []string{"clock", "cloudflared", "lamp", "shelf"} {
		h.commit("main", 10, app(id, "1.3.0", "a"))
	}
	h.branch("renovate/lamp-in-the-catalog", 20, map[string]string{"catalog/apps/lamp/recipe.yaml": recipe("lamp", "1.4.0", "b")})
	h.issues = []map[string]any{{"number": 1, "title": "About the clock", "body": issueMark + "apps/clock -->\nWords.", "user": map[string]string{"type": "Bot"}}}

	output := filepath.Join(t.TempDir(), "output")
	t.Setenv("GITHUB_OUTPUT", output)
	updates, f, err := h.find(func(f *finder) { f.current = true })
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "items", lines(updates), []string{
		"apps/clock 1.3.0 to 1.3.0 ready",
		"apps/cloudflared 1.3.0 to 1.3.0 waits: can't be tried: its tunnel needs the token of a real one",
		"apps/lamp 1.3.0 to 1.3.0 ready",
		"apps/shelf 1.3.0 to 1.3.0 ready",
		"services/ice 8.1.0 to 8.1.0 ready",
	})
	if got, _ := os.ReadFile(output); string(got) != `trials=[{"item":"apps/clock","name":"clock"},{"item":"apps/lamp","name":"lamp"},{"item":"apps/shelf","name":"shelf"},{"item":"services/ice","name":"ice"}]`+"\n" {
		t.Errorf("the workflow tries %s", got)
	}
	if got, err := os.ReadFile(filepath.Join(f.out, "new", "apps", "lamp", "recipe.yaml")); err != nil || string(got) != recipe("lamp", "1.3.0", "a") {
		t.Errorf("the lamp to try: %v\n%s", err, got)
	}
	// Without an earlier version, its trial upgrades nothing.
	if _, err := os.Stat(filepath.Join(f.out, "old")); !os.IsNotExist(err) {
		t.Errorf("there is an earlier version: %v", err)
	}

	main := h.run(h.origin, "rev-parse", "main")
	m := h.merger(f, updates)
	if err := m.finish(t.Context(), map[string]verdict{
		"apps/clock": {Version: "1.3.0", Passed: true},
		"apps/lamp":  {Version: "1.3.0", Step: "installing Lamp 1.3.0", Reason: "the container lamp is exited"},
	}); err != nil {
		t.Fatal(err)
	}
	equal(t, "the table", strings.Split(summary(updates), "\n"), []string{
		"| Item | Version | |",
		"|---|---|---|",
		"| Clock | 1.3.0 | Works |",
		"| Cloudflared | 1.3.0 | can't be tried: its tunnel needs the token of a real one |",
		"| Lamp | 1.3.0 | Failed: installing Lamp 1.3.0: the container lamp is exited |",
		"| Shelf | 1.3.0 | its trial ended before it got to the app, which says nothing about it |",
		"| Ice | 8.1.0 | its trial ended before it got to the app, which says nothing about it |",
		"",
	})
	if n := h.checked(); n != 0 || len(h.said) > 0 || h.run(h.origin, "rev-parse", "main") != main {
		t.Errorf("the checks ran %d times, GitHub heard %q, and main is at %s, not %s", n, h.said, h.run(h.origin, "rev-parse", "main"), main)
	}

	updates, _, err = h.find(func(f *finder) { f.only, f.current = []string{"services/ice", "lamp"}, true })
	if err != nil || len(updates) != 2 || updates[0].Item != "apps/lamp" || updates[1].Item != "services/ice" {
		t.Errorf("two of them alone: %q, %v", lines(updates), err)
	}
	if _, _, err = h.find(func(f *finder) { f.only, f.current = []string{"lamp", "themes/dusk"}, true }); err == nil || err.Error() != "main has nothing to try called themes/dusk" {
		t.Errorf("an item that isn't tried: %v", err)
	}
}

// The updates that a failure names are the first to look at.
func TestLookingForWhatBreaksTheChecks(t *testing.T) {
	h := newHub(t)
	for _, id := range []string{"clock", "door", "fan", "lamp", "shelf", "stove"} {
		h.commit("main", 10, app(id, "1.3.0", "a"))
		h.branch("renovate/"+id+"-in-the-catalog", 6, map[string]string{"catalog/apps/" + id + "/recipe.yaml": recipe(id, "1.4.0", map[bool]string{true: "f", false: "b"}[id == "fan" || id == "stove"])})
	}
	updates, f, err := h.find(nil)
	if err != nil {
		t.Fatal(err)
	}
	m := h.merger(f, updates)
	m.checks = [][]string{{"sh", "-c", `echo run >>../checks; for id in fan stove; do
		! grep -q "sha256:ffff" catalog/apps/$id/recipe.yaml || { echo "ok lamp"; echo "x_test.go:1: $id has a digest that is all f"; echo "--- FAIL: TestX"; bad=1; }; done; [ -z "$bad" ]`}}
	passed := map[string]verdict{}
	for _, u := range updates {
		passed[u.Item] = verdict{Version: "1.4.0", Passed: true}
	}
	if err := m.finish(t.Context(), passed); err != nil {
		t.Fatal(err)
	}
	equal(t, "updates", lines(updates), []string{
		"apps/clock 1.3.0 to 1.4.0 merged", "apps/door 1.3.0 to 1.4.0 merged",
		"apps/fan 1.3.0 to 1.4.0 failed: running the checks with it: TestX fails: x_test.go:1: fan has a digest that is all f",
		"apps/lamp 1.3.0 to 1.4.0 merged", "apps/shelf 1.3.0 to 1.4.0 merged",
		"apps/stove 1.3.0 to 1.4.0 failed: running the checks with it: TestX fails: x_test.go:1: stove has a digest that is all f",
	})
	// All of them, main alone, the four that aren't named, the two that are,
	// and each of those. What fails, which is all but the second and the
	// third, runs twice.
	if n := h.checked(); n != 10 {
		t.Errorf("the checks ran %d times", n)
	}
}
