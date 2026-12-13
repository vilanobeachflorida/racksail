package architecture

import (
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// generatedClient finds where a document says clients are generated, and
// in which languages: "generated Go and TypeScript clients", or "a
// TypeScript client generated from the OpenAPI document".
var generatedClient = regexp.MustCompile(`\b[Gg]enerated ((?:[A-Z][A-Za-z]*(?:, | and | or ))*[A-Z][A-Za-z]*) clients?\b|\b((?:[A-Z][A-Za-z]*(?:, | and | or ))*[A-Z][A-Za-z]*) clients? generated\b`)

// listSeparator splits a list of words in a sentence.
var listSeparator = regexp.MustCompile(`, | and | or `)

// clientLanguages are the languages of the files a generator writes, by
// their extensions.
var clientLanguages = map[string]string{".ts": "TypeScript", ".go": "Go", ".py": "Python", ".js": "JavaScript"}

// generatedClientLanguages lists the languages the repository generates a
// client of the API in: those of the files internals.md's table of
// generated files has written by a script of the UI's that reads the API
// document.
func generatedClientLanguages(t *testing.T) []string {
	t.Helper()
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal([]byte(readDoc(t, "../../ui/package.json")), &pkg); err != nil {
		t.Fatal(err)
	}
	_, table, ok := strings.Cut(readDoc(t, "internals.md"), "\n## Generated files\n")
	if !ok {
		t.Fatal("internals.md has no Generated files section")
	}
	table, _, _ = strings.Cut(strings.TrimLeft(table, "\n"), "\n\n")
	var out []string
	for _, row := range strings.Split(table, "\n") {
		cells := strings.Split(row, "|")
		if len(cells) < 4 {
			continue
		}
		fromDocument := false
		for _, m := range codeSpan.FindAllStringSubmatch(cells[2], -1) {
			if script, ok := strings.CutPrefix(m[1], "npm run "); ok {
				fromDocument = fromDocument || strings.Contains(pkg.Scripts[script], "spec/openapi.json")
			}
		}
		if !fromDocument {
			continue
		}
		for _, m := range codeSpan.FindAllStringSubmatch(cells[1], -1) {
			if lang, ok := clientLanguages[path.Ext(m[1])]; ok && !slices.Contains(out, lang) {
				out = append(out, lang)
			}
		}
	}
	if len(out) == 0 {
		t.Fatal("internals.md's table of generated files has no client generated from the API document")
	}
	return out
}

// TestGeneratedClientsAreGenerated holds what the feature list and the
// site's pages say of clients generated from the API document to what the
// repository generates: the web UI's TypeScript types. Decision T8
// replaced the generated Go client with commands the CLI builds from the
// document as it runs, and the feature list went on promising generated
// Go and TypeScript clients.
func TestGeneratedClientsAreGenerated(t *testing.T) {
	langs := generatedClientLanguages(t)
	var docs []string
	for _, doc := range documents(t) {
		// The decisions record what was replaced, and the other documents
		// here are about the code rather than what Racksail offers.
		if doc == "features.md" || strings.HasPrefix(doc, sitePages) {
			docs = append(docs, doc)
		}
	}
	known := map[string]bool{}
	for _, lang := range clientLanguages {
		known[lang] = true
	}
	said := 0
	for _, doc := range docs {
		for _, m := range generatedClient.FindAllStringSubmatch(readDoc(t, doc), -1) {
			for _, lang := range listSeparator.Split(m[1]+m[2], -1) {
				if !known[lang] {
					continue
				}
				said++
				if !slices.Contains(langs, lang) {
					t.Errorf("%s says a %s client is generated from the API document, but the repository generates clients only in %s: %q",
						doc, lang, strings.Join(langs, ", "), m[0])
				}
			}
		}
	}
	if said == 0 {
		t.Error("neither the feature list nor the site's pages say which clients are generated from the API document")
	}
}
