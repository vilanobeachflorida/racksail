package modules

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

type plainReconciler struct{}

func (plainReconciler) Kind() string { return "test.thing" }

func (plainReconciler) Plan(context.Context, reconcile.Request) (reconcile.Plan, error) {
	return reconcile.Plan{}, nil
}

func (plainReconciler) Apply(context.Context, reconcile.Request, reconcile.Plan, reconcile.Executor) (any, error) {
	return json.RawMessage("{}"), nil
}

type mergingReconciler struct{ plainReconciler }

func (mergingReconciler) MergeStatus(_ context.Context, _ *store.Resource, applied json.RawMessage) (json.RawMessage, bool, error) {
	return append(json.RawMessage(nil), applied...), true, nil
}

// A gated reconciler merges the status as the kind's reconciler does, and
// only when it does.
func TestGateKeepsStatusMerging(t *testing.T) {
	m := NewManager(newRegistry(t), ManagerOptions{})
	if _, ok := m.Gate(plainReconciler{}).(reconcile.StatusMerger); ok {
		t.Error("a reconciler that doesn't merge was given a merge")
	}
	mg, ok := m.Gate(mergingReconciler{}).(reconcile.StatusMerger)
	if !ok {
		t.Fatal("the gate hid the reconciler's merge")
	}
	out, again, err := mg.MergeStatus(context.Background(), &store.Resource{}, json.RawMessage(`{"phase":"ready"}`))
	if err != nil || !again || string(out) != `{"phase":"ready"}` {
		t.Errorf("merge = %s, %v, %v", out, again, err)
	}
}

// notifyingReconciler names the resource a thing is part of.
type notifyingReconciler struct {
	plainReconciler
	whole store.ID
}

func (n notifyingReconciler) Notify(context.Context, *store.Resource, json.RawMessage) []reconcile.Dependent {
	return []reconcile.Dependent{{ID: n.whole, Reason: "its part changed"}}
}

// A gated reconciler names the resources the kind's reconciler names once
// a status they read is stored.
func TestGateKeepsDependents(t *testing.T) {
	m := NewManager(newRegistry(t), ManagerOptions{})
	whole := store.NewID("thing")
	n, ok := m.Gate(notifyingReconciler{whole: whole}).(reconcile.Notifier)
	if !ok {
		t.Fatal("the gate hid the reconciler's dependents")
	}
	got := n.Notify(context.Background(), &store.Resource{}, json.RawMessage(`{}`))
	if len(got) != 1 || got[0].ID != whole || got[0].Reason != "its part changed" {
		t.Errorf("dependents = %+v", got)
	}
	if got := m.Gate(plainReconciler{}).(reconcile.Notifier).Notify(context.Background(), &store.Resource{}, nil); got != nil {
		t.Errorf("a reconciler that names nobody named %+v", got)
	}
}
