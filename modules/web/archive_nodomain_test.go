package web

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A site that has no domain of its own yet, only the name its server lends
// it, goes into its account's archive as one, and comes out as one, by its
// name here or by what the item is called.
func TestSitesWithoutADomainTravel(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	site := e.create(t, SiteSpec{Name: "welcome", Stack: StackStatic}, nil)
	res, err := e.Store.Get(ctx, site.ID)
	if err != nil {
		t.Fatal(err)
	}
	arch := accountArchive{m: e.mod}
	out, err := arch.Export(ctx, e.Store, res, "/srv/racksail/exports/x")
	if err != nil {
		t.Fatal(err)
	}
	if err := out.Validate(site.ID); err != nil {
		t.Errorf("an archive can't hold it: %v", err)
	}
	if len(out.Items) != 1 || out.Items[0].Site.Domain != "" || out.Items[0].Title != "welcome" {
		t.Fatalf("the archive has it as %+v", out.Items)
	}
	scope, _ := e.account(t)
	for name, resources := range map[string]map[store.ID]capabilities.ArchivedResource{
		"with its settings":    {site.ID: {Kind: Site.Name(), ID: site.ID, Spec: res.Spec}},
		"without its settings": nil,
	} {
		plan, err := arch.Import(ctx, e.Store, capabilities.ArchiveImport{
			Scope: scope, Source: capabilities.ArchiveSource{Product: capabilities.ProductRacksail}, Items: out.Items, Resources: resources,
		})
		if err != nil || len(plan.Changes) != 1 {
			t.Errorf("%s, importing it: %+v, %v", name, plan, err)
			continue
		}
		var spec SiteSpec
		if err := json.Unmarshal(plan.Changes[0].Spec, &spec); err != nil {
			t.Fatal(err)
		}
		if spec.Name != "welcome" || len(spec.Domains) != 0 {
			t.Errorf("%s, it is imported as %q with the domains %v", name, spec.Name, spec.Domains)
		}
	}
}
