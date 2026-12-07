package migration

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// The modules table of the architecture docs names every package a
// migration may install for its scans and copies.
func TestModulesTableNamesTheSoftware(t *testing.T) {
	raw, err := os.ReadFile("../../docs/architecture/modules.md")
	if err != nil {
		t.Fatal(err)
	}
	var row []string
	for line := range strings.SplitSeq(string(raw), "\n") {
		if strings.HasPrefix(line, "| `migration` |") {
			row = strings.Split(line, "|")
		}
	}
	// The row's cells are the module, its name, what it does, the
	// software it installs and what it needs.
	if len(row) != 7 {
		t.Fatalf("the modules table's migration row is %q", row)
	}
	var listed []string
	for p := range strings.SplitSeq(row[4], ",") {
		listed = append(listed, strings.TrimSpace(p))
	}
	// What scans need is among what copies may.
	for _, sw := range copySoftware {
		if !slices.Contains(listed, sw) {
			t.Errorf("the modules table's migration row lists %q, without %s", listed, sw)
		}
	}
}
