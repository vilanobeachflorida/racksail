package changeset

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// slotSpec is what a capability keeps on the server for a page, as the
// network module keeps an app's firewall openings.
type slotSpec struct {
	For  store.ID `json:"for"`
	Port int      `json:"port"`
}

var slotKind = store.Define[slotSpec, pageStatus](store.KindInfo{
	Name: "test.slot", Prefix: "slot", Scope: store.ScopeServer, Title: "Slot", Plural: "slots",
	Description: "What a capability keeps on the server for a page, for pipeline tests.",
}).WithOwners(func(obj, old *store.Object[slotSpec, pageStatus]) ([]store.ID, bool) {
	if obj.Spec.For == "" || (old != nil && old.Spec.For != obj.Spec.For) {
		return nil, false
	}
	return []store.ID{obj.Spec.For}, true
})

func slotsOf(t *testing.T, e *env) []*store.Object[slotSpec, pageStatus] {
	t.Helper()
	list, _, err := slotKind.List(context.Background(), e.store, store.Query{})
	if err != nil {
		t.Fatal(err)
	}
	var out []*store.Object[slotSpec, pageStatus]
	for _, s := range list {
		if !s.Deleted() {
			out = append(out, s)
		}
	}
	return out
}

// A module's hook may add what a capability keeps on the server for the
// resources someone changes, which their own grants don't reach; nothing
// else gets that far, and undoing the change takes it back.
func TestChangesMadeForOwners(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, Retention{}, nil)
	if err := e.kinds.Register(slotKind); err != nil {
		t.Fatal(err)
	}
	module := Source{Type: "module", Name: "slots", Hook: "test.page.create.plan"}
	slotFor := func(source Source, owner func(cs *ChangeSet, page int) store.ID) func(cs *ChangeSet, changes []int) {
		return func(cs *ChangeSet, changes []int) {
			for _, i := range changes {
				if cs.Changes[i].Op != OpCreate {
					continue
				}
				raw, _ := json.Marshal(slotSpec{For: owner(cs, i), Port: 8080})
				cs.Changes = append(cs.Changes, ResourceChange{Op: OpCreate, Kind: slotKind.Name(), Scope: store.ServerScope(), After: raw, Source: source})
			}
		}
	}
	thePage := func(cs *ChangeSet, i int) store.ID { return cs.Changes[i].ID }
	request := func(path string) Request {
		return Request{Actor: e.owner, Changes: []Change{e.createPage(pageSpec{Path: path, Content: "x"})}}
	}

	// Asked for directly, a slot is refused: it is the server's.
	raw, _ := json.Marshal(slotSpec{For: "page_x", Port: 1})
	direct := Request{Actor: e.owner, Changes: []Change{{Op: OpCreate, Kind: slotKind.Name(), Scope: store.ServerScope(), Spec: raw}}}
	if _, err := e.engine.Submit(ctx, direct); !errors.Is(err, i18n.ErrForbidden) {
		t.Errorf("asking for a slot = %v", err)
	}

	e.hooks.rewrite = slotFor(module, thePage)
	made := e.wait(t, mustSubmit(t, e.engine, request("home.html")))
	if made.State != StateApplied || len(made.Changes) != 2 || made.Changes[1].Source != module {
		t.Fatalf("the page with its slot = %+v", made)
	}
	if slots := slotsOf(t, e); len(slots) != 1 || slots[0].Spec.For != made.Changes[0].ID {
		t.Errorf("slots = %+v", slots)
	}

	// The same from an add-on is refused, and so is a slot for a page the
	// request doesn't change.
	theirs := made.Changes[0].ID
	for name, rewrite := range map[string]func(cs *ChangeSet, changes []int){
		"an add-on's":        slotFor(Source{Type: "addon", Name: "mirror"}, thePage),
		"another resource's": slotFor(module, func(*ChangeSet, int) store.ID { return theirs }),
	} {
		e.hooks.rewrite = rewrite
		if _, err := e.engine.Submit(ctx, request(name+".html")); !errors.Is(err, ErrContributionDenied) || !errors.Is(err, i18n.ErrForbidden) {
			t.Errorf("%s slot = %v", name, err)
		}
	}
	records, _, _ := e.bus.QueryAudit(ctx, events.Query{Types: []string{"test.slot.create"}})
	if len(records) == 0 || records[0].Outcome != events.OutcomeDenied {
		t.Errorf("the refusals are audited: %+v", records)
	}

	// A hook can't move what was made for one resource to another.
	e.hooks.rewrite = func(cs *ChangeSet, changes []int) {
		slot := slotsOf(t, e)[0]
		raw, _ := json.Marshal(slotSpec{For: cs.Changes[changes[0]].ID, Port: 8080})
		cs.Changes = append(cs.Changes, ResourceChange{Op: OpUpdate, Kind: slotKind.Name(), ID: slot.ID, After: raw, Source: module})
	}
	if _, err := e.engine.Submit(ctx, request("moved.html")); !errors.Is(err, ErrContributionDenied) {
		t.Errorf("moving a slot = %v", err)
	}

	// Undoing the change takes the slot back with the page, and undoing
	// the undo puts it back.
	e.hooks.rewrite = func(*ChangeSet, []int) {}
	undo, err := e.engine.Undo(ctx, UndoRequest{Actor: e.owner, ChangeSet: made.ID})
	if err != nil {
		t.Fatal(err)
	}
	if undo = e.wait(t, undo); undo.State != StateApplied || len(slotsOf(t, e)) != 0 {
		t.Fatalf("the undo = %+v, slots %+v", undo, slotsOf(t, e))
	}
	redo, err := e.engine.Undo(ctx, UndoRequest{Actor: e.owner, ChangeSet: undo.ID})
	if err != nil {
		t.Fatal(err)
	}
	if redo = e.wait(t, redo); redo.State != StateApplied || len(slotsOf(t, e)) != 1 {
		t.Errorf("undoing the undo = %+v", redo)
	}

	// Someone else, whose grants reach neither, can undo nothing of it.
	stranger := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: store.AccountScope(e.account(t))}}}
	if _, err := e.engine.Undo(ctx, UndoRequest{Actor: stranger, ChangeSet: redo.ID}); err == nil {
		t.Error("someone else undid it")
	}
}

// hostKind is something of the server's own that some people may change.
var hostKind = store.Define[labelSpec, store.Status](store.KindInfo{
	Name: "test.host", Prefix: "host", Scope: store.ScopeServer, Title: "Host", Plural: "hosts",
	Description: "Something of the server's own, for the checks of what is made for others.",
})

// What a module's hook makes for others never reaches anything the actor
// couldn't change: another account's resources and what was made for them,
// the server's own resources, or what an undo brings back that nobody made
// for anyone.
func TestChangesMadeForOwnersReachNothingElse(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, Retention{}, nil)
	for _, k := range []store.Kind{slotKind, hostKind} {
		if err := e.kinds.Register(k); err != nil {
			t.Fatal(err)
		}
	}
	admin := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}}
	module := Source{Type: "module", Name: "slots", Hook: "test.page.create.plan"}
	denied := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, i18n.ErrForbidden) {
			t.Errorf("%s = %v, want it refused", name, err)
		}
	}
	slot := func(op Op, id, owner store.ID, port int) ResourceChange {
		raw, _ := json.Marshal(slotSpec{For: owner, Port: port})
		return ResourceChange{Op: op, Kind: slotKind.Name(), ID: id, Scope: store.ServerScope(), After: raw, Source: module}
	}
	adding := func(changes ...ResourceChange) func(cs *ChangeSet, _ []int) {
		return func(cs *ChangeSet, _ []int) { cs.Changes = append(cs.Changes, changes...) }
	}
	ownPage := func(path string) Request {
		return Request{Actor: e.owner, Changes: []Change{e.createPage(pageSpec{Path: path, Content: "x"})}}
	}

	// Another account's page, with the slot a module's hook made for it
	// when its own people made it.
	other := e.account(t)
	theirs := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: store.AccountScope(other)}}}
	e.hooks.rewrite = func(cs *ChangeSet, changes []int) {
		cs.Changes = append(cs.Changes, slot(OpCreate, "", cs.Changes[changes[0]].ID, 3000))
	}
	raw, _ := json.Marshal(pageSpec{Path: "theirs.html", Content: "x"})
	made := e.wait(t, mustSubmit(t, e.engine, Request{Actor: theirs, Changes: []Change{{Op: OpCreate, Kind: "test.page", Scope: store.AccountScope(other), Spec: raw}}}))
	if made.State != StateApplied || len(made.Changes) != 2 {
		t.Fatalf("the other account's page and slot = %+v", made)
	}
	theirPage, theirSlot := made.Changes[0].ID, made.Changes[1].ID

	// Changing one's own page doesn't let a hook make, change or remove
	// what is the other account's.
	for name, change := range map[string]ResourceChange{
		"a slot for their page":   slot(OpCreate, "", theirPage, 3001),
		"their slot changed":      slot(OpUpdate, theirSlot, theirPage, 22),
		"their slot taken over":   slot(OpUpdate, theirSlot, "", 3000),
		"their slot removed":      {Op: OpDelete, Kind: slotKind.Name(), ID: theirSlot, Source: module},
		"a slot for nothing real": slot(OpCreate, "", store.NewID("page"), 3002),
	} {
		e.hooks.rewrite = adding(change)
		_, err := e.engine.Submit(ctx, ownPage(strings.ReplaceAll(name, " ", "-")+".html"))
		denied(name, err)
	}
	if slots := slotsOf(t, e); len(slots) != 1 || slots[0].Spec.Port != 3000 || slots[0].Spec.For != theirPage {
		t.Errorf("their slot = %+v", slots)
	}

	// Someone who may change one of the server's own resources gets
	// nothing made on the server for it: that is the server's to make.
	hosts := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Grants: []auth.Grant{{
		Role: auth.RoleCollaborator, Scope: store.ServerScope(), Permissions: []auth.Permission{"test.host.create", "test.host.read"},
	}}}
	host := Change{Op: OpCreate, Kind: hostKind.Name(), Scope: store.ServerScope(), Spec: json.RawMessage(`{"name":"edge"}`)}
	e.hooks.rewrite = func(*ChangeSet, []int) {}
	if _, err := e.engine.Submit(ctx, Request{Actor: hosts, DryRun: true, Changes: []Change{host}}); err != nil {
		t.Fatalf("a host on its own: %v", err)
	}
	e.hooks.rewrite = func(cs *ChangeSet, changes []int) {
		cs.Changes = append(cs.Changes, slot(OpCreate, "", cs.Changes[changes[0]].ID, 8080))
	}
	_, err := e.engine.Submit(ctx, Request{Actor: hosts, DryRun: true, Changes: []Change{host}})
	denied("a slot for a server's resource", err)

	// A reseller's own resource is one things may be made for.
	rsl := store.NewID("rsl")
	e.hooks.rewrite = func(*ChangeSet, []int) {}
	e.wait(t, mustSubmit(t, e.engine, Request{Actor: admin, Changes: []Change{{Op: OpCreate, Kind: "test.reseller", ID: rsl, Scope: store.ResellerScope(rsl), Spec: json.RawMessage(`{"name":"Resold"}`)}}}))
	reseller := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Grants: []auth.Grant{{Role: auth.RoleReseller, Scope: store.ResellerScope(rsl)}}}
	e.hooks.rewrite = func(cs *ChangeSet, changes []int) {
		cs.Changes = append(cs.Changes, slot(OpCreate, "", cs.Changes[changes[0]].ID, 9000))
	}
	offer := Change{Op: OpCreate, Kind: "test.offer", Scope: store.ResellerScope(rsl), Spec: json.RawMessage(`{"name":"hosting"}`)}
	if _, err := e.engine.Submit(ctx, Request{Actor: reseller, DryRun: true, Changes: []Change{offer}}); err != nil {
		t.Errorf("a slot for a reseller's offer: %v", err)
	}

	// What an admin asked for by hand, undone and then undone again by
	// the account, comes back only with the admin's grants: nobody's hook
	// made it for the page.
	e.hooks.rewrite = func(*ChangeSet, []int) {}
	page := e.createPage(pageSpec{Path: "by-hand.html", Content: "x"})
	page.ID = store.NewID("page")
	raw, _ = json.Marshal(slotSpec{For: page.ID, Port: 7000})
	byHand := e.wait(t, mustSubmit(t, e.engine, Request{Actor: admin, Changes: []Change{page, {Op: OpCreate, Kind: slotKind.Name(), Scope: store.ServerScope(), Spec: raw}}}))
	undo, err := e.engine.Undo(ctx, UndoRequest{Actor: admin, ChangeSet: byHand.ID})
	if err != nil {
		t.Fatal(err)
	}
	undo = e.wait(t, undo)
	if _, err := e.engine.Undo(ctx, UndoRequest{Actor: e.owner, ChangeSet: undo.ID}); err == nil {
		t.Error("the account brought back a slot an admin made by hand")
	}
	if _, err := e.engine.Undo(ctx, UndoRequest{Actor: admin, ChangeSet: undo.ID}); err != nil {
		t.Errorf("the admin bringing it back: %v", err)
	}
}
