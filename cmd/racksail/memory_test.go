package main

import (
	"context"
	"runtime/debug"
	"runtime/metrics"
	"sync/atomic"
	"testing"
	"time"
)

// fakeHeap stands in for the runtime's counters.
type fakeHeap struct {
	stats    memoryStats
	releases int
}

func (h *fakeHeap) read() memoryStats { return h.stats }

// release collects the garbage and gives back the spare heap, as
// debug.FreeOSMemory does.
func (h *fakeHeap) release() {
	h.releases++
	h.stats.spare = 0
}

func TestIdleMemoryGivesBackWhileQuiet(t *testing.T) {
	// Start-up allocated a lot and left much of the heap spare.
	h := &fakeHeap{stats: memoryStats{allocated: 400 << 20, spare: 60 << 20}}
	m := newIdleMemory(h.read, h.release)

	h.stats.allocated += 1 << 20
	if !m.check() || h.releases != 1 {
		t.Fatalf("a quiet service with spare heap kept it (releases %d)", h.releases)
	}

	// Quiet again, but nothing worth giving back since.
	h.stats.allocated += 1 << 20
	if m.check() || h.releases != 1 {
		t.Fatalf("a collection ran with nothing to give back (releases %d)", h.releases)
	}

	// A busy spell: the memory would only be taken back.
	h.stats.allocated += 200 << 20
	h.stats.spare = 50 << 20
	if m.check() || h.releases != 1 {
		t.Fatalf("a busy service gave memory back (releases %d)", h.releases)
	}

	// Once it is quiet again, what the busy spell left goes back.
	h.stats.allocated += 2 << 20
	if !m.check() || h.releases != 2 {
		t.Fatalf("what a busy spell left wasn't given back once quiet (releases %d)", h.releases)
	}
}

func TestIdleMemoryCountsGarbageSinceTheLastRelease(t *testing.T) {
	h := &fakeHeap{stats: memoryStats{allocated: 100 << 20}}
	m := newIdleMemory(h.read, h.release)
	// A little at each check, adding up to garbage worth collecting.
	for range 3 {
		h.stats.allocated += 1 << 20
		if m.check() {
			t.Fatalf("collected after %d MiB of garbage", (h.stats.allocated-100<<20)>>20)
		}
	}
	h.stats.allocated += 1 << 20
	if !m.check() {
		t.Fatal("4 MiB of garbage since the last release wasn't collected")
	}
}

func TestReleaseIdleMemoryStopsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var startedUp atomic.Int32
	done := make(chan struct{})
	go func() {
		releaseIdleMemory(ctx, func() { startedUp.Add(1) })
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("releaseIdleMemory didn't stop with its context")
	}
	if startedUp.Load() == 0 {
		t.Error("a service stopped before its first check kept the start-up target")
	}
	if s := readMemoryStats(); s.allocated == 0 {
		t.Error("the runtime reported nothing allocated")
	}
}

// gcPercent reads the garbage collector's target without changing it.
func gcPercent() uint64 {
	s := []metrics.Sample{{Name: "/gc/gogc:percent"}}
	metrics.Read(s)
	return s[0].Value.Uint64()
}

func TestStartingUpCollectsMoreOftenUntilTheServiceIsUp(t *testing.T) {
	t.Setenv("GOGC", "")
	defer debug.SetGCPercent(debug.SetGCPercent(100))
	started := startingUp()
	if p := gcPercent(); p != startupGCPercent {
		t.Fatalf("while starting, the target is %d%%, want %d%%", p, startupGCPercent)
	}
	// A service stopped before its first check puts the usual target back
	// as it goes.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	started(ctx)
	for deadline := time.Now().Add(5 * time.Second); gcPercent() != 100; {
		if time.Now().After(deadline) {
			t.Fatalf("the target stayed at %d%% once the service was up", gcPercent())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestStartingUpLeavesAGOGCFromTheEnvironment(t *testing.T) {
	t.Setenv("GOGC", "200")
	defer debug.SetGCPercent(debug.SetGCPercent(200))
	startingUp()
	if p := gcPercent(); p != 200 {
		t.Fatalf("GOGC=200 in the environment, but the target is %d%%", p)
	}
}
