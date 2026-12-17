package ai

import (
	"context"
	"fmt"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// providerReconciler keeps a provider's status: nothing runs on the
// server for it, and its API is reached when the assistant asks it
// something.
type providerReconciler struct{ m *Module }

func (r *providerReconciler) Plan(ctx context.Context, obj *store.Object[ProviderSpec, ProviderStatus], req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (r *providerReconciler) Apply(ctx context.Context, obj *store.Object[ProviderSpec, ProviderStatus], plan reconcile.Plan, ex reconcile.Executor) (ProviderStatus, error) {
	st := obj.Status
	if err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.clock()); err != nil || obj.Deleted() {
		return st, err
	}
	st.Endpoint = obj.Spec.endpoint()
	switch {
	case obj.Spec.Disabled:
		st.Message = "Turned off; the assistant leaves it alone."
	case obj.Spec.Type == TypeAddon && !r.m.addonProvides(obj.Spec.Addon):
		// The add-on may come back, so the provider stays, unusable.
		e := ErrAddonProvider.New("addon", obj.Spec.Addon)
		st.Phase, st.Message, st.Code, st.Params = store.PhaseDegraded, e.Message, e.Code, e.Params
		st.SetCondition(store.Condition{Type: reconcile.ConditionReady, Status: store.ConditionFalse, Reason: "Degraded", Message: e.Message, Code: e.Code, Params: e.Params, ObservedGeneration: obj.Generation}, r.m.clock())
	case obj.Spec.Type == TypeAddon:
		st.Message = i18n.Format("{count, plural, one {Offers # model} other {Offers # models}} through the add-on's provider {addon}.",
			map[string]any{"count": len(obj.Spec.Models), "addon": obj.Spec.Addon})
	default:
		st.Message = i18n.Format("{count, plural, one {Offers # model.} other {Offers # models.}}", map[string]any{"count": len(obj.Spec.Models)})
	}
	return st, nil
}

// modelReconciler downloads a model's file and removes it once the model
// is deleted.
type modelReconciler struct{ m *Module }

// Concurrency implements reconcile.Limiter: one download at a time, so a
// second doesn't halve the first's speed and both finish later.
func (r *modelReconciler) Concurrency() int { return 1 }

func (r *modelReconciler) Plan(ctx context.Context, obj *store.Object[ModelSpec, ModelStatus], req reconcile.Request) (reconcile.Plan, error) {
	p := modelPath(obj.Spec.Name)
	if obj.Deleted() {
		return reconcile.Plan{Steps: []agent.Step{RemoveModel.Titled("Remove "+titleOf(obj.Spec), ModelFile{Path: p})}}, nil
	}
	return reconcile.Plan{Steps: []agent.Step{
		DownloadModel.Titled("Download "+titleOf(obj.Spec), DownloadInput{URL: obj.Spec.URL, SHA256: obj.Spec.SHA256, Size: obj.Spec.SizeBytes, Path: p}),
	}}, nil
}

func (r *modelReconciler) Apply(ctx context.Context, obj *store.Object[ModelSpec, ModelStatus], plan reconcile.Plan, ex reconcile.Executor) (ModelStatus, error) {
	st := obj.Status
	if err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.clock()); err != nil || obj.Deleted() {
		return st, err
	}
	st.Path, st.DownloadedBytes, st.Verified = modelPath(obj.Spec.Name), obj.Spec.SizeBytes, true
	st.Message = "Downloaded and verified."
	speed, at, ok, err := r.m.records().Speed(ctx, obj.ID)
	if err != nil {
		return st, err
	}
	if ok {
		st.TokensPerSecond, st.PromptPerSecond, st.TestedAt = speed.TokensPerSecond, speed.PromptPerSecond, at
	}
	return st, nil
}

// PlanAction implements reconcile.ActionPlanner: a speed test runs
// llama.cpp's benchmark with the model.
func (r *modelReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Model.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	if !obj.Status.Verified {
		return reconcile.ActionPlan{}, ErrModelNotReady.New("model", titleOf(obj.Spec))
	}
	in := speedInput(ctx, req, obj.Spec)
	// The benchmark runs when the change is applied, in ApplyAction, which
	// keeps what it measured; a preview runs nothing.
	return reconcile.ActionPlan{Plan: reconcile.Plan{Effects: []system.Effect{{
		Type: system.EffectService, Action: "run", Target: llamaDir() + "/llama-bench",
		Detail: fmt.Sprintf("%s with %d threads, within %d%% CPU and %d MB at the lowest priority", modelPath(obj.Spec.Name), in.Threads,
			in.CPUPercent, in.MemoryMax>>20),
	}}}}, nil
}

// speedInput is a model's speed test with the local service's settings
// and caps, or the ones the service would have for the model.
func speedInput(ctx context.Context, req reconcile.ActionRequest, model ModelSpec) SpeedInput {
	spec := LocalSpec{}
	if local, err := singleLocal(ctx, req.Read); err == nil && local != nil {
		spec = local.Spec
	}
	s := settingsFor(spec, model, req.Facts)
	return SpeedInput{Path: modelPath(model.Name), Threads: s.Threads, MemoryMax: s.MemoryMax, CPUPercent: s.CPUPercent}
}

// ApplyAction implements reconcile.ActionApplier: it runs the speed test
// and keeps its result, for the model's status and the model picker.
func (r *modelReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	svc := r.m.services()
	if svc == nil || svc.Agent == nil {
		return nil, ErrLocalUnavailable.New()
	}
	obj, err := Model.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	res, err := SpeedTest.Call(ctx, svc.Agent, speedInput(ctx, req, obj.Spec), agent.CallOptions{})
	if err != nil {
		return nil, err
	}
	if err := r.m.records().PutSpeed(ctx, obj.ID, res, r.m.clock()); err != nil {
		return nil, err
	}
	return res, nil
}

func titleOf(s ModelSpec) string {
	if s.Title != "" {
		return s.Title
	}
	return s.Name
}

// singleLocal reads the local model service, nil when it isn't set up.
func singleLocal(ctx context.Context, rd store.Reader) (*store.Object[LocalSpec, LocalStatus], error) {
	list, _, err := Local.List(ctx, rd, store.Query{Kind: Local.Name(), Limit: 1})
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return list[0], nil
}

// localReconciler installs llama.cpp and keeps the local model service's
// units, or removes them when it has no model.
type localReconciler struct{ m *Module }

func (r *localReconciler) Plan(ctx context.Context, obj *store.Object[LocalSpec, LocalStatus], req reconcile.Request) (reconcile.Plan, error) {
	remove := func() reconcile.Plan {
		var steps []agent.Step
		for i := len(llamaUnits) - 1; i >= 0; i-- {
			steps = append(steps, agent.RemoveUnit.Step(agent.UnitInput{Name: llamaUnits[i]}))
		}
		steps = append(steps,
			agent.DeleteUser.Titled("Remove the local model service's user", agent.DeleteUserInput{Name: llamaUser}),
			agent.DeleteGroup.Step(agent.NameInput{Name: llamaUser}),
		)
		return reconcile.Plan{Steps: steps}
	}
	if obj.Deleted() || obj.Spec.Model == "" {
		return remove(), nil
	}
	model, err := Model.Get(ctx, req.Read, obj.Spec.Model)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if model.Deleted() {
		return remove(), nil
	}
	install, err := r.m.installSteps(ctx, req.Read, req.Facts)
	if err != nil {
		return reconcile.Plan{}, err
	}
	units, err := llamaUnitFiles(settingsFor(obj.Spec, model.Spec, req.Facts))
	if err != nil {
		return reconcile.Plan{}, err
	}
	steps := append([]agent.Step{}, install...)
	steps = append(steps,
		agent.EnsureUser.Titled("Make the local model service's user", agent.EnsureUserInput{
			Name: llamaUser, System: true, Locked: true, Home: "/nonexistent", Comment: "Racksail local models",
		}),
		DownloadModel.Titled("Make sure "+titleOf(model.Spec)+" is downloaded", DownloadInput{
			URL: model.Spec.URL, SHA256: model.Spec.SHA256, Size: model.Spec.SizeBytes, Path: modelPath(model.Spec.Name),
		}),
	)
	service := ServiceInput{Stop: []string{llamaUnits[1], llamaUnits[2]}}
	for _, name := range llamaUnits {
		service.Units = append(service.Units, ServiceUnit{Name: name, Content: units[name]})
	}
	socket := llamaUnits[0]
	steps = append(steps,
		// A model or settings switched while the service ran take over once
		// it stops, which it does only when a unit changed.
		EnsureService.Titled("Install the local model service", service),
		agent.EnableUnits.Step(agent.UnitsInput{Names: []string{socket}}),
		agent.StartUnit.Titled("Listen for the assistant's questions", agent.UnitInput{Name: socket}),
	)
	return reconcile.Plan{Steps: steps, Checks: []reconcile.HealthCheck{{Name: "The local model service listens", Type: reconcile.CheckUnit, Target: socket}}}, nil
}

func (r *localReconciler) Apply(ctx context.Context, obj *store.Object[LocalSpec, LocalStatus], plan reconcile.Plan, ex reconcile.Executor) (LocalStatus, error) {
	st := obj.Status
	if err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.clock()); err != nil || obj.Deleted() {
		return st, err
	}
	st.Version, st.Model, st.Socket = "", "", ""
	if obj.Spec.Model == "" {
		st.Message = "No model chosen; the service is off."
		return st, nil
	}
	if svc := r.m.services(); svc != nil {
		if model, err := Model.Get(ctx, svc.Store, obj.Spec.Model); err == nil && !model.Deleted() {
			st.Version, st.Model, st.Socket = llamaRelease.Version, model.Spec.Name, llamaSocket
			st.Message = "Answers with " + titleOf(model.Spec) + " when asked, and stops when idle."
		}
	}
	return st, nil
}

// accessReconciler counts what an account used this month.
type accessReconciler struct{ m *Module }

func (r *accessReconciler) Plan(ctx context.Context, obj *store.Object[AccessSpec, AccessStatus], req reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (r *accessReconciler) Apply(ctx context.Context, obj *store.Object[AccessSpec, AccessStatus], plan reconcile.Plan, ex reconcile.Executor) (AccessStatus, error) {
	st := obj.Status
	if err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.clock()); err != nil || obj.Deleted() {
		return st, err
	}
	used, err := r.m.records().Tokens(ctx, obj.Spec.Account, monthStart(r.m.clock()))
	if err != nil {
		return st, err
	}
	st.UsedTokens = used
	return st, nil
}
