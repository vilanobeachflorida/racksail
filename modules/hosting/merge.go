package hosting

import (
	"context"
	"encoding/json"

	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Telling a billing system records how it went in its connection's
// status, sending a notice records whom it reached, and a usage round
// records what a reseller's accounts use, while a reconcile of the same
// resource may run, so the runner merges what a reconcile returns into
// the status stored by then rather than writing over it.

// merged is a reconciler as the runner sees it, whose status is merged by
// m, keeping the actions and the limit of the reconciler it wraps.
func merged(rec reconcile.Reconciler, m reconcile.StatusMerger) reconcile.Reconciler {
	w := merging{Reconciler: rec, m: m}
	ap, planner := rec.(reconcile.ActionPlanner)
	aa, applier := rec.(reconcile.ActionApplier)
	switch {
	case planner && applier:
		return mergingActions{mergingPlanner: mergingPlanner{merging: w, ap: ap}, aa: aa}
	case planner:
		return mergingPlanner{merging: w, ap: ap}
	}
	return w
}

type merging struct {
	reconcile.Reconciler
	m reconcile.StatusMerger
}

func (r merging) MergeStatus(ctx context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	return r.m.MergeStatus(ctx, stored, applied)
}

func (r merging) Concurrency() int {
	if l, ok := r.Reconciler.(reconcile.Limiter); ok {
		return l.Concurrency()
	}
	return 0
}

type mergingPlanner struct {
	merging
	ap reconcile.ActionPlanner
}

func (r mergingPlanner) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	return r.ap.PlanAction(ctx, req)
}

type mergingActions struct {
	mergingPlanner
	aa reconcile.ActionApplier
}

func (r mergingActions) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	return r.aa.ApplyAction(ctx, req)
}

// MergeStatus implements reconcile.StatusMerger. A reconcile owns the
// fields every status has: whether the provider is there. What telling
// the billing system recorded meanwhile, the notices sent, held and given
// up and the last error, stays.
func (r *billingReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var st BillingStatus
	if err := json.Unmarshal(applied, &st); err != nil {
		return nil, false, err
	}
	cur, err := Billing.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	common := st.Status
	st = cur.Status
	st.Status = common
	out, err := json.Marshal(st)
	return out, false, err
}

// MergeStatus implements reconcile.StatusMerger. A reconcile owns the
// fields every status has; when the notice was sent and whom it reached
// is what sending it recorded, which stays.
func (r *noticeReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var st NoticeStatus
	if err := json.Unmarshal(applied, &st); err != nil {
		return nil, false, err
	}
	cur, err := Notice.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	common := st.Status
	st = cur.Status
	st.Status = common
	out, err := json.Marshal(st)
	return out, false, err
}

// MergeStatus implements reconcile.StatusMerger. A reconcile owns what it
// works out itself, the accounts and what they were given, the name
// servers, addresses and panel; what the accounts use is a usage round's,
// which stays as the last round totalled it.
func (r *resellerReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var st ResellerStatus
	if err := json.Unmarshal(applied, &st); err != nil {
		return nil, false, err
	}
	cur, err := Reseller.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	st.Usage, st.UsageAt = cur.Status.Usage, cur.Status.UsageAt
	out, err := json.Marshal(st)
	return out, false, err
}
