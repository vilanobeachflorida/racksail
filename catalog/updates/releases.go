package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/catalog/updates/vendors"
)

// The releases that Racksail's modules pin, such as PHP 8.4.26, are in
// tables that are compiled into it. Renovate can't write those: it knows no
// checksums and checks no signatures. Package vendors does, and this takes
// the releases it finds the way of the catalog's updates, through a trial
// onto main.

// releaseBranches starts the names of the branches that releases get which
// don't work. Their commits say how often they failed, in a line of this
// name.
const (
	releaseBranches = "vendors/"
	failedTimes     = "Failed"
)

// pinsFile is where, in the finder's directory, it leaves what the new
// releases change in the repository, for the server that tries them.
const pinsFile = "pins.diff"

// lister knows the vendors' releases, as vendors.Client does.
type lister interface {
	Newer(context.Context, vendors.Line) ([]vendors.Published, error)
	Check(context.Context, vendors.Line, string) (*vendors.Release, error)
}

// releases returns what there is of each line whose releases the modules
// pin. Those whose turn has come are put into the checkout, and an item that
// tries each is written out. With current, they are the ones that are in
// there already.
func (f *finder) releases(ctx context.Context) ([]*update, error) {
	lines, err := vendors.Lines(f.repo.dir)
	if err != nil {
		return nil, err
	}
	var out, found []*update
	paths := map[string]bool{}
	for _, l := range lines {
		if l.Ended {
			continue
		}
		u := &update{Item: l.ID, Name: l.Name, From: l.Pinned, Modules: l.Modules()}
		if !f.current {
			u.Branch = releaseBranches + l.ID
		}
		out = append(out, u)
		for _, p := range u.paths() {
			paths[p] = true
		}
	}
	if absent := f.absent(out); len(absent) > 0 {
		return nil, fmt.Errorf("no module pins releases of %s", strings.Join(absent, ", "))
	}
	// What else is in those files would go with the releases, or be lost.
	for p := range paths {
		changed, err := f.repo.lines(ctx, "status", "--porcelain", "--", p)
		if err != nil {
			return nil, err
		}
		if len(changed) > 0 {
			return nil, fmt.Errorf("%s has changes that aren't committed, and new releases go there", p)
		}
	}
	for _, l := range lines {
		i := slices.IndexFunc(out, func(u *update) bool { return u.Item == l.ID })
		if i < 0 {
			continue
		}
		u := out[i]
		if !f.takes(u.Item) {
			u.wait("this run is for %s alone", strings.Join(f.only, ", "))
			continue
		}
		if f.current {
			err = f.again(ctx, l, u)
		} else {
			fmt.Fprintf(f.log, "looking for newer releases than %s\n", whole(u.Name, u.From))
			err = f.look(ctx, l, u)
		}
		if err != nil {
			return nil, err
		}
		if u.State == "" {
			found = append(found, u)
		}
	}
	if len(found) == 0 {
		return out, nil
	}

	good := found
	if !f.current {
		c := &checkout{repo: f.repo, checks: f.checks, items: f.items, log: f.log}
		if good, err = c.settle(ctx, found); err != nil {
			return nil, err
		}
	}
	for _, u := range good {
		u.State = ready
		if err := f.prepare(ctx, u); err != nil {
			if ctx.Err() != nil {
				return nil, err
			}
			u.fail("making the item that tries it: %v", err)
		}
	}
	pins, err := f.repo.git(ctx, append([]string{"diff", "--binary", "HEAD", "--"}, slices.Sorted(maps.Keys(paths))...)...)
	if err != nil {
		return nil, err
	}
	return out, os.WriteFile(filepath.Join(f.out, pinsFile), []byte(pins), 0o644)
}

// again takes the release a line has, whose files are still to be what the
// vendor signed.
func (f *finder) again(ctx context.Context, l vendors.Line, u *update) error {
	fmt.Fprintf(f.log, "checking the files of %s\n", whole(u.Name, u.From))
	u.To = u.From
	if _, err := f.lists.Check(ctx, l, u.To); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		u.fail("checking its files: %v", err)
	}
	return nil
}

// look asks the vendor for a line's newer releases. When it's the turn of
// one, its files are checked.
func (f *finder) look(ctx context.Context, l vendors.Line, u *update) error {
	last, err := f.repo.lines(ctx, "for-each-ref", "--format=%(objectname)%0a%(contents:subject)%0a%(contents:trailers:key="+failedTimes+",valueonly)", "refs/remotes/origin/"+u.Branch)
	if err != nil {
		return err
	}
	if len(last) > 0 {
		u.Commit = last[0]
	}
	// What failed before may have been another release.
	count := func() {
		if len(last) == 3 && last[1] == u.String() {
			u.Failed, _ = strconv.Atoi(last[2])
		}
	}
	newer, err := f.lists.Newer(ctx, l)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		count()
		u.fail("looking for its releases: %v", err)
		return nil
	}
	if len(newer) == 0 {
		u.To, u.State = u.From, newest
		return nil
	}
	next, due := f.choose(l, newer)
	u.To = next.Version
	count()
	switch {
	case f.now:
	case u.Failed >= tries:
		u.wait("failed %d times, so it waits for a person or the next release", u.Failed)
		return nil
	case f.clock.Before(due):
		u.wait("waits until %s", due.UTC().Format("2 January, 15:04 UTC"))
		return nil
	}
	if u.Release, err = f.lists.Check(ctx, l, u.To); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		u.Release = nil
		u.fail("checking its files: %v", err)
	}
	return nil
}

// choose returns the release to take of the newer ones, which come with the
// newest first, and when its turn is. That is the newest one once it has
// been out for some days. Where there is another every few days, it's
// after two weeks the newest one that has been out for that long. A new
// major version comes after all others, so that one that doesn't work keeps
// none of them away, and waits longer.
func (f *finder) choose(l vendors.Line, newer []vendors.Published) (vendors.Published, time.Time) {
	wait := careful
	if others := slices.DeleteFunc(slices.Clone(newer), func(p vendors.Published) bool { return l.Major(p.Version) }); len(others) > 0 {
		newer, wait = others, usual
	}
	if f.now {
		return newer[0], time.Time{}
	}
	due := newer[0].Date.Add(wait.settled)
	for _, p := range newer {
		if at := p.Date.Add(wait.overdue); at.Before(due) {
			due = at
		}
	}
	for _, p := range newer {
		if !f.clock.Before(due) && !f.clock.Before(p.Date.Add(wait.settled)) {
			return p, due
		}
	}
	return newer[0], due
}

// itemID is a line's ID as an item has it, whose IDs have no dots.
func itemID(line string) string { return strings.ReplaceAll(line, ".", "-") }

// usedBy are the items that use what a line is of, for the lines that have
// no item of their own.
var usedBy = map[string]string{
	// It installs Python for the web module.
	"uv-0.13": "runtimes/python-3-13",
	// They set up the sites of these apps.
	"composer-2": "apps/symfony",
	"wp-cli-2":   "apps/wordpress-site",
}

// itemOf is the catalog's item that tries a release of a line: the line's
// own, or one that uses it. There is none for what the builder makes: the
// items of that name their line alone, and a trial has to ask for this very
// release, or it could pass with the one before.
func (f *finder) itemOf(u *update) string {
	if slices.Contains(u.Modules, "builder") {
		return ""
	}
	for _, item := range []string{usedBy[u.Item], "services/" + itemID(u.Item), "runtimes/" + itemID(u.Item)} {
		if _, err := os.Stat(filepath.Join(f.repo.dir, "catalog", filepath.FromSlash(item), recipeFile)); err == nil {
			return item
		}
	}
	return ""
}

// prepare writes out the item that tries a release which is in the checkout:
// one of the catalog's, or else one made for this trial. Servers that have
// one of a module's own programs get the new release with a new Racksail, so
// it's written out as it was before, too, for a trial of that.
func (f *finder) prepare(ctx context.Context, u *update) (err error) {
	defer func() {
		// The others are checked beside it.
		if err != nil && u.Tried != "" {
			os.RemoveAll(filepath.Join(f.out, "new", filepath.FromSlash(u.Tried)))
		}
	}()
	if item := f.itemOf(u); item != "" {
		u.Tried = item
		from := filepath.Join(f.repo.dir, "catalog", filepath.FromSlash(item))
		if err := os.CopyFS(filepath.Join(f.out, "new", filepath.FromSlash(item)), os.DirFS(from)); err != nil {
			return err
		}
		return f.validate(ctx)
	}
	u.Tried = madeFor(u)
	if err := f.writeTrialItem(u, u.To, "new"); err != nil {
		return err
	}
	if !u.asIs() && u.program() {
		if err := f.writeTrialItem(u, u.From, "old"); err != nil {
			return err
		}
	}
	return f.validate(ctx)
}

// program reports whether it's about a program that a module installs to do
// its own work, and not one that the server's sites and accounts use.
func (u *update) program() bool {
	return u.fromVendor() && !slices.ContainsFunc(u.Modules, func(m string) bool { return m == "builder" || m == "databases" || m == "web" })
}
