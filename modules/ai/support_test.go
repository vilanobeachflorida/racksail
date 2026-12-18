package ai

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// healthOf runs the assistant's health checks as the panel's health report
// does, by name.
func healthOf(t *testing.T, e *modulestest.Env) map[string]error {
	t.Helper()
	mod, ok := e.Registry.Get("ai")
	if !ok {
		t.Fatal("the assistant isn't registered")
	}
	out := map[string]error{}
	for _, hc := range mod.(modules.HealthProvider).HealthChecks() {
		out[hc.Name] = hc.Check(ctx, e.Services)
	}
	return out
}

func configured(t *testing.T, te *testEnv) bool {
	t.Helper()
	c, body := te.do("admin", http.MethodGet, "/api/v1/ai/status", nil)
	var st Status
	if err := json.Unmarshal(body, &st); c != http.StatusOK || err != nil {
		t.Fatalf("status = %d %s", c, body)
	}
	return st.Configured
}

// An assistant without a model yet is a state its status says, not a
// failure of the panel's health, which answers 503 for any.
func TestHealthWithoutAModel(t *testing.T) {
	te := newTestEnv(t)
	if !configured(t, te) {
		t.Error("an assistant with a provider isn't configured")
	}
	prov, _, err := Provider.List(ctx, te.e.Store, store.Query{Kind: Provider.Name(), Limit: 10})
	if err != nil || len(prov) != 1 {
		t.Fatal(prov, err)
	}
	spec := prov[0].Spec
	spec.Disabled = true
	te.e.MustApply(t, changeset.Request{Title: "Leave the provider alone", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Provider.Name(), ID: prov[0].ID, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
	}}})
	if configured(t, te) {
		t.Error("an assistant without a provider on or a local model is configured")
	}
	checks := healthOf(t, te.e)
	if len(checks) != 1 {
		t.Errorf("health checks = %v, only the local model service's", checks)
	}
	for name, err := range checks {
		if err != nil {
			t.Errorf("%s fails without a model: %v", name, err)
		}
	}
}

// Once the local model service has a model, the panel's health says when
// it doesn't listen.
func TestHealthOfTheLocalService(t *testing.T) {
	e, _ := localEnv(t)
	if err := healthOf(t, e)["local"]; err != nil {
		t.Fatalf("the local model service listens, and fails: %v", err)
	}
	if _, err := agent.StopUnit.Call(ctx, e.Agent, agent.UnitInput{Name: llamaUnits[0]}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := healthOf(t, e)["local"]; err == nil {
		t.Error("the local model service doesn't listen, and passes")
	}
}

// The assistant's status says when the local model service can't answer:
// llama.cpp failed, or its socket doesn't listen. One that sleeps until it
// is asked, or answers, isn't down.
func TestTheStatusSaysWhenTheLocalServiceIsDown(t *testing.T) {
	te := newTestEnv(t)
	e := te.e
	e.MustApply(t, changeset.Request{Title: "Download a model", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: Model.Name(), ID: store.NewID(Model.Info().Prefix), Scope: store.ServerScope(), Spec: mustRaw(testModel(e))},
	}})
	down := func() bool {
		t.Helper()
		var st Status
		c, body := te.do("admin", http.MethodGet, "/api/v1/ai/status", nil)
		if err := json.Unmarshal(body, &st); c != http.StatusOK || err != nil {
			t.Fatalf("the status = %d %s", c, body)
		}
		return st.LocalDown
	}
	if down() {
		t.Error("a local model service that waits to be asked is down")
	}
	wake(t, e)
	if down() {
		t.Error("a local model service that runs is down")
	}
	e.Machine.CrashUnit(llamaUnits[2])
	e.RequireUnit(t, llamaUnits[2], "failed")
	if !down() {
		t.Error("llama.cpp failed, and the local model service isn't down")
	}
	wake(t, e)
	if down() {
		t.Error("llama.cpp started again, and the local model service is still down")
	}
	if _, err := agent.StopUnit.Call(ctx, e.Agent, agent.UnitInput{Name: llamaUnits[0]}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if !down() {
		t.Error("the local model service's socket doesn't listen, and it isn't down")
	}
}
