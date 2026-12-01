package network

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A change on probation that went back before the panel heard, because a
// reconcile ran first or the agent's report never arrived, isn't put on
// probation again: the agent refuses it, and the panel records what the
// agent says instead. Once the change is undone, making it again tries it
// again.
func TestAChangeThatWentBackUnheardIsntTriedAgain(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	cs := takeOver(t, e)
	p := pending(t, e)
	if p == nil {
		t.Fatal("nothing waits")
	}
	// Someone undoes it from the countdown, and the panel never hears.
	quiet(t, e)
	if _, err := agent.RollBackNetworkConfig.Call(ctx, e.Agent, agent.RollBackNetworkInput{Token: p.Token}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	m.enqueueNetwork("a reconcile before the report")
	waitFor(t, "the address to say it was undone", func() bool {
		a := addressOf(t, e, "203.0.113.20")
		return a.Status.Phase == store.PhasePending && a.Status.Code == ErrWentBack.Code
	})
	quiet(t, e)
	if again := pending(t, e); again != nil {
		t.Fatalf("the change that went back was put on probation again: %+v", again)
	}
	if cfg, _ := e.Machine.Backend().Network.Config(ctx); len(cfg) != 0 {
		t.Errorf("the files that went back are there again: %v", cfg)
	}
	st := settingsOf(t, e).Status
	if st.RolledBack != p.Fingerprint || st.RolledBackAt == nil || !st.Undone {
		t.Fatalf("settings status = %+v", st)
	}
	items, err := m.attention(ctx, e.Services, time.Now())
	if err != nil || !slices.ContainsFunc(items, func(i inbox.Item) bool { return i.Code == InboxWentBack }) {
		t.Errorf("inbox = %+v, %v", items, err)
	}
	// The report arriving late records the same.
	m.recordOutcome(ctx, changeEnded{How: endUndone, Fingerprint: p.Fingerprint, At: time.Now()})
	quiet(t, e)
	if st := settingsOf(t, e).Status; st.RolledBack != p.Fingerprint || !st.Undone || pending(t, e) != nil {
		t.Fatalf("after the report, settings status = %+v", st)
	}

	// Undone, the configuration before stays; made again, the change is
	// tried again.
	undo, err := e.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: e.Admin, ChangeSet: cs.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Queue.Wait(ctx, undo.Job); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	waitFor(t, "the change to be forgotten", func() bool { return settingsOf(t, e).Status.RolledBack == "" })
	quiet(t, e)
	if p := pending(t, e); p != nil {
		t.Fatalf("undoing the change waits to be kept: %+v", p)
	}
	takeOver(t, e)
	next := pending(t, e)
	if next == nil || next.Fingerprint != p.Fingerprint {
		t.Fatalf("making the change again = %+v, want it on probation as %s", next, p.Fingerprint)
	}
	keep(t, e, m)
	waitFor(t, "the address to be ready", func() bool { return addressOf(t, e, "203.0.113.20").Status.Phase == store.PhaseReady })
}

// A change that went back unheard is applied again when asked, whatever
// the agent remembers.
func TestAChangeThatWentBackUnheardIsAppliedAgainWhenAsked(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	takeOver(t, e)
	p := pending(t, e)
	if p == nil {
		t.Fatal("nothing waits")
	}
	quiet(t, e)
	if _, err := agent.RollBackNetworkConfig.Call(ctx, e.Agent, agent.RollBackNetworkInput{Token: p.Token}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	m.enqueueNetwork("a reconcile before the report")
	waitFor(t, "the rollback to be recorded", func() bool { return settingsOf(t, e).Status.RolledBack == p.Fingerprint })
	quiet(t, e)
	s := settingsOf(t, e)
	e.MustApply(t, changeset.Request{Title: "Apply again", Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Settings.Name(), ID: s.ID, Action: ActionApplyAgain}}})
	again := pending(t, e)
	if again == nil || again.Fingerprint != p.Fingerprint {
		t.Fatalf("applying again = %+v", again)
	}
	if settingsOf(t, e).Status.RolledBack != "" {
		t.Error("the configuration still counts as rolled back")
	}
	keep(t, e, m)
	waitFor(t, "the address to be ready", func() bool { return addressOf(t, e, "203.0.113.20").Status.Phase == store.PhaseReady })
}
