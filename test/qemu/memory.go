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

// Held is what the budget counts: all of it but the file cache, active or
// not. A file's pages are charged to the cgroup that read them first, so on
// an installed server one service carries most of the binary all of them
// run, and after the first boot the agent carries apt's lists and caches
// from installing what the server needs. An idle server with memory to
// spare never ages those pages, so they stay active long after anything
// touched them, while a server set up from a cloud image read the same
// files outside Racksail's slice. More file cache than memory, as the
// counters race, counts as nothing.
func (s ServiceMemory) Held() int64 { return max(s.Current-s.InactiveFile-s.ActiveFile, 0) }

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
		fmt.Fprintf(&b, "%s: anon %s, shmem %s, kernel %s, sock %s; active_file %s, inactive_file %s, left out\n",
			name, mib(s.Anon), mib(s.Shmem), mib(s.Kernel), mib(s.Sock), mib(s.ActiveFile), mib(s.InactiveFile))
	}
	return b.String()
}

// memoryScript prints every service in Racksail's platform slice with its
// cgroup's memory.current and the memoryStats lines of its memory.stat, 0
// for a line the kernel doesn't have. The budget leaves the file cache out,
// for the reasons Held gives.
func memoryScript(cgroups string) string {
	return `for d in ` + cgroups + `/` + system.PlatformSlice + `/*.service; do
	[ -d "$d" ] || continue
	printf '%s %s %s\n' "${d##*/}" "$(cat "$d/memory.current")" "$(awk -v keys='` + strings.Join(memoryStats, " ") + `' '
		BEGIN { n = split(keys, k, " ") }
		{ v[$1] = $2 }
		END { for (i = 1; i <= n; i++) printf "%s%s", (i > 1 ? " " : ""), ((k[i] in v) ? v[k[i]] : 0) }' "$d/memory.stat")"
done`
}

// memoryDetailsScript prints, for each service in Racksail's platform
// slice, its cgroup's memory.current and whole memory.stat, indented; the
// lines of memory.stat for memory the breakdown's lines leave out, such as
// huge pages and memory that can't be reclaimed; and the processes in it,
// with what each has resident and whether it may have transparent huge
// pages. Then whether the kernel hands out huge pages, the files under
// root the page cache holds most of, whichever cgroup they are charged to,
// where the server has fincore, and how many operations of each kind the
// agent ran in the last five minutes, by how they ended: an idle server's
// agent runs next to none.
func memoryDetailsScript(cgroups, root string) string {
	return `S=
sudo -n true 2>/dev/null && S="sudo -n"
for d in ` + cgroups + `/` + system.PlatformSlice + `/*.service; do
	[ -d "$d" ] || continue
	echo "${d##*/}: memory.current $(cat "$d/memory.current")"
	sed 's/^/    /' "$d/memory.stat"
	awk '$1 ~ /^(anon_thp|unevictable|file_mapped|slab|percpu|pagetables|zswap)$/ { printf "%s%s %.1f MiB", (n++ ? ", " : "  "), $1, $2 / 1048576 } END { if (n) print "" }' "$d/memory.stat"
	for p in $(cat "$d/cgroup.procs" 2>/dev/null); do
		echo "  process $p: $(tr '\0' ' ' < "/proc/$p/cmdline" 2>/dev/null | cut -c1-80); $(grep -E '^(RssAnon|RssFile|RssShmem|THP_enabled):' "/proc/$p/status" 2>/dev/null | tr -s ' \t' ' ' | paste -s -d ',' -)"
	done
done
echo "transparent huge pages: $(cat /sys/kernel/mm/transparent_hugepage/enabled 2>/dev/null)"
echo "page cache, the files it holds most of:"
if command -v fincore >/dev/null; then
	$S find ` + root + ` -xdev -type f -size +1M 2>/dev/null | $S xargs -r fincore -b -n -o RES,FILE 2>/dev/null | sort -rn | head -n 20 | awk '{ r = $1; $1 = ""; printf "  %.1f MiB%s\n", r / 1048576, $0 }'
else
	echo "  fincore, which util-linux-extra has, isn't installed"
fi
echo "the agent's operations in the last five minutes:"
$S journalctl -u racksail-agent.service --since=-5min -o cat 2>/dev/null | awk '/"msg":"agent operation"/ {
	op = "?"; code = "done"; why = ""
	if (match($0, /"op":"[A-Za-z]+"/)) op = substr($0, RSTART + 6, RLENGTH - 7)
	if (match($0, /"code":"[a-z_.]+"/)) code = substr($0, RSTART + 8, RLENGTH - 9)
	if (match($0, /"error":"[^"]*/)) why = substr($0, RSTART + 9, RLENGTH - 9)
	k = op " " code
	n[k]++
	if (why != "" && !(k in w)) w[k] = substr(why, 1, 200)
} END { for (k in n) printf "  %d %s%s\n", n[k], k, ((k in w) ? ": " w[k] : "") }' | sort -rn | head -n 15
true`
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
// on a fresh install, which decision R5 says idles under 100 MB. The
// server's cgroups are under cgroups, and its files, which the report looks
// for in the page cache, under root.
func checkIdleMemory(ctx context.Context, s SSH, cgroups, root string, settle time.Duration, samples int, every time.Duration, budget int, logs string) error {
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
	log.Printf("Racksail's services idle at %s; the budget is %d MiB", idle, budget)
	// What each service's memory is made of goes to the run's log too,
	// where a failed run shows it without its files.
	for _, line := range strings.Split(strings.TrimSuffix(idle.Breakdown(), "\n"), "\n") {
		log.Print(line)
	}
	// And the processes behind it, and what the page cache holds of the
	// binary, which a service is charged with when it reads it first; the
	// whole of each memory.stat goes to memory.txt alone.
	if out, err := s.Run(ctx, memoryDetailsScript(cgroups, root)); err != nil {
		log.Printf("reading what makes up the services' memory: %v", err)
	} else {
		report.WriteString("\nafter the samples:\n" + string(out))
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if !strings.HasPrefix(line, "    ") {
				log.Print(line)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(logs, "memory.txt"), []byte(report.String()), 0o644); err != nil {
		return err
	}
	if idle.Total() >= int64(budget)<<20 {
		return fmt.Errorf("idle, Racksail's services hold %s, over the %d MiB budget (decision R5 in docs/architecture/decisions.md)", idle, budget)
	}
	return nil
}

// busyScript prints each service in Racksail's platform slice that runs
// more than its own process, with what its processes run, and nothing once
// every service runs only itself.
func busyScript(cgroups string) string {
	return `for d in ` + cgroups + `/` + system.PlatformSlice + `/*.service; do
	[ -f "$d/cgroup.procs" ] || continue
	[ "$(grep -c . "$d/cgroup.procs")" -gt 1 ] || continue
	printf '%s:' "${d##*/}"
	for p in $(cat "$d/cgroup.procs"); do
		printf ' [%s]' "$(tr '\0' ' ' 2>/dev/null < "/proc/$p/cmdline" | cut -c1-60)"
	done
	echo
done`
}

// WaitForQuiet looks every so often until it has found every service in
// Racksail's platform slice running only its own process quiet times in a
// row, or the context ends. What a service runs counts against its memory,
// and on a server's first boot the agent installs what the server needs
// through apt, which goes on for a minute after the firewall is up, and for
// minutes on an emulated machine.
func WaitForQuiet(ctx context.Context, s SSH, cgroups string, every time.Duration, quiet int) error {
	last := "nothing yet"
	stopped := func(err error) error {
		return fmt.Errorf("a service in Racksail's slice kept running more than its own process (last: %s): %w", last, err)
	}
	for seen := 0; ; {
		out, err := s.Run(ctx, busyScript(cgroups))
		if ctx.Err() != nil {
			// A look the deadline cut short says less than the one before it.
			return stopped(context.Cause(ctx))
		}
		busy := strings.TrimSpace(string(out))
		switch {
		case err != nil:
			seen = 0
			last = fmt.Sprintf("%v: %s", err, busy)
		case busy != "":
			seen = 0
			last = busy
		default:
			seen++
		}
		if seen == quiet {
			return nil
		}
		if err := sleep(ctx, every); err != nil {
			return stopped(err)
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-time.After(d):
		return nil
	}
}
