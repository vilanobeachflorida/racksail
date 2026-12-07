package containers

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
)

// catalogRef is a reference to one of a recipe's inputs.
var catalogRef = regexp.MustCompile(`\$\{inputs\.([a-zA-Z0-9]+)\}`)

// The catalog's apps and stacks write inputs into their secret variables,
// whose NAME=value text is read as an env file is: a line's last spaces
// go, a value in double quotes loses them and a line break starts another
// variable. A value an input takes reaches the app whole, then, or the
// input refuses it: none is changed on the way, or sets another variable.
func TestCatalogSecretVariablesTakeInputsWhole(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "catalog", "*", "*", "recipe.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	// Values for inputs the install tests leave out.
	samples := map[string]string{"plex claimToken": "claim-Ab12_cd-34"}
	checked := 0
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		r, err := recipes.Parse(data)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		for _, res := range r.Resources {
			if res.Kind != AppKind.Name() && res.Kind != StackKind.Name() {
				continue
			}
			template, _ := res.Spec["secretEnv"].(string)
			for _, ref := range catalogRef.FindAllStringSubmatch(template, -1) {
				name := ref[1]
				input := recipeInput(r, name)
				if input == nil {
					t.Errorf("%s's %s writes the input %s, which it doesn't ask for", r.ID, res.Name, name)
					continue
				}
				// Numbers and true or false are written as they are.
				if input.Type == "integer" || input.Type == "boolean" {
					continue
				}
				sample, ok := r.Tests.Inputs[name].(string)
				if !ok {
					sample, ok = samples[r.ID+" "+name]
				}
				if !ok {
					t.Errorf("%s's %s has no value to try; give its install test one", r.ID, name)
					continue
				}
				checked++
				for i, value := range []string{
					sample, sample + " ", sample + "\t", sample + "　", " " + sample,
					`"` + sample + `"`, sample + "\nTWO=three", sample + "\r",
				} {
					given := maps.Clone(r.Tests.Inputs)
					if given == nil {
						given = map[string]any{}
					}
					given[name] = value
					values, err := r.Values(given)
					if err != nil {
						if i == 0 {
							t.Errorf("%s's %s refuses %q: %v", r.ID, name, value, err)
						}
						continue
					}
					want := map[string]string{}
					for k, v := range parseSecretEnv(template) {
						want[k] = substituteInputs(v, values)
					}
					if got := parseSecretEnv(substituteInputs(template, values)); !maps.Equal(got, want) {
						t.Errorf("%s's %s takes %q, which reaches %s's secret variables as %q", r.ID, name, value, res.Name, got)
					}
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no catalog recipe writes inputs into secret variables")
	}
}

// recipeInput is a recipe's input by name.
func recipeInput(r *recipes.Recipe, name string) *recipes.Input {
	for i := range r.Inputs {
		if r.Inputs[i].Name == name {
			return &r.Inputs[i]
		}
	}
	return nil
}

// substituteInputs writes inputs' values into a recipe's text, as the
// recipe engine does.
func substituteInputs(text string, values map[string]any) string {
	return catalogRef.ReplaceAllStringFunc(text, func(ref string) string {
		return fmt.Sprint(values[catalogRef.FindStringSubmatch(ref)[1]])
	})
}
