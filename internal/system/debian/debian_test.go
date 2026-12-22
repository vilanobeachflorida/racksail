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
		for _, component := range Components {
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
		for _, name := range FromContrib {
			if !HasIn(Contrib, arch, name) || Has(arch, name) {
				t.Errorf("on %s: %s is in contrib %v, in main %v", arch, name, HasIn(Contrib, arch, name), Has(arch, name))
			}
		}
	}
	if Has("riscv64", "samba") {
		t.Error("an architecture that isn't recorded has samba")
	}
}

func TestKernelFlavor(t *testing.T) {
	for release, want := range map[string]string{
		"6.12.48+deb13-amd64":       "amd64",
		"6.12.48+deb13-cloud-amd64": "cloud-amd64",
		"6.12.48+deb13-rt-arm64":    "rt-arm64",
		"6.1.0-37-amd64":            "amd64",
		"6.1.0-37-cloud-arm64":      "cloud-arm64",
		"6.12.48":                   "",
		"amd64":                     "",
		"6.12.48+deb13-amd64 x":     "",
	} {
		if got := KernelFlavor(release); got != want {
			t.Errorf("%s: %q, want %q", release, got, want)
		}
	}
}
