package debian

import (
	"slices"
	"strings"
	"testing"
)

func TestReadIndex(t *testing.T) {
	index := "Package: libfoo-dev\nProvides: libfoo-api\n\nPackage: one\nProvides: virtual-a, shared (= 1)\n\nPackage: two\nProvides: shared\n"
	have, err := ReadIndex(strings.NewReader(index))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"libfoo-dev": true, "one": true, "libfoo-api": true, "virtual-a": true, "shared": false, "nothing": false} {
		if have[name] != want {
			t.Errorf("%s: %v, want %v", name, have[name], want)
		}
	}
}

// The record is there for every architecture, sorted, which Has relies on,
// and holds nothing known to be missing.
func TestRecord(t *testing.T) {
	for _, arch := range Arches {
		for _, component := range []string{Main, Firmware} {
			have := Packages(component, arch)
			if len(have) == 0 {
				t.Errorf("%s is empty", Record(component, arch))
			}
			if !slices.IsSorted(have) || len(slices.Compact(slices.Clone(have))) != len(have) {
				t.Errorf("%s isn't sorted, or has a package twice", Record(component, arch))
			}
			for name := range KnownMissing {
				if slices.Contains(have, name) {
					t.Errorf("%s has %s, which KnownMissing says Debian doesn't", Record(component, arch), name)
				}
			}
		}
		if !Has(arch, "samba") || Has(arch, "wsdd") || Has(arch, "") {
			t.Errorf("on %s: samba %v, wsdd %v", arch, Has(arch, "samba"), Has(arch, "wsdd"))
		}
	}
	if Has("riscv64", "samba") {
		t.Error("an architecture that isn't recorded has samba")
	}
}
