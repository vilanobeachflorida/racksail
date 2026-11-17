package containers

import (
	"context"
	"testing"
	"time"
)

// The background work may be stopped before its goroutine first runs, as
// when the module is turned off right after it is turned on. Stopping
// waits for that goroutine, which closes the channel it was started with,
// never one a later start made, nor none.
func TestStopRightAfterStart(t *testing.T) {
	m := New()
	ctx := context.Background()
	for range 2000 {
		if err := m.Start(ctx, nil); err != nil {
			t.Fatal(err)
		}
		stopped, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := m.Stop(stopped)
		cancel()
		if err != nil {
			t.Fatalf("stopping: %v", err)
		}
	}
}
