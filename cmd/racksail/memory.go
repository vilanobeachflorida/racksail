package main

import (
	"context"
	"os"
	"runtime/debug"
	"runtime/metrics"
	"sync"
	"time"
)

// Go's runtime keeps the memory its heap grew to, and gives back to the
// system only what goes beyond about twice the memory in use, so a service
// holds what start-up or a busy spell needed long after. Racksail's services
// spend most of their time idle and have idle memory targets (decision R5
// in docs/architecture/decisions.md), so once start-up is over, and
// whenever a service has been quiet since, it gives back what it no longer
// uses.
const (
	// releaseEvery is how often a service checks whether it has been quiet.
	releaseEvery = 10 * time.Second
	// quietAllocation is how much a service may allocate between two checks
	// and still count as quiet; a busy one would only take the memory back.
	quietAllocation = 8 << 20
	// releaseAtLeast is how much a service must have to give back, garbage
	// made since it last gave memory back or heap kept spare, for a
	// collection to be worth it.
	releaseAtLeast = 4 << 20
	// startupGCPercent is the garbage collector's target while a service
	// starts, a quarter of the usual one.
	startupGCPercent = 25
)

// startingUp has the garbage collector run more often while a service
// starts. Most of what start-up allocates is garbage soon after, and what
// it keeps, such as the API's schemas, then fills the memory that garbage
// left instead of spreading over more of it, which the service would hold
// for as long as it runs. It returns what to call once the service is up:
// it starts giving idle memory back until ctx ends, and puts the usual
// target back after the first check, or when ctx ends before it. A GOGC set
// in the environment is left alone.
func startingUp() (started func(ctx context.Context)) {
	restore := func() {}
	if os.Getenv("GOGC") == "" {
		previous := debug.SetGCPercent(startupGCPercent)
		restore = sync.OnceFunc(func() { debug.SetGCPercent(previous) })
	}
	return func(ctx context.Context) {
		go releaseIdleMemory(ctx, restore)
	}
}

// memoryStats are the runtime's counters that decide when to give memory
// back.
type memoryStats struct {
	// allocated is how much the heap has allocated since the process
	// started.
	allocated uint64
	// spare is heap memory that is free but not given back.
	spare uint64
}

var memoryMetrics = []string{"/gc/heap/allocs:bytes", "/memory/classes/heap/free:bytes"}

func readMemoryStats() memoryStats {
	samples := make([]metrics.Sample, len(memoryMetrics))
	for i, name := range memoryMetrics {
		samples[i].Name = name
	}
	metrics.Read(samples)
	var s memoryStats
	if samples[0].Value.Kind() == metrics.KindUint64 {
		s.allocated = samples[0].Value.Uint64()
	}
	if samples[1].Value.Kind() == metrics.KindUint64 {
		s.spare = samples[1].Value.Uint64()
	}
	return s
}

// idleMemory decides, at each check, whether a service has been quiet and
// has enough to give back.
type idleMemory struct {
	read    func() memoryStats
	release func()
	// checked is what had been allocated at the last check, and released
	// what had been when memory was last given back.
	checked, released uint64
}

func newIdleMemory(read func() memoryStats, release func()) *idleMemory {
	s := read()
	return &idleMemory{read: read, release: release, checked: s.allocated, released: s.allocated}
}

// check gives memory back when the service allocated little since the last
// check and has enough to give, and says whether it did.
func (m *idleMemory) check() bool {
	s := m.read()
	quiet := s.allocated-m.checked < quietAllocation
	m.checked = s.allocated
	if !quiet || s.allocated-m.released+s.spare < releaseAtLeast {
		return false
	}
	m.release()
	m.checked = m.read().allocated
	m.released = m.checked
	return true
}

// releaseIdleMemory gives memory back to the system whenever the service
// has been quiet, until ctx ends. Services start it once start-up is over,
// so the first quiet check also gives back what start-up needed. It calls
// startedUp, which may be called more than once, after each check and when
// it returns.
func releaseIdleMemory(ctx context.Context, startedUp func()) {
	defer startedUp()
	m := newIdleMemory(readMemoryStats, debug.FreeOSMemory)
	t := time.NewTicker(releaseEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.check()
			startedUp()
		}
	}
}
