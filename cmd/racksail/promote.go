package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/linux"
	"github.com/vilanobeachflorida/racksail/modules/cluster"
)

func newAgentPromoteCommand() *cobra.Command {
	var configPath string
	var yes bool
	cmd := &cobra.Command{
		Use:   "promote",
		Short: "Make this server the panel from the standby panel's replica",
		Long: "Run it on the server that keeps the standby panel once the panel's own server is lost. It stops this server's " +
			"panel, keeps its database, secrets and key aside, restores the panel's database from the replica Litestream kept here in " +
			cluster.ReplicaDir + ", puts the panel's secrets from " + cluster.SecretsDir + " and the key they are encrypted with " +
			"in place, and starts the panel with them. Point the panel's name at this server afterwards, so its users and the other " +
			"servers' agents reach it.",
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
				Secrets: filepath.Join(cfg.Paths.State, "secrets"), KeyFile: filepath.Join(cfg.Paths.State, "secrets.key"),
				Shipped: cluster.SecretsDir, Promoted: filepath.Join(cfg.Paths.State, cluster.PromotedFile),
				Agent: agent.DialUnix(cfg.Agent.Socket), Run: runProgram, Now: time.Now(),
			})
		},
	}
	addConfigFlag(cmd, &configPath)
	cmd.Flags().BoolVar(&yes, "yes", false, "replace this server's panel database with the replica")
	return cmd
}

// promotion is what promoting works with: where the panel's database,
// secrets and key file go, where the replica, the shipped secrets and
// Litestream are, where the restored panel learns it was promoted, the
// agent that seals the key, and how programs run.
type promotion struct {
	Database   string
	Replica    string
	Litestream string
	Secrets    string
	KeyFile    string
	Shipped    string
	Promoted   string
	Agent      agent.Client
	Run        func(ctx context.Context, name string, args ...string) error
	Now        time.Time
}

// promote restores the panel's database from the replica, puts the
// panel's secrets and their key in place and starts the panel. This
// server's own database, secrets and key are kept aside, never deleted,
// and put back when a step fails.
func promote(ctx context.Context, out io.Writer, p promotion) error {
	if info, err := os.Stat(p.Replica); err != nil || !info.IsDir() {
		return fmt.Errorf("there is no replica of the panel's database in %s; promote the server that keeps the standby panel", p.Replica)
	}
	if info, err := os.Stat(p.Shipped); err != nil || !info.IsDir() {
		return fmt.Errorf("the panel's secrets never reached %s; promote the server that keeps the standby panel", p.Shipped)
	}
	if _, err := os.Stat(p.Litestream); err != nil {
		return fmt.Errorf("there is no Litestream at %s to restore with: %w", p.Litestream, err)
	}
	// Both keys are opened before anything changes: the panel's, which
	// the restored panel needs, and this server's own, which is kept.
	key, err := agent.UnsealCredential.Call(ctx, p.Agent, agent.CredentialInput{Name: cluster.KeyCredential}, agent.CallOptions{})
	if err != nil {
		return fmt.Errorf("the key the panel's secrets are encrypted with can't be opened from the credential %s: %w", cluster.KeyCredential, err)
	}
	var own []byte
	if v, err := agent.UnsealCredential.Call(ctx, p.Agent, agent.CredentialInput{Name: system.SecretsCredential}, agent.CallOptions{}); err == nil {
		own = v.Value
	} else if !agent.ErrNotFound.Is(err) {
		return fmt.Errorf("this server's own panel key can't be opened to keep it aside: %w; if this server's own panel secrets are lost for good, "+
			"remove %s and promote again", err, filepath.Join(system.CredstoreDir, system.SecretsCredential))
	}
	stamp := p.Now.UTC().Format("20060102T150405Z")
	aside := func(name string) string { return name + ".before-promote-" + stamp }

	fmt.Fprintln(out, "Stopping this server's panel.")
	if err := p.Run(ctx, systemctl, "stop", system.PanelUnit); err != nil {
		return err
	}
	var undo []func()
	failed := func(err error) error {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
		return fmt.Errorf("%w; this server's own panel database, secrets and key are back in place, start its panel again with systemctl start %s", err, system.PanelUnit)
	}

	if _, err := os.Stat(p.Database); err == nil {
		kept := aside(p.Database)
		if err := renameDatabase(p.Database, kept); err != nil {
			return failed(err)
		}
		undo = append(undo, func() {
			_ = removeDatabase(p.Database)
			_ = renameDatabase(kept, p.Database)
		})
		fmt.Fprintf(out, "Kept this server's own panel database as %s.\n", kept)
	}
	fmt.Fprintln(out, "Restoring the panel's database from the replica.")
	if err := p.Run(ctx, p.Litestream, "restore", "-o", p.Database, "file://"+p.Replica); err != nil {
		return failed(fmt.Errorf("restoring the panel's database: %w", err))
	}
	// The panel runs as its own user, which owns the directory the database
	// and the secrets are in.
	if err := chownLike(p.Database, filepath.Dir(p.Database)); err != nil {
		return failed(err)
	}

	for _, f := range []string{p.Secrets, p.KeyFile} {
		if _, err := os.Lstat(f); err != nil {
			continue
		}
		kept := aside(f)
		if err := os.Rename(f, kept); err != nil {
			return failed(err)
		}
		undo = append(undo, func() {
			_ = os.RemoveAll(f)
			_ = os.Rename(kept, f)
		})
		fmt.Fprintf(out, "Kept this server's own %s as %s.\n", filepath.Base(f), kept)
	}
	fmt.Fprintln(out, "Putting the panel's secrets in place.")
	undo = append(undo, func() { _ = os.RemoveAll(p.Secrets) })
	if err := copySecrets(p.Shipped, p.Secrets); err != nil {
		return failed(fmt.Errorf("copying the panel's secrets: %w", err))
	}

	// The panel opens its secrets with the key sealed under the name its
	// service imports, so the panel's key takes that name, and this
	// server's own goes under another.
	quiet := context.WithoutCancel(ctx)
	if own != nil {
		name := strings.ToLower(aside(system.SecretsCredential))
		name = strings.NewReplacer(".", "-").Replace(name)
		if _, err := agent.SealCredential.Call(ctx, p.Agent, agent.SealCredentialInput{Name: name, Value: own}, agent.CallOptions{}); err != nil {
			return failed(fmt.Errorf("keeping this server's own panel key aside: %w", err))
		}
		fmt.Fprintf(out, "Kept this server's own panel key as the credential %s.\n", name)
	}
	undo = append(undo, func() {
		_, _ = agent.RemoveCredential.Call(quiet, p.Agent, agent.CredentialInput{Name: system.SecretsCredential}, agent.CallOptions{})
		if own != nil {
			_, _ = agent.SealCredential.Call(quiet, p.Agent, agent.SealCredentialInput{Name: system.SecretsCredential, Value: own}, agent.CallOptions{})
		}
	})
	if _, err := agent.RemoveCredential.Call(ctx, p.Agent, agent.CredentialInput{Name: system.SecretsCredential}, agent.CallOptions{}); err != nil {
		return failed(fmt.Errorf("making way for the panel's key: %w", err))
	}
	if _, err := agent.SealCredential.Call(ctx, p.Agent, agent.SealCredentialInput{Name: system.SecretsCredential, Value: key.Value}, agent.CallOptions{}); err != nil {
		return failed(fmt.Errorf("sealing the panel's key: %w", err))
	}
	// The standby panel the restored database lists names this server;
	// the panel stops shipping to it once it reads this.
	undo = append(undo, func() { _ = os.Remove(p.Promoted) })
	if err := os.WriteFile(p.Promoted, []byte(p.Now.UTC().Format(time.RFC3339)+"\n"), 0o600); err != nil {
		return failed(fmt.Errorf("noting the promotion for the panel: %w", err))
	}
	if err := chownLike(p.Promoted, filepath.Dir(p.Promoted)); err != nil {
		return failed(err)
	}

	fmt.Fprintln(out, "Starting the panel.")
	if err := p.Run(ctx, systemctl, "start", system.PanelUnit); err != nil {
		return err
	}
	fmt.Fprintln(out, "This server is the panel now. Point the panel's name at this server's address, "+
		"then remove the standby panel it lists, which named this server, and set up a new one on another server.")
	return nil
}

// copySecrets copies the shipped secrets to where the panel keeps its
// own, readable only by the panel's user, who owns the directory they go
// in.
func copySecrets(from, to string) error {
	owner, err := os.Stat(filepath.Dir(to))
	if err != nil {
		return err
	}
	uid, gid := -1, -1
	if st, ok := owner.Sys().(*syscall.Stat_t); ok {
		uid, gid = int(st.Uid), int(st.Gid)
	}
	return filepath.WalkDir(from, func(src string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, src)
		if err != nil {
			return err
		}
		dst := filepath.Join(to, rel)
		switch {
		case d.IsDir():
			if err := os.Mkdir(dst, 0o700); err != nil {
				return err
			}
		case d.Type().IsRegular():
			data, err := os.ReadFile(src)
			if err != nil {
				return err
			}
			if err := os.WriteFile(dst, data, 0o600); err != nil {
				return err
			}
		default:
			// The panel writes only directories and files there.
			return nil
		}
		return os.Lchown(dst, uid, gid)
	})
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

// removeDatabase removes an SQLite database and the files beside it.
func removeDatabase(name string) error {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(name + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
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

// systemctl is where Debian keeps systemd's control program; programs run
// from fixed paths, never looked up.
const systemctl = "/usr/bin/systemctl"

// restoreTimeout bounds restoring the panel's database from the replica,
// which takes as long as the database is big.
const restoreTimeout = time.Hour

// runProgram runs a program through the system package's runner, the one
// the agent's operations run programs with: a fixed path, an argument
// vector, a fixed environment and a time limit, with what it wrote on
// failure in the error. Promoting runs from the command line, as root,
// while the panel that would ask the agent is stopped.
func runProgram(ctx context.Context, name string, args ...string) error {
	_, err := (&linux.OSRunner{}).Run(ctx, system.Command{Path: name, Args: args, Timeout: restoreTimeout})
	if err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(name), err)
	}
	return nil
}
