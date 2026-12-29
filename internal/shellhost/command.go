package shellhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"os/user"
	"syscall"
	"time"

	"github.com/coreos/go-systemd/v22/activation"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Roles are the racksail commands that run accounts' shells and people's
// programs rather than call the panel.
var Roles = []string{"shell", "program"}

// Commands returns the racksail commands that run the shell hosts and
// join SSH sign-ins to them, and those that run the program hosts.
func Commands() []*cobra.Command {
	return []*cobra.Command{shellCommand(), programCommand()}
}

func shellCommand() *cobra.Command {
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
			ln, err := passedSocket()
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(c.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			log := slog.New(slog.NewTextHandler(os.Stderr, nil))
			return Serve(ctx, ln, Options{Account: account, Home: system.AccountDir(account), Idle: idle, Log: log})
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
	return cmd
}

// passedSocket is the socket systemd passes a host.
func passedSocket() (net.Listener, error) {
	listeners, err := activation.Listeners()
	if err != nil {
		return nil, err
	}
	if len(listeners) != 1 || listeners[0] == nil {
		return nil, errors.New("the host runs from its socket unit, which passes it one socket")
	}
	return listeners[0], nil
}

func programCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "program",
		Short: "Run people's programs in their sandboxes",
		Long: "Runs the programs people of the panel open in its terminal, each in a sandbox of the person's own: the host systemd starts from its " +
			"socket, and the command that joins the program to the panel's tools. Neither is meant to be run by hand.",
		Args: cobra.NoArgs,
	}
	var name, home string
	host := &cobra.Command{
		Use:   "host",
		Short: "Serve a person's program on the socket systemd passes",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			p, ok := programNamed(name)
			if !ok {
				return fmt.Errorf("--program needs a program Racksail runs, not %q", name)
			}
			me, err := user.Current()
			if err != nil {
				return err
			}
			if !system.ValidProgramUser(me.Username) {
				return fmt.Errorf("the host runs as a program's own user, not %s", me.Username)
			}
			racksail, err := os.Executable()
			if err != nil {
				return err
			}
			ln, err := passedSocket()
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(c.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			log := slog.New(slog.NewTextHandler(os.Stderr, nil))
			return ServeProgram(ctx, ln, ProgramOptions{Program: p, User: me.Username, Home: home, Racksail: racksail, Log: log})
		},
	}
	host.Flags().StringVar(&name, "program", "", "the program it runs")
	host.Flags().StringVar(&home, "home", "", "the person's directory, where the program keeps its files")
	var socket, session string
	tools := &cobra.Command{
		Use:   "tools",
		Short: "Join a program to the panel's tools",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			return joinTools(c.Context(), socket, session, os.Stdin, os.Stdout)
		},
	}
	tools.Flags().StringVar(&socket, "socket", DefaultToolsSocket, "where the program's host answers")
	tools.Flags().StringVar(&session, "session", "", "the terminal the program runs in")
	cmd.AddCommand(host, tools)
	return cmd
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
