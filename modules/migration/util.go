package migration

import (
	"path"
	"regexp"
	"strings"
)

func regexpMust(s string) *regexp.Regexp { return regexp.MustCompile(s) }

func isAbsClean(p string) bool {
	return path.IsAbs(p) && path.Clean(p) == p && !strings.ContainsAny(p, "\x00\r\n") && len(p) <= 4096
}

func isRelClean(p string) bool {
	return p != "" && !path.IsAbs(p) && path.Clean(p) == p && p != "." && !strings.HasPrefix(p, "../") && p != ".." &&
		!strings.ContainsAny(p, "\x00\r\n") && len(p) <= 255
}

// slugFor makes a source's account name a slug here: lowercase letters
// and digits, starting with a letter, 3 to 16 long.
func slugFor(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	s := strings.TrimLeft(b.String(), "0123456789")
	if len(s) > 16 {
		s = s[:16]
	}
	for len(s) < 3 && s != "" {
		s += "0"
	}
	return s
}
