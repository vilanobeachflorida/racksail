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
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/installer/waiting"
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
