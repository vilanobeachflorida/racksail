package render

import (
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
)

// Postfix's configuration: main.cf with what every message is checked and
// looked up with, and master.cf with the services, among them submission
// on 587 and 465, a loopback submission port the panel and webmail use,
// another Cyrus IMAP sends its mailboxes' mail through, and a transport
// per outgoing address.

// LocalSubmission is where the panel and webmail hand Postfix their mail,
// signed in, without TLS since it never leaves the server.
const LocalSubmission = "127.0.0.1:10587"

// CyrusSubmission is where Cyrus IMAP hands Postfix what its mailboxes'
// filters and automatic replies send, and what mail apps submit over
// JMAP: signed in as itself, which only it can, naming the mailbox each
// message is for, so the policy service holds the mailbox to its limits
// and tells Rspamd which it is.
const CyrusSubmission = "127.0.0.1:10588"

// The cleanup services Postfix's own is joined by. SRSCleanup takes the
// mail port 25 receives and what Cyrus passes on, and rewrites every
// sender, those at domains the server hosts too, since anyone could have
// claimed them. LocalCleanup takes what the sendmail command sends and
// names the user who ran it for Rspamd (LocalHeaderChecksFile).
const (
	SRSCleanup   = "cleanup-srs"
	LocalCleanup = "cleanup-local"
)

// LocalHeaderChecks is LocalCleanup's header_checks.
const LocalHeaderChecks = PostfixDir + "/racksail-local.regexp"

// UIDHeader names the user who ran the sendmail command, as the first
// header of what it sent.
const UIDHeader = "X-Racksail-Uid"

// LocalHeaderChecksFile writes LocalHeaderChecks. Pickup starts each
// message the sendmail command takes with a Received header naming the
// user who ran it, which Postfix never shows milters; this puts that user
// ahead of it as UIDHeader, the message's very first header, where Rspamd
// reads it. A header of that name the message brought along is dropped,
// and one a Received header further down could add comes after it.
func LocalHeaderChecksFile() []byte {
	return []byte(header("#") +
		"/^" + UIDHeader + ":/ IGNORE\n" +
		"/^Received: by [^ ]+ \\([^,()]+, from userid ([0-9]+)\\)/ PREPEND " + UIDHeader + ": $1\n")
}

// OwnAddressesTable is the table port 25 refuses the server's own
// addresses with: a site that connects to one of the server's addresses
// comes from that address.
const OwnAddressesTable = PostfixDir + "/racksail-own.cidr"

// OwnAddressesRefused writes OwnAddressesTable: loopback and the addresses
// given, each refused with what to send with instead.
func OwnAddressesRefused(addrs []string) []byte {
	var ips []netip.Addr
	for _, a := range addrs {
		ip, err := netip.ParseAddr(a)
		if err != nil || ip.Zone() != "" {
			continue
		}
		if ip = ip.Unmap(); !ip.IsLoopback() {
			ips = append(ips, ip)
		}
	}
	slices.SortFunc(ips, netip.Addr.Compare)
	nets := []string{"127.0.0.0/8", "::1/128"}
	for _, ip := range slices.Compact(ips) {
		nets = append(nets, netip.PrefixFrom(ip, ip.BitLen()).String())
	}
	var b strings.Builder
	b.WriteString(header("#"))
	for _, n := range nets {
		b.WriteString(n + " REJECT Send with the sendmail command or a submission port\n")
	}
	return []byte(b.String())
}

func socketmap(name string) string {
	return "socketmap:unix:" + mailauth.SocketPath(mailauth.SocketMaps) + ":" + name
}

// MainDoc is main.cf as a document: setting names and their values.
func MainDoc(s Server) Patched {
	doc := Patched{
		"compatibility_level":  "3.6",
		"myhostname":           s.Hostname,
		"myorigin":             "$myhostname",
		"mydestination":        "localhost",
		"mynetworks":           "127.0.0.0/8 [::1]/128",
		"inet_interfaces":      "all",
		"inet_protocols":       "all",
		"smtpd_banner":         "$myhostname ESMTP",
		"biff":                 false,
		"append_dot_mydomain":  false,
		"readme_directory":     false,
		"recipient_delimiter":  "+",
		"message_size_limit":   s.MessageSizeBytes,
		"mailbox_size_limit":   0,
		"alias_maps":           "hash:/etc/aliases",
		"alias_database":       "hash:/etc/aliases",
		"smtputf8_enable":      true,
		"disable_vrfy_command": true,

		"virtual_mailbox_domains": socketmap(mailauth.MapDomain),
		"virtual_mailbox_maps":    socketmap(mailauth.MapMailbox),
		"virtual_alias_maps":      socketmap(mailauth.MapAlias),
		"virtual_transport":       "lmtp:unix:" + CyrusLMTP,
		"transport_maps":          socketmap(mailauth.MapRecipient),
		"smtpd_sender_login_maps": socketmap(mailauth.MapSenders),

		"sender_dependent_default_transport_maps": socketmap(mailauth.MapTransport),
		"sender_dependent_relayhost_maps":         socketmap(mailauth.MapRelay),
		"smtp_sender_dependent_authentication":    true,
		"smtp_sasl_auth_enable":                   true,
		"smtp_sasl_password_maps":                 socketmap(mailauth.MapRelayAuth),
		"smtp_sasl_security_options":              "noanonymous",
		"smtp_sasl_tls_security_options":          "noanonymous",

		// Forwarded mail leaves with its sender rewritten, and bounces to
		// rewritten senders find their way back.
		"sender_canonical_maps":       socketmap(mailauth.MapSRSOut),
		"sender_canonical_classes":    "envelope_sender",
		"recipient_canonical_maps":    socketmap(mailauth.MapSRSIn),
		"recipient_canonical_classes": "envelope_recipient, header_recipient",

		"smtpd_tls_chain_files":         s.Key + ", " + s.Chain,
		"smtpd_tls_security_level":      "may",
		"smtpd_tls_auth_only":           true,
		"smtpd_tls_protocols":           ">=TLSv1.2",
		"smtpd_tls_mandatory_protocols": ">=TLSv1.2",
		"smtpd_tls_loglevel":            1,
		"smtpd_tls_received_header":     true,
		"smtp_tls_security_level":       "may",
		"smtp_tls_loglevel":             1,
		"smtp_tls_protocols":            ">=TLSv1.2",

		"smtpd_sasl_auth_enable":   false,
		"smtpd_sasl_type":          "cyrus",
		"smtpd_sasl_path":          "smtpd",
		"cyrus_sasl_config_path":   SASLDir,
		"broken_sasl_auth_clients": false,

		// Port 25 takes mail for the server's domains alone, from anyone
		// but the server itself: sites reach its addresses, so what runs
		// here sends through the sendmail command or signs in on a
		// submission port, where its account is known and held to its
		// limits. The policy service refuses interface addresses this
		// list doesn't have yet.
		"smtpd_client_restrictions":      "check_client_access cidr:" + OwnAddressesTable,
		"smtpd_helo_required":            true,
		"smtpd_helo_restrictions":        "reject_invalid_helo_hostname",
		"smtpd_sender_restrictions":      "reject_non_fqdn_sender, reject_unknown_sender_domain",
		"smtpd_relay_restrictions":       "permit_sasl_authenticated, reject_unauth_destination",
		"smtpd_recipient_restrictions":   "reject_unauth_pipelining, reject_non_fqdn_recipient, reject_unknown_recipient_domain",
		"smtpd_data_restrictions":        "reject_unauth_pipelining",
		"smtpd_end_of_data_restrictions": "check_policy_service unix:" + mailauth.SocketPath(mailauth.SocketPolicy),

		// Rspamd checks every message, those sites send with the local mail
		// command too, and signs what leaves. What the local mail command
		// sends waits while Rspamd is away, since Rspamd tags it with its
		// account and holds the account to its limits.
		"smtpd_milters":         RspamdMilter,
		"non_smtpd_milters":     "{ " + RspamdMilter + ", default_action=tempfail }",
		"milter_default_action": "accept",
		"milter_protocol":       6,
		"milter_mail_macros":    "i {mail_addr} {client_addr} {client_name} {auth_authen}",

		"maximal_queue_lifetime": "5d",
		"bounce_queue_lifetime":  "5d",
		"delay_warning_time":     "4h",
	}
	if s.Relay != nil {
		doc["relayhost"] = s.Relay.Next()
	}
	return doc
}

var (
	settingPattern = lazyregexp.New(`^[a-z][a-z0-9_]{0,99}$`)
	servicePattern = lazyregexp.New(`^[A-Za-z0-9_.:\[\]-]{1,100}/(inet|unix|unix-dgram|fifo|pass)$`)
	optionPattern  = lazyregexp.New(`^[a-z][a-z0-9_]{0,99}$`)
	flagPattern    = lazyregexp.New(`^[yn-]$`)
	wakeupPattern  = lazyregexp.New(`^(-|[0-9]{1,6}\??)$`)
	maxprocPattern = lazyregexp.New(`^(-|[0-9]{1,6})$`)
	saslName       = lazyregexp.New(`^[A-Za-z0-9_-]{1,64}$`)
)

// Settings that decide what runs as root, or as whom. Postfix's master
// runs as root and starts the daemons master.cf names from
// daemon_directory, postfix(1) runs postfix-script from there as root, and
// the settings below name the directories, programs, environment and users
// root's processes go by, or what local(8) and virtual(8), which start as
// root, write mail to and as whom. None of them is the mail module's or a
// hook's to change, in main.cf or as a service's option: they keep
// Postfix's defaults, or the values the module itself gives them.
var (
	rootSettings = []string{
		"mail_owner", "setgid_group", "default_privs", "debugger_command", "home_mailbox", "mailbox_command",
		"mailbox_command_maps", "allow_mail_to_commands", "allow_mail_to_files", "local_command_shell",
		"command_expansion_filter", "strict_mailbox_ownership",
		"virtual_mailbox_base", "virtual_uid_maps", "virtual_gid_maps", "virtual_minimum_uid",
		"tls_config_file", "tls_config_name",
	}
	// Every directory and program's path, and the environment.
	rootSuffixes = []string{"_directory", "_directories", "_path", "_environment"}
	rootPrefixes = []string{"multi_instance_", "maillog_file"}
	// The values the module gives some of them: no documentation, the
	// aliases Debian keeps, Cyrus SASL's settings where it writes them.
	rootValues = map[string]string{
		"readme_directory": "no", "html_directory": "no", "manpage_directory": "no", "sample_directory": "no",
		"alias_maps": "hash:/etc/aliases", "alias_database": "hash:/etc/aliases",
		"cyrus_sasl_config_path": SASLDir,
	}
	// The SASL settings a service reads, which name an application whose
	// settings are in cyrus_sasl_config_path.
	saslPaths = []string{"smtpd_sasl_path", "smtp_sasl_path", "lmtp_sasl_path"}
	// The caches verify(8), postscreen(8) and tlsmgr(8) open, making them
	// if need be, before they drop root's privileges, and the random
	// state tlsmgr(8) writes as root: a .db or .lmdb file, or any file,
	// elsewhere would be made or overwritten as root, so they stay in
	// Postfix's data directory, under a name of their own.
	rootCaches       = []string{"address_verify_map"}
	rootCacheSuffix  = []string{"_cache_map", "_cache_database", "_cache_name"}
	cacheValue       = lazyregexp.New(`^(proxy:)?(btree|lmdb|hash|sdbm|` + postfixVariable("default_cache_db_type") + `):` + dataFile + `$`)
	randomState      = "tls_random_exchange_name"
	randomStateValue = lazyregexp.New(`^` + dataFile + `$`)
)

// dataFile is a file of Postfix's data directory, by a name of its own.
var dataFile = postfixVariable("data_directory") + `/[A-Za-z0-9_-][A-Za-z0-9_.-]{0,99}`

// postfixVariable matches a setting's value named as Postfix expands it:
// $name, ${name} or $(name).
func postfixVariable(name string) string {
	return `\$(` + name + `|\{` + name + `\}|\(` + name + `\))`
}

// postfixDaemons are the programs master.cf may start, which Postfix ships
// in its daemon_directory: never pipe or spawn, which run any command, and
// nothing by path.
var postfixDaemons = []string{
	"anvil", "bounce", "cleanup", "discard", "dnsblog", "error", "flush", "lmtp", "local", "oqmgr", "pickup", "postlogd",
	"postscreen", "proxymap", "qmgr", "qmqpd", "scache", "showq", "smtp", "smtpd", "tlsmgr", "tlsproxy", "trivial-rewrite",
	"verify", "virtual",
}

// rootDaemons are those that keep root's privileges, unpriv n, as in
// Postfix's own master.cf, to deliver as the mailbox's owner: master
// starts every service as root, and the others drop it.
var rootDaemons = []string{"local", "virtual"}

// checkRootSetting refuses a setting that decides what runs as root or as
// whom, unless it has the value the module gives it.
func checkRootSetting(name, value string) error {
	if want, ok := rootValues[name]; ok {
		if value == want {
			return nil
		}
		return fmt.Errorf("%s decides what runs as root, so it stays %q", name, want)
	}
	if slices.Contains(saslPaths, name) {
		if saslName.MatchString(value) {
			return nil
		}
		return fmt.Errorf("%s names a SASL application, such as smtpd, not %q", name, value)
	}
	if name == randomState {
		if value == "" || randomStateValue.MatchString(value) {
			return nil
		}
		return fmt.Errorf("%s is a file tlsmgr writes as root, so it stays in Postfix's data directory, such as $data_directory/prng_exch, not %q", name, value)
	}
	if slices.Contains(rootCaches, name) || slices.ContainsFunc(rootCacheSuffix, func(s string) bool { return strings.HasSuffix(name, s) }) {
		if value == "" || cacheValue.MatchString(value) {
			return nil
		}
		return fmt.Errorf("%s is a cache Postfix opens as root, so it stays in Postfix's data directory, such as btree:$data_directory/verify_cache, not %q", name, value)
	}
	refused := slices.Contains(rootSettings, name) ||
		slices.ContainsFunc(rootSuffixes, func(s string) bool { return strings.HasSuffix(name, s) }) ||
		slices.ContainsFunc(rootPrefixes, func(p string) bool { return strings.HasPrefix(name, p) })
	if refused {
		return fmt.Errorf("%s decides what runs as root or as whom, so it keeps Postfix's default", name)
	}
	return nil
}

// checkService refuses a service that would start anything but one of
// Postfix's own daemons, with flags that make it do more than log more,
// or keep root's privileges where Postfix's own master.cf has it drop
// them.
func checkService(name string, s map[string]any) error {
	var errs []error
	for _, f := range []string{"private", "unpriv", "chroot"} {
		if !flagPattern.MatchString(scalar(s[f])) {
			errs = append(errs, fmt.Errorf("service %s: %s is y, n or -", name, f))
		}
	}
	if !wakeupPattern.MatchString(scalar(s["wakeup"])) {
		errs = append(errs, fmt.Errorf("service %s: wakeup is a number of seconds or -", name))
	}
	if !maxprocPattern.MatchString(scalar(s["maxproc"])) {
		errs = append(errs, fmt.Errorf("service %s: maxproc is a number or -", name))
	}
	args := strings.Fields(scalar(s["command"]))
	switch {
	case len(args) == 0 || !slices.Contains(postfixDaemons, args[0]):
		errs = append(errs, fmt.Errorf("service %s: %q isn't one of Postfix's daemons", name, scalar(s["command"])))
	case slices.ContainsFunc(args[1:], func(a string) bool { return a != "-v" }):
		errs = append(errs, fmt.Errorf("service %s: %s takes no arguments but -v; settings go in its options", name, args[0]))
	case scalar(s["unpriv"]) == "n" && !slices.Contains(rootDaemons, args[0]):
		errs = append(errs, fmt.Errorf("service %s: only local and virtual keep root's privileges", name))
	}
	if opts, ok := s["options"].(map[string]any); ok {
		for _, k := range sortedKeys(opts) {
			if err := checkRootSetting(k, scalar(opts[k])); err != nil {
				errs = append(errs, fmt.Errorf("service %s: %w", name, err))
			}
		}
	}
	return errors.Join(errs...)
}

// CheckLine refuses a value that would break out of its line.
func CheckLine(what, v string) error {
	if strings.ContainsAny(v, "\r\n\x00") || len(v) > 4096 {
		return fmt.Errorf("%s must be one line", what)
	}
	return nil
}

// CheckMain checks main.cf as a hook left it, and as the agent takes it:
// setting names Postfix could have, values on one line, and none of the
// settings that decide what runs as root or as whom.
func CheckMain(doc Patched) error {
	var errs []error
	for _, k := range sortedKeys(doc) {
		if !settingPattern.MatchString(k) {
			errs = append(errs, fmt.Errorf("%q isn't a Postfix setting", k))
			continue
		}
		if err := CheckLine(k, scalar(doc[k])); err != nil {
			errs = append(errs, err)
		}
		if err := checkRootSetting(k, scalar(doc[k])); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// MainSettings is main.cf's document as its settings' values, as WriteMain
// writes them.
func MainSettings(doc Patched) map[string]string {
	out := make(map[string]string, len(doc))
	for k, v := range doc {
		out[k] = scalar(v)
	}
	return out
}

// MainOf is the document of main.cf's settings.
func MainOf(settings map[string]string) Patched {
	doc := make(Patched, len(settings))
	for k, v := range settings {
		doc[k] = v
	}
	return doc
}

// WriteMain writes main.cf, its settings sorted by name.
func WriteMain(doc Patched) []byte {
	var b strings.Builder
	b.WriteString(patchableHeader("#"))
	for _, k := range sortedKeys(doc) {
		fmt.Fprintf(&b, "%s = %s\n", k, oneLine(scalar(doc[k])))
	}
	return []byte(b.String())
}

// MasterService is a line of master.cf.
type MasterService struct {
	Private, Unpriv, Chroot string
	Wakeup, MaxProc         string
	Command                 string
	Options                 map[string]string
}

func (m MasterService) doc() Patched {
	opts := Patched{}
	for k, v := range m.Options {
		opts[k] = v
	}
	return Patched{
		"private": m.Private, "unpriv": m.Unpriv, "chroot": m.Chroot, "wakeup": m.Wakeup, "maxproc": m.MaxProc,
		"command": m.Command, "options": opts,
	}
}

// masterOrder is the order Postfix's own master.cf lists its services
// in; services patched in come after, by name.
var masterOrder = []string{
	"smtp/inet", "submission/inet", "submissions/inet", LocalSubmission + "/inet", CyrusSubmission + "/inet",
	"pickup/unix", "cleanup/unix", SRSCleanup + "/unix", LocalCleanup + "/unix", "qmgr/unix", "tlsmgr/unix",
	"rewrite/unix", "bounce/unix", "defer/unix", "trace/unix", "verify/unix", "flush/unix", "proxymap/unix",
	"proxywrite/unix", "smtp/unix", "relay/unix", "showq/unix", "error/unix", "retry/unix", "discard/unix",
	"local/unix", "virtual/unix", "lmtp/unix", "anvil/unix", "scache/unix", "postlog/unix-dgram",
}

// submissionOptions are what every submission port asks of clients:
// signed in, sending as their own addresses, mail checked and signed.
func submissionOptions(name string) map[string]string {
	return map[string]string{
		"syslog_name":               "postfix/" + name,
		"smtpd_sasl_auth_enable":    "yes",
		"smtpd_client_restrictions": "permit_sasl_authenticated,reject",
		"smtpd_sender_restrictions": "reject_authenticated_sender_login_mismatch",
		"smtpd_relay_restrictions":  "permit_sasl_authenticated,reject",
		"milter_macro_daemon_name":  "ORIGINATING",
	}
}

// with gives a service an option of its own.
func (m MasterService) with(name, value string) MasterService {
	opts := maps.Clone(m.Options)
	if opts == nil {
		opts = map[string]string{}
	}
	opts[name] = value
	m.Options = opts
	return m
}

// MasterDoc is master.cf as a document: services by name/type.
func MasterDoc(s Server) Patched {
	svc := func(private, unpriv, wakeup, maxproc, command string) MasterService {
		return MasterService{Private: private, Unpriv: unpriv, Chroot: "n", Wakeup: wakeup, MaxProc: maxproc, Command: command}
	}
	services := map[string]MasterService{
		// Port 25's mail goes through the cleanup that rewrites every
		// sender, and the sendmail command's through the one that names
		// its user.
		"smtp/inet":            svc("n", "-", "-", "-", "smtpd").with("cleanup_service_name", SRSCleanup),
		"pickup/unix":          svc("n", "-", "60", "1", "pickup").with("cleanup_service_name", LocalCleanup),
		"cleanup/unix":         svc("n", "-", "-", "0", "cleanup"),
		SRSCleanup + "/unix":   svc("n", "-", "-", "0", "cleanup").with("sender_canonical_maps", socketmap(mailauth.MapSRSAll)),
		LocalCleanup + "/unix": svc("n", "-", "-", "0", "cleanup").with("header_checks", "regexp:"+LocalHeaderChecks),
		"qmgr/unix":            svc("n", "-", "300", "1", "qmgr"),
		"tlsmgr/unix":          svc("-", "-", "1000?", "1", "tlsmgr"),
		"rewrite/unix":         svc("-", "-", "-", "-", "trivial-rewrite"),
		"bounce/unix":          svc("-", "-", "-", "0", "bounce"),
		"defer/unix":           svc("-", "-", "-", "0", "bounce"),
		"trace/unix":           svc("-", "-", "-", "0", "bounce"),
		"verify/unix":          svc("-", "-", "-", "1", "verify"),
		"flush/unix":           svc("n", "-", "1000?", "0", "flush"),
		"proxymap/unix":        svc("-", "-", "-", "-", "proxymap"),
		"proxywrite/unix":      svc("-", "-", "-", "1", "proxymap"),
		"smtp/unix":            svc("-", "-", "-", "-", "smtp"),
		"relay/unix":           svc("-", "-", "-", "-", "smtp"),
		"showq/unix":           svc("n", "-", "-", "-", "showq"),
		"error/unix":           svc("-", "-", "-", "-", "error"),
		"retry/unix":           svc("-", "-", "-", "-", "error"),
		"discard/unix":         svc("-", "-", "-", "-", "discard"),
		"local/unix":           svc("-", "n", "-", "-", "local"),
		"virtual/unix":         svc("-", "n", "-", "-", "virtual"),
		"lmtp/unix":            svc("-", "-", "-", "-", "lmtp"),
		"anvil/unix":           svc("-", "-", "-", "1", "anvil"),
		"scache/unix":          svc("-", "-", "-", "1", "scache"),
		"postlog/unix-dgram":   svc("n", "-", "-", "1", "postlogd"),
	}
	sub := svc("n", "-", "-", "-", "smtpd")
	sub.Options = submissionOptions("submission")
	sub.Options["smtpd_tls_security_level"] = "encrypt"
	services["submission/inet"] = sub
	subs := svc("n", "-", "-", "-", "smtpd")
	subs.Options = submissionOptions("submissions")
	subs.Options["smtpd_tls_wrappermode"] = "yes"
	services["submissions/inet"] = subs
	local := svc("n", "-", "-", "-", "smtpd")
	local.Options = submissionOptions("local-submission")
	local.Options["smtpd_tls_security_level"] = "none"
	local.Options["smtpd_tls_auth_only"] = "no"
	local.Options["smtpd_sasl_path"] = LocalSASLName
	services[LocalSubmission+"/inet"] = local
	// Cyrus signs in on its own port, where nobody else can, and sends for
	// any of its mailboxes: a filter's redirect keeps the sender it came
	// with, which its cleanup rewrites. The policy service holds each
	// message to the mailbox Cyrus names at DATA, which BDAT would skip.
	cyrus := svc("n", "-", "-", "-", "smtpd")
	cyrus.Options = map[string]string{
		"syslog_name":                 "postfix/cyrus",
		"smtpd_sasl_auth_enable":      "yes",
		"smtpd_sasl_path":             CyrusSASLName,
		"smtpd_tls_security_level":    "none",
		"smtpd_tls_auth_only":         "no",
		"smtpd_client_restrictions":   "permit_sasl_authenticated,reject",
		"smtpd_sender_restrictions":   "",
		"smtpd_relay_restrictions":    "permit_sasl_authenticated,reject",
		"smtpd_data_restrictions":     "check_policy_service,unix:" + mailauth.SocketPath(mailauth.SocketPolicy),
		"smtpd_discard_ehlo_keywords": "chunking",
		"cleanup_service_name":        SRSCleanup,
		"milter_macro_daemon_name":    "ORIGINATING",
	}
	services[CyrusSubmission+"/inet"] = cyrus
	for _, t := range s.Transports {
		tr := svc("-", "-", "-", "-", "smtp")
		tr.Options = map[string]string{"smtp_bind_address": t.Address, "syslog_name": "postfix/" + t.Name}
		if strings.Contains(t.Address, ":") {
			tr.Options = map[string]string{"smtp_bind_address6": t.Address, "syslog_name": "postfix/" + t.Name}
		}
		if t.HELO != "" {
			tr.Options["smtp_helo_name"] = t.HELO
		}
		services[t.Name+"/unix"] = tr
	}
	doc := Patched{}
	for k, v := range services {
		doc[k] = v.doc()
	}
	return Patched{"services": doc}
}

// guarded are the options of master.cf's services that keep mail safe,
// which stay as the module writes them: who signs in on which port and
// may send as whom, and the cleanups that rewrite the senders of mail
// passed on and name the users of the sendmail command.
var guarded = map[string][]string{
	"smtp/inet":               {"cleanup_service_name"},
	"submission/inet":         {"smtpd_client_restrictions", "smtpd_sender_restrictions", "smtpd_relay_restrictions"},
	"submissions/inet":        {"smtpd_client_restrictions", "smtpd_sender_restrictions", "smtpd_relay_restrictions"},
	LocalSubmission + "/inet": {"smtpd_client_restrictions", "smtpd_sender_restrictions", "smtpd_relay_restrictions", "smtpd_sasl_path"},
	CyrusSubmission + "/inet": {"smtpd_client_restrictions", "smtpd_sender_restrictions", "smtpd_relay_restrictions", "smtpd_sasl_path",
		"smtpd_data_restrictions", "smtpd_discard_ehlo_keywords", "cleanup_service_name"},
	"pickup/unix":          {"cleanup_service_name"},
	SRSCleanup + "/unix":   {"sender_canonical_maps"},
	LocalCleanup + "/unix": {"header_checks"},
}

// MasterServices is master.cf's document as its services, their fields
// and options as WriteMaster writes them.
func MasterServices(doc Patched) map[string]MasterService {
	services, _ := doc["services"].(map[string]any)
	out := make(map[string]MasterService, len(services))
	for name, v := range services {
		s, _ := v.(map[string]any)
		svc := MasterService{
			Private: scalar(s["private"]), Unpriv: scalar(s["unpriv"]), Chroot: scalar(s["chroot"]),
			Wakeup: scalar(s["wakeup"]), MaxProc: scalar(s["maxproc"]), Command: oneLine(scalar(s["command"])),
		}
		if opts, ok := s["options"].(map[string]any); ok && len(opts) > 0 {
			svc.Options = make(map[string]string, len(opts))
			for k, o := range opts {
				svc.Options[k] = scalar(o)
			}
		}
		out[name] = svc
	}
	return out
}

// MasterOf is the document of master.cf's services.
func MasterOf(services map[string]MasterService) Patched {
	doc := make(Patched, len(services))
	for name, s := range services {
		doc[name] = s.doc()
	}
	return Patched{"services": doc}
}

// CheckMaster checks master.cf as a hook left it, and as the agent takes
// it: services Postfix could have, none of which starts anything but
// Postfix's own daemons or keeps root's privileges where they don't, and
// options as main.cf's settings are checked.
func CheckMaster(doc Patched) error {
	services, ok := doc["services"].(map[string]any)
	if !ok {
		return errors.New("master.cf needs its services")
	}
	var errs []error
	ours, _ := MasterDoc(Server{})["services"].(Patched)
	for _, name := range sortedKeys(guarded) {
		ourService, _ := ours[name].(Patched)
		want, _ := ourService["options"].(map[string]any)
		s, _ := services[name].(map[string]any)
		got, _ := s["options"].(map[string]any)
		for _, opt := range guarded[name] {
			if v, ok := got[opt]; !ok || scalar(v) != scalar(want[opt]) {
				errs = append(errs, fmt.Errorf("service %s: %s keeps mail safe, so it stays %q", name, opt, scalar(want[opt])))
			}
		}
	}
	for _, name := range sortedKeys(services) {
		if !servicePattern.MatchString(name) {
			errs = append(errs, fmt.Errorf("%q isn't a Postfix service and type", name))
			continue
		}
		s, ok := services[name].(map[string]any)
		if !ok {
			errs = append(errs, fmt.Errorf("service %s isn't a table", name))
			continue
		}
		for _, f := range []string{"private", "unpriv", "chroot", "wakeup", "maxproc", "command"} {
			v := scalar(s[f])
			if v == "" || strings.ContainsAny(v, " \t\r\n") && f != "command" {
				errs = append(errs, fmt.Errorf("service %s needs its %s", name, f))
			}
			if err := CheckLine(name+" "+f, v); err != nil {
				errs = append(errs, err)
			}
		}
		if opts, ok := s["options"].(map[string]any); ok {
			for _, k := range sortedKeys(opts) {
				v := scalar(opts[k])
				if !optionPattern.MatchString(k) || strings.ContainsAny(v, " \t\r\n") {
					errs = append(errs, fmt.Errorf("service %s: option %s=%q", name, k, v))
				}
			}
		}
		if err := checkService(name, s); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// WriteMaster writes master.cf.
func WriteMaster(doc Patched) []byte {
	services, _ := doc["services"].(map[string]any)
	names := slices.Clone(masterOrder)
	for _, k := range sortedKeys(services) {
		if !slices.Contains(names, k) {
			names = append(names, k)
		}
	}
	var b strings.Builder
	b.WriteString(patchableHeader("#"))
	b.WriteString("# service type  private unpriv  chroot  wakeup  maxproc command + args\n")
	for _, name := range names {
		s, ok := services[name].(map[string]any)
		if !ok {
			continue
		}
		svc, typ, _ := strings.Cut(name, "/")
		fmt.Fprintf(&b, "%-10s %-5s %-7s %-7s %-7s %-7s %-7s %s\n", svc, typ, scalar(s["private"]), scalar(s["unpriv"]),
			scalar(s["chroot"]), scalar(s["wakeup"]), scalar(s["maxproc"]), oneLine(scalar(s["command"])))
		opts, _ := s["options"].(map[string]any)
		for _, k := range sortedKeys(opts) {
			fmt.Fprintf(&b, "  -o %s=%s\n", k, scalar(opts[k]))
		}
	}
	return []byte(b.String())
}

// LocalSASLName names the SASL settings of the loopback submission port,
// local.conf beside smtpd.conf, and CyrusSASLName those of Cyrus's port.
const (
	LocalSASLName = "local"
	CyrusSASLName = "mailstore"
)

// SASLConfig is Cyrus SASL's smtpd.conf for Postfix: passwords are checked
// by the mail service, over saslauthd's protocol.
func SASLConfig() []byte { return saslConfig(mailauth.SocketPostfixSASL) }

// LocalSASLConfig is local.conf, for the loopback submission port, whose
// sign-ins the mail service checks on a socket of their own: the panel's
// sender signs in there alone.
func LocalSASLConfig() []byte { return saslConfig(mailauth.SocketPostfixLocalSASL) }

// CyrusSASLConfig is mailstore.conf, for the port Cyrus sends through,
// whose sign-ins the mail service checks on a socket where only Cyrus's
// sign in.
func CyrusSASLConfig() []byte { return saslConfig(mailauth.SocketPostfixCyrusSASL) }

func saslConfig(socket string) []byte {
	return []byte(header("#") +
		"pwcheck_method: saslauthd\n" +
		"saslauthd_path: " + mailauth.SocketPath(socket) + "\n" +
		"mech_list: PLAIN LOGIN\n")
}
