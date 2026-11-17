package automations_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/automations"

	// Every bundled module, whose kinds, actions and events the templates
	// name.
	_ "github.com/vilanobeachflorida/racksail/modules/all"
)

// The official catalog's templates name other modules' kinds, actions,
// permissions and events, which the modules of the binary have to have: a
// template naming an action another module renamed fails here rather than
// when someone installs it.
func TestTemplatesNameWhatExists(t *testing.T) {
	if err := modules.Default().Err(); err != nil {
		t.Fatal(err)
	}
	kinds := store.Kinds()
	var declared [][]events.Type
	for _, m := range modules.Default().All() {
		if ep, ok := m.(modules.EventProvider); ok {
			declared = append(declared, ep.Events())
		}
	}
	catalog := events.Catalog(kinds.All(), declared...)
	files, err := filepath.Glob(filepath.Join("..", "..", "catalog", "automations", "*", "recipe.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("templates = %v, %v", files, err)
	}
	for _, file := range files {
		name := filepath.Base(filepath.Dir(file))
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		r, err := recipes.Parse(data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		kind := func(what, k string) store.Kind {
			found, ok := kinds.Get(k)
			if !ok {
				t.Errorf("%s: %s names the kind %s, which no module has", name, what, k)
			}
			return found
		}
		for _, in := range r.Inputs {
			if in.Kind != "" {
				kind("the input "+in.Name, in.Kind)
			}
		}
		values, err := r.Values(r.Tests.Inputs)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		req, err := r.Request(values, store.ServerScope(), kinds)
		if err != nil || len(req.Changes) != 1 {
			t.Fatalf("%s: %+v, %v", name, req.Changes, err)
		}
		var spec automations.WorkflowSpec
		if err := json.Unmarshal(req.Changes[0].Spec, &spec); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, st := range spec.Steps {
			switch {
			case st.Action != nil:
				k := kind("the step "+st.ID, st.Action.Kind)
				if k != nil && st.Action.Op == "action" && !hasAction(k, st.Action.Action) {
					t.Errorf("%s: the step %s takes %s's action %s, which it doesn't have", name, st.ID, st.Action.Kind, st.Action.Action)
				}
			case st.Read != nil:
				kind("the step "+st.ID, st.Read.Kind)
			}
		}
		for _, p := range spec.Identity.Permissions {
			at := strings.LastIndex(p, ".")
			if at < 0 {
				t.Errorf("%s: the permission %s names no kind", name, p)
				continue
			}
			k, verb := kind("the permission "+p, p[:at]), p[at+1:]
			if k != nil && !slices.Contains([]string{"*", "read", "create", "update", "delete"}, verb) && !hasAction(k, verb) {
				t.Errorf("%s: the permission %s is for an action %s doesn't have", name, p, p[:at])
			}
		}
		for _, tr := range spec.Triggers {
			for _, pattern := range tr.Events {
				if !slices.ContainsFunc(catalog, func(et events.Type) bool { return events.MatchTypes([]string{pattern}, et.Name) }) {
					t.Errorf("%s: the trigger %s waits for %s, which no event type is", name, tr.ID, pattern)
				}
			}
		}
	}
}

func hasAction(k store.Kind, action string) bool {
	return slices.ContainsFunc(k.Info().Actions, func(a store.Action) bool { return a.Name == action })
}
