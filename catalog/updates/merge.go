package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/catalog/updates/vendors"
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

// firstChecks keep a vendor's release that can't work from holding up the
// trials of the others, which all run on one build of Racksail.
var firstChecks = [][]string{
	checks[0],
	{"go", "test", "./catalog/updates/vendors", "./modules/ai", "./modules/backups", "./modules/builder", "./modules/cluster", "./modules/databases",
		"./modules/home", "./modules/performance", "./modules/shares", "./modules/web"},
}

// merger puts updates that work on main, and says what became of the rest.
type merger struct {
	checkout
	hub     *github
	updates []*update
	// page is the repository on GitHub, and run the page of this run.
	page, run string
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

// finish takes in what the trials found, puts what works on main, has it
// published, and tells of what doesn't work.
func (m *merger) finish(ctx context.Context, found map[string]verdict) error {
	var works []*update
	tried, heard := 0, 0
	for _, u := range m.updates {
		switch u.State {
		case untriable:
			works = append(works, u)
		case ready:
			tried++
			v, ok := found[u.item()]
			// The item that tries a vendor's release has a version of its own.
			if !ok || !u.fromVendor() && v.Version != u.To {
				u.wait("its trial ended before it got to the app, which says nothing about it")
				continue
			}
			heard++
			if !v.Passed {
				u.fail("%s: %s", v.Step, v.Reason)
				u.Before = strings.Join(v.Notes, "; ")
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
		for _, workflow := range m.kind().after {
			errs = append(errs, m.hub.start(ctx, workflow))
		}
	}
	errs = append(errs, m.tell(ctx))
	return errors.Join(errs...)
}

// merge puts each update on main with a commit of its own, unless the checks
// fail with it. Main may move while they run, and they then run again.
func (m *merger) merge(ctx context.Context, works []*update) error {
	for try := 1; len(works) > 0; try++ {
		if err := m.goToMain(ctx); err != nil {
			return err
		}
		var current []*update
		for _, u := range works {
			same, err := m.same(ctx, u)
			if err != nil {
				return err
			}
			if same {
				current = append(current, u)
			}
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
			body := "Tried on a server of its own:\n" + m.run
			if why := untried[u.Item]; why != "" {
				body = "Not tried on a server, as " + why + "."
			}
			if err := m.put(ctx, u); err != nil {
				return err
			}
			if commits[u], err = m.commit(ctx, u, body); err != nil {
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

// goToMain takes the checkout to main as it is now, without any update.
func (m *merger) goToMain(ctx context.Context) error {
	if err := m.put(ctx); err != nil {
		return err
	}
	if _, err := m.repo.git(ctx, "fetch", "--quiet", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return err
	}
	_, err := m.repo.git(ctx, "switch", "--quiet", "--detach", "origin/main")
	return err
}

// same reports whether main still has what the update was made for. If not,
// the update waits.
func (m *merger) same(ctx context.Context, u *update) (bool, error) {
	if u.Release != nil {
		lines, err := vendors.Lines(m.repo.dir)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(lines, func(l vendors.Line) bool { return l.ID == u.Item && l.Pinned == u.From }) {
			return true, nil
		}
		u.wait("main's release changed while it was tried, so it's looked at again")
		return false, nil
	}
	on, err := m.repo.lines(ctx, "ls-tree", "--format=%(objectname)", "HEAD", "--", recipePath(u.Item))
	if err != nil || slices.Equal(on, []string{u.Main}) {
		return err == nil, err
	}
	u.wait("main's recipe changed while it was tried, so it's tried again")
	return false, nil
}

// commit commits the update that is in the checkout, with more to say of it
// below its subject, and returns the commit.
func (m *merger) commit(ctx context.Context, u *update, body string, options ...string) (string, error) {
	args := []string{"-c", "user.name=github-actions[bot]", "-c", "user.email=41898282+github-actions[bot]@users.noreply.github.com",
		"commit", "--quiet", "--only", "--message", u.String(), "--message", body}
	if _, err := m.repo.git(ctx, slices.Concat(args, options, []string{"--"}, u.paths())...); err != nil {
		return "", err
	}
	commit, err := m.repo.git(ctx, "rev-parse", "HEAD")
	return strings.TrimSpace(commit), err
}

// kind is what is different about the catalog's updates and the vendors'
// releases once they were tried.
type kind struct {
	// mark starts the comment that names what an issue is about.
	mark string
	// after are the workflows to start once one is on main.
	after []string
}

// issueMark and releaseMark are the marks of the two kinds.
const (
	issueMark   = "<!-- catalog update: "
	releaseMark = "<!-- vendor update: "
)

// kind is that of this run's updates, which are all of one.
func (m *merger) kind() kind {
	if slices.ContainsFunc(m.updates, (*update).fromVendor) {
		// The catalog has the new releases, too, and the builder's are made
		// ahead for servers to download. No other check ran on main's new
		// commits yet.
		return kind{mark: releaseMark, after: []string{"catalog.yml", "builds.yml", "ci.yml"}}
	}
	return kind{mark: issueMark, after: []string{"catalog.yml"}}
}

// statusName is the name of the status on an update's commit.
const statusName = "catalog/update"

// tell says on GitHub what became of the updates: on their branches, in the
// pull request of one that has one, and in an issue about one that keeps
// failing, which it closes once there is nothing left of it.
func (m *merger) tell(ctx context.Context) error {
	issues, err := m.hub.issues(ctx, m.kind().mark)
	if err != nil {
		return err
	}
	var errs []error
	// What an issue is still about, and what brought its item up to date.
	open, done := map[string]bool{}, map[string]*update{}
	for _, u := range m.updates {
		switch u.State {
		case merged, newest:
			done[u.Item] = u
			errs = append(errs, m.close(ctx, u))
		case failed:
			open[u.Item] = true
			u.Failed++
			errs = append(errs, m.blame(ctx, u))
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
			text = u.done()
		} else if open[item] {
			continue
		}
		errs = append(errs, m.hub.comment(ctx, i.Number, text), m.hub.change(ctx, i.Number, map[string]string{"state": "closed"}))
	}
	return errors.Join(errs...)
}

// close says that an update is on main where it was asked for, and removes
// its branch.
func (m *merger) close(ctx context.Context, u *update) error {
	var errs []error
	if !u.fromVendor() {
		errs = append(errs, m.hub.status(ctx, u.Commit, "success", "On main as "+u.commit[:10], m.page+"/commit/"+u.commit))
		if u.Pull != 0 {
			errs = append(errs, m.hub.comment(ctx, u.Pull, "This is on main as "+u.commit+"."))
		}
	}
	if u.Commit != "" {
		// Renovate may have pushed the next version there by now.
		if _, err := m.repo.git(ctx, "push", "--quiet", "--force-with-lease=refs/heads/"+u.Branch+":"+u.Commit, "origin", ":refs/heads/"+u.Branch); err != nil {
			fmt.Fprintf(m.log, "%s stays: %v\n", u.Branch, err)
		}
	}
	return errors.Join(errs...)
}

// blame leaves what is wrong with an update, and how often it failed, where
// the next run looks for it: as a status on Renovate's commit, or else in
// the commit on the branch a vendor's release gets when it fails.
func (m *merger) blame(ctx context.Context, u *update) error {
	if !u.fromVendor() {
		return m.hub.status(ctx, u.Commit, "failure", u.Note, m.run)
	}
	if err := m.goToMain(ctx); err != nil {
		return err
	}
	if u.Release != nil {
		err := m.put(ctx, u)
		var failed *failure
		if errors.As(err, &failed) {
			// That is what's wrong with it, so the branch goes without it.
			err = m.put(ctx)
		}
		if err != nil {
			return err
		}
	}
	body := fmt.Sprintf("It isn't on main, as this failed:\n\n%s\n\n%s: %d\nRun: %s", shorten(u.Note, 1000), failedTimes, u.Failed, m.run)
	commit, err := m.commit(ctx, u, body, "--allow-empty")
	if err != nil {
		return err
	}
	_, err = m.repo.git(ctx, "push", "--quiet", "--force-with-lease=refs/heads/"+u.Branch+":"+u.Commit, "origin", commit+":refs/heads/"+u.Branch)
	return err
}

// report writes the issue about an update that keeps failing.
func (m *merger) report(u *update) (title, body string) {
	// The reason holds whatever the app printed, so it's shown as it is.
	shown := func(reason string) string {
		fence := "```"
		for strings.Contains(reason, fence) {
			fence += "`"
		}
		return fence + "\n" + shorten(reason, 2000) + "\n" + fence
	}
	failed := "the last time it failed at:\n\n" + shown(u.Note)
	if u.Before != "" {
		failed += "\n\nWhat is on main failed in that trial as well, so what is wrong may be in Racksail or in the trial rather than in the new version:\n\n" + shown(u.Before)
	}
	again := fmt.Sprintf("run [Vendor updates](%s/actions/workflows/vendors.yml) with `%s` as the line", m.page, u.Item)
	logs := fmt.Sprintf("[That run](%s) has the logs of the server, in `trial-%s`. The update is on the branch [%s](%s/tree/%s).",
		m.run, path.Base(u.Item), u.Branch, m.page, u.Branch)
	switch {
	case u.To == "":
		title = "Nothing tells whether there is a newer " + u.Name
		body = fmt.Sprintf(`Racksail installs %s, and can't tell whether there is a newer release of that line. It looked %d times, and %s

It looks again every day, and this issue closes once it can tell. The vendor may have changed where it lists its releases, which `+"`catalog/updates/vendors`"+` knows. After a fix, %s.
`, whole(u.Name, u.From), u.Failed, failed, again)

	case u.fromVendor():
		if u.Release == nil {
			logs = fmt.Sprintf("[That run](%s) has more to say.", m.run)
		}
		title = whole(u.Name, u.To) + " doesn't work"
		body = fmt.Sprintf(`Racksail can't go from %s to %s. It was tried %d times, and %s

%s

A release after this one is tried by itself, and this issue closes once one works. To try this one again, as after a fix to Racksail, %s.
`, whole(u.Name, u.From), u.To, u.Failed, failed, logs, again)

	default:
		what := u.To
		if u.From == u.To {
			what += " with newer images"
		}
		title = u.Name + " " + what + " doesn't work"
		body = fmt.Sprintf(`The catalog can't go from %s %s to %s. It was tried %d times, and %s

%s

A version after this one is tried by itself, and this issue closes once one works. To try this one again, as after a fix to the recipe or to Racksail, run [Catalog updates](%s/actions/workflows/updates.yml) with `+"`%s`"+` as the item.
`, u.Name, u.From, what, u.Failed, failed, logs, m.page, u.Item)
	}
	return title, m.kind().mark + u.Item + " -->\n" + body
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
		case u.asIs(), u.State == newest, u.To == "":
			what = u.From
		case u.From == u.To:
			what = u.To + ", newer images"
		}
		became := map[state]string{merged: "In the catalog", failed: "Failed", ready: "To be tried", untriable: "To be merged", fine: "Works", newest: "The newest there is"}[u.State]
		if u.State == merged && u.fromVendor() {
			became = "On main"
		}
		if u.Note != "" {
			became = strings.TrimPrefix(became+": "+u.Note, ": ")
		}
		fmt.Fprintf(&b, "| %s | %s | %s |\n", cell(u.Name), cell(what), cell(became))
	}
	return b.String()
}
