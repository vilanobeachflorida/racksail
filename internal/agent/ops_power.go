package agent

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

var (
	// ErrPackagesChanging refuses to restart or shut the server down while
	// its packages are being changed.
	ErrPackagesChanging = i18n.Define("agent.packages_changing", http.StatusConflict,
		"Packages are being installed, updated or removed on the server right now, and stopping it would leave them half done. Try again in a few minutes.")
	// ErrGoingDown refuses a second way down.
	ErrGoingDown = i18n.Define("agent.going_down", http.StatusConflict, "The server is restarting or shutting down already.")
)

const progSystemdRun = "/usr/bin/systemd-run"

// soonDelay is how long after it was asked for something starts that stops
// the panel, so the panel can say that it does.
const soonDelay = 3 * time.Second

// stopUnit is the unit that stops the server soon. There is one, so what is
// asked for first is what happens.
const stopUnit = "racksail-stop"

// soon has systemctl stop the server in soonDelay, one way or another. It
// runs as a unit of its own, since the agent is among what that stops.
func soon(ctx context.Context, sys *system.Backend, args ...string) error {
	_, err := sys.Exec.Run(ctx, system.Command{Path: progSystemdRun, Args: append([]string{
		"--unit=" + stopUnit, "--collect", "--quiet", fmt.Sprintf("--on-active=%ds", int(soonDelay.Seconds())), "--timer-property=AccuracySec=1s", progSystemctl,
	}, args...), Timeout: time.Minute})
	return err
}

// keepsOn are the checks KeepOn registered.
var keepsOn struct {
	sync.Mutex
	checks []func(ctx context.Context, sys *system.Backend) error
}

// KeepOn registers something that keeps the server on for now, as a release
// that has yet to prove itself does: while check returns an error, what
// would restart the server or shut it down is refused with it. Call it from
// an init function.
func KeepOn(check func(ctx context.Context, sys *system.Backend) error) {
	keepsOn.Lock()
	defer keepsOn.Unlock()
	keepsOn.checks = append(keepsOn.checks, check)
}

// MayStop refuses to stop the server while something is under way that a
// stop would leave half done, and once it is going down already.
func MayStop(ctx context.Context, sys *system.Backend) error {
	for _, unit := range []string{stopUnit + ".timer", stopUnit + ".service"} {
		if st, err := sys.Units.Status(ctx, unit); err == nil && underWay(st) {
			return ErrGoingDown.New()
		}
	}
	if err := packagesIdle(ctx, sys); err != nil {
		return err
	}
	keepsOn.Lock()
	checks := slices.Clone(keepsOn.checks)
	keepsOn.Unlock()
	for _, check := range checks {
		if err := check(ctx, sys); err != nil {
			return err
		}
	}
	return nil
}

// underWay reports whether a unit runs, or a timer waits for its time.
func underWay(st system.UnitState) bool {
	return st.ActiveState == "activating" || st.Active() && st.SubState != "elapsed"
}

// RebootWhenIdle restarts the server as soon as it may stop, looking every
// so often, and gives up when that takes longer than patience: a reboot
// meant for the night isn't to come in the middle of the day.
func RebootWhenIdle(ctx context.Context, sys *system.Backend, every, patience time.Duration) error {
	until := time.Now().Add(patience)
	for {
		err := MayStop(ctx, sys)
		switch {
		case err == nil:
			_, err := sys.Exec.Run(ctx, system.Command{Path: progSystemctl, Args: []string{"reboot"}, Timeout: time.Minute})
			return err
		case ErrGoingDown.Is(err):
			return nil
		case time.Until(until) < every:
			return fmt.Errorf("the server can't restart yet: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(every):
		}
	}
}

// packagesIdle refuses while something changes the server's packages: dpkg
// ends halfway when the server goes down under it, and installs nothing any
// more until someone has it finish what it had begun.
func packagesIdle(ctx context.Context, sys *system.Backend) error {
	w, ok := sys.Packages.(system.PackageWatcher)
	if !ok {
		return nil
	}
	changing, err := w.Changing(ctx)
	if err != nil {
		return err
	}
	if changing {
		return ErrPackagesChanging.New()
	}
	return nil
}

func restartEffect() system.Effect {
	return system.Effect{Type: system.EffectService, Action: "restart", Target: "server"}
}

func shutDownEffect() system.Effect {
	return system.Effect{Type: system.EffectService, Action: "shut_down", Target: "server"}
}

// RestartServer restarts the server, which is also how one that runs from a
// USB stick takes a new image.
var RestartServer = Register(Def[Empty, Result]{
	Name:    "RestartServer",
	Summary: "Restart the server",
	Description: "Restarts the server a few seconds later. One that runs from a USB stick tries the new image on the stick then, if there is one, and the stick " +
		"must be plugged in, since the server can't start without it. While apt or dpkg changes packages, or a new Racksail has yet to prove that it works, the server " +
		"isn't restarted, as that would leave either half done.",
	Effects: func(Empty) []system.Effect { return []system.Effect{restartEffect()} },
	Run: func(ctx context.Context, env *Env, _ Empty) (Result, error) {
		st, onStick, err := usb.ReadState(ctx, env.System.Files)
		if err != nil {
			return Result{}, err
		}
		if onStick {
			if stick, err := usb.Open(env.System, st.Stick); err != nil {
				return Result{}, err
			} else if !stick.Present(ctx) {
				return Result{}, ErrConflict.New("op", "RestartServer", "reason", "the USB stick isn't plugged in")
			}
		}
		if err := MayStop(ctx, env.System); err != nil {
			return Result{}, err
		}
		if env.Check {
			return Changed(restartEffect()), nil
		}
		return Changed(restartEffect()), soon(ctx, env.System, "reboot")
	},
})

// ShutDownServer turns the server off.
var ShutDownServer = Register(Def[Empty, Result]{
	Name:    "ShutDownServer",
	Summary: "Shut down the server",
	Description: "Shuts the server down and turns it off a few seconds later. It stays off until someone turns it on again. " +
		"While apt or dpkg changes packages, or a new Racksail has yet to prove that it works, the server isn't shut down, as that would leave either half done.",
	Effects: func(Empty) []system.Effect { return []system.Effect{shutDownEffect()} },
	Run: func(ctx context.Context, env *Env, _ Empty) (Result, error) {
		if err := MayStop(ctx, env.System); err != nil {
			return Result{}, err
		}
		if env.Check {
			return Changed(shutDownEffect()), nil
		}
		return Changed(shutDownEffect()), soon(ctx, env.System, "poweroff")
	},
})
