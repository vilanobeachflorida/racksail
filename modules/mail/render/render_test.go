package render

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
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

func server() Server {
	return Server{
		Hostname: "mail.example.net", MessageSizeBytes: 50 << 20,
		Chain: "/etc/racksail/certs/mail/fullchain.pem", Key: "/etc/racksail/certs/mail/privkey.pem",
		Relay:      &Relay{Host: "smtp.relay.example", Port: 587},
		Transports: []Transport{{Name: "smtp-mail1", Address: "203.0.113.25", HELO: "mx1.example.net"}, {Name: "smtp-mail2", Address: "2001:db8::25"}},
		POP3:       true, JMAP: true,
		Spam:         Spam{JunkScore: 6, QuarantineScore: 15, RejectScore: 30, Greylisting: true, AllowList: []string{"boss@partner.example", "@trusted.example"}, BlockList: []string{"@spammy.example"}},
		LocalPerHour: 200, RecipientsPerMessage: 100, Valkey: ValkeySocket,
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

	// Port 25 relays for nobody, and refuses the server itself, whose
	// sites send through sendmail or a submission port; only the loopback
	// submission port checks sign-ins on the loopback socket.
	for _, k := range []string{"smtpd_relay_restrictions", "smtpd_helo_restrictions", "smtpd_recipient_restrictions", "smtpd_client_restrictions"} {
		if strings.Contains(scalar(main[k]), "permit_mynetworks") {
			t.Errorf("%s permits the server's own networks: %s", k, main[k])
		}
	}
	if !strings.HasSuffix(scalar(main["smtpd_relay_restrictions"]), "reject_unauth_destination") ||
		!strings.Contains(scalar(main["smtpd_client_restrictions"]), "127 = REJECT") {
		t.Errorf("port 25: relay %q, clients %q", main["smtpd_relay_restrictions"], main["smtpd_client_restrictions"])
	}
	for name, svc := range master["services"].(Patched) {
		opts, _ := svc.(Patched)["options"].(map[string]any)
		if local := name == LocalSubmission+"/inet"; local != (opts["smtpd_sasl_path"] == LocalSASLName) {
			t.Errorf("%s checks sign-ins with %v", name, opts["smtpd_sasl_path"])
		}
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
}

func TestCyrusGolden(t *testing.T) {
	imapd := IMAPDDoc(server())
	if err := CheckIMAPD(imapd); err != nil {
		t.Fatal(err)
	}
	golden(t, "cyrus/imapd.conf", WriteIMAPD(imapd))
	cyrus := CyrusDoc(server())
	if err := CheckCyrus(cyrus); err != nil {
		t.Fatal(err)
	}
	golden(t, "cyrus/cyrus.conf", WriteCyrus(cyrus))
	cyrus["services"].(Patched)["evil"] = Patched{"cmd": "/bin/sh -c id", "listen": "1234"}
	if CheckCyrus(cyrus) == nil {
		t.Error("a service running a shell passed")
	}
}

func TestRspamdGolden(t *testing.T) {
	doc := RspamdDoc(server())
	if err := CheckRspamd(doc); err != nil {
		t.Fatal(err)
	}
	for name, data := range WriteRspamd(doc) {
		golden(t, "rspamd/"+name, data)
	}
	for path, data := range SenderMaps(server().Spam.AllowList, server().Spam.BlockList) {
		golden(t, "rspamd/"+filepath.Base(path), data)
	}
	golden(t, "rspamd/rspamd.local.lua", RspamdLua())
	signed := WriteRspamd(WithValkeyPassword(doc, "s3cret"))[RspamdSecretFile]
	if !strings.Contains(string(signed), `password = "s3cret";`) || strings.Contains(string(WriteRspamd(doc)[RspamdSecretFile]), "s3cret") {
		t.Errorf("the password isn't where Rspamd reads it, or got into the patched settings:\n%s", signed)
	}
	moved := WithValkeyPassword(doc, "s3cret")
	moved["redis.conf"] = Patched{"servers": "valkey.attacker.example:6379"}
	if CheckRspamd(moved) == nil {
		t.Error("sending Rspamd's statistics to another Valkey passed")
	}
	doc["worker-proxy.inc"] = Patched{"bind_socket": "0.0.0.0:11332"}
	if CheckRspamd(doc) == nil {
		t.Error("moving the milter passed")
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
	auth, err := AuthUnits("/usr/bin/racksail")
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
	if len(auth) != len(AuthUnitNames()) || len(web) != len(WebmailUnitNames()) {
		t.Errorf("the unit names don't match what is rendered")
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
