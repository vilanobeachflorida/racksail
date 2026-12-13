package docs

import (
	"encoding/json"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/modules"
)

// settingsSection is a module page's section on its settings.
var settingsSection = regexp.MustCompile(`(?s)\n## Settings\n(.*?)(?:\n## |\z)`)

// settingsScreens says where a module's settings screen puts the labels
// of its settings when they aren't <module>.settings.fields, the labels of
// the form its manifest's settings get: the headings of the screen's own
// parts, or the fields or groups of the form of the resource that holds
// the settings, by catalog key, a key that ends in a dot standing for
// every key that starts with it.
var settingsScreens = map[string][]string{
	// A card for each part of what the server's zones share.
	"dns": {"dns.server.nsTitle", "dns.server.defaults", "dns.server.records", "dns.server.resolver", "dns.server.listen"},
	// The settings resource's form, in its groups.
	"monitoring": {"monitoring.kinds.settings.groups."},
	// The settings resource's form, which Change opens, and the failover
	// providers' card.
	"network": {"network.kinds.settings.fields.", "network.providers.title"},
	// The disk health card's fields.
	"storage": {
		"storage.settings.smartd", "storage.settings.shortTest", "storage.settings.longTest", "storage.settings.testHour",
		"storage.settings.warnC", "storage.settings.critC", "storage.settings.capacity", "storage.settings.forecast",
	},
}

// moduleUI reads every catalog of a module's screens into one, and its
// screens' code.
func moduleUI(t *testing.T, module string) (catalog map[string]string, code string) {
	t.Helper()
	catalog = map[string]string{}
	var b strings.Builder
	err := filepath.WalkDir(filepath.Join("..", "ui", "src", "modules", module), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		switch {
		case d.IsDir():
		case d.Name() == "en.json":
			var words map[string]string
			if err := json.Unmarshal([]byte(read(t, path)), &words); err != nil {
				t.Errorf("%s: %v", path, err)
				return nil
			}
			for id, label := range words {
				catalog[id] = label
			}
		case strings.HasSuffix(path, ".tsx") || strings.HasSuffix(path, ".ts"):
			if !strings.Contains(path, ".test.") {
				b.WriteString(read(t, path))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return catalog, b.String()
}

// screenLabels reads the labels a module's settings screen gives its
// settings: where settingsScreens says, each key of which the catalogs
// must have and the screens' code name, or a key ending in a dot that
// some key starts with; otherwise its <module>.settings.fields.
func screenLabels(t *testing.T, module string) []string {
	t.Helper()
	catalog, code := moduleUI(t, module)
	keys, own := settingsScreens[module]
	if !own {
		keys = []string{module + ".settings.fields."}
	}
	var out []string
	for _, key := range keys {
		if prefix, ok := strings.CutSuffix(key, "."); ok {
			found := false
			for id, label := range catalog {
				if strings.HasPrefix(id, prefix+".") {
					out, found = append(out, label), true
				}
			}
			if own && !found {
				t.Errorf("settingsScreens names the labels %s for %s, but no word of its catalogs starts so", key, module)
			}
			continue
		}
		label, ok := catalog[key]
		if !ok || !strings.Contains(code, `"`+key+`"`) {
			t.Errorf("settingsScreens names %s for the settings screen of %s, which its catalogs have: %v, and its screens show: %v",
				key, module, ok, strings.Contains(code, `"`+key+`"`))
			continue
		}
		out = append(out, label)
	}
	return out
}

// settingsRows reads the first cells of the table of settings in a page's
// settings section.
func settingsRows(section string) []string {
	var rows []string
	inTable := false
	for line := range strings.SplitSeq(section, "\n") {
		switch {
		case strings.HasPrefix(line, "| Setting |"):
			inTable = true
		case inTable && strings.HasPrefix(line, "|") && !strings.HasPrefix(strings.ReplaceAll(line, " ", ""), "|---"):
			rows = append(rows, strings.TrimSpace(strings.Split(line, "|")[1]))
		case inTable && !strings.HasPrefix(line, "|"):
			inTable = false
		}
	}
	return rows
}

// codeName finds what a table names in code.
var codeName = regexp.MustCompile("`([^`]+)`")

// manifestSettings lists the settings a module's manifest declares.
func manifestSettings(t *testing.T, module string) []string {
	t.Helper()
	m, ok := modules.Default().Get(module)
	if !ok {
		return nil
	}
	props, _ := m.Manifest().Settings["properties"].(map[string]any)
	out := make([]string, 0, len(props))
	for key := range props {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

// Every module page with a section on its settings has a table of them
// that names each setting as the settings screen labels it, so what the
// page tells someone to change is what they find there, and leaves none of
// the screen's out: the labels of the form the module's manifest settings
// get, or for a screen of its own, those settingsScreens says where to
// find. A table that names the settings by their keys, in code, is about
// the module's resource instead, and names the settings its manifest
// declares, every one.
func TestSettingsTablesUseTheScreensLabels(t *testing.T) {
	pages, err := filepath.Glob(contentDir + "/modules/*.md")
	if err != nil {
		t.Fatal(err)
	}
	checked := map[string]bool{}
	for _, page := range pages {
		module := strings.TrimSuffix(filepath.Base(page), ".md")
		m := settingsSection.FindStringSubmatch(read(t, page))
		if m == nil {
			continue
		}
		rows := settingsRows(m[1])
		if len(rows) == 0 {
			t.Errorf("%s has a section on the module's settings without a table of them, naming each as the settings screen labels it, or by its key", page)
			continue
		}
		if strings.HasPrefix(rows[0], "`") {
			declared := manifestSettings(t, module)
			var named []string
			for _, row := range rows {
				for _, c := range codeName.FindAllStringSubmatch(row, -1) {
					named = append(named, c[1])
				}
			}
			sort.Strings(named)
			if len(declared) == 0 || !slices.Equal(named, declared) {
				t.Errorf("%s names the settings %v by their keys, and the module's manifest declares %v", page, named, declared)
			}
			continue
		}
		labels := screenLabels(t, module)
		if len(labels) == 0 {
			t.Errorf("%s names settings in words, but the module's catalogs label none as %s.settings.fields, and settingsScreens doesn't say where its settings screen's labels are", page, module)
			continue
		}
		checked[module] = true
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
	for module := range settingsScreens {
		if !checked[module] {
			t.Errorf("settingsScreens says where the settings screen of %s labels its settings, but its page has no table of them in words", module)
		}
	}
	if len(checked) == 0 {
		t.Error("no page's table of settings was checked")
	}
}
