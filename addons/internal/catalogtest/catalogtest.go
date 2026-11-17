// Package catalogtest checks an official add-on against its item in the
// catalog, so what the catalog offers is what the add-on serves.
package catalogtest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	addon "github.com/vilanobeachflorida/racksail/sdk/go"
)

// Manifest checks that the add-on's addon.yaml in catalog/addons, without
// its comment lines, is the manifest the add-on prints with its manifest
// command. It runs from the add-on's directory, as go test does.
func Manifest(t testing.TB, a *addon.Addon) {
	t.Helper()
	want, err := a.ManifestYAML()
	if err != nil {
		t.Fatalf("the add-on's manifest: %v", err)
	}
	id := a.Manifest().ID
	path := filepath.Join("..", "..", "catalog", "addons", id, "addon.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the add-on has no item in the catalog: %v", err)
	}
	var kept strings.Builder
	for _, line := range strings.SplitAfter(string(data), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			kept.WriteString(line)
		}
	}
	if kept.String() != string(want) {
		t.Errorf("%s isn't the manifest the add-on serves with; write it again with\n\tcd addons && go run ./%s manifest > ../catalog/addons/%s/addon.yaml\nThe add-on's manifest is\n%s", path, id, id, want)
	}
}
