package render

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
)

// Postfix's configuration: main.cf with what every message is checked and
// looked up with, and master.cf with the services, among them submission
// on 587 and 465, a loopback submission port the panel and webmail use,
// and a transport per outgoing address.

// LocalSubmission is where the panel and webmail hand Postfix their mail,
// signed in, without TLS since it never leaves the server.
const LocalSubmission = "127.0.0.1:10587"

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
	settingPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,99}$`)
	servicePattern = regexp.MustCompile(`^[A-Za-z0-9_.:\[\]-]{1,100}/(inet|unix|unix-dgram|fifo|pass)$`)
	optionPattern  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,99}$`)
)

// CheckLine refuses a value that would break out of its line.
func CheckLine(what, v string) error {
	if strings.ContainsAny(v, "\r\n\x00") || len(v) > 4096 {
		return fmt.Errorf("%s must be one line", what)
	}
	return nil
}

// CheckMain checks main.cf as a hook left it: setting names Postfix could
// have, and values on one line.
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
	}
	return errors.Join(errs...)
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
	"smtp/inet", "submission/inet", "submissions/inet", LocalSubmission + "/inet",
	"pickup/unix", "cleanup/unix", "qmgr/unix", "tlsmgr/unix", "rewrite/unix", "bounce/unix", "defer/unix", "trace/unix",
	"verify/unix", "flush/unix", "proxymap/unix", "proxywrite/unix", "smtp/unix", "relay/unix", "showq/unix", "error/unix",
	"retry/unix", "discard/unix", "local/unix", "virtual/unix", "lmtp/unix", "anvil/unix", "scache/unix", "postlog/unix-dgram",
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

// MasterDoc is master.cf as a document: services by name/type.
func MasterDoc(s Server) Patched {
	svc := func(private, unpriv, wakeup, maxproc, command string) MasterService {
		return MasterService{Private: private, Unpriv: unpriv, Chroot: "n", Wakeup: wakeup, MaxProc: maxproc, Command: command}
	}
	services := map[string]MasterService{
		"smtp/inet":          svc("n", "-", "-", "-", "smtpd"),
		"pickup/unix":        svc("n", "-", "60", "1", "pickup"),
		"cleanup/unix":       svc("n", "-", "-", "0", "cleanup"),
		"qmgr/unix":          svc("n", "-", "300", "1", "qmgr"),
		"tlsmgr/unix":        svc("-", "-", "1000?", "1", "tlsmgr"),
		"rewrite/unix":       svc("-", "-", "-", "-", "trivial-rewrite"),
		"bounce/unix":        svc("-", "-", "-", "0", "bounce"),
		"defer/unix":         svc("-", "-", "-", "0", "bounce"),
		"trace/unix":         svc("-", "-", "-", "0", "bounce"),
		"verify/unix":        svc("-", "-", "-", "1", "verify"),
		"flush/unix":         svc("n", "-", "1000?", "0", "flush"),
		"proxymap/unix":      svc("-", "-", "-", "-", "proxymap"),
		"proxywrite/unix":    svc("-", "-", "-", "1", "proxymap"),
		"smtp/unix":          svc("-", "-", "-", "-", "smtp"),
		"relay/unix":         svc("-", "-", "-", "-", "smtp"),
		"showq/unix":         svc("n", "-", "-", "-", "showq"),
		"error/unix":         svc("-", "-", "-", "-", "error"),
		"retry/unix":         svc("-", "-", "-", "-", "error"),
		"discard/unix":       svc("-", "-", "-", "-", "discard"),
		"local/unix":         svc("-", "n", "-", "-", "local"),
		"virtual/unix":       svc("-", "n", "-", "-", "virtual"),
		"lmtp/unix":          svc("-", "-", "-", "-", "lmtp"),
		"anvil/unix":         svc("-", "-", "-", "1", "anvil"),
		"scache/unix":        svc("-", "-", "-", "1", "scache"),
		"postlog/unix-dgram": svc("n", "-", "-", "1", "postlogd"),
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

// CheckMaster checks master.cf as a hook left it.
func CheckMaster(doc Patched) error {
	services, ok := doc["services"].(map[string]any)
	if !ok {
		return errors.New("master.cf needs its services")
	}
	var errs []error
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
// local.conf beside smtpd.conf.
const LocalSASLName = "local"

// SASLConfig is Cyrus SASL's smtpd.conf for Postfix: passwords are checked
// by the mail service, over saslauthd's protocol.
func SASLConfig() []byte { return saslConfig(mailauth.SocketPostfixSASL) }

// LocalSASLConfig is local.conf, for the loopback submission port, whose
// sign-ins the mail service checks on a socket of their own: the panel's
// sender signs in there alone.
func LocalSASLConfig() []byte { return saslConfig(mailauth.SocketPostfixLocalSASL) }

func saslConfig(socket string) []byte {
	return []byte(header("#") +
		"pwcheck_method: saslauthd\n" +
		"saslauthd_path: " + mailauth.SocketPath(socket) + "\n" +
		"mech_list: PLAIN LOGIN\n")
}
