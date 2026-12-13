package docs

import (
	"encoding/json"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// settingsSection is a module page's section on its settings.
var settingsSection = regexp.MustCompile(`(?s)\n## Settings\n(.*?)(?:\n## |\z)`)

// screenLabels reads the labels a module's settings screen gives its
// fields, from every catalog of the module.
func screenLabels(t *testing.T, module string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(filepath.Join("..", "ui", "src", "modules", module), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		if d.IsDir() || d.Name() != "en.json" {
			return nil
		}
		var catalog map[string]string
		if err := json.Unmarshal([]byte(read(t, path)), &catalog); err != nil {
			t.Errorf("%s: %v", path, err)
			return nil
		}
		for id, label := range catalog {
			if strings.HasPrefix(id, module+".settings.fields.") {
				out = append(out, label)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A module page's table of settings names each setting as the settings
// screen labels it, so what the page tells someone to change is what they
// find there, and leaves none of the screen's out. A table that names the
// settings by their keys, in code, is about the module's resource instead.
func TestSettingsTablesUseTheScreensLabels(t *testing.T) {
	pages, err := filepath.Glob(contentDir + "/modules/*.md")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, page := range pages {
		module := strings.TrimSuffix(filepath.Base(page), ".md")
		m := settingsSection.FindStringSubmatch(read(t, page))
		if m == nil {
			continue
		}
		var rows []string
		inTable := false
		for line := range strings.SplitSeq(m[1], "\n") {
			switch {
			case strings.HasPrefix(line, "| Setting |"):
				inTable = true
			case inTable && strings.HasPrefix(line, "|") && !strings.HasPrefix(strings.ReplaceAll(line, " ", ""), "|---"):
				rows = append(rows, strings.TrimSpace(strings.Split(line, "|")[1]))
			case inTable && !strings.HasPrefix(line, "|"):
				inTable = false
			}
		}
		labels := screenLabels(t, module)
		if len(rows) == 0 || len(labels) == 0 || strings.HasPrefix(rows[0], "`") {
			continue
		}
		checked++
		for _, row := range rows {
			if !slices.Contains(labels, row) {
				t.Errorf("%s names the setting %q, which the settings screen labels none of %q", page, row, labels)
			}
		}
		for _, label := range labels {
			if !slices.Contains(rows, label) {
				t.Errorf("%s leaves out the setting the settings screen labels %q", page, label)
			}
		}
	}
	if checked == 0 {
		t.Error("no page's table of settings was checked")
	}
}
