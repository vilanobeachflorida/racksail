package architecture

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
)

// The names these documents and the site's pages give as examples are
// copied by the people who read them, so each must be one the code has:
// an operation of the API and its path, an agent operation, an error code,
// a kind and its prefix, an event. These tests hold them to the committed
// API documents, which TestOpenAPIMatchesTheCommittedDocuments keeps true
// to the code, and to the code itself.

// apiDocument is what the tests read of spec/openapi.json: each path's
// operations by method, with their IDs.
type apiDocument struct {
	Paths map[string]map[string]struct {
		OperationID string `json:"operationId"`
	} `json:"paths"`
}

func openAPIDocument(t *testing.T) apiDocument {
	t.Helper()
	var doc apiDocument
	if err := json.Unmarshal([]byte(readDoc(t, "../../spec/openapi.json")), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Paths) == 0 {
		t.Fatal("spec/openapi.json has no paths")
	}
	return doc
}

// operationIDs lists the IDs of the API's operations.
func (d apiDocument) operationIDs() map[string]bool {
	out := map[string]bool{}
	for _, item := range d.Paths {
		for _, op := range item {
			if op.OperationID != "" {
				out[op.OperationID] = true
			}
		}
	}
	return out
}

// kindInfo is what the tests read of a kind in spec/kinds.json.
type kindInfo struct {
	Name   string   `json:"name"`
	Prefix string   `json:"prefix"`
	Path   string   `json:"path"`
	Events []string `json:"events"`
}

func committedKinds(t *testing.T) []kindInfo {
	t.Helper()
	var doc struct {
		Kinds []kindInfo `json:"kinds"`
	}
	if err := json.Unmarshal([]byte(readDoc(t, "../../spec/kinds.json")), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Kinds) == 0 {
		t.Fatal("spec/kinds.json has no kinds")
	}
	return doc.Kinds
}

// agentOperations lists the operations of the agent protocol, as
// spec/agent-protocol.json has them, and those of this test binary, such
// as internals.md's example.
func agentOperations(t *testing.T) map[string]bool {
	t.Helper()
	var doc struct {
		Paths map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal([]byte(readDoc(t, "../../spec/agent-protocol.json")), &doc); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for p := range doc.Paths {
		if name, ok := strings.CutPrefix(p, "/v1/ops/"); ok {
			out[name] = true
		}
	}
	for _, e := range agent.Operations() {
		out[e.Name()] = true
	}
	if len(out) == 0 {
		t.Fatal("found no agent operations")
	}
	return out
}

// errorCodes lists the error codes the UI has messages for, which
// TestErrorCodesHaveUIMessages in cmd/racksail keeps to exactly the codes
// the binary defines.
func errorCodes(t *testing.T) map[string]bool {
	t.Helper()
	var catalogs []string
	for _, pattern := range []string{"app/messages/en.json", "app/messages/errors/en.json", "modules/*/messages/en.json", "modules/*/messages/errors/en.json"} {
		files, err := filepath.Glob(filepath.Join(repoRoot, "ui", "src", filepath.FromSlash(pattern)))
		if err != nil {
			t.Fatal(err)
		}
		catalogs = append(catalogs, files...)
	}
	out := map[string]bool{}
	for _, file := range catalogs {
		var messages map[string]string
		if err := json.Unmarshal([]byte(readDoc(t, file)), &messages); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		for id := range messages {
			if code, ok := strings.CutPrefix(id, "error."); ok {
				out[code] = true
			}
		}
	}
	if len(out) == 0 {
		t.Fatal("the UI's catalogs have no error codes")
	}
	return out
}

// spansOf returns the code spans of a document, outside its code blocks.
func spansOf(t *testing.T, doc string) []string {
	t.Helper()
	var out []string
	for _, m := range codeSpan.FindAllStringSubmatch(codeFence.ReplaceAllString(readDoc(t, doc), ""), -1) {
		out = append(out, m[1])
	}
	return out
}

// sameSegments matches a path a document names against one the code
// serves. A segment such as <id> or {id} stands for any one segment, and
// a last one such as {path...} for any that follow. A path that ends in a
// slash, or in /..., names what is below it, and a query string is left
// out.
func sameSegments(named, served string) bool {
	named, _, _ = strings.Cut(named, "?")
	named = strings.TrimSuffix(named, "...")
	a := strings.Split(strings.TrimPrefix(named, "/"), "/")
	below := a[len(a)-1] == ""
	if below {
		a = a[:len(a)-1]
	}
	b := strings.Split(strings.TrimPrefix(served, "/"), "/")
	wildcard := func(s string) bool {
		return strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") || strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">")
	}
	for i, s := range a {
		if i >= len(b) {
			return false
		}
		if strings.HasSuffix(b[i], "...}") {
			return true
		}
		if s != b[i] && !wildcard(s) && !wildcard(b[i]) {
			return false
		}
	}
	switch {
	case below:
		return len(b) > len(a)
	case len(a) == len(b):
		return true
	default:
		return len(b) == len(a)+1 && strings.HasSuffix(b[len(a)], "...}")
	}
}

func TestSameSegments(t *testing.T) {
	for _, tc := range []struct {
		named, served string
		want          bool
	}{
		{"/api/v1/dns/records/{id}", "/api/v1/dns/records/{id}", true},
		{"/api/v1/dns/zones/{id}/records", "/api/v1/dns/zones/{id}", false},
		{"/api/v1/dns/zones/{id}/records", "/api/v1/dns/zones/{id}/history", false},
		{"/api/v1/<module>/<plural>", "/api/v1/web/sites", true},
		{"/api/v1/addons/<id>/", "/api/v1/addons/entries/stream", true},
		{"/api/v1/addons/<id>/frames/<token>/", "/api/v1/addons/{addon}/frames/{token}/{path...}", true},
		{"/api/v1/themes/<id>/files/<path>", "/api/v1/themes/{id}/files/{path...}", true},
		{"/api/v1/themes/custom.css", "/api/v1/themes/{id}/files/{path...}", false},
		{"/api/v1/web/sites", "/api/v1/web/sites/{id}", false},
		{"/api/v1/web/sites?domain=example.com", "/api/v1/web/sites", true},
		{"/api/v1/storage/...", "/api/v1/storage/pools", true},
		{"/api/v1/storage/...", "/api/v1/storage", false},
		{"/api/v1/dns/zone/...", "/api/v1/dns/zones/{id}", false},
	} {
		if got := sameSegments(tc.named, tc.served); got != tc.want {
			t.Errorf("sameSegments(%q, %q) = %v, want %v", tc.named, tc.served, got, tc.want)
		}
	}
}

var (
	// apiPath is a path of the API a document names, with the method of an
	// operation when it names one.
	apiPath = regexp.MustCompile(`^(?:(GET|HEAD|POST|PUT|PATCH|DELETE) )?(/api/v1(?:/\S*)?)$`)
	// rawRoute finds the paths the code serves itself, outside the API
	// document: literals of the API's paths, and those added to the API's
	// prefix.
	rawRoute = regexp.MustCompile(`"(?:[A-Z]+ )?(/api/v1/[^"]*)"|\bPrefix\s*\+\s*"(/[^"]*)"`)
)

// rawRoutes lists the paths below /api/v1/ the code names, such as those
// of the routes modules and the core serve without an operation of the API
// document: the files of themes, add-ons' screens and the like.
func rawRoutes(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, f := range trackedFiles(t) {
		if !strings.HasSuffix(f, ".go") || strings.HasSuffix(f, "_test.go") ||
			!(strings.HasPrefix(f, "internal/") || strings.HasPrefix(f, "modules/") || strings.HasPrefix(f, "cmd/")) {
			continue
		}
		src, err := os.ReadFile(filepath.Join(repoRoot, f))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range rawRoute.FindAllStringSubmatch(string(src), -1) {
			route := m[1]
			if route == "" {
				route = "/api/v1" + m[2]
			}
			out = append(out, route)
		}
	}
	return out
}

// TestPathsAreTheAPIs holds every path of the API these documents and the
// site's pages name to what the panel serves: a path of the API document,
// with the method when they name an operation, or one the code serves
// itself. The conventions once gave /api/v1/dns/zones/{id}/records as a
// resource path, though records are at /api/v1/dns/records.
func TestPathsAreTheAPIs(t *testing.T) {
	doc := openAPIDocument(t)
	raw := rawRoutes(t)
	named := 0
	for _, file := range documents(t) {
		for _, span := range spansOf(t, file) {
			m := apiPath.FindStringSubmatch(span)
			if m == nil {
				continue
			}
			named++
			method, path := strings.ToLower(m[1]), m[2]
			if path == "/api/v1" {
				continue
			}
			found, allowed := false, false
			for documented, item := range doc.Paths {
				if sameSegments(path, documented) {
					found = true
					_, has := item[method]
					allowed = allowed || method == "" || has
				}
			}
			if !found {
				found = slices.ContainsFunc(raw, func(r string) bool { return sameSegments(path, r) })
				allowed = found
			}
			switch {
			case !found:
				t.Errorf("%s names %s, a path the panel doesn't serve", file, span)
			case !allowed:
				t.Errorf("%s names %s, and the API takes no %s there", file, span, m[1])
			}
		}
	}
	if named == 0 {
		t.Fatal("found no paths of the API in these documents")
	}
}

// operationIDShape is the shape of the ID of an operation a kind gets, a
// verb and the kind's name, such as listDnsZones or signDnsZone.
var operationIDShape = regexp.MustCompile(`^[a-z]+([A-Z][A-Za-z0-9]*)$`)

// TestOperationIDsAreTheAPIs holds the IDs of kinds' operations these
// documents and the site's pages name, any name in code that starts with a
// verb and a kind's name as the ID of one of its operations does, to the
// API document. internals.md once gave checkDnsZone as one, which no
// action of the zone's makes.
func TestOperationIDsAreTheAPIs(t *testing.T) {
	doc := openAPIDocument(t)
	ids := doc.operationIDs()
	var kinds []string
	for _, k := range committedKinds(t) {
		if get, ok := doc.Paths[k.Path+"/{id}"]["get"]; ok {
			if name, ok := strings.CutPrefix(get.OperationID, "get"); ok {
				kinds = append(kinds, name)
			}
		}
	}
	if len(kinds) == 0 {
		t.Fatal("found no kinds' operations in the API document")
	}
	named := 0
	for _, file := range documents(t) {
		for _, span := range spansOf(t, file) {
			m := operationIDShape.FindStringSubmatch(span)
			if m == nil || !slices.ContainsFunc(kinds, func(k string) bool { return strings.HasPrefix(m[1], k) }) {
				continue
			}
			named++
			if !ids[span] {
				t.Errorf("%s names %s, an operation the API doesn't have", file, span)
			}
		}
	}
	if named == 0 {
		t.Fatal("found no operations of kinds named in these documents")
	}
}

// exportedNames lists the names a package declares at its top level that
// other packages can use, its methods aside.
func exportedNames(t *testing.T, dir string) map[string]bool {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil {
					out[d.Name.Name] = true
				}
			case *ast.GenDecl:
				for _, s := range d.Specs {
					switch s := s.(type) {
					case *ast.TypeSpec:
						out[s.Name.Name] = true
					case *ast.ValueSpec:
						for _, n := range s.Names {
							out[n.Name] = true
						}
					}
				}
			}
		}
	}
	return out
}

var (
	// moduleOperationShape is the shape of a module's agent operation, such
	// as dns.PublishZone, which is also that of a name its package exports.
	moduleOperationShape = regexp.MustCompile(`^([a-z][a-z0-9]*)\.([A-Z][A-Za-z0-9]*)$`)
	// coreOperationShape is the shape of a core operation, such as
	// WriteFile.
	coreOperationShape = regexp.MustCompile(`^[A-Z][a-z0-9]+(?:[A-Z][a-z0-9]*)+$`)
)

// TestAgentOperationsAreRegistered holds the agent operations these
// documents and the site's pages name to the agent: a module's name and a
// name its package doesn't export is one of its operations, and the names
// the agent's page gives operations are the core's. The agent's page once
// gave dns.ReloadZones as an operation of the DNS module, which has none
// by that name.
func TestAgentOperationsAreRegistered(t *testing.T) {
	ops := agentOperations(t)
	exported := map[string]map[string]bool{}
	for _, m := range bundledManifests(t) {
		exported[m.ID] = exportedNames(t, filepath.Join(repoRoot, "modules", m.ID))
	}
	named := 0
	for _, file := range documents(t) {
		for _, span := range spansOf(t, file) {
			m := moduleOperationShape.FindStringSubmatch(span)
			if m == nil || exported[m[1]] == nil || exported[m[1]][m[2]] {
				continue
			}
			named++
			if !ops[span] {
				t.Errorf("%s names %s, which is neither an agent operation nor a name the %s module's package has", file, span, m[1])
			}
		}
	}
	if named == 0 {
		t.Fatal("found no modules' agent operations named in these documents")
	}
	page := sitePages + "architecture/agent.md"
	_, section, _ := strings.Cut(readDoc(t, page), "\n## Operations\n")
	section, _, _ = strings.Cut(section, "\n## ")
	core := 0
	for _, m := range codeSpan.FindAllStringSubmatch(section, -1) {
		if coreOperationShape.MatchString(m[1]) {
			core++
			if !ops[m[1]] {
				t.Errorf("%s gives %s as an operation, which the agent doesn't have", page, m[1])
			}
		}
	}
	if core == 0 {
		t.Errorf("%s names no operations of the core", page)
	}
}

// errorCodeShape is the shape of an error code, a module and words joined
// by underscores, which is also that of some kinds.
var errorCodeShape = regexp.MustCompile(`^[a-z][a-z0-9]*\.[a-z][a-z0-9]*(?:_[a-z0-9]+)+$`)

// TestConventionsGiveExamplesTheCodeHas holds the examples conventions.md
// gives to the code: those of its naming rules are kinds, their prefixes,
// error codes and events Racksail has, and every name shaped like an error
// code is an error code or a kind. The conventions once gave
// site.domain_taken as an error code, of a module there is none of; the
// code is web.domain_taken.
func TestConventionsGiveExamplesTheCodeHas(t *testing.T) {
	codes := errorCodes(t)
	kinds := map[string]bool{}
	prefixes := map[string]bool{}
	events := map[string]bool{}
	for _, k := range committedKinds(t) {
		kinds[k.Name] = true
		prefixes[k.Prefix] = true
		for _, e := range k.Events {
			events[e] = true
		}
	}
	// The events modules declare beyond their kinds' are constants of
	// their packages.
	declared := func(event string) bool {
		module, _, _ := strings.Cut(event, ".")
		files, err := filepath.Glob(filepath.Join(repoRoot, "modules", module, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if !strings.HasSuffix(file, "_test.go") && strings.Contains(readDoc(t, file), `"`+event+`"`) {
				return true
			}
		}
		return false
	}
	text := readDoc(t, "conventions.md")
	for _, span := range spansOf(t, "conventions.md") {
		if errorCodeShape.MatchString(span) && !codes[span] && !kinds[span] {
			t.Errorf("conventions.md names %s, which is neither an error code nor a kind", span)
		}
	}
	_, naming, ok := strings.Cut(text, "\n## Naming\n")
	if !ok {
		t.Fatal("conventions.md has no Naming section")
	}
	naming, _, _ = strings.Cut(naming, "\n## ")
	checked := 0
	for _, line := range strings.Split(naming, "\n") {
		rule, examples, ok := strings.Cut(strings.TrimPrefix(line, "- "), ":")
		if !ok {
			continue
		}
		for _, m := range codeSpan.FindAllStringSubmatch(examples, -1) {
			name := m[1]
			if strings.Contains(name, "<") {
				continue
			}
			checked++
			var real bool
			switch {
			case rule == "Kinds" && strings.Contains(name, "."):
				real = kinds[name]
			case rule == "Kinds":
				real = prefixes[name]
			case rule == "Error codes":
				real = codes[name]
			case rule == "Events":
				real = events[name] || declared(name)
			default:
				t.Errorf("conventions.md gives %s as an example of %s, which this test doesn't know how to check", name, rule)
				continue
			}
			if !real {
				t.Errorf("conventions.md gives %s as an example of %s, and Racksail has none by that name", name, strings.ToLower(rule))
			}
		}
	}
	if checked == 0 {
		t.Error("conventions.md's naming rules give no examples")
	}
}
