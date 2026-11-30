package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// MemoryResult is the idle memory of a scenario.
type MemoryResult struct {
	Samples []int64 `json:"samples"`
	Median  int64   `json:"median"`
	// Method says what was measured. Only Linux's working set is held to
	// the budget, as the servers Racksail runs on are Linux; elsewhere the
	// measurement is reported with why it isn't (Why).
	Method   string `json:"method"`
	Enforced bool   `json:"enforced"`
	Why      string `json:"why,omitempty"`
}

func (m MemoryResult) samples() string {
	parts := make([]string, len(m.Samples))
	for i, s := range m.Samples {
		parts[i] = fmt.Sprintf("%.1f", float64(s)/(1<<20))
	}
	return fmt.Sprintf("%d samples (%s MiB)", len(m.Samples), strings.Join(parts, ", "))
}

// sample is one measurement of a process's memory over a window.
type sample struct {
	Bytes    int64
	Method   string
	Enforced bool
	Why      string
}

// measureMemory lets the panel settle, then takes n samples of window each
// and keeps the median, so one busy moment doesn't decide the measurement.
func measureMemory(ctx context.Context, pid int, settle time.Duration, n int, window time.Duration) (MemoryResult, error) {
	log.Printf("  letting the panel settle for %s before measuring its memory", settle)
	if err := sleep(ctx, settle); err != nil {
		return MemoryResult{}, err
	}
	var result MemoryResult
	for range n {
		s, err := sampleMemory(ctx, pid, window)
		if err != nil {
			return result, err
		}
		result.Samples = append(result.Samples, s.Bytes)
		result.Method, result.Enforced, result.Why = s.Method, s.Enforced, s.Why
	}
	result.Median = median(result.Samples)
	log.Printf("  memory: %s, median of %s", mib(result.Median), result.samples())
	return result, nil
}

// median is the middle sample, the higher of the two middle ones for an
// even number.
func median(samples []int64) int64 {
	if len(samples) == 0 {
		return 0
	}
	sorted := slices.Clone(samples)
	slices.Sort(sorted)
	return sorted[len(sorted)/2]
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// workingSet adds up a process's memory from /proc/<pid>/smaps: its
// anonymous memory, which it holds whether it touches it or not, and the
// pages of files it touched since its referenced bits were last cleared,
// its executable's among them. That is the closest a single process comes
// to what the QEMU harness reads from a service's cgroup, its memory
// without the file cache the kernel would drop first. Each mapping counts
// the larger of its anonymous and its referenced memory, since the pages a
// private mapping copied on write are both. With referenced false, the
// referenced bits couldn't be cleared, and every resident page counts.
func workingSet(smaps io.Reader, referenced bool) (int64, error) {
	var total, anonymous, touched, resident int64
	mappings := 0
	flush := func() {
		if referenced {
			total += max(anonymous, touched)
		} else {
			total += resident
		}
		anonymous, touched, resident = 0, 0, 0
	}
	s := bufio.NewScanner(smaps)
	s.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for s.Scan() {
		line := s.Text()
		name, value, ok := strings.Cut(line, ":")
		if !ok || strings.Contains(name, " ") {
			// A mapping's header: address range, permissions, offset,
			// device, inode and path.
			if mappings > 0 {
				flush()
			}
			mappings++
			continue
		}
		var into *int64
		switch name {
		case "Anonymous":
			into = &anonymous
		case "Referenced":
			into = &touched
		case "Rss":
			into = &resident
		default:
			continue
		}
		f := strings.Fields(value)
		if len(f) != 2 || f[1] != "kB" {
			return 0, fmt.Errorf("reading smaps: unexpected line %q", line)
		}
		kb, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("reading smaps: %w", err)
		}
		*into = kb << 10
	}
	if err := s.Err(); err != nil {
		return 0, err
	}
	if mappings == 0 {
		return 0, fmt.Errorf("reading smaps: no mappings")
	}
	flush()
	return total, nil
}

var footprintLine = regexp.MustCompile(`(?m)^Physical footprint:\s+([0-9.]+)([KMGT]?)B?\s*$`)

// footprint reads the physical footprint from what vmmap --summary prints,
// the memory macOS charges a process with, compressed memory included.
func footprint(out string) (int64, error) {
	m := footprintLine.FindStringSubmatch(out)
	if m == nil {
		return 0, fmt.Errorf("vmmap printed no physical footprint")
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, err
	}
	shift := map[string]int{"": 0, "K": 10, "M": 20, "G": 30, "T": 40}[m[2]]
	return int64(v * float64(int64(1)<<shift)), nil
}
