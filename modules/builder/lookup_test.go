package builder

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The registry's bundle of a hash says which recipe it was built from,
// which is believed only when it hashes to that hash here.
func TestRecipesOfHashesFromTheRegistry(t *testing.T) {
	ctx := context.Background()
	m, client := newMachine(t)
	s := newSigstore(t, m)
	c := content(RecipeSpec{Runtime: PHP, Version: "8.3", Extensions: []RecipeExtension{{Name: "intl"}, {Name: "redis"}}})
	publish(t, m, s, c, AMD64, BuildsIdentity)

	out, err := FindRecipe.Call(ctx, client, FindRecipeInput{Hash: c.Hash(), Registry: DefaultRegistry, Arch: AMD64}, agent.CallOptions{})
	if err != nil || !out.Found || out.Recipe == nil || out.Recipe.Hash() != c.Hash() {
		t.Fatalf("found %+v, %v", out, err)
	}
	out, err = FindRecipe.Call(ctx, client, FindRecipeInput{Hash: c.Hash(), Registry: DefaultRegistry, Arch: ARM64}, agent.CallOptions{})
	if err != nil || out.Found {
		t.Errorf("a build for the other processor: %+v, %v", out, err)
	}
	missing := strings.Repeat("ab", 32)
	out, err = FindRecipe.Call(ctx, client, FindRecipeInput{Hash: missing, Registry: DefaultRegistry, Arch: AMD64}, agent.CallOptions{})
	if err != nil || out.Found {
		t.Errorf("a hash the registry lacks: %+v, %v", out, err)
	}

	other := content(RecipeSpec{Runtime: PHP, Version: "8.3", Extensions: []RecipeExtension{{Name: "intl"}}})
	for _, bad := range []struct {
		annotation, reason string
	}{
		{"", "doesn't say"},
		{"{", "can't be read"},
		{recipeAnnotation(other), "another release of Racksail built it"},
		{`{"runtime":"php","version":"4.4.9"}`, "can't make"},
	} {
		got := recipeOf(c.Hash(), bad.annotation)
		if got.Recipe != nil || !strings.Contains(got.Reason, bad.reason) {
			t.Errorf("%q: %+v", bad.annotation, got)
		}
	}
}

// A site that names a build no recipe here makes finds it in the registry,
// and making the recipe the registry gives installs it.
func TestBuildsOfHashesNoRecipeMakes(t *testing.T) {
	m := newModule()
	e := newEnv(t, m)
	s := newSigstore(t, e.Machine)
	m.trustedRoot = s.root
	c := content(RecipeSpec{Runtime: PHP, Version: "8.2", Extensions: []RecipeExtension{{Name: "gd"}}})
	publish(t, e.Machine, s, c, AMD64, BuildsIdentity)

	reg, err := m.findInRegistry(context.Background(), m.services(), c.Hash())
	if err != nil || reg == nil || reg.Recipe == nil {
		t.Fatalf("registry: %+v, %v", reg, err)
	}
	id := store.NewID(Recipe.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Make the recipe", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Recipe.Name(), ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, reg.Recipe),
	}}})
	e.Settle(t)
	obj := getRecipe(t, e, id)
	if obj.Status.Hash != c.Hash() || obj.Status.Active == nil || obj.Status.Active.Source != "prebuilt" {
		t.Fatalf("status: %+v", obj.Status)
	}
	data, _ := json.Marshal(reg.Recipe)
	if !strings.Contains(string(data), `"version":"`+c.Version+`"`) {
		t.Errorf("the recipe isn't pinned to the release: %s", data)
	}
	// What the server has stands once a recipe makes it.
	b, err := runtimes{m: m}.Bundle(context.Background(), e.Store, c.Hash())
	if err != nil || !b.Ready || len(b.Recipes) != 1 {
		t.Errorf("bundle: %+v, %v", b, err)
	}
}
