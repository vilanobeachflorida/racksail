package docs

import (
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// noReleaseYet finds where a page says Racksail has no release yet, and
// whether it means a stable one.
var noReleaseYet = regexp.MustCompile(`(?i)\bno (stable )?releases?\b[^.!?\n]*\byet\b`)

// TestPagesAgreeOnTheRelease holds every page that says Racksail has no
// release yet to the README's status, as the docs' home page and the
// security policy once said there was none at all while nightly builds
// were published and the README said there was no stable one.
func TestPagesAgreeOnTheRelease(t *testing.T) {
	readme := noReleaseYet.FindStringSubmatch(section(read(t, "../README.md"), "Status"))
	files := []string{"../README.md", "../SECURITY.md", "../CONTRIBUTING.md", "../GOVERNANCE.md"}
	err := filepath.WalkDir(contentDir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && (strings.HasSuffix(p, ".md") || strings.HasSuffix(p, ".mdx")) {
			files = append(files, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		for _, m := range noReleaseYet.FindAllStringSubmatch(read(t, f), -1) {
			switch {
			case readme == nil:
				t.Errorf("%s says there is %s, and the README's status doesn't", f, m[0])
			case (m[1] == "") != (readme[1] == ""):
				t.Errorf("%s says there is %s, and the README that there is %s", f, m[0], readme[0])
			}
		}
	}
	if readme == nil {
		return
	}
	// The docs' home page and the security policy's supported versions,
	// where people look first, say so too.
	for _, f := range []string{"../SECURITY.md", page("index"), page("security/reporting")} {
		if !noReleaseYet.MatchString(read(t, f)) {
			t.Errorf("%s doesn't say what the README does: there is %s", f, readme[0])
		}
	}
}
