package render

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
)

// Cyrus IMAP's configuration: imapd.conf, with every mailbox named by its
// full address and passwords checked by the mail service, and cyrus.conf,
// the services Cyrus's master runs, among them IMAP and ManageSieve on
// loopback without TLS for the mail tool and webmail.

// JMAPListen is where Cyrus serves JMAP, which the edge publishes.
const JMAPListen = "127.0.0.1:8008"

// CyrusUser is the user Cyrus runs as, and sends mail as.
const CyrusUser = "cyrus"

// Sendmail is the local mail command Cyrus sends filters' and
// autoresponders' mail with, which Rspamd knows by Cyrus's user.
const Sendmail = "/usr/sbin/sendmail"

// IMAPDDoc is imapd.conf as a document.
func IMAPDDoc(s Server) Patched {
	doc := Patched{
		"configdirectory":   CyrusMeta,
		"defaultpartition":  "default",
		"partition-default": CyrusSpool,
		"sievedir":          SieveDir,
		"servername":        s.Hostname,
		"defaultdomain":     s.Hostname,
		"virtdomains":       "userid",
		"unixhierarchysep":  true,
		"altnamespace":      true,
		"hashimapspool":     false,
		"fulldirhash":       false,
		"admins":            mailauth.AdminUser,
		"proxyservers":      mailauth.AdminUser,
		"allowusermoves":    true,
		"allowplaintext":    false,
		// Loopback only: the tool and webmail sign in without TLS there.
		"imaplocal_allowplaintext":  true,
		"sievelocal_allowplaintext": true,
		"httplocal_allowplaintext":  true,

		"sasl_pwcheck_method": "saslauthd",
		"sasl_saslauthd_path": mailauth.SocketPath(mailauth.SocketCyrusSASL),
		// The loopback services' sign-ins are checked on a socket of
		// their own, where the administrator alone signs in. JMAP isn't
		// one of them: the edge publishes it.
		"imaplocal_sasl_saslauthd_path":  mailauth.SocketPath(mailauth.SocketCyrusLocalSASL),
		"sievelocal_sasl_saslauthd_path": mailauth.SocketPath(mailauth.SocketCyrusLocalSASL),
		"sasl_mech_list":                 "PLAIN LOGIN",
		"sasl_minimum_layer":             0,
		"tls_server_cert":                s.Chain,
		"tls_server_key":                 s.Key,
		"tls_versions":                   "tls1_2 tls1_3",
		"tls_prefer_server_ciphers":      true,

		"lmtp_downcase_rcpt":           true,
		"lmtp_fuzzy_mailbox_match":     true,
		"lmtp_over_quota_perm_failure": false,
		"quotawarn":                    90,
		"delete_mode":                  "immediate",
		"expunge_mode":                 "delayed",
		"specialusealways":             true,
		"duplicatesuppression":         true,

		"sieve_maxscriptsize": 64,
		"sieve_maxscripts":    20,
		"sieve_extensions": "fileinto reject vacation vacation-seconds imap4flags notify envelope relational " +
			"regex subaddress copy date index variables body include mailbox",
		"sievenotifier": "mailto",
		"sendmail":      Sendmail,

		"conversations":    true,
		"conversations_db": "twoskip",
		"syslog_prefix":    "cyrus",
	}
	if s.JMAP {
		doc["httpmodules"] = "jmap"
		doc["httpallowcompress"] = true
		doc["jmap_nonstandard_extensions"] = false
	}
	return doc
}

var cyrusKeyPattern = regexp.MustCompile(`^[a-z0-9_-]{1,100}$`)

// CheckIMAPD checks imapd.conf as a hook left it.
func CheckIMAPD(doc Patched) error {
	var errs []error
	for _, k := range sortedKeys(doc) {
		if !cyrusKeyPattern.MatchString(k) {
			errs = append(errs, fmt.Errorf("%q isn't a Cyrus setting", k))
			continue
		}
		if err := CheckLine(k, scalar(doc[k])); err != nil {
			errs = append(errs, err)
		}
	}
	for _, k := range []string{"admins", "sasl_pwcheck_method", "sasl_saslauthd_path"} {
		if _, ok := doc[k]; !ok {
			errs = append(errs, fmt.Errorf("imapd.conf needs %s", k))
		}
	}
	return errors.Join(errs...)
}

// WriteIMAPD writes imapd.conf.
func WriteIMAPD(doc Patched) []byte {
	var b strings.Builder
	b.WriteString(patchableHeader("#"))
	for _, k := range sortedKeys(doc) {
		fmt.Fprintf(&b, "%s: %s\n", k, oneLine(scalar(doc[k])))
	}
	return []byte(b.String())
}

// CyrusService is a service of cyrus.conf.
type CyrusService struct {
	Cmd      string
	Listen   string
	Prefork  int
	MaxChild int
}

// CyrusDoc is cyrus.conf as a document: the services and events of Cyrus's
// master.
func CyrusDoc(s Server) Patched {
	services := map[string]CyrusService{
		"imap":       {Cmd: "imapd", Listen: "imap", MaxChild: 200},
		"imaps":      {Cmd: "imapd -s", Listen: "imaps", MaxChild: 200},
		"imaplocal":  {Cmd: "imapd", Listen: mailauth.LocalIMAP, Prefork: 1, MaxChild: 50},
		"sieve":      {Cmd: "timsieved", Listen: "sieve", MaxChild: 50},
		"sievelocal": {Cmd: "timsieved", Listen: mailauth.LocalSieve, MaxChild: 20},
		"lmtpunix":   {Cmd: "lmtpd", Listen: CyrusLMTP, Prefork: 1, MaxChild: 20},
	}
	if s.POP3 {
		services["pop3"] = CyrusService{Cmd: "pop3d", Listen: "pop3", MaxChild: 100}
		services["pop3s"] = CyrusService{Cmd: "pop3d -s", Listen: "pop3s", MaxChild: 100}
	}
	if s.JMAP {
		services["httplocal"] = CyrusService{Cmd: "httpd", Listen: JMAPListen, MaxChild: 100}
	}
	svc := Patched{}
	for name, c := range services {
		svc[name] = Patched{"cmd": c.Cmd, "listen": c.Listen, "prefork": c.Prefork, "maxchild": c.MaxChild}
	}
	return Patched{
		"start":    Patched{"recover": Patched{"cmd": "ctl_cyrusdb -r"}},
		"services": svc,
		"events": Patched{
			"checkpoint":   Patched{"cmd": "ctl_cyrusdb -c", "period": 30},
			"delprune":     Patched{"cmd": "cyr_expire -E 3", "at": "0400"},
			"expungeprune": Patched{"cmd": "cyr_expire -E 4 -X 28", "at": "0445"},
			"tlsprune":     Patched{"cmd": "tls_prune", "at": "0400"},
		},
		"daemon": Patched{"idled": Patched{"cmd": "idled"}},
	}
}

var cyrusNamePattern = regexp.MustCompile(`^[a-z][a-z0-9]{0,30}$`)

// CheckCyrus checks cyrus.conf as a hook left it: names, and commands of
// Cyrus's own programs.
func CheckCyrus(doc Patched) error {
	var errs []error
	for _, section := range []string{"start", "services", "events", "daemon"} {
		entries, _ := doc[section].(map[string]any)
		for _, name := range sortedKeys(entries) {
			e, ok := entries[name].(map[string]any)
			if !cyrusNamePattern.MatchString(name) || !ok {
				errs = append(errs, fmt.Errorf("%s: %q isn't a Cyrus entry", section, name))
				continue
			}
			cmd := scalar(e["cmd"])
			prog, _, _ := strings.Cut(cmd, " ")
			if !cyrusProgram.MatchString(prog) || strings.ContainsAny(cmd, "\"\r\n;|&$`") {
				errs = append(errs, fmt.Errorf("%s %s runs %q, which isn't one of Cyrus's programs", section, name, cmd))
			}
			for k, v := range e {
				if k == "cmd" {
					continue
				}
				if err := CheckLine(name+" "+k, scalar(v)); err != nil || strings.ContainsAny(scalar(v), "\" ") {
					errs = append(errs, fmt.Errorf("%s %s: %s=%q", section, name, k, scalar(v)))
				}
			}
		}
	}
	return errors.Join(errs...)
}

// cyrusProgram names programs Cyrus's master may run.
var cyrusProgram = regexp.MustCompile(`^(imapd|pop3d|lmtpd|timsieved|httpd|nntpd|fud|notifyd|idled|ctl_cyrusdb|cyr_expire|tls_prune|squatter|ctl_deliver|ctl_conversationsdb)$`)

// WriteCyrus writes cyrus.conf.
func WriteCyrus(doc Patched) []byte {
	var b strings.Builder
	b.WriteString(patchableHeader("#"))
	for _, section := range []string{"start", "services", "events", "daemon"} {
		entries, _ := doc[section].(map[string]any)
		fmt.Fprintf(&b, "%s {\n", strings.ToUpper(section))
		for _, name := range sortedKeys(entries) {
			e, _ := entries[name].(map[string]any)
			fmt.Fprintf(&b, "  %s cmd=\"%s\"", name, scalar(e["cmd"]))
			keys := sortedKeys(e)
			keys = slices.DeleteFunc(keys, func(k string) bool { return k == "cmd" })
			for _, k := range keys {
				v := scalar(e[k])
				if v == "" || v == "0" && k == "prefork" {
					continue
				}
				if k == "listen" {
					fmt.Fprintf(&b, " %s=\"%s\"", k, v)
					continue
				}
				fmt.Fprintf(&b, " %s=%s", k, v)
			}
			b.WriteString("\n")
		}
		b.WriteString("}\n\n")
	}
	return []byte(strings.TrimSuffix(b.String(), "\n"))
}
