package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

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
		{RestartServer, "restart", "racksail-restart.service --on-active=3s /usr/bin/systemctl reboot"},
		{ShutDownServer, "shut_down", "racksail-shut-down.service --on-active=3s /usr/bin/systemctl poweroff"},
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
