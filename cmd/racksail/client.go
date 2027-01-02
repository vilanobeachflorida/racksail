package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/cli"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/updates"
)

// ClientOptions are the settings shared by commands that call a server's
// API: the profile, the panel's address and how to trust it, the output
// format and --dry-run. The token comes from a profile or RACKSAIL_TOKEN,
// so it never ends up in shell history.
type ClientOptions = cli.Options

// clientCommands builds the hand-written commands that call the API; each
// gets the shared client flags. The commands for the API's operations are
// built from its document by addAPICommands.
var clientCommands = []func(opts *ClientOptions) *cobra.Command{newStatusCommand}

func addClientFlags(cmd *cobra.Command, opts *ClientOptions) { cli.AddFlags(cmd, opts) }

// addAPICommands adds a command for every operation of the panel's API
// that API tokens may use, built from the binary's own API document, and
// the commands that sign in and keep profiles.
func addAPICommands(root *cobra.Command, opts *ClientOptions) error {
	return cli.AddCommands(root, cli.Config{
		Document: func() ([]byte, error) {
			// Modules must not use their services while registering
			// operations, so empty services are enough here.
			return api.New(api.Options{Modules: modules.Default(), Services: &modules.Services{}, Documented: true}).OpenAPI()
		},
		Kind: func(name string) (*store.KindInfo, bool) {
			k, ok := store.Kinds().Get(name)
			if !ok {
				return nil, false
			}
			return k.Info(), true
		},
		Owner: func(level store.ScopeLevel) (*store.KindInfo, bool) {
			k, ok := store.Kinds().OwnerKind(level)
			if !ok {
				return nil, false
			}
			return k.Info(), true
		},
		Module: func(id string) (string, bool) {
			m, ok := modules.Default().Get(id)
			if !ok {
				return "", false
			}
			return m.Manifest().Name, true
		},
		Options: opts,
		Group:   groupClient,
	})
}

func newStatusCommand(opts *ClientOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show whether a server is healthy and which version it runs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := opts.Connect()
			if err != nil {
				return err
			}
			st, err := readStatus(cmd.Context(), c, localRequests)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			switch {
			case opts.Output != "table":
				raw, err := json.Marshal(struct {
					Server string `json:"server"`
					panelStatus
				}{c.Server, st})
				if err != nil {
					return err
				}
				if err := cli.Write(out, raw, opts.Output); err != nil {
					return err
				}
			case st.Version != nil:
				fmt.Fprintf(out, "%s: racksail %s (%s), %s\n", c.Server, st.Version.Version, st.Version.Channel, st.Health.Status)
				writeChecks(out, st.Health.Checks)
			default:
				fmt.Fprintf(out, "%s: %s\n", c.Server, st.Health.Status)
				more := "cli.status.sign_in"
				if c.Local {
					more = "cli.status.sign_in_or_root"
				}
				fmt.Fprintln(cmd.ErrOrStderr(), cli.Say(more, "env", cli.TokenEnv))
			}
			if st.Health.Status != "ok" {
				return exitError{code: 2}
			}
			return nil
		},
	}
}

// panelStatus is how a panel is, and which version it runs when it says so.
type panelStatus struct {
	Health  api.HealthReport   `json:"health"`
	Version *updates.BuildInfo `json:"version,omitempty"`
}

// readStatus asks a panel how it is. Strangers hear only whether it works,
// so without a token, root on the panel's own server asks as the server's
// console does, through requests. Nobody else learns more that way.
func readStatus(ctx context.Context, c *cli.Client, requests func() (installer.Requests, error)) (panelStatus, error) {
	health, err := readHealth(ctx, c)
	if err != nil {
		return panelStatus{}, err
	}
	version := &updates.BuildInfo{}
	code, err := c.Get(ctx, api.Prefix+"/version", version)
	switch {
	case err == nil:
		return panelStatus{Health: health, Version: version}, nil
	case code != http.StatusUnauthorized || c.SignsIn():
		return panelStatus{}, err
	case c.Local:
		if st, err := askStatus(ctx, requests); err == nil {
			return st, nil
		}
	}
	return panelStatus{Health: health}, nil
}

// statusWait is how long root waits for the panel to say how it is. It has
// just answered a request, and its checks take a few seconds at most.
const statusWait = 15 * time.Second

// askStatus asks the panel of this server how it is, which takes root.
func askStatus(ctx context.Context, requests func() (installer.Requests, error)) (panelStatus, error) {
	var st panelStatus
	reqs, err := requests()
	if err != nil {
		return st, err
	}
	ctx, cancel := context.WithTimeout(ctx, statusWait)
	defer cancel()
	resp, err := reqs.Ask(ctx, installer.ConsoleRequest{Action: installer.RequestStatus, By: shellLogin(os.Getenv)})
	if err != nil {
		return st, err
	}
	err = json.Unmarshal(resp.Status, &st)
	return st, err
}

// localRequests is where root on this server leaves the panel requests.
func localRequests() (installer.Requests, error) {
	cfg, err := loadConfig(system.ConfigFile)
	return installer.Requests{Dir: filepath.Join(cfg.Paths.State, installer.RequestsDir)}, err
}

// readHealth asks a panel for its health. A panel whose checks don't all
// pass answers 503 with the same report, which says what fails rather than
// being an error of its own.
func readHealth(ctx context.Context, c *cli.Client) (api.HealthReport, error) {
	var health api.HealthReport
	resp, err := c.Do(ctx, cli.Request{Method: http.MethodGet, Path: api.Prefix + "/health", Answers: []int{http.StatusServiceUnavailable}})
	if err != nil {
		return health, err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&health); err != nil || health.Status == "" {
		return health, cli.Error("cli.status.no_health", "server", c.Server, "status", resp.Status)
	}
	return health, nil
}

// writeChecks lists health checks one to a line, their states lined up
// after the longest name, such as a module's checks named
// <module id>.<check>.
func writeChecks(w io.Writer, checks []api.Check) {
	width := 0
	for _, check := range checks {
		width = max(width, utf8.RuneCountInString(check.Name))
	}
	for _, check := range checks {
		line := "  " + check.Name + strings.Repeat(" ", width-utf8.RuneCountInString(check.Name)) + " " + check.Status
		if check.Message != "" {
			line += ": " + check.Message
		}
		fmt.Fprintln(w, line)
	}
}
