package changeset

import (
	"context"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// A gate's halt restarts the server, and its reconcile takes as long as the
// gate is closed.
func (gateReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{agent.RestartServer.Step(agent.Empty{})}}}, nil
}

// restarts counts how often a simulated server is told to restart, and calls
// then, when set, each time.
func restarts(m *sim.Machine, then func()) *int {
	var n int
	m.SetProgram("/usr/bin/systemd-run", func(context.Context, *sim.Machine, system.Command) (system.Output, error) {
		n++
		if then != nil {
			then()
		}
		return system.Output{}, nil
	})
	return &n
}

// halts returns the change that has the gate called name restart the server,
// having made the gate, which closes then.
func (e *env) halts(t *testing.T, name string) Change {
	t.Helper()
	cs := e.submit(t, false, e.create("test.gate", gateSpec{Name: name}))
	if cs.State != StateApplied {
		t.Fatalf("the gate = %+v", cs)
	}
	gate(t, name)
	return Change{Op: OpAction, Kind: "test.gate", ID: cs.Changes[0].ID, Action: "halt"}
}

// What stops the server waits for no change under way, which may take hours,
// and is done once the server has been told.
func TestStoppingTheServerWaitsForNothing(t *testing.T) {
	e := newEnv(t, Retention{}, nil)
	n := restarts(e.sim, nil)
	halt := e.halts(t, "server")
	free := e.busy(t)
	defer free()
	cs := e.submit(t, false, halt)
	if cs.State != StateApplied || cs.Changes[0].State != ChangeDone || *n != 1 {
		t.Errorf("the restart = %+v; the server was told %d times", cs, *n)
	}
	if job, err := e.jobs.Get(t.Context(), cs.Job); err != nil || job.Type != StopJob || job.State != jobs.StateSucceeded {
		t.Errorf("its job = %+v (%v)", job, err)
	}
}

// The panel stops under what stops the server, which is no failure.
func TestTheServerStoppedAsAsked(t *testing.T) {
	db := openDB(t)
	machine := sim.New(sim.Options{})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	first := buildEnv(t, envConfig{db: db, machine: machine, ctx: ctx})
	restarts(machine, stop)
	halt := first.halts(t, "server")
	cs, err := first.engine.Submit(context.Background(), Request{Actor: first.owner, Changes: []Change{halt}})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the server was never told to restart")
	}
	if err := first.jobs.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if job, _ := first.jobs.Get(context.Background(), cs.Job); job.State != jobs.StateRunning {
		t.Fatalf("the job got to say how it ended: %+v", job)
	}

	second := buildEnv(t, envConfig{db: db, machine: machine, vault: first.secrets})
	got, _ := second.engine.Get(t.Context(), cs.ID)
	job, _ := second.jobs.Get(t.Context(), cs.Job)
	if got.State != StateApplied || got.Error != "" || job.State != jobs.StateSucceeded || job.Error != nil {
		t.Errorf("once the server is back: %+v, its job %+v", got, job)
	}
}

// A restart that the panel stopped before is not made up for when it is
// back, though someone can still ask for it then.
func TestARestartIsNeverLate(t *testing.T) {
	db := openDB(t)
	machine := sim.New(sim.Options{})
	n := restarts(machine, nil)
	first := buildEnv(t, envConfig{db: db, machine: machine})
	halt := first.halts(t, "server")
	// A queue that has stopped starts nothing, so the restart stays queued.
	if err := first.jobs.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	cs, err := first.engine.Submit(context.Background(), Request{Actor: first.owner, Changes: []Change{halt}})
	if err != nil {
		t.Fatal(err)
	}

	second := buildEnv(t, envConfig{db: db, machine: machine, vault: first.secrets})
	got := second.wait(t, cs)
	job, _ := second.jobs.Get(t.Context(), cs.Job)
	if got.State != StateFailed || got.Error != jobs.ErrLapsed.New().Message || job.State != jobs.StateFailed || job.Error.Code != jobs.ErrLapsed.Code || *n != 0 {
		t.Fatalf("once the panel is back: %+v, its job %+v; the server was told %d times", got, job, *n)
	}
	retry, err := second.jobs.Retry(t.Context(), cs.Job, jobs.RetryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if done, _ := second.jobs.Wait(t.Context(), retry.ID); done.State != jobs.StateSucceeded || done.Type != StopJob || *n != 1 {
		t.Errorf("the retry = %+v; the server was told %d times", done, *n)
	}
}
