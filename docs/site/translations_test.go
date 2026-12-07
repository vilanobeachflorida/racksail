package site

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// repoRoot is the repository, from this package's directory.
const repoRoot = "../.."

// catalogRoots hold the panel's code, where its message catalogs are.
var catalogRoots = []string{"ui/src", "internal", "modules"}

// weblateConfig reads .weblate the way Python's configparser reads it, as
// wlc does: [sections] of key = value settings, a value going on over the
// indented lines after it, blank lines among them included.
func weblateConfig(t *testing.T) map[string]map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, ".weblate"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]string{}
	var section, key string
	blanks := 0
	for n, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		indented := strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")
		switch {
		case trimmed == "":
			blanks++
			continue
		case indented && key != "":
			v := out[section][key]
			if v != "" {
				v += strings.Repeat("\n", blanks+1)
			}
			out[section][key] = v + trimmed
		case strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";"):
			key = ""
		case strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]"):
			section, key = strings.Trim(trimmed, "[]"), ""
			if _, dup := out[section]; dup {
				t.Errorf(".weblate:%d repeats the section [%s]", n+1, section)
			}
			out[section] = map[string]string{}
		default:
			k, v, ok := strings.Cut(trimmed, "=")
			if !ok || section == "" {
				t.Fatalf(".weblate:%d isn't a setting of a section: %s", n+1, line)
			}
			key = strings.TrimSpace(k)
			out[section][key] = strings.TrimSpace(v)
		}
		blanks = 0
	}
	return out
}

// catalogs lists the panel's message catalogs: every en.json in a
// directory of the panel's code called messages or inside one.
func catalogs(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, root := range catalogRoots {
		err := filepath.WalkDir(filepath.Join(repoRoot, root), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			rel, _ := filepath.Rel(repoRoot, p)
			rel = filepath.ToSlash(rel)
			if !d.IsDir() && d.Name() == "en.json" && slices.Contains(strings.Split(path.Dir(rel), "/"), "messages") {
				out = append(out, rel)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(out) == 0 {
		t.Fatal("the panel has no message catalogs")
	}
	return out
}

// TestWeblateFindsEveryCatalog checks that Weblate's component discovery,
// as .weblate sets it up, makes a component of every message catalog, with
// en.json as its base file, and of nothing else.
func TestWeblateFindsEveryCatalog(t *testing.T) {
	cfg := weblateConfig(t)
	discovery, ok := cfg["addon weblate.discovery.discovery"]
	if !ok {
		t.Fatal(".weblate doesn't set up component discovery")
	}
	match, err := regexp.Compile(discovery["match"])
	if err != nil {
		t.Fatalf("component discovery's match: %v", err)
	}
	component, language := match.SubexpIndex("component"), match.SubexpIndex("language")
	if component < 0 || language < 0 {
		t.Fatal("component discovery's match needs the groups component and language")
	}
	languages, err := regexp.Compile(discovery["language_regex"])
	if err != nil {
		t.Fatalf("component discovery's language_regex: %v", err)
	}
	for _, tag := range []string{"en", "de", "pt-BR", "zh-Hant"} {
		if !languages.MatchString(tag) {
			t.Errorf("component discovery's language_regex leaves out %s", tag)
		}
	}
	found := catalogs(t)
	for _, catalog := range found {
		m := match.FindStringSubmatch(catalog)
		switch {
		case m == nil:
			t.Errorf("component discovery doesn't find the catalog %s", catalog)
		case m[language] != "en":
			t.Errorf("component discovery reads %s as language %q", catalog, m[language])
		case strings.ReplaceAll(discovery["base_file_template"], "{{ component }}", m[component]) != catalog:
			t.Errorf("component discovery's base file for %s is %s", catalog, strings.ReplaceAll(discovery["base_file_template"], "{{ component }}", m[component]))
		}
	}
	// What else it matches are translations, beside an English catalog.
	for _, root := range catalogRoots {
		err := filepath.WalkDir(filepath.Join(repoRoot, root), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			rel, _ := filepath.Rel(repoRoot, p)
			rel = filepath.ToSlash(rel)
			m := match.FindStringSubmatch(rel)
			if d.IsDir() || m == nil {
				return nil
			}
			if !slices.Contains(found, m[component]+"/en.json") {
				t.Errorf("component discovery takes %s for a catalog, and there's no %s/en.json beside it", rel, m[component])
			} else if !languages.MatchString(m[language]) {
				t.Errorf("%s isn't named after a language tag that component discovery takes", rel)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	first := cfg["component"]
	m := match.FindStringSubmatch(first["template"])
	if m == nil || m[language] != "en" {
		t.Fatalf("the first component's template, %s, isn't a catalog component discovery finds", first["template"])
	}
	if first["name"] != m[component] || first["filemask"] != m[component]+"/*.json" {
		t.Errorf("the first component is named %s with the file mask %s; as discovery would make it, it is %s with %s/*.json",
			first["name"], first["filemask"], m[component], m[component])
	}
	if want := "/" + first["slug"]; !strings.HasSuffix(cfg["weblate"]["translation"], want) {
		t.Errorf("wlc's translation, %s, isn't the first component, %s", cfg["weblate"]["translation"], first["slug"])
	}
	if first["file_format"] != discovery["file_format"] {
		t.Errorf("the first component's file format is %s, and discovery's %s", first["file_format"], discovery["file_format"])
	}
}

// TestWeblateCommitsAreSignedOff checks the commit messages Weblate writes:
// every one ends with its author's sign-off, which the pull requests'
// checks require, and has no other trailer.
func TestWeblateCommitsAreSignedOff(t *testing.T) {
	first := weblateConfig(t)["component"]
	for _, key := range []string{"commit_message", "add_message", "delete_message", "addon_message"} {
		msg, ok := first[key]
		if !ok {
			t.Errorf(".weblate's first component has no %s, so Weblate's own would add trailers of its own", key)
			continue
		}
		paragraphs := strings.Split(msg, "\n\n")
		if len(paragraphs) < 2 || paragraphs[len(paragraphs)-1] != "Signed-off-by: {{ author }}" {
			t.Errorf("%s doesn't end with its author's sign-off after a blank line:\n%s", key, msg)
		}
		if strings.Contains(paragraphs[0], "\n") {
			t.Errorf("%s's subject goes over more than one line:\n%s", key, msg)
		}
	}
}

// weblateJSONParameters are the file format parameters Weblate's JSON
// format takes, with the values it accepts: json_sort_keys chooses how
// the keys are sorted, where it was once a toggle that took false.
var weblateJSONParameters = map[string]*regexp.Regexp{
	"json_indent":                 regexp.MustCompile(`^[0-9]+$`),
	"json_indent_style":           regexp.MustCompile(`^(spaces|tabs)$`),
	"json_sort_keys":              regexp.MustCompile(`^(none|case_sensitive|case_insensitive)$`),
	"json_use_compact_separators": regexp.MustCompile(`^(true|false)$`),
}

// TestWeblateWritesCatalogsAsTheyAre checks the file format parameters
// a maintainer gives the first component: each is one Weblate's JSON
// format takes, with a value it accepts, and they have Weblate write the
// catalogs as they are, indented with two spaces and their keys in the
// order they were written.
func TestWeblateWritesCatalogsAsTheyAre(t *testing.T) {
	params, ok := weblateConfig(t)["file_format_params"]
	if !ok {
		t.Fatal(".weblate gives no file format parameters, so Weblate would write the catalogs its own way")
	}
	for key, value := range params {
		accepts, known := weblateJSONParameters[key]
		switch {
		case !known:
			t.Errorf(".weblate's [file_format_params] sets %s, which Weblate's JSON format doesn't take", key)
		case !accepts.MatchString(value):
			t.Errorf(".weblate's [file_format_params] sets %s = %s, which Weblate doesn't take; it takes %s", key, value, accepts)
		}
	}
	for key, want := range map[string]string{"json_indent": "2", "json_indent_style": "spaces", "json_sort_keys": "none", "json_use_compact_separators": "false"} {
		if params[key] != want {
			t.Errorf(".weblate's [file_format_params] sets %s = %q, and the catalogs need %s", key, params[key], want)
		}
	}
	for _, catalog := range catalogs(t) {
		data, err := os.ReadFile(filepath.Join(repoRoot, catalog))
		if err != nil {
			t.Fatal(err)
		}
		var compact, indented bytes.Buffer
		if err := json.Compact(&compact, data); err != nil {
			t.Fatalf("%s: %v", catalog, err)
		}
		if err := json.Indent(&indented, compact.Bytes(), "", "  "); err != nil {
			t.Fatal(err)
		}
		// Blank lines between groups of messages are the catalog's own.
		lines := slices.DeleteFunc(strings.Split(string(data), "\n"), func(l string) bool { return l == "" })
		if indented.String() != strings.Join(lines, "\n") {
			t.Errorf("%s isn't indented with two spaces, as Weblate writes the catalogs", catalog)
		}
	}
}

var catalogRow = regexp.MustCompile("(?m)^\\| `([^`]+/en\\.json)` \\|")

// TestTranslationsPageListsEveryCatalog checks that the translations page's
// table of catalogs names every catalog, a module's by the pattern with
// <id>, and names none that isn't there.
func TestTranslationsPageListsEveryCatalog(t *testing.T) {
	var patterns []*regexp.Regexp
	var rows []string
	for _, m := range catalogRow.FindAllStringSubmatch(page(t, "src/content/docs/community/translations.md"), -1) {
		rows = append(rows, m[1])
		patterns = append(patterns, regexp.MustCompile("^"+strings.ReplaceAll(regexp.QuoteMeta(m[1]), "<id>", "[a-z]+")+"$"))
	}
	found := catalogs(t)
	for _, catalog := range found {
		if !slices.ContainsFunc(patterns, func(p *regexp.Regexp) bool { return p.MatchString(catalog) }) {
			t.Errorf("the translations page doesn't list the catalog %s", catalog)
		}
	}
	for i, p := range patterns {
		if !slices.ContainsFunc(found, p.MatchString) {
			t.Errorf("the translations page lists %s, and there's no such catalog", rows[i])
		}
	}
}

// TestTranslationsPageSaysWhereScreensWordsAre checks the translations
// page's row for a module's rest catalog against the modules: it says the
// rest holds the words of a module's screens only while some module keeps
// them there, without a catalog of their own, and it once said so after
// every module had one.
func TestTranslationsPageSaysWhereScreensWordsAre(t *testing.T) {
	dirs, err := os.ReadDir(filepath.Join(repoRoot, "ui/src/modules"))
	if err != nil {
		t.Fatal(err)
	}
	var without []string
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		apart := false
		for _, catalog := range []string{"screens/messages/en.json", "messages/screens/en.json"} {
			if _, err := os.Stat(filepath.Join(repoRoot, "ui/src/modules", d.Name(), catalog)); err == nil {
				apart = true
			}
		}
		if !apart {
			without = append(without, d.Name())
		}
	}
	var row string
	for _, line := range strings.Split(page(t, "src/content/docs/community/translations.md"), "\n") {
		if strings.HasPrefix(line, "| `ui/src/modules/<id>/messages/rest/en.json` |") {
			row = line
		}
	}
	if row == "" {
		t.Fatal("the translations page has no row for a module's rest catalog")
	}
	says := strings.Contains(row, "words of its screens")
	switch {
	case says && len(without) == 0:
		t.Errorf("the translations page says a module's rest catalog may hold the words of its screens, and every module keeps them in a catalog of their own:\n%s", row)
	case !says && len(without) > 0:
		t.Errorf("the translations page doesn't say that the rest catalogs of %s hold the words of their screens", strings.Join(without, ", "))
	}
}
