package cluster

import (
	"errors"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A primary that still answers once its pair failed over keeps what it ran
// for the accounts frozen, and has it frozen again once it answers after a
// restart, which thaws it, though not that of an account that is moving;
// the pair says why when it couldn't freeze them.
// An account that moves back to the primary meanwhile, and those that
// fail back, are thawed there before they run there again.
func TestFailedOverPrimaryKeepsItsOldCopiesFrozen(t *testing.T) {
	ctx := t.Context()
	e, m, web2, _ := clusterOfTwo(t)
	units := e.Machine.Backend().Units
	// The panel's own server, the primary, runs each account in its slice.
	sliceOf := func(scope store.Scope) string {
		t.Helper()
		acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
		if err != nil {
			t.Fatal(err)
		}
		slice := system.AccountSlice(acct.Spec.Slug)
		content, err := system.AccountSliceSpec(acct.Spec.Slug, system.ResourceLimits{}).Render()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := agent.EnsureUnit.Call(ctx, e.Agent, agent.EnsureUnitInput{Name: slice, Content: content}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := agent.StartUnit.Call(ctx, e.Agent, agent.UnitInput{Name: slice}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
		return slice
	}
	frozen := func(slice string) bool {
		t.Helper()
		st, err := units.Status(ctx, slice)
		if err != nil {
			t.Fatal(err)
		}
		return st.Frozen()
	}
	thaw := func(slices ...string) {
		t.Helper()
		for _, s := range slices {
			if err := units.Thaw(ctx, s); err != nil {
				t.Fatal(err)
			}
		}
	}
	scope, _ := accountWithPage(t, e, "# one\n")
	back, _ := accountWithPage(t, e, "# back\n")
	one, two := sliceOf(scope), sliceOf(back)

	id := pairOf(t, e, m, web2, FailoverSpec{})
	m.watchStandbys(ctx)
	if frozen(one) || frozen(two) {
		t.Fatal("the watch froze the accounts while the pair stood by")
	}
	if err := m.failover(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if !frozen(one) || !frozen(two) {
		t.Error("failing over left the primary's old copies of the accounts running")
	}

	// A freeze that fails says why on the pair until one works.
	unfrozen := func() string {
		t.Helper()
		pair, err := Standby.Get(ctx, e.Store, id)
		if err != nil {
			t.Fatal(err)
		}
		return pair.Status.Unfrozen
	}
	e.Machine.FailNext("units.freeze", one, errors.New("the slice is stuck"))
	thaw(one)
	m.watchStandbys(ctx)
	if why := unfrozen(); !strings.Contains(why, "the slice is stuck") {
		t.Errorf("a freeze that failed left %q on the pair", why)
	}
	m.watchStandbys(ctx)
	if why := unfrozen(); why != "" || !frozen(one) {
		t.Errorf("a freeze that worked left %q on the pair", why)
	}

	// A restart thaws them, and the watch freezes them again, but not that
	// of an account that is moving.
	mv := store.NewID(Move.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: mv, Kind: Move.Name(), Scope: store.ServerScope()},
			Spec: modulestest.JSON(t, MoveSpec{Account: back.ID, To: "elsewhere"}), Status: modulestest.JSON(t, MoveStatus{Stage: StageCopying})})
	}); err != nil {
		t.Fatal(err)
	}
	thaw(one, two)
	m.watchStandbys(ctx)
	if !frozen(one) {
		t.Error("the watch left the primary's old copy of an account running")
	}
	if frozen(two) {
		t.Error("the watch froze the old copy of an account that is moving")
	}
	// Once the move cut over, the account runs elsewhere.
	if err := m.writeMove(ctx, mv, func(st *MoveStatus) { st.Stage = StageCutOver }); err != nil {
		t.Fatal(err)
	}
	m.watchStandbys(ctx)
	if !frozen(two) {
		t.Error("the watch left the old copy of an account whose move cut over running")
	}
	if err := m.writeMove(ctx, mv, func(st *MoveStatus) { st.Stage = StageFinished }); err != nil {
		t.Fatal(err)
	}

	// One account moves back to the primary on its own, and runs there.
	moveAccount(t, e, back.ID, "")
	m.watchStandbys(ctx)
	if frozen(two) {
		t.Error("the account that moved back to the primary is frozen there")
	}

	e.Machine.FailNext("units.freeze", one, errors.New("the slice is stuck"))
	thaw(one)
	m.watchStandbys(ctx)
	if err := m.failback(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if frozen(one) {
		t.Error("failing back left the account's slice frozen on the primary")
	}
	if why := unfrozen(); why != "" {
		t.Errorf("failing back left %q on the pair", why)
	}
}

// What a failed-over pair's primary keeps an old copy of can't be deleted
// until the pair fails back, since its old copy would stay on the primary
// and run there again; what the account gained on the standby meanwhile
// can, and so can the rest once the pair failed back.
func TestOldCopiesWaitForTheFailback(t *testing.T) {
	ctx := t.Context()
	e, m, web2, _ := clusterOfTwo(t)
	scope, page := accountWithPage(t, e, "# v1\n")
	id := pairOf(t, e, m, web2, FailoverSpec{})
	remove := func(kind string, rid store.ID) error {
		t.Helper()
		_, err := e.Submit(t, changeset.Request{Title: "Delete it", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: kind, ID: rid}}})
		e.Settle(t)
		return err
	}
	if err := m.failover(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if r, err := e.Store.Get(ctx, page); err != nil || r.Server != web2 {
		t.Fatalf("the page runs on %q after the failover, %v", r.Server, err)
	}
	err := remove(pageKind.Name(), page)
	if !ErrStandbyOldCopy.Is(err) {
		t.Fatalf("deleting the page while the standby serves it = %v", err)
	}
	if msg := err.Error(); !strings.Contains(msg, "the page "+string(page)) || !strings.Contains(msg, "the panel's server") || !strings.Contains(msg, "panel-standby") {
		t.Errorf("the refusal says %q", msg)
	}
	if err := remove(account.Kind.Name(), scope.ID); !ErrStandbyOldCopy.Is(err) || !strings.Contains(err.Error(), "the account ") {
		t.Errorf("deleting the account while the standby serves it = %v", err)
	}

	// A page added while the standby serves has no old copy.
	e.MustApply(t, changeset.Request{Title: "Add a page", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: pageKind.Name(), Scope: scope, Spec: modulestest.JSON(t, pageSpec{Name: "news"}),
	}}})
	pages, _, err := pageKind.List(ctx, e.Store, store.Query{Scope: &scope, Limit: store.MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pages {
		if p.Spec.Name != "news" {
			continue
		}
		if err := remove(pageKind.Name(), p.ID); err != nil {
			t.Errorf("deleting the page added on the standby = %v", err)
		}
	}

	if err := m.failback(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if err := remove(pageKind.Name(), page); err != nil {
		t.Errorf("deleting the page once the pair failed back = %v", err)
	}
	if _, err := e.Store.Get(ctx, page); !store.ErrNotFound.Is(err) {
		t.Errorf("the page is still there once deleted: %v", err)
	}
}

// While a failback that stopped half way leaves what goes back on both
// servers, deleting it on either would leave it on the other.
func TestOtherCopy(t *testing.T) {
	const page, web1, web2 = store.ID("npage_1"), store.ID("srv_1"), store.ID("srv_2")
	pair := func(state string) *store.Object[StandbySpec, StandbyStatus] {
		return &store.Object[StandbySpec, StandbyStatus]{
			Spec:   StandbySpec{Name: "web1-standby", Primary: web1, Standby: web2},
			Status: StandbyStatus{State: state, Resources: []store.ID{page}},
		}
	}
	for _, c := range []struct {
		state  string
		server store.ID
		other  store.ID
		ok     bool
	}{
		{StateStandingBy, web1, "", false},
		{StateFailingOver, web1, "", false},
		{StateFailingOver, web2, web1, true},
		{StateFailedOver, web2, web1, true},
		// One moved back to the primary on its own runs there alone.
		{StateFailedOver, web1, "", false},
		{StateFailingBack, web2, web1, true},
		{StateFailingBack, web1, web2, true},
		// One moved on to a third server is no longer the pair's to take
		// back.
		{StateFailingBack, "srv_3", "", false},
	} {
		other, ok := otherCopy(pair(c.state), page, c.server)
		if other != c.other || ok != c.ok {
			t.Errorf("%s on %s: otherCopy = %q, %v; want %q, %v", c.state, c.server, other, ok, c.other, c.ok)
		}
	}
	if _, ok := otherCopy(pair(StateFailedOver), "npage_2", web2); ok {
		t.Error("a resource the failover didn't take has another copy")
	}
}
