package system

import (
	"path"
	"testing"
)

// Archives have the records of what they pack, and nothing that is only on
// its way into place.
func TestTreeTemp(t *testing.T) {
	for name, want := range map[string]bool{
		".racksail-0f3c9a": true, ".racksail-import-shop.tar.gz": true, RestoreDir: true,
		".racksail-release.json": false, ".racksail-commit.json": false, ".racksail": false, "racksail-notes.txt": false,
	} {
		if got := TreeTemp(name); got != want {
			t.Errorf("%s = %v", name, got)
		}
	}
}

func TestExcludedPaths(t *testing.T) {
	for _, c := range []struct {
		patterns []string
		rel      string
		want     bool
	}{
		{[]string{".git"}, ".git", true},
		{[]string{".git"}, "src/.git", true},
		{[]string{"*.log"}, "logs/app.log", true},
		{[]string{"*.log"}, "logs", false},
		// A pattern starting with a slash leaves out what is at the top
		// alone, not what has the same name further down.
		{[]string{"/.compose"}, ".compose", true},
		{[]string{"/.compose"}, "volumes/data/.compose", false},
		{[]string{"/volumes/*/cache"}, "volumes/web/cache", true},
		{[]string{"/volumes/*/cache"}, "cache", false},
		{[]string{"/cache", ".git"}, "src/.git", true},
	} {
		if got := excluded(c.patterns, c.rel, path.Base(c.rel)); got != c.want {
			t.Errorf("%v on %s: %v", c.patterns, c.rel, got)
		}
	}
}
