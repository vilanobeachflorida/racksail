package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/vilanobeachflorida/racksail/internal/cli"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/system/linux"
	"github.com/vilanobeachflorida/racksail/internal/updates"
)

// resetWait is how long asking the panel for a sign-in link from a shell
// waits for the answer. A running panel answers within moments, and a
// shell shows nothing meanwhile, so it waits less than the console's menu.
const resetWait = 30 * time.Second

// newConsoleResetCommand makes the console menu's sign-in link from a
// shell: for an admin away from the server's own screen, and for one the
// installer made with only SSH keys, who has no password yet for the menu
// or the panel.
func newConsoleResetCommand() *cobra.Command {
	var configPath string
	var removeTwoFactor bool
	cmd := &cobra.Command{
		Use:   "reset-password <username>",
		Short: "Make a panel user a sign-in link to choose a new password, as the menu does",
		Long: "Asks the panel for the sign-in link the console menu's Reset a panel password makes, and writes it with the " +
			"time it stops working. The link works once and lifts a lockout; --remove-two-factor also removes the user's " +
			"second sign-in steps. It takes root, as the menu takes one of the server's admins, and the panel's audit log " +
			"records it under the login that ran sudo. An admin the installer made with only SSH keys chooses their first " +
			"panel password with it.",
		Example: "  sudo racksail console reset-password admin",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadConfig(configPath)
			if err != nil {
				return err
			}
			// The panel answers with a link's path when it has no name of
			// its own; its addresses on this server make it whole.
			b, err := linux.New(cmd.Context())
			if err != nil {
				return err
			}
			con := &installer.Console{
				Backend: b, Version: updates.Build().Version, Listen: cfg.Panel.Listen,
				Requests: installer.Requests{Dir: filepath.Join(cfg.Paths.State, installer.RequestsDir)},
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), resetWait)
			defer cancel()
			return resetPanelPassword(ctx, cmd.OutOrStdout(), con, shellLogin(os.Getenv), args[0], removeTwoFactor)
		},
	}
	addConfigFlag(cmd, &configPath)
	cmd.Flags().BoolVar(&removeTwoFactor, "remove-two-factor", false, "also remove the user's second sign-in steps, such as an authenticator app and passkeys")
	return cmd
}

// resetPanelPassword asks the panel through con for a sign-in link for
// username, as the console's menu does, and writes it with the time it
// stops working.
func resetPanelPassword(ctx context.Context, out io.Writer, con *installer.Console, by, username string, removeTwoFactor bool) error {
	resp, err := con.ResetPanelPassword(ctx, by, username, removeTwoFactor)
	switch {
	case errors.Is(err, fs.ErrPermission):
		// Only root and the panel's own user may leave the panel requests.
		return cli.Error("cli.console.reset.not_root")
	case errors.Is(err, installer.ErrPanelSilent), errors.Is(err, fs.ErrNotExist):
		// A panel that never served the console's requests hasn't made
		// their directory.
		return cli.Error("cli.console.reset.silent")
	case err != nil:
		return err
	}
	said := cli.Say("cli.console.reset.link", "user", username, "expires", resp.ExpiresAt.Local().Format("2006-01-02 15:04 MST"))
	_, err = fmt.Fprintf(out, "%s\n\n  %s\n", said, resp.Link)
	return err
}

// shellLogin is who asks the panel for a link from a shell, for its audit
// log: the admin sudo runs the command for, or else whoever runs it.
func shellLogin(getenv func(string) string) string {
	if login := getenv("SUDO_USER"); login != "" {
		return login
	}
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return strconv.Itoa(os.Getuid())
}
