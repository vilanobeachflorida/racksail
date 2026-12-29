package modules

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// TransitionPlanner is implemented by modules whose transitions change the
// server beyond what the manager does on its own. Turning a module off
// while resources use it needs one: it stops their services and closes
// their ports, keeping their data, and turning the module on again starts
// them. Removing a module uninstalls what its manifest names exactly; a
// planner also uninstalls what the manifest names with patterns, such as
// the PHP versions the web module installed. Either way, what another
// module still uses, which the request's Shared says, stays.
type TransitionPlanner interface {
	PlanTransition(ctx context.Context, req TransitionRequest) (reconcile.Plan, error)
}

// ServerTransitionPlanner is implemented by modules whose resources may
// run on other servers of a cluster: it plans a transition for one of
// them, as PlanTransition does for the panel's own, with the request's
// Server set and its Usage counting what runs there, and the steps run on
// that server's agent after the panel's. Removing the module also
// uninstalls there what UninstallPlan does here, from every server it ran
// something on. A module without one can't be turned off, or removed
// keeping its data, while its resources run on another server, since
// nothing would stop them there; removing it with its data deletes them
// there, as their reconcilers do, and uninstalls its software.
type ServerTransitionPlanner interface {
	PlanServerTransition(ctx context.Context, req TransitionRequest) (reconcile.Plan, error)
}

// ServerRemovalPlanner is implemented by modules without a
// ServerTransitionPlanner whose removal clears more on a server than
// their resources and software, such as what container engines kept: it
// plans that for another server of a cluster, as PlanTransition does with
// Remove for the panel's own, with the request's Server set, and its steps
// run there after UninstallPlan's, on every server the module ran
// something on. It plans removal alone, so the module still can't be
// turned off, or removed keeping its data, while its resources run on
// another server.
type ServerRemovalPlanner interface {
	PlanServerRemoval(ctx context.Context, req TransitionRequest) (reconcile.Plan, error)
}

// TransitionRequest is what a TransitionPlanner plans for.
type TransitionRequest struct {
	Module *Manifest
	// Server is the other server of a cluster a ServerTransitionPlanner
	// plans for; empty for the panel's own.
	Server store.ID
	// From is the state the module is in, and To the one it goes to: on or
	// off. Remove says the module's software is being uninstalled.
	From, To State
	Remove   bool
	// KeepData says the module's resources stay when it is removed.
	KeepData bool
	// Usage counts the resources that use the module.
	Usage Usage
	// Shared is what other modules still use of what this one names,
	// which turning it off or removing it leaves alone.
	Shared Shared
	// Read gives the planned state of other resources, as for reconcilers.
	Read  store.Reader
	Facts system.MachineFacts
}

// Reconciler returns the reconciler of core.module: it checks the rules
// for turning modules on and off as part of the plan, so the preview says
// why a change can't be made, and applies a change by running the module's
// transition steps and starting or stopping it.
func (m *Manager) Reconciler() reconcile.Reconciler {
	return reconcile.Typed(Kind, moduleReconciler{m: m})
}

type moduleReconciler struct{ m *Manager }

// Turn implements reconcile.InTurn: a module's software comes before what
// uses it.
func (r moduleReconciler) Turn(*store.Resource) reconcile.Turn { return reconcile.TurnModules }

func (r moduleReconciler) Plan(ctx context.Context, obj *store.Object[ModuleSpec, ModuleStatus], req reconcile.Request) (reconcile.Plan, error) {
	plan, err := r.planHere(ctx, obj, req)
	if err != nil || obj.Deleted() {
		return plan, err
	}
	mod, _ := r.m.reg.Get(obj.Spec.Module)
	elsewhere, err := r.m.elsewhere(ctx, mod, obj, req.Read)
	if err != nil {
		return reconcile.Plan{}, err
	}
	for _, sp := range elsewhere {
		effects, err := sp.effects()
		if err != nil {
			return reconcile.Plan{}, err
		}
		plan.Effects = append(plan.Effects, effects...)
	}
	return plan, nil
}

// planHere plans what a transition does on the panel's own server.
func (r moduleReconciler) planHere(ctx context.Context, obj *store.Object[ModuleSpec, ModuleStatus], req reconcile.Request) (reconcile.Plan, error) {
	m := r.m
	if obj.Deleted() {
		return reconcile.Plan{}, nil
	}
	mod, ok := m.reg.Get(obj.Spec.Module)
	if !ok {
		return reconcile.Plan{}, ErrUnknownModule.New("module", obj.Spec.Module)
	}
	man := mod.Manifest()
	if err := man.ValidateSettings(obj.Spec.Settings); err != nil {
		return reconcile.Plan{}, err
	}
	for _, id := range obj.Spec.OptIn {
		if !slices.ContainsFunc(man.Upstream, func(u Upstream) bool { return u.ID == id && u.OptIn }) {
			return reconcile.Plan{}, ErrNotUpstream.New("module", man.Name, "software", id)
		}
	}
	current := obj.Status.State
	if current == "" {
		current = StateOff
	}
	if obj.Spec.Enabled {
		if problems := HardwareProblems(man, req.Facts); len(problems) > 0 {
			return reconcile.Plan{}, ErrHardware.New("module", man.Name, "reason", problems[0].Message)
		}
		for _, dep := range man.Dependencies.Requires {
			on, err := m.plannedOn(ctx, req.Read, dep)
			if err != nil {
				return reconcile.Plan{}, err
			}
			if !on {
				return reconcile.Plan{}, ErrDependency.New("module", man.Name, "needs", m.name(dep))
			}
		}
		if anyOf := man.Dependencies.RequiresAny; len(anyOf) > 0 {
			met := false
			var names []string
			for _, dep := range anyOf {
				on, err := m.plannedOn(ctx, req.Read, dep)
				if err != nil {
					return reconcile.Plan{}, err
				}
				met = met || on
				names = append(names, m.name(dep))
			}
			if !met {
				return reconcile.Plan{}, ErrDependency.New("module", man.Name, "needs", "one of "+strings.Join(names, ", "))
			}
		}
		if current.IsOn() {
			return reconcile.Plan{}, nil
		}
		plan := reconcile.Plan{Effects: turnOnEffects(man, obj.Status, req.Facts.Arch)}
		usage, err := m.usage(ctx, req.Read, man.ID)
		if err != nil {
			return reconcile.Plan{}, err
		}
		if tp, ok := mod.(TransitionPlanner); ok && usage.Resources > 0 {
			extra, err := tp.PlanTransition(ctx, TransitionRequest{Module: man, From: current, To: StateOn, Usage: usage, Read: req.Read, Facts: req.Facts})
			if err != nil {
				return reconcile.Plan{}, err
			}
			plan = merge(plan, extra)
		}
		return plan, nil
	}
	if man.Required {
		return reconcile.Plan{}, ErrRequired.New("module", man.Name)
	}
	dependents, err := m.dependents(ctx, req.Read, man.ID)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if len(dependents) > 0 {
		return reconcile.Plan{}, ErrInUse.New("module", man.Name, "dependents", strings.Join(dependents, ", "))
	}
	removing := obj.Spec.Removed && !obj.Status.Uninstalled
	if !current.IsOn() && !removing {
		return reconcile.Plan{}, nil
	}
	usage, err := m.usage(ctx, req.Read, man.ID)
	if err != nil {
		return reconcile.Plan{}, err
	}
	// What other modules still use stays: it isn't stopped, closed or
	// uninstalled with this one.
	shared, err := m.shared(ctx, req.Read, man.ID)
	if err != nil {
		return reconcile.Plan{}, err
	}
	var plan reconcile.Plan
	tp, planner := mod.(TransitionPlanner)
	if current.IsOn() {
		plan.Effects = m.turnOffEffects(man, current, shared)
		if usage.Resources > 0 {
			if !planner {
				return reconcile.Plan{}, ErrHasResources.New("module", man.Name, "count", usage.Resources)
			}
			extra, err := tp.PlanTransition(ctx, TransitionRequest{Module: man, From: current, To: StateOff, Usage: usage, Shared: shared, Read: req.Read, Facts: req.Facts})
			if err != nil {
				return reconcile.Plan{}, err
			}
			plan = merge(plan, extra)
		}
	}
	if removing {
		plan = merge(plan, UninstallPlan(man, shared))
		if planner {
			extra, err := tp.PlanTransition(ctx, TransitionRequest{
				Module: man, From: current, To: StateOff, Remove: true, KeepData: usage.Resources > 0, Usage: usage, Shared: shared, Read: req.Read, Facts: req.Facts,
			})
			if err != nil {
				return reconcile.Plan{}, err
			}
			plan = merge(plan, extra)
		}
	}
	return plan, nil
}

// merge appends what another plan does to a plan.
func merge(plan, extra reconcile.Plan) reconcile.Plan {
	plan.Steps = append(plan.Steps, extra.Steps...)
	plan.Effects = append(plan.Effects, extra.Effects...)
	plan.Checks = append(plan.Checks, extra.Checks...)
	return plan
}

// serverPlan is what a module's transition does on another server of a
// cluster, whose agent runs its steps.
type serverPlan struct {
	server store.ID
	plan   reconcile.Plan
}

// effects describe what the plan does there, for the preview.
func (sp serverPlan) effects() ([]system.Effect, error) {
	steps, err := agent.PlannedEffects(sp.plan.Steps)
	if err != nil {
		return nil, err
	}
	out := append(slices.Clone(sp.plan.Effects), steps...)
	for i := range out {
		out[i].Server = string(sp.server)
	}
	return out, nil
}

// elsewhere plans what a module's transition does on the other servers of
// a cluster: its ServerTransitionPlanner starts and stops what its
// resources run there, and removing it uninstalls its software from every
// server it ran something on, what another module still uses kept. The
// steps of each server run after those of the panel's own, in the order
// of the servers.
func (m *Manager) elsewhere(ctx context.Context, mod Module, obj *store.Object[ModuleSpec, ModuleStatus], rd store.Reader) ([]serverPlan, error) {
	if mod == nil || obj.Deleted() {
		return nil, nil
	}
	man := mod.Manifest()
	current := obj.Status.State
	if current == "" {
		current = StateOff
	}
	on := obj.Spec.Enabled && !current.IsOn()
	off := !obj.Spec.Enabled && current.IsOn()
	removing := !obj.Spec.Enabled && obj.Spec.Removed && !obj.Status.Uninstalled
	if !on && !off && !removing {
		return nil, nil
	}
	placed, err := m.placed(ctx, rd, man.ID)
	if err != nil {
		return nil, err
	}
	stp, planner := mod.(ServerTransitionPlanner)
	if on && !planner {
		// What its resources run there comes back as they are reconciled
		// again, once the module is on.
		return nil, nil
	}
	if !on && len(placed) > 0 && !planner {
		return nil, ErrElsewhere.New("module", man.Name, "resources", m.describe(ctx, rd, placed))
	}
	var shared Shared
	if !on {
		if shared, err = m.shared(ctx, rd, man.ID); err != nil {
			return nil, err
		}
	}
	plans := map[store.ID]reconcile.Plan{}
	plan := func(server store.ID, req TransitionRequest) error {
		req.Module, req.Server, req.Usage, req.Shared, req.Read = man, server, usageOf(placed[server]), shared, rd
		extra, err := stp.PlanServerTransition(ctx, req)
		if err != nil {
			return err
		}
		plans[server] = merge(plans[server], extra)
		return nil
	}
	// What a module runs on a server outside its resources' reconciles,
	// such as a database server's replica, starts and stops there too.
	targets := sortedServers(placed)
	if planner && (on || off) {
		if targets, err = m.ranOn(ctx, rd, obj, placed); err != nil {
			return nil, err
		}
	}
	for _, server := range targets {
		switch {
		case on:
			if err := plan(server, TransitionRequest{From: current, To: StateOn}); err != nil {
				return nil, err
			}
		case off:
			if err := plan(server, TransitionRequest{From: current, To: StateOff}); err != nil {
				return nil, err
			}
			if len(placed[server]) > 0 {
				// The cluster closes the module's ports there once it is off.
				plans[server] = merge(plans[server], reconcile.Plan{Effects: closedPorts(man, shared)})
			}
		}
	}
	if removing {
		servers, err := m.ranOn(ctx, rd, obj, placed)
		if err != nil {
			return nil, err
		}
		// The data is kept wherever it is when the module keeps its
		// resources, as on the panel's own server, even what it keeps on
		// a server none of them runs on, such as its snapshots there.
		usage, err := m.usage(ctx, rd, man.ID)
		if err != nil {
			return nil, err
		}
		remover, removes := mod.(ServerRemovalPlanner)
		for _, server := range servers {
			plans[server] = merge(plans[server], UninstallPlan(man, shared))
			if planner {
				if err := plan(server, TransitionRequest{From: current, To: StateOff, Remove: true, KeepData: usage.Resources > 0}); err != nil {
					return nil, err
				}
			} else if removes {
				extra, err := remover.PlanServerRemoval(ctx, TransitionRequest{
					Module: man, Server: server, From: current, To: StateOff, Remove: true, KeepData: usage.Resources > 0,
					Usage: usageOf(placed[server]), Shared: shared, Read: rd,
				})
				if err != nil {
					return nil, err
				}
				plans[server] = merge(plans[server], extra)
			}
		}
	}
	var out []serverPlan
	for _, server := range sortedServers(plans) {
		if p := plans[server]; len(p.Steps) > 0 || len(p.Effects) > 0 {
			out = append(out, serverPlan{server: server, plan: p})
		}
	}
	return out, nil
}

// placed lists the module's resources that run on other servers of a
// cluster, by server.
func (m *Manager) placed(ctx context.Context, rd store.Reader, id string) (map[store.ID][]*store.Resource, error) {
	out := map[store.ID][]*store.Resource{}
	for _, kind := range m.KindsOf(id) {
		if err := m.each(ctx, rd, kind, func(r *store.Resource) {
			if r.Server != "" {
				out[r.Server] = append(out[r.Server], r)
			}
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ranOn lists the other servers of a cluster a module's software may be
// installed on: those its resources run on, and those it ran something on
// before that are still in the cluster.
func (m *Manager) ranOn(ctx context.Context, rd store.Reader, obj *store.Object[ModuleSpec, ModuleStatus], placed map[store.ID][]*store.Resource) ([]store.ID, error) {
	servers := sortedServers(placed)
	before := append(slices.Clone(obj.Status.Servers), m.serversOf(obj.Spec.Module)...)
	if len(before) == 0 {
		return servers, nil
	}
	cluster, err := m.clusterServers(ctx, rd)
	if err != nil {
		return nil, err
	}
	for _, server := range before {
		// A server that left the cluster took what it had with it.
		if _, joined := cluster[server]; joined && !slices.Contains(servers, server) {
			servers = append(servers, server)
		}
	}
	slices.Sort(servers)
	return servers, nil
}

// clusterServers names the other servers of a cluster by ID: none while
// no module provides cluster.servers.
func (m *Manager) clusterServers(ctx context.Context, rd store.Reader) (map[store.ID]string, error) {
	reg := m.opts.Services.Capabilities
	if reg == nil {
		return nil, nil
	}
	servers, err := capabilities.Servers.Get(reg)
	if err != nil {
		return nil, nil
	}
	list, err := servers.Servers(ctx, rd)
	if err != nil {
		return nil, err
	}
	out := map[store.ID]string{}
	for _, s := range list {
		if s.ID != "" {
			out[s.ID] = s.Name
		}
	}
	return out, nil
}

// usageOf counts resources by kind.
func usageOf(resources []*store.Resource) Usage {
	u := Usage{}
	for _, r := range resources {
		if u.Kinds == nil {
			u.Kinds = map[string]int{}
		}
		u.Kinds[r.Kind]++
		u.Resources++
	}
	return u
}

func sortedServers[T any](by map[store.ID]T) []store.ID {
	out := slices.Collect(maps.Keys(by))
	slices.Sort(out)
	return out
}

// describe names a module's resources on other servers for a message,
// such as "database server shared on db1", the first few of them.
func (m *Manager) describe(ctx context.Context, rd store.Reader, placed map[store.ID][]*store.Resource) string {
	const most = 5
	cluster, _ := m.clusterServers(ctx, rd)
	var names []string
	for _, server := range sortedServers(placed) {
		where := cluster[server]
		if where == "" {
			where = string(server)
		}
		var here []string
		for _, r := range placed[server] {
			here = append(here, m.kindTitle(r.Kind)+" "+m.title(r)+" on "+where)
		}
		slices.Sort(here)
		names = append(names, here...)
	}
	if len(names) > most {
		return strings.Join(names[:most], ", ") + fmt.Sprintf(" and %d more", len(names)-most)
	}
	return strings.Join(names, ", ")
}

// kindTitle is what people call a kind's resources, such as "site".
func (m *Manager) kindTitle(kind string) string {
	if k, ok := m.kindRegistry().Get(kind); ok {
		return strings.ToLower(k.Info().Title)
	}
	return kind
}

// title is what a resource is called: its kind's title field, or its ID.
func (m *Manager) title(r *store.Resource) string {
	k, ok := m.kindRegistry().Get(r.Kind)
	if !ok {
		return string(r.ID)
	}
	return k.Info().TitleOf(r.ID, r.Spec)
}

// kindRegistry is the panel's kinds.
func (m *Manager) kindRegistry() *store.KindRegistry {
	if kinds := m.opts.Services.Kinds; kinds != nil {
		return kinds
	}
	return store.Kinds()
}

// onServer runs a module's steps on another server of a cluster: through
// the executor, which reports them to the job, when it reaches other
// servers, and straight to the server's agent otherwise.
type onServer struct {
	m      *Manager
	ex     reconcile.Executor
	owner  store.ID
	server store.ID
	// module is the module's name, for saying what waits for the server.
	module string
}

func (o onServer) Run(ctx context.Context, steps []agent.Step) ([]agent.StepResult, error) {
	if len(steps) == 0 {
		return nil, nil
	}
	if se, ok := o.ex.(reconcile.ServerExecutor); ok {
		ex, err := se.OnServer(ctx, o.server)
		if err != nil {
			return nil, o.unreachable(ctx, err)
		}
		results, err := ex.Run(ctx, steps)
		return results, o.lost(ctx, err)
	}
	svc := o.m.opts.Services
	client, err := capabilities.AgentOf(ctx, svc.Capabilities, svc.Agent, o.server)
	if err != nil {
		return nil, o.unreachable(ctx, err)
	}
	results, err := agent.Execute(ctx, client, steps, agent.CallOptions{Owner: o.owner}, nil)
	return results, o.lost(ctx, err)
}

// lost is what running the steps failed with: that the server isn't
// reached when its agent wasn't, and what a step failed with otherwise.
func (o onServer) lost(ctx context.Context, err error) error {
	if !agent.ErrUnreachable.Is(err) {
		return err
	}
	return o.unreachable(ctx, err)
}

// unreachable says, in the module's status, that its transition waits for
// the server, which it names: the module keeps its state, and the
// transition is tried again, until the server answers or leaves the
// cluster, which nothing else would tell from a transition that is stuck.
func (o onServer) unreachable(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return err
	}
	name := string(o.server)
	if names, _ := o.m.clusterServers(ctx, o.m.opts.Services.Store); names[o.server] != "" {
		name = names[o.server]
	}
	return ErrUnreachable.Wrap(err, "module", o.module, "server", name, "reason", i18n.From(err).Message)
}

// name returns a module's name, or its id when it isn't registered.
func (m *Manager) name(id string) string {
	if man, err := m.manifest(id); err == nil {
		return man.Name
	}
	return id
}

func (r moduleReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	m := r.m
	obj, err := Kind.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	mod, ok := m.reg.Get(obj.Spec.Module)
	if !ok {
		return reconcile.ActionPlan{}, ErrUnknownModule.New("module", obj.Spec.Module)
	}
	man := mod.Manifest()
	spec := obj.Spec
	switch req.Action {
	case ActionTurnOn:
		if spec.Enabled {
			// It is still turning on, didn't start, or came on after the
			// change set that turns it on with a module that needs it was
			// made out: applying this reconciles it again, after the turn on
			// under way, so what comes on with it does so after it. Who asks
			// for a module that is on is told so before there is a change
			// set (Manager.TurnOnRequest).
			return reconcile.ActionPlan{}, nil
		}
		spec.Enabled, spec.Removed = true, false
	case ActionTurnOff:
		if !spec.Enabled {
			return reconcile.ActionPlan{}, ErrAlreadyOff.New("module", man.Name)
		}
		spec.Enabled = false
	case ActionRemove:
		var in RemoveInput
		if err := json.Unmarshal(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, i18n.ErrBadRequest.Wrap(err, "reason", err.Error())
		}
		if !confirms(man, in.Confirm) {
			return reconcile.ActionPlan{}, ErrConfirm.New("name", man.Name)
		}
		if man.Required {
			return reconcile.ActionPlan{}, ErrRequired.New("module", man.Name)
		}
		usage, err := m.usage(ctx, req.Read, man.ID)
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		if !in.KeepData && usage.Resources > 0 {
			return reconcile.ActionPlan{}, ErrRemoveResources.New("module", man.Name, "count", usage.Resources)
		}
		// The module's reconciler uninstalls the software once the spec
		// says it was removed, so the module shows as being removed while
		// it does.
		spec.Enabled, spec.Removed = false, true
	default:
		return reconcile.ActionPlan{}, fmt.Errorf("modules: core.module has no action %q", req.Action)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	return reconcile.ActionPlan{Spec: raw}, nil
}

// Apply runs the transition steps, starts or stops the module and reports
// its state, its usage, the software found installed and whether the
// machine can run it.
func (r moduleReconciler) Apply(ctx context.Context, obj *store.Object[ModuleSpec, ModuleStatus], plan reconcile.Plan, ex reconcile.Executor) (ModuleStatus, error) {
	m := r.m
	st := obj.Status
	id := obj.Spec.Module
	now := m.opts.Now().UTC()
	from := st.State
	if from == "" {
		from = StateOff
	}
	mod, ok := m.reg.Get(id)
	if !ok {
		err := ErrUnknownModule.New("module", id)
		st.Phase, st.Message, st.Code, st.Params = store.PhaseFailed, err.Message, err.Code, err.Params
		return st, err
	}
	man := mod.Manifest()
	if obj.Deleted() {
		_ = m.turnOff(ctx, id)
		return st, nil
	}
	// What the transition does on other servers of a cluster runs after
	// what it does here.
	elsewhere, err := m.elsewhere(ctx, mod, obj, m.opts.Services.Store)
	if err != nil {
		e := i18n.From(err)
		st.Phase, st.Message, st.Code, st.Params = store.PhaseFailed, e.Message, e.Code, e.Params
		return st, err
	}
	// The way to the new state is shown while it takes time.
	removing := obj.Spec.Removed && !st.Uninstalled
	busy := len(plan.Steps) > 0 || len(elsewhere) > 0
	switch {
	case !obj.Spec.Enabled && removing && busy:
		m.writeState(ctx, obj, StateRemoving)
	case !obj.Spec.Enabled && from.IsOn() && busy:
		m.writeState(ctx, obj, StateStopping)
	}
	err = reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, now)
	for i := 0; err == nil && i < len(elsewhere); i++ {
		sp := elsewhere[i]
		err = reconcile.ApplySteps(ctx, obj.Generation, sp.plan, onServer{m: m, ex: ex, owner: obj.ID, server: sp.server, module: man.Name}, &st.Status, now)
	}
	if err != nil {
		// The status recorded keeps the state it was in.
		st.Servers = m.serversOf(id)
		m.recordStatus(ctx, obj, st)
		return st, err
	}
	st.Uninstalled = obj.Spec.Removed
	if removing && !obj.Spec.Enabled {
		// Its software is gone from every server it ran something on.
		m.forgetServers(id)
	}
	st.Servers = m.serversOf(id)
	usage, uerr := m.usage(ctx, m.opts.Services.Store, id)
	if uerr == nil {
		st.Usage = usage
	}
	to := StateOff
	if obj.Spec.Enabled {
		if err := m.start(ctx, id); err != nil {
			e := i18n.From(err)
			st.Phase, st.Message, st.Code, st.Params = store.PhaseFailed, e.Message, e.Code, e.Params
			st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "StartFailed", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: obj.Generation}, now)
			st.State, st.Started = StateOff, false
			m.recordStatus(ctx, obj, st)
			return st, err
		}
		to = StateOn
		if st.Usage.Resources > 0 {
			to = StateActive
		}
	} else if err := m.turnOff(ctx, id); err != nil {
		e := i18n.From(err)
		st.Phase, st.Message, st.Code, st.Params = store.PhaseFailed, e.Message, e.Code, e.Params
		m.recordStatus(ctx, obj, st)
		return st, err
	}
	st.Started = m.Started(id)
	if m.opts.Facts != nil {
		if facts, err := m.opts.Facts(ctx); err == nil {
			st.HardwareProblems = hardwareMessages(HardwareProblems(man, facts))
		}
	}
	if installed, err := m.installed(ctx, ex, man); err == nil {
		st.Installed = installed
	}
	if to != from || st.Since == nil {
		st.Since = &now
	}
	st.State = to
	m.recordStatus(ctx, obj, st)
	switch {
	case to.IsOn() && !from.IsOn():
		m.notify(ctx, hooks.ModuleOn(id), Transition{Module: id, From: from, To: to})
		m.enqueueResources(ctx, id)
	case !to.IsOn() && from.IsOn():
		m.notify(ctx, hooks.ModuleOff(id), Transition{Module: id, From: from, To: to})
	}
	return st, nil
}

// recordStatus stores a status Apply returns, as the runner does again
// once Apply returns, and only then updates the cache from it, under the
// lock counting what uses the module takes. Counting puts the state it
// finds stored in the cache: one between the cache taking the new state
// and the status saying so put the old state back, where it stayed.
func (m *Manager) recordStatus(ctx context.Context, obj *store.Object[ModuleSpec, ModuleStatus], st ModuleStatus) {
	if s := m.opts.Services.Store; s != nil {
		m.statusMu.Lock()
		defer m.statusMu.Unlock()
		if err := store.SetStatus(context.WithoutCancel(ctx), s, obj.ID, st); err != nil {
			m.opts.Log.Warn("recording a module's state", "module", obj.Spec.Module, "error", err)
		}
	}
	m.remember(&store.Object[ModuleSpec, ModuleStatus]{Meta: obj.Meta, Spec: obj.Spec, Status: st})
}

// writeState records a passing state, such as stopping, while a transition
// runs.
func (m *Manager) writeState(ctx context.Context, obj *store.Object[ModuleSpec, ModuleStatus], s State) {
	st := obj.Status
	st.State = s
	m.setState(obj.Spec.Module, s)
	if m.opts.Services.Store == nil {
		return
	}
	m.statusMu.Lock()
	defer m.statusMu.Unlock()
	st.Servers = m.serversOf(obj.Spec.Module)
	if err := store.SetStatus(context.WithoutCancel(ctx), m.opts.Services.Store, obj.ID, st); err != nil {
		m.opts.Log.Warn("recording a module's state", "module", obj.Spec.Module, "error", err)
	}
}

// enqueueResources has the module's resources reconciled again once it is
// on, so what a module kept while it was off comes back.
func (m *Manager) enqueueResources(ctx context.Context, id string) {
	if m.opts.Enqueue == nil {
		return
	}
	for _, kind := range m.KindsOf(id) {
		_ = m.each(ctx, m.opts.Services.Store, kind, func(r *store.Resource) { m.opts.Enqueue(r.ID, "module turned on") })
	}
}

// installed finds which of the module's upstream software is on the
// server: Debian packages it names exactly, and the runtime directories of
// archives. Each check runs as a plan of its own, since a runtime directory
// that isn't there fails its step, and says what it looks for, so the job's
// log tells the checks apart.
func (m *Manager) installed(ctx context.Context, ex reconcile.Executor, man *Manifest) ([]string, error) {
	var steps []agent.Step
	var owners []string
	for _, u := range man.Upstream {
		title := "Look for " + u.Name
		switch u.Source.Type {
		case "debian", "apt-repository":
			names := exactPackages(u)
			if len(names) == 0 {
				continue
			}
			steps = append(steps, agent.QueryPackages.Titled(title, agent.QueryPackagesInput{Names: names, InstalledOnly: true}))
			owners = append(owners, u.ID)
		case "vendor-archive", "racksail-build":
			steps = append(steps, agent.StatPath.Titled(title, agent.PathInput{Path: RuntimeDir(u.ID, "")}))
			owners = append(owners, u.ID)
		}
	}
	if len(steps) == 0 {
		return nil, nil
	}
	var found []string
	for i, s := range steps {
		results, err := ex.Run(ctx, []agent.Step{s})
		if err != nil {
			// A runtime directory that doesn't exist isn't installed.
			if s.Op == agent.StatPath.Name() {
				continue
			}
			return nil, err
		}
		if len(results) == 0 {
			continue
		}
		switch s.Op {
		case agent.QueryPackages.Name():
			var q agent.PackageQuery
			if json.Unmarshal(results[0].Output, &q) == nil && len(q.Installed) > 0 {
				found = append(found, owners[i])
			}
		default:
			var info agent.PathInfo
			if json.Unmarshal(results[0].Output, &info) == nil && info.Exists {
				found = append(found, owners[i])
			}
		}
	}
	return found, nil
}

// Gate wraps the reconciler of a module's kind so that, while the module is
// off, reconciling one of its resources leaves the server alone: the
// periodic resync doesn't start what turning the module off stopped.
// Deleting a resource still removes what it set up.
func (m *Manager) Gate(rec reconcile.Reconciler) reconcile.Reconciler {
	g := &gated{m: m, rec: rec}
	if mg, ok := rec.(reconcile.StatusMerger); ok {
		return &gatedMerger{gated: g, mg: mg}
	}
	return g
}

// gatedMerger is the gated reconciler of a kind whose status the runner
// merges into the one stored, as the kind's reconciler merges it.
type gatedMerger struct {
	*gated
	mg reconcile.StatusMerger
}

func (g *gatedMerger) MergeStatus(ctx context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	return g.mg.MergeStatus(ctx, stored, applied)
}

type gated struct {
	m   *Manager
	rec reconcile.Reconciler
}

func (g *gated) Kind() string { return g.rec.Kind() }

// off reports whether a resource's module is off.
func (g *gated) off(res *store.Resource) bool {
	if res == nil || res.Deleted() {
		return false
	}
	id, ok := g.m.ModuleOf(res.Kind)
	return ok && !g.m.State(id).IsOn() && !g.m.Enabled(id)
}

func (g *gated) Plan(ctx context.Context, req reconcile.Request) (reconcile.Plan, error) {
	if g.off(req.Resource) {
		return reconcile.Plan{}, nil
	}
	return g.rec.Plan(ctx, req)
}

func (g *gated) Apply(ctx context.Context, req reconcile.Request, plan reconcile.Plan, ex reconcile.Executor) (any, error) {
	if g.off(req.Resource) && len(plan.Steps) == 0 {
		status := req.Resource.Status
		if len(status) == 0 {
			status = json.RawMessage("{}")
		}
		return status, nil
	}
	// What runs on another server of a cluster may install the module's
	// software there, which removing the module uninstalls.
	if res := req.Resource; res != nil && res.Server != "" && !res.Deleted() && len(plan.Steps) > 0 {
		if id, ok := g.m.ModuleOf(res.Kind); ok {
			if err := g.m.RanOn(ctx, id, res.Server); err != nil {
				g.m.opts.Log.Warn("recording where a module runs something", "module", id, "server", res.Server, "error", err)
			}
		}
	}
	return g.rec.Apply(ctx, req, plan, ex)
}

func (g *gated) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	if p, ok := g.rec.(reconcile.ActionPlanner); ok {
		return p.PlanAction(ctx, req)
	}
	return reconcile.ActionPlan{}, nil
}

func (g *gated) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	if a, ok := g.rec.(reconcile.ActionApplier); ok {
		return a.ApplyAction(ctx, req)
	}
	return nil, nil
}

func (g *gated) Concurrency() int {
	if l, ok := g.rec.(reconcile.Limiter); ok {
		return l.Concurrency()
	}
	return 0
}

// Turn passes on the turn the gated reconciler gives a resource.
func (g *gated) Turn(res *store.Resource) reconcile.Turn {
	if i, ok := g.rec.(reconcile.InTurn); ok {
		return i.Turn(res)
	}
	return reconcile.TurnRest
}

func (g *gated) Notify(ctx context.Context, before *store.Resource, applied json.RawMessage) []reconcile.Dependent {
	if n, ok := g.rec.(reconcile.Notifier); ok {
		return n.Notify(ctx, before, applied)
	}
	return nil
}

// Hooks are the manager's own hooks: only the panel adds modules, nobody
// deletes them, and nothing of a module that is off can be created or
// changed until it is turned on.
func (m *Manager) Hooks() []hooks.Registration {
	const owner = hooks.OwnerCore + ":modules"
	// Refusals name the panel rather than the hook's owner, which means
	// nothing to the people reading them.
	const label = "Racksail"
	return []hooks.Registration{
		{
			Point: hooks.KindPoint(Kind.Name(), "create", "validate"), Kind: hooks.Validate, Owner: owner, Label: label, Security: true, Priority: -1000,
			OnValidate: func(ctx context.Context, c *hooks.Context) error {
				if c.Actor == nil || c.Actor.Type != auth.ActorSystem {
					return ErrCreatedBySystem.New()
				}
				return m.knownModule(c.Change)
			},
		},
		{
			Point: hooks.KindPoint(Kind.Name(), "update", "validate"), Kind: hooks.Validate, Owner: owner, Label: label, Security: true, Priority: -1000,
			OnValidate: func(ctx context.Context, c *hooks.Context) error { return m.knownModule(c.Change) },
		},
		{
			Point: hooks.KindPoint(Kind.Name(), "delete", "validate"), Kind: hooks.Validate, Owner: owner, Label: label, Security: true, Priority: -1000,
			OnValidate: func(ctx context.Context, c *hooks.Context) error {
				var spec ModuleSpec
				_ = json.Unmarshal(c.Change.Before, &spec)
				return ErrNotDeletable.New("module", m.name(spec.Module))
			},
		},
		{
			Point: "*.*.*.validate", Kind: hooks.Validate, Owner: owner, Label: label, Security: true, Priority: -1000,
			OnValidate: func(ctx context.Context, c *hooks.Context) error { return m.refuseWhileOff(c) },
		},
	}
}

// knownModule refuses a core.module change for a module this binary
// doesn't have.
func (m *Manager) knownModule(ch *changeset.ResourceChange) error {
	if ch == nil {
		return nil
	}
	var spec ModuleSpec
	if err := json.Unmarshal(ch.After, &spec); err != nil {
		return i18n.Invalid(i18n.Field("spec", i18n.ErrBadValue, "reason", "the spec isn't a module's"))
	}
	if _, ok := m.reg.Get(spec.Module); !ok {
		return ErrUnknownModule.New("module", spec.Module)
	}
	return nil
}

// refuseWhileOff refuses creating, changing or acting on a resource of a
// module that is off, unless the same change set turns it on first. The
// change set holds the changes planned before this one.
func (m *Manager) refuseWhileOff(c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Op == changeset.OpDelete {
		return nil
	}
	id, ok := m.ModuleOf(ch.Kind)
	if !ok {
		return nil
	}
	on := m.Enabled(id)
	if rid, ok := m.Resource(id); ok && c.ChangeSet != nil {
		for i := range c.ChangeSet.Changes {
			other := &c.ChangeSet.Changes[i]
			if other == ch || other.ID != rid {
				continue
			}
			var spec ModuleSpec
			if json.Unmarshal(other.After, &spec) == nil {
				on = spec.Enabled
			}
		}
	}
	if !on {
		return ErrOff.New("module", m.name(id))
	}
	return nil
}

// RuntimeDir is where a version of upstream software unpacked from an
// archive lives; without a version, the directory of all its versions.
func RuntimeDir(upstream, version string) string {
	dir := system.RuntimesDir + "/" + upstream
	if version != "" {
		dir += "/" + version
	}
	return dir
}

// isPattern reports whether a package name in a manifest is a pattern,
// such as php*-fpm.
func isPattern(name string) bool { return strings.ContainsAny(name, "*?[") }

// exactPackages lists the packages an upstream entry names without
// patterns.
func exactPackages(u Upstream) []string {
	var out []string
	for _, p := range u.Source.Packages {
		if !isPattern(p) {
			out = append(out, p)
		}
	}
	return out
}

// UninstallPlan is what removing a module uninstalls on its own: the
// Debian packages its manifest names exactly, the vendor repositories it
// added and the runtime directories of the archives it unpacked, except
// what shared says other modules still use, which the plan's effects list
// as kept. Every step does nothing for software that isn't there.
func UninstallPlan(man *Manifest, shared Shared) reconcile.Plan {
	var plan reconcile.Plan
	for _, u := range man.Upstream {
		switch u.Source.Type {
		case "debian", "apt-repository":
			// The repository goes first, as apt does nothing at all while
			// one keeps it from reading its sources.
			if u.Source.Type == "apt-repository" {
				if by, ok := shared.Source(u.ID); ok {
					plan.Effects = append(plan.Effects, kept(system.EffectPackage, "the "+u.Name+" package repository", by))
				} else {
					plan.Steps = append(plan.Steps, agent.RemoveAptSource.Titled("Remove the "+u.Name+" package repository", agent.SourceInput{Name: u.ID}))
				}
			}
			names, keep := sharedPackages(u, shared)
			plan.Effects = append(plan.Effects, keep...)
			if len(names) > 0 {
				plan.Steps = append(plan.Steps, agent.RemovePackages.Titled("Uninstall "+u.Name, agent.RemovePackagesInput{Names: names, Purge: true, Noted: u.KeepExisting}))
			}
		case "vendor-archive", "racksail-build":
			if by, ok := shared.Runtime(u.ID); ok {
				plan.Effects = append(plan.Effects, kept(system.EffectFile, RuntimeDir(u.ID, ""), by))
				continue
			}
			plan.Steps = append(plan.Steps, agent.RemovePath.Titled("Remove "+u.Name, agent.RemovePathInput{Path: RuntimeDir(u.ID, ""), Recursive: true}))
		}
	}
	return plan
}
