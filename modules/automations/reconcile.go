package automations

import (
	"context"
	"encoding/json"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// workflowReconciler keeps a workflow's status, makes sure nobody gives a
// workflow more than they may do themselves, and carries out its actions.
// A workflow runs nothing on the server of its own.
type workflowReconciler struct{ m *Module }

// Plan checks, in the change pipeline, that whoever saves the workflow
// may hand its runs what its identity names, where it belongs.
func (r *workflowReconciler) Plan(ctx context.Context, obj *store.Object[WorkflowSpec, WorkflowStatus], req reconcile.Request) (reconcile.Plan, error) {
	if obj.Deleted() {
		return reconcile.Plan{}, nil
	}
	actor, ok := auth.ActorFrom(ctx)
	if !ok {
		return reconcile.Plan{}, nil
	}
	// A workflow changing itself, or another, can't widen what it may do.
	if az, ok := auth.AuthorizerFrom(ctx); ok {
		gc, ok := az.(auth.GrantChecker)
		if !ok {
			return reconcile.Plan{}, i18n.ErrInternal.New()
		}
		if err := gc.CanGrant(ctx, actor, identityGrant(obj.Scope, obj.Spec.Identity)); err != nil {
			return reconcile.Plan{}, err
		}
	}
	return reconcile.Plan{}, nil
}

// Apply keeps the workflow's status: its webhooks' signed addresses and
// when its schedules next fire. A deleted workflow's runs go with it.
func (r *workflowReconciler) Apply(ctx context.Context, obj *store.Object[WorkflowSpec, WorkflowStatus], plan reconcile.Plan, ex reconcile.Executor) (WorkflowStatus, error) {
	st := obj.Status
	now := r.m.clock()
	if err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, now); err != nil {
		return st, err
	}
	if obj.Deleted() {
		rec := r.m.records()
		if err := rec.DeleteRuns(ctx, obj.ID); err != nil {
			return st, err
		}
		return st, rec.DeleteMarks(ctx, markSchedule+string(obj.ID)+"/")
	}
	svc := r.m.services()
	if svc == nil {
		return st, nil
	}
	hooks, err := r.m.webhooks(ctx, svc, obj)
	if err != nil {
		return st, err
	}
	st.Webhooks = hooks
	st.Next = r.m.nextRuns(ctx, obj)
	r.m.kick()
	return st, nil
}

// PlanAction checks an action before it is applied: a run has inputs the
// workflow takes, and a decision is about a run that waits for one.
func (r *workflowReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	wf, err := Workflow.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	switch req.Action {
	case "run":
		var in RunInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		if wf.Spec.Disabled {
			return reconcile.ActionPlan{}, ErrPaused.New("name", wf.Spec.Name)
		}
		if _, err := runInputs(wf.Spec, in.Inputs); err != nil {
			return reconcile.ActionPlan{}, err
		}
		return reconcile.ActionPlan{}, nil
	case "approve", "reject":
		var in DecisionInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		run, err := r.m.records().Run(ctx, in.Run)
		if err != nil || run.Workflow != wf.ID {
			return reconcile.ActionPlan{}, ErrNoRun.New("run", string(in.Run))
		}
		if run.State != RunWaiting || run.Waiting == nil || run.Waiting.Reason != "approval" {
			return reconcile.ActionPlan{}, ErrNotWaiting.New("run", string(in.Run))
		}
		if actor, ok := auth.ActorFrom(ctx); ok && len(run.Waiting.Approvers) > 0 && !containsID(run.Waiting.Approvers, actor.Person()) {
			return reconcile.ActionPlan{}, ErrNotApprover.New()
		}
		return reconcile.ActionPlan{}, nil
	case "cancel":
		var in CancelInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		run, err := r.m.records().Run(ctx, in.Run)
		if err != nil || run.Workflow != wf.ID {
			return reconcile.ActionPlan{}, ErrNoRun.New("run", string(in.Run))
		}
		if finished(run.State) {
			return reconcile.ActionPlan{}, ErrRunEnded.New("run", string(in.Run))
		}
		return reconcile.ActionPlan{}, nil
	case "rotate_webhook":
		var in RotateInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		spec := wf.Spec
		spec.Triggers = append([]Trigger(nil), wf.Spec.Triggers...)
		found := false
		for i := range spec.Triggers {
			if spec.Triggers[i].ID == in.Trigger && spec.Triggers[i].Type == TriggerWebhook {
				spec.Triggers[i].Nonce = newNonce()
				found = true
			}
		}
		if !found {
			return reconcile.ActionPlan{}, ErrNoTrigger.New("trigger", in.Trigger)
		}
		raw, err := json.Marshal(spec)
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		return reconcile.ActionPlan{Spec: raw}, nil
	}
	return reconcile.ActionPlan{}, nil
}

// ApplyAction carries out an action once its change set is applied:
// starting a run, recording a decision, or canceling a run.
func (r *workflowReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	wf, err := Workflow.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	svc := r.m.services()
	if svc == nil {
		return nil, i18n.ErrUnavailable.New("what", "Automations")
	}
	actor, _ := auth.ActorFrom(ctx)
	switch req.Action {
	case "run":
		var in RunInput
		if err := decodeInput(req.Input, &in); err != nil {
			return nil, err
		}
		run, err := r.m.start(ctx, svc, wf, startRequest{Trigger: RunTrigger{Type: TriggerManual, By: actorName(actor)}, Inputs: in.Inputs, DryRun: in.DryRun})
		if err != nil {
			return nil, err
		}
		return RunOutput{Run: run.ID}, nil
	case "approve", "reject":
		var in DecisionInput
		if err := decodeInput(req.Input, &in); err != nil {
			return nil, err
		}
		if err := r.m.decide(ctx, svc, wf, in, req.Action == "approve", actor); err != nil {
			return nil, err
		}
		return RunOutput{Run: in.Run}, nil
	case "cancel":
		var in CancelInput
		if err := decodeInput(req.Input, &in); err != nil {
			return nil, err
		}
		if err := r.m.cancel(ctx, svc, wf, in.Run, actor); err != nil {
			return nil, err
		}
		return RunOutput{Run: in.Run}, nil
	}
	return nil, nil
}

func decodeInput(raw json.RawMessage, v any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return i18n.Invalid(i18n.Field("input", i18n.ErrBadValue, "reason", err.Error()))
	}
	return nil
}

func containsID(list []store.ID, id store.ID) bool {
	for _, v := range list {
		if v == id {
			return true
		}
	}
	return false
}
