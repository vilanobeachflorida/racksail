package plesk

import (
	"io/fs"
	"strings"
	"testing"

	docs "github.com/vilanobeachflorida/racksail/docs/site"
)

// The guide names every document root whose parent comes over with it.
func TestGuideNamesWebRoots(t *testing.T) {
	guide, err := fs.ReadFile(docs.Pages, "src/content/docs/migration/plesk.md")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(webRootNames))
	for i, n := range webRootNames {
		names[i] = "`" + n + "`"
	}
	want := "When the document root is a " + strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1] + " directory"
	if !strings.Contains(string(guide), want) {
		t.Errorf("the guide doesn't say %q", want)
	}
}
