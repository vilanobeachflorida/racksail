package architecture

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// gitInRepository returns a function that runs git in the repository and
// returns what it prints, or skips the test when git isn't installed. go
// test reuses a package's last result while the files its tests read stay
// the same, and what git answers from, the refs, objects and index, isn't
// among them, so make check runs this package's tests afresh
// (TestMakeCheckRunsTheseTestsAfresh).
func gitInRepository(t *testing.T) func(args ...string) (string, error) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git isn't installed")
	}
	return func(args ...string) (string, error) {
		cmd := exec.Command(git, args...)
		cmd.Dir = repoRoot
		out, err := cmd.Output()
		return string(out), err
	}
}

// packageDir is the path of this package's directory from the repository's
// root, as git gives the paths of the files it tracks.
func packageDir(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.Rel(root, here)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.ToSlash(dir)
}

// ruleOf returns what a Makefile gives a target: the targets it depends
// on, from every rule that names it, and the commands of its recipe, each
// on one line and without the prefixes that tell make how to run it.
func ruleOf(makefile, target string) (prerequisites, recipe []string) {
	lines := strings.Split(makefile, "\n")
	joined := func(i *int) string {
		line := strings.TrimSpace(lines[*i])
		for strings.HasSuffix(line, "\\") && *i+1 < len(lines) {
			*i++
			line = strings.TrimSpace(strings.TrimSuffix(line, "\\")) + " " + strings.TrimSpace(lines[*i])
		}
		return line
	}
	// next returns the line of the recipe's command after line i, past the
	// blank lines and comments make lets in among them, or -1 at its end.
	next := func(i int) int {
		for i++; i < len(lines); i++ {
			switch {
			case strings.HasPrefix(lines[i], "\t"):
				return i
			case strings.TrimSpace(lines[i]) != "" && !strings.HasPrefix(lines[i], "#"):
				return -1
			}
		}
		return -1
	}
	for i := 0; i < len(lines); i++ {
		// A variable assigned with := isn't a rule.
		if rest, ok := strings.CutPrefix(lines[i], target+":"); !ok || strings.HasPrefix(rest, "=") {
			continue
		}
		_, deps, _ := strings.Cut(joined(&i), ":")
		prerequisites = append(prerequisites, strings.Fields(deps)...)
		for j := next(i); j >= 0; j = next(i) {
			i = j
			recipe = append(recipe, strings.TrimLeft(joined(&i), "@-+"))
		}
	}
	return prerequisites, recipe
}

func TestRuleOf(t *testing.T) {
	makefile := strings.Join([]string{
		"check: fmt-check go-test",
		"GO ?= go",
		"check:= not a rule",
		"check: sdk-check \\",
		"\te2e-check",
		"",
		"# Tests.",
		"go-test:",
		"\t$(GO) test ./...",
		"",
		"# The docs' tests, afresh.",
		"\t@$(GO) test -count=1 \\",
		"\t\t./docs/architecture",
		"",
		"go-test-race:",
		"\t$(GO) test -race ./...",
	}, "\n")
	prerequisites, recipe := ruleOf(makefile, "check")
	if want := []string{"fmt-check", "go-test", "sdk-check", "e2e-check"}; !slices.Equal(prerequisites, want) || len(recipe) != 0 {
		t.Errorf("check depends on %q with the recipe %q, want %q and none", prerequisites, recipe, want)
	}
	prerequisites, recipe = ruleOf(makefile, "go-test")
	if want := []string{"$(GO) test ./...", "$(GO) test -count=1 ./docs/architecture"}; len(prerequisites) != 0 || !slices.Equal(recipe, want) {
		t.Errorf("go-test depends on %q with the recipe %q, want nothing and %q", prerequisites, recipe, want)
	}
}

// TestMakeCheckRunsTheseTestsAfresh holds the Makefile to running this
// package's tests afresh whenever make check runs, besides with the rest.
// Some of them ask git which commits aren't pushed yet and which files it
// tracks, and go test reuses a package's last result however git's answers
// have changed since. A commit whose subject was 87 characters long reached
// main six days after TestUnpushedCommitSubjectsAreShort came in: no test
// here read the files it changed, so go test would have passed it on the
// result it kept from before.
func TestMakeCheckRunsTheseTestsAfresh(t *testing.T) {
	pkg := "./" + packageDir(t)
	makefile := readDoc(t, filepath.Join(repoRoot, "Makefile"))
	if check, _ := ruleOf(makefile, "check"); !slices.Contains(check, "go-test") {
		t.Errorf("make check doesn't run go-test, only %v", check)
	}
	_, recipe := ruleOf(makefile, "go-test")
	afresh := slices.ContainsFunc(recipe, func(command string) bool {
		args := strings.Fields(command)
		return len(args) > 2 && (args[0] == "$(GO)" || args[0] == "go") && args[1] == "test" &&
			slices.Contains(args, "-count=1") && slices.Contains(args, pkg) && !slices.ContainsFunc(args, choosesTests)
	})
	if !afresh {
		t.Errorf("make go-test doesn't run every test of %s with -count=1, so it can pass the checks of the commits that aren't pushed yet "+
			"on a result go test kept from before them:\n%s", pkg, strings.Join(recipe, "\n"))
	}
}

// choosesTests reports whether an argument of go test runs only some of
// the tests, which would leave the others to the results go test keeps.
func choosesTests(arg string) bool {
	flag := strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-")
	flag = strings.TrimPrefix(flag, "test.")
	return flag == "run" || flag == "skip" || strings.HasPrefix(flag, "run=") || strings.HasPrefix(flag, "skip=")
}
