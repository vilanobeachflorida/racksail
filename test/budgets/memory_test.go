package main

import (
	"strings"
	"testing"
)

// smaps is part of /proc/<pid>/smaps for a Go binary: its code, its data,
// which it copied some pages of on write, a heap arena and the vDSO.
const smaps = `00400000-02a3d000 r-xp 00000000 08:01 1048602                            /usr/local/bin/racksail
Size:              39156 kB
KernelPageSize:        4 kB
MMUPageSize:           4 kB
Rss:               20480 kB
Pss:               20480 kB
Private_Clean:     20480 kB
Private_Dirty:         0 kB
Referenced:         3072 kB
Anonymous:             0 kB
AnonHugePages:         0 kB
Swap:                  0 kB
SwapPss:               0 kB
Locked:                0 kB
THPeligible:           0
VmFlags: rd ex mr mw me dw sd
04a3d000-04c3d000 rw-p 0463d000 08:01 1048602                            /usr/local/bin/racksail
Size:               2048 kB
Rss:                2048 kB
Referenced:         1843 kB
Anonymous:          1536 kB
VmFlags: rd wr mr mw me ac sd
c000000000-c004000000 rw-p 00000000 00:00 0
Size:              65536 kB
Rss:               61440 kB
Referenced:        10240 kB
Anonymous:         61440 kB
AnonHugePages:      2048 kB
VmFlags: rd wr mr mw me ac sd
7ffd1a9f0000-7ffd1a9f2000 r-xp 00000000 00:00 0                          [vdso]
Size:                  8 kB
Rss:                   4 kB
Referenced:            4 kB
Anonymous:             0 kB
VmFlags: rd ex mr mw me de sd
`

func TestWorkingSetCountsAnonymousMemoryAndTheFilePagesTouched(t *testing.T) {
	got, err := workingSet(strings.NewReader(smaps), true)
	if err != nil {
		t.Fatal(err)
	}
	// The code touched 3 MiB of itself; the data had 1.5 MiB copied and
	// touched more; the heap is held whole, however little was touched.
	if want := int64(3072+1843+61440+4) << 10; got != want {
		t.Errorf("working set = %d, want %d", got, want)
	}
}

func TestWorkingSetCountsEveryResidentPageWithoutReferencedBits(t *testing.T) {
	got, err := workingSet(strings.NewReader(smaps), false)
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(20480+2048+61440+4) << 10; got != want {
		t.Errorf("resident memory = %d, want %d", got, want)
	}
}

func TestWorkingSetRefusesWhatIsntSmaps(t *testing.T) {
	for name, in := range map[string]string{
		"empty":       "",
		"bad number":  "00400000-02a3d000 r-xp 00000000 08:01 1 /bin/x\nRss: lots kB\n",
		"other units": "00400000-02a3d000 r-xp 00000000 08:01 1 /bin/x\nRss: 4 MB\n",
	} {
		if _, err := workingSet(strings.NewReader(in), true); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestFootprintReadsVmmap(t *testing.T) {
	out := `Process:         racksail [4242]
Path:            /Users/dev/racksail/bin/racksail
Physical footprint:         92.6M
Physical footprint (peak):  118.3M
Idle exit:                  untracked
`
	got, err := footprint(out)
	if err != nil {
		t.Fatal(err)
	}
	// 92.6 MiB, as near to the byte as vmmap's rounding allows.
	if want := int64(97098137); got != want {
		t.Errorf("footprint = %d, want %d", got, want)
	}
	for in, want := range map[string]int64{
		"Physical footprint:   4M\n":   4 << 20,
		"Physical footprint:   512K\n": 512 << 10,
		"Physical footprint:   1.5G\n": 3 << 29,
		"Physical footprint:   4096\n": 4096,
	} {
		if got, err := footprint(in); err != nil || got != want {
			t.Errorf("footprint(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	if _, err := footprint("Physical footprint (peak):  118.3M\n"); err == nil {
		t.Error("read the peak as the footprint")
	}
}

func TestMedianIgnoresABusyMoment(t *testing.T) {
	if got := median([]int64{90, 300, 88, 91, 89}); got != 90 {
		t.Errorf("median = %d, want 90", got)
	}
	if got := median([]int64{2, 1}); got != 2 {
		t.Errorf("median of two = %d, want the higher, 2", got)
	}
	if got := median(nil); got != 0 {
		t.Errorf("median of nothing = %d", got)
	}
}

func TestMemoryCheck(t *testing.T) {
	m := MemoryResult{Samples: []int64{80 << 20, 81 << 20, 79 << 20}, Median: 80 << 20, Method: "working set", Enforced: true}
	if c := memoryCheck(m, 100<<20); !c.Passed || c.Missed() || c.Measured != "80.0 MiB" || c.Budget != "100.0 MiB" {
		t.Errorf("under budget: %+v", c)
	}
	if c := memoryCheck(m, 80<<20); c.Passed || !c.Missed() {
		t.Errorf("at the budget, which it must stay under: %+v", c)
	}
	m.Enforced, m.Why = false, "macOS counts differently"
	if c := memoryCheck(m, 50<<20); c.Missed() || !strings.Contains(c.Detail, "macOS counts differently") {
		t.Errorf("a measurement the budget isn't for failed the run: %+v", c)
	}
}
