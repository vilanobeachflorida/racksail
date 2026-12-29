package agent

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// ErrPackagesChanging refuses to restart or shut the server down while its
// packages are being changed.
var ErrPackagesChanging = i18n.Define("agent.packages_changing", http.StatusConflict,
	"Packages are being installed, updated or removed on the server right now, and stopping it would leave them half done. Try again in a few minutes.")

const progSystemdRun = "/usr/bin/systemd-run"

// soonDelay is how long after it was asked for something starts that stops
// the panel, so the panel can say that it does.
const soonDelay = 3 * time.Second

// soon has systemctl do something in soonDelay. It runs as a unit of its
// own, since the agent may be among what that stops.
func soon(ctx context.Context, sys *system.Backend, unit string, args ...string) error {
	_, err := sys.Exec.Run(ctx, system.Command{Path: progSystemdRun, Args: append([]string{
		"--unit=" + unit, "--collect", "--quiet", fmt.Sprintf("--on-active=%ds", int(soonDelay.Seconds())), "--timer-property=AccuracySec=1s", progSystemctl,
	}, args...), Timeout: time.Minute})
	return err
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
		"must be plugged in, since the server can't start without it. While apt or dpkg changes packages the server isn't restarted, as that would leave them half installed.",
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
		if err := packagesIdle(ctx, env.System); err != nil {
			return Result{}, err
		}
		if env.Check {
			return Changed(restartEffect()), nil
		}
		return Changed(restartEffect()), soon(ctx, env.System, "racksail-restart", "reboot")
	},
})

// ShutDownServer turns the server off.
var ShutDownServer = Register(Def[Empty, Result]{
	Name:    "ShutDownServer",
	Summary: "Shut down the server",
	Description: "Shuts the server down and turns it off a few seconds later. It stays off until someone turns it on again. " +
		"While apt or dpkg changes packages the server isn't shut down, as that would leave them half installed.",
	Effects: func(Empty) []system.Effect { return []system.Effect{shutDownEffect()} },
	Run: func(ctx context.Context, env *Env, _ Empty) (Result, error) {
		if err := packagesIdle(ctx, env.System); err != nil {
			return Result{}, err
		}
		if env.Check {
			return Changed(shutDownEffect()), nil
		}
		return Changed(shutDownEffect()), soon(ctx, env.System, "racksail-shut-down", "poweroff")
	},
})
