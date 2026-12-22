package mailauth

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"github.com/spf13/cobra"
)

// Roles are the commands of the racksail binary this package adds, which
// run on the mail server rather than call the panel.
var Roles = []string{"mail-auth", "mail-tool", "sendmail"}

// Commands returns the racksail commands that run the service, the tool
// and Racksail's sendmail.
func Commands() []*cobra.Command {
	return []*cobra.Command{serviceCommand(), toolCommand(), sendmailCommand()}
}

func sendmailCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "sendmail [OPTION]... [RECIPIENT]...",
		Short: "Send a message from a site, as Postfix's sendmail does",
		Long: "Sends the message on stdin through the mail server, as the user who runs it, from inside a site's sandbox, " +
			"where Postfix's own sendmail can't run. It takes the options of Postfix's sendmail that send mail: -t, -i or " +
			"-oi, -f or -r, -F, and -bs for an SMTP session on stdin and stdout. Sites find it as sendmail on their path, " +
			"and PHP as its sendmail_path. It ends with 0 once Postfix took the message, and otherwise says why on stderr " +
			"and ends with sendmail's exit status, 75 for a message that can be tried again later.",
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			os.Exit(RunSendmail(cmd.Context(), args, os.Stdin, os.Stdout, os.Stderr))
			return nil
		},
	}
}

func serviceCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mail-auth",
		Short: "Run the mail service Postfix and Cyrus IMAP ask about mailboxes and passwords",
		Long: "Runs the mail service: saslauthd's protocol for Postfix's and Cyrus IMAP's sign-ins, Postfix's lookups and " +
			"sending limits, and the collector of DMARC and TLS reports. systemd starts it from its socket units, as " +
			"racksail-mail-auth.service; it isn't meant to be run by hand.",
		Args: cobra.NoArgs,
	}
	var data, state string
	serve := &cobra.Command{
		Use:   "serve",
		Short: "Answer on the sockets systemd passes",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			log := slog.New(slog.NewTextHandler(os.Stderr, nil))
			return Serve(ctx, Options{DataDir: data, StateDir: state, Log: log})
		},
	}
	serve.Flags().StringVar(&data, "data", DataDir, "the directory the panel writes mailboxes and settings to")
	serve.Flags().StringVar(&state, "state", StateDir, "the directory for counters and received reports")
	cmd.AddCommand(serve)
	return cmd
}

func toolCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "mail-tool VERB",
		Short: "Keep Cyrus IMAP's mailboxes, quotas and Sieve scripts, and copy mail in",
		Long: "Carries out one request of the mail module's agent operations against Cyrus IMAP on this server, as its " +
			"administrator: the request is JSON on stdin and the answer JSON on stdout. The verbs are " +
			fmt.Sprint(Verbs) + ".",
		Args:   cobra.ExactArgs(1),
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !slices.Contains(Verbs, args[0]) {
				return fmt.Errorf("the mail tool has no verb %q", args[0])
			}
			raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 512<<20))
			if err != nil {
				return err
			}
			var req ToolRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				return fmt.Errorf("reading the request: %w", err)
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			resp, err := (&Tool{}).Run(ctx, args[0], req)
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(resp)
		},
	}
}
