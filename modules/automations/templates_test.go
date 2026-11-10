package automations

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// TestCatalogTemplates checks that every workflow the official catalog's
// automations make, with the values of their install tests, is one the
// change pipeline takes, and that their notifications read for a run
// started by hand as well as for the events that start them.
func TestCatalogTemplates(t *testing.T) {
	e := newEnv(t)
	files, err := filepath.Glob(filepath.Join("..", "..", "catalog", "automations", "*", "recipe.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("templates = %v, %v", files, err)
	}
	kinds := store.NewKindRegistry()
	if err := kinds.Register(Workflow); err != nil {
		t.Fatal(err)
	}
	event := map[string]any{"type": "web.site.unreachable", "message": "shop.example.com doesn't answer", "time": "2026-11-09T10:00:00Z", "subject": "site_1"}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		r, err := recipes.Parse(data)
		if err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		values, err := r.Values(r.Tests.Inputs)
		if err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		req, err := r.Request(values, store.ServerScope(), kinds)
		if err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		if len(req.Changes) != 1 || req.Changes[0].Kind != Workflow.Name() {
			t.Errorf("%s makes %+v, not one workflow", file, req.Changes)
			continue
		}
		var spec WorkflowSpec
		dec := json.NewDecoder(bytes.NewReader(req.Changes[0].Spec))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&spec); err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		if err := validateSpec(store.ServerScope(), spec); err != nil {
			t.Errorf("%s: %v", file, err)
		}
		// The pipeline checks the spec against the kind's schema as well,
		// as installing the template does.
		req.DryRun = true
		if _, err := e.Submit(t, req); err != nil {
			t.Errorf("%s: %v %+v", file, err, i18n.From(err).Fields)
		}
		for _, st := range spec.Steps {
			if st.Notify == nil {
				continue
			}
			for _, ev := range []any{nil, event} {
				for _, text := range []string{st.Notify.Title, st.Notify.Body} {
					if out, err := renderText(text, scope{"event": ev, "inputs": map[string]any{}}); err != nil || out == "" {
						t.Errorf("%s, step %s with event %v: %q, %v", file, st.ID, ev, out, err)
					}
				}
			}
		}
	}
}
