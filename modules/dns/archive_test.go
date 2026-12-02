package dns

import (
	"context"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// heldZone is what a backup keeps of a zone as an account's manifest has
// it: the zone's item, and every resource of the account with its
// settings and the labels anyone may set.
func heldZone(t *testing.T, e *modulestest.Env, a *archive, zone store.ID) capabilities.ArchiveRestore {
	t.Helper()
	ctx := context.Background()
	res, err := e.Store.Get(ctx, zone)
	if err != nil {
		t.Fatal(err)
	}
	exp, err := a.Export(ctx, e.Store, res, "/var/lib/racksail/archive")
	if err != nil || len(exp.Items) != 1 {
		t.Fatalf("the export: %+v %v", exp, err)
	}
	req := capabilities.ArchiveRestore{Item: exp.Items[0], Resources: map[store.ID]capabilities.ArchivedResource{
		zone: {Kind: Zone.Name(), ID: zone, Spec: res.Spec},
	}}
	recs, err := zoneRecords(ctx, e.Store, zone)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		raw, err := e.Store.Get(ctx, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		req.Resources[r.ID] = capabilities.ArchivedResource{Kind: Record.Name(), ID: r.ID, Labels: store.UnreservedLabels(r.Labels), Spec: raw.Spec}
	}
	return req
}

// restoreZone asks for the changes that put a zone's records back as a
// backup has them, with the zone as it is now.
func restoreZone(t *testing.T, e *modulestest.Env, a *archive, held capabilities.ArchiveRestore, replace bool) []changeset.Change {
	t.Helper()
	ctx := context.Background()
	res, err := e.Store.Get(ctx, held.Item.Resource)
	if err != nil {
		t.Fatal(err)
	}
	held.Resource, held.Replace = res, replace
	changes, err := a.Restore(ctx, e.Store, held)
	if err != nil {
		t.Fatal(err)
	}
	return changes
}

// zoneHas lists a zone's records as name, type and value, those kept for
// others marked with their owner.
func zoneHas(t *testing.T, e *modulestest.Env, zone store.ID) []string {
	t.Helper()
	recs, err := zoneRecords(context.Background(), e.Store, zone)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range recs {
		s := r.Spec.Name + " " + string(r.Spec.Type) + " " + r.Spec.Value
		if owner := r.Labels[capabilities.OwnerLabel]; owner != "" {
			s += " (kept)"
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

// Restoring a zone that is still there brings its records back as the
// backup has them: those deleted since come back and, with replace, those
// changed are set back and those added since go. Records other modules
// keep are theirs, and one that would clash with them stays out.
func TestArchiveRestoresRecords(t *testing.T) {
	e, m := newEnv(t, nil)
	scope := e.Account(t)
	zc := zoneChange(t, scope, ZoneSpec{Name: "example.com", Empty: true})
	owned := recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "shop", Type: TypeA, Value: "203.0.113.80"})
	owned.Labels = map[string]string{capabilities.OwnerLabel: string(store.NewID("site"))}
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{zc, owned,
		recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "@", Type: TypeA, Value: "203.0.113.10"}),
		recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "www", Type: TypeCNAME, Value: "example.com", Comment: "the shop's name"}),
		recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "@", Type: TypeTXT, Value: "v=spf1 -all"}),
	}})
	a := &archive{m: m}
	held := heldZone(t, e, a, zc.ID)
	backedUp := zoneHas(t, e, zc.ID)

	// Someone deletes www, changes the zone's address and adds a record,
	// and a site keeps a record of its own at a new name.
	recs, err := zoneRecords(context.Background(), e.Store, zc.ID)
	if err != nil {
		t.Fatal(err)
	}
	var changes []changeset.Change
	for _, r := range recs {
		switch {
		case r.Spec.Name == "www":
			changes = append(changes, changeset.Change{Op: changeset.OpDelete, Kind: Record.Name(), ID: r.ID})
		case r.Spec.Name == Apex && r.Spec.Type == TypeA:
			spec := r.Spec
			spec.Value = "198.51.100.99"
			changes = append(changes, changeset.Change{Op: changeset.OpUpdate, Kind: Record.Name(), ID: r.ID, Scope: scope, Spec: modulestest.JSON(t, spec)})
		}
	}
	blog := recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "blog", Type: TypeA, Value: "203.0.113.81"})
	blog.Labels = map[string]string{capabilities.OwnerLabel: string(store.NewID("site"))}
	changes = append(changes, blog, recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "new", Type: TypeA, Value: "192.0.2.1"}))
	e.MustApply(t, changeset.Request{Title: "Edit example.com", Changes: changes})

	// Without replace only what is missing comes back.
	missing := restoreZone(t, e, a, held, false)
	if len(missing) != 1 || missing[0].Op != changeset.OpCreate {
		t.Fatalf("the changes without replace: %+v", missing)
	}
	e.MustApply(t, changeset.Request{Title: "Restore example.com", Changes: missing})
	want := []string{"@ A 198.51.100.99", "@ TXT v=spf1 -all", "blog A 203.0.113.81 (kept)", "new A 192.0.2.1", "shop A 203.0.113.80 (kept)", "www CNAME example.com"}
	if got := zoneHas(t, e, zc.ID); !slices.Equal(got, want) {
		t.Errorf("after a restore without replace the zone has %q, not %q", got, want)
	}
	if again := restoreZone(t, e, a, held, false); len(again) != 0 {
		t.Errorf("a second restore without replace: %+v", again)
	}

	// With replace the records people added are the backup's again, and
	// the site's record stays.
	e.MustApply(t, changeset.Request{Title: "Restore example.com", Changes: restoreZone(t, e, a, held, true)})
	want = append(slices.Clone(backedUp), "blog A 203.0.113.81 (kept)")
	slices.Sort(want)
	if got := zoneHas(t, e, zc.ID); !slices.Equal(got, want) {
		t.Errorf("after a restore with replace the zone has %q, not %q", got, want)
	}
	for _, r := range mustRecords(t, e, zc.ID) {
		if r.Spec.Name == "www" && r.Spec.Comment != "the shop's name" {
			t.Errorf("www came back without its comment: %+v", r.Spec)
		}
	}
	if again := restoreZone(t, e, a, held, true); len(again) != 0 {
		t.Errorf("a second restore with replace: %+v", again)
	}

	// A record that would clash with one a site keeps now stays out.
	var www store.ID
	for _, r := range mustRecords(t, e, zc.ID) {
		if r.Spec.Name == "www" {
			www = r.ID
		}
	}
	site := recordChange(t, scope, RecordSpec{Zone: zc.ID, Name: "www", Type: TypeA, Value: "203.0.113.82"})
	site.Labels = map[string]string{capabilities.OwnerLabel: string(store.NewID("site"))}
	e.MustApply(t, changeset.Request{Title: "Give www to a site", Changes: []changeset.Change{
		{Op: changeset.OpDelete, Kind: Record.Name(), ID: www}, site,
	}})
	if clashing := restoreZone(t, e, a, held, true); len(clashing) != 0 {
		t.Errorf("a record clashing with a site's came back: %+v", clashing)
	}
}

func mustRecords(t *testing.T, e *modulestest.Env, zone store.ID) []*store.Object[RecordSpec, RecordStatus] {
	t.Helper()
	recs, err := zoneRecords(context.Background(), e.Store, zone)
	if err != nil {
		t.Fatal(err)
	}
	return recs
}
