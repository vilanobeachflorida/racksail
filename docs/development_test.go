package docs

import (
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var (
	// makeRule matches a rule of the Makefile, its targets and what they
	// need, leaving out assignments, special targets such as .PHONY and the
	// files npm installs into, which are named by variables.
	makeRule = regexp.MustCompile(`(?m)^([a-z][a-z0-9-]*(?: [a-z][a-z0-9-]*)*):(?:$|([^=].*)$)`)
	// makeCommand matches make run as a command in a workflow, with its
	// arguments.
	makeCommand = regexp.MustCompile(`(?:^|run:|&&|;|\$\()\s*make((?:\s+[^\s|&;)#]+)*)`)
	// madeTargets matches the targets of make where a page shows it run.
	madeTargets = regexp.MustCompile(`\bmake((?: [a-z][a-z0-9-]*)+)`)
	// npmProject matches the file npm writes when the Makefile has it
	// install a project's packages, naming the project's directory.
	npmProject = regexp.MustCompile(`(?m)^[A-Z_]+_DEPS\s*:=\s*(\S+)/node_modules/\.package-lock\.json\s*$`)
	// nodeNeeded matches where a guide says which Node.js its tools need:
	// a release and, when a later line needs more than its first release,
	// the release that line needs.
	nodeNeeded = regexp.MustCompile(`Node\.js (\d+(?:\.\d+){0,2}) or later with npm(?: \((\d+(?:\.\d+){0,2}) or later on Node\.js (\d+)\))?`)
	// nodeRange matches one of the ranges of releases that a project's
	// engines field joins with ||.
	nodeRange = regexp.MustCompile(`^(\^|>=) *(\d+(?:\.\d+){0,2})$`)
)

// makeTargets reads the Makefile's targets, each with what it needs from
// every rule that names it.
func makeTargets(t *testing.T) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, m := range makeRule.FindAllStringSubmatch(read(t, "../Makefile"), -1) {
		for _, target := range strings.Fields(m[1]) {
			out[target] = append(out[target], strings.Fields(m[2])...)
		}
	}
	if len(out["check"]) == 0 {
		t.Fatal("found no make check in the Makefile")
	}
	return out
}

// makeHelp returns the lines make help prints.
func makeHelp(t *testing.T) []string {
	t.Helper()
	_, recipe, found := strings.Cut(read(t, "../Makefile"), "\nhelp:\n")
	if !found {
		t.Fatal("the Makefile has no help target")
	}
	var lines []string
	for _, line := range strings.Split(recipe, "\n") {
		if !strings.HasPrefix(line, "\t") {
			break
		}
		text, ok := strings.CutPrefix(line, "\t@echo ")
		if !ok {
			t.Fatalf("make help does more than print its lines: %s", line)
		}
		lines = append(lines, strings.Trim(text, `"`))
	}
	return lines
}

// TestMakeHelpListsEveryTarget holds make help to what the README says of
// it, that it lists every target, and to make check: under the line that
// says what make check runs, it lists exactly what check needs.
func TestMakeHelpListsEveryTarget(t *testing.T) {
	targets := makeTargets(t)
	help := makeHelp(t)
	text := strings.Join(help, "\n")
	for target := range targets {
		if !regexp.MustCompile(`(?:^|[^\w-])make ` + regexp.QuoteMeta(target) + `(?:[^\w-]|$)`).MatchString(text) {
			t.Errorf("make help doesn't list make %s, though the README says it lists every target", target)
		}
	}
	var runs []string
	listing := false
	for _, line := range help {
		fields := strings.Fields(line)
		switch {
		case strings.HasPrefix(line, "make check runs"):
			listing = true
		case line == "":
			listing = false
		case listing && len(fields) > 1 && fields[0] == "make":
			runs = append(runs, fields[1])
		}
	}
	want := slices.Clone(targets["check"])
	slices.Sort(want)
	slices.Sort(runs)
	if !slices.Equal(runs, want) {
		t.Errorf("make help says make check runs %v, but it runs %v", runs, want)
	}
}

// checkParts says how the guides name what each target make check runs
// does.
var checkParts = map[string]*regexp.Regexp{
	"fmt-check":          regexp.MustCompile(`gofmt|formatting`),
	"vet":                regexp.MustCompile(`\bvet\b`),
	"staticcheck":        regexp.MustCompile(`staticcheck`),
	"build-check":        regexp.MustCompile(`builds for darwin`),
	"go-test":            regexp.MustCompile(`the Go tests`),
	"ui-check":           regexp.MustCompile(`the UI's`),
	"sdk-check":          regexp.MustCompile(`add-on SDKs`),
	"addons-check":       regexp.MustCompile(`official add-ons`),
	"integrations-check": regexp.MustCompile(`FOSSBilling server manager`),
	"e2e-check":          regexp.MustCompile(`end-to-end suites' own tools`),
}

// TestGuidesSayWhatMakeCheckRuns holds what the README, CONTRIBUTING.md and
// the development page say make check runs to what it runs.
func TestGuidesSayWhatMakeCheckRuns(t *testing.T) {
	parts := makeTargets(t)["check"]
	for _, target := range parts {
		if checkParts[target] == nil {
			t.Errorf("make check runs make %s, and this test doesn't know how the guides name it: add it to checkParts, and to what the guides say make check runs", target)
		}
	}
	var readme string
	for _, line := range strings.Split(read(t, "../README.md"), "\n") {
		if strings.HasPrefix(line, "| `make check` |") {
			readme = line
		}
	}
	development := page("architecture/development")
	for guide, text := range map[string]string{
		"README.md":       readme,
		"CONTRIBUTING.md": section(read(t, "../CONTRIBUTING.md"), "Checking your work"),
		development:       section(read(t, development), "Check your work"),
	} {
		// What CI runs beside make check comes after it.
		text, _, _ = strings.Cut(text, "CI also runs")
		if strings.TrimSpace(text) == "" {
			t.Errorf("%s no longer says what make check runs", guide)
			continue
		}
		for _, target := range parts {
			if says := checkParts[target]; says != nil && !says.MatchString(text) {
				t.Errorf("%s doesn't say that make check runs make %s, as %q would", guide, target, says)
			}
		}
	}
}

// TestDevelopmentPageNamesWhatCIRuns holds the development page to the CI
// workflow, which runs on every push and pull request: every target the
// workflow runs is one the page names and says what it does, the checks
// after make check and the builds in the table of what the packages' jobs
// build, as make budgets once wasn't.
func TestDevelopmentPageNamesWhatCIRuns(t *testing.T) {
	ran := map[string]bool{}
	for _, line := range strings.Split(read(t, "../.github/workflows/ci.yml"), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		for _, m := range makeCommand.FindAllStringSubmatch(line, -1) {
			for _, arg := range strings.Fields(m[1]) {
				if !strings.HasPrefix(arg, "-") && !strings.Contains(arg, "=") {
					ran[arg] = true
				}
			}
		}
	}
	if !ran["check"] || !ran["ci-lint"] {
		t.Fatalf("the CI workflow runs %v, without make check and make ci-lint", slices.Sorted(maps.Keys(ran)))
	}
	body := read(t, page("architecture/development"))
	code := strings.Join(append(fencedCode.FindAllString(body, -1), inlineCode.FindAllString(body, -1)...), "\n")
	named := map[string]bool{}
	for _, m := range madeTargets.FindAllStringSubmatch(code, -1) {
		for _, target := range strings.Fields(m[1]) {
			named[target] = true
		}
	}
	for target := range ran {
		if !named[target] {
			t.Errorf("CI runs make %s on every pull request, and the development page doesn't say what it checks", target)
		}
	}
}

// nodeRelease is a release of Node.js: its major, minor and patch numbers.
type nodeRelease [3]int

func parseNodeRelease(t *testing.T, s string) nodeRelease {
	t.Helper()
	var r nodeRelease
	for i, part := range strings.Split(s, ".") {
		n, err := strconv.Atoi(part)
		if err != nil || i >= len(r) {
			t.Fatalf("%q isn't a release of Node.js", s)
		}
		r[i] = n
	}
	return r
}

func (r nodeRelease) String() string {
	return fmt.Sprintf("%d.%d.%d", r[0], r[1], r[2])
}

// firstOn returns the first release of the Node.js line major that an
// engines field accepts, and false when it accepts none. It reads the two
// kinds of range the projects use, ^ and >=: once either accepts a release
// of a line it accepts every later one, so the first release that several
// projects all accept is the latest of their first ones.
func firstOn(t *testing.T, engines string, major int) (nodeRelease, bool) {
	t.Helper()
	var first nodeRelease
	found := false
	for _, alternative := range strings.Split(engines, "||") {
		m := nodeRange.FindStringSubmatch(strings.TrimSpace(alternative))
		if m == nil {
			t.Fatalf("can't read the Node.js range %q: this test reads only ^ and >=", engines)
		}
		r := parseNodeRelease(t, m[2])
		switch {
		case r[0] == major:
		case m[1] == ">=" && r[0] < major:
			r = nodeRelease{major}
		default:
			continue
		}
		if !found || slices.Compare(r[:], first[:]) < 0 {
			first, found = r, true
		}
	}
	return first, found
}

// TestGuidesSayWhichNodeJSIsNeeded holds what the guides say of Node.js to
// the npm projects the Makefile installs: on each long-term line, from the
// first one the projects' engines name to the one after the last, the
// first release a guide says is enough is the first that every project
// runs on. Long-term lines have even numbers; the projects leave out the
// odd ones, which last six months. It also holds each project's
// package-lock.json to its package.json, from which npm copies the
// project's name, license, engines and dependencies into the lockfile.
func TestGuidesSayWhichNodeJSIsNeeded(t *testing.T) {
	type project struct{ dir, engines string }
	var projects []project
	lowest, highest := 0, 0
	for _, m := range npmProject.FindAllStringSubmatch(read(t, "../Makefile"), -1) {
		dir := m[1]
		var pkg map[string]any
		if err := json.Unmarshal([]byte(read(t, "../"+dir+"/package.json")), &pkg); err != nil {
			t.Fatalf("%s/package.json: %v", dir, err)
		}
		var lock struct {
			Packages map[string]map[string]any `json:"packages"`
		}
		if err := json.Unmarshal([]byte(read(t, "../"+dir+"/package-lock.json")), &lock); err != nil {
			t.Fatalf("%s/package-lock.json: %v", dir, err)
		}
		for _, field := range []string{"name", "version", "license", "engines", "dependencies", "devDependencies", "optionalDependencies", "peerDependencies"} {
			if root := lock.Packages[""][field]; !reflect.DeepEqual(root, pkg[field]) {
				t.Errorf("%s/package-lock.json records the project's %s as %v, but its package.json says %v", dir, field, root, pkg[field])
			}
		}
		engines, _ := pkg["engines"].(map[string]any)
		node, _ := engines["node"].(string)
		if node == "" {
			t.Errorf("%s/package.json doesn't say which Node.js it needs", dir)
			continue
		}
		projects = append(projects, project{dir, node})
		for _, alternative := range strings.Split(node, "||") {
			if m := nodeRange.FindStringSubmatch(strings.TrimSpace(alternative)); m != nil {
				major := parseNodeRelease(t, m[2])[0]
				if lowest == 0 || major < lowest {
					lowest = major
				}
				highest = max(highest, major)
			}
		}
	}
	if len(projects) == 0 {
		t.Fatal("found no npm project in the Makefile")
	}

	// The first release of each line that every project runs on, with the
	// project that needs it, or the project that doesn't run on the line.
	type need struct {
		release nodeRelease
		runs    bool
		by      project
	}
	needs := map[int]need{}
	var lines []int
	for line := lowest + lowest%2; line <= highest-highest%2+2; line += 2 {
		lines = append(lines, line)
		n := need{runs: true}
		for _, p := range projects {
			first, ok := firstOn(t, p.engines, line)
			if !ok {
				n = need{by: p}
				break
			}
			if slices.Compare(first[:], n.release[:]) > 0 {
				n = need{release: first, runs: true, by: p}
			}
		}
		needs[line] = n
	}

	documents := []string{"../README.md", "../CONTRIBUTING.md", "README.md"}
	architecture, err := filepath.Glob("architecture/*.md")
	if err != nil {
		t.Fatal(err)
	}
	documents = append(documents, architecture...)
	for _, p := range pages(t) {
		documents = append(documents, p.file)
	}
	guides := []string{"../README.md", "../CONTRIBUTING.md", page("architecture/development"), page("getting-started/try-without-a-server")}
	for _, doc := range documents {
		said := nodeNeeded.FindAllStringSubmatch(read(t, doc), -1)
		if len(said) == 0 && slices.Contains(guides, doc) {
			t.Errorf("%s no longer says which Node.js its tools need", doc)
		}
		for _, m := range said {
			// The first release of each line that the guide says is enough:
			// none before the release it names, then each line's first.
			first := parseNodeRelease(t, m[1])
			says := map[int]nodeRelease{}
			for _, line := range lines {
				if line == first[0] {
					says[line] = first
				} else if line > first[0] {
					says[line] = nodeRelease{line}
				}
			}
			if m[2] != "" {
				line, _ := strconv.Atoi(m[3])
				says[line] = parseNodeRelease(t, m[2])
				if says[line][0] != line {
					t.Errorf("%s says %q, but %s isn't a release of Node.js %d", doc, m[0], m[2], line)
				}
			}
			for _, line := range lines {
				enough, saysSome := says[line]
				switch n := needs[line]; {
				case saysSome && !n.runs:
					t.Errorf("%s says %q, but %s doesn't run on Node.js %d: its engines are %q", doc, m[0], n.by.dir, line, n.by.engines)
				case !saysSome && n.runs:
					t.Errorf("%s says %q, but every project also runs on Node.js %d, from %s", doc, m[0], line, n.release)
				case n.runs && enough != n.release:
					t.Errorf("%s says %q, but the first release of Node.js %d that every project runs on is %s, which %s needs: its engines are %q", doc, m[0], line, n.release, n.by.dir, n.by.engines)
				}
			}
		}
	}
}
