package cluster

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// The panel runs Litestream once with the standby panel's configuration:
// asked again with the same configuration it leaves it running, with
// another it starts it again, and when it stops on its own the standby
// panel says so until it runs again.
func TestLitestreamProcess(t *testing.T) {
	m := testModule()
	starts := make(chan []string, 10)
	exits := make(chan error)
	m.runLitestream = func(ctx context.Context, name string, args []string, started func()) error {
		starts <- append([]string{name}, args...)
		started()
		select {
		case <-ctx.Done():
			return nil
		case err := <-exits:
			return err
		}
	}
	t.Cleanup(m.stopLitestream)
	const config = "/var/lib/racksail/litestream.yml"
	next := func() []string {
		t.Helper()
		select {
		case args := <-starts:
			return args
		case <-time.After(5 * time.Second):
			t.Fatal("Litestream didn't start")
			return nil
		}
	}

	m.startLitestream(config, "one")
	if got, want := next(), []string{LitestreamBinary(), "replicate", "-config", config}; !slices.Equal(got, want) {
		t.Errorf("ran %q, want %q", got, want)
	}
	m.startLitestream(config, "one")
	select {
	case <-starts:
		t.Error("Litestream started again for the same configuration")
	case <-time.After(50 * time.Millisecond):
	}
	m.startLitestream(config, "two")
	next()
	if why := m.litestreamFailed(); why != "" {
		t.Errorf("while it runs: %q", why)
	}

	exits <- errors.New("exit status 1")
	deadline := time.Now().Add(5 * time.Second)
	for m.litestreamFailed() != "exit status 1" {
		if time.Now().After(deadline) {
			t.Fatalf("after it stopped: %q", m.litestreamFailed())
		}
		time.Sleep(10 * time.Millisecond)
	}
	m.stopLitestream()
	if why := m.litestreamFailed(); why != "" {
		t.Errorf("once stopped on purpose: %q", why)
	}
}
