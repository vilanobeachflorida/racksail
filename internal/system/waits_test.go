package system

import (
	"context"
	"errors"
	"slices"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// oneUnit are the units of a machine with one, which is there until it is
// stopped.
type oneUnit struct {
	Units
	name  string
	there bool
	// after is how long it takes until the unit is there.
	after   time.Duration
	since   time.Time
	looked  int
	stopped []string
	gone    chan struct{}
}

func (u *oneUnit) Status(ctx context.Context, name string) (UnitState, error) {
	u.looked++
	if name == u.name && u.there && time.Since(u.since) >= u.after {
		return UnitState{Name: name, LoadState: "loaded", ActiveState: "active"}, ctx.Err()
	}
	return UnitState{Name: name, LoadState: "not-found", ActiveState: "inactive"}, ctx.Err()
}

func (u *oneUnit) Stop(ctx context.Context, name string) error {
	u.stopped = append(u.stopped, name)
	if name != u.name || !u.there {
		return ErrNotFound
	}
	u.there = false
	close(u.gone)
	return ctx.Err()
}

// A unit that a command waits for goes when the command does, whatever ended
// it, and is left alone when it ended by itself.
func TestRunWaiting(t *testing.T) {
	waiting := Command{Path: systemdRunPath, Args: []string{"--wait", "--pipe", "--collect", "--unit=racksail-long", "--", "/usr/bin/sleep", "infinity"}}
	killed := &ExitError{Program: systemdRunPath, ExitCode: -1, Signal: syscall.SIGKILL}
	// As the real one, which reads what the unit prints until it is gone.
	untilGone := func(u *oneUnit) func(context.Context, Command) (Output, error) {
		return func(ctx context.Context, c Command) (Output, error) {
			if c.OutputWait == 0 {
				t.Error("the command waits for its output without an end")
			}
			<-ctx.Done()
			<-u.gone
			return Output{Stdout: []byte("some")}, killed
		}
	}
	synced := func(name string, u *oneUnit, test func(t *testing.T, u *oneUnit)) {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				u.name, u.there, u.since, u.gone = "racksail-long.service", true, time.Now(), make(chan struct{})
				test(t, u)
			})
		})
	}
	synced("given up", &oneUnit{}, func(t *testing.T, u *oneUnit) {
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(time.Minute, cancel)
		out, err := RunWaiting(ctx, u, waiting, untilGone(u))
		if !errors.Is(err, killed) || string(out.Stdout) != "some" || !slices.Equal(u.stopped, []string{u.name}) {
			t.Errorf("%q, %v; stopped %q", out.Stdout, err, u.stopped)
		}
	})
	synced("out of time", &oneUnit{}, func(t *testing.T, u *oneUnit) {
		c := waiting
		c.Timeout = time.Hour
		start := time.Now()
		if _, err := RunWaiting(context.Background(), u, c, untilGone(u)); !errors.Is(err, killed) || !slices.Equal(u.stopped, []string{u.name}) || time.Since(start) != time.Hour {
			t.Errorf("%v after %v; stopped %q", err, time.Since(start), u.stopped)
		}
	})
	// systemd may get to starting the unit only after its systemd-run is gone.
	synced("given up as it starts", &oneUnit{after: 7 * time.Second}, func(t *testing.T, u *oneUnit) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := RunWaiting(ctx, u, waiting, untilGone(u)); !errors.Is(err, killed) || !slices.Equal(u.stopped, []string{u.name}) {
			t.Errorf("%v; stopped %q", err, u.stopped)
		}
	})
	synced("systemd-run ended", &oneUnit{}, func(t *testing.T, u *oneUnit) {
		_, err := RunWaiting(context.Background(), u, waiting, func(context.Context, Command) (Output, error) { return Output{}, killed })
		if !errors.Is(err, killed) || !slices.Equal(u.stopped, []string{u.name}) {
			t.Errorf("%v; stopped %q", err, u.stopped)
		}
	})
	synced("the output stayed open", &oneUnit{}, func(t *testing.T, u *oneUnit) {
		held := errors.New("WaitDelay expired before I/O complete")
		_, err := RunWaiting(context.Background(), u, waiting, func(context.Context, Command) (Output, error) { return Output{}, held })
		if !errors.Is(err, held) || !slices.Equal(u.stopped, []string{u.name}) {
			t.Errorf("%v; stopped %q", err, u.stopped)
		}
	})
	// A second unit of the name isn't started, and the first isn't its own.
	synced("systemd-run failed", &oneUnit{}, func(t *testing.T, u *oneUnit) {
		failed := &ExitError{Program: systemdRunPath, ExitCode: 1}
		_, err := RunWaiting(context.Background(), u, waiting, func(context.Context, Command) (Output, error) { return Output{}, failed })
		if !errors.Is(err, failed) || u.looked > 0 || len(u.stopped) > 0 {
			t.Errorf("%v; looked %d times, stopped %q", err, u.looked, u.stopped)
		}
	})
	synced("done", &oneUnit{}, func(t *testing.T, u *oneUnit) {
		if _, err := RunWaiting(context.Background(), u, waiting, func(context.Context, Command) (Output, error) { return Output{}, nil }); err != nil || u.looked > 0 || len(u.stopped) > 0 {
			t.Errorf("%v; looked %d times, stopped %q", err, u.looked, u.stopped)
		}
	})
	// A unit that a command only starts outlives it, as other programs do.
	for _, c := range []Command{
		{Path: systemdRunPath, Args: []string{"--unit=racksail-long", "--", "/usr/bin/sleep", "--wait"}},
		{Path: "/usr/bin/sleep", Args: []string{"--wait", "--unit=racksail-long"}},
	} {
		synced("not waited for: "+c.Path, &oneUnit{}, func(t *testing.T, u *oneUnit) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := RunWaiting(ctx, u, c, func(_ context.Context, got Command) (Output, error) {
				if got.OutputWait != 0 {
					t.Errorf("%s waits for its output for %v", got.Path, got.OutputWait)
				}
				return Output{}, killed
			})
			if !errors.Is(err, killed) || u.looked > 0 || len(u.stopped) > 0 {
				t.Errorf("%v; looked %d times, stopped %q", err, u.looked, u.stopped)
			}
		})
	}
	// Nothing could stop a unit without a name.
	if err := (Command{Path: systemdRunPath, Args: []string{"--wait", "--", "/usr/bin/sleep", "infinity"}}).Validate(); !errors.Is(err, ErrInvalid) {
		t.Errorf("waiting for a unit without a name: %v", err)
	}
	if err := waiting.Validate(); err != nil {
		t.Error(err)
	}
}
