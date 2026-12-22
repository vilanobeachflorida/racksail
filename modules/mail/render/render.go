// Package render writes the mail server's configuration: Postfix, Cyrus
// IMAP, Rspamd, the units of the mail service and of webmail, Roundcube,
// Sieve scripts, client setup documents, MTA-STS policies and the DNS
// records a domain needs. Everything here is a pure function of its input,
// with golden files under testdata.
//
// Configuration other modules and add-ons may patch is first built as a
// structured document, offered to the system hooks of its point
// (system.postfix.main, system.postfix.master, system.cyrus.config and
// system.rspamd.config), then written out as the service reads it.
package render

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Where the configuration lives on the server.
const (
	// Generated is the mail module's part of Racksail's generated
	// configuration.
	Generated = "/etc/racksail/generated/mail"
	// PostfixDir is where Postfix reads main.cf and master.cf.
	PostfixDir = "/etc/postfix"
	// CyrusConf and IMAPDConf are where Cyrus reads its configuration.
	CyrusConf = "/etc/cyrus.conf"
	IMAPDConf = "/etc/imapd.conf"
	// RspamdLocal is where Rspamd reads local settings.
	RspamdLocal = "/etc/rspamd/local.d"
	// DKIMDir keeps the domains' signing keys, which only Rspamd reads.
	DKIMDir = Generated + "/dkim"
	// SASLDir holds Cyrus SASL's settings for Postfix.
	SASLDir = "/etc/postfix/sasl"
	// CyrusSpool is the partition mail is kept in, and CyrusMeta Cyrus's
	// own databases.
	CyrusSpool = "/var/spool/cyrus/mail"
	CyrusMeta  = "/var/lib/cyrus"
	// SieveDir keeps the mailboxes' Sieve scripts.
	SieveDir = "/var/spool/sieve"
	// SpoolDir holds the sockets Postfix hands mail to Cyrus and to Rspamd
	// through, each in a directory only its two ends reach: through the one
	// in LMTPDir, the server's accounts could hand mail to mailboxes past
	// the spam filter, and through the one in MilterDir, have Rspamd sign
	// what they say a mailbox sent.
	SpoolDir  = "/var/spool/racksail-mail"
	LMTPDir   = SpoolDir + "/lmtp"
	CyrusLMTP = LMTPDir + "/cyrus.sock"
	MilterDir = SpoolDir + "/milter"
	// OwnCertificate is the self-signed certificate the mail server makes,
	// used until the edge provides a trusted one, and OwnChain and OwnKey
	// are where it is installed.
	OwnCertificate = "mail-self-signed"
	OwnChain       = "/etc/racksail/certs/" + OwnCertificate + "/fullchain.pem"
	OwnKey         = "/etc/racksail/certs/" + OwnCertificate + "/privkey.pem"
	// RspamdController is where Rspamd's controller listens for learning,
	// for root and Rspamd alone.
	RspamdController = "/run/rspamd/racksail-controller.sock"
	// RspamdMilterSocket is where Postfix asks Rspamd about each message.
	// Debian runs Rspamd as its own user from the start, so it can't give
	// its socket to Postfix's group: MilterDir keeps everyone else out.
	RspamdMilterSocket = MilterDir + "/rspamd.sock"
	// RspamdMilter is RspamdMilterSocket as Postfix names a milter.
	RspamdMilter = "unix:" + RspamdMilterSocket
)

// Relay is a provider outgoing mail goes through.
type Relay struct {
	Host string
	Port int
}

// Next is the relay as Postfix names it.
func (r Relay) Next() string { return fmt.Sprintf("[%s]:%d", r.Host, r.Port) }

// Transport is an outgoing address of the server's that some domains'
// mail leaves from, as a Postfix transport of its own.
type Transport struct {
	// Name is the transport's name, such as smtp-mail1.
	Name    string
	Address string
	// HELO is the name the address's reverse DNS gives, which receivers
	// expect the server to greet them with.
	HELO string
}

// Spam is how incoming mail is filtered.
type Spam struct {
	JunkScore       float64
	QuarantineScore float64
	RejectScore     float64
	Greylisting     bool
	AllowList       []string
	BlockList       []string
}

// Server is everything the server-wide configuration depends on.
type Server struct {
	Hostname         string
	MessageSizeBytes int64
	// Chain and Key are the certificate Postfix and Cyrus present.
	Chain, Key string
	Relay      *Relay
	Transports []Transport
	POP3, JMAP bool
	Spam       Spam
	// LocalPerHour caps what an account's sites send through the local
	// mail command in an hour.
	LocalPerHour int
	// RecipientsPerMessage caps a message's recipients.
	RecipientsPerMessage int
	// Valkey is the socket of the Valkey Rspamd keeps its statistics in.
	Valkey string
	// OwnAddresses are the server's addresses, and the public ones NAT
	// maps them to, which port 25 refuses besides loopback.
	OwnAddresses []string
}

// Patched is configuration as a structured document: what system hooks
// patch, and what the writers below turn into files.
type Patched = map[string]any

// sortedKeys returns a map's keys in order.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// scalar writes a document's value as text.
func scalar(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case bool:
		if x {
			return "yes"
		}
		return "no"
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case []string:
		return strings.Join(x, ", ")
	case []any:
		parts := make([]string, len(x))
		for i, p := range x {
			parts[i] = scalar(p)
		}
		return strings.Join(parts, ", ")
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}

// header starts every generated file.
func header(comment string) string {
	return comment + " Generated by Racksail's mail module; changes here are replaced.\n"
}

// patchableHeader starts the files other modules and add-ons patch
// through the system hooks of their points: Postfix's, Cyrus's and
// Rspamd's settings.
func patchableHeader(comment string) string {
	return header(comment) + comment + " Patch it through the system hooks of its point instead.\n"
}

// oneLine keeps a value on one line, as configuration lines need.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
