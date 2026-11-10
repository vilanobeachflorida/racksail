package automations

import (
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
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
			if wf.Status.Phase != store.PhaseReady || len(wf.Status.Webhooks) != 1 || len(wf.Status.Next) != 1 {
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

func mustJSON(v any) []byte {
	raw, err := jsonOf(v)
	if err != nil {
		panic(err)
	}
	return raw
}
