package automations

import (
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// lifecycleUse adds a workflow with a schedule and a webhook, which the
// panel runs itself: nothing is installed on the server.
func lifecycleUse(m *Module, keep bool) modulestest.Use {
	return modulestest.Use{
		Changes: func(e *modulestest.Env) []changeset.Change {
			return []changeset.Change{{
				Op: changeset.OpCreate, Kind: Workflow.Name(), ID: store.NewID(Workflow.Info().Prefix), Scope: store.ServerScope(),
				Spec: mustJSON(WorkflowSpec{
					Name:     "lifecycle",
					Triggers: []Trigger{{ID: "hourly", Type: TriggerSchedule, Schedule: "@hourly"}, {ID: "hook", Type: TriggerWebhook}},
					Steps:    []Step{{ID: "list", Type: StepRead, Read: &ReadStep{Kind: Workflow.Name()}}},
				}),
			}}
		},
		Check: func(t *testing.T, e *modulestest.Env) {
			list, _, err := Workflow.List(ctx, e.Store, store.Query{Limit: 10})
			if err != nil || len(list) != 1 {
				t.Fatalf("workflows = %v, %v", list, err)
			}
			wf := list[0]
			if wf.Status.Phase != store.PhaseReady || len(wf.Status.Next) != 1 {
				t.Fatalf("the workflow's status = %+v", wf.Status)
			}
			run, err := m.start(ctx, e.Services, wf, startRequest{Trigger: RunTrigger{Type: TriggerManual, By: "test"}})
			if err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				m.drain(ctx)
				got, err := m.records().Run(ctx, run.ID)
				if err != nil {
					t.Fatal(err)
				}
				if finished(got.State) {
					if got.State != RunSucceeded {
						t.Errorf("the run = %s %s", got.State, got.Error)
					}
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
			t.Error("the run didn't end")
		},
		KeepData: keep,
	}
}

func lifecycleDeps() []modules.Module {
	return []modules.Module{modulestest.StandIn("ai"), modulestest.StandIn("marketplace")}
}

// TestLifecycle turns the module on, which installs nothing, runs a
// workflow, and removes the module with its workflows.
func TestLifecycle(t *testing.T) {
	m := New()
	modulestest.Lifecycle(t, m, lifecycleUse(m, false), lifecycleDeps()...)
}

// TestLifecycleKeepingData removes the module but keeps its workflows.
func TestLifecycleKeepingData(t *testing.T) {
	m := New()
	modulestest.Lifecycle(t, m, lifecycleUse(m, true), lifecycleDeps()...)
}

// Removing the module without keeping its data drops the run history of
// every workflow, those deleted before included; removing it keeping its
// data keeps the history.
func TestRemovingDropsHistory(t *testing.T) {
	for _, keep := range []bool{false, true} {
		e := newEnv(t)
		simple := func(name string) store.ID {
			wf := e.create(t, store.ServerScope(), WorkflowSpec{Name: name, Steps: []Step{{ID: "only", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}}}})
			e.settle(t, e.runNow(t, wf.ID, RunInput{}).ID)
			return wf.ID
		}
		gone := simple("Gone")
		e.MustApply(t, changeset.Request{Title: "Delete", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Workflow.Name(), ID: gone}}})
		simple("Stays")
		count := func() int {
			t.Helper()
			n, err := e.m.records().Count(ctx, runQuery{})
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
		if n := count(); n != 2 {
			t.Fatalf("runs before removing the module = %d", n)
		}
		removal := e.Remove(t, ID, keep)
		if !keep {
			// The history goes as the removal is applied, in the background.
			deadline := time.Now().Add(10 * time.Second)
			for count() != 0 {
				if time.Now().After(deadline) {
					t.Fatalf("removing the module left %d runs", count())
				}
				time.Sleep(10 * time.Millisecond)
			}
			continue
		}
		// What the hook does once the removal is applied, here and now.
		for _, h := range e.m.Hooks(e.Services) {
			for i := range removal.Changes {
				h.OnObserve(ctx, &hooks.Context{Point: h.Point, ChangeSet: removal, Changes: []int{i}})
			}
		}
		if n := count(); n != 2 {
			t.Errorf("removing the module keeping its data left %d runs, want 2", n)
		}
	}
}

func mustJSON(v any) []byte {
	raw, err := jsonOf(v)
	if err != nil {
		panic(err)
	}
	return raw
}
