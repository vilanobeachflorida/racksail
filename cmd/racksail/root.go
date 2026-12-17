package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"

	"github.com/spf13/cobra"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/cli"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/notify"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/updates"

	_ "github.com/vilanobeachflorida/racksail/modules/all"
	"github.com/vilanobeachflorida/racksail/modules/files/shellhost"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
)

// Command groups in the help output.
const (
	groupServer = "server"
	groupClient = "client"
	groupTools  = "tools"
)

// newRootCommand builds every command.
func newRootCommand() *cobra.Command { return buildRootCommand(true) }

// newRootCommandFor builds the commands the arguments may run. The roles
// that run Racksail have no use for the commands built from the API
// document, so they skip building them.
func newRootCommandFor(args []string) *cobra.Command {
	return buildRootCommand(len(args) == 0 || !slices.Contains(roles, args[0]))
}

// roles are the commands that run Racksail rather than call it. Safe mode
// and finishing an update are for when the panel can't help, so they must
// not depend on building the commands from the API either.
var roles = append(append([]string{"panel", "agent", "edge", "wake-proxy", "ups-event", "parity-run", "dev", "install", "console", "motd", "safe-mode", "update", "usb"}, mailauth.Roles...), shellhost.Roles...)

func buildRootCommand(withAPICommands bool) *cobra.Command {
	root := &cobra.Command{
		Use:   "racksail",
		Short: "Your server, your rules.",
		Long: "Racksail turns a Debian 13 server into a platform for websites, email, DNS, apps, file storage, " +
			"containers and virtual machines, managed from one web panel, this command and an API.",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddGroup(
		&cobra.Group{ID: groupServer, Title: "Run Racksail:"},
		&cobra.Group{ID: groupClient, Title: "Manage a server:"},
		&cobra.Group{ID: groupTools, Title: "Tools:"},
	)
	for _, cmd := range []*cobra.Command{newPanelCommand(), newAgentCommand(), newEdgeCommand(), newWakeProxyCommand(), newUPSEventCommand(), newParityRunCommand(), newDevCommand(), newInstallCommand(), newConsoleCommand(), newMotdCommand(), newSafeModeCommand(), newUpdateCommand(), newUSBCommand()} {
		cmd.GroupID = groupServer
		root.AddCommand(cmd)
	}
	// The mail service and the tool its operations run.
	for _, cmd := range mailauth.Commands() {
		cmd.GroupID = groupServer
		root.AddCommand(cmd)
	}
	// Accounts' shell hosts and the command SSH sign-ins join them with.
	for _, cmd := range shellhost.Commands() {
		cmd.GroupID = groupServer
		root.AddCommand(cmd)
	}
	opts := &ClientOptions{}
	for _, build := range clientCommands {
		cmd := build(opts)
		cmd.GroupID = groupClient
		addClientFlags(cmd, opts)
		root.AddCommand(cmd)
	}
	for _, cmd := range []*cobra.Command{newOpenAPICommand(), newVersionCommand(), newThemeCommand()} {
		cmd.GroupID = groupTools
		root.AddCommand(cmd)
	}
	// A binary whose registries have problems refuses to run, which the
	// commands that need them say; building from them could fail first.
	if withAPICommands && checkRegistries() == nil {
		if err := addAPICommands(root, opts); err != nil {
			root.PersistentPreRunE = func(*cobra.Command, []string) error {
				return fmt.Errorf("building the commands from the API: %w", err)
			}
		}
	}
	root.SetHelpCommandGroupID(groupTools)
	root.SetCompletionCommandGroupID(groupTools)
	return root
}

// checkRegistries reports problems found while packages registered error
// codes, operations, kinds, event types, notification channels and modules.
// A binary with such problems refuses to run.
func checkRegistries() error {
	return errors.Join(i18n.Err(), agent.Err(), store.Err(), events.Err(), notify.Err(), auth.Err(), api.ExtensionErr(),
		capabilities.Err(), modules.Default().Err())
}

// newLogger builds the logger for a role from its configuration. Lines
// logged with the context of an API request say which request they are
// about.
func newLogger(w io.Writer, c config.Log) *slog.Logger {
	var level slog.Level
	switch c.Level {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		level = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: level}
	if c.Format == "json" {
		return slog.New(requestIDs{slog.NewJSONHandler(w, opts)})
	}
	return slog.New(requestIDs{slog.NewTextHandler(w, opts)})
}

// useLogger builds a role's logger and makes it the default one, which the
// API's error mapping and the libraries the role uses log through, so every
// line follows [log] in racksail.toml.
func useLogger(w io.Writer, c config.Log) *slog.Logger {
	log := newLogger(w, c)
	slog.SetDefault(log)
	return log
}

// requestIDs adds the ID of the API request a line's context belongs to.
type requestIDs struct{ slog.Handler }

func (h requestIDs) Handle(ctx context.Context, r slog.Record) error {
	if id := events.RequestID(ctx); id != "" {
		r.AddAttrs(slog.String("request", id))
	}
	return h.Handler.Handle(ctx, r)
}

func (h requestIDs) WithAttrs(attrs []slog.Attr) slog.Handler {
	return requestIDs{h.Handler.WithAttrs(attrs)}
}

func (h requestIDs) WithGroup(name string) slog.Handler { return requestIDs{h.Handler.WithGroup(name)} }

// defaultLog is how roles that read no configuration log.
func defaultLog() config.Log { return config.Default().Log }

// A server whose racksail.toml names no update channel starts on the
// channel of the release it runs; this is set before anything reads the
// defaults.
func init() { config.BuildChannel = updates.Build().Channel }

// loadConfig reads the configuration file named by the --config flag.
func loadConfig(path string) (config.Config, error) {
	c, err := config.Load(path)
	if err != nil {
		return c, cli.Wrap(err, "cli.config.invalid", "file", path)
	}
	return c, nil
}

func addConfigFlag(cmd *cobra.Command, target *string) {
	cmd.Flags().StringVar(target, "config", system.ConfigFile, "path of racksail.toml")
}

// requireRoot refuses to continue unless running as root, for roles that
// change the machine; what is the message that names the role.
func requireRoot(what string) error {
	if os.Geteuid() != 0 {
		return cli.Error("cli.root.needed", "what", cli.Say(what))
	}
	return nil
}
