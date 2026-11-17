package security

import (
	"context"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
)

// PlanTransition implements modules.TransitionPlanner. Turning the module
// off keeps everything. Removing it without its data deletes what it keeps
// in the agent's state, the files in quarantine and the integrity key,
// which nothing else could reach to clean up.
func (m *Module) PlanTransition(ctx context.Context, req modules.TransitionRequest) (reconcile.Plan, error) {
	if !req.Remove || req.KeepData {
		return reconcile.Plan{}, nil
	}
	return reconcile.Plan{Steps: []agent.Step{
		ClearState.Titled("Delete the files in quarantine and the integrity key", agent.Empty{}),
	}}, nil
}
