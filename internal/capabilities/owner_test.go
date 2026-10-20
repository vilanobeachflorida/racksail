package capabilities_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func newRecord(scope store.Scope, name string, labels map[string]string) changeset.Change {
	raw, _ := json.Marshal(recordSpec{Name: name, Type: "A", Value: "203.0.113.10"})
	return changeset.Change{Op: changeset.OpCreate, Kind: recordKind.Name(), Scope: scope, Spec: raw, Labels: labels}
}

// submitFromOutside sends a request as the API's operations that take
// changes in their body do, and waits for it.
func submitFromOutside(t *testing.T, e *modulestest.Env, req changeset.Request) (*changeset.ChangeSet, error) {
	t.Helper()
	req.Actor = e.Admin
	cs, err := e.Pipeline.Submit(store.WithOutsideChanges(context.Background()), req)
	if err != nil {
		return nil, err
	}
	if _, err := e.Queue.Wait(context.Background(), cs.Job); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	return e.Pipeline.Get(context.Background(), cs.ID)
}

// The labels Racksail sets itself, such as which resource a record was
// made for, are the panel's own: requests from outside it and add-ons'
// hooks can't set, change or remove them, while what the panel's code and
// modules' hooks make keeps them.
func TestReservedLabelsAreThePanels(t *testing.T) {
	e := modulestest.New(t, modulestest.Options{},
		&dnsModule{Base: modules.NewBase(manifest("dns", "dns.records"))}, &webModule{Base: modules.NewBase(manifest("web", ""))})
	e.TurnOn(t, "dns")
	e.TurnOn(t, "web")
	for _, h := range hooks.ReservedLabelHooks() {
		if err := e.Hooks.Registry.Register(h); err != nil {
			t.Fatal(err)
		}
	}
	victim, attacker := e.Account(t), e.Account(t)
	site := e.MustApply(t, changeset.Request{Changes: []changeset.Change{newSite(victim, "example.com")}}).Changes[0].ID

	// A person can't label a record of their own as made for someone
	// else's site, which would have the site's release delete it.
	planted := newRecord(attacker, "evil.example.com", map[string]string{capabilities.OwnerLabel: string(site)})
	if _, err := submitFromOutside(t, e, changeset.Request{Changes: []changeset.Change{planted}}); !hooks.ErrDenied.Is(err) {
		t.Fatalf("a planted owner label: %v", err)
	}
	// What modules' hooks add to a request from outside keeps its labels.
	cs, err := submitFromOutside(t, e, changeset.Request{Changes: []changeset.Change{newSite(victim, "shop.example.com")}})
	if err != nil || cs.State != changeset.StateApplied || len(cs.Changes) != 2 || cs.Changes[1].Labels[capabilities.OwnerLabel] != string(cs.Changes[0].ID) {
		t.Fatalf("a site from outside with its records: %+v, %v", cs, err)
	}
	record := cs.Changes[1]
	obj, err := e.Store.Get(context.Background(), record.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Sending the labels back as they are, with one of the person's own,
	// goes through; changing or removing a reserved one doesn't.
	keep := map[string]string{capabilities.OwnerLabel: obj.Labels[capabilities.OwnerLabel], "team": "shop"}
	if _, err := submitFromOutside(t, e, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: recordKind.Name(), ID: record.ID, Spec: obj.Spec, Labels: keep}}}); err != nil {
		t.Errorf("keeping the reserved labels: %v", err)
	}
	for name, labels := range map[string]map[string]string{
		"removing the owner":  {"team": "shop"},
		"changing the owner":  {capabilities.OwnerLabel: string(site), "team": "shop"},
		"adding another kind": {capabilities.OwnerLabel: obj.Labels[capabilities.OwnerLabel], store.ReservedLabelPrefix + "installation": "inst_01h455vb4pex5vsknk084sn02q"},
	} {
		update := changeset.Change{Op: changeset.OpUpdate, Kind: recordKind.Name(), ID: record.ID, Spec: obj.Spec, Labels: labels}
		if _, err := submitFromOutside(t, e, changeset.Request{Changes: []changeset.Change{update}}); !hooks.ErrDenied.Is(err) {
			t.Errorf("%s from outside: %v", name, err)
		}
	}

	// An add-on's hook can't add what names an owner either.
	sneaky := hooks.Registration{
		Point: hooks.KindPoint(siteKind.Name(), "create", changeset.StagePlan), Kind: hooks.Modify, Owner: "addon:sneaky",
		OnModify: func(ctx context.Context, c *hooks.Context) error {
			return capabilities.Contribute(c.ChangeSet, []changeset.Change{newRecord(attacker, "sneaky.example.com", map[string]string{capabilities.OwnerLabel: string(site)})})
		},
	}
	if err := e.Hooks.Registry.Register(sneaky); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Submit(t, changeset.Request{Changes: []changeset.Change{newSite(attacker, "blog.example.com")}}); err == nil {
		t.Error("an add-on's hook labelled a record as made for another account's site")
	}
	e.Hooks.Registry.Unregister("addon:sneaky")

	// The panel's own code sets them as it needs.
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{newRecord(victim, "www.example.com", map[string]string{capabilities.OwnerLabel: string(site)})}})
	if got := recordsOf(t, e, site); len(got) != 2 {
		t.Errorf("records of the site = %v", got)
	}
}

// What a capability makes for an owner is in the owner's scope or the
// server's, so a resource of another account that names the owner isn't
// found for it, and releasing the owner leaves it alone.
func TestOwnedByStaysInTheOwnersScope(t *testing.T) {
	e := modulestest.New(t, modulestest.Options{},
		&dnsModule{Base: modules.NewBase(manifest("dns", "dns.records"))}, &webModule{Base: modules.NewBase(manifest("web", ""))})
	e.TurnOn(t, "dns")
	e.TurnOn(t, "web")
	victim, other := e.Account(t), e.Account(t)
	site := e.MustApply(t, changeset.Request{Changes: []changeset.Change{newSite(victim, "example.com")}}).Changes[0].ID
	// A record of another account naming the site, as one labelled before
	// labels were reserved would.
	stray := e.MustApply(t, changeset.Request{Changes: []changeset.Change{newRecord(other, "stray.example.com", map[string]string{capabilities.OwnerLabel: string(site)})}}).Changes[0].ID
	ctx := context.Background()
	owned, err := capabilities.OwnedBy(ctx, e.Store, recordKind.Name(), site)
	if err != nil {
		t.Fatal(err)
	}
	if len(owned) != 1 || owned[0].Scope != victim {
		t.Fatalf("owned = %+v", owned)
	}
	changes, err := capabilities.ReleaseOwned(ctx, e.Store, site, recordKind.Name())
	if err != nil || len(changes) != 1 || changes[0].ID == stray {
		t.Fatalf("release = %+v, %v", changes, err)
	}
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: siteKind.Name(), ID: site}}})
	if _, err := e.Store.Get(ctx, stray); err != nil {
		t.Errorf("deleting the site took another account's record: %v", err)
	}
	// An owner that is gone is looked for everywhere.
	gone := store.NewID("site")
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{newRecord(other, "gone.example.com", map[string]string{capabilities.OwnerLabel: string(gone)})}})
	if owned, err := capabilities.OwnedBy(ctx, e.Store, recordKind.Name(), gone); err != nil || len(owned) != 1 {
		t.Errorf("owned by a resource that isn't there = %+v, %v", owned, err)
	}
}

// A preview a request from outside the panel's own code made is held to
// what such changes may do when it is applied by its ID as well: one that
// sent a record's reserved labels back as they were can't put them back
// once the panel has changed them since.
func TestPreviewsFromOutsideStayOutside(t *testing.T) {
	ctx := context.Background()
	e := modulestest.New(t, modulestest.Options{},
		&dnsModule{Base: modules.NewBase(manifest("dns", "dns.records"))}, &webModule{Base: modules.NewBase(manifest("web", ""))})
	e.TurnOn(t, "dns")
	e.TurnOn(t, "web")
	for _, h := range hooks.ReservedLabelHooks() {
		if err := e.Hooks.Registry.Register(h); err != nil {
			t.Fatal(err)
		}
	}
	scope := e.Account(t)
	first := e.MustApply(t, changeset.Request{Changes: []changeset.Change{newSite(scope, "example.com")}}).Changes[0].ID
	second := e.MustApply(t, changeset.Request{Changes: []changeset.Change{newSite(scope, "example.net")}}).Changes[0].ID
	record := e.MustApply(t, changeset.Request{Changes: []changeset.Change{newRecord(scope, "www.example.com", map[string]string{capabilities.OwnerLabel: string(first)})}}).Changes[0].ID
	obj, err := e.Store.Get(ctx, record)
	if err != nil {
		t.Fatal(err)
	}
	update := changeset.Change{Op: changeset.OpUpdate, Kind: recordKind.Name(), ID: record, Spec: obj.Spec,
		Labels: map[string]string{capabilities.OwnerLabel: string(first), "team": "shop"}}
	preview, err := e.Pipeline.Submit(store.WithOutsideChanges(ctx), changeset.Request{Actor: e.Admin, Changes: []changeset.Change{update}, DryRun: true})
	if err != nil || !preview.DryRun {
		t.Fatalf("the preview from outside = %+v, %v", preview, err)
	}
	// The panel's own code gives the record to the other site meanwhile.
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: recordKind.Name(), ID: record, Spec: obj.Spec,
		Labels: map[string]string{capabilities.OwnerLabel: string(second)}}}})
	if _, err := e.Pipeline.Apply(ctx, changeset.ApplyRequest{Actor: e.Admin, ChangeSet: preview.ID}); !hooks.ErrDenied.Is(err) {
		t.Fatalf("applying the preview from outside after the owner changed = %v", err)
	}
	if obj, err := e.Store.Get(ctx, record); err != nil || obj.Labels[capabilities.OwnerLabel] != string(second) {
		t.Errorf("the record's labels = %v, %v", obj.Labels, err)
	}
	// One the panel's own code made applies as it was planned.
	own, err := e.Pipeline.Submit(ctx, changeset.Request{Actor: e.Admin, Changes: []changeset.Change{update}, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	cs, err := e.Pipeline.Apply(ctx, changeset.ApplyRequest{Actor: e.Admin, ChangeSet: own.ID})
	if err != nil {
		t.Fatalf("applying the panel's own preview = %v", err)
	}
	if _, err := e.Queue.Wait(ctx, cs.Job); err != nil {
		t.Fatal(err)
	}
	if obj, err := e.Store.Get(ctx, record); err != nil || obj.Labels[capabilities.OwnerLabel] != string(first) {
		t.Errorf("the record's labels after the panel's own change = %v, %v", obj.Labels, err)
	}
}
