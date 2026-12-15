package ai

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The first model downloaded, as the catalog and the setup wizard download
// one, is the one the local model service answers with, which its change
// set shows; one more stays a choice, and a service without a model takes
// the next one. While the model downloads the assistant's status says so.
func TestTheFirstModelIsTheAssistants(t *testing.T) {
	te := newTestEnv(t)
	e := te.e
	download := func(name string) (store.ID, *changeset.ChangeSet) {
		t.Helper()
		spec := testModel(e)
		spec.Name, spec.Title, spec.URL = name, "Model "+name, "https://models.example.com/"+name+".gguf"
		e.Machine.SetDownload(spec.URL, testWeights)
		id := store.NewID(Model.Info().Prefix)
		cs := e.MustApply(t, changeset.Request{Title: "Download " + name, Changes: []changeset.Change{
			{Op: changeset.OpCreate, Kind: Model.Name(), ID: id, Scope: store.ServerScope(), Spec: mustRaw(spec)},
		}})
		return id, cs
	}
	setsUp := func(cs *changeset.ChangeSet) bool {
		return slices.ContainsFunc(cs.Changes, func(c changeset.ResourceChange) bool { return c.Kind == Local.Name() })
	}
	inUse := func() *LocalSpec {
		t.Helper()
		local, err := singleLocal(ctx, e.Store)
		if err != nil || local == nil {
			t.Fatalf("the local service = %+v, %v", local, err)
		}
		return &local.Spec
	}
	status := func() Status {
		t.Helper()
		var st Status
		c, body := te.do("admin", http.MethodGet, "/api/v1/ai/status", nil)
		if err := json.Unmarshal(body, &st); c != http.StatusOK || err != nil {
			t.Fatalf("the status = %d %s", c, body)
		}
		return st
	}

	first, cs := download("first")
	if !setsUp(cs) || inUse().Model != first {
		t.Fatalf("the first model isn't the service's: %+v, %+v", cs.Changes, inUse())
	}
	local, _ := singleLocal(ctx, e.Store)
	if local.Status.Phase != store.PhaseReady || local.Status.Model != "first" {
		t.Errorf("the local service = %+v", local.Status)
	}
	st := status()
	// The model is offered by its title, which the panel shows.
	if st.Preparing != nil || !slices.ContainsFunc(st.Models, func(m ModelChoice) bool { return m.Ref == "local/first" && m.Title == "Model first" }) {
		t.Errorf("once downloaded, the status = %+v", st)
	}

	if _, cs := download("second"); setsUp(cs) || inUse().Model != first {
		t.Errorf("a second model moved the service: %+v, %+v", cs.Changes, inUse())
	}

	e.MustApply(t, changeset.Request{Title: "Stop the local model", Changes: []changeset.Change{
		{Op: changeset.OpUpdate, Kind: Local.Name(), ID: local.ID, Scope: store.ServerScope(), Spec: mustRaw(LocalSpec{MemoryMaxMB: 2048})},
	}})
	third, cs := download("third")
	if spec := inUse(); !setsUp(cs) || spec.Model != third || spec.MemoryMaxMB != 2048 {
		t.Errorf("a service without a model didn't take the next one, with its settings: %+v", spec)
	}

	// The assistant waits for a model that is still downloading, and says
	// when its download failed.
	for _, phase := range []store.Phase{store.PhaseApplying, store.PhaseFailed} {
		data, err := json.Marshal(ModelStatus{Status: store.Status{Phase: phase}})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error { return tx.UpdateStatus(ctx, third, data) }); err != nil {
			t.Fatal(err)
		}
		want := &PreparingModel{ID: third, Title: "Model third", Failed: phase == store.PhaseFailed}
		if got := status().Preparing; got == nil || *got != *want {
			t.Errorf("while the model is %s, the status says %+v, want %+v", phase, got, want)
		}
	}
}
