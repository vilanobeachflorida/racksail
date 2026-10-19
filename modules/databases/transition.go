package databases

import (
	"context"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// PlanTransition implements modules.TransitionPlanner. Turning the module
// off stops its servers and Adminer and keeps their data; turning it on
// again starts them. Removing it also uninstalls what the manifest names
// with patterns, the PostgreSQL versions it installed, and what it wrote
// for PostgreSQL's packages and vendors' keys; servers' data goes with
// their resources unless it is kept.
func (m *Module) PlanTransition(ctx context.Context, req modules.TransitionRequest) (reconcile.Plan, error) {
	var units []string
	if err := eachServer(ctx, req.Read, func(s *store.Object[ServerSpec, ServerStatus]) {
		if s.Status.Unit != "" {
			units = append(units, s.Status.Unit)
		}
	}); err != nil {
		return reconcile.Plan{}, err
	}
	adminers, _, err := Adminer.List(ctx, req.Read, store.Query{Limit: 1})
	if err != nil {
		return reconcile.Plan{}, err
	}
	for _, a := range adminers {
		if !a.Deleted() && a.Status.Phase != "" {
			units = append(units, adminerUnit)
		}
	}
	var plan reconcile.Plan
	switch {
	case req.To == modules.StateOn:
		if len(units) > 0 {
			plan.Steps = append(plan.Steps, agent.EnableUnits.Titled("Start the database servers at boot again", agent.UnitsInput{Names: units}))
			for _, u := range units {
				plan.Steps = append(plan.Steps, agent.StartUnit.Step(agent.UnitInput{Name: u}))
			}
		}
		return plan, nil
	case !req.Remove:
		if len(units) > 0 {
			for _, u := range units {
				plan.Steps = append(plan.Steps, agent.StopUnit.Step(agent.UnitInput{Name: u}))
			}
			plan.Steps = append(plan.Steps, agent.DisableUnits.Titled("Stop starting the database servers at boot", agent.UnitsInput{Names: units}))
		}
		return plan, nil
	}
	for _, u := range units {
		plan.Steps = append(plan.Steps, agent.RemoveUnit.Step(agent.UnitInput{Name: u}))
	}
	var pkgs []string
	for _, e := range engines {
		if e.Source != sourcePGDG {
			continue
		}
		for _, v := range e.Versions {
			for _, p := range v.Packages {
				if by, shared := req.Shared.Package(p); shared {
					plan.Effects = append(plan.Effects, system.Effect{Type: system.EffectPackage, Action: modules.ActionKeep, Target: p, Detail: "used by " + by})
					continue
				}
				pkgs = append(pkgs, p)
			}
		}
	}
	if len(pkgs) > 0 {
		plan.Steps = append(plan.Steps, agent.RemovePackages.Titled("Uninstall PostgreSQL", agent.RemovePackagesInput{Names: pkgs, Purge: true}))
	}
	plan.Steps = append(plan.Steps,
		agent.RemoveUnit.Step(agent.UnitInput{Name: serversSlice}),
		agent.RemovePath.Titled("Remove the vendors' keys", agent.RemovePathInput{Path: keyDir, Recursive: true}),
		agent.RemovePath.Step(agent.RemovePathInput{Path: clusterConfigPath}),
	)
	if !req.KeepData {
		plan.Steps = append(plan.Steps, agent.RemovePath.Titled("Remove the databases' directories", agent.RemovePathInput{Path: configRoot, Recursive: true}))
	}
	return plan, nil
}
