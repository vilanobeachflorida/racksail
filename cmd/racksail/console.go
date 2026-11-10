package main

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/linux"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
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
// the panel's one-time setup code while it has no admin, which only the
// server's own screen shows.
type consoleStatus struct {
	installer.ConsoleStatus
	SetupCode string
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
	s := consoleStatus{ConsoleStatus: installer.GatherStatus(cmd.Context(), b, updates.Build().Version, cfg.Panel.Listen)}
	if code, err := b.Files.ReadFile(cmd.Context(), filepath.Join(cfg.Paths.State, setupCodeFile), 256); err == nil {
		s.SetupCode = strings.TrimSpace(string(code))
	}
	return s, nil
}

// consoleScreen draws the status screen: the QR code of the panel's first
// address beside nothing else, so it stays large enough to scan, then the
// status as the login message shows it.
func consoleScreen(s consoleStatus) string {
	var b strings.Builder
	b.WriteString("Racksail\n\n")
	if len(s.PanelURLs) > 0 {
		fmt.Fprintf(&b, "Open %s in a browser to manage this server, or scan the code with your phone.\n\n", s.PanelURLs[0])
		if code, err := installer.QRCode(s.PanelURLs[0]); err == nil {
			b.WriteString(code)
			b.WriteString("\n")
		}
	}
	if s.SetupCode != "" {
		fmt.Fprintf(&b, "The panel has no admin yet. Create the first one there with this one-time setup code:\n\n    %s\n\n", s.SetupCode)
	}
	b.WriteString(s.Render())
	b.WriteString("\nThis screen updates on its own. Press Alt+F2 for a login prompt.\n")
	return b.String()
}

func newConsoleCommand() *cobra.Command {
	var configPath string
	var once, simulated bool
	var every time.Duration
	cmd := &cobra.Command{
		Use:   "console",
		Short: "Show the server's status on its own screen",
		Long: "Shows the panel's address with a QR code, whether Racksail's services run, and the server's " +
			"addresses, updating on its own. Installed servers run it on their first console in place of a " +
			"login prompt; it reads nothing from the keyboard, so it gives no way into the server.",
		Example: "  racksail console --once",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			b, err := statusBackend(cmd, simulated)
			if err != nil {
				return err
			}
			for {
				s, err := gatherStatus(cmd, b, configPath)
				if err != nil {
					return err
				}
				if once {
					_, err := io.WriteString(out, consoleScreen(s))
					return err
				}
				// Clear the screen and draw from its top left corner.
				if _, err := io.WriteString(out, "\x1b[H\x1b[2J"+consoleScreen(s)); err != nil {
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
	return cmd
}

func newMotdCommand() *cobra.Command {
	var configPath string
	var simulated bool
	cmd := &cobra.Command{
		Use:   "motd",
		Short: "Show the server's status the way SSH logins do",
		Long: "Writes the panel's address, whether Racksail's services run and anything that needs attention. " +
			"Debian's pam_motd runs it at every SSH login, through /etc/update-motd.d/50-racksail.",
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
			_, err = io.WriteString(cmd.OutOrStdout(), "\n"+s.Render()+"\n")
			return err
		},
	}
	addConfigFlag(cmd, &configPath)
	cmd.Flags().BoolVar(&simulated, "sim", false, "show a simulated server's status")
	return cmd
}
