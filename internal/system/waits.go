package system

import (
	"context"
	"errors"
	"strings"
	"time"
)

// systemdRunPath is the program that runs a command as a unit of its own.
const systemdRunPath = "/usr/bin/systemd-run"

// How a unit that a command waits for is stopped.
const (
	// unitStopTime is the most a unit is waited for once it is told to stop:
	// systemd kills what is left of one after 90 seconds.
	unitStopTime = 2 * time.Minute
	// unitLookAgain is how soon it is looked for again while the command
	// that waits for it hasn't ended.
	unitLookAgain = 5 * time.Second
	// unitOutputWait is how long it may keep its systemd-run's output open
	// once that has ended.
	unitOutputWait = 10 * time.Second
)

// waits says whether the command starts a unit and waits for it, and the
// unit's name when the command gives it one.
func (c Command) waits() (unit string, waits bool) {
	if c.Path != systemdRunPath {
		return "", false
	}
	for _, a := range c.Args {
		if a == "--" {
			break
		}
		if a == "--wait" {
			waits = true
		} else if name, ok := strings.CutPrefix(a, "--unit="); ok {
			unit = name
		}
	}
	if unit != "" && !ValidUnitName(unit) {
		unit += ".service"
	}
	return unit, waits
}

// RunWaiting runs a command with run. When it is systemd-run waiting for a
// unit, the unit is stopped if the command is given up, runs out of time or
// is ended by a signal. The unit is systemd's: it goes on without the
// systemd-run that started it, and holds open the output that is read
// through that. A systemd-run that exits has seen its unit end, or never
// started one, as when another unit has the name.
func RunWaiting(ctx context.Context, units Units, c Command, run func(context.Context, Command) (Output, error)) (Output, error) {
	unit, waits := c.waits()
	if !waits || unit == "" {
		return run(ctx, c)
	}
	if c.OutputWait == 0 {
		c.OutputWait = unitOutputWait
	}
	ctx, cancel := context.WithTimeout(ctx, c.EffectiveTimeout())
	defer cancel()
	ended, stopped := make(chan struct{}), make(chan struct{})
	waiting := context.AfterFunc(ctx, func() {
		defer close(stopped)
		stopWaitedFor(ctx, units, unit, ended)
	})
	out, err := run(ctx, c)
	close(ended)
	var exit *ExitError
	switch {
	case !waiting():
		<-stopped
	case err != nil && (!errors.As(err, &exit) || exit.Signal != 0):
		stopWaitedFor(ctx, units, unit, ended)
	}
	return out, err
}

// stopWaitedFor stops a unit if it is there. Until the command that waits for
// it has ended, it looks again: systemd may only just have been asked for it.
func stopWaitedFor(ctx context.Context, units Units, unit string, ended <-chan struct{}) {
	for {
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), unitStopTime)
		if st, err := units.Status(stop, unit); err != nil || st.LoadState != "not-found" {
			_ = units.Stop(stop, unit)
		}
		cancel()
		select {
		case <-ended:
			return
		case <-time.After(unitLookAgain):
		}
	}
}
