package main

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// IdleMemory is what each of Racksail's own services holds.
type IdleMemory map[string]ServiceMemory

// ServiceMemory is what a service's cgroup holds, in bytes: its
// memory.current, and the lines of its memory.stat that say what makes
// that up.
type ServiceMemory struct {
	Current                                             int64
	InactiveFile, ActiveFile, Anon, Shmem, Kernel, Sock int64
}

// Held is what the budget counts: all of it but the inactive file cache.
// More inactive cache than memory, as the counters race, counts as
// nothing.
func (s ServiceMemory) Held() int64 { return max(s.Current-s.InactiveFile, 0) }

// memoryStats are the lines of memory.stat that memoryScript prints after
// memory.current, in the order of ServiceMemory's fields.
var memoryStats = []string{"inactive_file", "active_file", "anon", "shmem", "kernel", "sock"}

// Total is what the services hold together.
func (m IdleMemory) Total() int64 {
	var total int64
	for _, s := range m {
		total += s.Held()
	}
	return total
}

func mib(n int64) string {
	return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
}

func (m IdleMemory) names() []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func (m IdleMemory) String() string {
	names := m.names()
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = name + " " + mib(m[name].Held())
	}
	return mib(m.Total()) + " (" + strings.Join(parts, ", ") + ")"
}

// Breakdown says what each service's memory is made of, a line each, in
// memory.stat's words.
func (m IdleMemory) Breakdown() string {
	var b strings.Builder
	for _, name := range m.names() {
		s := m[name]
		fmt.Fprintf(&b, "%s: anon %s, active_file %s, shmem %s, kernel %s, sock %s; inactive_file %s, left out\n",
			name, mib(s.Anon), mib(s.ActiveFile), mib(s.Shmem), mib(s.Kernel), mib(s.Sock), mib(s.InactiveFile))
	}
	return b.String()
}

// memoryScript prints every service in Racksail's platform slice with its
// cgroup's memory.current and the memoryStats lines of its memory.stat, 0
// for a line the kernel doesn't have. The budget leaves the inactive file
// cache out, as container runtimes do for a working set: the kernel drops
// it first, and a service doesn't hold it.
func memoryScript(cgroups string) string {
	return `for d in ` + cgroups + `/` + system.PlatformSlice + `/*.service; do
	[ -d "$d" ] || continue
	printf '%s %s %s\n' "${d##*/}" "$(cat "$d/memory.current")" "$(awk -v keys='` + strings.Join(memoryStats, " ") + `' '
		BEGIN { n = split(keys, k, " ") }
		{ v[$1] = $2 }
		END { for (i = 1; i <= n; i++) printf "%s%s", (i > 1 ? " " : ""), ((k[i] in v) ? v[k[i]] : 0) }' "$d/memory.stat")"
done`
}

// parseMemory reads what memoryScript prints.
func parseMemory(out string) (IdleMemory, error) {
	m := IdleMemory{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) != 2+len(memoryStats) {
			return nil, fmt.Errorf("reading the services' memory: unexpected line %q", line)
		}
		n := make([]int64, len(f)-1)
		for i, field := range f[1:] {
			var err error
			if n[i], err = strconv.ParseInt(field, 10, 64); err != nil {
				what := "memory.current"
				if i > 0 {
					what = memoryStats[i-1] + " in memory.stat"
				}
				return nil, fmt.Errorf("reading %s's %s: %w", f[0], what, err)
			}
		}
		m[f[0]] = ServiceMemory{
			Current:      n[0],
			InactiveFile: n[1], ActiveFile: n[2], Anon: n[3], Shmem: n[4], Kernel: n[5], Sock: n[6],
		}
	}
	if len(m) == 0 {
		return nil, fmt.Errorf("no services run in %s, so there is no memory to measure", system.PlatformSlice)
	}
	return m, nil
}

// median returns the sample whose total is the median, so one busy moment
// doesn't decide the measurement.
func median(samples []IdleMemory) IdleMemory {
	sorted := slices.Clone(samples)
	slices.SortFunc(sorted, func(a, b IdleMemory) int { return cmp.Compare(a.Total(), b.Total()) })
	return sorted[len(sorted)/2]
}

// Idle memory is measured this many times, this far apart.
const (
	memorySamples = 5
	memoryEvery   = 10 * time.Second
)

// checkIdleMemory lets the server settle, measures what Racksail's own
// services hold and compares it with the budget in MiB. Every module is off
// on a fresh install, which decision R5 says idles under 100 MB.
func checkIdleMemory(ctx context.Context, s SSH, cgroups string, settle time.Duration, samples int, every time.Duration, budget int, logs string) error {
	log.Printf("letting the server settle for %s before measuring its memory", settle)
	if err := sleep(ctx, settle); err != nil {
		return err
	}
	var taken []IdleMemory
	var report strings.Builder
	for i := range samples {
		if i > 0 {
			if err := sleep(ctx, every); err != nil {
				return err
			}
		}
		out, err := s.Run(ctx, memoryScript(cgroups))
		if err != nil {
			return fmt.Errorf("measuring the services' memory: %w\n%s", err, strings.TrimSpace(string(out)))
		}
		m, err := parseMemory(string(out))
		if err != nil {
			return err
		}
		taken = append(taken, m)
		fmt.Fprintf(&report, "sample %d: %s\n", i+1, m)
	}
	idle := median(taken)
	fmt.Fprintf(&report, "median: %s\nbudget: %d MiB\n\nin the median sample:\n%s", idle, budget, idle.Breakdown())
	if err := os.WriteFile(filepath.Join(logs, "memory.txt"), []byte(report.String()), 0o644); err != nil {
		return err
	}
	log.Printf("Racksail's services idle at %s; the budget is %d MiB", idle, budget)
	// What each service's memory is made of goes to the run's log too,
	// where a failed run shows it without its files.
	for _, line := range strings.Split(strings.TrimSuffix(idle.Breakdown(), "\n"), "\n") {
		log.Print(line)
	}
	if idle.Total() >= int64(budget)<<20 {
		return fmt.Errorf("idle, Racksail's services hold %s, over the %d MiB budget (decision R5 in docs/architecture/decisions.md)", idle, budget)
	}
	return nil
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
