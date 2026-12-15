package installer

import (
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

var updateStickLayer = flag.Bool("update-stick-layer", false, "rewrite the golden file of the USB image's Racksail layer")

// The Racksail layer is all that tells the USB image from plain Debian with
// a NAS's software, so a change to it shows up in review.
func TestStickLayer(t *testing.T) {
	files, links, err := StickLayer()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	have := map[string]bool{}
	for _, f := range files {
		if have[f.Path] {
			t.Errorf("%s is written twice", f.Path)
		}
		have[f.Path] = true
		fmt.Fprintf(&b, "==> %s %04o\n", f.Path, f.Mode)
		// What an installed server gets too has tests of its own.
		if strings.Contains(f.Path, "usb") {
			b.Write(f.Content)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(links)) {
		fmt.Fprintf(&b, "%s -> %s\n", name, links[name])
	}
	golden := filepath.Join("testdata", "stick-layer.golden")
	if *updateStickLayer {
		if err := os.WriteFile(golden, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if b.String() != string(want) {
		t.Errorf("the layer differs from %s; run go test ./internal/installer -update-stick-layer after an intended change\n%s", golden, b.String())
	}

	// Everything an install writes that isn't the answers' is there too.
	installed, err := systemFiles(&Answers{Mode: ModeInstall}, imageMemory)
	if err != nil {
		t.Fatal(err)
	}
	// These are the server's own, which the stick's settings bring, or
	// Debian's layer has them.
	own := []string{"/etc/hostname", "/etc/hosts", "/etc/locale.gen", "/etc/default/locale"}
	for _, f := range installed {
		if !have[f.Path] && !slices.Contains(own, f.Path) && !strings.HasPrefix(f.Path, system.NetworkdDir) {
			t.Errorf("an installed server has %s, which the USB image lacks", f.Path)
		}
	}
	for _, unit := range enabledUnits {
		if have[system.UnitDir+"/"+unit] && !slices.ContainsFunc(slices.Collect(maps.Keys(links)), func(l string) bool { return strings.HasSuffix(l, ".wants/"+unit) }) {
			t.Errorf("%s starts on an installed server and not on one that runs from a stick", unit)
		}
	}
}
