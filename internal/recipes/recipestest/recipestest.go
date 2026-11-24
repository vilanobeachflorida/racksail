// Package recipestest helps the tests that write official catalog items
// from a module's tables, such as the runtime items from the web module's
// runtimes: they fold descriptions the way the catalog's recipes hold them,
// say the same of versions past their end of life whatever the day, and
// write the items or check that the catalog has them as the tables say.
package recipestest

import (
	"fmt"
	"os"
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
// the day it runs and writes the items again, and proposes the change when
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

// revision is the revision an item's recipe has: the one the catalog has
// for it, while its version stays, and one more when the recipe changes
// at that version, as when the tables give it new words or settings, so
// panels that installed it find the upgrade. A new version starts again.
func (w Writer) revision(t testing.TB, it Item, committed []byte) int {
	t.Helper()
	if committed == nil {
		return 0
	}
	before, err := recipes.Parse(committed)
	if err != nil {
		return 0
	}
	now, err := recipes.Parse([]byte(it.Recipe))
	if err != nil {
		t.Fatalf("%s: %v", it.ID, err)
	}
	if now.Revision != 0 {
		t.Fatalf("%s carries a revision of its own; the writer gives it one", it.ID)
	}
	if before.Version != now.Version {
		return 0
	}
	same, err := WithRevision(it.Recipe, before.Revision)
	if err != nil {
		t.Fatalf("%s: %v", it.ID, err)
	}
	if string(committed) != same && w.Update {
		return before.Revision + 1
	}
	return before.Revision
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
}

// Sync writes the items, or checks that the catalog has each one as it
// is, and removes, or reports, the writer's own items whose ids aren't
// among them, as when a version leaves the tables. Directories whose
// recipe doesn't start with the header aren't the writer's and stay.
func (w Writer) Sync(t testing.TB, items []Item) {
	t.Helper()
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
		want, err := WithRevision(it.Recipe, w.revision(t, it, got))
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
