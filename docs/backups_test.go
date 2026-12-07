package docs

import (
	"regexp"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/modules/backups"
)

var (
	numberedStep = regexp.MustCompile(`(?m)^\d+\. (.+)$`)
	boldLead     = regexp.MustCompile(`^\*\*([^*]+)\*\*`)
)

// TestBackupKeyComesFirst holds the pages that walk through setting up
// backups to the order the panel takes them in: it refuses a destination
// until the backup key is kept, so the step that makes the key comes
// before the one that chooses where backups go, in the setup wizard as on
// the backups module's own page.
func TestBackupKeyComesFirst(t *testing.T) {
	for _, c := range []struct{ slug, heading string }{
		{"getting-started/setup-wizard", "Backups"},
		// The module's page lists its steps before its first section.
		{"modules/backups", ""},
	} {
		body := read(t, page(c.slug))
		text := section(body, c.heading)
		if c.heading == "" {
			text, _, _ = strings.Cut(body, "\n## ")
		}
		key, destination := -1, -1
		for i, m := range numberedStep.FindAllStringSubmatch(text, -1) {
			lead := boldLead.FindStringSubmatch(m[1])
			if lead == nil {
				t.Errorf("%s: step %d doesn't start with what it does in bold: %s", page(c.slug), i+1, m[1])
				continue
			}
			what := strings.ToLower(lead[1])
			switch {
			case key < 0 && strings.Contains(what, "key"):
				key = i
			case destination < 0 && (strings.Contains(what, "destination") || strings.Contains(what, "where backups go")):
				destination = i
			}
		}
		switch {
		case key < 0 || destination < 0:
			t.Errorf("%s has no step that makes the backup key and one that chooses where backups go", page(c.slug))
		case destination < key:
			t.Errorf("%s chooses where backups go before making the backup key, but the panel refuses a destination until the key is kept (%s)",
				page(c.slug), backups.ErrNoKey.Code)
		}
	}
}
