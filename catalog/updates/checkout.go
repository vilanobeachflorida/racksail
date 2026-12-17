package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/catalog/updates/vendors"
)

// checkout is the checkout that updates are put into, to see which of them
// the repository's checks pass with.
type checkout struct {
	repo repo
	// dir is where the finder put the updates' recipes.
	dir string
	// checks has to pass with an update, and items is the command that
	// writes the catalog's items from the tables of the modules it's given.
	checks [][]string
	items  []string
	log    io.Writer

	// has are the updates that are in the checkout.
	has []*update
}

// writeItems writes the catalog's items of modules from their tables, with
// the list of what the builder's have had.
var writeItems = []string{"go", "test", "-count=1", "-run", "^(TestTheCatalogHas.*|TestTablesOnlyGrow)$"}

// put has the checkout hold these updates on top of its commit, and none of
// those it held before. It returns a failure when it's an update that
// doesn't let it.
func (c *checkout) put(ctx context.Context, updates ...*update) error {
	var paths, modules []string
	for _, u := range c.has {
		paths = append(paths, u.paths()...)
	}
	if len(paths) > 0 {
		slices.Sort(paths)
		if _, err := c.repo.git(ctx, append([]string{"restore", "--source=HEAD", "--staged", "--worktree", "--"}, slices.Compact(paths)...)...); err != nil {
			return err
		}
	}
	c.has = updates
	for _, u := range updates {
		if u.Release != nil {
			if err := vendors.Write(c.repo.dir, *u.Release); err != nil {
				return &failure{fmt.Sprintf("putting it into the modules' tables: %v", err), u.Item}
			}
			modules = append(modules, u.Modules...)
			continue
		}
		data, err := os.ReadFile(filepath.Join(c.dir, "new", filepath.FromSlash(u.Item), recipeFile))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(c.repo.dir, filepath.FromSlash(recipePath(u.Item))), data, 0o644); err != nil {
			return err
		}
	}
	if len(modules) == 0 {
		return nil
	}
	slices.Sort(modules)
	command := slices.Clone(c.items)
	for _, m := range slices.Compact(modules) {
		command = append(command, "./modules/"+m)
	}
	return c.run(ctx, append(command, "-args", "-update"))
}

// try puts updates into the checkout and runs the checks. One that fails
// runs once more before it counts: a test may fail by chance on a busy
// machine, which says nothing about the updates and would hold them all up.
// Go only repeats the packages that failed.
func (c *checkout) try(ctx context.Context, updates ...*update) error {
	if err := c.put(ctx, updates...); err != nil {
		return err
	}
	for _, command := range c.checks {
		err := c.run(ctx, command)
		if errors.As(err, new(*failure)) && ctx.Err() == nil {
			err = c.run(ctx, command)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// settle returns the updates that the checks pass with, and leaves those in
// the checkout. When they fail it makes sure that they pass without any,
// then looks for the updates to blame, in smaller and smaller lots.
func (c *checkout) settle(ctx context.Context, updates []*update) ([]*update, error) {
	var good []*update
	var add func(updates []*update, known bool) error
	add = func(updates []*update, known bool) error {
		if len(updates) == 0 {
			return nil
		}
		lot := slices.Concat(good, updates)
		why := c.try(ctx, lot...)
		if why == nil {
			good = lot
			return nil
		}
		var failed *failure
		if ctx.Err() != nil || !errors.As(why, &failed) {
			return why
		}
		if !known {
			if err := c.try(ctx); err != nil {
				return fmt.Errorf("the checks fail on main without any update, so none goes there: %w", err)
			}
		}
		if len(updates) == 1 {
			updates[0].fail("running the checks with it: %v", why)
			return nil
		}
		rest, suspects := split(updates, failed)
		if err := add(rest, true); err != nil {
			return err
		}
		return add(suspects, true)
	}
	if err := add(updates, false); err != nil {
		return nil, err
	}
	if slices.Equal(c.has, good) {
		return good, nil
	}
	return good, c.put(ctx, good...)
}

// split takes apart updates that the checks fail with: those the failure
// names from the others, or else, when that tells none of them apart, one
// half from the other.
func split(updates []*update, why *failure) (rest, suspects []*update) {
	for _, u := range updates {
		if slices.ContainsFunc(u.names(), func(name string) bool {
			return regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`).MatchString(why.lines)
		}) {
			suspects = append(suspects, u)
		} else {
			rest = append(rest, u)
		}
	}
	if len(suspects) == 0 || len(rest) == 0 {
		half := len(updates) / 2
		return updates[:half], updates[half:]
	}
	return rest, suspects
}

// failure is a check that failed, or an update that can't be checked.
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

// run runs a command in the checkout, and returns a failure when it fails.
func (c *checkout) run(ctx context.Context, args []string) error {
	fmt.Fprintf(c.log, "+ %s\n", strings.Join(args, " "))
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = c.repo.dir
	var out bytes.Buffer
	cmd.Stdout = io.MultiWriter(c.log, &out)
	cmd.Stderr = cmd.Stdout
	err := cmd.Run()
	if err == nil {
		return nil
	}
	// The last test named is the innermost of the first that failed, as go
	// test names a test before its subtests.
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
