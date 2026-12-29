package agent

import (
	"context"
	"errors"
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
	// ErrImageProving keeps a server that runs from a USB stick on while it
	// tries a new system image.
	ErrImageProving = i18n.Define("agent.image_proving", http.StatusConflict,
		"The server just started its new system image, {image}, and has to stay on until that has proved to work: once stopped, it would start the one before. Try again in a few minutes.")
)

const progSystemdRun = "/usr/bin/systemd-run"

// soonDelay is how long after it was asked for something starts that stops
// the panel, so the panel can say that it does.
const soonDelay = 3 * time.Second

// stopUnit is the unit that stops the server soon. There is one, so what is
// asked for first is what happens.
const stopUnit = "racksail-stop"

// holdFor is how long the server's packages stay as they are for a stop that
// doesn't come. A server has begun to go down by then, and apt, which waits
// longer than that for its lock, goes on if it hasn't.
const holdFor = 2 * time.Minute

// goDown has systemctl stop the server in soonDelay, one way or another, once
// write has written what has to be there for it. It runs as a unit of its
// own, since the agent is among what that stops.
//
// Nobody changes the server's packages any more from before that until the
// server is down. A module that is being set up would otherwise go on to
// install some, and the stop leave them half done.
func goDown(ctx context.Context, sys *system.Backend, write func() error, args ...string) error {
	release, err := holdPackages(ctx, sys)
	if err != nil {
		return err
	}
	if write != nil {
		err = write()
	}
	if err == nil {
		_, err = sys.Exec.Run(ctx, system.Command{Path: progSystemdRun, Args: append([]string{
			"--unit=" + stopUnit, "--collect", "--quiet", fmt.Sprintf("--on-active=%ds", int(soonDelay.Seconds())), "--timer-property=AccuracySec=1s", progSystemctl,
		}, args...), Timeout: time.Minute})
	}
	if err != nil {
		release()
		return err
	}
	time.AfterFunc(holdFor, release)
	return nil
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
// stop would leave half done, and once it is going down already. Nor may a
// server stop that runs from a USB stick and tries a new system image: it
// would start the one before next, and never try that one again by itself.
func MayStop(ctx context.Context, sys *system.Backend) error {
	if err := mayGoBack(ctx, sys); err != nil {
		return err
	}
	st, onStick, err := usb.ReadState(ctx, sys.Files)
	if err != nil {
		return err
	}
	if onStick && st.Trial && st.Phase == usb.PhaseReady {
		return ErrImageProving.New("image", st.Image)
	}
	return nil
}

// mayRestart is MayStop for a server that is to start again, which one that
// runs from a USB stick can't do without it.
func mayRestart(ctx context.Context, sys *system.Backend) error {
	st, onStick, err := usb.ReadState(ctx, sys.Files)
	if err != nil {
		return err
	}
	if onStick {
		if stick, err := usb.Open(sys, st.Stick); err != nil {
			return err
		} else if !stick.Present(ctx) {
			return ErrConflict.New("op", "RestartServer", "reason", "the USB stick isn't plugged in")
		}
	}
	return MayStop(ctx, sys)
}

// mayGoBack is MayStop for a server that is to start the system image before
// the one it runs, which it may do while it still tries that one.
func mayGoBack(ctx context.Context, sys *system.Backend) error {
	for _, unit := range []string{stopUnit + ".timer", stopUnit + ".service"} {
		if UnderWay(ctx, sys, unit) {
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

// UnderWay reports whether a unit runs, or waits for its time as a timer.
func UnderWay(ctx context.Context, sys *system.Backend, unit string) bool {
	st, err := sys.Units.Status(ctx, unit)
	return err == nil && underWay(st)
}

// underWay is UnderWay of a unit whose state is known.
func underWay(st system.UnitState) bool {
	return st.ActiveState == "activating" || st.Active() && st.SubState != "elapsed"
}

// RebootWhenIdle restarts the server as soon as it may stop, looking every
// so often, and gives up when that takes longer than patience: a reboot
// meant for the night isn't to come in the middle of the day.
func RebootWhenIdle(ctx context.Context, sys *system.Backend, every, patience time.Duration) error {
	until := time.Now().Add(patience)
	for {
		err := mayRestart(ctx, sys)
		var release func()
		if err == nil {
			release, err = holdPackages(ctx, sys)
		}
		switch {
		case err == nil:
			defer release()
			return reboot(ctx, sys)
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

// reboot restarts the server, and returns once that ends this program, whose
// hold on the server's packages goes with it.
func reboot(ctx context.Context, sys *system.Backend) error {
	if _, err := sys.Exec.Run(ctx, system.Command{Path: progSystemctl, Args: []string{"reboot"}, Timeout: time.Minute}); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return nil
	case <-time.After(holdFor):
		return fmt.Errorf("the server is still on %s after it was told to restart", holdFor)
	}
}

// packagesIdle refuses while something changes the server's packages: dpkg
// ends halfway when the server goes down under it, and installs nothing any
// more until someone has it finish what it had begun. A disk that can't even
// say so doesn't keep the server on.
func packagesIdle(ctx context.Context, sys *system.Backend) error {
	w, ok := sys.Packages.(system.PackageWatcher)
	if !ok {
		return nil
	}
	if changing, _ := w.Changing(ctx); changing {
		return ErrPackagesChanging.New()
	}
	return nil
}

// holdPackages keeps the server's packages as they are until release is
// called or this program ends, and refuses as packagesIdle does.
func holdPackages(ctx context.Context, sys *system.Backend) (release func(), err error) {
	w, ok := sys.Packages.(system.PackageWatcher)
	if !ok {
		return func() {}, nil
	}
	release, err = w.Hold(ctx)
	switch {
	case errors.Is(err, system.ErrChanging):
		return nil, ErrPackagesChanging.New()
	case err != nil:
		return func() {}, nil
	}
	return release, nil
}

// staysOn is what MayStop does, in the descriptions of what stops the server.
const staysOn = "While apt or dpkg changes packages, the server stays on, as it would leave them half done, and until it goes down none can change any more. It also " +
	"stays on while a new Racksail or a new system image has yet to prove that it works."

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
		"must be plugged in, since the server can't start without it. " + staysOn,
	Effects: func(Empty) []system.Effect { return []system.Effect{restartEffect()} },
	Run: func(ctx context.Context, env *Env, _ Empty) (Result, error) {
		if err := mayRestart(ctx, env.System); err != nil {
			return Result{}, err
		}
		if env.Check {
			return Changed(restartEffect()), nil
		}
		return Changed(restartEffect()), goDown(ctx, env.System, nil, "reboot")
	},
})

// ShutDownServer turns the server off.
var ShutDownServer = Register(Def[Empty, Result]{
	Name:        "ShutDownServer",
	Summary:     "Shut down the server",
	Description: "Shuts the server down and turns it off a few seconds later. It stays off until someone turns it on again. " + staysOn,
	Effects:     func(Empty) []system.Effect { return []system.Effect{shutDownEffect()} },
	Run: func(ctx context.Context, env *Env, _ Empty) (Result, error) {
		if err := MayStop(ctx, env.System); err != nil {
			return Result{}, err
		}
		if env.Check {
			return Changed(shutDownEffect()), nil
		}
		return Changed(shutDownEffect()), goDown(ctx, env.System, nil, "poweroff")
	},
})
