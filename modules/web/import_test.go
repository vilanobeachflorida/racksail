package web

import (
	"context"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A site imported from an archive keeps the labels people gave it, but not
// those Racksail set on the server it came from, which name that server's
// resources and only the panel sets.
func TestImportLeavesReservedLabels(t *testing.T) {
	e := newTestEnv(t)
	from := store.NewID("site")
	spec := SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackStatic, Source: SiteSource{Type: SourceDirect}}
	req := capabilities.ArchiveImport{
		Scope:  e.scope,
		Source: capabilities.ArchiveSource{Product: capabilities.ProductRacksail, Hostname: "old.example.com"},
		Items: []capabilities.ArchiveItem{{
			Type: capabilities.ItemSite, Key: "site:shop.example.com", Title: "shop.example.com", Resource: from,
			Site: &capabilities.SiteItem{Domain: "shop.example.com", Runtime: "static"},
		}},
		Resources: map[store.ID]capabilities.ArchivedResource{from: {
			Kind: Site.Name(), ID: from, Spec: mustJSON(spec),
			Labels: map[string]string{
				"team": "shop", capabilities.OwnerLabel: string(store.NewID("site")),
				store.ReservedLabelPrefix + "installation": "inst_01h455vb4pex5vsknk084sn02q",
			},
		}},
	}
	plan, err := accountArchive{m: e.mod}.Import(context.Background(), e.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 1 {
		t.Fatalf("the import's changes = %+v, skipped %+v", plan.Changes, plan.Skipped)
	}
	if labels := plan.Changes[0].Labels; len(labels) != 1 || labels["team"] != "shop" {
		t.Errorf("the imported site's labels = %v", labels)
	}
}
