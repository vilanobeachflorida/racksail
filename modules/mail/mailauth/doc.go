// Package mailauth is Racksail's mail service and mail tool, both run from
// the racksail binary on the mail server.
//
// The service, racksail mail-auth serve, runs as racksail-mail beside
// Postfix and Cyrus IMAP and answers them over Unix sockets systemd hands
// it:
//
//   - saslauthd's protocol, so Postfix's SMTP AUTH and Cyrus IMAP check
//     passwords against the hashes Racksail keeps, its own and those
//     imported from other servers, app passwords and webmail sign-in
//     tokens, and Postfix those Cyrus signs in with on the port it sends
//     its mailboxes' mail through;
//   - Postfix socketmap lookups for the mail domains, mailboxes, aliases,
//     catch-alls, sender ownership, outbound addresses, relays and sender
//     rewriting (SRS) for forwarded mail;
//   - Postfix's policy delegation, which holds mailboxes and accounts to
//     their sending rates, what Cyrus sends among it, and names for Rspamd
//     the mailbox Cyrus sends each message for;
//   - LMTP for the address DMARC and TLS reports are sent to, which keeps
//     the reports for the panel to collect.
//
// It reads what the panel's reconcilers write under its data directory,
// one small JSON file per domain, mailbox, app password, alias and
// account, so it keeps working while the panel is down and a change to one
// mailbox never rewrites anything else.
//
// The tool, racksail mail-tool, is what the mail module's agent operations
// run to talk to Cyrus IMAP as its administrator: making and removing
// mailboxes, setting quotas, reading usage, keeping Sieve scripts through
// ManageSieve, and copying mail in from Maildir folders or another IMAP
// server.
package mailauth
