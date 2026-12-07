package fit

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Every recipe, given its install test's inputs, makes settings its kinds
// can read: a number goes where a number does, and an SSH port filled into
// an environment variable, which only holds text, arrives as text.
func TestRecipesFillTheirKindsWithTheRightTypes(t *testing.T) {
	rendered := 0
	for _, rc := range allRecipes(t) {
		values, err := rc.r.Values(rc.r.Tests.Inputs)
		if err != nil {
			t.Errorf("%s: the install test's inputs don't work: %v", rc.where, err)
			continue
		}
		req, err := rc.r.Request(values, store.ServerScope(), store.Kinds())
		if err != nil {
			t.Errorf("%s: %v", rc.where, err)
			continue
		}
		for _, ch := range req.Changes {
			k, ok := store.Kinds().Get(ch.Kind)
			if !ok {
				t.Errorf("%s makes a %s, which no module adds", rc.where, ch.Kind)
				continue
			}
			if _, schema := k.(store.SchemaKind); schema {
				continue
			}
			rendered++
			if err := json.Unmarshal(ch.Spec, reflect.New(k.SpecType()).Interface()); err != nil {
				t.Errorf("%s: a %s can't hold the settings %s: %v", rc.where, ch.Kind, ch.Spec, err)
			}
		}
	}
	if rendered == 0 {
		t.Fatal("no recipe's settings were read")
	}
}
