package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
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

// Whatever is about to change packages when the server is told to stop, such
// as a module that is being set up, waits until it is down.
func TestNoPackageChangesOnTheWayDown(t *testing.T) {
	for _, tt := range []struct {
		name string
		op   *Op[Empty, Result]
		// down says that the server does go down.
		down bool
	}{
		{"it restarts", RestartServer, true},
		{"it shuts down", ShutDownServer, true},
		{"it stays on", RestartServer, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := sim.New(sim.Options{})
				c, packages := NewLocal(m.Backend(), nil), m.Backend().Packages
				must(t, tt.op, c, Empty{})
				ended := make(chan error, 3)
				for _, change := range []func(context.Context) error{
					func(ctx context.Context) error {
						return packages.Install(ctx, system.PackageRequest{Name: "mariadb-server"})
					},
					func(ctx context.Context) error { return packages.Remove(ctx, true, "openssh-server") },
					func(ctx context.Context) error { return packages.Upgrade(ctx, true) },
				} {
					go func() { ended <- change(t.Context()) }()
				}
				if time.Sleep(time.Minute); len(ended) != 0 {
					t.Fatalf("packages changed with the server going down: %v", <-ended)
				}
				if tt.down {
					m.Reboot()
				} else {
					// apt waits five minutes for its lock.
					time.Sleep(2 * time.Minute)
				}
				if synctest.Wait(); len(ended) != 3 {
					t.Fatalf("%d of the 3 changes ended", len(ended))
				}
				for range 3 {
					if err := <-ended; (err == nil) == tt.down {
						t.Errorf("afterwards: %v", err)
					}
				}
				if on, err := packages.Installed(t.Context(), "mariadb-server"); err != nil || (len(on) == 0) != tt.down {
					t.Errorf("installed: %v, %v", on, err)
				}
			})
		})
	}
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

// A restart that was scheduled waits for what it would break into, and for
// the stick the server starts from, and is given up when that takes too long.
func TestRebootWhenIdle(t *testing.T) {
	for _, tt := range []struct {
		name  string
		stick bool
		busy  func(m *sim.Machine, busy bool)
		says  *i18n.Def
	}{
		{"packages change", false, (*sim.Machine).SetPackagesChanging, ErrPackagesChanging},
		{"the stick is away", true, (*sim.Machine).PullStick, ErrConflict},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := sim.New(sim.Options{Stick: tt.stick})
				var asked []string
				m.SetProgram(progSystemctl, func(_ context.Context, _ *sim.Machine, cmd system.Command) (system.Output, error) {
					asked = append(asked, strings.Join(cmd.Args, " "))
					return system.Output{}, nil
				})
				sys, start := m.Backend(), time.Now()
				tt.busy(m, true)
				if err := RebootWhenIdle(t.Context(), sys, time.Minute, time.Hour); !tt.says.Is(err) || len(asked) != 0 || time.Since(start) < 58*time.Minute {
					t.Errorf("after %v: %v; asked for %q", time.Since(start), err, asked)
				}

				// The server ends the program that restarts it.
				ctx, down := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() { done <- RebootWhenIdle(ctx, sys, time.Minute, time.Hour) }()
				if time.Sleep(30 * time.Minute); len(asked) != 0 {
					t.Fatalf("it didn't wait: asked for %q", asked)
				}
				tt.busy(m, false)
				time.Sleep(time.Minute)
				synctest.Wait()
				if len(done) != 0 || !slices.Equal(asked, []string{"reboot"}) {
					t.Errorf("once it may: asked for %q, and ended %d", asked, len(done))
				}
				short, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				if err := sys.Packages.Install(short, system.PackageRequest{Name: "mariadb-server"}); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("packages change as it restarts: %v", err)
				}
				down()
				if err := <-done; err != nil {
					t.Errorf("as the server ended it: %v", err)
				}

				// One that stays on says so.
				if err := RebootWhenIdle(t.Context(), sys, time.Minute, time.Hour); err == nil {
					t.Error("a server that didn't restart did")
				}
				if err := sys.Packages.Install(t.Context(), system.PackageRequest{Name: "mariadb-server"}); err != nil {
					t.Errorf("packages after that: %v", err)
				}
			})
		})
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
