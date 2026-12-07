package docs

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

// apiReference finds where a page names an operation of the API by its
// method and path, up to a query or the end of the path.
var apiReference = regexp.MustCompile("\\b(GET|POST|PUT|PATCH|DELETE) (/api/v1/[^\\s`\"'()<>,?…]*)")

// samePath reports whether a path a page names is one of the document's:
// the same segments, where a parameter of either, such as {id}, stands for
// any one.
func samePath(named, documented string) bool {
	a, b := strings.Split(named, "/"), strings.Split(documented, "/")
	if len(a) != len(b) {
		return false
	}
	param := func(s string) bool { return strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") }
	for i := range a {
		if a[i] != b[i] && !param(a[i]) && !param(b[i]) {
			return false
		}
	}
	return true
}

// TestPagesNameOperationsTheAPIHas holds every operation a page names, such
// as GET /api/v1/dns/zones/{id}, to the panel's OpenAPI document: a path
// it has, with the method. The routes an add-on serves itself, below
// /api/v1/addons/ and its ID, are the add-on's own.
func TestPagesNameOperationsTheAPIHas(t *testing.T) {
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal([]byte(read(t, "../spec/openapi.json")), &doc); err != nil {
		t.Fatal(err)
	}
	// What the document has below /api/v1/addons/, such as entries, is the
	// panel's own.
	panels := map[string]bool{}
	for documented := range doc.Paths {
		if rest, ok := strings.CutPrefix(documented, "/api/v1/addons/"); ok {
			panels[strings.Split(rest, "/")[0]] = true
		}
	}
	named := 0
	for _, p := range pages(t) {
		for _, m := range apiReference.FindAllStringSubmatch(p.body, -1) {
			named++
			path := strings.TrimRight(m[2], ".:;")
			if rest, ok := strings.CutPrefix(path, "/api/v1/addons/"); ok && !panels[strings.Split(rest, "/")[0]] {
				continue
			}
			found, allowed := false, false
			for documented, ops := range doc.Paths {
				if samePath(path, documented) {
					found = true
					_, has := ops[strings.ToLower(m[1])]
					allowed = allowed || has
				}
			}
			switch {
			case !found:
				t.Errorf("%s names %s %s, a path the API doesn't have", p.file, m[1], path)
			case !allowed:
				t.Errorf("%s names %s %s, and the API takes no %s there", p.file, m[1], path, m[1])
			}
		}
	}
	if named == 0 {
		t.Fatal("found no operations of the API named on the pages")
	}
}
