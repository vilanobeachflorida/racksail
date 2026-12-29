package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// askedLater has a simulated server note what systemctl is told to do later.
func askedLater(m *sim.Machine) *[]string {
	var asked []string
	m.SetProgram(progSystemdRun, func(_ context.Context, _ *sim.Machine, cmd system.Command) (system.Output, error) {
		u, err := sim.ParseSystemdRun(cmd.Args)
		if err != nil {
			return system.Output{}, err
		}
		asked = append(asked, u.Unit+" "+strings.Join(u.Timer, " ")+" "+strings.Join(u.Command, " "))
		return system.Output{}, nil
	})
	return &asked
}

func TestRestartAndShutDown(t *testing.T) {
	m := sim.New(sim.Options{})
	asked := askedLater(m)
	c := NewLocal(m.Backend(), nil)
	for _, tt := range []struct {
		op   *Op[Empty, Result]
		says string
		want string
	}{
		{RestartServer, "restart", "racksail-stop.service --on-active=3s /usr/bin/systemctl reboot"},
		{ShutDownServer, "shut_down", "racksail-stop.service --on-active=3s /usr/bin/systemctl poweroff"},
	} {
		t.Run(tt.op.Name(), func(t *testing.T) {
			*asked = nil
			res, err := tt.op.Call(t.Context(), c, Empty{}, CallOptions{Check: true})
			if err != nil || !res.Changed || len(res.Effects) != 1 || res.Effects[0].Action != tt.says || len(*asked) != 0 {
				t.Errorf("preview = %+v, %v; asked for %q", res, err, *asked)
			}
			// dpkg would be left half done.
			m.SetPackagesChanging(true)
			for _, check := range []bool{true, false} {
				if _, err := tt.op.Call(t.Context(), c, Empty{}, CallOptions{Check: check}); !errors.Is(err, ErrPackagesChanging) || len(*asked) != 0 {
					t.Errorf("while packages change (check %v): %v; asked for %q", check, err, *asked)
				}
			}
			m.SetPackagesChanging(false)
			if res := must(t, tt.op, c, Empty{}); !res.Changed || !slices.Equal(*asked, []string{tt.want}) {
				t.Errorf("result = %+v; asked for %q", res, *asked)
			}
		})
	}
}

// What is asked for first is what happens: a server about to restart isn't
// shut down as well.
func TestTheServerGoesDownOnce(t *testing.T) {
	now := time.Now()
	m := sim.New(sim.Options{Clock: func() time.Time { return now }})
	c := NewLocal(m.Backend(), nil)
	must(t, RestartServer, c, Empty{})
	for _, op := range []*Op[Empty, Result]{RestartServer, ShutDownServer} {
		for _, check := range []bool{true, false} {
			if _, err := op.Call(t.Context(), c, Empty{}, CallOptions{Check: check}); !ErrGoingDown.Is(err) {
				t.Errorf("%s of a server that restarts (check %v): %v", op.Name(), check, err)
			}
		}
	}
	// A server that is there afterwards didn't go down.
	now = now.Add(time.Minute)
	must(t, ShutDownServer, c, Empty{})
}

// Something can keep the server on, as a release that has yet to prove
// itself does.
func TestKeepOn(t *testing.T) {
	was := keepsOn.checks
	t.Cleanup(func() { keepsOn.checks = was })
	busy := i18n.ErrConflict.New("reason", "a guard waits")
	var why error = busy
	KeepOn(func(context.Context, *system.Backend) error { return why })
	m, c := newLocal(t)
	asked := askedLater(m)
	for _, op := range []*Op[Empty, Result]{RestartServer, ShutDownServer} {
		for _, check := range []bool{true, false} {
			if _, err := op.Call(t.Context(), c, Empty{}, CallOptions{Check: check}); !i18n.ErrConflict.Is(err) || len(*asked) != 0 {
				t.Errorf("%s (check %v): %v; asked for %q", op.Name(), check, err, *asked)
			}
		}
	}
	why = nil
	must(t, RestartServer, c, Empty{})
	if len(*asked) != 1 {
		t.Errorf("asked for %q", *asked)
	}
}

// A restart that was scheduled waits for what it would break into, and is
// given up when that takes too long.
func TestRebootWhenIdle(t *testing.T) {
	m, _ := newLocal(t)
	var asked []string
	m.SetProgram(progSystemctl, func(_ context.Context, _ *sim.Machine, cmd system.Command) (system.Output, error) {
		asked = append(asked, strings.Join(cmd.Args, " "))
		return system.Output{}, nil
	})
	sys := m.Backend()
	m.SetPackagesChanging(true)
	err := RebootWhenIdle(t.Context(), sys, time.Millisecond, 20*time.Millisecond)
	if !errors.Is(err, ErrPackagesChanging) || len(asked) != 0 {
		t.Errorf("while packages change: %v; asked for %q", err, asked)
	}
	done := make(chan error, 1)
	go func() { done <- RebootWhenIdle(t.Context(), sys, time.Millisecond, time.Minute) }()
	select {
	case err := <-done:
		t.Fatalf("it didn't wait: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	m.SetPackagesChanging(false)
	if err := <-done; err != nil || !slices.Equal(asked, []string{"reboot"}) {
		t.Errorf("once they are done: %v; asked for %q", err, asked)
	}
}

// A server that runs from a USB stick can't start without it, but turns off
// without it.
func TestRestartOnAStick(t *testing.T) {
	m, c := newStick(t)
	asked := askedLater(m)
	m.PullStick(true)
	if _, err := RestartServer.Call(t.Context(), c, Empty{}, CallOptions{Check: true}); !errors.Is(err, ErrConflict) {
		t.Errorf("restarted without the stick: %v", err)
	}
	must(t, ShutDownServer, c, Empty{})
	m.PullStick(false)
	must(t, RestartServer, c, Empty{})
	if len(*asked) != 2 || !strings.HasSuffix((*asked)[0], "poweroff") || !strings.HasSuffix((*asked)[1], "reboot") {
		t.Errorf("asked for %q", *asked)
	}
}
