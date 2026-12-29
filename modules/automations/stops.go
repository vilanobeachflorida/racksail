package automations

import (
	"context"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
)

// lateStop is how long after its time a schedule or an event may still have
// a workflow restart the server or shut it down. A panel that restarts for
// an update is back well before that.
const lateStop = 10 * time.Minute

// stopsServer reports whether a step restarts the server or shuts it down.
func stopsServer(svc *modules.Services, st Step) bool {
	if st.Action == nil || st.Action.Op != string(changeset.OpAction) || svc.Kinds == nil {
		return false
	}
	k, ok := svc.Kinds.Get(st.Action.Kind)
	if !ok {
		return false
	}
	a, ok := k.Info().Action(st.Action.Action)
	return ok && a.StopsServer
}

// missedStop says why a workflow that restarts the server or shuts it down
// isn't started for what happened at a time, and nothing when it may be.
// Any other workflow makes up for what it missed. This one would have a
// server that was off all night go off again the moment it is back.
func (m *Module) missedStop(ctx context.Context, svc *modules.Services, spec WorkflowSpec, at time.Time) string {
	if !slices.ContainsFunc(spec.Steps, func(st Step) bool { return stopsServer(svc, st) }) {
		return ""
	}
	if m.clock().Sub(at) <= lateStop && !startedSince(ctx, svc, at) {
		return ""
	}
	return "the server was off or the panel down when it was to start, and what stops the server isn't made up for"
}

// startedSince reports whether the server started after a time.
func startedSince(ctx context.Context, svc *modules.Services, at time.Time) bool {
	facts, err := agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	return err == nil && facts.BootTime.After(at)
}

// interrupted reports whether the server started again while a run went on
// or waited for others, other than by a step of the run itself. Runs that
// queued up before the first of them stopped the server would otherwise
// have it go off once more each time it is back.
func interrupted(ctx context.Context, svc *modules.Services, run *Run) bool {
	for i, st := range run.Spec.Steps[:run.Step] {
		if run.Steps[i].State == StepSucceeded && stopsServer(svc, st) {
			return false
		}
	}
	return startedSince(ctx, svc, run.Queued)
}
