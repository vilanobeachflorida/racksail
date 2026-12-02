package addon

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Every capability the SDK names has a helper behind it, and the helper of
// each capability the protocol document describes method by method
// registers those methods. Importer, whose inventories hold the archive's
// items, takes Provide and the bodies the document describes.
func TestCapabilityHelpersRegisterTheProtocolsMethods(t *testing.T) {
	a := New(Manifest{ID: "all", Name: "All", Version: "1.0.0", License: "MIT", Source: "https://example.com/all", Author: "A", Description: "D"})
	a.ProvideDNS(nil)
	a.ProvideSignIn(nil)
	a.ProvideSecondStep(nil)
	a.ProvideNotifier(nil)
	a.ProvideAI(nil)
	a.ProvideBilling(nil)
	a.ProvideFailoverIPs(nil)

	f, err := parser.ParseFile(token.NewFileSet(), "provide.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var named []string
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, n := range vs.Names {
				if !strings.HasPrefix(n.Name, "Capability") || i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok {
					continue
				}
				v, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				named = append(named, v)
			}
		}
	}
	if len(named) == 0 {
		t.Fatal("no capability names in provide.go")
	}
	for _, c := range named {
		if !slices.Contains(Capabilities, c) {
			t.Errorf("%s isn't a capability manifests may list", c)
		}
		if len(a.provide[c]) == 0 {
			t.Errorf("the SDK names %s, but no helper provides it", c)
		}
	}

	data, err := os.ReadFile(filepath.Join("..", "..", "spec", "addon-protocol.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	described := map[string][]string{}
	for path := range doc.Paths {
		rest, ok := strings.CutPrefix(path, "/provide/")
		if c, m, _ := strings.Cut(rest, "/"); ok && !strings.HasPrefix(c, "{") {
			described[c] = append(described[c], m)
		}
	}
	if len(described) == 0 {
		t.Fatal("the protocol document describes no capability's methods")
	}
	for c, methods := range described {
		if c == "importer" {
			continue
		}
		got := slices.Sorted(maps.Keys(a.provide[c]))
		slices.Sort(methods)
		if !slices.Equal(got, methods) {
			t.Errorf("the protocol describes %s's methods %v, and its helper registers %v", c, methods, got)
		}
	}
}
