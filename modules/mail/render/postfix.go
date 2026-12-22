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
// another Cyrus IMAP sends its mailboxes' mail through, a third the mail
// service sends sites' mail through, and a transport per outgoing
// address.

// LocalSubmission is where the panel and webmail hand Postfix their mail,
// signed in, without TLS since it never leaves the server.
const LocalSubmission = "127.0.0.1:10587"

// CyrusSubmission is where Cyrus IMAP hands Postfix what its mailboxes'
// filters and automatic replies send, and what mail apps submit over
// JMAP: signed in as itself, which only it can, naming the mailbox each
// message is for, so the policy service holds the mailbox to its limits
// and tells Rspamd which it is.
const CyrusSubmission = "127.0.0.1:10588"

// SitesSubmission is where the mail service hands Postfix what sites send
// with Racksail's sendmail: signed in as itself, which only it can, with
// the user who sent each message named in its first header, which Rspamd
// holds the message to the user's account by (mailauth.Sendmail).
const SitesSubmission = mailauth.SitesSubmission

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
const UIDHeader = mailauth.UIDHeader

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
)

// checkService refuses a service that would start anything but one of
// Postfix's own daemons, with arguments that make it do more than log
// more, or keep root's privileges where Postfix's own master.cf has it
// drop them, and options main.cf's settings wouldn't pass: the service
// as WriteMaster writes it, checked as the agent checks master.cf
// (masterService.check). Settings go in the options, so the command
// takes nothing but -v.
func checkService(name string, s map[string]any) error {
	args := strings.Fields(scalar(s["command"]))
	if len(args) == 0 {
		return fmt.Errorf("service %s: %q isn't one of Postfix's daemons", name, scalar(s["command"]))
	}
	var errs []error
	if slices.ContainsFunc(args[1:], func(a string) bool { return a != "-v" }) {
		errs = append(errs, fmt.Errorf("service %s: %s takes no arguments but -v; settings go in its options", name, args[0]))
	}
	svc, typ, _ := strings.Cut(name, "/")
	m := masterService{
		name: svc, typ: typ, private: scalar(s["private"]), unpriv: scalar(s["unpriv"]), chroot: scalar(s["chroot"]),
		wakeup: scalar(s["wakeup"]), maxproc: scalar(s["maxproc"]), command: args[0],
	}
	if opts, ok := s["options"].(map[string]any); ok {
		for _, k := range sortedKeys(opts) {
			m.args = append(m.args, "-o", k+"="+scalar(opts[k]))
		}
	}
	return errors.Join(append(errs, m.check())...)
}

// CheckLine refuses a value that would break out of its line.
func CheckLine(what, v string) error {
	if strings.ContainsAny(v, "\r\n\x00") || len(v) > 4096 {
		return fmt.Errorf("%s must be one line", what)
	}
	return nil
}

// CheckMain checks main.cf as a hook left it, and as the agent takes it:
// setting names Postfix could have, values on one line, and nothing that
// changes what Postfix runs, loads or writes as root (checkSetting).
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
		// The value as WriteMain writes it, its white space run together.
		errs = append(errs, checkSetting("main.cf", k, oneLine(scalar(doc[k]))))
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
	"smtp/inet", "submission/inet", "submissions/inet", LocalSubmission + "/inet", CyrusSubmission + "/inet", SitesSubmission + "/inet",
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
	// The mail service signs in on its own port, where nobody else can,
	// and sends for the users of the server's accounts, each message
	// starting with the user's ID, which the default cleanup leaves where
	// it is. Rspamd holds each message to the user's account, so nothing
	// goes out without it: while it's away, Postfix says to try again, as
	// non_smtpd_milters has it for Postfix's own sendmail.
	sites := svc("n", "-", "-", "-", "smtpd")
	sites.Options = map[string]string{
		"syslog_name":               "postfix/sites",
		"smtpd_sasl_auth_enable":    "yes",
		"smtpd_sasl_path":           SitesSASLName,
		"smtpd_tls_security_level":  "none",
		"smtpd_tls_auth_only":       "no",
		"smtpd_client_restrictions": "permit_sasl_authenticated,reject",
		"smtpd_sender_restrictions": "",
		"smtpd_relay_restrictions":  "permit_sasl_authenticated,reject",
		"smtpd_milters":             SitesMilters,
		"cleanup_service_name":      "cleanup",
		"milter_macro_daemon_name":  "ORIGINATING",
	}
	services[SitesSubmission+"/inet"] = sites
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
// may send as whom, the cleanups that rewrite the senders of mail passed
// on and name the users of the sendmail command, and that Rspamd checks
// every message sites send.
var guarded = map[string][]string{
	"smtp/inet":               {"cleanup_service_name"},
	"submission/inet":         {"smtpd_client_restrictions", "smtpd_sender_restrictions", "smtpd_relay_restrictions"},
	"submissions/inet":        {"smtpd_client_restrictions", "smtpd_sender_restrictions", "smtpd_relay_restrictions"},
	LocalSubmission + "/inet": {"smtpd_client_restrictions", "smtpd_sender_restrictions", "smtpd_relay_restrictions", "smtpd_sasl_path"},
	CyrusSubmission + "/inet": {"smtpd_client_restrictions", "smtpd_sender_restrictions", "smtpd_relay_restrictions", "smtpd_sasl_path",
		"smtpd_data_restrictions", "smtpd_discard_ehlo_keywords", "cleanup_service_name"},
	SitesSubmission + "/inet": {"smtpd_client_restrictions", "smtpd_sender_restrictions", "smtpd_relay_restrictions", "smtpd_sasl_path",
		"smtpd_milters", "cleanup_service_name"},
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
// it: what keeps mail safe as the module has it, and services Postfix
// could have, none of which starts anything but Postfix's own daemons or
// keeps root's privileges where they don't, with options as main.cf's
// settings are checked (checkService).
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
// local.conf beside smtpd.conf, CyrusSASLName those of Cyrus's port and
// SitesSASLName those of the port for sites' mail.
const (
	LocalSASLName = "local"
	CyrusSASLName = "mailstore"
	SitesSASLName = "sites"
)

// SitesMilters are the milters of the port for sites' mail: Rspamd, and
// try again later while it's away. Postfix reads a milter's settings in
// braces at commas, so it needs no space a master.cf option can't hold.
const SitesMilters = "{" + RspamdMilter + ",default_action=tempfail}"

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

// SitesSASLConfig is sites.conf, for the port the mail service sends
// sites' mail through, whose sign-ins it checks on a socket where it alone
// signs in.
func SitesSASLConfig() []byte { return saslConfig(mailauth.SocketPostfixSitesSASL) }

func saslConfig(socket string) []byte {
	return []byte(header("#") +
		"pwcheck_method: saslauthd\n" +
		"saslauthd_path: " + mailauth.SocketPath(socket) + "\n" +
		"mech_list: PLAIN LOGIN\n")
}
