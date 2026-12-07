package ai

import (
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A provider's status counts its models in the words for the count.
func TestProviderStatusCountsModels(t *testing.T) {
	te := newTestEnv(t)
	te.e.MustApply(t, changeset.Request{Title: "Connect Mistral", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Provider.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ProviderSpec{Name: "mistral", Type: TypeOpenAI, BaseURL: "https://api.mistral.ai/v1", Models: []string{"mistral-small"}}),
	}}})
	provs, _, err := Provider.List(ctx, te.e.Store, store.Query{Kind: Provider.Name()})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"openai": "Offers 2 models.", "mistral": "Offers 1 model."}
	if len(provs) != len(want) {
		t.Fatalf("providers = %d, want %d", len(provs), len(want))
	}
	for _, p := range provs {
		if p.Status.Message != want[p.Spec.Name] {
			t.Errorf("%s says %q, want %q", p.Spec.Name, p.Status.Message, want[p.Spec.Name])
		}
	}
}
