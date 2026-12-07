package docs

import (
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// TestMigrationPagesListEverySource holds the migration module's page and
// the overview of moving to Racksail to the importers built in: each source
// has its guide, at migration/<its name>, and both pages link to it.
func TestMigrationPagesListEverySource(t *testing.T) {
	site := pages(t)
	module, ok := site["modules/migration"]
	if !ok {
		t.Fatal("the site has no page for the migration module")
	}
	overview, ok := site["migration/overview"]
	if !ok {
		t.Fatal("the site has no overview of migrations")
	}
	_, guides, ok := strings.Cut(overview.body, "\n## Guides\n")
	if !ok {
		t.Fatalf("%s has no Guides section", overview.file)
	}
	guides, _, _ = strings.Cut(guides, "\n## ")
	all := source.All()
	if len(all) == 0 {
		t.Fatal("no migration source is registered")
	}
	for _, s := range all {
		guide, ok := site["migration/"+s.Name]
		if !ok {
			t.Errorf("the %s source has no guide at migration/%s", s.Name, s.Name)
			continue
		}
		if !strings.Contains(module.body, "](../../migration/"+s.Name+"/)") {
			t.Errorf("%s doesn't link %s, the guide to %s", module.file, guide.file, s.Title)
		}
		if !strings.Contains(guides, "](../"+s.Name+"/)") {
			t.Errorf("%s doesn't list %s among its guides", overview.file, guide.file)
		}
	}
}
