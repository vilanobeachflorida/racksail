package ai

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The official catalog's models create a model this module accepts, for
// the very file their recipes pin, and say the same of it as the picker
// does; what each needs fits its size class and the service's default cap.
func TestCatalogModels(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "..", "catalog", "models", "*", "recipe.yaml"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("the catalog's models: %v %v", paths, err)
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		r, err := recipes.Parse(data)
		if err != nil {
			t.Errorf("%s: %v", p, err)
			continue
		}
		if len(r.Resources) != 1 || r.Resources[0].Kind != Model.Name() || len(r.Downloads) != 1 || r.Model == nil {
			t.Errorf("%s creates one %s for its one file: %+v", r.ID, Model.Name(), r.Resources)
			continue
		}
		raw, err := json.Marshal(r.Resources[0].Spec)
		if err != nil {
			t.Fatal(err)
		}
		res := &store.Resource{Kind: Model.Name(), Scope: store.ServerScope(), Spec: raw}
		if err := Model.Validate(context.Background(), res, nil); err != nil {
			t.Errorf("%s: the model is refused: %v", r.ID, err)
			continue
		}
		var spec ModelSpec
		if err := json.Unmarshal(raw, &spec); err != nil {
			t.Fatal(err)
		}
		d, m := r.Downloads[0], r.Model
		if spec.Name != r.ID || spec.Title != r.Name || spec.License != r.License {
			t.Errorf("%s: the model is %s, %q under %s", r.ID, spec.Name, spec.Title, spec.License)
		}
		if spec.URL != d.URL || spec.SHA256 != d.SHA256 || spec.SizeBytes != d.Size {
			t.Errorf("%s: the model downloads %s (%s, %d), not the file the recipe pins", r.ID, spec.URL, spec.SHA256, spec.SizeBytes)
		}
		if spec.Size != m.Size || spec.Parameters != m.Parameters || spec.Quantization != m.Quantization || spec.ContextLength != m.ContextLength {
			t.Errorf("%s: the model says %+v, the picker %+v", r.ID, spec, *m)
		}
		need := int64(r.Requires.MemoryMB)
		if room := recipes.ModelMemoryMB[m.Size]; need > room {
			t.Errorf("%s needs %d MB, more than the %d MB of a %s model", r.ID, need, room, m.Size)
		}
		if capped := settingsFor(LocalSpec{}, spec, system.MachineFacts{}).MemoryMax >> 20; capped < need {
			t.Errorf("%s needs %d MB, but the service is capped at %d MB unless told otherwise", r.ID, need, capped)
		}
	}
}
