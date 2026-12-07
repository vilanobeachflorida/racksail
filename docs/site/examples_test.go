package site

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// racksailName is a name or address under racksail.com: a host, an email
// address, or the start of a label key.
var racksailName = regexp.MustCompile(`(?i)(?:[a-z0-9._%+-]+@)?(?:[a-z0-9-]+\.)*racksail\.com\b`)

// projectAddresses are the project's own addresses, which decision D7
// lets racksail.com stand for.
var projectAddresses = []string{"racksail.com", "conduct@racksail.com"}

// examplesOfOwnDomains lists the names in text that stand for a reader's
// own domain but are under racksail.com: anything but the project's own
// addresses and label keys, such as racksail.com/installation.
func examplesOfOwnDomains(text string) []string {
	var out []string
	for _, at := range racksailName.FindAllStringIndex(text, -1) {
		name := text[at[0]:at[1]]
		labelKey := !strings.Contains(name, "@") && strings.HasPrefix(text[at[1]:], "/") && !strings.HasSuffix(text[:at[0]], "://")
		if !labelKey && !slices.Contains(projectAddresses, strings.ToLower(name)) {
			out = append(out, name)
		}
	}
	return out
}

// TestExamplesUseExampleDomains checks that the pages and the READMEs
// readers follow give example.com for a reader's own domain, as D7 says:
// readers copy examples, and racksail.com isn't theirs.
func TestExamplesUseExampleDomains(t *testing.T) {
	check := func(file, text string) {
		for _, name := range examplesOfOwnDomains(text) {
			t.Errorf("%s gives %s as an example of a reader's own domain; use example.com", file, name)
		}
	}
	err := fs.WalkDir(Pages, "src/content/docs", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		check(p, page(t, p))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	readmes, err := filepath.Glob(filepath.Join(repoRoot, "integrations", "*", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range append(readmes, filepath.Join(repoRoot, "README.md"), filepath.Join(repoRoot, "sdk", "README.md")) {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		check(file, string(data))
	}
}

// TestExamplesOfOwnDomains checks what examplesOfOwnDomains tells apart:
// hosts and people's addresses under racksail.com from the project's own
// addresses and label keys.
func TestExamplesOfOwnDomains(t *testing.T) {
	text := "Call https://panel.racksail.com:8443/api as jo@racksail.com; sites answer at `shop-acme.web1.racksail.com`. " +
		"Write to conduct@racksail.com about racksail.com. Kept resources carry `racksail.com/kept-from` and `hosting.racksail.com/imported`."
	got := examplesOfOwnDomains(text)
	want := []string{"panel.racksail.com", "jo@racksail.com", "shop-acme.web1.racksail.com"}
	if !slices.Equal(got, want) {
		t.Errorf("examplesOfOwnDomains = %q, want %q", got, want)
	}
}
