package databases

import (
	"context"
	"encoding/json"

	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Measuring records what servers and databases hold, where databases
// stand against their quotas and what queries servers ran slowly, and a
// database's actions its size and dumps, while a reconcile of the same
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
// fields every status has and what it sets up: the engine that made the
// data, the unit, the socket and port, and where the replica is kept.
// Measuring records what the server holds and the queries it ran slowly,
// which stays as it was recorded meanwhile, so the next look at the slow
// queries doesn't find, and announce, the same ones again.
func (r *serverReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var st ServerStatus
	if err := json.Unmarshal(applied, &st); err != nil {
		return nil, false, err
	}
	cur, err := Server.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	was := cur.Status
	st.Databases, st.SizeBytes, st.Connections, st.MeasuredAt = was.Databases, was.SizeBytes, was.Connections, was.MeasuredAt
	st.SlowQueries, st.SlowLogOffset, st.SlowCheckedAt, st.SlowResetAt = was.SlowQueries, was.SlowLogOffset, was.SlowCheckedAt, was.SlowResetAt
	out, err := json.Marshal(st)
	return out, false, err
}

// MergeStatus implements reconcile.StatusMerger. A reconcile owns the
// fields every status has and whether the database's source was copied.
// Measuring records its size and where it stands against its quota, and
// its actions its size and dumps, which stays as it was recorded
// meanwhile: a database measuring locked stays locked, so its users'
// next reconcile keeps the lock, and a dump just made can be restored.
func (r *databaseReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var st DatabaseStatus
	if err := json.Unmarshal(applied, &st); err != nil {
		return nil, false, err
	}
	cur, err := Database.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	was := cur.Status
	st.SizeBytes, st.Tables, st.MeasuredAt = was.SizeBytes, was.Tables, was.MeasuredAt
	st.QuotaPercent, st.Warning, st.WriteLocked, st.LockedAt = was.QuotaPercent, was.Warning, was.WriteLocked, was.LockedAt
	st.Dumps = was.Dumps
	out, err := json.Marshal(st)
	return out, false, err
}
