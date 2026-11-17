package automations

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// workflowReconciler keeps a workflow's status, makes sure nobody gives a
// workflow more than they may do themselves, and carries out its actions.
// A workflow runs nothing on the server of its own.
type workflowReconciler struct{ m *Module }

// Plan checks, in the change pipeline, that whoever saves the workflow
// may hand its runs what its identity names, where it belongs, may name
// the person responsible for them, and may tell those it tells.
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
	// The person responsible is one the saver may name, and notifications
	// go only to those who may see the workflow.
	if svc := r.m.services(); svc != nil {
		rd := req.Read
		if rd == nil {
			rd = svc.Store
		}
		if err := checkOwner(ctx, svc, actor, obj); err != nil {
			return reconcile.Plan{}, err
		}
		if err := checkRecipients(ctx, svc, rd, obj.Meta, obj.Spec); err != nil {
			return reconcile.Plan{}, err
		}
	}
	return reconcile.Plan{}, nil
}

// Apply keeps the workflow's status, when its schedules next fire. A
// deleted workflow's runs go with it.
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
		// The preview says so when the queue is full, as starting would.
		if queued, err := r.m.records().Queued(ctx, wf.ID); err == nil && queued >= r.m.settingsOf(ctx).QueueLimit {
			return reconcile.ActionPlan{}, ErrQueueFull.New("name", wf.Spec.Name)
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
		if actor, ok := auth.ActorFrom(ctx); ok && !mayDecide(actor, run.Waiting.Approvers) {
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
	actor, ok := auth.ActorFrom(ctx)
	if !ok {
		actor = asker(ctx, svc, wf.ID, req.Action, req.Input)
	}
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
		return RunOutput(in), nil
	}
	return nil, nil
}

// asker finds who asked for an action being applied. The pipeline applies
// changes without the actor in the context, but the change set applying
// the action names them, so runs say who started, approved or canceled
// them. It is nil when no change set being applied holds the action.
func asker(ctx context.Context, svc *modules.Services, id store.ID, action string, input json.RawMessage) *auth.Actor {
	if svc.Pipeline == nil {
		return nil
	}
	sets, _, err := svc.Pipeline.List(ctx, changeset.ListQuery{State: changeset.StateApplying, Resource: id, Limit: 50})
	if err != nil {
		return nil
	}
	for _, cs := range sets {
		for _, c := range cs.Changes {
			if c.ID == id && c.Op == changeset.OpAction && c.Action == action && c.State == changeset.ChangeStarted && sameJSON(c.Input, input) {
				return cs.Actor
			}
		}
	}
	return nil
}

// sameJSON reports whether two JSON documents hold the same value.
func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return bytes.Equal(a, b)
	}
	return reflect.DeepEqual(x, y)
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

// mayDecide reports whether an actor may decide an approval: a person
// among those it names, or anyone who may approve when it names nobody. A
// run acts for the person responsible for its workflow, but never decides
// in their place: approvals are for people.
func mayDecide(actor *auth.Actor, approvers []store.ID) bool {
	return actor.Type != auth.ActorAutomation && (len(approvers) == 0 || slices.Contains(approvers, actor.Person()))
}
