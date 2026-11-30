package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"runtime"
	"strings"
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
		Long: "Run it on the server that keeps the standby panel once the panel's own server is lost. Through the agent's operations, run " +
			"in this command's own process, it stops this server's panel, keeps its database, secrets and key aside, restores the panel's " +
			"database from the replica Litestream kept here in " + cluster.ReplicaDir + ", puts the panel's secrets from " + cluster.SecretsDir +
			" and the key they are encrypted with in place, and starts the panel with them. Point the panel's name at this server afterwards, " +
			"so its users and the other servers' agents reach it.",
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
			backend, err := linux.New(cmd.Context())
			if err != nil {
				return err
			}
			// Each operation's log line would land between the steps the
			// person follows, so only what went wrong is shown.
			quiet := slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), &slog.HandlerOptions{Level: slog.LevelWarn}))
			return promote(cmd.Context(), cmd.OutOrStdout(), promotion{
				State: filepath.Clean(cfg.Paths.State), Agent: agent.NewLocal(backend, quiet), Now: time.Now(),
			})
		},
	}
	addConfigFlag(cmd, &configPath)
	cmd.Flags().BoolVar(&yes, "yes", false, "replace this server's panel database with the replica")
	return cmd
}

// promotion is what promoting works with: the panel's state directory, the
// agent that runs each step, in this process, and when it began.
type promotion struct {
	State string
	Agent agent.Client
	Now   time.Time
}

// promote restores the panel's database from the replica, puts the
// panel's secrets and their key in place and starts the panel, each step
// through one of the agent's operations. This server's own database,
// secrets and key are kept aside, never deleted, and put back when a step
// fails.
func promote(ctx context.Context, out io.Writer, p promotion) error {
	call := agent.CallOptions{}
	stat := func(path string) (agent.PathInfo, error) {
		return agent.StatPath.Call(ctx, p.Agent, agent.PathInput{Path: path}, call)
	}
	if info, err := stat(cluster.ReplicaDir); err != nil || !info.Exists || !info.Info.IsDir() {
		return fmt.Errorf("there is no replica of the panel's database in %s; promote the server that keeps the standby panel", cluster.ReplicaDir)
	}
	if info, err := stat(cluster.SecretsDir); err != nil || !info.Exists || !info.Info.IsDir() {
		return fmt.Errorf("the panel's secrets never reached %s; promote the server that keeps the standby panel", cluster.SecretsDir)
	}
	version, err := cluster.InstalledLitestream(ctx, p.Agent)
	if err != nil {
		return err
	}
	// Both keys are opened before anything changes: the panel's, which
	// the restored panel needs, and this server's own, which is kept.
	key, err := agent.UnsealCredential.Call(ctx, p.Agent, agent.CredentialInput{Name: cluster.KeyCredential}, call)
	if err != nil {
		return fmt.Errorf("the key the panel's secrets are encrypted with can't be opened from the credential %s: %w", cluster.KeyCredential, err)
	}
	var own []byte
	if v, err := agent.UnsealCredential.Call(ctx, p.Agent, agent.CredentialInput{Name: system.SecretsCredential}, call); err == nil {
		own = v.Value
	} else if !agent.ErrNotFound.Is(err) {
		return fmt.Errorf("this server's own panel key can't be opened to keep it aside: %w; if this server's own panel secrets are lost for good, "+
			"remove %s and promote again", err, filepath.Join(system.CredstoreDir, system.SecretsCredential))
	}
	state := cluster.PanelStateInput{State: p.State, Stamp: cluster.PromoteStamp(p.Now), Version: version}

	fmt.Fprintln(out, "Stopping this server's panel.")
	if _, err := agent.StopUnit.Call(ctx, p.Agent, agent.UnitInput{Name: system.PanelUnit}, call); err != nil {
		return fmt.Errorf("stopping this server's panel: %w", err)
	}
	quiet := context.WithoutCancel(ctx)
	var undo []func()
	failed := func(err error) error {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
		return fmt.Errorf("%w; this server's own panel database, secrets and key are back in place, start its panel again with systemctl start %s", err, system.PanelUnit)
	}

	// Keeping the panel aside changes nothing when it fails.
	kept, err := cluster.KeepPanelAside.Call(ctx, p.Agent, state, call)
	if err != nil {
		return failed(fmt.Errorf("keeping this server's own panel aside: %w", err))
	}
	undo = append(undo, func() { _, _ = cluster.PutPanelBack.Call(quiet, p.Agent, state, call) })
	for _, f := range kept.Moved {
		fmt.Fprintf(out, "Kept this server's own %s aside.\n", filepath.Base(f))
	}
	fmt.Fprintln(out, "Restoring the panel's database from the replica.")
	if _, err := cluster.RestorePanelDatabase.Call(ctx, p.Agent, state, call); err != nil {
		return failed(err)
	}
	fmt.Fprintln(out, "Putting the panel's secrets in place.")
	if _, err := cluster.PlacePanelSecrets.Call(ctx, p.Agent, state, call); err != nil {
		return failed(fmt.Errorf("copying the panel's secrets: %w", err))
	}

	// The panel opens its secrets with the key sealed under the name its
	// service imports, so the panel's key takes that name, and this
	// server's own goes under another.
	if own != nil {
		name := strings.ToLower(system.SecretsCredential + "-before-promote-" + state.Stamp)
		if _, err := agent.SealCredential.Call(ctx, p.Agent, agent.SealCredentialInput{Name: name, Value: own}, call); err != nil {
			return failed(fmt.Errorf("keeping this server's own panel key aside: %w", err))
		}
		fmt.Fprintf(out, "Kept this server's own panel key as the credential %s.\n", name)
	}
	undo = append(undo, func() {
		_, _ = agent.RemoveCredential.Call(quiet, p.Agent, agent.CredentialInput{Name: system.SecretsCredential}, call)
		if own != nil {
			_, _ = agent.SealCredential.Call(quiet, p.Agent, agent.SealCredentialInput{Name: system.SecretsCredential, Value: own}, call)
		}
	})
	if _, err := agent.RemoveCredential.Call(ctx, p.Agent, agent.CredentialInput{Name: system.SecretsCredential}, call); err != nil {
		return failed(fmt.Errorf("making way for the panel's key: %w", err))
	}
	if _, err := agent.SealCredential.Call(ctx, p.Agent, agent.SealCredentialInput{Name: system.SecretsCredential, Value: key.Value}, call); err != nil {
		return failed(fmt.Errorf("sealing the panel's key: %w", err))
	}
	// The standby panel the restored database lists names this server;
	// the panel stops shipping to it once it reads this.
	dir, err := stat(p.State)
	if err != nil {
		return failed(err)
	}
	marker := filepath.Join(p.State, cluster.PromotedFile)
	undo = append(undo, func() { _, _ = agent.RemovePath.Call(quiet, p.Agent, agent.RemovePathInput{Path: marker}, call) })
	if _, err := agent.WriteFile.Call(ctx, p.Agent, agent.WriteFileInput{
		Path: marker, Content: []byte(p.Now.UTC().Format(time.RFC3339) + "\n"), Mode: 0o600,
		Owner: system.Owner{User: dir.Info.Owner, Group: dir.Info.Group},
	}, call); err != nil {
		return failed(fmt.Errorf("noting the promotion for the panel: %w", err))
	}

	fmt.Fprintln(out, "Starting the panel.")
	if _, err := agent.StartUnit.Call(ctx, p.Agent, agent.UnitInput{Name: system.PanelUnit}, call); err != nil {
		return fmt.Errorf("starting the panel: %w", err)
	}
	fmt.Fprintln(out, "This server is the panel now. Point the panel's name at this server's address, "+
		"then remove the standby panel it lists, which named this server, and set up a new one on another server.")
	return nil
}
