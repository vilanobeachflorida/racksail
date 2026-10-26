package capabilitiestest

import (
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
)

func TestRuntimes(t *testing.T) {
	r := NewRuntimes()
	site := owner("web.site")
	recipe := capabilities.RuntimeRecipe{Runtime: "php", Version: "8.4", Extensions: []capabilities.RuntimeExtension{{Name: "redis"}, {Name: "intl"}}}
	filled, hash, err := r.Hash(recipe)
	if err != nil || filled.Version != "8.4.20" || filled.Extensions[0].Name != "intl" || filled.Extensions[1].Version != "6.3.0" || len(hash) != 64 {
		t.Fatalf("Hash = %+v, %s, %v", filled, hash, err)
	}
	if _, _, err := r.Hash(capabilities.RuntimeRecipe{Runtime: "php", Version: "8.4", Extensions: []capabilities.RuntimeExtension{{Name: "imap"}}}); err == nil {
		t.Error("an extension that can't be built was hashed")
	}
	plan, err := r.Ensure(ctx, nil, capabilities.RuntimeRequest{Owner: site, Name: "php", Recipe: recipe, Restart: []string{"racksail-site-x-php.service"}})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Hash != hash || plan.Ready || len(plan.Changes) != 1 || plan.Changes[0].Op != changeset.OpCreate || plan.Path == "" {
		t.Fatalf("Ensure = %+v", plan)
	}
	if plan.Changes[0].Labels[capabilities.OwnerLabel] != string(site.ID) {
		t.Errorf("the recipe isn't labelled with its owner: %v", plan.Changes[0].Labels)
	}
	again, err := r.Ensure(ctx, nil, capabilities.RuntimeRequest{Owner: site, Name: "php", Recipe: recipe})
	if err != nil || len(again.Changes) != 0 || again.Recipe != plan.Recipe {
		t.Errorf("asking again for the same = %+v, %v", again, err)
	}
	b, _ := r.Bundle(ctx, nil, hash)
	if b.Ready || !b.Building || len(b.Recipes) != 1 {
		t.Errorf("Bundle before it is ready = %+v", b)
	}
	r.SetReady(hash)
	if b, _ := r.Bundle(ctx, nil, hash); !b.Ready || b.Building {
		t.Errorf("Bundle once it is ready = %+v", b)
	}
	recipe.Version = "8.3"
	changed, err := r.Ensure(ctx, nil, capabilities.RuntimeRequest{Owner: site, Name: "php", Recipe: recipe})
	if err != nil || len(changed.Changes) != 1 || changed.Changes[0].Op != changeset.OpUpdate || changed.Recipe != plan.Recipe {
		t.Errorf("another version = %+v, %v", changed, err)
	}
	if got := len(r.Requests()); got != 3 {
		t.Errorf("%d requests", got)
	}
	released, err := r.Release(ctx, nil, site)
	if err != nil || len(released) != 1 || released[0].Op != changeset.OpDelete {
		t.Errorf("Release = %+v, %v", released, err)
	}
}
