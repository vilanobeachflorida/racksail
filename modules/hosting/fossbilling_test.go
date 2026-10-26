package hosting

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	phpPaths = regexp.MustCompile(`const (PATH_[A-Z]+) = '([^']+)'`)
	phpCalls = regexp.MustCompile(`call\('([A-Z]+)',\s*(?:\$this->path\()?self::(PATH_[A-Z]+)`)
)

// The FOSSBilling server manager in integrations/fossbilling calls the
// panel's API; every request it sends must be one the panel serves, with
// the method it sends it with.
func TestFOSSBillingCallsWhatThePanelServes(t *testing.T) {
	root := filepath.Join("..", "..")
	src, err := os.ReadFile(filepath.Join(root, "integrations", "fossbilling", "Racksail.php"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "spec", "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	paths := map[string]string{}
	for _, m := range phpPaths.FindAllStringSubmatch(string(src), -1) {
		paths[m[1]] = m[2]
		if _, ok := spec.Paths[m[2]]; !ok {
			t.Errorf("the server manager's %s is %s, which the panel doesn't serve", m[1], m[2])
		}
	}
	calls := phpCalls.FindAllStringSubmatch(string(src), -1)
	if len(paths) < 4 || len(calls) < 8 {
		t.Fatalf("found %d paths and %d calls in the server manager; did its requests change shape?", len(paths), len(calls))
	}
	for _, c := range calls {
		method, name := strings.ToLower(c[1]), c[2]
		path, ok := paths[name]
		if !ok {
			t.Errorf("the server manager calls %s %s, which it doesn't declare", c[1], name)
			continue
		}
		if _, ok := spec.Paths[path][method]; !ok {
			t.Errorf("the server manager sends %s %s, which the panel doesn't answer", c[1], path)
		}
	}
}
