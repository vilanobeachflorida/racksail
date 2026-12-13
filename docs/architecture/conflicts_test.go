package architecture

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// conflictsCheck is this file. A commit is held to keeping no conflict
// notes once its tree has it, so the merges made before it, which reached
// main with their notes, never stop make check on a branch whose
// origin/main is older than they are.
const conflictsCheck = "docs/architecture/conflicts_test.go"

// conflictsRule is how conventions.md and the contributing guides name the
// notes this file finds.
const conflictsRule = "# Conflicts:"

// rewordCommand rewords every commit that isn't pushed yet, taking the
// conflict notes out of its message as conflictNotes finds them, and
// leaves what each commit changes, and every other line of its message,
// as it is: a line of a body that only starts with "#" stays.
const rewordCommand = `FILTER_BRANCH_SQUELCH_WARNING=1 git filter-branch -f --msg-filter "awk '/^# Conflicts:$/ {skip = 1; next} skip && /^#/ {next} {skip = 0; print}' | git stripspace" -- refs/remotes/origin/main..HEAD`

// conflictNotes returns the notes git adds to the message of a merge, a
// cherry-pick or a revert that stopped on conflicts: "# Conflicts:" and the
// paths that conflicted, each after a "#" and a tab. git takes them out
// when the message is edited and leaves them in when it isn't, as with
// git commit --no-edit, which is how they end up in history.
func conflictNotes(message string) []string {
	var notes []string
	in := false
	for line := range strings.SplitSeq(message, "\n") {
		switch {
		case line == conflictsRule:
			in = true
			notes = append(notes, line)
		case in && strings.HasPrefix(line, "#"):
			notes = append(notes, line)
		default:
			in = false
		}
	}
	return notes
}

// unpushedMessages is the git command that prints the commits that aren't
// on origin/main yet, merges included: each one's abbreviated hash on a
// line of its own, then its message, ended with a NUL.
var unpushedMessages = []string{"log", "-z", "--format=%h%n%B", "refs/remotes/origin/main..HEAD"}

// noted lists the commits whose messages keep conflict notes, from what
// git prints with unpushedMessages.
func noted(log string) []string {
	var out []string
	for record := range strings.SplitSeq(log, "\x00") {
		hash, message, _ := strings.Cut(strings.TrimLeft(record, "\n"), "\n")
		if hash != "" && len(conflictNotes(message)) > 0 {
			out = append(out, hash)
		}
	}
	return out
}

// heldToTheCheck keeps the commits whose trees have this check, asking git
// with run.
func heldToTheCheck(commits []string, run func(args ...string) (string, error)) []string {
	var out []string
	for _, c := range commits {
		if _, err := run("cat-file", "-e", c+":"+conflictsCheck); err == nil {
			out = append(out, c)
		}
	}
	return out
}

// env is what makes git record who as a commit's author and committer.
func (p person) env() []string {
	return []string{"GIT_AUTHOR_NAME=" + p.name, "GIT_AUTHOR_EMAIL=" + p.email, "GIT_COMMITTER_NAME=" + p.name, "GIT_COMMITTER_EMAIL=" + p.email}
}

// commitFile writes a file of the repository and commits it as who.
func (r *repo) commitFile(who person, name, content, subject string) {
	r.t.Helper()
	file := filepath.Join(r.dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
	r.git(nil, "add", name)
	r.git(who.env(), "commit", "--quiet", "-m", subject)
}

// try runs git and reports whether it succeeded, for what stops on
// conflicts.
func (r *repo) try(env []string, args ...string) bool {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	cmd.Dir = r.dir
	cmd.Env = append(slices.Clone(r.env), env...)
	return cmd.Run() == nil
}

// conflictedMerge merges branch into the current branch, where both changed
// the file named, resolves the conflict and commits the merge without
// opening its message, as git commit --no-edit does, with the cleanup
// given, or git's own when there is none. git's own leaves git's notes in a
// message it doesn't open; strip takes them out.
func (r *repo) conflictedMerge(branch, name, cleanup string) {
	r.t.Helper()
	if r.try(maintainer.env(), "merge", "--quiet", "--no-ff", branch) {
		r.t.Fatalf("merging %s didn't stop on a conflict", branch)
	}
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte("resolved "+branch+"\n"), 0o644); err != nil {
		r.t.Fatal(err)
	}
	r.git(nil, "add", name)
	args := []string{"commit", "--quiet", "--no-edit"}
	if cleanup != "" {
		args = append(args, "--cleanup="+cleanup)
	}
	r.git(maintainer.env(), args...)
}

// diverge makes branch and the current branch change the file named each
// their own way, so merging them conflicts.
func (r *repo) diverge(branch, name string) {
	r.t.Helper()
	current := r.git(nil, "branch", "--show-current")
	r.git(nil, "switch", "--quiet", "-c", branch)
	r.commitFile(maintainer, name, branch+"\n", "Change "+name+" on "+branch)
	r.git(nil, "switch", "--quiet", current)
	r.commitFile(maintainer, name, current+" before "+branch+"\n", "Change "+name+" before "+branch)
}

func TestConflictNotes(t *testing.T) {
	for _, tc := range []struct {
		message string
		want    []string
	}{
		{"Merge branch 'main' into ws/review-1-hosting\n\n# Conflicts:\n#\tui/src/app/identity/identity.test.tsx\n#\tui/src/app/identity/messages/en.json\n",
			[]string{"# Conflicts:", "#\tui/src/app/identity/identity.test.tsx", "#\tui/src/app/identity/messages/en.json"}},
		{"Merge review fixes round 1: core\n\n# Conflicts:\n#\tinternal/cli/build.go\n\nKeep the CLI's own build.\n",
			[]string{"# Conflicts:", "#\tinternal/cli/build.go"}},
		{"Merge branch 'main' into ws/review-1-hosting\n", nil},
		{"Number the steps\n\nThe guide's steps were #1 to #4 in the text.\n", nil},
	} {
		if got := conflictNotes(tc.message); !slices.Equal(got, tc.want) {
			t.Errorf("conflictNotes(%q) = %q, want %q", tc.message, got, tc.want)
		}
	}
}

// Merges that stopped on conflicts, committed without their messages being
// opened, kept git's notes in 25 merge commits of main. This finds them
// while they are still local, in the merges made once this check is in the
// code they merge, and the command it gives rewords them all.
func TestConflictNotesAreFoundBeforeThePush(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git isn't installed")
	}
	r := newRepo(t)
	run := func(args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = r.dir
		cmd.Env = r.env
		out, err := cmd.Output()
		return string(out), err
	}
	r.commitFile(maintainer, "zones.txt", "example.com\n", "Add DNS zone import")
	r.git(nil, "update-ref", "refs/remotes/origin/main", "HEAD")

	// A merge from before the check keeps its notes, which only rewording
	// main can take out.
	r.diverge("before-the-check", "zones.txt")
	r.conflictedMerge("before-the-check", "zones.txt", "")
	before := r.git(nil, "rev-parse", "--short", "HEAD")
	r.commitFile(maintainer, conflictsCheck, "package architecture\n", "Find conflict notes before the push")

	// Merges made since: one that kept git's notes and one whose message
	// was cleaned up as an edited one is.
	r.diverge("kept-the-notes", "zones.txt")
	r.conflictedMerge("kept-the-notes", "zones.txt", "")
	kept := r.git(nil, "rev-parse", "--short", "HEAD")
	r.diverge("cleaned-up", "zones.txt")
	r.conflictedMerge("cleaned-up", "zones.txt", "strip")
	r.commitFile(maintainer, "zones.txt", "example.com\nexample.org\n", "Import example.org\n\nIt was in the old panel's export only.")
	// A body line that starts with "#" is no note: git keeps it in a
	// message given with -m, and rewording keeps it too.
	r.commitFile(maintainer, "zones.txt", "example.com\nexample.org\nexample.net\n", "Import example.net\n\n#3 of the zones the old panel's export left out.")

	log, err := run(unpushedMessages...)
	if err != nil {
		t.Fatal(err)
	}
	all := noted(log)
	if !slices.Contains(all, before) || !slices.Contains(all, kept) || len(all) != 2 {
		t.Fatalf("the commits with conflict notes are %v, want %s and %s", all, before, kept)
	}
	if got := heldToTheCheck(all, run); !slices.Equal(got, []string{kept}) {
		t.Errorf("the commits held to the check are %v, want only %s, made once the check was there", got, kept)
	}

	// Once pushed, they're history, which nobody rewords.
	base := r.git(nil, "rev-parse", "refs/remotes/origin/main")
	r.git(nil, "update-ref", "refs/remotes/origin/main", "HEAD")
	if log, err := run(unpushedMessages...); err != nil || len(noted(log)) != 0 {
		t.Errorf("after the push, the check found %v (%v)", noted(log), err)
	}
	r.git(nil, "update-ref", "refs/remotes/origin/main", base)

	// The command the check gives takes every note out, and keeps what each
	// commit changes, its parents and every message that had no notes.
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash isn't installed, which git filter-branch needs")
	}
	revs := func() []string {
		out, err := run("log", "-z", "--format=%T %P%n%B", "refs/remotes/origin/main..HEAD")
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(strings.Split(out, "\x00"), func(s string) bool { return s == "" })
	}
	trees := func() string {
		out, err := run("log", "--format=%T", "refs/remotes/origin/main..HEAD")
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	treesBefore, messagesBefore := trees(), revs()
	reword := exec.Command("bash", "-c", rewordCommand)
	reword.Dir = r.dir
	reword.Env = append(slices.Clone(r.env), maintainer.env()...)
	if out, err := reword.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", rewordCommand, err, out)
	}
	if log, err = run(unpushedMessages...); err != nil || len(noted(log)) != 0 {
		t.Errorf("rewording left conflict notes in %v (%v)", noted(log), err)
	}
	if got := trees(); got != treesBefore {
		t.Errorf("rewording changed what commits change:\n%s\nnot:\n%s", got, treesBefore)
	}
	messagesAfter := revs()
	if len(messagesAfter) != len(messagesBefore) {
		t.Fatalf("rewording left %d commits of %d", len(messagesAfter), len(messagesBefore))
	}
	for i, m := range messagesBefore {
		_, message, _ := strings.Cut(m, "\n")
		_, after, _ := strings.Cut(messagesAfter[i], "\n")
		parents := len(strings.Fields(strings.SplitN(m, "\n", 2)[0])) - 1
		if got := len(strings.Fields(strings.SplitN(messagesAfter[i], "\n", 2)[0])) - 1; got != parents {
			t.Errorf("rewording left a commit with %d parents, not %d", got, parents)
		}
		subject, _, _ := strings.Cut(message, "\n")
		switch {
		case len(conflictNotes(message)) == 0 && after != message:
			t.Errorf("rewording changed a message without notes:\n%q\nto:\n%q", message, after)
		case !strings.HasPrefix(after, subject+"\n"):
			t.Errorf("rewording changed the subject %q: %q", subject, after)
		}
	}
}

// The commits of this repository that aren't pushed yet and were made with
// this check in their code keep no conflict notes, so make check stops a
// merge that kept them before it reaches main, while it can still be
// reworded. A clone with no origin/main to compare with, such as a source
// archive, has nothing to check.
func TestUnpushedCommitsKeepNoConflictNotes(t *testing.T) {
	for _, doc := range []string{"conventions.md", contributingGuide, contributingPage} {
		data, err := os.ReadFile(doc)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), conflictsRule) {
			t.Errorf("%s doesn't say a commit's message keeps no %q notes, the rule this test checks", doc, conflictsRule)
		}
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git isn't installed")
	}
	run := func(args ...string) (string, error) {
		cmd := exec.Command(git, args...)
		cmd.Dir = repoRoot
		out, err := cmd.Output()
		return string(out), err
	}
	if _, err := run("rev-parse", "--verify", "--quiet", "refs/remotes/origin/main"); err != nil {
		t.Skip("there's no origin/main to compare with")
	}
	log, err := run(unpushedMessages...)
	if err != nil {
		t.Fatal(err)
	}
	if held := heldToTheCheck(noted(log), run); len(held) > 0 {
		t.Errorf("these commits aren't pushed yet and their messages keep the notes git adds when a merge stops on conflicts; "+
			"git commit --amend rewords the last commit, and this rewords them all, keeping what each changes:\n%s\n%s",
			rewordCommand, strings.Join(held, "\n"))
	}
}
