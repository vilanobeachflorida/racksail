package databases

import (
	"context"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

var (
	_ modules.TransitionPlanner       = (*Module)(nil)
	_ modules.ServerTransitionPlanner = (*Module)(nil)
)

// PlanTransition implements modules.TransitionPlanner. Turning the module
// off stops its servers and Adminer and keeps their data; turning it on
// again starts them. Removing it also uninstalls what the manifest names
// with patterns, the PostgreSQL versions it installed, and what it wrote
// for PostgreSQL's packages and vendors' keys; servers' data goes with
// their resources unless it is kept. It plans for the server the request
// names, the panel's own when it names none, and the database servers that
// run there, with the replicas servers elsewhere keep there, which go with
// their data once the module is removed; Adminer runs on the panel's own
// alone.
func (m *Module) PlanTransition(ctx context.Context, req modules.TransitionRequest) (reconcile.Plan, error) {
	var units, replicas, users, replicaData []string
	if err := eachServer(ctx, req.Read, func(s *store.Object[ServerSpec, ServerStatus]) {
		if s.Server != req.Server {
			on, keeps := replicaHost(s)
			if (keeps && on == req.Server) || (s.Status.Replica != nil && s.Status.Replica.On == req.Server) {
				// A replica runs under its server's name, as a system user
				// of its own.
				ref := ServerRef{Name: s.Spec.Name}
				replicas = append(replicas, ref.Unit())
				users = append(users, ref.OSUser())
				replicaData = append(replicaData, ref.Root())
			}
			return
		}
		if s.Status.Unit != "" {
			units = append(units, s.Status.Unit)
		}
		if s.Scope.Level == store.ScopeServer {
			users = append(users, ServerRef{Name: s.Spec.Name}.OSUser())
		}
	}); err != nil {
		return reconcile.Plan{}, err
	}
	if req.Server == "" {
		adminers, _, err := Adminer.List(ctx, req.Read, store.Query{Limit: 1})
		if err != nil {
			return reconcile.Plan{}, err
		}
		for _, a := range adminers {
			if !a.Deleted() && a.Status.Phase != "" {
				units = append(units, adminerUnit)
				users = append(users, adminerOSUser)
			}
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
		if len(replicas) > 0 {
			// A replica that wasn't seeded yet has no unit to start.
			plan.Steps = append(plan.Steps, agent.EnableUnits.Titled("Start the replicas of database servers again",
				agent.UnitsInput{Names: replicas, IfPresent: true, Now: true}))
		}
		return plan, nil
	case !req.Remove:
		if len(units) > 0 {
			for _, u := range units {
				plan.Steps = append(plan.Steps, agent.StopUnit.Step(agent.UnitInput{Name: u}))
			}
			plan.Steps = append(plan.Steps, agent.DisableUnits.Titled("Stop starting the database servers at boot", agent.UnitsInput{Names: units}))
		}
		if len(replicas) > 0 {
			plan.Steps = append(plan.Steps, agent.DisableUnits.Titled("Stop the replicas of database servers",
				agent.UnitsInput{Names: replicas, IfPresent: true, Now: true}))
		}
		return plan, nil
	}
	for _, u := range append(units, replicas...) {
		plan.Steps = append(plan.Steps, agent.RemoveUnit.Step(agent.UnitInput{Name: u}))
	}
	// A replica is a copy its server makes again, so its data goes even
	// when the servers' data stays.
	for _, dir := range replicaData {
		plan.Steps = append(plan.Steps, agent.RemovePath.Step(agent.RemovePathInput{Path: dir, Recursive: true}))
	}
	// The users servers ran as go too; the data they kept stays, and a
	// server that comes back takes it over as its new user.
	for _, u := range users {
		plan.Steps = append(plan.Steps,
			agent.DeleteUser.Step(agent.DeleteUserInput{Name: u}),
			agent.DeleteGroup.Step(agent.NameInput{Name: u}),
		)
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
	// Servers' configuration is made again from their settings when they
	// come back, so it goes even when their data stays.
	return reconcile.Plan{Steps: append(plan.Steps,
		agent.RemoveUnit.Step(agent.UnitInput{Name: serversSlice}),
		agent.RemovePath.Titled("Remove the servers' configuration and the vendors' keys", agent.RemovePathInput{Path: configRoot, Recursive: true}),
		agent.RemovePath.Step(agent.RemovePathInput{Path: clusterConfigPath}),
	), Effects: plan.Effects}, nil
}

// PlanServerTransition implements modules.ServerTransitionPlanner: on
// another server of a cluster, as on the panel's own, turning the module
// off stops the database servers that run there, turning it on starts
// them, and removing it removes them with the software and configuration
// it put there.
func (m *Module) PlanServerTransition(ctx context.Context, req modules.TransitionRequest) (reconcile.Plan, error) {
	return m.PlanTransition(ctx, req)
}
