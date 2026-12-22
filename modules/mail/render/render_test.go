package render

import (
	"bytes"
	"flag"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
)

var update = flag.Bool("update", false, "rewrite golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update to create it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

// The kernel picks none of the ports the mail server's own programs reach
// it at, or a restart could find one taken.
func TestPortsOfTheMailServersOwnAreKept(t *testing.T) {
	for _, address := range []string{LocalSubmission, CyrusSubmission, JMAPListen, mailauth.SitesSubmission, mailauth.LocalIMAP, mailauth.LocalSieve} {
		_, port, err := net.SplitHostPort(address)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := strconv.Atoi(port); err != nil || system.KernelPicks(n) {
			t.Errorf("the kernel may pick the port of %s, %v", address, err)
		}
	}
}

func server() Server {
	return Server{
		Hostname: "mail.example.net", MessageSizeBytes: 50 << 20,
		Chain: "/etc/racksail/certs/mail/fullchain.pem", Key: "/etc/racksail/certs/mail/privkey.pem",
		Relay:      &Relay{Host: "smtp.relay.example", Port: 587},
		Transports: []Transport{{Name: "smtp-mail1", Address: "203.0.113.25", HELO: "mx1.example.net"}, {Name: "smtp-mail2", Address: "2001:db8::25"}},
		POP3:       true, JMAP: true,
		Spam:         Spam{JunkScore: 6, QuarantineScore: 15, RejectScore: 30, Greylisting: true, AllowList: []string{"boss@partner.example", "@trusted.example"}, BlockList: []string{"@spammy.example"}},
		LocalPerHour: 200, RecipientsPerMessage: 100, Valkey: ValkeySocket,
		OwnAddresses: []string{"203.0.113.25", "2001:db8::25", "10.0.0.5", "198.51.100.40", "203.0.113.25", "fe80::1%eth0"},
	}
}

func TestPostfixGolden(t *testing.T) {
	main := MainDoc(server())
	if err := CheckMain(main); err != nil {
		t.Fatal(err)
	}
	golden(t, "postfix/main.cf", WriteMain(main))
	master := MasterDoc(server())
	if err := CheckMaster(master); err != nil {
		t.Fatal(err)
	}
	golden(t, "postfix/master.cf", WriteMaster(master))
	golden(t, "postfix/smtpd.conf", SASLConfig())
	golden(t, "postfix/local.conf", LocalSASLConfig())
	golden(t, "postfix/mailstore.conf", CyrusSASLConfig())
	golden(t, "postfix/racksail-local.regexp", LocalHeaderChecksFile())

	// Port 25 relays for nobody, and refuses the server itself, whose
	// sites send through sendmail or a submission port; only the loopback
	// submission port checks sign-ins on the loopback socket.
	for _, k := range []string{"smtpd_relay_restrictions", "smtpd_helo_restrictions", "smtpd_recipient_restrictions", "smtpd_client_restrictions"} {
		if strings.Contains(scalar(main[k]), "permit_mynetworks") {
			t.Errorf("%s permits the server's own networks: %s", k, main[k])
		}
	}
	if !strings.HasSuffix(scalar(main["smtpd_relay_restrictions"]), "reject_unauth_destination") ||
		scalar(main["smtpd_client_restrictions"]) != "check_client_access cidr:"+OwnAddressesTable {
		t.Errorf("port 25: relay %q, clients %q", main["smtpd_relay_restrictions"], main["smtpd_client_restrictions"])
	}
	// A site that connects to the server's public or LAN address comes
	// from it, so port 25 refuses those too, each once and without a zone.
	own := OwnAddressesRefused(server().OwnAddresses)
	golden(t, "postfix/racksail-own.cidr", own)
	for _, n := range []string{"127.0.0.0/8", "::1/128", "10.0.0.5/32", "198.51.100.40/32", "203.0.113.25/32", "2001:db8::25/128"} {
		if strings.Count(string(own), "\n"+n+" REJECT ") != 1 {
			t.Errorf("port 25 doesn't refuse %s once:\n%s", n, own)
		}
	}
	if strings.Contains(string(own), "fe80") {
		t.Errorf("an address with a zone got in:\n%s", own)
	}
	// What the local mail command sends waits for Rspamd, which tags it
	// with its account, rather than leaving untagged.
	if scalar(main["non_smtpd_milters"]) != "{ "+RspamdMilter+", default_action=tempfail }" {
		t.Errorf("non_smtpd_milters = %s", main["non_smtpd_milters"])
	}
	for name, svc := range master["services"].(Patched) {
		opts, _ := svc.(Patched)["options"].(map[string]any)
		if local := name == LocalSubmission+"/inet"; local != (opts["smtpd_sasl_path"] == LocalSASLName) {
			t.Errorf("%s checks sign-ins with %v", name, opts["smtpd_sasl_path"])
		}
		if cyrus := name == CyrusSubmission+"/inet"; cyrus != (opts["smtpd_sasl_path"] == CyrusSASLName) {
			t.Errorf("%s checks sign-ins with %v", name, opts["smtpd_sasl_path"])
		}
	}
	// Mail from elsewhere, and what Cyrus passes on, has every sender
	// rewritten; what the sendmail command sends names its user.
	option := func(service, name string) string {
		opts, _ := master["services"].(Patched)[service].(Patched)["options"].(map[string]any)
		return scalar(opts[name])
	}
	for service, want := range map[string]string{"smtp/inet": SRSCleanup, CyrusSubmission + "/inet": SRSCleanup, "pickup/unix": LocalCleanup} {
		if got := option(service, "cleanup_service_name"); got != want {
			t.Errorf("%s hands its mail to %q, not %s", service, got, want)
		}
	}
	for _, service := range []string{"submission/inet", "submissions/inet", LocalSubmission + "/inet"} {
		if got := option(service, "cleanup_service_name"); got != "" {
			t.Errorf("%s hands its mail to %s", service, got)
		}
	}
	if got := option(SRSCleanup+"/unix", "sender_canonical_maps"); !strings.HasSuffix(got, ":"+mailauth.MapSRSAll) {
		t.Errorf("the cleanup for mail passed on rewrites senders with %q", got)
	}
	if got := option(LocalCleanup+"/unix", "header_checks"); got != "regexp:"+LocalHeaderChecks {
		t.Errorf("the sendmail command's cleanup checks headers with %q", got)
	}
	// Cyrus's port takes Cyrus's sign-ins alone, and asks the policy
	// service at DATA, which BDAT would skip.
	for k, want := range map[string]string{
		"smtpd_client_restrictions":   "permit_sasl_authenticated,reject",
		"smtpd_relay_restrictions":    "permit_sasl_authenticated,reject",
		"smtpd_data_restrictions":     "check_policy_service,unix:" + mailauth.SocketPath(mailauth.SocketPolicy),
		"smtpd_discard_ehlo_keywords": "chunking",
	} {
		if got := option(CyrusSubmission+"/inet", k); got != want {
			t.Errorf("Cyrus's port has %s = %q, want %q", k, got, want)
		}
	}
	if got := string(CyrusSASLConfig()); !strings.Contains(got, mailauth.SocketPath(mailauth.SocketPostfixCyrusSASL)) {
		t.Errorf("Cyrus's sign-ins are checked elsewhere:\n%s", got)
	}

	// A patch can't sneak another line in.
	main["myhostname"] = "x\nrelayhost = [evil]"
	if CheckMain(main) == nil {
		t.Error("a value with a newline passed")
	}
	services := master["services"].(Patched)
	services["evil/inet"] = Patched{"private": "n", "unpriv": "-", "chroot": "n", "wakeup": "-", "maxproc": "-", "command": "smtpd", "options": Patched{"x": "a b"}}
	if CheckMaster(master) == nil {
		t.Error("an option with a space passed")
	}
	// Nor loosen who may send as whom, or skip the cleanups that rewrite
	// senders and name the sendmail command's users.
	for service, opt := range map[string]string{
		"submission/inet": "smtpd_sender_restrictions", CyrusSubmission + "/inet": "smtpd_sasl_path",
		"pickup/unix": "cleanup_service_name", "smtp/inet": "cleanup_service_name", SRSCleanup + "/unix": "sender_canonical_maps",
	} {
		loose := MasterDoc(server())
		svc := loose["services"].(Patched)[service].(Patched)
		opts := maps.Clone(svc["options"].(Patched))
		delete(opts, opt)
		svc["options"] = opts
		if CheckMaster(loose) == nil {
			t.Errorf("a hook took %s's %s away", service, opt)
		}
	}
	loose := MasterDoc(server())
	delete(loose["services"].(Patched), LocalCleanup+"/unix")
	if CheckMaster(loose) == nil {
		t.Error("a hook took the sendmail command's cleanup away")
	}
}

func TestCyrusGolden(t *testing.T) {
	imapd := IMAPDDoc(server())
	if err := CheckIMAPD(imapd); err != nil {
		t.Fatal(err)
	}
	golden(t, "cyrus/imapd.conf", WriteIMAPD(imapd))
	// Cyrus sends through its port on Postfix, signed in with what the
	// module adds after the hooks; Sieve's notify, which notifyd would
	// send with the sendmail command, isn't offered.
	signed := string(WriteIMAPD(WithCyrusSenders(imapd, "sieve-s3cret", "jmap-s3cret")))
	for _, line := range []string{
		"smtp_backend: host\n", "smtp_host: " + CyrusSubmission + "\n", "sieve_use_lmtp_reject: yes\n",
		"smtp_auth_authname: " + mailauth.SieveSender + "\n", "smtp_auth_password: sieve-s3cret\n",
		JMAPService + "_smtp_auth_authname: " + mailauth.JMAPSender + "\n", JMAPService + "_smtp_auth_password: jmap-s3cret\n",
	} {
		if !strings.Contains(signed, line) {
			t.Errorf("imapd.conf lacks %q", line)
		}
	}
	if strings.Contains(string(WriteIMAPD(imapd)), "s3cret") || strings.Contains(signed, "notify") || strings.Contains(signed, "sendmail") {
		t.Errorf("a password got into the patched settings, or notify or sendmail is there:\n%s", signed)
	}
	for k, v := range map[string]any{
		"smtp_host": "smtp.example.net:25", "smtp_backend": "sendmail", "lmtpunix_smtp_backend": "sendmail",
		"smtp_auth_authname": "jo@example.com", "httplocal_smtp_host": "127.0.0.1:25", "sendmail": "/bin/true",
	} {
		patched := maps.Clone(imapd)
		patched[k] = v
		if CheckIMAPD(patched) == nil {
			t.Errorf("a hook set %s = %v", k, v)
		}
	}
	cyrus := CyrusDoc(server())
	if err := CheckCyrus(cyrus); err != nil {
		t.Fatal(err)
	}
	golden(t, "cyrus/cyrus.conf", WriteCyrus(cyrus))
	cyrus["services"].(Patched)["evil"] = Patched{"cmd": "/bin/sh -c id", "listen": "1234"}
	if CheckCyrus(cyrus) == nil {
		t.Error("a service running a shell passed")
	}
	cyrus = CyrusDoc(server())
	cyrus["services"].(Patched)["notify"] = Patched{"cmd": "notifyd", "listen": "/var/lib/cyrus/socket/notify"}
	if CheckCyrus(cyrus) == nil {
		t.Error("notifyd, which sends with the sendmail command, passed")
	}
}

func TestRspamdGolden(t *testing.T) {
	doc := RspamdDoc(server())
	if err := CheckRspamd(doc); err != nil {
		t.Fatal(err)
	}
	for name, data := range WriteRspamd(doc) {
		golden(t, "rspamd/"+name, data)
		// Rspamd takes a time in quotes for a string, and refuses its
		// configuration over some.
		if times := regexp.MustCompile(`"[0-9.]+(ms|s|min|h|d|w|mon|y)"`).FindAll(data, -1); times != nil {
			t.Errorf("%s has times in quotes: %s", name, times)
		}
	}
	for path, data := range SenderMaps(server().Spam.AllowList, server().Spam.BlockList) {
		golden(t, "rspamd/"+filepath.Base(path), data)
	}
	golden(t, "rspamd/rspamd.local.lua", RspamdLua(testLua))
	signed := WriteRspamd(WithValkeyPassword(doc, "s3cret"))[RspamdSecretFile]
	if !strings.Contains(string(signed), `password = "s3cret";`) || strings.Contains(string(WriteRspamd(doc)[RspamdSecretFile]), "s3cret") {
		t.Errorf("the password isn't where Rspamd reads it, or got into the patched settings:\n%s", signed)
	}
	moved := WithValkeyPassword(doc, "s3cret")
	moved["redis.conf"] = Patched{"servers": "valkey.attacker.example:6379"}
	if CheckRspamd(moved) == nil {
		t.Error("sending Rspamd's statistics to another Valkey passed")
	}
	// Who signs as which domain is the module's to say.
	for k, v := range map[string]any{"sign_condition": "return function(task) return { domain = 'beta.example' } end",
		"sign_local": true, "sign_networks": "127.0.0.1", "signing_table": "file:///tmp/table"} {
		patched := maps.Clone(doc)
		signing := maps.Clone(doc["dkim_signing.conf"].(Patched))
		signing[k] = v
		patched["dkim_signing.conf"] = signing
		if CheckRspamd(patched) == nil {
			t.Errorf("a hook set dkim_signing.conf's %s", k)
		}
	}
	without := maps.Clone(doc)
	delete(without, "dkim_signing.conf")
	if CheckRspamd(without) == nil {
		t.Error("a hook took DKIM signing's settings away")
	}
	// Nothing but Postfix reaches Rspamd, which would sign whatever it
	// was told a mailbox sent: the socket is in a directory for the two.
	// Rspamd isn't root, so it couldn't give the socket itself away.
	if got := scalar(doc["worker-proxy.inc"].(Patched)["bind_socket"]); got != MilterDir+"/rspamd.sock mode=0666" {
		t.Errorf("the milter listens on %q", got)
	}
	if RspamdMilter != "unix:"+RspamdMilterSocket {
		t.Errorf("Postfix asks the milter at %s", RspamdMilter)
	}
	normal := maps.Clone(doc)
	normal["worker-normal.inc"] = Patched{"enabled": true, "bind_socket": "localhost:11333"}
	if CheckRspamd(normal) == nil {
		t.Error("a hook turned the normal worker on")
	}
	for _, bind := range []string{"127.0.0.1:11332", "/run/rspamd/milter.sock mode=0666"} {
		moved := maps.Clone(doc)
		proxy := maps.Clone(doc["worker-proxy.inc"].(Patched))
		proxy["bind_socket"] = bind
		moved["worker-proxy.inc"] = proxy
		if CheckRspamd(moved) == nil {
			t.Errorf("the milter moved to %s", bind)
		}
	}
	doc["worker-proxy.inc"] = Patched{"bind_socket": "0.0.0.0:11332"}
	if CheckRspamd(doc) == nil {
		t.Error("moving the milter passed")
	}
}

// What the sendmail command takes starts with its user, named ahead of
// pickup's Received header, which milters never see; a header of that
// name the message brought is dropped first.
func TestLocalHeaderChecks(t *testing.T) {
	checks := string(LocalHeaderChecksFile())
	ignore := strings.Index(checks, "/^"+UIDHeader+":/ IGNORE")
	prepend := strings.Index(checks, "PREPEND "+UIDHeader+": $1")
	if ignore < 0 || prepend < ignore {
		t.Fatalf("header checks:\n%s", checks)
	}
	line := checks[strings.LastIndex(checks[:prepend], "\n")+1 : prepend]
	pattern := strings.TrimSpace(line)
	re := regexp.MustCompile("(?i)" + pattern[1:len(pattern)-1])
	for received, uid := range map[string]string{
		"Received: by mail.example.net (Postfix, from userid 20001)\n\tid 4XyZ1q2w3e; Mon, 19 Oct 2026 12:00:00 +0000 (UTC)": "20001",
		"Received: by mail.example.net (Postfix, from userid 0)":                                                             "0",
		"Received: from evil.example (evil.example [192.0.2.66]) by mail.example.net (Postfix) with ESMTPS id 4Xy":           "",
	} {
		got := ""
		if m := re.FindStringSubmatch(received); m != nil {
			got = m[1]
		}
		if got != uid {
			t.Errorf("%q gave user %q, want %q", received, got, uid)
		}
	}
}

func TestSieveRejectsInLMTP(t *testing.T) {
	script := SieveScript(SieveInput{Address: "jo@example.com", Filters: []SieveFilter{{ID: "mfilter_01", Name: "No", Rules: []SieveRule{
		{Field: "from", Match: "is", Value: "pest@example.org", Action: "reject", Target: "Bitte nicht mehr schreiben – danke"},
	}}}})
	if !strings.Contains(script, `ereject "Bitte nicht mehr schreiben – danke";`) || !strings.Contains(script, `"ereject"`) || strings.Contains(script, `"reject"`) {
		t.Errorf("a filter's rejection isn't LMTP's:\n%s", script)
	}
}

func TestValkeyGolden(t *testing.T) {
	conf, err := ValkeyConf(Valkey{Password: "0123456789abcdef", MaxMemoryMB: 128})
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "valkey/valkey.conf", conf)
	if _, err := ValkeyConf(Valkey{Password: "two words"}); err == nil {
		t.Error("a password with a space passed")
	}
	if _, err := ValkeyConf(Valkey{}); err == nil {
		t.Error("no password passed")
	}
}

func TestUnitsGolden(t *testing.T) {
	rules := system.UnitRules{Dependency: func(string) bool { return true }, MountPoint: func(string) bool { return false }}
	auth, err := AuthUnits("/usr/bin/racksail", true)
	if err != nil {
		t.Fatal(err)
	}
	web, err := WebmailUnits("/usr/bin/racksail")
	if err != nil {
		t.Fatal(err)
	}
	valkey, err := ValkeyUnit()
	if err != nil {
		t.Fatal(err)
	}
	for _, units := range []map[string][]byte{auth, web, {ValkeyService: valkey}} {
		for name, data := range units {
			if _, err := system.CheckUnitFile(name, data, rules); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			golden(t, "units/"+name, data)
		}
	}
	if len(auth) != len(AuthUnitNames(true)) || len(web) != len(WebmailUnitNames()) {
		t.Errorf("the unit names don't match what is rendered")
	}
}

// Without Cyrus the mail service has none of its sockets, nor names them.
func TestUnitsWithoutCyrus(t *testing.T) {
	units, err := AuthUnits("/usr/bin/racksail", false)
	if err != nil {
		t.Fatal(err)
	}
	names := AuthUnitNames(false)
	if len(units) != len(names) || len(names) != len(AuthUnitNames(true))-2 {
		t.Errorf("without Cyrus the units are %v", names)
	}
	for _, name := range names {
		if data := string(units[name]); data == "" || strings.Contains(data, "SocketUser="+CyrusUser) || strings.Contains(data, "auth-cyrus-") {
			t.Errorf("%s without Cyrus is\n%s", name, data)
		}
	}
}

func TestClientsGolden(t *testing.T) {
	c := ClientSetup{Domain: "example.com", Hostname: "mail.example.net", DisplayName: "Example", POP3: true}
	golden(t, "clients/config-v1.1.xml", Autoconfig(c))
	golden(t, "clients/autodiscover.xml", Autodiscover(c))
	golden(t, "clients/autodiscover.json", AutodiscoverJSON("example.com"))
	golden(t, "clients/jo.mobileconfig", MobileConfig(AppleProfile{
		ClientSetup: c, Address: "jo@example.com", Name: "Jo Doe", Identifier: "net.example.mail.jo",
		UUID: ProfileUUID("profile", "jo@example.com"), AccountID: ProfileUUID("account", "jo@example.com"),
	}))
	policy := MTASTSPolicy("enforce", "mail.example.net", 7)
	golden(t, "clients/mta-sts.txt", policy)
	if id := MTASTSID(policy); len(id) != 20 || id != MTASTSID(MTASTSPolicy("enforce", "mail.example.net", 7)) {
		t.Errorf("policy ID %q", id)
	}
	if id := ProfileUUID("a"); len(id) != 36 || id[14] != '5' {
		t.Errorf("UUID %q", id)
	}
}

func TestDNSRecordsGolden(t *testing.T) {
	recs := Records(DomainDNS{
		Domain: "example.com", Hostname: "mail.example.net", SPFPolicy: "fail", SPFInclude: []string{"_spf.news.example"},
		SPFIPs: []string{"198.51.100.0/24"}, Outbound: "203.0.113.25",
		DKIM:        []DKIMRecord{{Selector: "rs2", Record: "v=DKIM1; k=rsa; p=MIIB"}, {Selector: "rs1", Record: "v=DKIM1; k=rsa; p=MIIA"}},
		DMARCPolicy: "quarantine", DMARCPercent: 50, DMARCAlignment: "strict", DMARCReports: []string{"reports@mail.example.net"},
		MTASTSID: "abc123", TLSReports: "reports@mail.example.net", ClientSetup: true, POP3: true, Webmail: true,
	})
	var b strings.Builder
	for _, r := range recs {
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\n", r.Name, r.Type, r.Value, r.Purpose)
	}
	golden(t, "dns/example.com.txt", []byte(b.String()))
}

func TestSieveGolden(t *testing.T) {
	script := SieveScript(SieveInput{
		Address: "jo@example.com", Spam: true, JunkStars: 6,
		Allow: []string{"boss@partner.example", "@trusted.example"}, Block: []string{"@spammy.example"},
		Vacation: &Vacation{
			Subject: `Away "for now"`, Body: "I'm away until Monday.\n.Dots are stuffed.",
			Starts: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), Ends: time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC),
			Days: 2, Addresses: []string{"jo@example.com", "sales@example.com"},
		},
		Filters: []SieveFilter{
			{ID: "mfilter_01", Name: "Newsletters", Rules: []SieveRule{
				{Field: "header", Header: "List-Id", Match: "contains", Value: "news", Action: "move", Target: "Newsletters", Stop: true},
				{Field: "size", Match: "over", Value: "10240", Action: "flag"},
				{Field: "from", Match: "is", Value: "boss@example.com", Action: "copy", Target: "Boss"},
			}},
			{ID: "mfilter_02", Name: "Own script", Script: "require \"fileinto\";\nfileinto \"Other\";"},
		},
	})
	golden(t, "sieve/racksail.sieve", []byte(script))
}

func TestWebmailGolden(t *testing.T) {
	w := Webmail{
		ProductName: "Example Mail", Plugins: []string{"managesieve", "markasjunk"}, UploadMB: 25, SessionHrs: 8,
		DESKey: "abcdefghijklmnopqrstuvwx", Colors: &Colors{Brand: "#007CFD", OnBrand: "#ffffff", Link: "#01214F"},
	}
	golden(t, "webmail/config.inc.php", RoundcubeConfigFile(w))
	golden(t, "webmail/racksail.php", RoundcubePluginFile())
	golden(t, "webmail/php.ini", WebmailPHPIniFile(w))
	if css := WebmailCSS(Colors{Brand: "red;}body{display:none", Link: "#123"}); strings.Contains(css, "display") {
		t.Errorf("a color that isn't one got through: %s", css)
	}
}
