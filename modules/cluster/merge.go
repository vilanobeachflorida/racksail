package cluster

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Servers have their join recorded, and moves, standby pairs and the
// standby panel their status written by jobs and by the module's own
// loops, while a reconcile may run, so the runner merges what a reconcile
// returns into the status stored by then rather than writing over it.

// merged is a reconciler as the runner sees it, whose status is merged by
// m, keeping the actions of the reconciler it wraps.
func merged(rec reconcile.Reconciler, m reconcile.StatusMerger) reconcile.Reconciler {
	ap, planner := rec.(reconcile.ActionPlanner)
	aa, applier := rec.(reconcile.ActionApplier)
	if planner && applier {
		return mergingActions{merging: merging{Reconciler: rec, m: m}, ap: ap, aa: aa}
	}
	return merging{Reconciler: rec, m: m}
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

type mergingActions struct {
	merging
	ap reconcile.ActionPlanner
	aa reconcile.ActionApplier
}

func (r mergingActions) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	return r.ap.PlanAction(ctx, req)
}

func (r mergingActions) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	return r.aa.ApplyAction(ctx, req)
}

// othersChanged reports whether what others write of a status, all of it
// but what clear empties, differs between the status a reconcile worked
// from and the one stored now.
func othersChanged[T any](applied, stored T, clear func(*T)) (bool, error) {
	clear(&applied)
	clear(&stored)
	a, err := json.Marshal(applied)
	if err != nil {
		return false, err
	}
	b, err := json.Marshal(stored)
	if err != nil {
		return false, err
	}
	return !bytes.Equal(a, b), nil
}

// MergeStatus implements reconcile.StatusMerger. A reconcile owns the
// fields every status has, and starts a new move; the move's jobs write
// the rest as they go, so what they wrote meanwhile stays. When they wrote
// any of it, the phase the reconcile worked out came from what was there
// before, so it follows what is stored now, and the move is reconciled
// again.
func (r *moveReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var got MoveStatus
	if err := json.Unmarshal(applied, &got); err != nil {
		return nil, false, err
	}
	cur, err := Move.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	st := cur.Status
	if st.Stage == "" {
		st.From, st.Stage, st.Error = got.From, got.Stage, got.Error
	}
	again, err := othersChanged(got, st, func(s *MoveStatus) { s.Status = store.Status{} })
	if err != nil {
		return nil, false, err
	}
	st.Status = got.Status
	if again && got.Status.Phase != store.PhaseFailed {
		st.Status.Phase, st.Status.Message = movePhase(st)
	}
	out, err := json.Marshal(st)
	return out, again, err
}

// MergeStatus implements reconcile.StatusMerger. A reconcile owns the
// fields every status has, and sets a new pair standing by; copies,
// failovers, failbacks and the watch over the primaries write the rest,
// so what they wrote meanwhile stays. When they wrote any of it, the phase
// the reconcile worked out came from what was there before, so it follows
// what is stored now, and the pair is reconciled again.
func (r *standbyReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var got StandbyStatus
	if err := json.Unmarshal(applied, &got); err != nil {
		return nil, false, err
	}
	cur, err := Standby.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	st := cur.Status
	if st.State == "" {
		st.State, st.NextCopy = got.State, got.NextCopy
	}
	again, err := othersChanged(got, st, func(s *StandbyStatus) { s.Status = store.Status{} })
	if err != nil {
		return nil, false, err
	}
	st.Status = got.Status
	if again && got.Status.Phase != store.PhaseFailed {
		st.Status.Phase, st.Status.Message = standbyPhase(cur.Spec, st)
	}
	out, err := json.Marshal(st)
	return out, again, err
}

// MergeStatus implements reconcile.StatusMerger. A reconcile owns the
// fields every status has and Litestream's version; shipping writes the
// rest every minute, and the panel starting after promote the promoted
// server, so what they wrote meanwhile stays: a reconcile never has the
// standby panel ship to the server that is the panel now. When they wrote
// any of it, the phase the reconcile worked out came from what was there
// before, so it follows what is stored now, and the standby panel is
// reconciled again.
func (r *panelStandbyReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var got PanelStandbyStatus
	if err := json.Unmarshal(applied, &got); err != nil {
		return nil, false, err
	}
	cur, err := PanelStandby.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	st := cur.Status
	again, err := othersChanged(got, st, func(s *PanelStandbyStatus) { s.Status, s.Version = store.Status{}, "" })
	if err != nil {
		return nil, false, err
	}
	st.Status, st.Version = got.Status, got.Version
	if again && got.Status.Phase != store.PhaseFailed && !cur.Deleted() {
		st.Status.Phase, st.Status.Message = panelStandbyPhase(cur.Spec, st)
	}
	out, err := json.Marshal(st)
	return out, again, err
}

// MergeStatus implements reconcile.StatusMerger. A server joining records
// when, the host name it joined with and that its token is spent, while a
// reconcile may run; the reconcile owns the rest. The join stays, and a
// reconcile that worked from before it is done again.
func (r *serverReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var got ServerStatus
	if err := json.Unmarshal(applied, &got); err != nil {
		return nil, false, err
	}
	cur, err := Server.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	joined := cur.Status.JoinedAt
	again := (got.JoinedAt == nil) != (joined == nil) || (joined != nil && !got.JoinedAt.Equal(*joined))
	st := got
	st.JoinedAt = joined
	// A reconcile fills in the host name of a server that joined without
	// one; a join that was undone takes it away again.
	if cur.Status.Hostname != "" || joined == nil {
		st.Hostname = cur.Status.Hostname
	}
	if joined != nil {
		st.TokenExpires = nil
	}
	out, err := json.Marshal(st)
	return out, again, err
}
