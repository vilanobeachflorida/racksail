package marketplace

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// findUpgrade records a newer version for an installation, as the recipe
// engine does when it finds one in the installation's catalog.
func (te *testEnv) findUpgrade(t *testing.T, id store.ID, version string) {
	t.Helper()
	te.findRevision(t, id, version, 0)
}

// findRevision records a newer version, or a newer revision of the recipe
// at the version installed, as the recipe engine does.
func (te *testEnv) findRevision(t *testing.T, id store.ID, version string, revision int) {
	t.Helper()
	ctx := context.Background()
	inst, err := installationOf(ctx, te.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	st := inst.Status
	st.Upgrade, st.UpgradeRevision = version, revision
	if err := store.SetStatus(ctx, te.Store, id, st); err != nil {
		t.Fatal(err)
	}
}

// eventsOf waits for the events of a type the module published.
func (te *testEnv) eventsOf(t *testing.T, typ string, want int) []events.Event {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		list, _, err := te.Events.QueryEvents(context.Background(), events.Query{Types: []string{typ}, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if len(list) >= want || time.Now().After(deadline) {
			return list
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// What is new about installed items is announced once: an upgrade their
// catalog offers, their catalog marking them broken, and a catalog that
// can't be fetched.
func TestFindingsAreAnnouncedOnce(t *testing.T) {
	te := newEnv(t)
	account := te.Account(t)
	inst := te.installNotes(t, account)

	te.findUpgrade(t, inst.ID, "1.1.0")
	got := te.eventsOf(t, EventUpgradeFound, 1)
	if len(got) != 1 || got[0].Subject != inst.ID || got[0].Scope != account {
		t.Fatalf("upgrade events = %+v", got)
	}
	var data UpgradeFound
	json.Unmarshal(got[0].Data, &data)
	if data.Upgrade != "1.1.0" || data.Version != "1.0.0" || data.Item != "notes" {
		t.Errorf("data = %+v", data)
	}

	te.catalog.Broken = []string{"notes"}
	te.republish(t)
	flagged := te.eventsOf(t, EventItemFlagged, 1)
	if len(flagged) != 1 || flagged[0].Severity != events.SeverityWarning {
		t.Fatalf("flag events = %+v", flagged)
	}

	// The catalog stops answering.
	te.catalog.srv.Close()
	if _, err := te.Services.Catalogs.Sync(context.Background(), te.cat); err == nil {
		t.Fatal("a catalog that doesn't answer was fetched")
	}
	failing := te.eventsOf(t, EventCatalogFailing, 1)
	if len(failing) != 1 || failing[0].Subject != te.cat {
		t.Fatalf("catalog events = %+v", failing)
	}

	// Writes that change none of it announce nothing more.
	te.findUpgrade(t, inst.ID, "1.1.0")
	time.Sleep(3 * settle / 2)
	if n := len(te.eventsOf(t, EventUpgradeFound, 1)); n != 1 {
		t.Errorf("the same upgrade was announced %d times", n)
	}
}

// A newer revision of an installed item's recipe at the version installed,
// as an item whose version is a runtime's line gets, is announced and
// listed as such, and each newer revision is news again.
func TestRevisionUpgradesAreTheirOwnNews(t *testing.T) {
	ctx := context.Background()
	te := newEnv(t)
	account := te.Account(t)
	inst := te.installNotes(t, account)

	te.findRevision(t, inst.ID, "1.0.0", 2)
	got := te.eventsOf(t, EventUpgradeFound, 1)
	if len(got) != 1 || !strings.Contains(got[0].Message, "A new revision of Notes's recipe is available; it keeps 1.0.0.") {
		t.Fatalf("upgrade events = %+v", got)
	}
	var data UpgradeFound
	json.Unmarshal(got[0].Data, &data)
	if data.Upgrade != "1.0.0" || data.Revision != 2 || data.Version != "1.0.0" {
		t.Errorf("data = %+v", data)
	}
	items, err := inboxItems(ctx, te.Services, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Code != "revision_available" || items[0].Params["revision"] != "2" || items[0].Version != "1.0.0 revision 2" ||
		items[0].Title != "A new revision of Notes is available" {
		t.Fatalf("items = %+v", items)
	}
	now, err := installationOf(ctx, te.Store, inst.ID)
	if err != nil {
		t.Fatal(err)
	}
	if view := newViewer(te.Services).view(ctx, te.Store, now); view.Upgrade != "1.0.0" || view.UpgradeRevision != 2 || !view.revisionOnly() {
		t.Fatalf("the installation's view offers %q at revision %d", view.Upgrade, view.UpgradeRevision)
	}

	te.findRevision(t, inst.ID, "1.0.0", 3)
	if n := len(te.eventsOf(t, EventUpgradeFound, 2)); n != 2 {
		t.Errorf("a newer revision was announced %d times in all", n)
	}
}

// The attention inbox has what needs people: upgrades, items their catalog
// flags, and catalogs that can't be fetched, each for whoever may see it.
func TestInboxItems(t *testing.T) {
	ctx := context.Background()
	te := newEnv(t)
	account := te.Account(t)
	inst := te.installNotes(t, account)
	te.findUpgrade(t, inst.ID, "1.1.0")
	te.catalog.Unmaintained = []string{"notes"}
	te.republish(t)

	items, err := inboxItems(ctx, te.Services, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	codes := map[string]bool{}
	for _, it := range items {
		codes[it.Code] = true
		if it.Access.Resource == nil || it.Access.Resource.ID != inst.ID || it.Scope != account {
			t.Errorf("%s is about the installation, for who may read it: %+v", it.Code, it)
		}
	}
	if !codes["upgrade_available"] || !codes["item_unmaintained"] || len(items) != 2 {
		t.Errorf("items = %+v", items)
	}

	te.catalog.srv.Close()
	te.Services.Catalogs.Sync(ctx, te.cat)
	items, _ = inboxItems(ctx, te.Services, time.Now())
	found := false
	for _, it := range items {
		if it.Code == "catalog_unreachable" {
			found = it.Params["catalog"] == "Test catalog" && it.Access.Resource.ID == te.cat
		}
	}
	if !found {
		t.Errorf("items = %+v", items)
	}
}

// The health check fails once a catalog hasn't been fetched for two days
// because fetching it keeps failing, and the metrics say how each catalog
// and what is installed are.
func TestHealthAndMetrics(t *testing.T) {
	ctx := context.Background()
	te := newEnv(t)
	te.installNotes(t, te.Account(t))
	check := te.mod.HealthChecks()[0]
	if err := check.Check(ctx, te.Services); err != nil {
		t.Errorf("a catalog fetched just now: %v", err)
	}
	te.catalog.srv.Close()
	te.Services.Catalogs.Sync(ctx, te.cat)
	if err := check.Check(ctx, te.Services); err != nil {
		t.Errorf("a catalog that failed once: %v", err)
	}
	stale, err := staleCatalogs(ctx, te.Store, time.Now().Add(72*time.Hour))
	if err != nil || len(stale) != 1 || !strings.HasPrefix(stale[0], "Test catalog (") {
		t.Errorf("stale = %v, %v", stale, err)
	}

	samples, err := collect(ctx, te.Services, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]float64{}
	for _, s := range samples {
		if err := s.Validate(); err != nil {
			t.Error(err)
		}
		byName[s.Name+" "+s.Labels["catalog"]+s.Labels["item_kind"]+s.Labels["phase"]] = s.Value
	}
	if byName["racksail_marketplace_catalog_fetch_ok test"] != 0 || byName["racksail_marketplace_catalog_items test"] < 9 ||
		byName["racksail_marketplace_installations appready"] != 1 || byName["racksail_marketplace_upgrades_available "] != 0 {
		t.Errorf("metrics = %v", byName)
	}
	targets, err := (&monitoring{m: te.mod}).Targets(ctx, te.Store)
	if err != nil || len(targets) != 0 {
		t.Errorf("targets = %+v, %v", targets, err)
	}
}

// The hints name operations the API has.
func TestHintsNameKindsThePanelHas(t *testing.T) {
	te := newEnv(t)
	for _, h := range te.mod.Hints() {
		if h.Kind != "" {
			if _, ok := te.Kinds.Get(h.Kind); !ok {
				t.Errorf("hint about %s", h.Kind)
			}
		}
		if h.Description == "" || len(h.Examples) == 0 {
			t.Errorf("hint %+v", h)
		}
	}
	if _, ok := te.Kinds.Get(recipes.CatalogKind.Name()); !ok {
		t.Fatal("no catalogs")
	}
}
