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
	"github.com/vilanobeachflorida/racksail/internal/cli"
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
				return cli.Error("cli.promote.not_linux")
			}
			if err := requireRoot("cli.root.promote"); err != nil {
				return err
			}
			if !yes {
				return cli.Error("cli.promote.confirm")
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

// agentUnits starts and stops units through the agent's operations.
type agentUnits struct{ agent agent.Client }

func (u agentUnits) Start(ctx context.Context, name string) error {
	_, err := agent.StartUnit.Call(ctx, u.agent, agent.UnitInput{Name: name}, agent.CallOptions{})
	return err
}

func (u agentUnits) Stop(ctx context.Context, name string) error {
	_, err := agent.StopUnit.Call(ctx, u.agent, agent.UnitInput{Name: name}, agent.CallOptions{})
	return err
}

func (u agentUnits) Status(ctx context.Context, name string) (system.UnitState, error) {
	return agent.UnitStatus.Call(ctx, u.agent, agent.UnitStatusInput{Name: name}, agent.CallOptions{})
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
		return cli.Error("cli.promote.no_replica", "dir", cluster.ReplicaDir)
	}
	if info, err := stat(cluster.SecretsDir); err != nil || !info.Exists || !info.Info.IsDir() {
		return cli.Error("cli.promote.no_secrets", "dir", cluster.SecretsDir)
	}
	version, err := cluster.InstalledLitestream(ctx, p.Agent)
	if err != nil {
		return err
	}
	// Both keys are opened before anything changes: the panel's, which
	// the restored panel needs, and this server's own, which is kept.
	key, err := agent.UnsealCredential.Call(ctx, p.Agent, agent.CredentialInput{Name: cluster.KeyCredential}, call)
	if err != nil {
		return cli.Wrap(err, "cli.promote.key", "credential", cluster.KeyCredential)
	}
	var own []byte
	if v, err := agent.UnsealCredential.Call(ctx, p.Agent, agent.CredentialInput{Name: system.SecretsCredential}, call); err == nil {
		own = v.Value
	} else if !agent.ErrNotFound.Is(err) {
		return cli.Wrap(err, "cli.promote.own_key", "file", filepath.Join(system.CredstoreDir, system.SecretsCredential))
	}
	state := cluster.PanelStateInput{State: p.State, Stamp: cluster.PromoteStamp(p.Now), Version: version}

	fmt.Fprintln(out, cli.Say("cli.promote.stopping"))
	units := agentUnits{p.Agent}
	if err := system.StopPanel(ctx, units); err != nil {
		// Some of what it runs by may have stopped.
		return cli.Wrap(errors.Join(err, system.StartPanel(ctx, units)), "cli.promote.stopping_failed")
	}
	quiet := context.WithoutCancel(ctx)
	var undo []func()
	failed := func(err error) error {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
		return cli.Wrap(err, "cli.promote.failed", "unit", system.PanelUnit)
	}

	// Keeping the panel aside changes nothing when it fails.
	kept, err := cluster.KeepPanelAside.Call(ctx, p.Agent, state, call)
	if err != nil {
		return failed(cli.Wrap(err, "cli.promote.keep_aside_failed"))
	}
	undo = append(undo, func() { _, _ = cluster.PutPanelBack.Call(quiet, p.Agent, state, call) })
	for _, f := range kept.Moved {
		fmt.Fprintln(out, cli.Say("cli.promote.kept", "file", filepath.Base(f)))
	}
	fmt.Fprintln(out, cli.Say("cli.promote.restoring"))
	if _, err := cluster.RestorePanelDatabase.Call(ctx, p.Agent, state, call); err != nil {
		return failed(err)
	}
	fmt.Fprintln(out, cli.Say("cli.promote.secrets"))
	if _, err := cluster.PlacePanelSecrets.Call(ctx, p.Agent, state, call); err != nil {
		return failed(cli.Wrap(err, "cli.promote.secrets_failed"))
	}

	// The panel opens its secrets with the key sealed under the name its
	// service imports, so the panel's key takes that name, and this
	// server's own goes under another.
	if own != nil {
		name := strings.ToLower(system.SecretsCredential + "-before-promote-" + state.Stamp)
		if _, err := agent.SealCredential.Call(ctx, p.Agent, agent.SealCredentialInput{Name: name, Value: own}, call); err != nil {
			return failed(cli.Wrap(err, "cli.promote.own_key_failed"))
		}
		fmt.Fprintln(out, cli.Say("cli.promote.own_key_kept", "credential", name))
	}
	undo = append(undo, func() {
		_, _ = agent.RemoveCredential.Call(quiet, p.Agent, agent.CredentialInput{Name: system.SecretsCredential}, call)
		if own != nil {
			_, _ = agent.SealCredential.Call(quiet, p.Agent, agent.SealCredentialInput{Name: system.SecretsCredential, Value: own}, call)
		}
	})
	if _, err := agent.RemoveCredential.Call(ctx, p.Agent, agent.CredentialInput{Name: system.SecretsCredential}, call); err != nil {
		return failed(cli.Wrap(err, "cli.promote.make_way_failed"))
	}
	if _, err := agent.SealCredential.Call(ctx, p.Agent, agent.SealCredentialInput{Name: system.SecretsCredential, Value: key.Value}, call); err != nil {
		return failed(cli.Wrap(err, "cli.promote.seal_failed"))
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
		return failed(cli.Wrap(err, "cli.promote.mark_failed"))
	}

	fmt.Fprintln(out, cli.Say("cli.promote.starting"))
	if err := system.StartPanel(ctx, units); err != nil {
		return cli.Wrap(err, "cli.promote.start_failed")
	}
	fmt.Fprintln(out, cli.Say("cli.promote.done"))
	return nil
}
