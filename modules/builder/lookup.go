package builder

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/modules/builder/oci"
)

// A site may name a build no recipe here makes, such as one copied from
// another server. The registry's bundles carry their recipe, so the
// builder can make that recipe, whose build is then installed as any
// prebuilt one is, signature checked.

// FindRecipeInput asks the registry for the recipe of a hash.
type FindRecipeInput struct {
	Hash     string `json:"hash" doc:"The recipe hash"`
	Registry string `json:"registry" maxLength:"255" doc:"The OCI repository to look in"`
	Arch     string `json:"arch" enum:"amd64,arm64" doc:"The server's architecture"`
}

// Validate implements agent.Input.
func (in FindRecipeInput) Validate() error {
	if !ValidHash(in.Hash) {
		return fmt.Errorf("%q isn't a recipe hash", in.Hash)
	}
	if !archNames[in.Arch] {
		return fmt.Errorf("the builder doesn't build for %q", in.Arch)
	}
	if _, err := oci.ParseRepository(in.Registry); err != nil {
		return err
	}
	return nil
}

// FindRecipeOutput says what the registry has of a hash.
type FindRecipeOutput struct {
	Found bool `json:"found" doc:"Whether the registry has a signed bundle of the hash for the architecture"`
	// Recipe is set only when it hashes to the hash asked for.
	Recipe *RecipeContent `json:"recipe,omitempty" doc:"The recipe the registry's bundle was built from"`
	Reason string         `json:"reason,omitempty" doc:"Why the registry's bundle can't be had from its recipe here"`
}

// FindRecipe reads the recipe of a hash from the registry's bundle of it.
var FindRecipe = agent.Register(agent.Def[FindRecipeInput, FindRecipeOutput]{
	Name:    "builder.FindRecipe",
	Summary: "Find the recipe of a build in the registry",
	Description: "Reads the manifest the registry tags with a recipe hash for the server's architecture and returns the recipe it was built " +
		"from, when that recipe hashes to the hash with this server's tables. It downloads nothing else and changes nothing.",
	ReadOnly: true,
	Run:      runFindRecipe,
})

func runFindRecipe(ctx context.Context, env *agent.Env, in FindRecipeInput) (FindRecipeOutput, error) {
	found, err := findPrebuilt(ctx, env, in.Registry, BuildPlan{Hash: in.Hash, Arch: in.Arch})
	if err != nil || found == nil {
		return FindRecipeOutput{}, err
	}
	return recipeOf(in.Hash, found.recipe), nil
}

// recipeOf checks the registry's recipe of a hash: one this server would
// give another hash, as one built by another release of Racksail can be,
// can't be had from its recipe here.
func recipeOf(hash, annotation string) FindRecipeOutput {
	out := FindRecipeOutput{Found: true}
	if annotation == "" {
		out.Reason = "the registry's bundle doesn't say which recipe it was built from"
		return out
	}
	var c RecipeContent
	if err := json.Unmarshal([]byte(annotation), &c); err != nil {
		out.Reason = "the registry's recipe can't be read: " + err.Error()
		return out
	}
	spec := c.Spec()
	normalizeRecipe(&spec)
	if problems := recipeProblems(spec); len(problems) > 0 {
		out.Reason = "this release of Racksail can't make the registry's recipe: " + i18n.Invalid(problems...).Error()
		return out
	}
	if got := spec.Content().Hash(); got != hash {
		out.Reason = fmt.Sprintf("the registry's recipe makes %s here, not %s; another release of Racksail built it", shortHash(got), shortHash(hash))
		return out
	}
	content := spec.Content()
	out.Recipe = &content
	return out
}

// findInRegistry asks the registry for the build of a hash no recipe here
// makes. It returns nil when there is no registry or it has no such build;
// a registry that can't be reached is a reason, not a failure, since the
// server's own answer stands.
func (m *Module) findInRegistry(ctx context.Context, svc *modules.Services, hash string) (*RegistryBundle, error) {
	spec, _, err := cacheSettings(ctx, svc.Store)
	if err != nil {
		return nil, err
	}
	registry := spec.registry()
	if registry == "" {
		return nil, nil
	}
	facts, err := agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return nil, err
	}
	found, err := FindRecipe.Call(ctx, svc.Agent, FindRecipeInput{Hash: hash, Registry: registry, Arch: archOf(facts)}, agent.CallOptions{})
	switch {
	case err != nil:
		return &RegistryBundle{Reason: "the registry couldn't be asked: " + err.Error()}, nil
	case !found.Found:
		return nil, nil
	case found.Recipe == nil:
		return &RegistryBundle{Reason: found.Reason}, nil
	}
	recipe := found.Recipe.Spec()
	return &RegistryBundle{Recipe: &recipe}, nil
}
