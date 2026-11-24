package web

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration/directadmin"
)

// Sites a migration imports get the names its importers foretell, which
// name the folders of what they put among a site's files, such as an FTP
// user kept to them.
func TestImportedSiteNames(t *testing.T) {
	e := newTestEnv(t)
	req := capabilities.ArchiveImport{Scope: e.scope, Source: capabilities.ArchiveSource{Product: "directadmin"}}
	for i, c := range fixtures.SiteNames {
		req.Items = append(req.Items, capabilities.ArchiveItem{Type: capabilities.ItemSite, Key: fmt.Sprintf("site:s%d", i), Title: c.Domain,
			Site: &capabilities.SiteItem{Domain: c.Domain, Runtime: "static"}})
	}
	plan, err := accountArchive{m: e.mod}.Import(context.Background(), e.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != len(fixtures.SiteNames) {
		t.Fatalf("the import's changes = %+v, skipped %+v", plan.Changes, plan.Skipped)
	}
	for i, ch := range plan.Changes {
		var spec SiteSpec
		if err := json.Unmarshal(ch.Spec, &spec); err != nil {
			t.Fatal(err)
		}
		if want := fixtures.SiteNames[i]; spec.Name != want.Name {
			t.Errorf("the site of %s is called %s, want %s", want.Domain, spec.Name, want.Name)
		}
	}
}
