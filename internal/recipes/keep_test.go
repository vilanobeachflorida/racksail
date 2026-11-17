package recipes

import (
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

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
