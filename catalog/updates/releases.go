package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/vilanobeachflorida/racksail/catalog/updates/vendors"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/modules/builder"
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
// tries each is written out.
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
		u := &update{Item: l.ID, Name: l.Name, From: l.Pinned, Branch: releaseBranches + l.ID, Modules: l.Modules()}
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
		fmt.Fprintf(f.log, "looking for newer releases than %s\n", whole(u.Name, u.From))
		if err := f.look(ctx, l, u); err != nil {
			return nil, err
		}
		if u.Release != nil {
			found = append(found, u)
		}
	}
	if len(found) == 0 {
		return out, nil
	}

	c := &checkout{repo: f.repo, checks: f.checks, items: f.items, log: f.log}
	good, err := c.settle(ctx, found)
	if err != nil {
		return nil, err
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
	next, due := f.choose(newer)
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
// after two weeks the newest one that has been out for that long.
func (f *finder) choose(newer []vendors.Published) (vendors.Published, time.Time) {
	if f.now {
		return newer[0], time.Time{}
	}
	due := newer[0].Date.Add(usual.settled)
	for _, p := range newer {
		if at := p.Date.Add(usual.overdue); at.Before(due) {
			due = at
		}
	}
	for _, p := range newer {
		if !f.clock.Before(due) && !f.clock.Before(p.Date.Add(usual.settled)) {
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

// prepare writes out the item that tries a release which is in the checkout:
// the catalog's for the line, if it's installed by all the modules that pin
// the line, or one that uses it, or else one made for this trial.
func (f *finder) prepare(ctx context.Context, u *update) (err error) {
	defer func() {
		// The others are checked beside it.
		if err != nil && u.Tried != "" {
			os.RemoveAll(filepath.Join(f.out, "new", filepath.FromSlash(u.Tried)))
		}
	}()
	for _, item := range []string{usedBy[u.Item], "services/" + itemID(u.Item), "runtimes/" + itemID(u.Item)} {
		dir := filepath.Join(f.repo.dir, "catalog", filepath.FromSlash(item))
		data, err := os.ReadFile(filepath.Join(dir, recipeFile))
		if item == "" || err != nil {
			continue
		}
		r, err := recipes.Parse(data)
		if err != nil {
			return fmt.Errorf("%s: %w", item, err)
		}
		if item != usedBy[u.Item] && !bringsAll(r, u.Modules) {
			continue
		}
		u.Tried = item
		if err := os.CopyFS(filepath.Join(f.out, "new", filepath.FromSlash(item)), os.DirFS(dir)); err != nil {
			return err
		}
		// The builder has the release before this one, too, which the item
		// can be upgraded from.
		if slices.Contains(u.Modules, "builder") {
			if err := f.repo.export(ctx, "HEAD", "catalog/"+item, filepath.Join(f.out, "old", filepath.FromSlash(item))); err != nil {
				return err
			}
		}
		return f.validate(ctx)
	}
	u.Tried = "runtimes/" + itemID(u.Item) + "-trial"
	recipe, err := trialRecipe(u)
	if err != nil {
		return err
	}
	dir := filepath.Join(f.out, "new", filepath.FromSlash(u.Tried))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, recipeFile), recipe, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "icon.svg"), []byte(trialIcon), 0o644); err != nil {
		return err
	}
	return f.validate(ctx)
}

// bringsAll reports whether a recipe installs something of each module.
func bringsAll(r *recipes.Recipe, modules []string) bool {
	for _, m := range modules {
		if !slices.ContainsFunc(r.Resources, func(res recipes.Resource) bool { return strings.HasPrefix(res.Kind, m+".") }) {
			return false
		}
	}
	return true
}

const trialIcon = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"><path d="M0 0h1v1z"/></svg>` + "\n"

// trialRecipe is the recipe of an item made to try a release: it installs
// what each module that pins the line makes of it.
func trialRecipe(u *update) ([]byte, error) {
	runtime, series, _ := strings.Cut(u.Item, "-")
	type object = map[string]any
	var resources, health []object
	add := func(name, kind string, spec any) {
		resources = append(resources, object{"name": name, "kind": kind, "spec": spec})
		health = append(health, object{"type": "resource", "target": name})
	}
	for _, m := range u.Modules {
		switch m {
		case "builder":
			build, err := popularBuild(runtime, series)
			if err != nil {
				return nil, err
			}
			build.Version = u.To
			// The specs' fields are named for JSON.
			data, err := json.Marshal(build)
			if err != nil {
				return nil, err
			}
			var spec object
			if err := json.Unmarshal(data, &spec); err != nil {
				return nil, err
			}
			add("build", "builder.recipe", spec)
		case "web":
			spec := object{"name": runtime, "version": series}
			if runtime == "node" {
				// A server would take one that came out since.
				spec["patch"] = u.To
			}
			add("runtime", "web.runtime", spec)
		default:
			return nil, fmt.Errorf("nothing in the catalog installs %s, and the trial can't make an item of the %s module", u.Name, m)
		}
	}
	return yaml.Marshal(object{
		"format": 1, "kind": "runtime", "id": itemID(u.Item) + "-trial", "name": u.Name, "version": u.To,
		"summary": whole(u.Name, u.To) + ", made to try this release.", "license": "AGPL-3.0-only", "licenseClass": "open-source",
		"icon": "icon.svg", "categories": []string{"runtime"},
		"maintainers": []object{{"name": "Racksail maintainers", "github": "vilanobeachflorida"}},
		"requires":    object{"modules": u.Modules}, "resources": resources, "health": health,
		// It may compile for an hour.
		"tests": object{"timeoutSeconds": 3600},
	})
}

// popularBuild is the build of a line that most servers have, with the most
// in it.
func popularBuild(runtime, line string) (builder.RecipeSpec, error) {
	var out *builder.RecipeContent
	newest, _ := builder.LatestRelease(runtime, line)
	for _, c := range builder.PopularRecipes() {
		if c.Runtime == runtime && c.Version == newest.Version && (out == nil || len(c.Extensions) > len(out.Extensions)) {
			out = &c
		}
	}
	if out == nil {
		return builder.RecipeSpec{}, fmt.Errorf("the builder makes nothing of %s %s", runtime, line)
	}
	return out.Spec(), nil
}
