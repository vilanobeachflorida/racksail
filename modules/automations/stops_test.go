package automations

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/power"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// stoppable is a panel whose server can be restarted and shut down.
type stoppable struct {
	*harness
	server store.ID
	// asked are the ways the server was told to go down.
	asked []string
}

func newStoppable(t *testing.T) *stoppable {
	t.Helper()
	s := &stoppable{}
	var service *power.Service
	s.harness = newEnv(t, func(o *modulestest.Options) {
		o.Kinds = append(o.Kinds, power.Kind)
		o.Machine.SetProgram("/usr/bin/systemd-run", func(_ context.Context, _ *sim.Machine, cmd system.Command) (system.Output, error) {
			s.asked = append(s.asked, cmd.Args[len(cmd.Args)-1])
			return system.Output{}, nil
		})
		o.Reconcilers = func(svc *modules.Services) []reconcile.Reconciler {
			service = power.New(power.Options{
				Store: svc.Store, Agent: svc.Agent, Jobs: svc.Jobs, Capabilities: svc.Capabilities,
				Facts: func(ctx context.Context) (system.MachineFacts, error) {
					return agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
				},
				CanStart: func(context.Context) error { return nil },
				Submit: func(ctx context.Context, req changeset.Request) (*changeset.ChangeSet, error) {
					return svc.Pipeline.Submit(ctx, req)
				},
			})
			return []reconcile.Reconciler{service.Reconciler()}
		}
	})
	if err := service.Boot(ctx); err != nil {
		t.Fatal(err)
	}
	s.Settle(t)
	id, err := service.ID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.server = id
	return s
}

// mayStop is what a workflow needs for that.
var mayStop = Identity{Permissions: []string{"core.server.restart", "core.server.shut_down"}}

// stop is a step that has the server go down.
func (s *stoppable) stop(id, action string) Step {
	return Step{ID: id, Type: StepAction, Action: &ActionStep{Kind: power.Kind.Name(), Op: "action", Resource: string(s.server), Action: action}}
}

// last is a workflow's newest run, once it went as far as it could.
func (s *stoppable) last(t *testing.T, wf store.ID) *Run {
	t.Helper()
	list, _, err := s.m.records().Runs(ctx, runQuery{Workflows: []store.ID{wf}, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) == 0 {
		return nil
	}
	return s.settle(t, list[0].ID)
}

// A shutdown whose time came while the server was off isn't made up for: it
// would go off again the moment it is back. Anything else is.
func TestMissedShutdowns(t *testing.T) {
	s := newStoppable(t)
	at := func(day, hour, minute int) {
		s.clock.Add(time.Date(2026, 11, day, hour, minute, 0, 0, time.UTC).Sub(s.clock.Now()))
	}
	nights := s.create(t, store.ServerScope(), WorkflowSpec{Name: "Off at night", Triggers: []Trigger{
		{ID: "late", Type: TriggerSchedule, Schedule: "0 23 * * *"}, {ID: "alarm", Type: TriggerEvent, Events: []string{"web.site.unreachable"}},
	}, Identity: mayStop, Steps: []Step{s.stop("off", power.ActionShutDown)}}).ID
	other := s.create(t, store.ServerScope(), WorkflowSpec{Name: "Tidy up", Triggers: []Trigger{{ID: "late", Type: TriggerSchedule, Schedule: "0 23 * * *"}},
		Steps: []Step{{ID: "only", Type: StepCondition, Condition: &ConditionStep{Expression: "true"}}}}).ID
	s.m.tick(ctx)

	// The server was off from the evening until the next morning.
	at(10, 8, 0)
	s.Machine.Reboot()
	at(10, 8, 1)
	s.m.tick(ctx)
	if run := s.last(t, nights); run == nil || run.State != RunSkipped || !strings.Contains(run.Error, "isn't made up for") || len(s.asked) != 0 {
		t.Errorf("a shutdown the server missed: %+v; it was told to %v", run, s.asked)
	}
	if run := s.last(t, other); run == nil || run.State != RunSucceeded {
		t.Errorf("what else it missed: %+v", run)
	}
	// It started again just after the time: that is too late, too.
	at(10, 23, 1)
	s.Machine.Reboot()
	at(10, 23, 2)
	s.m.tick(ctx)
	if run := s.last(t, nights); run.State != RunSkipped || len(s.asked) != 0 {
		t.Errorf("a shutdown from before the server started: %+v; it was told to %v", run, s.asked)
	}
	// So is an event from before it started, but not one since.
	happened := func(when time.Time) {
		t.Helper()
		if err := s.Events.Publish(ctx, events.Event{Type: "web.site.unreachable", Time: when, Severity: events.SeverityWarning, Scope: store.ServerScope(), Message: "down"}); err != nil {
			t.Fatal(err)
		}
		s.m.tick(ctx)
	}
	happened(s.clock.Now().Add(-2 * time.Minute))
	if run := s.last(t, nights); run.Trigger.Type != TriggerEvent || run.State != RunSkipped || len(s.asked) != 0 {
		t.Errorf("an event from before the server started: %+v; it was told to %v", run, s.asked)
	}
	happened(s.clock.Now())
	if run := s.last(t, nights); run.State != RunSucceeded || !slices.Equal(s.asked, []string{"poweroff"}) {
		t.Errorf("an event since: %+v; the server was told to %v", run, s.asked)
	}
	// A panel that was down for a moment at the time is no reason.
	s.asked = nil
	at(11, 23, 4)
	s.m.tick(ctx)
	if run := s.last(t, nights); run.Trigger.Type != TriggerSchedule || run.State != RunSucceeded || !slices.Equal(s.asked, []string{"poweroff"}) {
		t.Errorf("a shutdown four minutes late: %+v; the server was told to %v", run, s.asked)
	}
}

// Of runs that queued up before the server went off, the first stops it.
// The others don't have it go off once more each time it is back.
func TestStopsThatQueuedUp(t *testing.T) {
	s := newStoppable(t)
	wf := s.create(t, store.ServerScope(), WorkflowSpec{Name: "Off when it is hot", Triggers: []Trigger{{ID: "alarm", Type: TriggerEvent, Events: []string{"web.site.unreachable"}}},
		Identity: mayStop, Steps: []Step{s.stop("off", power.ActionShutDown)}}).ID
	s.m.tick(ctx)
	for range 4 {
		if err := s.Events.Publish(ctx, events.Event{Type: "web.site.unreachable", Time: s.clock.Now(), Severity: events.SeverityWarning, Scope: store.ServerScope(), Message: "hot"}); err != nil {
			t.Fatal(err)
		}
	}
	s.m.tick(ctx)
	s.Settle(t)
	if len(s.asked) == 0 {
		t.Fatal("the server never went off")
	}
	for start := range 5 {
		s.clock.Add(8 * time.Hour)
		s.Machine.Reboot()
		s.asked = nil
		s.clock.Add(5 * time.Second)
		s.m.tick(ctx)
		s.Settle(t)
		if len(s.asked) > 0 {
			t.Errorf("after start %d the server was told to %v", start+1, s.asked)
		}
	}
	runs, _, err := s.m.records().Runs(ctx, runQuery{Workflows: []store.ID{wf}, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range runs {
		if run.Ended.IsZero() || run.State == RunFailed && !strings.Contains(run.Error, "started again since") {
			t.Errorf("one of the runs: %s, %s", run.State, run.Error)
		}
	}
}

// A run that was under way as the server went off doesn't stop it once
// more, unless it was the run itself that had it restart.
func TestAStopAfterARestart(t *testing.T) {
	s := newStoppable(t)
	wait := Step{ID: "wait", Type: StepWait, Wait: &WaitStep{Duration: "1h"}}
	for _, tt := range []struct {
		name  string
		steps []Step
		asked []string
	}{
		{"by itself", []Step{wait, s.stop("off", power.ActionShutDown)}, nil},
		{"by the run", []Step{s.stop("again", power.ActionRestart), wait, s.stop("off", power.ActionShutDown)}, []string{"reboot", "poweroff"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s.asked = nil
			run := s.runNow(t, s.create(t, store.ServerScope(), WorkflowSpec{Name: "Off later, " + tt.name, Identity: mayStop, Steps: tt.steps}).ID, RunInput{})
			if run = s.settle(t, run.ID); run.State != RunWaiting {
				t.Fatalf("the run: %+v", run)
			}
			s.clock.Add(time.Minute)
			s.Machine.Reboot()
			s.clock.Add(time.Hour)
			run = s.settle(t, run.ID)
			if stops := len(tt.asked) > 0; (run.State == RunSucceeded) != stops || !slices.Equal(s.asked, tt.asked) {
				t.Errorf("the run: %s, %s; the server was told to %v, not %v", run.State, run.Error, s.asked, tt.asked)
			}
		})
	}
}
