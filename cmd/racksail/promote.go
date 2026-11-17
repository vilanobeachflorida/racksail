package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/cluster"
)

func newAgentPromoteCommand() *cobra.Command {
	var configPath string
	var yes bool
	cmd := &cobra.Command{
		Use:   "promote",
		Short: "Make this server the panel from the standby panel's replica",
		Long: "Run it on the server that keeps the standby panel once the panel's own server is lost. It stops this server's " +
			"panel, keeps its database aside, restores the panel's database from the replica Litestream kept here in " +
			cluster.ReplicaDir + " and starts the panel with it. The panel's secrets open with the key the standby panel copied " +
			"here. Point the panel's name at this server afterwards, so its users and the other servers' agents reach it.",
		Example: "  sudo racksail agent promote --yes",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if runtime.GOOS != "linux" {
				return errors.New("promoting runs on the standby panel's server, which runs Debian")
			}
			if err := requireRoot("promoting the standby panel"); err != nil {
				return err
			}
			if !yes {
				return errors.New("promoting replaces this server's panel database with the replica of the lost panel's; run it again with --yes to go ahead")
			}
			cfg, err := loadConfig(configPath)
			if err != nil {
				return err
			}
			return promote(cmd.Context(), cmd.OutOrStdout(), promotion{
				Database: cfg.Paths.Database(), Replica: cluster.ReplicaDir, Litestream: cluster.LitestreamBinary(),
				Run: runProgram, Now: time.Now(),
			})
		},
	}
	addConfigFlag(cmd, &configPath)
	cmd.Flags().BoolVar(&yes, "yes", false, "replace this server's panel database with the replica")
	return cmd
}

// promotion is what promoting works with: where the panel's database goes,
// where the replica and Litestream are, and how programs run.
type promotion struct {
	Database   string
	Replica    string
	Litestream string
	Run        func(ctx context.Context, name string, args ...string) error
	Now        time.Time
}

// promote restores the panel's database from the replica and starts the
// panel with it. This server's own database is renamed, never deleted, and
// put back when the restore fails.
func promote(ctx context.Context, out io.Writer, p promotion) error {
	if info, err := os.Stat(p.Replica); err != nil || !info.IsDir() {
		return fmt.Errorf("there is no replica of the panel's database in %s; promote the server that keeps the standby panel", p.Replica)
	}
	if _, err := os.Stat(p.Litestream); err != nil {
		return fmt.Errorf("there is no Litestream at %s to restore with: %w", p.Litestream, err)
	}
	fmt.Fprintln(out, "Stopping this server's panel.")
	if err := p.Run(ctx, "systemctl", "stop", system.PanelUnit); err != nil {
		return err
	}
	kept := ""
	if _, err := os.Stat(p.Database); err == nil {
		kept = p.Database + ".before-promote-" + p.Now.UTC().Format("20060102T150405Z")
		if err := renameDatabase(p.Database, kept); err != nil {
			return err
		}
		fmt.Fprintf(out, "Kept this server's own panel database as %s.\n", kept)
	}
	fmt.Fprintln(out, "Restoring the panel's database from the replica.")
	if err := p.Run(ctx, p.Litestream, "restore", "-o", p.Database, "file://"+p.Replica); err != nil {
		if kept != "" {
			_ = renameDatabase(kept, p.Database)
		}
		return fmt.Errorf("restoring the panel's database: %w; this server's own panel database is back in place, start its panel again with systemctl start %s", err, system.PanelUnit)
	}
	// The panel runs as its own user, which owns the directory the database
	// is in.
	if err := chownLike(p.Database, filepath.Dir(p.Database)); err != nil {
		return err
	}
	fmt.Fprintln(out, "Starting the panel.")
	if err := p.Run(ctx, "systemctl", "start", system.PanelUnit); err != nil {
		return err
	}
	fmt.Fprintln(out, "This server is the panel now. Point the panel's name at this server's address, "+
		"then remove this server from the cluster's servers and set up a new standby panel elsewhere.")
	return nil
}

// renameDatabase moves an SQLite database and the files beside it.
func renameDatabase(from, to string) error {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Rename(from+suffix, to+suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// chownLike gives a file the owner and group of another.
func chownLike(file, like string) error {
	info, err := os.Stat(like)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	return os.Chown(file, int(st.Uid), int(st.Gid))
}

// runProgram runs a program, with what it writes on failure in the error.
func runProgram(ctx context.Context, name string, args ...string) error {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w: %s", filepath.Base(name), err, out)
	}
	return nil
}
