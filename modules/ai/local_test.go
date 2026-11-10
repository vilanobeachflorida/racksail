package ai

import (
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// localEnv is a panel whose local model service answers with a
// downloaded model, and that model's ID.
func localEnv(t *testing.T) (*modulestest.Env, store.ID) {
	t.Helper()
	e := modulestest.New(t, modulestest.Options{}, append(standIns(capabilitiestest.NewPlans()), New())...)
	e.TurnOn(t, "ai")
	spec := testModel(e)
	model := store.NewID(Model.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Use a local model", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: Model.Name(), ID: model, Scope: store.ServerScope(), Spec: mustRaw(spec)},
		{Op: changeset.OpCreate, Kind: Local.Name(), Scope: store.ServerScope(), Spec: mustRaw(LocalSpec{Model: model, MemoryMaxMB: 2048})},
	}})
	e.Settle(t)
	return e, model
}

// wake starts the service, as a question through its socket does.
func wake(t *testing.T, e *modulestest.Env) {
	t.Helper()
	if _, err := agent.StartUnit.Call(ctx, e.Agent, agent.UnitInput{Name: llamaUnits[2]}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	e.RequireUnit(t, llamaUnits[2], "active")
}

// A resync that finds the service as it should be leaves the running
// service and the answer it writes alone, and finds no drift; a change of
// its settings stops it, so the next question starts it with them.
func TestLocalResyncLeavesTheServiceAlone(t *testing.T) {
	e, _ := localEnv(t)
	wake(t, e)
	local, err := singleLocal(ctx, e.Store)
	if err != nil || local == nil {
		t.Fatal(local, err)
	}
	if err := e.Runner.Reconcile(ctx, local.ID, nil); err != nil {
		t.Fatal(err)
	}
	e.RequireUnit(t, llamaUnits[2], "active")
	after, _ := Local.Get(ctx, e.Store, local.ID)
	for _, c := range after.Status.Conditions {
		if c.Type == reconcile.ConditionDrifted && c.Status == store.ConditionTrue {
			t.Errorf("a resync found drift: %s", c.Message)
		}
	}
	evs, _, err := e.Events.QueryEvents(ctx, events.Query{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		if ev.Type == Local.Name()+".drifted" {
			t.Errorf("a resync published %s: %s", ev.Type, ev.Message)
		}
	}

	spec := after.Spec
	spec.ContextLength = 3072
	e.MustApply(t, changeset.Request{Title: "Keep a shorter context", Changes: []changeset.Change{
		{Op: changeset.OpUpdate, Kind: Local.Name(), ID: local.ID, Scope: store.ServerScope(), Spec: mustRaw(spec)},
	}})
	e.Settle(t)
	if st, err := e.Machine.Backend().Units.Status(ctx, llamaUnits[2]); err != nil || st.Active() {
		t.Errorf("the service still runs with its old settings: %+v %v", st, err)
	}
	e.RequireUnit(t, llamaUnits[0], "active")
}

// The model the local service answers with can't be deleted until the
// service uses another one, or none.
func TestModelInUseStays(t *testing.T) {
	e, model := localEnv(t)
	_, err := e.Submit(t, changeset.Request{Title: "Delete the model", Changes: []changeset.Change{
		{Op: changeset.OpDelete, Kind: Model.Name(), ID: model, Scope: store.ServerScope()},
	}})
	if !ErrModelInUse.Is(err) {
		t.Fatalf("deleting the local service's model = %v", err)
	}
	if obj, err := Model.Get(ctx, e.Store, model); err != nil || obj.Deleted() {
		t.Fatalf("the model is gone: %v", err)
	}

	local, _ := singleLocal(ctx, e.Store)
	e.MustApply(t, changeset.Request{Title: "Turn the local model off and delete it", Changes: []changeset.Change{
		{Op: changeset.OpUpdate, Kind: Local.Name(), ID: local.ID, Scope: store.ServerScope(), Spec: mustRaw(LocalSpec{})},
		{Op: changeset.OpDelete, Kind: Model.Name(), ID: model, Scope: store.ServerScope()},
	}})
	e.Settle(t)
	if _, err := e.Machine.Backend().Files.Stat(ctx, modelPath(testModel(e).Name)); err == nil {
		t.Error("the deleted model's file stayed")
	}
}

// Two jobs making sure the same model is downloaded take turns: the
// second finds the file the first verified, rather than adding to its part
// file at once.
func TestConcurrentDownloadsTakeTurns(t *testing.T) {
	e := modulestest.New(t, modulestest.Options{}, append(standIns(capabilitiestest.NewPlans()), New())...)
	spec := testModel(e)
	in := DownloadInput{URL: spec.URL, SHA256: spec.SHA256, Size: spec.SizeBytes, Path: modelPath(spec.Name)}
	errs := make(chan error, 2)
	changed := make(chan bool, 2)
	for range 2 {
		go func() {
			res, err := DownloadModel.Call(ctx, e.Agent, in, agent.CallOptions{})
			errs <- err
			changed <- res.Changed
		}()
	}
	downloads := 0
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
		if <-changed {
			downloads++
		}
	}
	if downloads != 1 {
		t.Errorf("the file was downloaded %d times", downloads)
	}
	if !verified(ctx, e.Machine.Backend().Files, in.Path, in.SHA256, in.Size) {
		t.Error("the file isn't verified")
	}
}
