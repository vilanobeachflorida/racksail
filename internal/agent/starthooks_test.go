package agent

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// What modules register runs each time the agent starts, in the order
// registered and against the agent's own backend, before Start returns,
// which is when the agent tells systemd it is ready. A hook that fails is
// logged and keeps neither the others nor the agent from starting.
func TestStartHooksRunBeforeTheAgentIsReady(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b := sim.New(sim.Options{Hostname: "test"}).Backend()
	var mu sync.Mutex
	var ran []string
	// The hooks stay registered for the other tests, whose runtimes have
	// backends of their own.
	OnStart("test.first", func(ctx context.Context, env *Env) error {
		if env.System != b {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		ran = append(ran, "first")
		return errors.New("the disk is gone")
	})
	OnStart("test.second", func(ctx context.Context, env *Env) error {
		if env.System != b {
			return nil
		}
		if env.Runtime == nil || env.Caller != CallerLocal || !env.InProcess || env.Check {
			t.Errorf("env = %+v", env)
		}
		mu.Lock()
		defer mu.Unlock()
		ran = append(ran, "second")
		return nil
	})
	var logs bytes.Buffer
	rt := NewRuntime(b, RuntimeOptions{Log: slog.New(slog.NewTextHandler(&logs, nil))})
	if err := rt.Start(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := slices.Clone(ran)
	mu.Unlock()
	if !slices.Equal(got, []string{"first", "second"}) {
		t.Errorf("hooks run = %v", got)
	}
	if out := logs.String(); !strings.Contains(out, "hook=test.first") || !strings.Contains(out, "the disk is gone") {
		t.Errorf("the failing hook wasn't logged:\n%s", out)
	}
	// Starting again does nothing; the agent starting again, as after a
	// boot, runs them again.
	if err := rt.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := NewRuntime(b, RuntimeOptions{Log: slog.New(slog.DiscardHandler)}).Start(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(ran, []string{"first", "second", "first", "second"}) {
		t.Errorf("hooks run = %v", ran)
	}
}
