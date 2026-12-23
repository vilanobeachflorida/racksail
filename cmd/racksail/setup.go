package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// setUpFile in the panel's state directory names the start of the server
// after which everything was last set up, and the image it started.
const setUpFile = "set-up-after"

// lastSetUp reads it. Both are empty when nothing was set up yet.
func lastSetUp(stateDir string) (boot, image string) {
	data, err := os.ReadFile(filepath.Join(stateDir, setUpFile))
	if err != nil {
		return "", ""
	}
	boot, image, _ = strings.Cut(strings.TrimSpace(string(data)), "\n")
	return boot, image
}

// startedFromStick reports whether the server started from its USB stick
// since everything was last set up.
func startedFromStick(f system.MachineFacts, stateDir string) bool {
	if f.Stick == nil {
		return false
	}
	boot, _ := lastSetUp(stateDir)
	return boot != f.BootID
}

// startedSince is what the note of a state from a backup says once a panel
// started with it.
const startedSince = "started"

// stateFromBackup reports whether the panel's state came from a backup, of
// which the server doesn't have everything set up yet, and whether no panel
// has started with it before.
func stateFromBackup(stateDir string) (is, first bool) {
	data, err := os.ReadFile(filepath.Join(stateDir, filepath.Base(system.RestoredStateFile)))
	if err != nil {
		return false, false
	}
	return true, strings.TrimSpace(string(data)) != startedSince
}

// noteStarted notes that a panel started with a state from a backup.
func noteStarted(stateDir string) error {
	return os.WriteFile(filepath.Join(stateDir, filepath.Base(system.RestoredStateFile)), []byte(startedSince+"\n"), 0o600)
}

// setUpAgain has everything the panel's settings describe set up in order
// when the server has none of it: when it runs from a USB stick, since the
// system it started from that has no pool in its place, no package a module
// installed and no service with its configuration, and when the panel's
// state came from a backup. The pools come first, here, since the modules
// about to start may need them; the runner does the rest once it runs. Any
// other server has it all.
func setUpAgain(ctx context.Context, client agent.Client, facts func(context.Context) (system.MachineFacts, error), manager *modules.Manager, runner *reconcile.Runner, stateDir string, background func(func()), log *slog.Logger) error {
	f, err := facts(ctx)
	if err != nil {
		return err
	}
	waits := f.Stick != nil && f.Stick.Restored
	fromBackup, _ := stateFromBackup(stateDir)
	if !waits && !fromBackup && !startedFromStick(f, stateDir) {
		return nil
	}
	if err := manager.Load(ctx); err != nil {
		return err
	}
	switch {
	case waits:
		// Apps and their data would fill the server's memory. Once its own
		// data has a pool the server restarts, and sets everything up there.
		log.Info("the settings of another server are back, and all but its pools waits until this one's own data has a pool")
		runner.OnlyPools = true
	case fromBackup:
		log.Info("the panel's settings came from a backup, so everything is set up as they say")
	default:
		log.Info("the server started from its USB stick, so everything is set up again", "image", f.Stick.Image)
	}
	pools, inTime := headStart(background, poolsTime, func() {
		runner.SetUp(ctx, reconcile.TurnPools)
		runner.SetUp(ctx, reconcile.TurnUnions)
	})
	if !inTime {
		log.Warn("the panel opens while some of the server's pools aren't back yet")
	}
	runner.Rebuilding = func(context.Context) { <-pools }
	if waits {
		return nil
	}
	if _, image := lastSetUp(stateDir); f.Stick != nil && image != "" && image != f.Stick.Image {
		// The package lists on the pool are from the time of the image
		// before. What this one has may be newer than anything they know,
		// and then nothing that needs it can be installed.
		runner.Rebuilding = func(ctx context.Context) {
			<-pools
			ctx, cancel := context.WithTimeout(ctx, listsTime)
			defer cancel()
			if _, err := agent.UpdatePackageIndex.Call(ctx, client, agent.Empty{}, agent.CallOptions{}); err != nil {
				log.Warn("downloading the package lists for the new system image", "error", err)
			}
		}
	}
	runner.Rebuilt = func() {
		var err error
		if f.Stick != nil {
			err = os.WriteFile(filepath.Join(stateDir, setUpFile), []byte(f.BootID+"\n"+f.Stick.Image+"\n"), 0o600)
		}
		if err == nil && fromBackup {
			err = os.Remove(filepath.Join(stateDir, filepath.Base(system.RestoredStateFile)))
		}
		if err != nil {
			log.Warn("noting that everything is set up again", "error", err)
		}
		log.Info("everything is set up again")
	}
	return nil
}

// headStart runs do in the background and waits until it is done, but no
// longer than limit. The channel it returns is closed once do is done.
func headStart(background func(func()), limit time.Duration, do func()) (done <-chan struct{}, inTime bool) {
	ended := make(chan struct{})
	background(func() {
		defer close(ended)
		do()
	})
	select {
	case <-ended:
		return ended, true
	case <-time.After(limit):
		return ended, false
	}
}

const (
	// poolsTime is how long the panel waits for the pools before it opens.
	// One can take minutes: without ZFS on the stick, ZFS is compiled for
	// it first.
	poolsTime = time.Minute
	// listsTime is how long downloading the package lists may keep the
	// modules waiting.
	listsTime = 3 * time.Minute
	// settleTime is how long a new image is given to have everything set up
	// again before it counts as working without: an app that doesn't start
	// may have nothing to do with the image.
	settleTime = 8 * time.Minute
)
