package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// setUpFile in the panel's state directory names the start of the server
// after which everything was last set up.
const setUpFile = "set-up-after"

// startedFromStick reports whether the server started from its USB stick
// since everything was last set up.
func startedFromStick(f system.MachineFacts, stateDir string) bool {
	if f.Stick == nil {
		return false
	}
	last, err := os.ReadFile(filepath.Join(stateDir, setUpFile))
	return err != nil || string(bytes.TrimSpace(last)) != f.BootID
}

// setUpAgain brings back what the panel set up on a server that runs from a
// USB stick. The system it started from the stick has none of it: no pool is
// in its place, no package a module installed is there and no service has
// its configuration. The pools come first, here, since the modules about to
// start may need them; the runner does the rest once it runs. A server with
// a system disk still has everything, and nothing happens there.
func setUpAgain(ctx context.Context, facts func(context.Context) (system.MachineFacts, error), manager *modules.Manager, runner *reconcile.Runner, stateDir string, log *slog.Logger) error {
	f, err := facts(ctx)
	if err != nil || !startedFromStick(f, stateDir) {
		return err
	}
	if err := manager.Load(ctx); err != nil {
		return err
	}
	log.Info("the server started from its USB stick, so everything is set up again", "image", f.Stick.Image)
	runner.SetUp(ctx, reconcile.TurnPools)
	runner.SetUp(ctx, reconcile.TurnUnions)
	runner.Rebuilt = func() {
		if err := os.WriteFile(filepath.Join(stateDir, setUpFile), []byte(f.BootID+"\n"), 0o600); err != nil {
			log.Warn("noting that everything is set up again", "error", err)
		}
		log.Info("everything is set up again")
	}
	return nil
}
