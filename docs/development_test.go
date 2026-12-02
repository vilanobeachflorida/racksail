package docs

import (
	"regexp"
	"slices"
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
// workflow runs is one the page names.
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
	if !ran["check"] {
		t.Fatal("found no make check in the CI workflow")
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
