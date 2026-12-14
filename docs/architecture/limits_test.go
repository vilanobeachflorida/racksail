package architecture

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	// setProperty finds where a text speaks of systemctl set-property, by
	// its name, the directory it keeps what it sets in, or the system
	// layer's method that runs it.
	setProperty = regexp.MustCompile(`\bset-property\b|\bsystem\.control\b|\bUnits\.SetProperties\b`)
	// setsUnitProperties finds a call of that method, through the system
	// layer's Units as code above it reaches them.
	setsUnitProperties = regexp.MustCompile(`\.Units\.SetProperties\(`)
)

func TestSetProperty(t *testing.T) {
	for _, s := range []string{
		"the ones `systemctl set-property` keeps under `system.control`",
		"with a drop-in or with resource limits set-property keeps in one",
		"the simulated server keeps what `Units.SetProperties` sets where systemd does",
	} {
		if !setProperty.MatchString(s) {
			t.Errorf("%q isn't found", s)
		}
	}
	for _, s := range []string{
		"Racksail sets limits as directives of the units and drop-ins it writes",
		"env.System.ZFS.SetProperties sets a dataset's properties",
	} {
		if setProperty.MatchString(s) {
			t.Errorf("%q is found", s)
		}
	}
	if !setsUnitProperties.MatchString("return env.System.Units.SetProperties(ctx, in.Name, in.Runtime, props...)") ||
		setsUnitProperties.MatchString("return Changed(effect), env.System.ZFS.SetProperties(ctx, in.Name, todo)") {
		t.Error("calls of Units.SetProperties are told from those of ZFS.SetProperties wrongly")
	}
}

// aboveTheSystemLayer reports whether a Go file is code that uses the
// system layer rather than implements it, its tests aside.
func aboveTheSystemLayer(file string) bool {
	return !strings.HasSuffix(file, "_test.go") && !strings.HasPrefix(file, "internal/system/")
}

// TestSetPropertyIsDescribedOnlyWhileUsed holds these documents, the
// site's pages and the comments of the code above the system layer to how
// Racksail sets resource limits: they speak of systemctl set-property, and
// of the drop-ins it keeps under system.control, only while code above the
// system layer calls Units.SetProperties. When SetUnitProperties went from
// the agent, and with it the only such call, the system layer's page still
// said the agent read what set-property keeps to tell whether a limit was
// in place, and internals.md and a validator's comment still spoke of it.
func TestSetPropertyIsDescribedOnlyWhileUsed(t *testing.T) {
	var callers []string
	for _, f := range trackedFiles(t) {
		if path.Ext(f) != ".go" || strings.Contains("/"+f, "/testdata/") || !aboveTheSystemLayer(f) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(repoRoot, f))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			t.Fatal(err)
		}
		if setsUnitProperties.Match(data) {
			callers = append(callers, f)
		}
	}
	if len(callers) > 0 {
		t.Skipf("%s call Units.SetProperties, so what set-property keeps is Racksail's to describe", strings.Join(callers, ", "))
	}
	for _, doc := range documents(t) {
		for _, b := range blocks(readDoc(t, doc)) {
			if m := setProperty.FindString(b); m != "" {
				t.Errorf("%s speaks of %s, though nothing in Racksail sets unit properties with it: limits are directives of units and drop-ins", doc, m)
			}
		}
	}
	for where, comment := range goComments(t, aboveTheSystemLayer) {
		if m := setProperty.FindString(comment); m != "" {
			t.Errorf("%s speaks of %s, though nothing in Racksail sets unit properties with it: limits are directives of units and drop-ins", where, m)
		}
	}
}
