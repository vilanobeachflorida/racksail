package recipestest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
)

func TestFold(t *testing.T) {
	got := Fold("PHP 8.4 as packages.sury.org builds it, with mysql, pgsql and opcache.", "  ", 30)
	want := "  PHP 8.4 as packages.sury.org\n  builds it, with mysql, pgsql\n  and opcache.\n"
	if got != want {
		t.Errorf("folded:\n%s\nnot:\n%s", got, want)
	}
	// A word longer than the width has a line of its own.
	if got := Fold("see https://packages.sury.org/php/ first", "  ", 20); got != "  see\n  https://packages.sury.org/php/\n  first\n" {
		t.Errorf("a long word folds as:\n%s", got)
	}
}

func TestJoinWords(t *testing.T) {
	for _, c := range []struct {
		words []string
		want  string
	}{
		{nil, ""},
		{[]string{"curl"}, "curl"},
		{[]string{"curl", "gd"}, "curl and gd"},
		{[]string{"curl", "gd", "intl"}, "curl, gd and intl"},
	} {
		if got := JoinWords(c.words); got != c.want {
			t.Errorf("%v joins as %q, not %q", c.words, got, c.want)
		}
	}
}

// What the items say of an end of life depends on ItemsAsOf alone.
func TestEnded(t *testing.T) {
	for eol, want := range map[string]bool{"2022-11-28": true, "2026-11-22": true, ItemsAsOf: false, "2026-12-31": false} {
		got, err := Ended(eol)
		if err != nil || got != want {
			t.Errorf("an end of life on %s ended: %v, %v", eol, got, err)
		}
	}
	if _, err := Ended("31 December 2026"); err == nil {
		t.Error("a date written out was taken")
	}
	if day, err := Day("2026-12-31"); err != nil || day != "31 December 2026" {
		t.Errorf("the day is %q, %v", day, err)
	}
}

// recorder keeps the errors Sync reports rather than fail the test.
type recorder struct {
	testing.TB
	errs []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

func writeItem(t *testing.T, dir, id, recipe string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, id), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id, "recipe.yaml"), []byte(recipe), 0o644); err != nil {
		t.Fatal(err)
	}
}

const header = "# Written from the tables; edit those instead.\n"

// item is a runtime item at a version, as a writer renders it.
func item(version, summary string) Item {
	return Item{ID: "php-8-4", Icon: "<svg/>", Recipe: header + `format: 1
kind: runtime
id: php-8-4
name: PHP 8.4
version: "` + version + `"
summary: ` + summary + `
description: PHP from packages.sury.org.
license: PHP-3.01
licenseClass: open-source
homepage: https://www.php.net/
source: https://github.com/php/php-src
icon: icon.svg
categories: [php]
maintainers: [{name: Racksail maintainers, github: vilanobeachflorida}]
resources:
  - name: php
    kind: web.runtime
    spec: {name: php, version: "8.4"}
health:
  - {type: resource, target: php}
tests:
  timeoutSeconds: 900
`}
}

// A writer writes its items and removes those it wrote that the tables no
// longer have, and leaves alone what another writer wrote or someone keeps
// by hand; checking reports what differs.
func TestWriterSync(t *testing.T) {
	dir := t.TempDir()
	writeItem(t, dir, "php-7-4", header+"id: php-7-4\n")
	writeItem(t, dir, "php-5-4", "# Written from the builder's tables.\nid: php-5-4\n")
	writeItem(t, dir, "rabbitmq-4", "id: rabbitmq-4\n")
	items := []Item{item("8.4", "PHP 8.4.")}
	w := Writer{Dir: dir, Header: header, Command: "go test -update", Update: true}
	w.Sync(t, items)
	for id, there := range map[string]bool{"php-8-4": true, "php-7-4": false, "php-5-4": true, "rabbitmq-4": true} {
		if _, err := os.Stat(filepath.Join(dir, id)); (err == nil) != there {
			t.Errorf("%s is there: %v", id, err == nil)
		}
	}
	if icon, err := os.ReadFile(filepath.Join(dir, "php-8-4", "icon.svg")); err != nil || string(icon) != "<svg/>" {
		t.Errorf("the icon is %q, %v", icon, err)
	}

	w.Update = false
	r := &recorder{TB: t}
	w.Sync(r, items)
	if len(r.errs) != 0 {
		t.Fatalf("the items just written don't check: %v", r.errs)
	}
	writeItem(t, dir, "php-7-4", header+"id: php-7-4\n")
	w.Sync(r, []Item{item("8.4", "PHP 8.4, the default.")})
	if len(r.errs) != 2 || !strings.Contains(r.errs[0], "php-8-4/recipe.yaml isn't what the tables say") ||
		!strings.Contains(r.errs[1], "php-7-4 is an item the tables don't have any more (run go test -update to remove it)") {
		t.Errorf("checking reports %q", r.errs)
	}
}

// A recipe that changes at the same version is written as its next
// revision, so panels that installed it find the upgrade; writing it again
// unchanged keeps the revision, and a new version starts again.
func TestWriterRevisions(t *testing.T) {
	dir := t.TempDir()
	w := Writer{Dir: dir, Header: header, Command: "go test -update", Update: true}
	revision := func() int {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, "php-8-4", "recipe.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		r, err := recipes.Parse(data)
		if err != nil {
			t.Fatal(err)
		}
		return r.Revision
	}
	for i, c := range []struct {
		version, summary string
		want             int
	}{
		{"8.4", "PHP 8.4.", 0},
		{"8.4", "PHP 8.4.", 0},
		{"8.4", "PHP 8.4, the default.", 1},
		{"8.4", "PHP 8.4, the default.", 1},
		{"8.4", "PHP 8.4.", 2},
		{"8.5", "PHP 8.4.", 0},
	} {
		w.Sync(t, []Item{item(c.version, c.summary)})
		if got := revision(); got != c.want {
			t.Errorf("write %d of %s %q is revision %d, not %d", i, c.version, c.summary, got, c.want)
		}
	}
	w.Update = false
	r := &recorder{TB: t}
	w.Sync(r, []Item{item("8.5", "PHP 8.4.")})
	if len(r.errs) != 0 {
		t.Errorf("the item as written doesn't check: %q", r.errs)
	}
}

func TestNextRevision(t *testing.T) {
	data := []byte(item("8.4", "PHP 8.4.").Recipe)
	for want := 1; want <= 3; want++ {
		data = NextRevision(t, data)
		r, err := recipes.Parse(data)
		if err != nil || r.Revision != want || r.Version != "8.4" {
			t.Fatalf("the next revision is %d at %s: %v", r.Revision, r.Version, err)
		}
	}
	if _, err := WithRevision("id: php-8-4\n", 2); err == nil {
		t.Error("a recipe without a version took a revision")
	}
}
