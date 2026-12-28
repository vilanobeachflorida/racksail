package system

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// UnitControl starts and stops units and says how they are, as Units does
// and as the agent's operations can. A unit that isn't there is ErrNotFound.
type UnitControl interface {
	Start(ctx context.Context, name string) error
	Stop(ctx context.Context, name string) error
	Status(ctx context.Context, name string) (UnitState, error)
}

// panelUnits are what the panel runs by: the sockets that start it at the
// next request to them, and its service.
var panelUnits = []string{PanelSocketUnit, AddonsSocketUnit, PanelUnit}

// StopPanel stops the panel until StartPanel, for work on its state or its
// binary. Its sockets stop with it: the edge asks it about every request to
// an app people sign in to, and add-ons call it as they like, and the next of
// those would start it again in the middle of that work.
func StopPanel(ctx context.Context, units UnitControl) error {
	for tries := 10; ; tries-- {
		err := stopPanel(ctx, units)
		if err == nil || tries == 1 {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// stopPanel stops what the panel runs by once, and fails when any of it runs
// after that: a request to the second socket while the first one stops starts
// the panel again, and that socket with it.
func stopPanel(ctx context.Context, units UnitControl) error {
	var errs []error
	for _, name := range panelUnits {
		if err := units.Stop(ctx, name); err != nil && !errors.Is(err, ErrNotFound) {
			errs = append(errs, err)
		}
	}
	runs := false
	for _, name := range panelUnits {
		switch st, err := units.Status(ctx, name); {
		case errors.Is(err, ErrNotFound), err == nil && (st.LoadState == "not-found" || st.ActiveState == "inactive" || st.Failed()):
		case err != nil:
			errs, runs = append(errs, err), true
		default:
			errs, runs = append(errs, fmt.Errorf("%s doesn't stay stopped", name)), true
		}
	}
	if !runs {
		return nil
	}
	return errors.Join(errs...)
}

// StartPanel starts the panel after StopPanel, its sockets first: systemd
// opens none for a service that runs. It does so even when ctx is over, since
// nothing else would.
func StartPanel(ctx context.Context, units UnitControl) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	var errs []error
	for _, name := range panelUnits {
		if err := units.Start(ctx, name); err != nil && !errors.Is(err, ErrNotFound) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
