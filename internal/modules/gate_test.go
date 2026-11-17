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
