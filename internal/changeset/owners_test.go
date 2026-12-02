package changeset

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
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
}).WithValidator(func(ctx context.Context, obj, old *store.Object[slotSpec, pageStatus]) error {
	if obj.Spec.Port < 1 || obj.Spec.Port > 65535 {
		return i18n.Invalid(i18n.Field("spec.port", i18n.ErrBadValue, "reason", "use a port from 1 to 65535"))
	}
	return nil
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

// validatedPoints returns the validate points the hooks were asked about
// since the last call, and forgets them.
func validatedPoints(e *env) []string {
	e.hooks.mu.Lock()
	defer e.hooks.mu.Unlock()
	out := e.hooks.validate
	e.hooks.validate = nil
	return out
}

// denied reports whether the audit log has a refusal of an action to the
// actor, of the resource when subject isn't empty.
func denied(t *testing.T, e *env, actor *auth.Actor, action string, subject store.ID) bool {
	t.Helper()
	records, _, err := e.bus.QueryAudit(context.Background(), events.Query{Types: []string{action}, Actor: actor.ID, Outcome: events.OutcomeDenied, Subject: subject})
	if err != nil {
		t.Fatal(err)
	}
	return len(records) > 0
}

// A change made for owners the actor doesn't change with their own grants
// is refused where the authorizer refused it, as every change the actor's
// grants don't allow is: nothing else runs for it first, not its kind's
// validation, not the validate hooks, not the changes after it, so what
// it would have run into never answers in place of the refusal, and the
// refusal is what the audit log keeps.
func TestChangesForOthersAreRefusedOnTheSpot(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, Retention{}, nil)
	if err := e.kinds.Register(slotKind); err != nil {
		t.Fatal(err)
	}
	module := Source{Type: "module", Name: "slots", Hook: "test.page.create.plan"}
	other := e.account(t)
	theirs := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: store.AccountScope(other)}}}
	e.hooks.rewrite = func(cs *ChangeSet, changes []int) {
		raw, _ := json.Marshal(slotSpec{For: cs.Changes[changes[0]].ID, Port: 3000})
		cs.Changes = append(cs.Changes, ResourceChange{Op: OpCreate, Kind: slotKind.Name(), Scope: store.ServerScope(), After: raw, Source: module})
	}
	raw, _ := json.Marshal(pageSpec{Path: "theirs.html", Content: "x"})
	made := e.wait(t, mustSubmit(t, e.engine, Request{Actor: theirs, Changes: []Change{{Op: OpCreate, Kind: "test.page", Scope: store.AccountScope(other), Spec: raw}}}))
	if made.State != StateApplied || len(made.Changes) != 2 {
		t.Fatalf("the other account's page and its slot = %+v", made)
	}
	theirPage, theirSlot := made.Changes[0].ID, made.Changes[1].ID
	slotFor := func(owner store.ID, port int) ResourceChange {
		raw, _ := json.Marshal(slotSpec{For: owner, Port: port})
		return ResourceChange{Op: OpCreate, Kind: slotKind.Name(), Scope: store.ServerScope(), After: raw, Source: module}
	}
	ownPage := func(path string) Request {
		return Request{Actor: e.owner, Changes: []Change{e.createPage(pageSpec{Path: path, Content: "x"})}}
	}

	for name, added := range map[string][]ResourceChange{
		// Its own settings aren't valid, which validation would say.
		"a slot that isn't valid": {slotFor(theirPage, 0)},
		// The validate hooks would be asked about it.
		"a slot": {slotFor(theirPage, 3001)},
		// A change after it isn't valid, which would answer first.
		"a slot before a page that isn't valid": {slotFor(theirPage, 3002), {Op: OpCreate, Kind: "test.page", Scope: store.AccountScope(e.acct), After: json.RawMessage(`{"content":"no path"}`), Source: module}},
	} {
		t.Run(name, func(t *testing.T) {
			e.hooks.rewrite = func(cs *ChangeSet, _ []int) { cs.Changes = append(cs.Changes, added...) }
			validatedPoints(e)
			_, err := e.engine.Submit(ctx, ownPage(strings.ReplaceAll(name, " ", "-")+".html"))
			if !errors.Is(err, ErrContributionDenied) || !errors.Is(err, i18n.ErrForbidden) {
				t.Fatalf("answer = %v, want the slot refused", err)
			}
			if points := validatedPoints(e); slices.Contains(points, "test.slot.create.validate") {
				t.Errorf("the validate hooks were asked about the refused slot: %v", points)
			}
			if !denied(t, e, e.owner, "test.slot.create", "") {
				t.Error("the audit log doesn't have the refusal")
			}
		})
	}

	// Undoing the other account's change set reverts the slot first, which
	// was made for a page the undo can't change: the slot's revert is
	// refused, as the page's would be.
	e.hooks.rewrite = func(*ChangeSet, []int) {}
	validatedPoints(e)
	_, err := e.engine.Undo(ctx, UndoRequest{Actor: e.owner, ChangeSet: made.ID})
	var refusal *i18n.Error
	if !errors.As(err, &refusal) || !store.ErrNotFound.Is(err) || refusal.Params["what"] != string(theirSlot) {
		t.Fatalf("undoing the other account's change set = %v, want its slot refused as not found", err)
	}
	if points := validatedPoints(e); len(points) != 0 {
		t.Errorf("the validate hooks were asked about the refused undo: %v", points)
	}
	if !denied(t, e, e.owner, "test.slot.delete", theirSlot) {
		t.Error("the audit log doesn't have the undo's refusal")
	}
	if slots := slotsOf(t, e); len(slots) != 1 || slots[0].ID != theirSlot {
		t.Errorf("slots = %+v", slots)
	}
}

// A change made for owners stands whichever change of the change set
// changes them, before it or after it: what a hook adds for a resource it
// adds too, and what an undo reverts before the resources it was made for.
func TestChangesForOthersLookAhead(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, Retention{}, nil)
	if err := e.kinds.Register(slotKind); err != nil {
		t.Fatal(err)
	}
	module := Source{Type: "module", Name: "slots", Hook: "test.page.create.plan"}
	page := store.NewID("page")
	e.hooks.rewrite = func(cs *ChangeSet, _ []int) {
		slot, _ := json.Marshal(slotSpec{For: page, Port: 4000})
		cs.Changes = append(cs.Changes,
			ResourceChange{Op: OpCreate, Kind: slotKind.Name(), Scope: store.ServerScope(), After: slot, Source: module},
			ResourceChange{Op: OpCreate, Kind: "test.page", ID: page, Scope: store.AccountScope(e.acct), After: json.RawMessage(`{"path":"made.html","content":"x"}`), Source: module},
		)
	}
	made := e.wait(t, mustSubmit(t, e.engine, Request{Actor: e.owner, Changes: []Change{e.createPage(pageSpec{Path: "asked.html", Content: "x"})}}))
	if made.State != StateApplied || len(made.Changes) != 3 {
		t.Fatalf("the slot for the page added after it = %+v", made)
	}
	if slots := slotsOf(t, e); len(slots) != 1 || slots[0].Spec.For != page {
		t.Fatalf("slots = %+v", slots)
	}
	e.hooks.rewrite = func(*ChangeSet, []int) {}
	undo, err := e.engine.Undo(ctx, UndoRequest{Actor: e.owner, ChangeSet: made.ID})
	if err != nil {
		t.Fatal(err)
	}
	if undo = e.wait(t, undo); undo.State != StateApplied || len(slotsOf(t, e)) != 0 {
		t.Fatalf("the undo = %+v, slots %+v", undo, slotsOf(t, e))
	}
}

// Every change the actor's own grants don't allow that isn't made for
// others is refused where it was before changes could be: in the request,
// added by a hook, in an undo or in applying a preview, nothing runs for
// it after the authorizer refused it, and the audit log keeps the refusal.
func TestRefusalsStayWhereTheyWere(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, Retention{}, nil)
	for _, k := range []store.Kind{slotKind, hostKind} {
		if err := e.kinds.Register(k); err != nil {
			t.Fatal(err)
		}
	}
	admin := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}}
	module := Source{Type: "module", Name: "slots", Hook: "test.page.create.plan"}
	e.hooks.rewrite = func(*ChangeSet, []int) {}
	ownPage := e.wait(t, mustSubmit(t, e.engine, Request{Actor: e.owner, Changes: []Change{e.createPage(pageSpec{Path: "own.html", Content: "x"})}})).Changes[0].ID
	other := e.account(t)
	raw, _ := json.Marshal(pageSpec{Path: "theirs.html", Content: "x"})
	theirPage := e.wait(t, mustSubmit(t, e.engine, Request{Actor: admin, Changes: []Change{{Op: OpCreate, Kind: "test.page", Scope: store.AccountScope(other), Spec: raw}}})).Changes[0].ID
	host := e.wait(t, mustSubmit(t, e.engine, Request{Actor: admin, Changes: []Change{{Op: OpCreate, Kind: hostKind.Name(), Scope: store.ServerScope(), Spec: json.RawMessage(`{"name":"edge"}`)}}})).Changes[0].ID
	slot := func(owner store.ID, port int) json.RawMessage {
		raw, _ := json.Marshal(slotSpec{For: owner, Port: port})
		return raw
	}
	// A slot an admin made by hand for the account's page, which the
	// account can neither take back by undoing nor move.
	byHand := e.wait(t, mustSubmit(t, e.engine, Request{Actor: admin, Changes: []Change{{Op: OpCreate, Kind: slotKind.Name(), Scope: store.ServerScope(), Spec: slot(ownPage, 5000)}}}))
	preview, err := e.engine.Submit(ctx, Request{Actor: e.owner, DryRun: true, Changes: []Change{e.createPage(pageSpec{Path: "previewed.html", Content: "x"})}})
	if err != nil {
		t.Fatal(err)
	}
	stranger := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: store.AccountScope(other)}}}
	adding := func(source Source, c ResourceChange) func() error {
		return func() error {
			c.Source = source
			e.hooks.rewrite = func(cs *ChangeSet, _ []int) { cs.Changes = append(cs.Changes, c) }
			defer func() { e.hooks.rewrite = func(*ChangeSet, []int) {} }()
			_, err := e.engine.Submit(ctx, Request{Actor: e.owner, Changes: []Change{e.createPage(pageSpec{Path: string(store.NewID("page")) + ".html", Content: "x"})}})
			return err
		}
	}
	asking := func(c Change) func() error {
		return func() error {
			_, err := e.engine.Submit(ctx, Request{Actor: e.owner, Changes: []Change{c}})
			return err
		}
	}
	newSlot := func(owner store.ID, port int) ResourceChange {
		return ResourceChange{Op: OpCreate, Kind: slotKind.Name(), Scope: store.ServerScope(), After: slot(owner, port)}
	}
	for _, tc := range []struct {
		name   string
		try    func() error
		actor  *auth.Actor
		action string
		answer *i18n.Def
	}{
		{"a slot asked for", asking(Change{Op: OpCreate, Kind: slotKind.Name(), Scope: store.ServerScope(), Spec: slot(ownPage, 6000)}), e.owner, "test.slot.create", i18n.ErrForbidden},
		{"the server's host changed", asking(Change{Op: OpUpdate, Kind: hostKind.Name(), ID: host, Spec: json.RawMessage(`{"name":"mine"}`)}), e.owner, "test.host.update", store.ErrNotFound},
		{"another account's page changed", asking(Change{Op: OpUpdate, Kind: "test.page", ID: theirPage, Spec: json.RawMessage(`{"path":"mine.html","content":"x"}`)}), e.owner, "test.page.update", store.ErrNotFound},
		{"an add-on's slot", adding(Source{Type: "addon", Name: "mirror"}, newSlot(ownPage, 6001)), e.owner, "test.slot.create", ErrContributionDenied},
		{"a rule's slot", adding(Source{Type: "rule", Name: "rule_1"}, newSlot(ownPage, 6002)), e.owner, "test.slot.create", ErrContributionDenied},
		{"a module's host", adding(module, ResourceChange{Op: OpCreate, Kind: hostKind.Name(), Scope: store.ServerScope(), After: json.RawMessage(`{"name":"made"}`)}), e.owner, "test.host.create", ErrContributionDenied},
		{"a module's slot for the server's host", adding(module, newSlot(host, 6003)), e.owner, "test.slot.create", ErrContributionDenied},
		{"a module's slot for another account's page", adding(module, newSlot(theirPage, 6004)), e.owner, "test.slot.create", ErrContributionDenied},
		{"a module's slot moved to another page", adding(module, ResourceChange{Op: OpUpdate, Kind: slotKind.Name(), ID: byHand.Changes[0].ID, After: slot(theirPage, 5000)}), e.owner, "test.slot.update", ErrContributionDenied},
		{"an admin's slot undone", func() error {
			_, err := e.engine.Undo(ctx, UndoRequest{Actor: e.owner, ChangeSet: byHand.ID})
			return err
		}, e.owner, "test.slot.delete", store.ErrNotFound},
		{"someone else's preview applied", func() error {
			_, err := e.engine.Apply(ctx, ApplyRequest{Actor: stranger, ChangeSet: preview.ID})
			return err
		}, stranger, "test.page.create", i18n.ErrForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			validatedPoints(e)
			err := tc.try()
			if !tc.answer.Is(err) {
				t.Fatalf("answer = %v, want %s", err, tc.answer.Code)
			}
			kind := strings.Join(strings.Split(tc.action, ".")[:2], ".")
			for _, p := range validatedPoints(e) {
				if strings.HasPrefix(p, kind+".") {
					t.Errorf("the validate hooks were asked about the refused change: %s", p)
				}
			}
			if !denied(t, e, tc.actor, tc.action, "") {
				t.Errorf("the audit log doesn't have the refusal of %s", tc.action)
			}
		})
	}
	if slots := slotsOf(t, e); len(slots) != 1 || slots[0].ID != byHand.Changes[0].ID || slots[0].Spec.For != ownPage {
		t.Errorf("slots = %+v", slots)
	}
}

// A module's hook may update a resource without changing anything of it,
// so that what it makes for that resource on the server stands, as hosting
// touches an account when a plan dedicates an address to it. Undoing the
// change set updates the resource again, as it is by then, so the revert
// of what was made for it stands too, and so does undoing the undo. An
// update that changed nothing for anything made for it is still left out.
func TestUndoTouchesWhatChangesForOthersWereMadeFor(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, Retention{}, nil)
	if err := e.kinds.Register(slotKind); err != nil {
		t.Fatal(err)
	}
	module := Source{Type: "module", Name: "slots", Hook: "test.page.create.plan"}
	e.hooks.rewrite = func(*ChangeSet, []int) {}
	held := e.wait(t, mustSubmit(t, e.engine, Request{Actor: e.owner, Changes: []Change{e.createPage(pageSpec{Path: "held.html", Content: "v1"})}})).Changes[0].ID
	touch := func(cs *ChangeSet) {
		r, err := e.store.Get(ctx, held)
		if err != nil {
			t.Error(err)
			return
		}
		cs.Changes = append(cs.Changes, ResourceChange{Op: OpUpdate, Kind: "test.page", ID: held, After: r.Spec, Source: module})
	}
	e.hooks.rewrite = func(cs *ChangeSet, _ []int) {
		touch(cs)
		raw, _ := json.Marshal(slotSpec{For: held, Port: 7000})
		cs.Changes = append(cs.Changes, ResourceChange{Op: OpCreate, Kind: slotKind.Name(), Scope: store.ServerScope(), After: raw, Source: module})
	}
	made := e.wait(t, mustSubmit(t, e.engine, Request{Actor: e.owner, Changes: []Change{e.createPage(pageSpec{Path: "asked.html", Content: "x"})}}))
	if made.State != StateApplied || len(made.Changes) != 3 || len(slotsOf(t, e)) != 1 {
		t.Fatalf("the page, the touch and the slot = %+v", made)
	}
	e.hooks.rewrite = func(*ChangeSet, []int) {}
	raw, _ := json.Marshal(pageSpec{Path: "held.html", Content: "v2"})
	e.submit(t, false, Change{Op: OpUpdate, Kind: "test.page", ID: held, Spec: raw})

	undo, err := e.engine.Undo(ctx, UndoRequest{Actor: e.owner, ChangeSet: made.ID})
	if err != nil {
		t.Fatalf("undoing the change set with the touch = %v", err)
	}
	if undo = e.wait(t, undo); undo.State != StateApplied || len(slotsOf(t, e)) != 0 {
		t.Fatalf("the undo = %+v, slots %+v", undo, slotsOf(t, e))
	}
	touched := slices.IndexFunc(undo.Changes, func(c ResourceChange) bool { return c.ID == held })
	if touched < 0 || undo.Changes[touched].Op != OpUpdate || !sameJSON(undo.Changes[touched].Before, undo.Changes[touched].After) {
		t.Errorf("the undo doesn't touch the page the slot was made for: %+v", undo.Changes)
	}
	if slices.Contains(undo.ChangedSince, held) {
		t.Errorf("the touch says it replaces what changed since: %v", undo.ChangedSince)
	}
	if got := e.file(pagesDir + "/held.html"); got != "v2" {
		t.Errorf("the touched page = %q, want it as it was changed since", got)
	}
	redo, err := e.engine.Undo(ctx, UndoRequest{Actor: e.owner, ChangeSet: undo.ID})
	if err != nil {
		t.Fatalf("undoing the undo = %v", err)
	}
	if redo = e.wait(t, redo); redo.State != StateApplied || len(slotsOf(t, e)) != 1 {
		t.Errorf("the slot after undoing the undo = %+v, %+v", redo, slotsOf(t, e))
	}

	// A touch with nothing made for its resource has nothing to stand on.
	e.hooks.rewrite = func(cs *ChangeSet, _ []int) { touch(cs) }
	alone := e.wait(t, mustSubmit(t, e.engine, Request{Actor: e.owner, Changes: []Change{e.createPage(pageSpec{Path: "alone.html", Content: "x"})}}))
	e.hooks.rewrite = func(*ChangeSet, []int) {}
	if alone.State != StateApplied || len(alone.Changes) != 2 {
		t.Fatalf("the page with the touch alone = %+v", alone)
	}
	preview, err := e.engine.Undo(ctx, UndoRequest{Actor: e.owner, ChangeSet: alone.ID, DryRun: true})
	if err != nil || len(preview.Changes) != 1 || preview.Changes[0].Op != OpDelete {
		t.Errorf("undoing the touch alone = %+v, %v", preview, err)
	}
}
