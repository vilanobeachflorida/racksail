package changeset

import (
	"context"
	"encoding/json"
	"errors"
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
		"an add-on's":         slotFor(Source{Type: "addon", Name: "mirror"}, thePage),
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
