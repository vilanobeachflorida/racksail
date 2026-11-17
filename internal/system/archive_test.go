package system

import (
	"path"
	"testing"
)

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
