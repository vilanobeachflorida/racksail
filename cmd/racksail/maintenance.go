package main

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/cli"
	"github.com/vilanobeachflorida/racksail/internal/hooks/addons"
	"github.com/vilanobeachflorida/racksail/internal/system/linux"
	"github.com/vilanobeachflorida/racksail/internal/updates"
)

// newSafeModeCommand turns safe mode on and off from the server's console,
// where it helps most: when an add-on keeps the panel from working.
func newSafeModeCommand() *cobra.Command {
	var configPath string
	stateDir := func() (string, error) {
		cfg, err := loadConfig(configPath)
		if err != nil {
			return "", err
		}
		return cfg.Paths.State, nil
	}
	cmd := &cobra.Command{
		Use:   "safe-mode",
		Short: "Stop every add-on, or let them run again",
		Long: "Safe mode stops every add-on and keeps them out of every change, so a misbehaving add-on can't keep the panel from " +
			"working. The panel notices within a few seconds. Safe mode also comes on from the racksail.safe_mode boot option, and on " +
			"its own when an add-on keeps crashing as it starts.",
		Args: cobra.NoArgs,
	}
	addConfigFlag(cmd, &configPath)
	var reason string
	on := &cobra.Command{
		Use: "on", Short: "Turn safe mode on", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := stateDir()
			if err != nil {
				return err
			}
			path := addons.ConsoleFlag(dir)
			if err := addons.WriteFlag(path, reason, time.Now()); err != nil {
				return err
			}
			// The panel runs as racksail and reads the flag for its reason.
			if err := handToPanel(path, os.Geteuid(), user.Lookup, os.Chown); err != nil {
				return cli.Wrap(err, "cli.safe_mode.unreadable")
			}
			fmt.Fprintln(cmd.OutOrStdout(), cli.Say("cli.safe_mode.on"))
			return nil
		},
	}
	on.Flags().StringVar(&reason, "reason", "Turned on from the console.", "why, for the panel and the audit log")
	off := &cobra.Command{
		Use: "off", Short: "Turn safe mode off", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := stateDir()
			if err != nil {
				return err
			}
			sm := addons.OpenSafeMode(dir, addons.ReadCmdline())
			if err := sm.Leave(); err != nil {
				return err
			}
			if sm.Active() {
				fmt.Fprintln(cmd.OutOrStdout(), cli.Say("cli.safe_mode.boot_option", "option", addons.BootOption))
				return nil
			}
			fmt.Fprintln(cmd.OutOrStdout(), cli.Say("cli.safe_mode.off"))
			return nil
		},
	}
	status := &cobra.Command{
		Use: "status", Short: "Say whether safe mode is on, and why", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := stateDir()
			if err != nil {
				return err
			}
			st := addons.OpenSafeMode(dir, addons.ReadCmdline()).Status()
			out := cmd.OutOrStdout()
			if !st.Active {
				fmt.Fprintln(out, cli.Say("cli.safe_mode.status.off"))
				return nil
			}
			fmt.Fprintln(out, cli.Say("cli.safe_mode.status.on"))
			for _, s := range st.Sources {
				line := "  " + s.Kind
				if s.Reason != "" {
					line += ": " + s.Reason
				}
				if !s.Since.IsZero() {
					line += " " + cli.Say("cli.safe_mode.status.since", "time", s.Since.Local().Format(time.DateTime))
				}
				fmt.Fprintln(out, line)
			}
			return nil
		},
	}
	cmd.AddCommand(on, off, status)
	return cmd
}

// handToPanel gives a file root wrote in the panel's state to the panel's
// user, so the panel can read it. Run by anyone else, the file is already
// theirs; on a machine without the panel's user, as a developer's, there
// is no one to give it to.
func handToPanel(path string, euid int, lookup func(name string) (*user.User, error), chown func(path string, uid, gid int) error) error {
	if euid != 0 {
		return nil
	}
	u, err := lookup(updates.PanelUser)
	if errors.As(err, new(user.UnknownUserError)) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("looking up the %s user: %w", updates.PanelUser, err)
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return fmt.Errorf("the %s user's ID %q isn't a number", updates.PanelUser, u.Uid)
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return fmt.Errorf("the %s user's group ID %q isn't a number", updates.PanelUser, u.Gid)
	}
	return chown(path, uid, gid)
}

// newUpdateCommand holds what the agent runs around a self-update.
func newUpdateCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Finish or undo a self-update",
		Long:  "The panel installs updates itself. These commands are what the agent runs around an update; they're here for when the panel can't.",
		Args:  cobra.NoArgs,
	}
	var now bool
	guard := &cobra.Command{
		Use:   "guard",
		Short: "Roll back an update the new release didn't confirm",
		Long: "The agent runs this from the binary an update replaced, fifteen minutes after the update, as a transient systemd unit. " +
			"If the new release hasn't confirmed it works by then, it stops the panel, puts back the panel's database and the binary " +
			"from before, and starts Racksail again. --now does so at once, as a rollback from the panel does.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireRoot("cli.root.update_guard"); err != nil {
				return err
			}
			backend, err := linux.New(cmd.Context())
			if err != nil {
				return err
			}
			rolled, err := updates.Guard(cmd.Context(), backend, now)
			if err != nil {
				return err
			}
			if rolled {
				fmt.Fprintln(cmd.OutOrStdout(), cli.Say("cli.update.rolled_back", "file", updates.StateFile))
			} else {
				fmt.Fprintln(cmd.OutOrStdout(), cli.Say("cli.update.nothing"))
			}
			return nil
		},
	}
	guard.Flags().BoolVar(&now, "now", false, "roll back at once")
	reboot := &cobra.Command{
		Use:   "reboot",
		Short: "Restart the server once nothing is left half done",
		Long: "The agent has systemd run this at the time it was told to restart the server. While packages are being changed, a new release " +
			"or system image has yet to prove that it works, or the USB stick the server runs from isn't plugged in, it waits, for two hours at most.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireRoot("cli.root.update_reboot"); err != nil {
				return err
			}
			backend, err := linux.New(cmd.Context())
			if err != nil {
				return err
			}
			return agent.RebootWhenIdle(cmd.Context(), backend, 20*time.Second, 2*time.Hour)
		},
	}
	cmd.AddCommand(guard, reboot)
	return cmd
}
