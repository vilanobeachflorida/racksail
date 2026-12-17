package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/hooks/addons"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/installer/tui"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/linux"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/internal/updates"
)

// statusBackend reads the status of this server, or of a simulated one.
func statusBackend(cmd *cobra.Command, simulated bool) (*system.Backend, error) {
	if simulated {
		return sim.New(sim.Options{}).Backend(), nil
	}
	return linux.New(cmd.Context())
}

// consoleStatus is the status screen's content: the login message's, and
// the panel's one-time setup code while it has no admin, or the code of the
// page a server that waits for its data shows. Only the server's own screen
// shows either.
type consoleStatus struct {
	installer.ConsoleStatus
	Code string
	// Words are in the installed system's language.
	Words installer.Words
}

// gatherStatus reads the status through b. The console keeps one backend
// for as long as it runs: each linux backend holds its own system bus
// connections, and a new one per refresh would use up the bus's
// per-user connection limit within minutes.
func gatherStatus(cmd *cobra.Command, b *system.Backend, configPath string) (consoleStatus, error) {
	cfg, err := loadConfig(configPath)
	if err != nil {
		return consoleStatus{}, err
	}
	s := consoleStatus{
		ConsoleStatus: installer.GatherStatus(cmd.Context(), b, updates.Build().Version, cfg.Panel.Listen),
		Words:         installer.WordsFor(installer.SystemLocale(cmd.Context(), b)),
	}
	s.Code = s.ReadCode(cmd.Context(), b, cfg.Paths.State)
	return s, nil
}

// consoleScreen draws the status screen as text, for --once and terminals
// without a keyboard: the QR code of the panel's first address beside
// nothing else, so it stays large enough to scan, then the status as the
// login message shows it. code is whether the screen can draw the QR code.
func consoleScreen(s consoleStatus, code bool) string {
	w := s.Words
	var b strings.Builder
	b.WriteString(w.T("installer.header.console") + "\n\n")
	open, setup := "installer.console.open_url", "installer.console.setup_code_there"
	if s.Waiting != nil {
		open, setup = "installer.console.open_url_waiting", "installer.console.waiting_code"
	}
	if len(s.PanelURLs) > 0 {
		b.WriteString(w.T(open, "url", s.PanelURLs[0]) + "\n\n")
		if drawn, err := installer.QRCode(s.PanelURLs[0]); err == nil && code {
			b.WriteString(drawn)
			b.WriteString("\n")
		}
	}
	if s.Code != "" {
		b.WriteString(w.T(setup) + "\n\n    " + s.Code + "\n\n")
	}
	b.WriteString(s.Render(w))
	b.WriteString("\n" + w.T("installer.console.updates_itself") + "\n")
	return b.String()
}

// consoleMenu is the console's status screen and menu on this server, or
// on a simulated one.
func consoleMenu(b *system.Backend, configPath string) (*installer.Console, error) {
	cfg, err := loadConfig(configPath)
	if err != nil {
		return nil, err
	}
	// The console draws on the screen, so the operations' own logs, which
	// the panel's audit log covers, stay off it.
	client := agent.NewLocal(b, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return &installer.Console{
		Backend: b, Client: client, Runtime: client.Runtime(), StateDir: cfg.Paths.State, Version: updates.Build().Version, Listen: cfg.Panel.Listen,
		Requests: installer.Requests{Dir: filepath.Join(cfg.Paths.State, installer.RequestsDir)}, Cmdline: addons.ReadCmdline(),
	}, nil
}

// terminalOf is the file a command writes to, or nil when it writes
// elsewhere.
func terminalOf(out io.Writer) *os.File {
	f, _ := out.(*os.File)
	return f
}

func newConsoleCommand() *cobra.Command {
	var configPath string
	var once, simulated bool
	var every time.Duration
	cmd := &cobra.Command{
		Use:   "console",
		Short: "Show the server's status on its own screen, with a menu for its admins",
		Long: "Shows the panel's address with a QR code, the panel's setup code while it has no admin, and whether " +
			"Racksail's services run, updating on its own. Enter opens a menu for the server's admins, who sign in " +
			"with their Linux login and password: change the network with a way back, get a panel user a sign-in " +
			"link to choose a new password, open a shell, turn safe mode on, restart or shut down. What they do is " +
			"recorded in the panel's audit log. Installed servers run it on their first console in place of a login " +
			"prompt; the other consoles keep theirs. Without a terminal, or with --once, it writes the status as text.",
		Example: "  racksail console --once",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			// Installed servers run the console on their first screen for as
			// long as they run, so it gives back the memory it no longer
			// uses, as the services do.
			started := func(context.Context) {}
			if !once {
				started = startingUp()
			}
			b, err := statusBackend(cmd, simulated)
			if err != nil {
				return err
			}
			if !once && interactive(cmd) {
				con, err := consoleMenu(b, configPath)
				if err != nil {
					return err
				}
				// The console's drop-in follows updates, and a network
				// change an earlier console left waiting still goes back at
				// its deadline unless an admin keeps it.
				if err := con.Start(cmd.Context()); err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "racksail console: %v\n", err)
				}
				opts := tui.ConsoleOptions{
					Version: updates.Build().Version, Palette: theme.Default().Console, Depth: theme.DetectColorDepth(os.Getenv), Every: every,
					Locale: installer.SystemLocale(cmd.Context(), b), Screen: terminalOf(out),
				}
				started(cmd.Context())
				return tui.RunConsole(cmd.Context(), con, opts, tea.WithInput(cmd.InOrStdin()), tea.WithOutput(out))
			}
			started(cmd.Context())
			for {
				s, err := gatherStatus(cmd, b, configPath)
				if err != nil {
					return err
				}
				screen := consoleScreen(s, tui.CompleteFont(terminalOf(out)))
				if once {
					_, err := io.WriteString(out, screen)
					return err
				}
				// Clear the screen and draw from its top left corner.
				if _, err := io.WriteString(out, "\x1b[H\x1b[2J"+screen); err != nil {
					return err
				}
				select {
				case <-cmd.Context().Done():
					return nil
				case <-time.After(every):
				}
			}
		},
	}
	addConfigFlag(cmd, &configPath)
	cmd.Flags().BoolVar(&once, "once", false, "show the status once and exit")
	cmd.Flags().DurationVar(&every, "every", 5*time.Second, "how often the screen updates")
	cmd.Flags().BoolVar(&simulated, "sim", false, "show a simulated server's status")
	cmd.AddCommand(newConsoleResetCommand())
	return cmd
}

func newMotdCommand() *cobra.Command {
	var configPath string
	var simulated bool
	cmd := &cobra.Command{
		Use:   "motd",
		Short: "Show the server's status the way SSH logins do",
		Long: "Writes the panel's address and whether Racksail's services run beside the Racksail mark, and anything that needs attention. " +
			"Debian's pam_motd runs it at every SSH login, through /etc/update-motd.d/50-racksail, where the mark has no color.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			b, err := statusBackend(cmd, simulated)
			if err != nil {
				return err
			}
			s, err := gatherStatus(cmd, b, configPath)
			if err != nil {
				return err
			}
			// pam_motd runs it without a terminal, so the login message
			// draws the mark without color.
			_, err = io.WriteString(cmd.OutOrStdout(), "\n"+s.Motd(s.Words, theme.Default().Console, theme.DetectColorDepth(os.Getenv))+"\n")
			return err
		},
	}
	addConfigFlag(cmd, &configPath)
	cmd.Flags().BoolVar(&simulated, "sim", false, "show a simulated server's status")
	return cmd
}
