// Package recipestest helps the tests that write official catalog items
// from a module's tables, such as the runtime items from the web module's
// runtimes: they fold descriptions the way the catalog's recipes hold them,
// say the same of versions past their end of life whatever the day, and
// write the items or check that the catalog has them as the tables say.
package recipestest

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
)

// ItemsAsOf is the day the items take as today when they say whether a
// version is past its end of life, so that what they say doesn't change
// with the day their tests run, and make check never fails on its own.
// Wording for a version whose end comes later names the day, which stays
// true past it. The catalog workflow's daily end-of-life job moves it to
// the day it runs, writes the items again, and puts the change on main when
// a version's end came since, so the items then say so.
const ItemsAsOf = "2026-11-23"

// Ended reports whether a version whose end of life is eol, a date such as
// 2026-12-31, had reached it by ItemsAsOf.
func Ended(eol string) (bool, error) {
	end, err := time.Parse(time.DateOnly, eol)
	if err != nil {
		return false, err
	}
	asOf, err := time.Parse(time.DateOnly, ItemsAsOf)
	if err != nil {
		return false, err
	}
	return end.Before(asOf), nil
}

// Day writes a date, such as 2026-12-31, as descriptions do: 31 December
// 2026.
func Day(date string) (string, error) {
	d, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return "", err
	}
	return d.Format("2 January 2006"), nil
}

// Fold folds text into lines of at most width characters, each starting
// with indent, as a recipe's folded description holds it. A word longer
// than the width gets a line of its own.
func Fold(text, indent string, width int) string {
	var b strings.Builder
	line := indent
	for _, w := range strings.Fields(text) {
		if len(line) > len(indent) && len(line)+1+len(w) > width {
			b.WriteString(line + "\n")
			line = indent
		}
		if len(line) > len(indent) {
			line += " "
		}
		line += w
	}
	b.WriteString(line + "\n")
	return b.String()
}

// JoinWords lists words as a sentence does: a, b and c.
func JoinWords(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// Item is one catalog item as a module's tables say it should be.
type Item struct {
	// ID is the item's id, the name of its directory.
	ID string
	// Recipe is its recipe.yaml, which starts with the writer's header,
	// without a revision: the writer gives it the one it needs.
	Recipe string
	// Icon is its icon.svg.
	Icon string
}

// WithRevision puts a revision line after a recipe's version line, as the
// catalog's recipes have it; revision 0 needs none.
func WithRevision(recipe string, revision int) (string, error) {
	if revision == 0 {
		return recipe, nil
	}
	i := strings.Index(recipe, "\nversion: ")
	if i < 0 {
		return "", fmt.Errorf("the recipe has no version line to put the revision after")
	}
	end := strings.IndexByte(recipe[i+1:], '\n')
	if end < 0 {
		return "", fmt.Errorf("the recipe ends at its version line")
	}
	at := i + 1 + end + 1
	return recipe[:at] + fmt.Sprintf("revision: %d\n", revision) + recipe[at:], nil
}

// NextRevision is a recipe as the next revision of it reads, the way a
// panel finds an upgrade of an item whose version stays.
func NextRevision(t testing.TB, data []byte) []byte {
	t.Helper()
	r, err := recipes.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if r.Revision > 0 {
		text = strings.Replace(text, fmt.Sprintf("\nrevision: %d\n", r.Revision), "\n", 1)
	}
	next, err := WithRevision(text, r.Revision+1)
	if err != nil {
		t.Fatal(err)
	}
	return []byte(next)
}

// revision is the revision an item's recipe has: the one the catalog
// published, while the version stays and the recipe is as published, and
// one more when the recipe changed at that version, as when the tables
// give it new words or settings, so panels that installed it find the
// upgrade. A new version, or an item the catalog didn't have, has none.
// Counted so, a branch takes an item one revision past the published one
// at most. One further on at HEAD came from a main newer than the refs the
// revisions are counted from, and counting from them would take the
// revision back, so the writer stops.
func revision(t testing.TB, it Item, v Versions) int {
	t.Helper()
	now, err := recipes.Parse([]byte(it.Recipe))
	if err != nil {
		t.Fatalf("%s: %v", it.ID, err)
	}
	if now.Revision != 0 {
		t.Fatalf("%s carries a revision of its own; the writer gives it one", it.ID)
	}
	next, most := 0, 0
	if published := atVersion(v.Published, now.Version); published != nil {
		same, err := WithRevision(it.Recipe, published.Revision)
		if err != nil {
			t.Fatalf("%s: %v", it.ID, err)
		}
		next, most = published.Revision, published.Revision+1
		if string(v.Published) != same {
			next++
		}
	}
	if committed := atVersion(v.Committed, now.Version); committed != nil && committed.Revision > most {
		t.Fatalf("%s is at revision %d at HEAD, further on than main as this checkout knows it, so its revision would go back; fetch main and write the items again",
			it.ID, committed.Revision)
	}
	return next
}

// atVersion parses a recipe that is at the version, or gives nil.
func atVersion(data []byte, version string) *recipes.Recipe {
	if data == nil {
		return nil
	}
	r, err := recipes.Parse(data)
	if err != nil || r.Version != version {
		return nil
	}
	return r
}

// Versions are an item's recipe as the catalog last published it and as
// HEAD has it, each nil where the item isn't there.
type Versions struct {
	Published, Committed []byte
}

// FromGit reads the recipes of the items in dir as the catalog last
// published them and as HEAD has them, which a Writer counts revisions
// from. The catalog is published from main, so its recipes are as
// committed where HEAD last shares history with main, origin/main or
// upstream/main, whichever of them the checkout has: an item then gets the
// same revision however often the items are written and however many
// commits the branch has, and one new on the branch has none. A checkout
// with none of them, such as a shallow one, counts from HEAD, except in
// GitHub Actions, where CI checks pull requests and the merge queue: there
// it is an error, since counting from HEAD would pass new content at a
// revision main already published, which panels that installed it are
// then never offered. A directory outside git, as a source archive is,
// counts from the items as they are.
func FromGit(dir string) (func(id string) (Versions, error), error) {
	out, err := git(dir, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return AsTheyAre(dir), nil
	}
	head := strings.TrimSpace(string(out))
	base := head
	args := []string{"merge-base", head}
	for _, ref := range []string{"main", "origin/main", "upstream/main"} {
		if _, err := git(dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err == nil {
			args = append(args, ref)
		}
	}
	inCI := os.Getenv("GITHUB_ACTIONS") == "true"
	// Given several refs, merge-base gives the newest commit HEAD shares
	// with any of them.
	if len(args) > 2 {
		out, err := git(dir, args...)
		switch {
		case err == nil:
			base = strings.TrimSpace(string(out))
		case inCI:
			return nil, fmt.Errorf("finding where HEAD left main, which revisions count from: %w; check out the whole history, as actions/checkout's fetch-depth: 0 does", err)
		}
	} else if inCI {
		return nil, errors.New("the checkout has none of main, origin/main and upstream/main, which revisions count from; check out the whole history, as actions/checkout's fetch-depth: 0 does")
	}
	published, err := objects(dir, base)
	if err != nil {
		return nil, err
	}
	committed := published
	if base != head {
		if committed, err = objects(dir, head); err != nil {
			return nil, err
		}
	}
	read := map[string][]byte{}
	recipe := func(in map[string]string, id string) ([]byte, error) {
		object, ok := in[id+"/recipe.yaml"]
		if !ok {
			return nil, nil
		}
		if data, ok := read[object]; ok {
			return data, nil
		}
		data, err := git(dir, "cat-file", "blob", object)
		if err != nil {
			return nil, err
		}
		read[object] = data
		return data, nil
	}
	return func(id string) (Versions, error) {
		p, err := recipe(published, id)
		if err != nil {
			return Versions{}, err
		}
		c, err := recipe(committed, id)
		return Versions{Published: p, Committed: c}, err
	}, nil
}

// objects lists the files in dir as a commit has them, by their paths from
// dir, with the object that holds each.
func objects(dir, commit string) (map[string]string, error) {
	listed, err := git(dir, "ls-tree", "-r", "-z", commit, "--", ".")
	if err != nil {
		return nil, err
	}
	in := map[string]string{}
	for _, entry := range strings.Split(string(listed), "\x00") {
		meta, path, ok := strings.Cut(entry, "\t")
		if f := strings.Fields(meta); ok && len(f) == 3 && f[1] == "blob" {
			in[path] = f[2]
		}
	}
	return in, nil
}

// AsTheyAre reads the recipes of the items in dir as they are now, both as
// published and as committed, for a Writer that has no history to count
// revisions from.
func AsTheyAre(dir string) func(id string) (Versions, error) {
	return func(id string) (Versions, error) {
		data, err := os.ReadFile(filepath.Join(dir, id, "recipe.yaml"))
		if errors.Is(err, fs.ErrNotExist) {
			return Versions{}, nil
		}
		return Versions{Published: data, Committed: data}, err
	}
}

// git runs git in dir and returns what it prints.
func git(dir string, args ...string) ([]byte, error) {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(exit.Stderr)))
		}
		return nil, err
	}
	return out, nil
}

// Writer writes the items of one module's tables into a directory of the
// catalog, such as catalog/runtimes, which may hold other writers' items
// and items kept by hand.
type Writer struct {
	// Dir is the catalog directory the items go in.
	Dir string
	// Header is the comment line every recipe the writer writes starts
	// with, which tells its items from the others in Dir.
	Header string
	// Command writes the items again, for the errors that ask for it.
	Command string
	// Update writes the items rather than check them.
	Update bool
	// History reads an item's recipe, by id, as the catalog published it
	// and as HEAD has it. Unset, it is FromGit.
	History func(id string) (Versions, error)
}

// Sync writes the items, or checks that the catalog has each one as it
// is, and removes, or reports, the writer's own items whose ids aren't
// among them, as when a version leaves the tables. Directories whose
// recipe doesn't start with the header aren't the writer's and stay.
func (w Writer) Sync(t testing.TB, items []Item) {
	t.Helper()
	history := w.History
	if history == nil {
		var err error
		if history, err = FromGit(w.Dir); err != nil {
			t.Fatal(err)
		}
	}
	ours := map[string]bool{}
	for _, it := range items {
		ours[it.ID] = true
		if !strings.HasPrefix(it.Recipe, w.Header) {
			t.Fatalf("%s doesn't start with the writer's header %q", it.ID, w.Header)
		}
		dir := filepath.Join(w.Dir, it.ID)
		got, err := os.ReadFile(filepath.Join(dir, "recipe.yaml"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		versions, err := history(it.ID)
		if err != nil {
			t.Fatalf("%s: %v", it.ID, err)
		}
		want, err := WithRevision(it.Recipe, revision(t, it, versions))
		if err != nil {
			t.Fatalf("%s: %v", it.ID, err)
		}
		if w.Update {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "recipe.yaml"), []byte(want), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "icon.svg"), []byte(it.Icon), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if got == nil {
			t.Errorf("%s has no recipe.yaml (run %s to write it)", it.ID, w.Command)
			continue
		}
		if string(got) != want {
			t.Errorf("%s/recipe.yaml isn't what the tables say now (run %s):\n%s", it.ID, w.Command, want)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "icon.svg")); err != nil || string(got) != it.Icon {
			t.Errorf("%s/icon.svg isn't the icon the tables give it (run %s): %v", it.ID, w.Command, err)
		}
	}
	entries, err := os.ReadDir(w.Dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() || ours[e.Name()] {
			continue
		}
		data, err := os.ReadFile(filepath.Join(w.Dir, e.Name(), "recipe.yaml"))
		if err != nil || !strings.HasPrefix(string(data), w.Header) {
			continue
		}
		if w.Update {
			if err := os.RemoveAll(filepath.Join(w.Dir, e.Name())); err != nil {
				t.Fatal(err)
			}
			continue
		}
		t.Errorf("%s is an item the tables don't have any more (run %s to remove it)", e.Name(), w.Command)
	}
}
