package marketplace

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The marketplace keeps no resources of its own: catalogs and what is
// installed from them are the panel's, which the setup wizard and
// automations install from too. Turning it on installs nothing, and
// turning it off or removing it leaves the server as it was.
func TestLifecycle(t *testing.T) {
	modulestest.Lifecycle(t, New(), modulestest.Use{})
}

// On, the marketplace installs an app, an add-on and a theme; off, it
// fetches nothing and what it installed keeps working; removed, it leaves
// every installed item where it is, since those are the person's, and
// takes nothing with it from the server.
func TestOnUseOffRemove(t *testing.T) {
	ctx := context.Background()
	te := newEnv(t)
	te.serveAddon(t, "site-notes")
	account := te.Account(t)
	te.installNotes(t, account)
	it := te.approved(t, "site-notes")
	var cs changeset.ChangeSet
	if code := te.call(t, http.MethodPost, "/api/v1/marketplace/addons", AddonInstallInput{Catalog: te.cat, Item: "site-notes", Scope: store.ServerScope(), Approved: it.Addon.Permissions}, &cs); code != http.StatusAccepted {
		t.Fatalf("add-on = %d", code)
	}
	te.Settle(t)
	if code := te.call(t, http.MethodPost, "/api/v1/catalog/install", recipes.InstallInput{Source: recipes.Source{Catalog: te.cat, Item: "sunrise"}, Scope: store.ServerScope()}, &cs); code != http.StatusAccepted {
		t.Fatalf("theme = %d", code)
	}
	te.Settle(t)
	installed := func() []string {
		var out []string
		eachInstallation(ctx, te.Store, func(inst *store.Object[recipes.InstallationSpec, recipes.InstallationStatus]) {
			out = append(out, inst.Spec.Item+" "+string(inst.Status.Phase))
		})
		slices.Sort(out)
		return out
	}
	want := []string{"notes ready", "site-notes ready", "sunrise ready"}
	if got := installed(); !slices.Equal(got, want) {
		t.Fatalf("installed = %v", got)
	}
	before := te.Footprint(t)

	te.TurnOff(t, ID)
	te.RequireState(t, ID, modules.StateOff)
	if _, err := te.Services.Catalogs.Sync(ctx, te.cat); !recipes.ErrMarketplaceOn.Is(err) {
		t.Errorf("with the marketplace off, catalogs aren't fetched: %v", err)
	}
	for _, inst := range []string{"notes", "site-notes", "sunrise"} {
		if _, err := te.Services.Recipes.Check(ctx, te.installation(t, inst).ID); err != nil {
			t.Errorf("checking %s: %v", inst, err)
		}
	}
	if got := installed(); !slices.Equal(got, want) {
		t.Errorf("with the marketplace off, installed = %v", got)
	}

	te.TurnOn(t, ID)
	te.sync(t, te.cat)
	te.Remove(t, ID, false)
	te.RequireState(t, ID, modules.StateOff)
	if left := modulestest.Leftovers(before, te.Footprint(t)); len(left) > 0 {
		t.Errorf("removing the marketplace changed the server: %v", left)
	}
	if left := modulestest.Leftovers(te.Footprint(t), before); len(left) > 0 {
		t.Errorf("removing the marketplace took away what was installed: %v", left)
	}
	if got := installed(); !slices.Equal(got, want) {
		t.Errorf("after removing the marketplace, installed = %v", got)
	}
}
