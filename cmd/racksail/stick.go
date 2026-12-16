package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/installer/waiting"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// stickRunDir has what the start of a server that runs from a USB stick
// left; tests replace it.
var stickRunDir = usb.RunDir

// stickStart reads what that start found, and returns nil on a server with a
// system disk. Without its data a stick server's panel must not open its
// database: it would make an empty one, and with it a new server. So the
// file is read here rather than by the agent, since one that doesn't answer
// can't lead there either.
func stickStart() (*usb.State, error) {
	data, err := os.ReadFile(filepath.Join(stickRunDir, filepath.Base(system.StickStateFile)))
	if errors.Is(err, fs.ErrNotExist) {
		// A server with a system disk doesn't have the file, nor the image
		// that the others have in memory.
		if _, gone := os.Stat(filepath.Join(stickRunDir, filepath.Base(system.StickImageDir))); gone != nil {
			return nil, nil
		}
		return nil, fmt.Errorf("the server's start from its USB stick didn't finish, so its data may be missing; journalctl -u %s says why", usb.StartUnit)
	}
	if err != nil {
		return nil, err
	}
	st, err := usb.ParseState(data)
	if err != nil {
		return nil, err
	}
	return &st, nil
}

// serveWaiting answers at the panel's address for a server that waits for
// its data, until ctx is done.
func serveWaiting(ctx context.Context, cfg config.Config, st usb.State, client agent.Client, log *slog.Logger) error {
	allow, err := cfg.Panel.AllowedNetworks()
	if err != nil {
		return err
	}
	name, err := os.Hostname()
	if err != nil {
		return err
	}
	page, err := waiting.New(waiting.Options{
		Client: client, State: st, Hostname: name, CodeFile: filepath.Join(cfg.Paths.State, installer.WaitingCodeFile), AllowFrom: allow, Log: log,
	})
	if err != nil {
		return err
	}
	own := filepath.Join(cfg.Paths.State, "tls")
	cert, err := panelCertificate(cfg.Panel.TLSCert, cfg.Panel.TLSKey, own, cfg.Panel.Hostname)
	if err != nil {
		// A certificate of the server's own is on the pool that is missing.
		log.Warn("the page serves the panel's own certificate", "error", err)
		if cert, err = panelCertificate("", "", own, cfg.Panel.Hostname); err != nil {
			return err
		}
	}
	srv := &http.Server{
		Addr: cfg.Panel.Listen, Handler: page.Handler(), TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: time.Minute, IdleTimeout: 2 * time.Minute,
		ErrorLog: slog.NewLogLogger(quietHandshakes{log.Handler()}, slog.LevelWarn),
	}
	ctx, stop := context.WithCancel(ctx)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		page.Watch(ctx)
	}()
	defer func() { stop(); <-watched }()
	attrs := []any{"address", "https://" + cfg.Panel.Listen}
	if st.Pool != nil {
		attrs = append(attrs, "pool", st.Pool.Name)
	}
	if st.Problem != "" {
		attrs = append(attrs, "problem", st.Problem)
	}
	log.Warn("the pool with this server's data isn't there, so the panel doesn't start; a page at its address says what is missing", attrs...)
	return serveUntilDone(ctx, srv, true)
}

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

// setUpAgain brings back what the panel set up on a server that runs from a
// USB stick. The system it started from the stick has none of it: no pool is
// in its place, no package a module installed is there and no service has
// its configuration. The pools come first, here, since the modules about to
// start may need them; the runner does the rest once it runs. A server with
// a system disk still has everything, and never gets here.
func setUpAgain(ctx context.Context, client agent.Client, facts func(context.Context) (system.MachineFacts, error), manager *modules.Manager, runner *reconcile.Runner, stateDir string, background func(func()), log *slog.Logger) error {
	f, err := facts(ctx)
	if err != nil {
		return err
	}
	restored := f.Stick != nil && f.Stick.Restored
	if !restored && !startedFromStick(f, stateDir) {
		return nil
	}
	if err := manager.Load(ctx); err != nil {
		return err
	}
	if restored {
		// Apps and their data would fill the server's memory. Once its own
		// data has a pool the server restarts, and sets everything up there.
		log.Info("the settings of another server are back, and all but its pools waits until this one's own data has a pool")
		runner.OnlyPools = true
	} else {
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
	if restored {
		return nil
	}
	if _, image := lastSetUp(stateDir); image != "" && image != f.Stick.Image {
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
		if err := os.WriteFile(filepath.Join(stateDir, setUpFile), []byte(f.BootID+"\n"+f.Stick.Image+"\n"), 0o600); err != nil {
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

// imageWorks says what still speaks against a new system image: a part of
// the panel that doesn't work, or what isn't set up again yet.
func imageWorks(panel func(context.Context) error, facts func(context.Context) (system.MachineFacts, error), stateDir string) func(context.Context) error {
	return func(ctx context.Context) error {
		if err := panel(ctx); err != nil {
			return err
		}
		f, err := facts(ctx)
		if err != nil {
			return err
		}
		if startedFromStick(f, stateDir) && time.Since(f.BootTime) < settleTime {
			return errors.New("not everything the server runs is set up again yet")
		}
		return nil
	}
}
