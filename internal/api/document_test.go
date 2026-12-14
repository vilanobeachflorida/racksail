package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

// corePackages are the parts of Racksail whose types the core's own
// operations take and answer with. The schemas of other parts' types, such
// as modules' and the catalog's, only come with the whole binary, whose
// TestEverySchemaFieldIsDescribed holds them to the same.
var corePackages = []string{
	"internal/api", "internal/api/httpapi", "internal/auth", "internal/auth/account", "internal/auth/identity",
	"internal/changeset", "internal/events", "internal/events/webhook", "internal/jobs", "internal/store", "internal/system",
}

// Every field of the schemas of the core's operations has a description:
// the same text documents the API, labels the racksail command's help and
// describes the assistant's tools, which otherwise show bare field names.
// That includes the schemas the API builds itself, those of every kind's
// resources and requests.
func TestCoreSchemasDescribeEveryField(t *testing.T) {
	reg := New(Options{Documented: true}).api.OpenAPI().Components.Schemas
	core := func(typ reflect.Type) bool {
		if typ == nil || typ.PkgPath() == "" {
			// Built by the API, or an operation's own body.
			return true
		}
		return slices.ContainsFunc(corePackages, func(p string) bool {
			return strings.HasSuffix(typ.PkgPath(), "/racksail/"+p)
		})
	}
	var missing []string
	for name, schema := range reg.Map() {
		if !core(reg.TypeFromRef("#/components/schemas/" + name)) {
			continue
		}
		for prop, p := range schema.Properties {
			if p.Description == "" && prop != "$schema" {
				missing = append(missing, name+"."+prop)
			}
		}
	}
	sort.Strings(missing)
	for _, m := range missing {
		t.Errorf("%s has no description", m)
	}
}

// The panel's server keeps only the schemas Huma checks requests against,
// those of parameters and bodies with every schema they refer to, and
// leaves answers and their schemas to the document.
func TestServingServerKeepsWhatRequestsAreCheckedAgainst(t *testing.T) {
	s := newStack(t, RateLimit{}).server
	reg := s.api.OpenAPI().Components.Schemas
	if reg.Map()["Problem"] != nil {
		t.Error("the schemas of answers stay")
	}
	if s.documentation().api.OpenAPI().Components.Schemas.Map()["Problem"] == nil {
		t.Fatal("the document has no Problem schema")
	}
	var missing []string
	refer := func(from string, schema any) {
		raw, err := json.Marshal(schema)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range refPattern.FindAllSubmatch(raw, -1) {
			if reg.Map()[string(m[1])] == nil {
				missing = append(missing, from+" refers to "+string(m[1]))
			}
		}
	}
	bodies := 0
	for path, item := range s.api.OpenAPI().Paths {
		for _, op := range []*huma.Operation{item.Get, item.Head, item.Post, item.Put, item.Patch, item.Delete} {
			if op == nil {
				continue
			}
			if op.Responses != nil {
				t.Errorf("%s keeps its answers", op.OperationID)
			}
			for _, p := range op.Parameters {
				refer(path+" "+p.Name, p.Schema)
			}
			if op.RequestBody != nil {
				bodies++
				refer(op.OperationID, op.RequestBody)
			}
		}
	}
	for name, schema := range reg.Map() {
		refer(name, schema)
	}
	if bodies == 0 {
		t.Fatal("no operation takes a body")
	}
	sort.Strings(missing)
	for _, m := range missing {
		t.Error(m)
	}
}

// The panel's server serves every operation of the document, the kinds'
// too, though only the document describes them.
func TestServingServerServesTheWholeDocument(t *testing.T) {
	s := newStack(t, RateLimit{}).server
	param := regexp.MustCompile(`\{[^}]+\}`)
	n := 0
	for path, item := range s.documentation().api.OpenAPI().Paths {
		for method, op := range map[string]*huma.Operation{
			http.MethodGet: item.Get, http.MethodHead: item.Head, http.MethodPost: item.Post,
			http.MethodPut: item.Put, http.MethodPatch: item.Patch, http.MethodDelete: item.Delete,
		} {
			if op == nil {
				continue
			}
			n++
			probe := httptest.NewRequest(method, param.ReplaceAllString(path, "x"), nil)
			if _, pattern := s.mux.Handler(probe); pattern == "" || pattern == apiRoot || pattern == apiRoot+"/" {
				t.Errorf("the panel's server doesn't serve %s %s (%s)", method, path, op.OperationID)
			}
		}
	}
	if n == 0 {
		t.Fatal("the document has no operations")
	}
}

// Whatever asks for the document while it is being written, or for the
// server that documents every operation while it is being built, as the
// operations catalog does, gets that one: requests that come at once build
// it once. Nothing keeps it, so a request that comes after builds it again.
func TestDocumentationIsBuiltOnceForWhateverAsksMeanwhile(t *testing.T) {
	s := newServer()
	build := s.documented.build
	var builds atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	s.documented.build = func() *Server {
		if builds.Add(1) == 1 {
			close(started)
			<-release
		}
		return build()
	}
	const requests = 8
	served := make([]string, requests)
	var wg sync.WaitGroup
	serve := func(i int) {
		defer wg.Done()
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/openapi.json", nil))
		if rec.Code != http.StatusOK {
			t.Errorf("request %d for the document: %d", i, rec.Code)
		}
		served[i] = rec.Body.String()
	}
	var catalog []Operation
	wg.Add(1)
	go serve(0)
	<-started
	wg.Add(requests)
	for i := 1; i < requests; i++ {
		go serve(i)
	}
	go func() {
		defer wg.Done()
		catalog = s.Catalog()
	}()
	waited := waiting(&s.document, requests-1) && waiting(&s.documented, 1)
	close(release)
	wg.Wait()
	if !waited {
		t.Fatal("what asked while the document was being built didn't wait for it")
	}
	if n := builds.Load(); n != 1 {
		t.Errorf("%d requests and the catalog built %d documented servers, want 1", requests, n)
	}
	doc, err := build().OpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	for i, body := range served {
		if body != string(doc) {
			t.Errorf("request %d got a document other than a documented server's", i)
		}
	}
	if len(catalog) == 0 {
		t.Error("the catalog is empty")
	}
	if again, err := s.OpenAPI(); err != nil || string(again) != string(doc) || builds.Load() != 2 {
		t.Errorf("a request after the build got the same document %t (%v) from %d builds, want it from a second", string(again) == string(doc), err, builds.Load())
	}
}
