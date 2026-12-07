package architecture

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// subjectRule is how conventions.md and CONTRIBUTING.md word the rule for
// a commit's subject line, which longSubjects holds commits to.
const subjectRule = "under 72 characters"

// longSubjects lists the commits whose subject line is 72 characters or
// more, from what git log prints with unpushedLog's format. Merge
// commits, which git and GitHub word themselves, aren't in that log, and
// commits GitHub Apps make are left out, as the Sign-off workflow leaves
// them out.
func longSubjects(log string) []string {
	var out []string
	for line := range strings.SplitSeq(strings.TrimSpace(log), "\n") {
		hash, rest, _ := strings.Cut(line, "\x00")
		email, subject, _ := strings.Cut(rest, "\x00")
		if line == "" || strings.HasSuffix(email, "[bot]@users.noreply.github.com") {
			continue
		}
		if n := utf8.RuneCountInString(subject); n >= 72 {
			out = append(out, hash+" "+subject)
		}
	}
	return out
}

// unpushedLog is the git command that lists the commits that aren't on
// origin/main yet: abbreviated hash, author's email and subject.
var unpushedLog = []string{"log", "--no-merges", "--format=%h%x00%ae%x00%s", "refs/remotes/origin/main..HEAD"}

// Only what isn't pushed yet is checked: those commits can still be
// reworded, and nobody rewrites what others already have. Two commits
// whose subjects were too long reached main this way, and this test would
// have stopped them while they were still local.
func TestLongSubjectsAreFoundBeforeThePush(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git isn't installed")
	}
	r := newRepo(t)
	r.commit(maintainer, "Add DNS zone import", nil)
	r.git(nil, "update-ref", "refs/remotes/origin/main", "HEAD")
	if got := longSubjects(r.git(nil, unpushedLog...)); len(got) != 0 {
		t.Fatalf("with nothing to push, the check found %v", got)
	}

	// The two subjects that got through, of 73 and 72 characters, and one
	// of 71, which keeps the rule.
	tooLong := []string{
		"Record the end of a migration job that ends before it is recorded as busy",
		"Describe the setup save without a change set and fix the restore fixture",
	}
	for _, subject := range tooLong {
		r.commit(maintainer, subject, nil)
	}
	r.commit(maintainer, "Describe the zone import's errors in the API reference for its readers.", nil)
	r.commit(renovate, "Update module github.com/example/a-module-with-a-rather-long-name to v1.2.3", nil)
	r.git(nil, "switch", "--quiet", "-c", "a-branch-whose-name-makes-the-merge-commit-subject-long-enough")
	r.commit(ada, "Test the zone import", &ada)
	r.git(nil, "switch", "--quiet", "main")
	r.git([]string{"GIT_AUTHOR_NAME=" + maintainer.name, "GIT_AUTHOR_EMAIL=" + maintainer.email, "GIT_COMMITTER_NAME=" + maintainer.name, "GIT_COMMITTER_EMAIL=" + maintainer.email},
		"merge", "--quiet", "--no-ff", "--no-edit", "a-branch-whose-name-makes-the-merge-commit-subject-long-enough")

	got := longSubjects(r.git(nil, unpushedLog...))
	slices.Reverse(got)
	if len(got) != len(tooLong) || !strings.HasSuffix(got[0], " "+tooLong[0]) || !strings.HasSuffix(got[1], " "+tooLong[1]) {
		t.Errorf("the check found %q, want the commits whose subjects are %q", got, tooLong)
	}

	// Once pushed, it's history.
	r.git(nil, "update-ref", "refs/remotes/origin/main", "HEAD")
	if got := longSubjects(r.git(nil, unpushedLog...)); len(got) != 0 {
		t.Errorf("after the push, the check found %v", got)
	}
}

// The commits of this repository that aren't pushed yet keep the rule, so
// make check stops one that doesn't before it reaches main. A clone with no
// origin/main to compare with, such as a source archive, has nothing to
// check.
func TestUnpushedCommitSubjectsAreShort(t *testing.T) {
	for _, doc := range []string{"conventions.md", contributingGuide} {
		data, err := os.ReadFile(doc)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), subjectRule) {
			t.Errorf("%s doesn't say subject lines are %s, the rule this test checks", doc, subjectRule)
		}
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git isn't installed")
	}
	run := func(args ...string) (string, error) {
		cmd := exec.Command(git, args...)
		cmd.Dir = "../.."
		out, err := cmd.Output()
		return string(out), err
	}
	if _, err := run("rev-parse", "--verify", "--quiet", "refs/remotes/origin/main"); err != nil {
		t.Skip("there's no origin/main to compare with")
	}
	log, err := run(unpushedLog...)
	if err != nil {
		t.Fatal(err)
	}
	if long := longSubjects(log); len(long) > 0 {
		t.Errorf("these commits aren't pushed yet and their subject lines are 72 characters or more; reword them (git rebase -i origin/main) before they're pushed:\n%s",
			strings.Join(long, "\n"))
	}
}
