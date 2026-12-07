package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
)

// readmeBlock is a code block of a Markdown document, with its language.
var readmeBlock = regexp.MustCompile("(?ms)^```(\\w*)\n(.*?)\n```$")

// TestReadmeExamples holds the examples of the catalog's README to the
// catalog: what its commands pin are items of it whose recipes download
// something, and its maintenance.yaml is one the tool reads and finds no
// problem with, flagging apps, as its reasons and the apps it features
// say. The tuning presets are named after the apps they tune, so it once
// pinned catalog/apps/wordpress, which isn't there, and featured the
// WordPress tuning preset and flagged the Magento one broken since a
// release of Magento.
func TestReadmeExamples(t *testing.T) {
	c, err := Load("..")
	if err != nil {
		t.Fatalf("the official catalog has problems:\n%v", err)
	}
	readme := mustRead(t, "../README.md")

	pinned := 0
	for _, m := range readmeBlock.FindAllStringSubmatch(readme, -1) {
		if m[1] != "sh" {
			continue
		}
		for _, line := range strings.Split(m[2], "\n") {
			command, _, _ := strings.Cut(line, "#")
			args := strings.Fields(command)
			if len(args) < 4 || strings.Join(args[:4], " ") != "go run ./catalog/tool pin" {
				continue
			}
			for _, arg := range args[4:] {
				if strings.HasPrefix(arg, "-") {
					continue
				}
				pinned++
				// The commands run from the repository's root.
				dir, ok := strings.CutPrefix(strings.TrimSuffix(arg, "/"), "catalog/")
				it := itemIn(c, dir)
				switch {
				case !ok || it == nil:
					t.Errorf("the README pins %s, which isn't an item of the catalog", arg)
				case len(it.Recipe.Downloads) == 0:
					t.Errorf("the README pins %s, whose recipe downloads nothing", arg)
				}
			}
		}
	}
	if pinned == 0 {
		t.Error("the README no longer shows pinning an item")
	}

	_, section, _ := strings.Cut(readme, "\n## Maintenance flags\n")
	section, _, _ = strings.Cut(section, "\n## ")
	flagged := 0
	for _, m := range readmeBlock.FindAllStringSubmatch(section, -1) {
		if m[1] != "yaml" {
			continue
		}
		file := filepath.Join(t.TempDir(), "maintenance.yaml")
		if err := os.WriteFile(file, []byte(m[2]+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		flags, err := loadMaintenance(file)
		if err != nil {
			t.Fatalf("the README's maintenance.yaml can't be read: %v", err)
		}
		example := *c
		example.Maintenance = flags
		var probs problems
		example.checkMaintenance(&probs)
		if err := probs.err(); err != nil {
			t.Errorf("the tool finds problems with the README's maintenance.yaml:\n%v", err)
		}
		ids := flags.Featured
		for _, mark := range append(flags.Broken, flags.Unmaintained...) {
			ids = append(ids, mark.ID)
		}
		for _, id := range ids {
			flagged++
			if it, ok := c.Item(id); ok && it.Recipe.Kind != recipes.KindApp {
				t.Errorf("the README's maintenance.yaml flags %s, the %s %s; its examples are apps",
					id, it.Recipe.Name, strings.ReplaceAll(string(it.Recipe.Kind), "-", " "))
			}
		}
	}
	if flagged == 0 {
		t.Error("the README's section on maintenance flags no longer shows a maintenance.yaml that flags items")
	}
}

// itemIn returns the item of a catalog in a directory relative to its
// root, such as apps/wordpress-site.
func itemIn(c *Catalog, dir string) *Item {
	for _, it := range c.Items {
		if it.Dir == dir {
			return it
		}
	}
	return nil
}
