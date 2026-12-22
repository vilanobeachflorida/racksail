package render

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
)

// Cyrus IMAP's configuration: imapd.conf, with every mailbox named by its
// full address and passwords checked by the mail service, and cyrus.conf,
// the services Cyrus's master runs, among them IMAP and ManageSieve on
// loopback without TLS for the mail tool and webmail.
//
// What Cyrus sends for its mailboxes, their filters' redirects and
// automatic replies and what mail apps submit over JMAP, goes to Postfix
// on CyrusSubmission, signed in as SieveSender or, for JMAP, JMAPSender,
// with the mailbox in each message's AUTH=. Sieve's notify isn't offered:
// only notifyd sends its messages, with the sendmail command, where no
// mailbox is known. A filter's rejection is LMTP's, never a message of
// Cyrus's own.

// JMAPListen is where Cyrus serves JMAP, which the edge publishes.
const JMAPListen = "127.0.0.1:8008"

// JMAPService is the cyrus.conf service that serves JMAP, whose settings
// imapd.conf names with its name before them.
const JMAPService = "httplocal"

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
		// Mail is kept by address, where MailboxDirs looks for it, rather
		// than by the mailbox's ID.
		"mailbox_legacy_dirs": true,
		"admins":              mailauth.AdminUser,
		"proxyservers":        mailauth.AdminUser,
		"allowusermoves":      true,
		"allowplaintext":      false,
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
		"sieve_extensions": "fileinto reject vacation vacation-seconds imap4flags envelope relational " +
			"regex subaddress copy date index variables body include mailbox",
		"sieve_use_lmtp_reject": true,
		"smtp_backend":          "host",
		"smtp_host":             CyrusSubmission,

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

var cyrusKeyPattern = lazyregexp.New(`^[a-z0-9_-]{1,100}$`)

// Settings that decide as whom Cyrus runs, which files its master writes
// as it starts, or which programs it runs. Debian builds Cyrus without
// libcap, so its master stays root until it has bound its services: it
// reads imapd.conf, writes its PID file and runs what cyrus.conf's START
// names as root, then becomes cyrus_user, which nothing checks isn't
// root. debug_command, annotation_callout and notify_external name
// programs Cyrus runs. None of them is the mail module's or a hook's to
// set, for Cyrus as a whole or for one service, as <service>_<setting>.
var cyrusRootSettings = []string{
	"cyrus_user", "cyrus_group", "master_pid_file", "master_ready_file", "debug_command", "annotation_callout", "notify_external",
}

// cyrusRootSetting reports whether a setting of imapd.conf is one of
// cyrusRootSettings, for Cyrus or for one of its services.
func cyrusRootSetting(name string) bool {
	return slices.ContainsFunc(cyrusRootSettings, func(s string) bool { return name == s || strings.HasSuffix(name, "_"+s) })
}

// CheckIMAPD checks imapd.conf as a hook left it, and as the agent takes
// it: no setting decides as whom Cyrus runs or names a program it runs,
// and how Cyrus sends its mailboxes' mail stays as the module writes it,
// for any of its services: through Postfix's port for Cyrus, signed in
// with the sign-ins the module adds after the hooks (WithCyrusSenders).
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
		switch {
		case k == "smtp_backend" || k == "smtp_host":
		case strings.Contains(k, "smtp_") || k == "sendmail" || strings.HasSuffix(k, "_sendmail"):
			errs = append(errs, fmt.Errorf("%s: how Cyrus sends its mailboxes' mail isn't a setting to patch", k))
		case cyrusRootSetting(k):
			errs = append(errs, fmt.Errorf("%s decides as whom Cyrus runs or what it runs, so it keeps Cyrus's default", k))
		}
	}
	for _, k := range []string{"admins", "sasl_pwcheck_method", "sasl_saslauthd_path"} {
		if _, ok := doc[k]; !ok {
			errs = append(errs, fmt.Errorf("imapd.conf needs %s", k))
		}
	}
	if scalar(doc["smtp_backend"]) != "host" || scalar(doc["smtp_host"]) != CyrusSubmission {
		errs = append(errs, errors.New("cyrus has to send its mailboxes' mail through Postfix's port for it"))
	}
	return errors.Join(errs...)
}

// WithCyrusSenders adds how Cyrus signs in to send to imapd.conf once the
// system hooks have patched it, so no hook sees the passwords: as
// SieveSender, and for JMAP's service as JMAPSender.
func WithCyrusSenders(doc Patched, sievePassword, jmapPassword string) Patched {
	out := maps.Clone(doc)
	out["smtp_auth_authname"] = mailauth.SieveSender
	out["smtp_auth_password"] = sievePassword
	out[JMAPService+"_smtp_auth_authname"] = mailauth.JMAPSender
	out[JMAPService+"_smtp_auth_password"] = jmapPassword
	return out
}

// IMAPDSettings is imapd.conf's document as its settings' values, as
// WriteIMAPD writes them.
func IMAPDSettings(doc Patched) map[string]string { return MainSettings(doc) }

// IMAPDOf is the document of imapd.conf's settings.
func IMAPDOf(settings map[string]string) Patched { return MainOf(settings) }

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
		services[JMAPService] = CyrusService{Cmd: "httpd", Listen: JMAPListen, MaxChild: 100}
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

var cyrusNamePattern = lazyregexp.New(`^[a-z][a-z0-9]{0,30}$`)

// CyrusSections are cyrus.conf's sections, in the order WriteCyrus writes
// them.
var CyrusSections = []string{"start", "services", "events", "daemon"}

// cyrusKeys are what each section's entries may set besides cmd, and the
// values each takes.
var cyrusKeys = map[string]map[string]*lazyregexp.Regexp{
	"start": {},
	"services": {
		"listen": nil, "proto": cyrusProto, "prefork": cyrusCount, "maxchild": cyrusCount, "maxfds": cyrusCount,
		"maxforkrate": cyrusCount, "babysit": cyrusSwitch,
	},
	"events": {"period": cyrusCount, "at": cyrusAt},
	"daemon": {"wait": cyrusSwitch},
}

var (
	cyrusProto  = lazyregexp.New(`^(tcp|tcp4|tcp6|udp|udp4|udp6)$`)
	cyrusCount  = lazyregexp.New(`^(-1|[0-9]{1,6})$`)
	cyrusSwitch = lazyregexp.New(`^(0|1|yes|no|true|false|on|off)$`)
	cyrusAt     = lazyregexp.New(`^([01][0-9]|2[0-3])[0-5][0-9]$`)
	// cyrusPort is where a service listens on the network: a port or a
	// service's name, after an address or * if it says one.
	cyrusPort = lazyregexp.New(`^((\*|[0-9.]{7,15}|\[[0-9a-fA-F:.]{2,45}\]|localhost):)?[a-z0-9][a-z0-9-]{0,31}$`)
	// cyrusArg is an argument of a Cyrus program's command: a flag or a
	// value, never a path.
	cyrusArg = lazyregexp.New(`^-?[A-Za-z0-9][A-Za-z0-9_.:=@+-]{0,99}$`)
)

// cyrusStart is all START may run. Cyrus's master runs what START names
// as root, before it becomes the cyrus user, so START only recovers
// Cyrus's databases, as Cyrus's own cyrus.conf does.
const cyrusStart = "ctl_cyrusdb -r"

// CheckCyrus checks cyrus.conf as a hook left it, and as the agent takes
// it: names, commands of Cyrus's own programs, which read no other
// imapd.conf, START recovering Cyrus's databases alone, the settings each
// section has, and services listening on the network or on a socket in
// the mail module's spool, since Cyrus's master removes and binds a
// service's socket as root.
func CheckCyrus(doc Patched) error {
	var errs []error
	for _, section := range sortedKeys(doc) {
		if !slices.Contains(CyrusSections, section) {
			errs = append(errs, fmt.Errorf("%q isn't a section of cyrus.conf", section))
		}
	}
	for _, section := range CyrusSections {
		entries, _ := doc[section].(map[string]any)
		for _, name := range sortedKeys(entries) {
			e, ok := entries[name].(map[string]any)
			if !cyrusNamePattern.MatchString(name) || !ok {
				errs = append(errs, fmt.Errorf("%s: %q isn't a Cyrus entry", section, name))
				continue
			}
			cmd := scalar(e["cmd"])
			if err := checkCyrusCommand(cmd); err != nil {
				errs = append(errs, fmt.Errorf("%s %s runs %q: %w", section, name, cmd, err))
			} else if section == "start" && cmd != cyrusStart {
				errs = append(errs, fmt.Errorf("start %s runs %q: Cyrus's master runs START as root, so it only recovers Cyrus's databases, %s", name, cmd, cyrusStart))
			}
			for _, k := range sortedKeys(e) {
				if k == "cmd" {
					continue
				}
				if err := checkCyrusValue(section, k, scalar(e[k])); err != nil {
					errs = append(errs, fmt.Errorf("%s %s: %w", section, name, err))
				}
			}
		}
	}
	return errors.Join(errs...)
}

// checkCyrusCommand refuses a command that isn't one of Cyrus's programs
// with arguments of its own: no path, no shell, and no -C, which would
// have it read another imapd.conf than the one the agent checked.
func checkCyrusCommand(cmd string) error {
	args := strings.Split(cmd, " ")
	if !cyrusProgram.MatchString(args[0]) {
		return errors.New("that isn't one of Cyrus's programs")
	}
	for _, a := range args[1:] {
		switch {
		case !cyrusArg.MatchString(a):
			return fmt.Errorf("%q isn't a flag or a plain value", a)
		case strings.HasPrefix(a, "-") && strings.ContainsRune(a, 'C'):
			return errors.New("-C would have it read another imapd.conf")
		}
	}
	return nil
}

// checkCyrusValue checks one setting of an entry.
func checkCyrusValue(section, key, value string) error {
	pattern, known := cyrusKeys[section][key]
	switch {
	case !known:
		return fmt.Errorf("%s isn't a setting of %s", key, strings.ToUpper(section))
	case key == "listen":
		return checkCyrusListen(value)
	case !pattern.MatchString(value):
		return fmt.Errorf("%s=%q isn't a value it takes", key, value)
	}
	return nil
}

// checkCyrusListen refuses a service listening anywhere but on the
// network or on a socket in the mail module's spool: Cyrus's master
// removes whatever is where a socket goes and binds it as root.
func checkCyrusListen(v string) error {
	if !strings.HasPrefix(v, "/") {
		if cyrusPort.MatchString(v) {
			return nil
		}
		return fmt.Errorf("listen=%q isn't a port, an address and port, or a socket", v)
	}
	if path.Clean(v) != v || !strings.HasPrefix(v, SpoolDir+"/") || !cyrusSocket.MatchString(v) {
		return fmt.Errorf("listen=%q: a service's socket is in %s, which only Cyrus and Postfix reach", v, SpoolDir)
	}
	return nil
}

var cyrusSocket = lazyregexp.New(`^[A-Za-z0-9/_.-]{1,200}$`)

// CyrusEntry is an entry of cyrus.conf: the program Cyrus's master runs
// and the entry's other settings, such as where a service listens.
type CyrusEntry struct {
	Cmd     string
	Options map[string]string
}

// CyrusEntries is cyrus.conf's document as its entries, by section and
// name, as WriteCyrus writes them.
func CyrusEntries(doc Patched) map[string]map[string]CyrusEntry {
	out := map[string]map[string]CyrusEntry{}
	for _, section := range CyrusSections {
		entries, _ := doc[section].(map[string]any)
		for name, v := range entries {
			e, _ := v.(map[string]any)
			entry := CyrusEntry{Cmd: scalar(e["cmd"]), Options: map[string]string{}}
			for k, o := range e {
				if k != "cmd" {
					entry.Options[k] = scalar(o)
				}
			}
			if out[section] == nil {
				out[section] = map[string]CyrusEntry{}
			}
			out[section][name] = entry
		}
	}
	return out
}

// CyrusOf is the document of cyrus.conf's entries.
func CyrusOf(sections map[string]map[string]CyrusEntry) Patched {
	doc := Patched{}
	for section, entries := range sections {
		docEntries := Patched{}
		for name, e := range entries {
			entry := Patched{"cmd": e.Cmd}
			for k, v := range e.Options {
				entry[k] = v
			}
			docEntries[name] = entry
		}
		doc[section] = docEntries
	}
	return doc
}

// cyrusProgram names programs Cyrus's master may run. notifyd isn't one:
// it would send Sieve's notifications with the sendmail command, past what
// holds Cyrus's mail to its mailboxes.
var cyrusProgram = lazyregexp.New(`^(imapd|pop3d|lmtpd|timsieved|httpd|nntpd|fud|idled|ctl_cyrusdb|cyr_expire|tls_prune|squatter|ctl_deliver|ctl_conversationsdb)$`)

// WriteCyrus writes cyrus.conf.
func WriteCyrus(doc Patched) []byte {
	var b strings.Builder
	b.WriteString(patchableHeader("#"))
	for _, section := range CyrusSections {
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
