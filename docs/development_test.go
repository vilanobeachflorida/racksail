package docs

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// makeCall finds make in a shell command, with its arguments up to the
// end of the command.
var makeCall = regexp.MustCompile(`(?:^|[\s;&|(])make((?:[ \t]+[^\s;&|)]+)*)`)

// ciTargets are the make targets the steps of the CI workflow run.
func ciTargets(t *testing.T) []string {
	t.Helper()
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Run string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(read(t, "../.github/workflows/ci.yml")), &workflow); err != nil {
		t.Fatal(err)
	}
	var targets []string
	for _, job := range workflow.Jobs {
		for _, step := range job.Steps {
			for _, m := range makeCall.FindAllStringSubmatch(step.Run, -1) {
				for _, arg := range strings.Fields(m[1]) {
					// Options and variables, such as -s and FUZZ_TIME=5m.
					if strings.HasPrefix(arg, "-") || strings.Contains(arg, "=") {
						continue
					}
					if !slices.Contains(targets, arg) {
						targets = append(targets, arg)
					}
				}
			}
		}
	}
	slices.Sort(targets)
	return targets
}

// TestDevelopmentPageNamesWhatCIRuns holds the developer page to the CI
// workflow: every make target CI runs is one the page names and says what
// it does, the checks after make check and the builds in the table of
// what the packages' jobs build, as make budgets once wasn't.
func TestDevelopmentPageNamesWhatCIRuns(t *testing.T) {
	md := read(t, page("architecture/development"))
	targets := ciTargets(t)
	if !slices.Contains(targets, "check") || !slices.Contains(targets, "ci-lint") {
		t.Fatalf("the CI workflow runs %v, without make check and make ci-lint", targets)
	}
	for _, target := range targets {
		named := regexp.MustCompile("(?m)`make " + regexp.QuoteMeta(target) + "[` ]|^make " + regexp.QuoteMeta(target) + "( |$)")
		if !named.MatchString(md) {
			t.Errorf("CI runs make %s, which the developer page doesn't name", target)
		}
	}
}
