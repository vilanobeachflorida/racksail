package system

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
)

// panelsUnits are the panel's units as systemd has them: the service needs
// both sockets, stops with either, and starts at a request to one of them.
type panelsUnits struct {
	up      map[string]bool
	started []string
	// stopped is what happens once a unit has stopped.
	stopped func()
	err     error
}

func allUp() map[string]bool {
	return map[string]bool{PanelSocketUnit: true, AddonsSocketUnit: true, PanelUnit: true}
}

func (u *panelsUnits) runs() bool {
	return u.up[PanelSocketUnit] || u.up[AddonsSocketUnit] || u.up[PanelUnit]
}

func (u *panelsUnits) Start(ctx context.Context, name string) error {
	if err := errors.Join(ctx.Err(), u.err); err != nil {
		return err
	}
	u.started = append(u.started, name)
	if name == PanelUnit {
		u.up = allUp()
	}
	u.up[name] = true
	return nil
}

func (u *panelsUnits) Stop(_ context.Context, name string) error {
	u.up[name], u.up[PanelUnit] = false, false
	if u.stopped != nil {
		u.stopped()
	}
	return u.err
}

func (u *panelsUnits) Status(_ context.Context, name string) (UnitState, error) {
	if u.up[name] {
		return UnitState{Name: name, LoadState: "loaded", ActiveState: "active"}, nil
	}
	return UnitState{Name: name, LoadState: "loaded", ActiveState: "inactive"}, u.err
}

// The panel stays stopped whoever asks it something meanwhile, and starts
// again with its sockets.
func TestThePanelStaysStopped(t *testing.T) {
	for _, socket := range []string{PanelSocketUnit, AddonsSocketUnit} {
		synctest.Test(t, func(t *testing.T) {
			u := &panelsUnits{up: allUp()}
			requests := 3
			u.stopped = func() {
				if requests--; requests >= 0 && u.up[socket] {
					u.up = allUp()
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			if err := StopPanel(ctx, u); err != nil || u.runs() {
				t.Errorf("with requests to %s: %v, and %v", socket, err, u.up)
			}
			cancel()
			if err := StartPanel(ctx, u); err != nil || !slices.Equal(u.started, []string{PanelSocketUnit, AddonsSocketUnit, PanelUnit}) {
				t.Errorf("after requests to %s: %v, and it started %q", socket, err, u.started)
			}
		})
	}
}

// A panel that runs again each time it was stopped isn't stopped, and a server
// without some of its units has nothing to stop or start there.
func TestAPanelThatDoesntStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := &panelsUnits{up: allUp()}
		u.stopped = func() { u.up = allUp() }
		if err := StopPanel(t.Context(), u); err == nil || !strings.Contains(err.Error(), PanelUnit+" doesn't stay stopped") {
			t.Errorf("a panel that keeps running: %v", err)
		}
		u = &panelsUnits{up: map[string]bool{}, err: ErrNotFound}
		if err := errors.Join(StopPanel(t.Context(), u), StartPanel(t.Context(), u)); err != nil {
			t.Errorf("without its units: %v", err)
		}
	})
}
