package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseMemory(t *testing.T) {
	m, err := parseMemory("racksail-agent.service 31457280 10485760 1048576 16777216 0 3145728 0\nracksail-panel.service 52428800 0 0 0 0 0 0\n\n")
	if err != nil {
		t.Fatal(err)
	}
	agent := ServiceMemory{Current: 30 << 20, InactiveFile: 10 << 20, ActiveFile: 1 << 20, Anon: 16 << 20, Kernel: 3 << 20}
	if m["racksail-agent.service"] != agent || m["racksail-agent.service"].Held() != 20<<20 || m.Total() != 70<<20 {
		t.Errorf("memory = %+v", m)
	}
	if got := m.String(); got != "70.0 MiB (racksail-agent.service 20.0 MiB, racksail-panel.service 50.0 MiB)" {
		t.Errorf("String = %q", got)
	}
	if got := m.Breakdown(); !strings.HasPrefix(got, "racksail-agent.service: anon 16.0 MiB, active_file 1.0 MiB, shmem 0.0 MiB, kernel 3.0 MiB, sock 0.0 MiB; inactive_file 10.0 MiB, left out\nracksail-panel.service: anon 0.0 MiB") {
		t.Errorf("Breakdown = %q", got)
	}
	for _, bad := range []string{
		"",
		"racksail-panel.service 1 0",
		"racksail-panel.service many 0 0 0 0 0 0",
		"racksail-panel.service 1 none 0 0 0 0 0",
		"racksail-panel.service 1 0 0 0 0 0 0 0",
	} {
		if _, err := parseMemory(bad); err == nil {
			t.Errorf("parseMemory(%q) should fail", bad)
		}
	}
	if _, err := parseMemory("racksail-panel.service 1 0 0 0 0 lots 0"); err == nil || !strings.Contains(err.Error(), "kernel in memory.stat") {
		t.Errorf("a line that isn't a number must say which: %v", err)
	}
	if m, _ := parseMemory("racksail-panel.service 10 20 0 0 0 0 0"); m["racksail-panel.service"].Held() != 0 {
		t.Error("more inactive cache than memory, as the counters race, counts as nothing")
	}
}

func TestMedian(t *testing.T) {
	samples := []IdleMemory{
		{"a": {Current: 90}}, {"a": {Current: 10}}, {"a": {Current: 50}, "b": {Current: 5}}, {"a": {Current: 40}}, {"a": {Current: 1000}},
	}
	if got := median(samples); got.Total() != 55 {
		t.Errorf("median = %v", got)
	}
}

// fakeCgroups lays out a cgroup tree like the one systemd makes for
// Racksail's platform slice, with each service's memory in MiB and its
// inactive file cache; the rest is anonymous memory, but for 1 MiB of the
// kernel's.
func fakeCgroups(t *testing.T, services map[string][2]int) string {
	t.Helper()
	root := t.TempDir()
	slice := filepath.Join(root, "racksail.slice")
	// The accounts' slice sits inside the platform slice and isn't counted.
	if err := os.MkdirAll(filepath.Join(slice, "racksail-accounts.slice"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, mem := range services {
		dir := filepath.Join(slice, name)
		current := strconv.Itoa(mem[0]<<20) + "\n"
		stat := "anon " + strconv.Itoa((mem[0]-mem[1]-1)<<20) + "\nfile 99\nactive_file 0\ninactive_file " + strconv.Itoa(mem[1]<<20) +
			"\nkernel " + strconv.Itoa(1<<20) + "\nslab 7\n"
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "memory.current"), []byte(current), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "memory.stat"), []byte(stat), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestCheckIdleMemory(t *testing.T) {
	installStubs(t, map[string]string{"ssh": sshStub})
	server := SSH{Key: "unused", Port: 22, User: "admin"}
	ctx := context.Background()
	cgroups := fakeCgroups(t, map[string][2]int{
		"racksail-agent.service": {30, 10},
		"racksail-panel.service": {50, 0},
	})

	// A file the page cache holds, which the report lists where fincore can
	// tell.
	cached := filepath.Join(cgroups, "cached.bin")
	if err := os.WriteFile(cached, make([]byte, 2<<20), 0o644); err != nil {
		t.Fatal(err)
	}

	logs := t.TempDir()
	if err := checkIdleMemory(ctx, server, cgroups, cgroups, 0, 3, time.Millisecond, 100, logs); err != nil {
		t.Fatal(err)
	}
	report, _ := os.ReadFile(filepath.Join(logs, "memory.txt"))
	wants := []string{
		"sample 3: 70.0 MiB",
		"median: 70.0 MiB (racksail-agent.service 20.0 MiB, racksail-panel.service 50.0 MiB)",
		// A line memory.stat doesn't have, here shmem and sock, is 0.
		"racksail-agent.service: anon 19.0 MiB, active_file 0.0 MiB, shmem 0.0 MiB, kernel 1.0 MiB, sock 0.0 MiB; inactive_file 10.0 MiB, left out\n",
		"racksail-panel.service: anon 49.0 MiB, active_file 0.0 MiB, shmem 0.0 MiB, kernel 1.0 MiB, sock 0.0 MiB; inactive_file 0.0 MiB, left out\n",
		// Then each cgroup's whole memory.stat, and the lines of it for
		// memory the breakdown leaves out.
		"after the samples:\nracksail-agent.service: memory.current 31457280\n    anon 19922944\n    file 99\n",
		"\n  slab 0.0 MiB\n",
		"\ntransparent huge pages: ",
		"\npage cache, the files it holds most of:\n",
		"\nthe agent's operations in the last five minutes:\n",
	}
	if _, err := exec.LookPath("fincore"); err == nil {
		wants = append(wants, " MiB "+cached+"\n")
	}
	for _, want := range wants {
		if !strings.Contains(string(report), want) {
			t.Errorf("memory.txt doesn't say %q:\n%s", want, report)
		}
	}

	err := checkIdleMemory(ctx, server, cgroups, cgroups, 0, 1, time.Millisecond, 64, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "70.0 MiB") || !strings.Contains(err.Error(), "over the 64 MiB budget") {
		t.Errorf("services over the budget must fail with what they hold: %v", err)
	}

	empty := fakeCgroups(t, nil)
	if err := checkIdleMemory(ctx, server, empty, empty, 0, 1, time.Millisecond, 100, t.TempDir()); err == nil || !strings.Contains(err.Error(), "no services run") {
		t.Errorf("a slice without services must fail: %v", err)
	}

	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	if err := checkIdleMemory(waitCtx, server, cgroups, cgroups, time.Hour, 1, time.Millisecond, 100, t.TempDir()); err == nil {
		t.Error("settling must stop when the run ends")
	}
}
