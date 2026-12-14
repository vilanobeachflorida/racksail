package home

import (
	"context"
	"encoding/json"

	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The module's background work records what UPSes, VPN peers and sensors
// say in their status, checking a dynamic DNS name the address it found,
// and waking a machine records it, while a reconcile of the same resource
// may run, so the runner merges what a reconcile returns into the status
// stored by then rather than writing over it.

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
// fields every status has; the rest is what NUT said of the UPS, which
// stays as it was recorded meanwhile, so a UPS that went on battery still
// says so, and since when.
func (r *upsReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var st UPSStatus
	if err := json.Unmarshal(applied, &st); err != nil {
		return nil, false, err
	}
	cur, err := UPS.Decode(stored)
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
// fields every status has and the peer's addresses in the tunnel; what
// WireGuard said of it stays as it was recorded meanwhile, so the next
// look doesn't say again that it connected.
func (r *peerReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var st VPNPeerStatus
	if err := json.Unmarshal(applied, &st); err != nil {
		return nil, false, err
	}
	cur, err := VPNPeer.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	was := cur.Status
	st.Endpoint, st.LastHandshake, st.Connected = was.Endpoint, was.LastHandshake, was.Connected
	st.ReceivedBytes, st.SentBytes, st.CheckedAt = was.ReceivedBytes, was.SentBytes, was.CheckedAt
	out, err := json.Marshal(st)
	return out, false, err
}

// MergeStatus implements reconcile.StatusMerger. A reconcile owns the
// fields every status has and whether lm-sensors is installed; the
// readings stay as they were recorded meanwhile, so a sensor past its
// limit keeps when it went past it and isn't alerted about again.
func (r *sensorsReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var st SensorsStatus
	if err := json.Unmarshal(applied, &st); err != nil {
		return nil, false, err
	}
	cur, err := Sensors.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	st.Sensors, st.Alerting, st.CheckedAt = cur.Status.Sensors, cur.Status.Alerting, cur.Status.CheckedAt
	out, err := json.Marshal(st)
	return out, false, err
}

// MergeStatus implements reconcile.StatusMerger. A reconcile owns the
// fields every status has; when the machine was woken, and with how many
// packets, is what waking it recorded, which stays.
func (r *wakeReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	var st WakeDeviceStatus
	if err := json.Unmarshal(applied, &st); err != nil {
		return nil, false, err
	}
	cur, err := WakeDevice.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	st.LastWokenAt, st.Sent = cur.Status.LastWokenAt, cur.Status.Sent
	out, err := json.Marshal(st)
	return out, false, err
}

// MergeStatus implements reconcile.StatusMerger. A reconcile owns the
// fields every status has and what publishing the name says, where its
// records are and whether they are current; the addresses are what
// checking it found, which stay as the last check recorded them. A check
// that found other addresses than those the reconcile published has the
// name reconciled again, so what it says of the records follows.
func (r *ddnsReconciler) MergeStatus(_ context.Context, stored *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	if stored.Deleted() {
		return applied, false, nil
	}
	var st DynamicDNSStatus
	if err := json.Unmarshal(applied, &st); err != nil {
		return nil, false, err
	}
	cur, err := DynamicDNS.Decode(stored)
	if err != nil {
		return nil, false, err
	}
	again := st.IPv4 != cur.Status.IPv4 || st.IPv6 != cur.Status.IPv6
	checked(&st, cur.Status)
	out, err := json.Marshal(st)
	return out, again, err
}
