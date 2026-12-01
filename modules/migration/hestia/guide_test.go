package hestia

import (
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"

	docs "github.com/vilanobeachflorida/racksail/docs/site"
)

// The guide names the document roots whose parent comes over with them:
// each of them, and no other.
func TestGuideNamesTheWebRoots(t *testing.T) {
	guide, err := fs.ReadFile(docs.Pages, "src/content/docs/migration/hestiacp.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(guide), "When the document root is a ")
	names, _, closed := strings.Cut(rest, ", its parent comes over with it")
	if !ok || !closed {
		t.Fatal("the guide doesn't say which document roots bring their parent")
	}
	var named []string
	for _, m := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(names, -1) {
		named = append(named, m[1])
	}
	if want := slices.Sorted(slices.Values(webRootNames)); !slices.Equal(slices.Sorted(slices.Values(named)), want) {
		t.Errorf("the guide names %q, want %q", named, want)
	}
}
