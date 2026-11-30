package site

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

var extensionRow = regexp.MustCompile("(?m)^\\| `(x-racksail-[a-z-]+)` \\|")

// TestReferenceExplainsEveryExtension checks that the API reference's table
// of x-racksail extensions explains each one the OpenAPI document uses,
// which ApiOperations.astro builds the reference from, and none it doesn't.
func TestReferenceExplainsEveryExtension(t *testing.T) {
	data, err := os.ReadFile("../../spec/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	for _, item := range doc.Paths {
		for _, raw := range item {
			var fields map[string]json.RawMessage
			if json.Unmarshal(raw, &fields) != nil {
				continue // a path's own parameters, not an operation
			}
			for name := range fields {
				if strings.HasPrefix(name, "x-racksail-") {
					used[name] = true
				}
			}
		}
	}
	if len(used) == 0 {
		t.Fatal("the OpenAPI document uses no x-racksail extensions")
	}
	explained := map[string]bool{}
	for _, m := range extensionRow.FindAllStringSubmatch(page(t, "src/content/docs/api/reference.mdx"), -1) {
		explained[m[1]] = true
	}
	for name := range used {
		if !explained[name] {
			t.Errorf("the API reference's table doesn't explain %s, which the OpenAPI document uses", name)
		}
	}
	for name := range explained {
		if !used[name] {
			t.Errorf("the API reference's table explains %s, which the OpenAPI document doesn't use", name)
		}
	}
	component, err := os.ReadFile("src/components/ApiOperations.astro")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(component), `import doc from "../../../../spec/openapi.json";`) {
		t.Error("ApiOperations.astro no longer builds the reference from spec/openapi.json")
	}
}
