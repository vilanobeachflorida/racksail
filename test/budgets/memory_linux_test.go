package main

import (
	"context"
	"os"
	"runtime"
	"testing"
	"time"
)

// The working set of the test's own process holds the memory it has
// written, whether or not its referenced bits could be cleared.
func TestSampleMemoryMeasuresAProcess(t *testing.T) {
	written := make([]byte, 64<<20)
	for i := 0; i < len(written); i += os.Getpagesize() {
		written[i] = 1
	}
	s, err := sampleMemory(context.Background(), os.Getpid(), 50*time.Millisecond)
	runtime.KeepAlive(written)
	if err != nil {
		t.Fatal(err)
	}
	if s.Bytes < int64(len(written)) || s.Bytes > 4<<30 {
		t.Errorf("sampled %d bytes of a process that wrote %d", s.Bytes, len(written))
	}
	if !s.Enforced || s.Method == "" || s.Why != "" {
		t.Errorf("the sample says %+v", s)
	}
}

// A process that isn't there has nothing to sample.
func TestSampleMemoryOfAProcessThatIsntThere(t *testing.T) {
	if _, err := sampleMemory(context.Background(), 1<<30, time.Millisecond); err == nil {
		t.Error("sampled a process that isn't there")
	}
}
