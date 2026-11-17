package recipes

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// An upgrade replaces a spec whole, so what the kind filled in when the
// resource was made, and what neither version of the recipe sets, is
// carried into it; what the new version sets wins, and what the old one
// set and the new one dropped goes.
func TestCarryKeepsWhatTheRecipesDontSet(t *testing.T) {
	doc := map[string]any{
		"name":    "films",
		"web":     map[string]any{"port": 8097, "publish": true},
		"volumes": []any{map[string]any{"name": "config"}},
	}
	cur := map[string]any{
		"name":    "films",
		"dataDir": "/srv/racksail/containers/films",
		"web":     map[string]any{"port": 8096, "publish": true, "localPort": 20001},
		"volumes": []any{map[string]any{"name": "config"}, map[string]any{"name": "cache"}},
		"env":     map[string]any{"JELLYFIN_CACHE": "/cache"},
		"labels":  map[string]any{"owner": "family"},
	}
	set := map[string]any{
		"name":    "${inputs.name}",
		"web":     map[string]any{"port": 8096, "publish": true},
		"volumes": []any{},
		"env":     map[string]any{"JELLYFIN_CACHE": "/cache"},
	}
	carry(doc, cur, set)
	want := map[string]any{
		"name":    "films",
		"dataDir": "/srv/racksail/containers/films",
		"web":     map[string]any{"port": 8097, "publish": true, "localPort": 20001},
		"volumes": []any{map[string]any{"name": "config"}},
		"labels":  map[string]any{"owner": "family"},
	}
	if !reflect.DeepEqual(doc, want) {
		t.Errorf("carried = %v\nwant %v", doc, want)
	}
}

func TestHasFeature(t *testing.T) {
	v2 := []string{"fpu", "sse2", "cx16", "lahf_lm", "popcnt", "sse4_1", "sse4_2", "ssse3"}
	for _, c := range []struct {
		name    string
		facts   system.MachineFacts
		feature string
		want    bool
	}{
		{"an x86-64-v2 processor", system.MachineFacts{Arch: "amd64", CPU: system.CPUInfo{Flags: v2}}, "x86-64-v2", true},
		{"a first x86-64 processor", system.MachineFacts{Arch: "amd64", CPU: system.CPUInfo{Flags: []string{"fpu", "sse2", "cx16", "lahf_lm"}}}, "x86-64-v2", false},
		{"an ARM processor", system.MachineFacts{Arch: "arm64", CPU: system.CPUInfo{Flags: []string{"fp", "asimd"}}}, "x86-64-v2", true},
		{"a processor flag", system.MachineFacts{Arch: "amd64", CPU: system.CPUInfo{Flags: v2}}, "sse4_2", true},
		{"a missing processor flag", system.MachineFacts{Arch: "amd64", CPU: system.CPUInfo{Flags: v2}}, "avx2", false},
		{"KVM", system.MachineFacts{Arch: "amd64", KVM: true}, "kvm", true},
		{"no IOMMU", system.MachineFacts{Arch: "amd64", KVM: true}, "iommu", false},
	} {
		if got := HasFeature(c.facts, c.feature); got != c.want {
			t.Errorf("%s has %s: %v, want %v", c.name, c.feature, got, c.want)
		}
	}
}

// An upgrade that keeps a password given at install doesn't check the
// placeholder standing in for it against the input's pattern.
func TestUpgradeKeepsPasswordsWithAPattern(t *testing.T) {
	ctx := context.Background()
	recipe := strings.Replace(wordpress, "{name: dbPassword, type: password, label: Database password, required: true}",
		`{name: dbPassword, type: password, label: Database password, required: true, pattern: "[a-z ]{12,64}"}`, 1) +
		"health:\n  - {type: resource, target: site}\n"
	c := newCatalogServer(t)
	c.add(recipe, nil)
	p := newPanel(t, nil)
	cat := p.addCatalog(t, c, c.srv.URL)
	if _, err := p.catalogs.Sync(ctx, cat); err != nil {
		t.Fatal(err)
	}
	req, err := p.recipes.InstallRequest(ctx, InstallInput{
		Source: Source{Catalog: cat, Item: "wordpress"}, Scope: p.newAccount(t),
		Inputs: map[string]any{"domain": "blog.example.com", "dbPassword": "correct horse"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if cs := p.submit(t, req); cs.State != changeset.StateApplied {
		t.Fatalf("install: %s %s", cs.State, cs.Error)
	}
	id := req.Changes[0].ID
	c.add(strings.Replace(recipe, `version: "6.8.3"`, `version: "6.9.0"`, 1), nil)
	if _, err := p.catalogs.Sync(ctx, cat); err != nil {
		t.Fatal(err)
	}
	// A password given again is still held to the pattern.
	if _, err := p.recipes.UpgradeRequest(ctx, id, UpgradeInput{Inputs: map[string]any{"dbPassword": "short"}}); !ErrBadInput.Is(err) {
		t.Errorf("a password given again that doesn't match: %v", err)
	}
	up, err := p.recipes.UpgradeRequest(ctx, id, UpgradeInput{})
	if err != nil {
		t.Fatalf("upgrading without the password again: %v", err)
	}
	if cs := p.submit(t, up); cs.State != changeset.StateApplied {
		t.Fatalf("upgrade: %s %s", cs.State, cs.Error)
	}
}
