package cluster

import (
	"errors"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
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
