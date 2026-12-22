package mailauth

import (
	"bufio"
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var quiet = slog.New(slog.DiscardHandler)

func writeJSON(t testing.TB, path string, v any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// fixture writes a data directory with a server, a domain, two mailboxes,
// an app password, an alias and an account.
func fixture(t testing.TB) (string, *Store) {
	t.Helper()
	dir := t.TempDir()
	writeJSON(t, ServerFile(dir), Server{
		Hostname: "mail.example.net", SRSDomain: "mail.example.net", SRSSecrets: []string{"srs-secret"},
		TokenKeys: []string{"token-key"}, FingerprintKey: "fp-key", AdminHash: HashPassword("admin pass", []byte("admin-salt-12345")),
		Platform: PlatformSender{Username: "racksail-platform", Hash: HashPassword("platform pass", []byte("platform-salt-123")), From: []string{"racksail@mail.example.net"}},
		Cyrus: CyrusSenders{
			Sieve: Login{Username: SieveSender, Hash: HashPassword("sieve pass", []byte("sieve-salt-123456"))},
			JMAP:  Login{Username: JMAPSender, Hash: HashPassword("jmap pass", []byte("jmap-salt-1234567"))},
		},
		ReportsAddress: "reports@mail.example.net", Postmaster: []string{"admin@example.org"},
		Limits:    Limits{MailboxPerHour: 3, AccountPerHour: 5, RecipientsPerMessage: 10},
		Relay:     &Relay{Host: "smtp.relay.example", Port: 587, Username: "relayuser", Password: "relaypass"},
		Transport: "smtp-mail0:",
	})
	writeJSON(t, DomainFile(dir, "example.com"), Domain{Name: "example.com", ID: "mdom_01jaaaaaaaaaaaaaaaaaaaaaaa", Account: "acct_01jaaaaaaaaaaaaaaaaaaaaaaa", CatchAll: "jo@example.com", Transport: "smtp-mail1:"})
	writeJSON(t, DomainFile(dir, "suspended.example"), Domain{Name: "suspended.example", Suspended: true})
	writeJSON(t, MailboxFile(dir, "jo@example.com"), Mailbox{Address: "jo@example.com", Account: "acct_01jaaaaaaaaaaaaaaaaaaaaaaa", Hash: HashPassword("correct horse", []byte("jo-salt-12345678"))})
	writeJSON(t, MailboxFile(dir, "old@example.com"), Mailbox{Address: "old@example.com", Hash: "{SHA512-CRYPT}$6$saltstring$svn8UoSVapNtMuq1ukKS4tPQd8iKwSMHWjl/O817G3uBnIFNjnQJuesI68u4OTLiBFdcbYEdFCoEOfaS35inz1"})
	writeJSON(t, MailboxFile(dir, "ann@suspended.example"), Mailbox{Address: "ann@suspended.example", Hash: HashPassword("ann pass", []byte("ann-salt-12345678"))})
	writeJSON(t, AppPasswordFile(dir, "jo@example.com", "mapp_01jaaaaaaaaaaaaaaaaaaaaaaa"), AppPassword{
		ID: "mapp_01jaaaaaaaaaaaaaaaaaaaaaaa", Name: "phone", Hash: HashPassword("app-pass-1234", []byte("app-salt-12345678")),
		Fingerprint: Fingerprint("fp-key", "app-pass-1234"), Services: []string{ServiceIMAP},
	})
	writeJSON(t, AliasFile(dir, "sales@example.com"), Alias{Address: "sales@example.com", Destinations: []string{"jo@example.com", "out@elsewhere.example"}})
	writeJSON(t, AccountFile(dir, "acct_01jaaaaaaaaaaaaaaaaaaaaaaa"), Account{ID: "acct_01jaaaaaaaaaaaaaaaaaaaaaaa", Slug: "acme", PerHour: 4})
	return dir, NewStore(dir)
}

func TestCryptVectors(t *testing.T) {
	ctx := context.Background()
	ssha := func(pw, salt string) string {
		d := sha1.Sum([]byte(pw + salt))
		return "{SSHA}" + base64.StdEncoding.EncodeToString(append(d[:], salt...))
	}
	sha256sum := sha256.Sum256([]byte("Hello world!"))
	md5sum := md5.Sum([]byte("Hello world!"))
	for _, tc := range []struct {
		hash string
		ok   bool
	}{
		// From OpenSSL's passwd -5, -1 and -6, which follow the same specifications.
		{"$5$saltstring$5B8vYYiY.CVt1RlTTf8KbXBH3hsxY/GNooZaBBGWEc5", true},
		{"{SHA256-CRYPT}$5$saltstring$5B8vYYiY.CVt1RlTTf8KbXBH3hsxY/GNooZaBBGWEc5", true},
		{"$1$saltstri$YMyguxXMBpd2TEZ.vS/3q1", true},
		{"{MD5-CRYPT}$1$saltstri$YMyguxXMBpd2TEZ.vS/3q1", true},
		{"$6$saltstring$svn8UoSVapNtMuq1ukKS4tPQd8iKwSMHWjl/O817G3uBnIFNjnQJuesI68u4OTLiBFdcbYEdFCoEOfaS35inz1", true},
		{"$1$saltstri$YMyguxXMBpd2TEZ.vS/3q2", false},
		{ssha("Hello world!", "pepper"), true},
		{ssha("Hello world?", "pepper"), false},
		{"{SHA256}" + base64.StdEncoding.EncodeToString(sha256sum[:]), true},
		{"{PLAIN-MD5}" + string(bytesHex(md5sum[:])), true},
		{"{PLAIN}Hello world!", true},
		{HashPassword("Hello world!", []byte("sixteen-byte-sal")), true},
	} {
		ok, err := Verify(ctx, tc.hash, "Hello world!")
		if err != nil || ok != tc.ok {
			t.Errorf("Verify(%q) = %v, %v; want %v", tc.hash, ok, err, tc.ok)
		}
		if !KnownHash(tc.hash) {
			t.Errorf("KnownHash(%q) is false", tc.hash)
		}
	}
	if _, err := Verify(ctx, "{UNKNOWN}abc", "x"); err == nil {
		t.Error("an unknown scheme verified")
	}
	if KnownHash("{UNKNOWN}abc") || KnownHash("plain text") {
		t.Error("KnownHash accepts what Verify doesn't read")
	}
	// The salt makes the hash, so planning twice writes the same file.
	first, second := HashPassword("pw", []byte("same-salt-123456")), HashPassword("pw", []byte("same-salt-123456"))
	if first != second {
		t.Error("HashPassword isn't deterministic for one salt")
	}
}

func bytesHex(b []byte) []byte {
	const digits = "0123456789abcdef"
	out := make([]byte, 0, len(b)*2)
	for _, c := range b {
		out = append(out, digits[c>>4], digits[c&15])
	}
	return out
}

func TestAuthenticator(t *testing.T) {
	_, st := fixture(t)
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	a := &Authenticator{Store: st, Log: quiet, Now: func() time.Time { return now }, Lockout: Lockout{Failures: 3, Window: time.Minute, Duration: time.Hour}, SitesToken: "sites token"}
	ctx := context.Background()
	token, err := MintToken("token-key", "jo@example.com", now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		on                      Listener
		user, password, service string
		ok                      bool
	}{
		{Public, "jo@example.com", "correct horse", ServiceIMAP, true},
		{Public, "JO@Example.com", "correct horse", ServiceSMTP, true},
		{Loopback, "jo@example.com", "correct horse", ServiceIMAP, true},
		{Public, "jo@example.com", "app-pass-1234", ServiceIMAP, true},
		{Public, "jo@example.com", "app-pass-1234", ServiceSMTP, false},
		{Public, "jo@example.com", token, ServiceIMAP, true},
		{Public, "jo@example.com", token, ServicePOP3, false},
		{Public, "old@example.com", "Hello world!", ServiceIMAP, true},
		{Public, "ann@suspended.example", "ann pass", ServiceIMAP, false},
		{Public, "nobody@example.com", "whatever", ServiceIMAP, false},
		{Loopback, AdminUser, "admin pass", ServiceIMAP, true},
		{Public, AdminUser, "admin pass", ServiceIMAP, false},
		{Loopback, "racksail-platform", "platform pass", ServiceSMTP, true},
		{Public, "racksail-platform", "platform pass", ServiceSMTP, false},
		{Loopback, "racksail-platform", "platform pass", ServiceIMAP, false},
		// Cyrus signs in where it sends its mailboxes' mail, and nobody
		// else signs in there.
		{Cyrus, SieveSender, "sieve pass", ServiceSMTP, true},
		{Cyrus, JMAPSender, "jmap pass", ServiceSMTP, true},
		{Cyrus, JMAPSender, "sieve pass", ServiceSMTP, false},
		{Loopback, SieveSender, "sieve pass", ServiceSMTP, false},
		{Public, JMAPSender, "jmap pass", ServiceSMTP, false},
		{Cyrus, SieveSender, "sieve pass", ServiceIMAP, false},
		{Cyrus, "jo@example.com", "correct horse", ServiceSMTP, false},
		{Cyrus, "racksail-platform", "platform pass", ServiceSMTP, false},
		{Cyrus, AdminUser, "admin pass", ServiceSMTP, false},
		// The service signs in where it sends sites' mail, and nobody
		// else signs in there.
		{Sites, SitesSender, "sites token", ServiceSMTP, true},
		{Sites, SitesSender, "sites token ", ServiceSMTP, false},
		{Sites, SitesSender, "sites token", ServiceIMAP, false},
		{Loopback, SitesSender, "sites token", ServiceSMTP, false},
		{Public, SitesSender, "sites token", ServiceSMTP, false},
		{Cyrus, SitesSender, "sites token", ServiceSMTP, false},
		{Sites, "jo@example.com", "correct horse", ServiceSMTP, false},
		{Sites, "racksail-platform", "platform pass", ServiceSMTP, false},
		{Sites, SieveSender, "sieve pass", ServiceSMTP, false},
		{Sites, AdminUser, "admin pass", ServiceSMTP, false},
	} {
		if got := a.CheckOn(ctx, tc.on, tc.user, tc.password, tc.service); got != tc.ok {
			t.Errorf("CheckOn(%v, %s, %s, %s) = %v", tc.on, tc.user, tc.password, tc.service, got)
		}
	}
	// No number of failures locks the server's own names out.
	for range 20 {
		a.CheckOn(ctx, Public, AdminUser, "wrong", ServiceIMAP)
		a.CheckOn(ctx, Loopback, AdminUser, "wrong", ServiceIMAP)
		a.CheckOn(ctx, Public, "racksail-platform", "wrong", ServiceSMTP)
		a.CheckOn(ctx, Cyrus, SieveSender, "wrong", ServiceSMTP)
		a.CheckOn(ctx, Sites, SitesSender, "wrong", ServiceSMTP)
	}
	if !a.CheckOn(ctx, Loopback, AdminUser, "admin pass", ServiceIMAP) || !a.CheckOn(ctx, Loopback, "racksail-platform", "platform pass", ServiceSMTP) ||
		!a.CheckOn(ctx, Cyrus, SieveSender, "sieve pass", ServiceSMTP) || !a.CheckOn(ctx, Sites, SitesSender, "sites token", ServiceSMTP) {
		t.Error("failures locked the server's own names out")
	}
	// Without a password of its own, the service's name signs in nowhere.
	if (&Authenticator{Store: st, Log: quiet}).CheckOn(ctx, Sites, SitesSender, "sites token", ServiceSMTP) {
		t.Error("the service's name signed in with no password set")
	}
	// Three failures lock the name, even for the right password.
	for range 3 {
		a.Check(ctx, "old@example.com", "wrong", ServiceIMAP)
	}
	if a.Check(ctx, "old@example.com", "Hello world!", ServiceIMAP) {
		t.Error("a locked name signed in")
	}
	now = now.Add(2 * time.Hour)
	if !a.Check(ctx, "old@example.com", "Hello world!", ServiceIMAP) {
		t.Error("the lock didn't end")
	}
	if _, ok := a.Logins()["jo@example.com#mapp_01jaaaaaaaaaaaaaaaaaaaaaaa"]; !ok {
		t.Errorf("the app password's sign-in wasn't recorded: %v", a.Logins())
	}
	// Tokens for one mailbox don't open another, and expire.
	if a.Check(ctx, "old@example.com", token, ServiceIMAP) {
		t.Error("a token opened another mailbox")
	}
	if a.Check(ctx, "jo@example.com", token, ServiceIMAP) {
		t.Error("an expired token was accepted")
	}
}

func TestSASLProtocol(t *testing.T) {
	_, st := fixture(t)
	a := &Authenticator{Store: st, Log: quiet}
	client, server := net.Pipe()
	go serveSASL(context.Background(), a, Public, server)
	go WriteSASLRequest(client, SASLRequest{Login: "jo", Password: "correct horse", Service: "smtp", Realm: "example.com"})
	ok, answer, err := ReadSASLAnswer(client)
	if err != nil || !ok {
		t.Fatalf("got %v %q %v", ok, answer, err)
	}
	client, server = net.Pipe()
	go serveSASL(context.Background(), a, Public, server)
	go WriteSASLRequest(client, SASLRequest{Login: AdminUser, Password: "admin pass", Service: "imap"})
	if ok, answer, _ := ReadSASLAnswer(client); ok {
		t.Errorf("the administrator signed in on a public port: %q", answer)
	}
	client, server = net.Pipe()
	go serveSASL(context.Background(), a, Loopback, server)
	go WriteSASLRequest(client, SASLRequest{Login: AdminUser, Password: "admin pass", Service: "imap"})
	if ok, answer, _ := ReadSASLAnswer(client); !ok {
		t.Errorf("the administrator couldn't sign in on loopback: %q", answer)
	}
	client, server = net.Pipe()
	go serveSASL(context.Background(), a, Public, server)
	go WriteSASLRequest(client, SASLRequest{Login: "jo@example.com", Password: "nope", Service: "imap"})
	if ok, answer, _ := ReadSASLAnswer(client); ok || !strings.HasPrefix(answer, "NO") {
		t.Errorf("a wrong password got %q", answer)
	}
}

func TestMaps(t *testing.T) {
	_, st := fixture(t)
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	m := &Maps{Store: st, Now: func() time.Time { return now }}
	for _, tc := range []struct {
		name, key, want string
		found           bool
	}{
		{MapDomain, "example.com", "1", true},
		{MapDomain, "mail.example.net", "1", true},
		{MapDomain, "other.example", "", false},
		{MapMailbox, "jo@example.com", "example.com/jo/", true},
		{MapMailbox, "reports@mail.example.net", "reports", true},
		{MapMailbox, "zed@example.com", "", false},
		{MapAlias, "sales@example.com", "jo@example.com,out@elsewhere.example", true},
		{MapAlias, "@example.com", "jo@example.com", true},
		{MapAlias, "old@example.com", "old@example.com", true},
		{MapAlias, "postmaster@mail.example.net", "admin@example.org", true},
		{MapAlias, "racksail@mail.example.net", "admin@example.org", true},
		{MapSenders, "sales@example.com", "jo@example.com", true},
		{MapSenders, "jo@example.com", "jo@example.com", true},
		{MapSenders, "racksail@mail.example.net", "racksail-platform", true},
		{MapTransport, "jo@example.com", "smtp-mail1:", true},
		{MapTransport, "@example.com", "smtp-mail1:", true},
		{MapTransport, "ann@suspended.example", "smtp-mail0:", true},
		{MapTransport, "racksail@mail.example.net", "smtp-mail0:", true},
		{MapRelayAuth, "[smtp.relay.example]:587", "relayuser:relaypass", true},
		{MapRecipient, "reports@mail.example.net", "lmtp:unix:/run/racksail-mail/reports.sock", true},
		{MapSRSOut, "jo@example.com", "", false},
		{MapSRSOut, "racksail@mail.example.net", "", false},
		// The server's own rewritten senders, and nothing else, keep
		// their address when mail from elsewhere passes through.
		{MapSRSAll, "SRS0=abcd=AB=gmail.example=someone@mail.example.net", "", false},
		{MapSRSAll, "@example.com", "", false},
	} {
		got, found, err := m.Lookup(tc.name, tc.key)
		if err != nil || found != tc.found || got != tc.want {
			t.Errorf("Lookup(%s, %s) = %q, %v, %v; want %q, %v", tc.name, tc.key, got, found, err, tc.want, tc.found)
		}
	}
	rewritten, found, err := m.Lookup(MapSRSOut, "Someone@Gmail.example")
	if err != nil || !found || !strings.HasPrefix(rewritten, "SRS0=") || !strings.HasSuffix(rewritten, "@mail.example.net") {
		t.Fatalf("SRS forward gave %q %v %v", rewritten, found, err)
	}
	back, found, err := m.Lookup(MapSRSIn, rewritten)
	if err != nil || !found || back != "someone@gmail.example" {
		t.Errorf("SRS reverse gave %q %v %v", back, found, err)
	}
	// Mail from elsewhere claiming a domain the server hosts, or the
	// server itself, passes SPF as neither once it is passed on.
	for _, sender := range []string{"jo@example.com", "racksail@mail.example.net", "Someone@Gmail.example"} {
		rewritten, found, err := m.Lookup(MapSRSAll, sender)
		if err != nil || !found || !strings.HasPrefix(rewritten, "SRS0=") || !strings.HasSuffix(rewritten, "@mail.example.net") {
			t.Fatalf("SRS for mail passed on gave %q %v %v for %s", rewritten, found, err, sender)
		}
		back, found, err := m.Lookup(MapSRSIn, rewritten)
		if err != nil || !found || back != strings.ToLower(sender) {
			t.Errorf("SRS reverse gave %q %v %v, want %s", back, found, err, sender)
		}
	}
	// Over the wire, as Postfix asks.
	client, server := net.Pipe()
	go serveMaps(context.Background(), m, server)
	r := bufio.NewReader(client)
	go client.Write([]byte(Netstring("domain example.com") + Netstring("mailbox zed@example.com")))
	for _, want := range []string{"OK 1", "NOTFOUND "} {
		got, err := ReadNetstring(r)
		if err != nil || got != want {
			t.Errorf("got %q %v, want %q", got, err, want)
		}
	}
	client.Close()
}

func TestSRS(t *testing.T) {
	day := time.Date(2026, 10, 19, 0, 0, 0, 0, time.UTC)
	s := SRS{Domain: "fwd.example", Secrets: []string{"new", "old"}, Now: func() time.Time { return day }}
	out, ok := s.Forward("jo@origin.example")
	if !ok || !strings.HasPrefix(out, "SRS0=") {
		t.Fatalf("got %q", out)
	}
	if back, ok, err := s.Reverse(out); !ok || err != nil || back != "jo@origin.example" {
		t.Errorf("reverse gave %q %v %v", back, ok, err)
	}
	// Signed with the old secret, still accepted.
	old := SRS{Domain: "fwd.example", Secrets: []string{"old"}, Now: s.Now}
	prev, _ := old.Forward("jo@origin.example")
	if _, ok, err := s.Reverse(prev); !ok || err != nil {
		t.Errorf("an address signed with an older secret was refused: %v", err)
	}
	// Too old, or tampered with.
	later := SRS{Domain: "fwd.example", Secrets: []string{"new"}, Now: func() time.Time { return day.AddDate(0, 0, 30) }}
	if _, _, err := later.Reverse(out); err == nil {
		t.Error("an old address was accepted")
	}
	if _, _, err := s.Reverse(strings.Replace(out, "origin", "attacker", 1)); err == nil {
		t.Error("a tampered address was accepted")
	}
	// Forwarded again by another server, and back.
	other := SRS{Domain: "second.example", Secrets: []string{"other"}, Now: s.Now}
	twice, ok := other.Forward(out)
	if !ok || !strings.HasPrefix(twice, "SRS1=") {
		t.Fatalf("got %q", twice)
	}
	if back, ok, err := other.Reverse(twice); !ok || err != nil || back != out {
		t.Errorf("SRS1 reverse gave %q %v %v, want %q", back, ok, err, out)
	}
	// What the server passes on is rewritten even at its own domain,
	// unless the server rewrote it already.
	own, ok := s.Resend("postmaster@fwd.example")
	if !ok || !strings.HasPrefix(own, "SRS0=") || !strings.HasSuffix(own, "@fwd.example") {
		t.Fatalf("resending its own domain's sender gave %q", own)
	}
	if back, ok, err := s.Reverse(own); !ok || err != nil || back != "postmaster@fwd.example" {
		t.Errorf("reverse gave %q %v %v", back, ok, err)
	}
	for _, sender := range []string{own, "", "nobody"} {
		if got, ok := s.Resend(sender); ok {
			t.Errorf("Resend(%q) rewrote it as %q", sender, got)
		}
	}
	if got, ok := s.Resend("jo@origin.example"); !ok || got != out {
		t.Errorf("Resend of another domain's sender gave %q, want %q", got, out)
	}
}

func TestPolicyRates(t *testing.T) {
	_, st := fixture(t)
	p := &Policy{Store: st, Rates: NewRates(), Log: quiet}
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	ask := func(user string, rcpts string) string {
		return p.Decide(map[string]string{"sasl_username": user, "recipient_count": rcpts}, now)
	}
	if got := ask("", "1"); got != "DUNNO" {
		t.Errorf("an unauthenticated message got %q", got)
	}
	if got := ask("jo@example.com", "11"); !strings.HasPrefix(got, "REJECT") {
		t.Errorf("too many recipients got %q", got)
	}
	for i := range 3 {
		if got := ask("jo@example.com", "1"); got != "DUNNO" {
			t.Fatalf("message %d got %q", i, got)
		}
	}
	if got := ask("jo@example.com", "1"); !strings.HasPrefix(got, "DEFER_IF_PERMIT") {
		t.Errorf("the fourth message of the hour got %q", got)
	}
	now = now.Add(61 * time.Minute)
	if got := ask("jo@example.com", "1"); got != "DUNNO" {
		t.Errorf("an hour later got %q", got)
	}
	if snap := p.Rates.Snapshot(now); snap["mailbox:jo@example.com"] != 1 || snap["account:acct_01jaaaaaaaaaaaaaaaaaaaaaaa"] != 1 {
		t.Errorf("snapshot %v", snap)
	}
}

// Cyrus sends its mailboxes' mail signed in as itself, naming the mailbox
// in AUTH=: the mailbox has to be one that may send, what mail apps
// submit over JMAP is held to its addresses, Rspamd learns which it is,
// and its rates count the mail.
func TestPolicyHoldsCyrusToItsMailboxes(t *testing.T) {
	_, st := fixture(t)
	p := &Policy{Store: st, Rates: NewRates(), Log: quiet}
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	ask := func(user, mailbox, sender, state string) string {
		return p.Decide(map[string]string{
			"sasl_username": user, "sasl_sender": mailbox, "sender": sender, "protocol_state": state, "recipient_count": "1",
			"client_address": "127.0.0.1",
		}, now)
	}
	prepend := "PREPEND " + MailboxHeader + ": jo@example.com"
	for _, tc := range []struct {
		user, mailbox, sender, want string
	}{
		// An automatic reply, and a redirect keeping its sender.
		{SieveSender, "jo@example.com", "", prepend},
		{SieveSender, "JO@example.com", "someone@elsewhere.example", prepend},
		// AUTH= is xtext, which may encode any character.
		{SieveSender, "jo+40example.com", "", prepend},
		{SieveSender, "j+6F@example.com", "", prepend},
		{SieveSender, "", "", "REJECT"},
		{SieveSender, "zed@example.com", "", "REJECT"},
		{SieveSender, "ann@suspended.example", "", "REJECT"},
		{SieveSender, "jo+4", "", "REJECT"},
		// A mail app's submission, from the mailbox's own addresses only.
		{JMAPSender, "jo@example.com", "jo@example.com", prepend},
		{JMAPSender, "jo@example.com", "sales@example.com", prepend},
		{JMAPSender, "jo@example.com", "", prepend},
		{JMAPSender, "jo@example.com", "old@example.com", "REJECT"},
		{JMAPSender, "jo@example.com", "racksail@mail.example.net", "REJECT"},
		{JMAPSender, "jo@example.com", "ceo@other.example", "REJECT"},
		// Nobody else is asked at DATA.
		{"jo@example.com", "old@example.com", "jo@example.com", "DUNNO"},
	} {
		got := ask(tc.user, tc.mailbox, tc.sender, "DATA")
		if got != tc.want && !(tc.want == "REJECT" && strings.HasPrefix(got, "REJECT 5.7.1 ")) {
			t.Errorf("%s for %q from %q got %q, want %q", tc.user, tc.mailbox, tc.sender, got, tc.want)
		}
	}
	if snap := p.Rates.Snapshot(now); len(snap) != 0 {
		t.Errorf("DATA counted messages: %v", snap)
	}
	// The end of the message counts it toward the mailbox's and its
	// account's rates, as the mailbox's own submissions are.
	for i := range 3 {
		if got := ask(SieveSender, "jo@example.com", "", "END-OF-MESSAGE"); got != "DUNNO" {
			t.Fatalf("message %d got %q", i, got)
		}
	}
	if got := ask(JMAPSender, "jo@example.com", "jo@example.com", "END-OF-MESSAGE"); !strings.HasPrefix(got, "DEFER_IF_PERMIT") {
		t.Errorf("the fourth message of the hour got %q", got)
	}
	if got := ask("jo@example.com", "", "jo@example.com", "END-OF-MESSAGE"); !strings.HasPrefix(got, "DEFER_IF_PERMIT") {
		t.Errorf("the mailbox's own submission after Cyrus's three got %q", got)
	}
	if got := p.Decide(map[string]string{"sasl_username": SieveSender, "sasl_sender": "ann@suspended.example", "protocol_state": "END-OF-MESSAGE"}, now); !strings.HasPrefix(got, "REJECT") {
		t.Errorf("a suspended mailbox's reply got %q", got)
	}
	if snap := p.Rates.Snapshot(now); snap["mailbox:jo@example.com"] != 3 || snap["account:acct_01jaaaaaaaaaaaaaaaaaaaaaaa"] != 3 {
		t.Errorf("snapshot %v", snap)
	}
}

func TestDecodeXtext(t *testing.T) {
	for in, want := range map[string]string{"jo@example.com": "jo@example.com", "a+2Bb@x.example": "a+b@x.example", "+3D": "="} {
		if got, ok := decodeXtext(in); !ok || got != want {
			t.Errorf("decodeXtext(%q) = %q, %v", in, got, ok)
		}
	}
	for _, in := range []string{"a+", "a+2", "a+ZZb"} {
		if _, ok := decodeXtext(in); ok {
			t.Errorf("decodeXtext(%q) passed", in)
		}
	}
}

func TestPolicyRefusesTheServerOnPort25(t *testing.T) {
	_, st := fixture(t)
	own := netip.MustParseAddr("203.0.113.10")
	p := &Policy{Store: st, Rates: NewRates(), Log: quiet, Own: func(ip netip.Addr) bool { return ip == own }}
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	for addr, want := range map[string]string{
		// A site that connects to the server's public or LAN address comes
		// from that address, and loopback is the server's too.
		"203.0.113.10":        OwnRefused,
		"::ffff:203.0.113.10": OwnRefused,
		"127.0.0.2":           OwnRefused,
		"::1":                 OwnRefused,
		"198.51.100.7":        "DUNNO",
		"":                    "DUNNO",
	} {
		if got := p.Decide(map[string]string{"client_address": addr, "recipient_count": "1"}, now); got != want {
			t.Errorf("mail from %q got %q, want %q", addr, got, want)
		}
	}
	// Signing in is how what runs on the server sends.
	signed := map[string]string{"client_address": "203.0.113.10", "sasl_username": "jo@example.com", "recipient_count": "1"}
	if got := p.Decide(signed, now); got != "DUNNO" {
		t.Errorf("a signed-in mailbox on the server's address got %q", got)
	}
	// Without a list, the server's interfaces decide: loopback is always one.
	if !(&Policy{}).own("127.0.0.1") || (&Policy{}).own("192.0.2.200") {
		t.Error("the interfaces' addresses aren't looked at")
	}
}

func TestReportsOverLMTP(t *testing.T) {
	_, st := fixture(t)
	dir := t.TempDir()
	rp := &Reports{Store: st, Dir: dir, MaxQueued: 10}
	client, server := net.Pipe()
	go serveLMTP(context.Background(), rp, server)
	r := bufio.NewReader(client)
	read := func() string {
		var lines []string
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, strings.TrimSpace(line))
			if len(line) > 3 && line[3] == ' ' {
				return strings.Join(lines, "\n")
			}
		}
	}
	send := func(s string) { client.Write([]byte(s + "\r\n")) }
	read()
	for _, step := range []struct{ send, want string }{
		{"LHLO postfix", "250"},
		{"MAIL FROM:<dmarc@example.org>", "250"},
		{"RCPT TO:<someone@example.com>", "550"},
		{"RCPT TO:<Reports@mail.example.net>", "250"},
		{"DATA", "354"},
		{"Subject: Report domain: example.com\r\n\r\n..dot\r\n.", "250"},
		{"QUIT", "221"},
	} {
		send(step.send)
		if got := read(); !strings.Contains(got, step.want) {
			t.Fatalf("%s: got %q", step.send, got)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("%d reports kept", len(entries))
	}
	data, _ := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if !bytes.Contains(data, []byte("\n.dot\n")) {
		t.Errorf("dot-stuffing wasn't undone: %q", data)
	}
}

func TestTokens(t *testing.T) {
	now := time.Now()
	tok, err := MintToken("k1", "jo@example.com", now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if addr, ok := TokenAddress(tok); !ok || addr != "jo@example.com" {
		t.Errorf("TokenAddress gave %q", addr)
	}
	if err := VerifyToken([]string{"k2", "k1"}, tok, "jo@example.com", now); err != nil {
		t.Error(err)
	}
	if err := VerifyToken([]string{"k2"}, tok, "jo@example.com", now); err == nil {
		t.Error("a token signed with another key was accepted")
	}
	long, _ := MintToken("k1", "jo@example.com", now.Add(48*time.Hour))
	if err := VerifyToken([]string{"k1"}, long, "jo@example.com", now); err == nil {
		t.Error("a token valid for two days was accepted")
	}
}

func TestIMAPParsing(t *testing.T) {
	line := []byte("* 3 FETCH (UID 12 FLAGS (\\Seen $Forwarded) INTERNALDATE \"17-Jul-1996 02:44:25 -0700\" RFC822.SIZE 11 BODY[HEADER.FIELDS (MESSAGE-ID)] {24}\r\nMessage-ID: <a@b.c>\r\n\r\n BODY[] NIL)")
	values, err := parseIMAP(line)
	if err != nil {
		t.Fatal(err)
	}
	data := values[3].([]any)
	if atom(data[0]) != "UID" || atom(data[1]) != "12" || atom(data[8]) != "BODY[HEADER.FIELDS (MESSAGE-ID)]" {
		t.Fatalf("parsed %#v", data)
	}
	if got := headerValue(data[9], "message-id"); got != "<a@b.c>" {
		t.Errorf("Message-ID %q", got)
	}
	if data[11] != nil {
		t.Errorf("NIL parsed as %#v", data[11])
	}
	if n, ok := literalLength([]byte("* 1 FETCH (BODY[] {120+}")); !ok || n != 120 {
		t.Errorf("literal length %d %v", n, ok)
	}
}

func TestMaildirNames(t *testing.T) {
	for rel, want := range map[string]string{"": "INBOX", ".Sent": "Sent", ".Projects.2026": "Projects/2026", ".INBOX.Drafts": "Drafts"} {
		if got, ok := MaildirFolder(rel); !ok || got != want {
			t.Errorf("MaildirFolder(%q) = %q, %v", rel, got, ok)
		}
	}
	for _, bad := range []string{"cur", ".Bad..Name", "a/b"} {
		if _, ok := MaildirFolder(bad); ok {
			t.Errorf("MaildirFolder(%q) is a folder", bad)
		}
	}
	flags, deleted := MaildirFlags("1700000000.M1P2.host:2,FRS")
	if deleted || strings.Join(flags, " ") != `\Flagged \Answered \Seen` {
		t.Errorf("flags %v %v", flags, deleted)
	}
	if _, deleted := MaildirFlags("x:2,ST"); !deleted {
		t.Error("T didn't mark a message deleted")
	}
	if d := MaildirDate("1700000000.M1P2.host", time.Time{}); d.Unix() != 1700000000 {
		t.Errorf("date %v", d)
	}
}

func TestAddresses(t *testing.T) {
	for _, ok := range []string{"jo@example.com", "first.last+tag@sub.example.co"} {
		if !ValidAddress(ok) {
			t.Errorf("%s isn't valid", ok)
		}
	}
	for _, bad := range []string{"Jo@example.com", "jo@", "@example.com", "a/b@example.com", "jo@exa_mple.com", "jo..x@example.com", "../x@example.com"} {
		if ValidAddress(bad) {
			t.Errorf("%s is valid", bad)
		}
	}
	if got := CyrusName("jo@example.com", "Sent"); got != "user/jo/Sent@example.com" {
		t.Errorf("CyrusName %q", got)
	}
	if got := remoteFolder("INBOX.Sent", "."); got != "Sent" {
		t.Errorf("remoteFolder %q", got)
	}
}
