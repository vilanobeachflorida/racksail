package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/catalog/updates/vendors"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
)

const recipeFile = "recipe.yaml"

// tries is how often an update is tried before it's left to a person.
const tries = 3

// patience is how long an update waits for its turn.
type patience struct {
	// settled is how long its newest version has to be out, since one that
	// is withdrawn, or fixed in a hurry, mostly is within days.
	settled time.Duration
	// overdue is how long it waits at most since there is an update at all.
	// An item with a new version every other day would otherwise never get
	// any of them, as each starts the wait again.
	overdue time.Duration
}

const day = 24 * time.Hour

var (
	usual = patience{settled: 5 * day, overdue: 14 * day}
	// careful is for what a trial shows less of: a new major version, which
	// may ask something of the people who run the app, and an item that no
	// trial can install.
	careful = patience{settled: 14 * day, overdue: 28 * day}
)

// majors is how Renovate starts the names of the branches that bring a new
// major version. An item's other updates come on another branch.
const majors = "renovate/major-"

// untried are the items no trial can install, and why. Their updates wait
// longer, and go as long as the repository's tests pass with them.
var untried = map[string]string{
	"apps/cloudflared":         "its tunnel needs the token of a real one",
	"apps/magento-open-source": "it needs a search engine that the server doesn't have",
}

// state is what became of an update.
type state string

const (
	// waits is an update whose turn hasn't come, or that takes a person.
	waits state = "waits"
	// ready is one to try now, and untriable one that goes without.
	ready     state = "ready"
	untriable state = "untriable"
	// failed is one that doesn't work, and merged one that is on main.
	failed state = "failed"
	merged state = "merged"
	// fine is no update: an item that works as main has it. Nor is newest, a
	// line of a vendor's releases without one after the pinned one.
	fine   state = "fine"
	newest state = "newest"
)

// update is a newer version of what an item installs: a branch of
// Renovate's that changes the item's recipe. Or else it is the newer
// release of a line whose releases Racksail's modules pin (releases.go).
// One without a branch is the item or the release as main has it, in a run
// that tries those.
type update struct {
	// Item is the item's folder in the catalog, such as apps/plex, or the
	// line, such as php-8.4.
	Item string `json:"item"`
	Name string `json:"name"`
	// From and To are the versions on main and on the branch. They are the
	// same when only the images behind a version changed. To is empty when
	// nothing tells which releases a line has.
	From string `json:"from"`
	To   string `json:"to"`
	// Branch is Renovate's branch, and Commit what it was at. The release
	// of a line gets its branch when it fails, so it has no commit when the
	// last one didn't.
	Branch string `json:"branch"`
	Commit string `json:"commit"`
	// Main is the Git object of the recipe on main that this would change.
	Main string `json:"main"`
	// Pull is the branch's open pull request, which Renovate opens when
	// someone asks for the update on the dependency dashboard.
	Pull int `json:"pull,omitempty"`
	// Failed is how often this very commit failed before.
	Failed int   `json:"failed,omitempty"`
	State  state `json:"state"`
	// Note is why it waits or failed, or else what to know about it.
	Note string `json:"note,omitempty"`
	// Before is what failed with the version on main in the trial that this
	// one failed.
	Before string `json:"before,omitempty"`
	// Modules are those that pin the line, Release its new release, once
	// its files were checked, and Tried the folder of the item that tries
	// it. An item's update has none of them.
	Modules []string         `json:"modules,omitempty"`
	Release *vendors.Release `json:"release,omitempty"`
	Tried   string           `json:"tried,omitempty"`

	// recipe is what main's recipe becomes with the update.
	recipe string
	// made is when the branch's commit was, which Renovate makes again for
	// every newer version.
	made time.Time
	// commit is the one on main.
	commit string
}

func (u *update) wait(format string, args ...any) {
	u.State, u.Note = waits, fmt.Sprintf(format, args...)
}
func (u *update) fail(format string, args ...any) {
	u.State, u.Note = failed, fmt.Sprintf(format, args...)
}

// asIs reports whether it's an item or a release as main has it, and no
// update.
func (u *update) asIs() bool { return u.Branch == "" }

// fromVendor reports whether it's about the releases of a line.
func (u *update) fromVendor() bool { return len(u.Modules) > 0 }

// item is the folder of the item whose trial the update's is.
func (u *update) item() string { return cmp.Or(u.Tried, u.Item) }

// paths are what the update changes in the repository.
func (u *update) paths() []string {
	if !u.fromVendor() {
		return []string{recipePath(u.Item)}
	}
	// The catalog's items that the modules' tables write change with them.
	out := []string{"catalog/runtimes", "catalog/services"}
	for _, m := range u.Modules {
		out = append(out, "modules/"+m)
	}
	return out
}

// names are what a test calls the update when it fails because of it.
func (u *update) names() []string {
	if !u.fromVendor() {
		return []string{path.Base(u.Item)}
	}
	return []string{u.Item, itemID(u.Item), u.To}
}

// String says what the update does, as its commit's subject does.
func (u *update) String() string {
	switch {
	case u.To == "":
		return "Look for newer releases of " + u.Name
	case u.From == u.To:
		return "Update the images of " + u.Name + " " + u.To
	}
	return "Update " + u.Name + " to " + u.To
}

// done says what there is now that nothing is left to do about the update.
func (u *update) done() string {
	switch {
	case u.State == newest:
		return "Racksail installs " + whole(u.Name, u.From) + ", the newest release there is."
	case u.fromVendor():
		return "Racksail installs " + whole(u.Name, u.To) + " now."
	}
	return u.Name + " " + u.To + " is in the catalog."
}

// whole names a version of something, whose name may have the version's line
// already: PHP 8.4 at 8.4.28 is PHP 8.4.28.
func whole(name, version string) string {
	if i := strings.LastIndex(name, " "); i >= 0 && strings.HasPrefix(version+".", name[i+1:]+".") {
		name = name[:i]
	}
	return name + " " + version
}

// finder looks for the updates whose turn has come.
type finder struct {
	repo repo
	hub  *github
	// tool is the catalog's own command, and out where the updates go: the
	// items as main has them in old, and as they become in new.
	tool, out string
	// only are the items to take, by their folders or their IDs, or none for
	// all of them. With now, updates neither wait nor stop after too many
	// tries. With current, it takes the items as main has them, or the
	// releases that are in the tables, not their updates.
	only         []string
	now, current bool
	clock        time.Time
	log          io.Writer

	// lists is who to ask for the vendors' releases, in a run that looks for
	// those and not for Renovate's branches. They go into the checkout it
	// runs in, where checks has to pass with them and items is the command
	// that writes the catalog's items from the modules' tables.
	lists  lister
	checks [][]string
	items  []string
}

// takes reports whether the run is about an item.
func (f *finder) takes(item string) bool {
	return len(f.only) == 0 || slices.Contains(f.only, item) || slices.Contains(f.only, path.Base(item))
}

// absent returns the items the run is for that aren't among those found.
func (f *finder) absent(found []*update) []string {
	return slices.DeleteFunc(slices.Clone(f.only), func(item string) bool {
		return slices.ContainsFunc(found, func(u *update) bool { return item == u.Item || item == path.Base(u.Item) })
	})
}

// find returns all updates there are, those whose turn has come written out
// for their trials.
func (f *finder) find(ctx context.Context) ([]*update, error) {
	switch {
	case f.lists != nil:
		return f.releases(ctx)
	case f.current:
		return f.all(ctx)
	}
	updates, err := f.scan(ctx)
	if err != nil {
		return nil, err
	}
	taken := map[string]bool{}
	for _, u := range updates {
		switch {
		case u.State != "":
			continue
		case !f.takes(u.Item):
			u.wait("this run is for %s alone", strings.Join(f.only, ", "))
			continue
		case taken[u.Item]:
			u.wait("comes after the item's other update")
			continue
		}
		if err := f.turn(ctx, u); err != nil {
			return nil, err
		}
		if u.State != "" {
			continue
		}
		taken[u.Item] = true
		u.State = ready
		if why := untried[u.Item]; why != "" {
			u.State, u.Note = untriable, "goes without a trial: "+why
		}
		if err := f.write(ctx, u); err != nil {
			if ctx.Err() != nil {
				return nil, err
			}
			u.fail("making its recipe: %v", err)
		}
	}
	if absent := f.absent(updates); len(absent) > 0 {
		return nil, fmt.Errorf("no branch of Renovate's updates %s", strings.Join(absent, ", "))
	}
	return updates, nil
}

// folders are the catalog's, of the items a trial can install. Add-ons are
// built when the catalog is published, and themes change nothing on a
// server.
var folders = []string{"apps", "automations", "dns-templates", "models", "runtimes", "services", "stacks", "tuning-presets"}

// all lists the items main has, each written out as it is for its trial.
func (f *finder) all(ctx context.Context) ([]*update, error) {
	list := []string{"ls-tree", "-r", "--name-only", "origin/main", "--"}
	for _, folder := range folders {
		list = append(list, "catalog/"+folder+"/")
	}
	files, err := f.repo.lines(ctx, list...)
	if err != nil {
		return nil, err
	}
	var out []*update
	for _, file := range files {
		item, ok := strings.CutSuffix(strings.TrimPrefix(file, "catalog/"), "/"+recipeFile)
		if !ok || !f.takes(item) {
			continue
		}
		data, err := f.repo.git(ctx, "show", "origin/main:"+file)
		if err != nil {
			return nil, err
		}
		r, err := recipes.Parse([]byte(data))
		if err != nil {
			return nil, fmt.Errorf("%s on main: %w", file, err)
		}
		u := &update{Item: item, Name: r.Name, From: r.Version, To: r.Version, State: ready}
		if why := untried[item]; why != "" {
			u.wait("can't be tried: %s", why)
		} else if err := f.repo.export(ctx, "origin/main", "catalog/"+item, filepath.Join(f.out, "new", filepath.FromSlash(item))); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	if absent := f.absent(out); len(absent) > 0 {
		return nil, fmt.Errorf("main has nothing to try called %s", strings.Join(absent, ", "))
	}
	return out, nil
}

// scan lists Renovate's branches that change an item and aren't on main
// yet, the one to take first before an item's others.
func (f *finder) scan(ctx context.Context) ([]*update, error) {
	branches, err := f.repo.lines(ctx, "for-each-ref", "--format=%(refname:lstrip=3) %(objectname) %(committerdate:unix)", "refs/remotes/origin/renovate/")
	if err != nil {
		return nil, err
	}
	pulls, err := f.hub.pulls(ctx)
	if err != nil {
		return nil, err
	}
	out := []*update{}
	for _, line := range branches {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return nil, fmt.Errorf("git says %q of a branch", line)
		}
		u := &update{Branch: fields[0], Commit: fields[1], Pull: pulls[fields[0]], made: unix(fields[2])}
		files, err := f.repo.lines(ctx, "diff", "--name-only", "origin/main..."+u.Commit)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(files, func(name string) bool { return strings.HasPrefix(name, "catalog/") && path.Base(name) == recipeFile })
		if i < 0 {
			// It's an update of Racksail's own dependencies.
			continue
		}
		u.Item = strings.TrimSuffix(strings.TrimPrefix(files[i], "catalog/"), "/"+recipeFile)
		if changes, err := f.read(ctx, u); err != nil {
			return nil, err
		} else if !changes {
			continue
		}
		if len(files) > 1 {
			u.wait("its branch changes more than the recipe, so it takes a person")
		}
		out = append(out, u)
	}
	slices.SortStableFunc(out, func(a, b *update) int {
		return cmp.Or(strings.Compare(a.Item, b.Item), first(a.Pull != 0, b.Pull != 0), first(a.From != a.To, b.From != b.To), a.made.Compare(b.made))
	})
	return out, nil
}

// first orders what is true before what isn't.
func first(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	}
	return 1
}

// read works out what the recipe on main becomes with the update, and
// reports whether that changes it.
func (f *finder) read(ctx context.Context, u *update) (bool, error) {
	file := recipePath(u.Item)
	on, err := f.repo.lines(ctx, "ls-tree", "--format=%(objectname)", "origin/main", "--", file)
	if err != nil {
		return false, err
	}
	if len(on) == 0 {
		// The item was removed, and Renovate removes its branch.
		return false, nil
	}
	u.Main = on[0]
	old, err := f.repo.git(ctx, "show", "origin/main:"+file)
	if err != nil {
		return false, err
	}
	prev, err := recipes.Parse([]byte(old))
	if err != nil {
		return false, fmt.Errorf("%s on main: %w", file, err)
	}
	u.Name, u.From, u.To = prev.Name, prev.Version, prev.Version
	tree, err := f.repo.git(ctx, "merge-tree", "--write-tree", "--no-messages", "origin/main", u.Commit)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		u.wait("main's recipe changed at the same place, so Renovate makes the branch again")
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if u.recipe, err = f.repo.git(ctx, "show", strings.TrimSpace(tree)+":"+file); err != nil {
		return false, err
	}
	if version := versionValue.FindStringSubmatch(u.recipe); version != nil {
		u.To = version[1]
	}
	return u.recipe != old, nil
}

// turn decides whether it's the update's turn. If not, it says until when
// it waits.
func (f *finder) turn(ctx context.Context, u *update) error {
	var err error
	if u.Failed, err = f.hub.failures(ctx, u.Commit); err != nil {
		return err
	}
	switch {
	case f.now:
	case u.Failed >= tries:
		u.wait("failed %d times, so it waits for a person or the next version", u.Failed)
	case u.Pull != 0:
		// Someone asked for it on the dashboard.
	default:
		wait := usual
		if strings.HasPrefix(u.Branch, majors) || untried[u.Item] != "" {
			wait = careful
		}
		due := u.made.Add(wait.settled)
		if !f.clock.Before(due) {
			return nil
		}
		since, err := f.hub.appeared(ctx, u.Branch)
		if err != nil {
			return err
		}
		if at := since.Add(wait.overdue); !since.IsZero() && at.Before(due) {
			due = at
		}
		if f.clock.Before(due) {
			u.wait("waits until %s", due.UTC().Format("2 January, 15:04 UTC"))
		}
	}
	return nil
}

// write writes the item out, as it is on main and as it becomes. Renovate
// only changes versions and digests, so the checksums of what the recipe
// downloads are brought in line, as is its revision.
func (f *finder) write(ctx context.Context, u *update) (err error) {
	dir := filepath.Join(f.out, "new", filepath.FromSlash(u.Item))
	defer func() {
		// The others are checked beside it.
		if err != nil {
			os.RemoveAll(dir)
		}
	}()
	if err := f.repo.export(ctx, "origin/main", "catalog/"+u.Item, filepath.Join(f.out, "old", filepath.FromSlash(u.Item))); err != nil {
		return err
	}
	if err := f.repo.export(ctx, "origin/main", "catalog/"+u.Item, dir); err != nil {
		return err
	}
	file := filepath.Join(dir, recipeFile)
	old, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	prev, err := recipes.Parse(old)
	if err != nil {
		return err
	}
	if err := os.WriteFile(file, []byte(u.recipe), 0o644); err != nil {
		return err
	}
	if err := f.catalogTool(ctx, "pin", "-write", file); err != nil {
		return err
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	next, err := recipes.Parse(data)
	if err != nil {
		return err
	}
	u.To = next.Version
	revision := 0
	if next.Version == prev.Version {
		revision = prev.Revision + 1
	}
	if err := os.WriteFile(file, []byte(withRevision(string(data), revision)), 0o644); err != nil {
		return err
	}
	return f.validate(ctx)
}

// validate checks the items that are written out with the catalog's rules.
func (f *finder) validate(ctx context.Context) error {
	return f.catalogTool(ctx, "validate", "-dir", filepath.Join(f.out, "new"))
}

// catalogTool runs the catalog's own command.
func (f *finder) catalogTool(ctx context.Context, args ...string) error {
	out, err := exec.CommandContext(ctx, f.tool, args...).CombinedOutput()
	fmt.Fprintf(f.log, "%s", out)
	if err != nil {
		return fmt.Errorf("catalog/tool %s: %w: %s", args[0], err, shorten(string(out), 500))
	}
	return nil
}

var (
	versionValue = regexp.MustCompile(`(?m)^version: *"?([^"\s]+)`)
	versionLine  = regexp.MustCompile(`(?m)^version:.*\n`)
	revisionLine = regexp.MustCompile(`(?m)^revision:.*\n`)
)

// withRevision gives a recipe a revision, on the line after its version's,
// or none when it is 0. Panels that installed the item at this version only
// offer what changed since at a higher one; a new version starts without.
func withRevision(recipe string, revision int) string {
	recipe = revisionLine.ReplaceAllString(recipe, "")
	if revision == 0 {
		return recipe
	}
	return versionLine.ReplaceAllStringFunc(recipe, func(line string) string { return fmt.Sprintf("%srevision: %d\n", line, revision) })
}

// unix reads the seconds git gives as a time.
func unix(seconds string) time.Time {
	n, _ := strconv.ParseInt(seconds, 10, 64)
	return time.Unix(n, 0)
}
