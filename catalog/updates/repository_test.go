package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A test that reads the catalog may fail with an update, so the checks run
// every package that has one.
func TestChecksRunEveryTestThatReadsTheCatalog(t *testing.T) {
	reads := regexp.MustCompile(`(\.\./)+catalog["/]|"\.\.", "catalog"`)
	root := filepath.Join("..", "..")
	run := checks[len(checks)-1][2:]
	found := 0
	err := filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, file)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			// The add-ons and the SDKs are modules of their own, whose tests
			// read no recipes.
			if slices.Contains([]string{".git", "addons", "build", "bin", "sdk", "ui"}, rel) || d.Name() == "node_modules" || d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(file)
		if err != nil || !reads.Match(data) {
			return err
		}
		found++
		dir := "./" + path.Dir(rel)
		if !slices.ContainsFunc(run, func(p string) bool {
			all, whole := strings.CutSuffix(p, "/...")
			return dir == all || whole && strings.HasPrefix(dir, all+"/")
		}) {
			t.Errorf("%s reads the catalog, but the checks before an update goes on main don't run %s", rel, dir)
		}
		return nil
	})
	if err != nil || found < 10 {
		t.Errorf("found %d tests that read the catalog, %v", found, err)
	}
}

// settings are Renovate's, as far as the workflow counts on them: those for
// everything, or one of the package rules.
type settings struct {
	Files     []string `json:"matchFileNames"`
	Packages  []string `json:"matchPackageNames"`
	Types     []string `json:"matchUpdateTypes"`
	Group     string   `json:"groupName"`
	Schedule  []string `json:"schedule"`
	Automerge *bool    `json:"automerge"`
	Creation  string   `json:"prCreation"`
	Rebase    string   `json:"rebaseWhen"`
	Approval  *bool    `json:"dependencyDashboardApproval"`
	Branches  *int     `json:"branchConcurrentLimit"`
	PRs       *int     `json:"prConcurrentLimit"`
	PRsHourly *int     `json:"prHourlyLimit"`
	// Age is null when nothing waits, and missing when the one for
	// everything goes.
	Age json.RawMessage `json:"minimumReleaseAge"`
}

// Renovate pushes a branch for each item of the catalog and opens no pull
// request until someone asks for one, so nobody hears of an update that
// works. Nothing waits for a person, and Renovate doesn't merge one that
// wasn't tried. Its limits count all branches, so those waiting for their
// trials mustn't keep it from updating Racksail's own dependencies.
func TestRenovateLeavesTheCatalogToTheWorkflow(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "renovate.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		settings
		Rules  []settings `json:"packageRules"`
		Alerts settings   `json:"vulnerabilityAlerts"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	none := func(n *int) bool { return n != nil && *n == 0 }
	if !none(cfg.Branches) || !none(cfg.PRs) {
		t.Error("Renovate stops at a number of branches, which the catalog's reach")
	}
	// A branch made again starts its wait again.
	if cfg.Rebase != "conflicted" {
		t.Errorf("Renovate makes branches again when %s", cfg.Rebase)
	}
	// What these say goes over the rules.
	if cfg.Alerts.Automerge != nil {
		t.Error("Renovate merges security fixes of the catalog without a trial")
	}
	recipes, err := filepath.Glob(filepath.Join("..", "*", "*", recipeFile))
	if err != nil {
		t.Fatal(err)
	}
	var marks strings.Builder
	for _, name := range recipes {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		marks.Write(data)
	}
	all := 0
	for _, r := range cfg.Rules {
		if r.Approval != nil {
			t.Errorf("a rule for what waits for a tick: %+v", r)
		}
		if !slices.ContainsFunc(r.Files, func(f string) bool { return strings.HasPrefix(f, "catalog/") }) {
			continue
		}
		for _, name := range r.Packages {
			if !regexp.MustCompile(`(?m)^\s*# renovate: .*\bdepName=` + regexp.QuoteMeta(name) + `(\s|$)`).MatchString(marks.String()) {
				t.Errorf("a rule is about %s, which no recipe marks", name)
			}
		}
		switch {
		case len(r.Types) == 0 && slices.Equal(r.Files, []string{"catalog/**"}) && r.Creation != "":
			all++
			// The branch is named after the item, whose ID no other has. The
			// workflow does the waiting, as Renovate doesn't know when an
			// image came out.
			if r.Creation != "approval" || !strings.Contains(r.Group, "{{parentDir}}") || !slices.Equal(r.Schedule, []string{"at any time"}) ||
				string(r.Age) != "null" || r.Automerge == nil || *r.Automerge || r.Rebase != "" || !none(r.PRsHourly) {
				t.Errorf("the rule for all of the catalog: %+v", r)
			}
		case r.Creation != "" && r.Creation != "approval":
			t.Errorf("a rule that opens pull requests by itself: %+v", r)
		case r.Automerge != nil:
			t.Errorf("a rule that merges without a trial: %+v", r)
		}
	}
	if all != 1 {
		t.Errorf("found %d rules for all of the catalog", all)
	}
}

// The workflow hands the command what it expects, and the trials leave
// their verdicts where the command looks for them.
func TestWorkflowAndCommandAgree(t *testing.T) {
	read := func(elem ...string) string {
		data, err := os.ReadFile(filepath.Join(append([]string{"..", ".."}, elem...)...))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	harness := read("test", "qemu", "app.go")
	if !strings.Contains(harness, `const verdictFile = "`+verdictFile+`"`) {
		t.Errorf("a trial doesn't write its verdict to %s", verdictFile)
	}
	for _, field := range []string{"item", "version", "passed", "step", "reason", "notes"} {
		if !regexp.MustCompile("`json:\"" + field + `(,omitempty)?"` + "`").MatchString(harness) {
			t.Errorf("a trial's verdict has no %s", field)
		}
	}
	for name, wants := range map[string][]string{
		"updates.yml": {"./catalog/updates find -out build/updates ", "-item \"$ITEM\"", "      item:\n", "./catalog/updates merge -updates build/updates -trials build/trials\n"},
		"vendors.yml": {"./catalog/updates find -vendors -out build/updates ", "-item \"$LINE\"", "      line:\n", "./catalog/updates merge -updates build/updates -trials build/trials\n",
			"./catalog/updates links -tell\n"},
		"trials.yml": {"fromJSON(inputs.trials)", "matrix.item", "build/updates/new/$ITEM", "build/updates/old/$ITEM", "name: trial-${{ matrix.name }}",
			"git apply --stat --apply build/updates/" + pinsFile + "\n"},
	} {
		if name != "trials.yml" {
			wants = append(wants, "trials: ${{ steps.find.outputs.trials }}", "uses: ./.github/workflows/trials.yml", "trials: ${{ needs.find.outputs.trials }}", "pattern: trial-*", "GH_TOKEN")
		}
		workflow := read(".github", "workflows", name)
		for _, want := range wants {
			if !strings.Contains(workflow, want) {
				t.Errorf("%s has no %q", name, want)
			}
		}
	}
	// What works is published by workflows that the command starts.
	for _, updates := range [][]*update{{{Item: "apps/x"}}, {{Item: "php-8.4", Modules: []string{"web"}}}} {
		for _, name := range (&merger{updates: updates}).kind().after {
			if !strings.Contains(read(".github", "workflows", name), "\n  workflow_dispatch:") {
				t.Errorf("%s can't be started", name)
			}
		}
	}
	for id := range untried {
		if _, err := os.Stat(filepath.Join("..", filepath.FromSlash(id), recipeFile)); err != nil {
			t.Errorf("%s goes without a trial, but isn't in the catalog: %v", id, err)
		}
	}
}

// The tests that write the catalog's items from the modules' tables are
// those the command runs for it.
func TestWhatWritesTheItems(t *testing.T) {
	run := regexp.MustCompile(writeItems[len(writeItems)-1])
	test := regexp.MustCompile(`(?m)^func (Test\w+)\(t \*testing\.T\)`)
	for _, module := range []string{"builder", "databases", "web"} {
		files, err := filepath.Glob(filepath.Join("..", "..", "modules", module, "*_test.go"))
		if err != nil {
			t.Fatal(err)
		}
		found := 0
		for _, file := range files {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			src := string(data)
			for _, m := range test.FindAllStringSubmatchIndex(src, -1) {
				name := src[m[2]:m[3]]
				body, _, _ := strings.Cut(src[m[1]:], "\nfunc ")
				writes := strings.Contains(body, "recipestest.Writer") || strings.Contains(body, "releases.txt")
				switch {
				case writes && !run.MatchString(name):
					t.Errorf("%s of modules/%s writes items, and isn't run for it", name, module)
				case !writes && run.MatchString(name) && strings.Contains(body, "*update"):
					t.Errorf("%s of modules/%s is run to write items, and writes something else", name, module)
				case writes:
					found++
				}
			}
		}
		if found == 0 {
			t.Errorf("nothing writes the items of modules/%s", module)
		}
	}
}
