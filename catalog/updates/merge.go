package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// verdict is how an update's trial went, as test/qemu writes it.
type verdict struct {
	Item    string   `json:"item"`
	Version string   `json:"version"`
	Passed  bool     `json:"passed"`
	Step    string   `json:"step"`
	Reason  string   `json:"reason"`
	Notes   []string `json:"notes"`
}

// verdictFile is the file a trial leaves in its logs once it tried the item.
const verdictFile = "app.json"

// checks are what has to pass before an update goes on main: the catalog's
// own rules, and the tests of everything that reads the catalog.
var checks = [][]string{
	{"go", "run", "./catalog/tool", "validate", "-dir", "catalog"},
	{"go", "test", "./catalog/...", "./docs/...", "./internal/edge/publishing", "./internal/recipes/...", "./internal/theme", "./modules/...", "./test/catalog/..."},
}

// merger puts updates that work on main, and says what became of the rest.
type merger struct {
	repo    repo
	hub     *github
	updates []*update
	// dir is where the finder put the updates' recipes.
	dir string
	// checks has to pass with an update on main.
	checks [][]string
	// page is the repository on GitHub, and run the page of this run.
	page, run string
	log       io.Writer
}

// trials reads the verdicts in a directory of trials' logs, by the item.
func trials(dir string) (map[string]verdict, error) {
	out := map[string]verdict{}
	err := filepath.WalkDir(dir, func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != verdictFile {
			return err
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		var v verdict
		if err := json.Unmarshal(data, &v); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		out[v.Item] = v
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	return out, err
}

// finish takes in what the trials found, puts what works on main, has the
// catalog published, and tells of what doesn't work.
func (m *merger) finish(ctx context.Context, found map[string]verdict) error {
	var works []*update
	tried, heard := 0, 0
	for _, u := range m.updates {
		switch u.State {
		case untriable:
			works = append(works, u)
		case ready:
			tried++
			v, ok := found[u.Item]
			if !ok || v.Version != u.To {
				u.wait("its trial ended before it got to the app, which says nothing about it")
				continue
			}
			heard++
			if !v.Passed {
				u.fail("%s: %s", v.Step, v.Reason)
				continue
			}
			u.Note = strings.Join(v.Notes, "; ")
			if u.asIs() {
				u.State = fine
				continue
			}
			works = append(works, u)
		}
	}
	// What follows is done as far as it goes: an update on main is to be
	// published even if GitHub doesn't take a comment.
	var errs []error
	if tried > 0 && heard == 0 {
		errs = append(errs, fmt.Errorf("none of the %d trials got as far as its app, so something is wrong with the trials; their logs say what", tried))
	}
	if slices.ContainsFunc(m.updates, (*update).asIs) {
		// There was no update to try, and so nothing to merge or to tell of.
		return errors.Join(errs...)
	}
	if err := m.merge(ctx, works); err != nil {
		errs = append(errs, err)
	}
	if slices.ContainsFunc(m.updates, func(u *update) bool { return u.State == merged }) {
		// What a workflow pushes starts no others.
		errs = append(errs, m.hub.start(ctx, "catalog.yml"))
	}
	errs = append(errs, m.tell(ctx))
	return errors.Join(errs...)
}

// merge puts each update on main with a commit of its own, unless the checks
// fail with it. Main may move while they run, and they then run again.
func (m *merger) merge(ctx context.Context, works []*update) error {
	for try := 1; len(works) > 0; try++ {
		if _, err := m.repo.git(ctx, "fetch", "--quiet", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
			return err
		}
		if _, err := m.repo.git(ctx, "switch", "--quiet", "--detach", "origin/main"); err != nil {
			return err
		}
		var current []*update
		for _, u := range works {
			on, err := m.repo.lines(ctx, "ls-tree", "--format=%(objectname)", "HEAD", "--", recipePath(u.Item))
			if err != nil {
				return err
			}
			if !slices.Equal(on, []string{u.Main}) {
				u.wait("main's recipe changed while it was tried, so it's tried again")
				continue
			}
			current = append(current, u)
		}
		good, err := m.settle(ctx, current)
		if err != nil {
			return err
		}
		if len(good) == 0 {
			return nil
		}
		commits := map[*update]string{}
		for _, u := range good {
			if commits[u], err = m.commit(ctx, u); err != nil {
				return err
			}
		}
		_, err = m.repo.git(ctx, "push", "--quiet", "origin", "HEAD:refs/heads/main")
		if err == nil {
			for _, u := range good {
				u.State, u.commit = merged, commits[u]
				fmt.Fprintf(m.log, "%s: %s is on main as %s\n", u.Item, u.To, u.commit)
			}
			return nil
		}
		before, berr := m.repo.git(ctx, "rev-parse", "origin/main")
		if berr != nil {
			return berr
		}
		now, nerr := m.repo.git(ctx, "ls-remote", "origin", "refs/heads/main")
		if nerr != nil || strings.HasPrefix(now, strings.TrimSpace(before)) || try == 3 {
			return err
		}
		works = good
	}
	return nil
}

// settle puts the updates' recipes in the checkout and returns those the
// checks pass with. When they fail it makes sure that they pass on main by
// itself, then looks for the updates to blame, in smaller and smaller lots.
func (m *merger) settle(ctx context.Context, updates []*update) ([]*update, error) {
	var good []*update
	var add func(updates []*update, known bool) error
	add = func(updates []*update, known bool) error {
		if len(updates) == 0 {
			return nil
		}
		for _, u := range updates {
			data, err := os.ReadFile(filepath.Join(m.dir, "new", filepath.FromSlash(u.Item), recipeFile))
			if err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(m.repo.dir, filepath.FromSlash(recipePath(u.Item))), data, 0o644); err != nil {
				return err
			}
		}
		why := m.check(ctx)
		if why == nil {
			good = append(good, updates...)
			return nil
		}
		if ctx.Err() != nil {
			return why
		}
		for _, u := range updates {
			if _, err := m.repo.git(ctx, "restore", "--", recipePath(u.Item)); err != nil {
				return err
			}
		}
		if !known {
			if err := m.check(ctx); err != nil {
				return fmt.Errorf("the checks fail on main without any update, so none goes there: %w", err)
			}
		}
		if len(updates) == 1 {
			updates[0].fail("checking the catalog with it: %v", why)
			return nil
		}
		rest, suspects := split(updates, why)
		if err := add(rest, true); err != nil {
			return err
		}
		return add(suspects, true)
	}
	err := add(updates, false)
	return good, err
}

// split takes apart updates that the checks fail with: those the failure
// names from the others, or else, when that tells none of them apart, one
// half from the other.
func split(updates []*update, why error) (rest, suspects []*update) {
	var failed *failure
	if errors.As(why, &failed) {
		for _, u := range updates {
			if regexp.MustCompile(`\b` + regexp.QuoteMeta(path.Base(u.Item)) + `\b`).MatchString(failed.lines) {
				suspects = append(suspects, u)
			} else {
				rest = append(rest, u)
			}
		}
	}
	if len(suspects) == 0 || len(rest) == 0 {
		half := len(updates) / 2
		return updates[:half], updates[half:]
	}
	return rest, suspects
}

// failure is a check that failed.
type failure struct {
	text string
	// lines are those of its output that say what is wrong.
	lines string
}

func (f *failure) Error() string { return f.text }

var (
	// failedTest is the line go test prints for a test that failed, and
	// testSays one that the test printed.
	failedTest = regexp.MustCompile(`(?m)^\s*--- FAIL: (\S+)`)
	testSays   = regexp.MustCompile(`(?m)^\s*\S+_test\.go:\d+: .*$`)
)

// check runs the checks in the checkout, and returns a failure when one
// fails.
func (m *merger) check(ctx context.Context) error {
	for _, args := range m.checks {
		fmt.Fprintf(m.log, "+ %s\n", strings.Join(args, " "))
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		cmd.Dir = m.repo.dir
		var out bytes.Buffer
		cmd.Stdout = io.MultiWriter(m.log, &out)
		cmd.Stderr = cmd.Stdout
		err := cmd.Run()
		if err == nil {
			continue
		}
		// The last test named is the innermost of the first that failed, as
		// go test names a test before its subtests.
		test := ""
		for _, f := range failedTest.FindAllStringSubmatch(out.String(), -1) {
			if test != "" && !strings.HasPrefix(f[1], test+"/") {
				break
			}
			test = f[1]
		}
		if test == "" {
			return &failure{fmt.Sprintf("%s: %v: %s", strings.Join(args[:min(3, len(args))], " "), err, shorten(out.String(), 500)), out.String()}
		}
		says := testSays.FindAllString(out.String(), -1)
		text := test + " fails"
		if len(says) > 0 {
			text += ": " + shorten(says[0], 500)
		}
		says = append(says, failedTest.FindAllString(out.String(), -1)...)
		return &failure{text, strings.Join(says, "\n")}
	}
	return nil
}

// commit commits the update's recipe, and returns the commit.
func (m *merger) commit(ctx context.Context, u *update) (string, error) {
	body := "Tried on a server of its own:\n" + m.run
	if why := untried[u.Item]; why != "" {
		body = "Not tried on a server, as " + why + "."
	}
	if _, err := m.repo.git(ctx, "-c", "user.name=github-actions[bot]", "-c", "user.email=41898282+github-actions[bot]@users.noreply.github.com",
		"commit", "--quiet", "--only", "--message", u.String(), "--message", body, "--", recipePath(u.Item)); err != nil {
		return "", err
	}
	commit, err := m.repo.git(ctx, "rev-parse", "HEAD")
	return strings.TrimSpace(commit), err
}

// issueMark starts the comment that names the item an issue is about.
const issueMark = "<!-- catalog update: "

// statusName is the name of the status on an update's commit.
const statusName = "catalog/update"

// tell says on GitHub what became of the updates: on their commits, in the
// pull request of one that has one, and in an issue about one that keeps
// failing, which it closes once there is nothing left of it.
func (m *merger) tell(ctx context.Context) error {
	issues, err := m.hub.issues(ctx)
	if err != nil {
		return err
	}
	var errs []error
	// What an issue is still about, and what brought its item up to date.
	open, done := map[string]bool{}, map[string]*update{}
	for _, u := range m.updates {
		switch u.State {
		case merged:
			done[u.Item] = u
			errs = append(errs, m.hub.status(ctx, u.Commit, "success", "On main as "+u.commit[:10], m.page+"/commit/"+u.commit))
			if u.Pull != 0 {
				errs = append(errs, m.hub.comment(ctx, u.Pull, "This is on main as "+u.commit+"."))
			}
			// Renovate may have pushed the next version there by now.
			if _, err := m.repo.git(ctx, "push", "--quiet", "--force-with-lease=refs/heads/"+u.Branch+":"+u.Commit, "origin", ":refs/heads/"+u.Branch); err != nil {
				fmt.Fprintf(m.log, "%s stays: %v\n", u.Branch, err)
			}
		case failed:
			open[u.Item] = true
			u.Failed++
			errs = append(errs, m.hub.status(ctx, u.Commit, "failure", u.Note, m.run))
			if u.Failed < tries {
				continue
			}
			title, body := m.report(u)
			if i, ok := issues[u.Item]; ok {
				errs = append(errs, m.hub.change(ctx, i.Number, map[string]string{"title": title, "body": body}))
			} else {
				errs = append(errs, m.hub.open(ctx, title, body))
			}
		default:
			open[u.Item] = true
		}
	}
	for item, i := range issues {
		text := "The update is gone, so there is nothing left to do here."
		if u := done[item]; u != nil {
			text = fmt.Sprintf("%s %s is in the catalog.", u.Name, u.To)
		} else if open[item] {
			continue
		}
		errs = append(errs, m.hub.comment(ctx, i.Number, text), m.hub.change(ctx, i.Number, map[string]string{"state": "closed"}))
	}
	return errors.Join(errs...)
}

// report writes the issue about an update that keeps failing.
func (m *merger) report(u *update) (title, body string) {
	what := u.To
	if u.From == u.To {
		what += " with newer images"
	}
	// The reason holds whatever the app printed, so it's shown as it is.
	fence := "```"
	for strings.Contains(u.Note, fence) {
		fence += "`"
	}
	return fmt.Sprintf("%s %s doesn't work", u.Name, what), fmt.Sprintf(`%s%s -->
The catalog can't go from %s %s to %s. It was tried %d times, and the last time it failed at:

%s
%s
%s

[That run](%s) has the logs of the server, in `+"`trial-%s`"+`. The update is on the branch [%s](%s/tree/%s).

A version after this one is tried by itself, and this issue closes once one works. To try this one again, as after a fix to the recipe or to Racksail, run [Catalog updates](%s/actions/workflows/updates.yml) with `+"`%s`"+` as the item.
`, issueMark, u.Item, u.Name, u.From, what, u.Failed, fence, shorten(u.Note, 2000), fence, m.run, path.Base(u.Item), u.Branch, m.page, u.Branch, m.page, u.Item)
}

// summary is what became of each update, or of each item that was tried as
// it is, as a table in Markdown.
func summary(updates []*update) string {
	var b strings.Builder
	b.WriteString("| Item | Version | |\n|---|---|---|\n")
	cell := func(s string) string { return strings.ReplaceAll(shorten(s, 400), "|", `\|`) }
	for _, u := range updates {
		what := u.From + " → " + u.To
		switch {
		case u.asIs():
			what = u.To
		case u.From == u.To:
			what = u.To + ", newer images"
		}
		became := map[state]string{merged: "In the catalog", failed: "Failed", ready: "To be tried", untriable: "To be merged", fine: "Works"}[u.State]
		if u.Note != "" {
			became = strings.TrimPrefix(became+": "+u.Note, ": ")
		}
		fmt.Fprintf(&b, "| %s | %s | %s |\n", cell(u.Name), cell(what), cell(became))
	}
	return b.String()
}
