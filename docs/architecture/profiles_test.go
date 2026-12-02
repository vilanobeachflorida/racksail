package architecture

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/modules"
)

// sitePages is where the documentation site's pages are.
const sitePages = "../site/src/content/docs/"

func readDoc(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(data), "\r\n", "\n")
}

// documents lists these documents and the site's pages.
func documents(t *testing.T) []string {
	t.Helper()
	docs, err := filepath.Glob("*.md")
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(sitePages, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && strings.HasPrefix(d.Name(), "."):
			return filepath.SkipDir
		case !d.IsDir() && (filepath.Ext(path) == ".md" || filepath.Ext(path) == ".mdx"):
			docs = append(docs, filepath.ToSlash(path))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return docs
}

// bundledManifests reads the bundled modules' manifests from their
// directories, without registering the modules.
func bundledManifests(t *testing.T) []*modules.Manifest {
	t.Helper()
	paths, err := filepath.Glob("../../modules/*/manifest.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var out []*modules.Manifest
	for _, path := range paths {
		man, err := modules.ParseManifest([]byte(readDoc(t, path)))
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		out = append(out, man)
	}
	if len(out) == 0 {
		t.Fatal("found no modules' manifests")
	}
	return out
}

var (
	codeFence     = regexp.MustCompile("(?ms)^```.*?^```")
	sentenceEnd   = regexp.MustCompile(`[.!?](?:\s+|$)`)
	turnsItselfOn = regexp.MustCompile(`(?i)\b(?:the )?([a-z][a-z-]*(?: [a-z][a-z-]*)?) (?:module )?turns itself on\b`)
)

// sentences splits Markdown into its sentences. Paragraphs, list items
// and table rows are each a line of their own here, and no sentence goes
// past one.
func sentences(md string) []string {
	var out []string
	for _, line := range strings.Split(md, "\n") {
		out = append(out, sentenceEnd.Split(line, -1)...)
	}
	return out
}

// namedModules returns the modules a sentence names, by their ids in code
// or by the names the panel gives them.
func namedModules(sentence string, mans []*modules.Manifest) []string {
	var ids []string
	for _, m := range mans {
		name := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(m.Name) + `\b`)
		if strings.Contains(sentence, "`"+m.ID+"`") || name.MatchString(sentence) {
			ids = append(ids, m.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

// moduleCalled returns the module a phrase such as "builder" or "home
// extras" calls by its id or name, or "" when it calls none.
func moduleCalled(phrase string, mans []*modules.Manifest) string {
	for _, m := range mans {
		if strings.EqualFold(phrase, m.ID) || strings.EqualFold(phrase, m.Name) {
			return m.ID
		}
	}
	return ""
}

// TestModulesOutsideTheProfiles holds what the documents say of the
// modules no profile turns on to their manifests: where modules.md and the
// site's pages about modules and the setup wizard list them, they name
// exactly the modules whose manifests list no profile; nothing calls a
// module in a profile one that isn't; and only the modules whose manifests
// say onDemand are said to turn themselves on, as Manager.TurnsItselfOn
// allows no other.
func TestModulesOutsideTheProfiles(t *testing.T) {
	mans := bundledManifests(t)
	var outside, onDemand []string
	for _, m := range mans {
		if len(m.Profiles) == 0 {
			outside = append(outside, m.ID)
		}
		if m.OnDemand {
			onDemand = append(onDemand, m.ID)
		}
	}
	slices.Sort(outside)
	listed := map[string]bool{
		"modules.md":                                  false,
		sitePages + "modules/overview.md":             false,
		sitePages + "getting-started/setup-wizard.md": false,
	}
	for _, doc := range documents(t) {
		text := codeFence.ReplaceAllString(readDoc(t, doc), "")
		for _, s := range sentences(text) {
			if !strings.Contains(strings.ToLower(s), "in no profile") {
				continue
			}
			named := namedModules(s, mans)
			if _, list := listed[doc]; list {
				listed[doc] = true
				if !slices.Equal(named, outside) {
					t.Errorf("%s says %v are in no profile, but the modules whose manifests list none are %v:\n%s", doc, named, outside, s)
				}
				continue
			}
			for _, id := range named {
				if !slices.Contains(outside, id) {
					t.Errorf("%s says %s is in no profile, but its manifest lists one:\n%s", doc, id, s)
				}
			}
		}
		for _, m := range turnsItselfOn.FindAllStringSubmatch(text, -1) {
			if id := moduleCalled(m[1], mans); id != "" && !slices.Contains(onDemand, id) {
				t.Errorf("%s says %s turns itself on, but its manifest doesn't say onDemand, so it waits to be turned on", doc, id)
			}
		}
	}
	for doc, found := range listed {
		if !found {
			t.Errorf("%s no longer says which modules are in no profile", doc)
		}
	}
	said := map[string]bool{}
	for _, m := range turnsItselfOn.FindAllStringSubmatch(readDoc(t, "modules.md"), -1) {
		said[moduleCalled(m[1], mans)] = true
	}
	for _, id := range onDemand {
		if !said[id] {
			t.Errorf("modules.md doesn't say %s turns itself on, as its manifest's onDemand has it do", id)
		}
	}
}
