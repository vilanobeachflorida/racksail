package shellhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/coreos/go-systemd/v22/activation"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Roles are the racksail commands that run accounts' shells rather than
// call the panel.
var Roles = []string{"shell"}

// Commands returns the racksail commands that run the shell hosts and
// join SSH sign-ins to them.
func Commands() []*cobra.Command {
	cmd := &cobra.Command{
		Use:   "shell",
		Short: "Run accounts' shells in their sandboxes",
		Long: "Runs the shells of accounts with shell access: the host systemd starts in an account's sandbox from its shell socket, and the " +
			"command the SSH server runs for a sign-in of the account's shell login, which joins it to the host. Neither is meant to be run by hand.",
		Args: cobra.NoArgs,
	}
	var account string
	var idle time.Duration
	host := &cobra.Command{
		Use:   "host",
		Short: "Serve an account's shells on the socket systemd passes",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if !system.ValidAccountSlug(account) {
				return fmt.Errorf("--account needs an account's short name, not %q", account)
			}
			listeners, err := activation.Listeners()
			if err != nil {
				return err
			}
			if len(listeners) != 1 || listeners[0] == nil {
				return errors.New("the shell host runs from its socket unit, which passes it one socket")
			}
			ctx, stop := signal.NotifyContext(c.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			log := slog.New(slog.NewTextHandler(os.Stderr, nil))
			return Serve(ctx, listeners[0], Options{Account: account, Home: system.AccountDir(account), Idle: idle, Log: log})
		},
	}
	host.Flags().StringVar(&account, "account", "", "the account whose shells it runs")
	host.Flags().DurationVar(&idle, "idle", DefaultIdle, "how long it waits for another shell once the last one ended")
	join := &cobra.Command{
		Use:   "join ACCOUNT",
		Short: "Join an SSH sign-in to an account's shell host",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if code := signIn(c.Context(), args[0], os.Getenv, os.Stdin, os.Stdout, os.Stderr); code != 0 {
				os.Exit(code)
			}
			return nil
		},
	}
	cmd.AddCommand(host, join)
	return []*cobra.Command{cmd}
}

// signIn is what the SSH server runs for a sign-in of an account's shell
// login. The process is guarded before anything else, since it runs as the
// account's user outside the sandbox from the moment it starts.
func signIn(ctx context.Context, slug string, getenv func(string) string, stdin *os.File, stdout, stderr io.Writer) int {
	if err := guardProcess(); err != nil {
		fmt.Fprintln(stderr, "racksail: the sign-in can't be kept from the account's programs:", err)
		return 1
	}
	s := JoinIO{
		Stdin: stdin, Stdout: stdout, Stderr: stderr,
		Command: getenv("SSH_ORIGINAL_COMMAND"), Term: getenv("TERM"), Lang: getenv("LANG"),
	}
	if term.IsTerminal(int(stdin.Fd())) {
		s.TTY = stdin
	}
	return Join(ctx, slug, s)
}
