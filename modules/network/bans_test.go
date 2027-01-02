package network

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestParseSSH(t *testing.T) {
	for msg, want := range map[string][2]string{
		"Failed password for root from 203.0.113.66 port 4242 ssh2":                                               {"203.0.113.66", "root"},
		"Failed password for invalid user admin from 2001:db8::66 port 4242 ssh2":                                 {"2001:db8::66", "admin"},
		"Failed keyboard-interactive/pam for alice from 203.0.113.67 port 22 ssh2":                                {"203.0.113.67", "alice"},
		"Invalid user oracle from 203.0.113.68 port 51234":                                                        {"203.0.113.68", "oracle"},
		"error: maximum authentication attempts exceeded for root from 203.0.113.69 port 2222 ssh2 [preauth]":     {"203.0.113.69", "root"},
		"Unable to negotiate with 203.0.113.71 port 40001: no matching key exchange method found. Their offer: x": {"203.0.113.71", ""},
	} {
		addr, user, ok := ParseSSH(msg)
		if !ok || addr.String() != want[0] || user != want[1] {
			t.Errorf("ParseSSH(%q) = %v, %q, %v", msg, addr, user, ok)
		}
	}
	for _, msg := range []string{
		"Accepted publickey for root from 203.0.113.66 port 4242 ssh2: ED25519 SHA256:x",
		"Failed publickey for root from 203.0.113.66 port 4242 ssh2",
		"Connection closed by 203.0.113.66 port 4242 [preauth]",
		"Failed password for root from not-an-address port 1 ssh2",
		"banner exchange: Connection from 203.0.113.70 port 40000: invalid format",
	} {
		if _, _, ok := ParseSSH(msg); ok {
			t.Errorf("ParseSSH(%q) found a failure", msg)
		}
	}
}

func TestParseMail(t *testing.T) {
	for msg, want := range map[string]string{
		"warning: unknown[203.0.113.80]: SASL LOGIN authentication failed: UGFzc3dvcmQ6":                                            "203.0.113.80",
		"warning: mail.example.net[2001:db8::80]: SASL PLAIN authentication failed: authentication failure":                         "2001:db8::80",
		"badlogin: host.example.net [203.0.113.81] plain [SASL(-13): authentication failure: checkpass failed]":                     "203.0.113.81",
		"imap-login: Disconnected (auth failed, 1 attempts in 2 secs): user=<a@example.com>, method=PLAIN, rip=203.0.113.82, lip=x": "203.0.113.82",
	} {
		if addr, ok := ParseMail(msg); !ok || addr.String() != want {
			t.Errorf("ParseMail(%q) = %v, %v", msg, addr, ok)
		}
	}
	if _, ok := ParseMail("connect from unknown[203.0.113.80]"); ok {
		t.Error("a connection counted as a failure")
	}
}

// sambaLine is the JSON Samba's audit log writes for a sign-in, as Samba
// 4.22 does, from the address and with the account name the client sent.
func sambaLine(t *testing.T, status, remote, account string) string {
	t.Helper()
	return sambaSignIn(t, status, remote, account, "LAPTOP")
}

// sambaSignIn is sambaLine with the computer name the client sent, in the
// order Samba writes the fields: what happened and where from before any
// name a client chose.
func sambaSignIn(t *testing.T, status, remote, account, workstation string) string {
	t.Helper()
	type authentication struct {
		Version            map[string]int `json:"version"`
		EventID            int            `json:"eventId"`
		LogonID            string         `json:"logonId"`
		LogonType          int            `json:"logonType"`
		Status             string         `json:"status"`
		LocalAddress       string         `json:"localAddress"`
		RemoteAddress      string         `json:"remoteAddress"`
		ServiceDescription string         `json:"serviceDescription"`
		AuthDescription    string         `json:"authDescription"`
		ClientDomain       string         `json:"clientDomain"`
		ClientAccount      string         `json:"clientAccount"`
		Workstation        string         `json:"workstation"`
		BecameAccount      string         `json:"becameAccount"`
		MappedAccount      string         `json:"mappedAccount"`
		PasswordType       string         `json:"passwordType"`
	}
	return sambaJSON(t, "Authentication", authentication{
		Version: map[string]int{"major": 1, "minor": 3}, EventID: 4625, LogonID: "0", LogonType: 3, Status: status,
		LocalAddress: "ipv4:192.168.1.10:445", RemoteAddress: remote, ServiceDescription: "SMB2", AuthDescription: "",
		ClientDomain: "WORKGROUP", ClientAccount: account, Workstation: workstation, MappedAccount: account, PasswordType: "NTLMv2",
	})
}

// sambaSession is the JSON Samba's audit log writes for a session it set
// up for an account, which it logs where guests are let in.
func sambaSession(t *testing.T, remote, account string) string {
	t.Helper()
	type authorization struct {
		Version             map[string]int `json:"version"`
		LocalAddress        string         `json:"localAddress"`
		RemoteAddress       string         `json:"remoteAddress"`
		ServiceDescription  string         `json:"serviceDescription"`
		AuthType            string         `json:"authType"`
		Domain              string         `json:"domain"`
		Account             string         `json:"account"`
		SID                 string         `json:"sid"`
		SessionID           string         `json:"sessionId"`
		LogonServer         string         `json:"logonServer"`
		TransportProtection string         `json:"transportProtection"`
		AccountFlags        string         `json:"accountFlags"`
	}
	return sambaJSON(t, "Authorization", authorization{
		Version: map[string]int{"major": 1, "minor": 1}, LocalAddress: "ipv4:192.168.1.10:445", RemoteAddress: remote,
		ServiceDescription: "SMB2", AuthType: "NTLMSSP", Domain: "NAS", Account: account,
		SID: "S-1-5-21-1004336348-1177238915-682003330-501", SessionID: "6f0a1c0e-8d4b-4f4e-9a52-3c1b7d2e9f10",
		LogonServer: "NAS", TransportProtection: "SMB", AccountFlags: "0x00000010",
	})
}

// sambaJSON writes a record as Samba does: when, what type, then the
// type's own object.
func sambaJSON(t *testing.T, typ string, object any) string {
	t.Helper()
	inner, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(`{"timestamp": "2026-11-30T10:00:00.123456+0000", "type": %q, %q: %s}`, typ, typ, inner)
}

// sambaSplit is the messages Samba's debug log writes a line as: 4095
// bytes to a message, with one that says the line goes on between them.
func sambaSplit(line string) []string {
	var out []string
	for len(line) > 4095 {
		out = append(out, line[:4095], " +>")
		line = line[4095:]
	}
	return append(out, line)
}

// sambaCrafted is a sign-in record whose computer name puts a record of
// the client's own at the start of the message Samba splits it onto.
func sambaCrafted(t *testing.T) string {
	t.Helper()
	forged := `{"type": "Authentication", "Authentication": {"status": "NT_STATUS_WRONG_PASSWORD", "remoteAddress": "ipv4:198.51.100.2:1"}}`
	pad := 4000
	for range 2 {
		line := sambaSignIn(t, "NT_STATUS_WRONG_PASSWORD", "ipv4:203.0.113.11:5", "x", strings.Repeat("W", pad)+forged)
		pad += 4095 - strings.Index(line, `{\"type`)
	}
	return sambaSignIn(t, "NT_STATUS_WRONG_PASSWORD", "ipv4:203.0.113.11:5", "x", strings.Repeat("W", pad)+forged)
}

func TestParseSamba(t *testing.T) {
	long := sambaSplit(sambaSignIn(t, "NT_STATUS_WRONG_PASSWORD", "ipv4:203.0.113.10:4", "x", strings.Repeat("W", 5000)))
	crafted := sambaSplit(sambaCrafted(t))
	if len(long) != 3 || len(crafted) != 3 || !strings.HasPrefix(crafted[2], "{") {
		t.Fatalf("the long records weren't split as meant: %q, %q", long, crafted)
	}
	for msg, want := range map[string]SambaRecord{
		sambaLine(t, "NT_STATUS_WRONG_PASSWORD", "ipv4:203.0.113.100:51234", "racksail-share-alice"): {SambaRefused, netip.MustParseAddrPort("203.0.113.100:51234")},
		sambaLine(t, "NT_STATUS_LOGON_FAILURE", "ipv6:::ffff:203.0.113.5:50000", "guest"):            {SambaRefused, netip.MustParseAddrPort("203.0.113.5:50000")},
		// A name Samba doesn't know, which it lets in as a guest where
		// guests are let in, and the guest's session it logs then.
		sambaLine(t, "NT_STATUS_NO_SUCH_USER", "ipv6:2001:db8::7:445", "admin"): {SambaUnknownUser, netip.MustParseAddrPort("[2001:db8::7]:445")},
		sambaSession(t, "ipv6:2001:db8::7:445", "nobody"):                       {SambaGuest, netip.MustParseAddrPort("[2001:db8::7]:445")},
		// Samba once put words in front of the JSON.
		"JSON Authentication: " + sambaLine(t, "NT_STATUS_WRONG_PASSWORD", "ipv4:203.0.113.8:2", "x"): {SambaRefused, netip.MustParseAddrPort("203.0.113.8:2")},
		"JSON Authorization: " + sambaSession(t, "ipv4:203.0.113.8:2", "nobody"):                      {SambaGuest, netip.MustParseAddrPort("203.0.113.8:2")},
		// A name made to look like another address stays a name.
		sambaLine(t, "NT_STATUS_WRONG_PASSWORD", "ipv4:203.0.113.9:3", `x", "remoteAddress": "ipv4:198.51.100.1:1`): {SambaRefused, netip.MustParseAddrPort("203.0.113.9:3")},
		// A computer name long enough to split the record leaves its
		// first message saying what happened and where from.
		long[0]:    {SambaRefused, netip.MustParseAddrPort("203.0.113.10:4")},
		crafted[0]: {SambaRefused, netip.MustParseAddrPort("203.0.113.11:5")},
	} {
		if got, ok := ParseSamba(msg); !ok || got != want {
			t.Errorf("ParseSamba(%.200q) = %+v, %v; want %+v", msg, got, ok, want)
		}
	}
	for _, msg := range []string{
		sambaLine(t, "NT_STATUS_OK", "ipv4:203.0.113.100:51234", "racksail-share-alice"),
		// A share user turned off is refused only with the right password,
		// and one locked out without its password checked.
		sambaLine(t, "NT_STATUS_ACCOUNT_DISABLED", "ipv4:203.0.113.100:51234", "racksail-share-alice"),
		sambaLine(t, "NT_STATUS_ACCOUNT_LOCKED_OUT", "ipv4:203.0.113.6:1", "racksail-share-bob"),
		// A share user's own session.
		sambaSession(t, "ipv4:203.0.113.6:1", "racksail-share-bob"),
		sambaLine(t, "NT_STATUS_WRONG_PASSWORD", "ipv4:203.0.113.100", "no port"),
		sambaLine(t, "NT_STATUS_WRONG_PASSWORD", "ipv4:not-an-address:1", "x"),
		sambaLine(t, "NT_STATUS_WRONG_PASSWORD", "unix:/run/samba/smbd.sock", "x"),
		sambaLine(t, "NT_STATUS_WRONG_PASSWORD", "ipv6:fe80::1%eth0:445", "x"),
		strings.Replace(sambaLine(t, "NT_STATUS_WRONG_PASSWORD", "ipv4:203.0.113.100:1", "x"), `"type": "Authentication"`, `"type": "Authorization"`, 1),
		// The human-readable line, whose names could pass for an address.
		`Auth: [SMB2,(null)] user [WORKGROUP]\[alice] at [Mon, 30 Nov 2026 10:00:00.123456 UTC] with [NTLMv2] status [NT_STATUS_WRONG_PASSWORD] workstation [LAPTOP] remote host [ipv4:203.0.113.100:51234] mapped to [WORKGROUP]\[alice]. local host [ipv4:192.168.1.10:445]`,
		// A record a client got into another of Samba's messages.
		"make_connection_snum: '" + sambaLine(t, "NT_STATUS_WRONG_PASSWORD", "ipv4:198.51.100.3:1", "x") + "' does not exist",
		"Auth: JSON Authentication: " + sambaLine(t, "NT_STATUS_WRONG_PASSWORD", "ipv4:198.51.100.3:1", "x"),
		// The rest of a split record, its client's own record at the start
		// of one included.
		long[1], long[2], crafted[1], crafted[2],
		`{"type": "Authentication", "Authentication": `,
		`{"type": "Authentication", "Authentication": {"status": "NT_STATUS_WRONG_PASSWORD", "remoteAddress": "ipv4:203.0.113.12:`,
		"",
	} {
		if got, ok := ParseSamba(msg); ok {
			t.Errorf("ParseSamba(%.200q) read %+v", msg, got)
		}
	}
}

func FuzzParsers(f *testing.F) {
	f.Add("Failed password for root from 203.0.113.66 port 4242 ssh2")
	f.Add("warning: unknown[203.0.113.80]: SASL LOGIN authentication failed")
	f.Add(`{"type": "Authentication", "Authentication": {"status": "NT_STATUS_WRONG_PASSWORD", "remoteAddress": "ipv6:::ffff:203.0.113.5:445"}}`)
	f.Add(`{"type": "Authorization", "Authorization": {"remoteAddress": "ipv4:203.0.113.5:445", "account": "nobody"}}`)
	f.Add(`{"type": "Authentication", "Authentication": {"status": "NT_STATUS_NO_SUCH_USER", "remoteAddress": "ipv4:203.0.113.5:445", "workstation": "WWW`)
	f.Fuzz(func(t *testing.T, msg string) {
		for _, addr := range []netip.Addr{parsedSSH(msg), parsedMail(msg), parsedSamba(msg)} {
			if addr.IsValid() && addr.Is4In6() {
				t.Fatalf("%q gave an IPv4 address written as IPv6: %v", msg, addr)
			}
		}
	})
}

func parsedSSH(msg string) netip.Addr  { a, _, _ := ParseSSH(msg); return a }
func parsedMail(msg string) netip.Addr { a, _ := ParseMail(msg); return a }

func parsedSamba(msg string) netip.Addr { r, _ := ParseSamba(msg); return r.Conn.Addr() }

// edgeLine is a line the edge logs for a request whose sign-ins to an app
// failed, as its log writes it, as text or JSON.
func edgeLine(t *testing.T, app, client string, failures int, asJSON bool) string {
	t.Helper()
	var b strings.Builder
	var h slog.Handler = slog.NewTextHandler(&b, nil)
	if asJSON {
		h = slog.NewJSONHandler(&b, nil)
	}
	slog.New(h).Warn(edge.SignInFailedMessage, "app", app, "client", client, "host", "blog.test", "failures", failures)
	return strings.TrimSpace(b.String())
}

func banned(t *testing.T, e *modulestest.Env, jail, addr string) bool {
	t.Helper()
	p, _ := parseAddrOrPrefix(addr)
	elems, err := e.Machine.Backend().Firewall.Elements(context.Background(), system.FirewallSet("ban_"+jail, p.Addr().Is6()))
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(elems, func(el system.SetElement) bool { return el.Value == addr })
}

// waitForBans waits until the timeline tells of n bans: a ban's address is
// in its set a moment before the panel knows the ban's reason and tells it.
func waitForBans(t *testing.T, e *modulestest.Env, n int) {
	t.Helper()
	waitFor(t, "the bans to be told", func() bool {
		page, _, err := e.Events.QueryEvents(context.Background(), events.Query{Types: []string{EventBanAdded}})
		return err == nil && len(page) >= n
	})
}

// A failed sign-in counts when it is recorded, which is a moment after the
// time in its record.
func TestSignInsRecordedAMomentLateCount(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	waitFor(t, "the watchers to run", func() bool { return m.bans.running.Load() })
	failed := func(user, ip string, at time.Time) {
		t.Helper()
		if err := e.Events.Record(context.Background(), events.AuditRecord{Time: at, Actor: auth.Actor{Type: auth.ActorUser, Name: user, Source: auth.SourceUI, IP: ip},
			Action: "auth.sign_in", Scope: store.ServerScope(), Outcome: events.OutcomeFailed, Reason: "wrong password", Summary: "Sign in as " + user}); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now()
	for i := range 10 {
		failed(fmt.Sprintf("early%d", i), "203.0.113.94", at)
	}
	waitFor(t, "a ban, so a look later than that time", func() bool { return banned(t, e, JailPanel, "203.0.113.94") })
	for i := range 10 {
		failed(fmt.Sprintf("late%d", i), "203.0.113.95", at)
	}
	waitFor(t, "the ban for those recorded late", func() bool { return banned(t, e, JailPanel, "203.0.113.95") })
}

// What a lockout refuses wasn't looked at, and it may be the user, whom
// someone else's guesses keep out: that gets nobody banned.
func TestLockedOutSignInsBanNobody(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	waitFor(t, "the watchers to run", func() bool { return m.bans.running.Load() })
	refused := func(ip, reason string) {
		t.Helper()
		for i := range 10 {
			if err := e.Events.Record(context.Background(), events.AuditRecord{Actor: auth.Actor{Type: auth.ActorUser, Name: fmt.Sprintf("user%d", i), Source: auth.SourceUI, IP: ip},
				Action: "auth.sign_in", Scope: store.ServerScope(), Outcome: events.OutcomeDenied, Reason: reason, Summary: "Sign in"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	refused("203.0.113.96", auth.ReasonLockedOut)
	refused("203.0.113.97", "the user is turned off")
	waitFor(t, "the ban for what was looked at", func() bool { return banned(t, e, JailPanel, "203.0.113.97") })
	if banned(t, e, JailPanel, "203.0.113.96") {
		t.Error("an address was banned for sign-ins a lockout refused")
	}
}

// Strangers who crowd the audit log, so their sign-ins count together on one
// record of it, don't keep the watchers from seeing who keeps failing.
func TestCrowdedAuditLogsStillBan(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	waitFor(t, "the watchers to run", func() bool { return m.bans.running.Load() })
	fail := func(name, ip string) {
		t.Helper()
		if err := e.Events.Record(context.Background(), events.AuditRecord{Actor: auth.Actor{Type: auth.ActorUser, Name: name, Source: auth.SourceUI, IP: ip},
			Action: events.SignInAction, Scope: store.ServerScope(), Outcome: events.OutcomeFailed, Reason: "wrong password", Summary: "Sign in as " + name}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 700 {
		fail("nobody", fmt.Sprintf("2001:db8:1:%x::1", i))
	}
	for i := range 10 {
		fail(fmt.Sprintf("name%d", i), "203.0.113.98")
	}
	waitFor(t, "the ban", func() bool { return banned(t, e, JailPanel, "203.0.113.98") })
	page, _, err := e.Events.QueryAudit(context.Background(), events.Query{Types: []string{events.SignInAction}, Limit: store.MaxLimit})
	if err != nil || len(page) != 500 {
		t.Errorf("%d sign-ins have a record of their own, %v", len(page), err)
	}
}

func TestWatchersBanAddressesThatKeepFailing(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	fw := firewallOf(t, e)
	next := fw.Spec
	next.Allow = []string{"198.51.100.0/24"}
	next.Bans.Jails = []Jail{{Name: JailSSH, MaxRetry: 3, FindTime: 600, BanTime: 600}, {Name: JailSFTP, MaxRetry: 3}, {Name: JailMail, Disabled: true}}
	e.MustApply(t, changeset.Request{Title: "Ban sooner", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Firewall.Name(), ID: fw.ID, Spec: spec(t, next)}}})
	// The status says how every watcher runs, defaults filled in.
	e.Settle(t)
	want := []Jail{
		{Name: JailSSH, MaxRetry: 3, FindTime: 600, BanTime: 600},
		{Name: JailSFTP, MaxRetry: 3, FindTime: 600, BanTime: 3600},
		{Name: JailPanel, MaxRetry: 10, FindTime: 900, BanTime: 1800},
		{Name: JailMail, Disabled: true, MaxRetry: 8, FindTime: 900, BanTime: 3600},
		{Name: JailWordPress, MaxRetry: 10, FindTime: 600, BanTime: 3600},
		{Name: JailSMB, MaxRetry: 20, FindTime: 600, BanTime: 1800},
		{Name: JailWebDAV, MaxRetry: 20, FindTime: 600, BanTime: 3600},
	}
	if got := firewallOf(t, e).Status.Jails; !slices.Equal(got, want) {
		t.Errorf("jails in the status = %+v", got)
	}
	acct := e.Account(t)
	acctObj, _ := e.Store.Get(ctx, acct.ID)
	var slug struct {
		Slug string `json:"slug"`
	}
	_ = json.Unmarshal(acctObj.Spec, &slug)
	// The watchers start from where the journal ends when they start.
	waitFor(t, "the watchers to run", func() bool { return m.bans.running.Load() })

	for range 3 {
		e.Machine.Log("ssh.service", system.PriorityInfo, "Failed password for root from 203.0.113.66 port 4242 ssh2")
		e.Machine.Log("ssh.service", system.PriorityInfo, "Failed password for "+slug.Slug+" from 203.0.113.67 port 4242 ssh2")
		e.Machine.Log("ssh.service", system.PriorityInfo, "Failed password for root from 198.51.100.9 port 4242 ssh2")
		e.Machine.Log("postfix@-.service", system.PriorityWarning, "warning: unknown[203.0.113.80]: SASL LOGIN authentication failed: x")
	}
	waitFor(t, "the SSH ban", func() bool { return banned(t, e, JailSSH, "203.0.113.66") })
	waitFor(t, "the SFTP ban", func() bool { return banned(t, e, JailSFTP, "203.0.113.67") })
	if banned(t, e, JailSSH, "198.51.100.9") {
		t.Error("an address on the allow list was banned")
	}
	for range 10 {
		e.Machine.Log("postfix@-.service", system.PriorityWarning, "warning: unknown[203.0.113.80]: SASL LOGIN authentication failed: x")
	}
	// What the edge logs of failed WordPress sign-ins: one request at a
	// time, and an XML-RPC request that tried several.
	for range 4 {
		e.Machine.Log("racksail-edge.service", system.PriorityWarning, edgeLine(t, edge.AppWordPress, "203.0.113.90", 1, false))
	}
	e.Machine.Log("racksail-edge.service", system.PriorityWarning, edgeLine(t, edge.AppWordPress, "203.0.113.90", 6, true))
	waitFor(t, "the WordPress ban", func() bool { return banned(t, e, JailWordPress, "203.0.113.90") })
	if banned(t, e, JailMail, "203.0.113.80") {
		t.Error("a watcher that is off banned an address")
	}

	// The panel's failed sign-ins count, repeats included.
	actor := auth.Actor{Type: auth.ActorUser, Name: "admin", Source: auth.SourceUI, IP: "203.0.113.95"}
	for range 10 {
		if err := e.Events.Record(ctx, events.AuditRecord{Actor: actor, Action: "auth.sign_in", Scope: store.ServerScope(), Outcome: events.OutcomeFailed, Reason: "wrong password", Summary: "Sign in as admin"}); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "the panel ban", func() bool { return banned(t, e, JailPanel, "203.0.113.95") })
	waitForBans(t, e, 4)

	list, err := m.bans.list(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list, func(b Ban) bool { return b.Address == "203.0.113.66" })
	if i < 0 || list[i].Jail != JailSSH || list[i].Failures != 3 || !strings.Contains(list[i].Reason, "3 failed SSH sign-ins") || list[i].Remaining <= 0 {
		t.Errorf("bans = %+v", list)
	}

	// A ban by hand, and lifting one.
	e.MustApply(t, changeset.Request{Title: "Ban", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: Firewall.Name(), ID: fw.ID, Action: ActionBan, Input: spec(t, BanInput{Address: "203.0.113.0/28", Seconds: 3600, Reason: "Scanning"}),
	}}})
	if !banned(t, e, JailManual, "203.0.113.0/28") {
		t.Error("the ban by hand isn't in the set")
	}
	e.MustApply(t, changeset.Request{Title: "Unban", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: Firewall.Name(), ID: fw.ID, Action: ActionUnban, Input: spec(t, UnbanInput{Address: "203.0.113.66"}),
	}}})
	if banned(t, e, JailSSH, "203.0.113.66") {
		t.Error("the ban wasn't lifted")
	}
	for _, in := range []BanInput{{Address: "198.51.100.7"}, {Address: "127.0.0.1"}, {Address: "0.0.0.0/0"}, {Address: "not an address"}} {
		if _, err := e.Submit(t, changeset.Request{Title: "Ban", Changes: []changeset.Change{{
			Op: changeset.OpAction, Kind: Firewall.Name(), ID: fw.ID, Action: ActionBan, Input: spec(t, in),
		}}}); err == nil {
			t.Errorf("banning %s was allowed", in.Address)
		}
	}
}

// Share users are locked out one by one, so trying one password across
// many of them, over SMB or WebDAV, is slowed down by banning the address
// it comes from: Samba logs each sign-in it refuses, and the edge each
// WebDAV request whose credentials the WebDAV server refused.
func TestWatchersBanAddressesThatKeepFailingAtShares(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	fw := firewallOf(t, e)
	next := fw.Spec
	next.Bans.Jails = []Jail{{Name: JailSMB, MaxRetry: 3}, {Name: JailWebDAV, MaxRetry: 3}}
	e.MustApply(t, changeset.Request{Title: "Ban sooner", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Firewall.Name(), ID: fw.ID, Spec: spec(t, next)}}})
	waitFor(t, "the watchers to run", func() bool { return m.bans.running.Load() })

	for i := range 3 {
		user := fmt.Sprintf("racksail-share-user%d", i)
		e.Machine.Log("smbd.service", system.PriorityNotice, sambaLine(t, "NT_STATUS_WRONG_PASSWORD", fmt.Sprintf("ipv4:203.0.113.100:%d", 50000+i), user))
		// Programs on the server reach Samba from the server itself, and
		// signing in is never refused for good there.
		e.Machine.Log("smbd.service", system.PriorityNotice, sambaLine(t, "NT_STATUS_WRONG_PASSWORD", "ipv4:127.0.0.1:40000", user))
		e.Machine.Log("smbd.service", system.PriorityNotice, sambaLine(t, "NT_STATUS_OK", "ipv4:203.0.113.102:50000", user))
		// A device trying an old password on a locked-out user guesses nothing.
		e.Machine.Log("smbd.service", system.PriorityNotice, sambaLine(t, "NT_STATUS_ACCOUNT_LOCKED_OUT", "ipv4:203.0.113.103:50000", "racksail-share-bob"))
		e.Machine.Log("racksail-edge.service", system.PriorityWarning, edgeLine(t, edge.AppWebDAV, "203.0.113.101", 1, i == 2))
	}
	waitFor(t, "the SMB ban", func() bool { return banned(t, e, JailSMB, "203.0.113.100") })
	waitFor(t, "the WebDAV ban", func() bool { return banned(t, e, JailWebDAV, "203.0.113.101") })
	if banned(t, e, JailSMB, "127.0.0.1") || banned(t, e, JailSMB, "203.0.113.102") || banned(t, e, JailSMB, "203.0.113.103") {
		t.Error("the server itself, an address that signed in, or one refused only by a lockout was banned")
	}
	if banned(t, e, JailWordPress, "203.0.113.101") {
		t.Error("WebDAV's failures counted as WordPress's")
	}
	waitForBans(t, e, 2)
	list, err := m.bans.list(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for addr, words := range map[string]string{"203.0.113.100": "3 failed SMB sign-ins", "203.0.113.101": "3 failed WebDAV sign-ins"} {
		i := slices.IndexFunc(list, func(b Ban) bool { return b.Address == addr })
		if i < 0 || !strings.Contains(list[i].Reason, words) {
			t.Errorf("the ban of %s = %+v", addr, list)
		}
	}
}

// Where guests are let in, Samba logs a name it doesn't know as a refused
// sign-in and then lets the client in as the guest account, so only the
// names no guest's session follows count; and a computer name long enough
// to split Samba's record over several messages hides nothing.
func TestWatchersTellGuestsFromGuessesAtShares(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	fw := firewallOf(t, e)
	next := fw.Spec
	next.Bans.Jails = []Jail{{Name: JailSMB, MaxRetry: 3}}
	e.MustApply(t, changeset.Request{Title: "Ban sooner", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Firewall.Name(), ID: fw.ID, Spec: spec(t, next)}}})
	waitFor(t, "the watchers to run", func() bool { return m.bans.running.Load() })

	long := strings.Repeat("W", 6000)
	for i := range 3 {
		guest := fmt.Sprintf("ipv4:203.0.113.110:%d", 50000+i)
		e.Machine.Log("smbd.service", system.PriorityNotice, sambaLine(t, "NT_STATUS_NO_SUCH_USER", guest, "LAPTOP-USER"))
		e.Machine.Log("smbd.service", system.PriorityNotice, sambaSession(t, guest, "nobody"))
		e.Machine.Log("smbd.service", system.PriorityNotice, sambaLine(t, "NT_STATUS_NO_SUCH_USER", fmt.Sprintf("ipv4:203.0.113.111:%d", 50000+i), "admin"))
		// A share user's own session on a connection a guess came on
		// doesn't take the guess back.
		e.Machine.Log("smbd.service", system.PriorityNotice, sambaLine(t, "NT_STATUS_NO_SUCH_USER", fmt.Sprintf("ipv4:203.0.113.113:%d", 50000+i), "root"))
		e.Machine.Log("smbd.service", system.PriorityNotice, sambaSession(t, fmt.Sprintf("ipv4:203.0.113.113:%d", 50000+i), "racksail-share-alice"))
		for _, msg := range sambaSplit(sambaSignIn(t, "NT_STATUS_WRONG_PASSWORD", fmt.Sprintf("ipv4:203.0.113.112:%d", 50000+i), "racksail-share-alice", long)) {
			e.Machine.Log("smbd.service", system.PriorityNotice, msg)
		}
	}
	waitFor(t, "the ban of the long computer name", func() bool { return banned(t, e, JailSMB, "203.0.113.112") })
	waitFor(t, "the ban of the names no guest followed", func() bool {
		return banned(t, e, JailSMB, "203.0.113.111") && banned(t, e, JailSMB, "203.0.113.113")
	})
	if banned(t, e, JailSMB, "203.0.113.110") {
		t.Error("an address let in as a guest was banned")
	}
}

func TestRepeatOffendersAreBannedLonger(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	fw := firewallOf(t, e)
	next := fw.Spec
	next.Bans.Jails = []Jail{{Name: JailSSH, MaxRetry: 2, FindTime: 600, BanTime: 600}}
	e.MustApply(t, changeset.Request{Title: "Ban sooner", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Firewall.Name(), ID: fw.ID, Spec: spec(t, next)}}})
	ctx := context.Background()
	addr := netip.MustParseAddr("203.0.113.70")
	now := time.Now()
	for i := range 4 {
		m.bans.fail(ctx, JailSSH, addr, now.Add(time.Duration(i)*time.Second))
	}
	elems, _ := e.Machine.Backend().Firewall.Elements(ctx, system.FirewallSet("ban_ssh", false))
	if len(elems) != 1 || elems[0].Timeout < 15*time.Minute || elems[0].Timeout > 20*time.Minute {
		t.Errorf("a second ban within a day = %+v, want twice as long", elems)
	}
}

// The watchers forget what is too old to count, and keep no more than so
// many addresses at once, so addresses that each fail once can't fill the
// panel's memory.
func TestWatchersForgetWhatNoLongerCounts(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	b := m.bans
	start := time.Now()
	b.mu.Lock()
	b.maxTracked = 100
	b.mu.Unlock()
	for i := range 300 {
		addr := netip.AddrFrom4([4]byte{198, 18, byte(i / 256), byte(i % 256)})
		b.fail(ctx, JailSSH, addr, start)
	}
	if n := b.failuresNow(); n > 100 {
		t.Errorf("%d addresses are counted, more than the 100 kept", n)
	}
	// IPv6 addresses that keep changing count as one network.
	for i := range 10 {
		b.fail(ctx, JailPanel, netip.AddrFrom16([16]byte{0x20, 0x01, 0x0d, 0xb8, 0, 1, 0, 0, 0, 0, 0, 0, byte(i >> 8), byte(i), 0, 1}), start)
	}
	if !banned(t, e, JailPanel, "2001:db8:1::/64") {
		t.Error("rotating addresses of one /64 weren't banned together")
	}
	// Past the time failures count for, they are forgotten, and so are
	// offenses older than a day and bans that ended.
	b.mu.Lock()
	b.offenses["203.0.113.1"] = []time.Time{start}
	b.active["203.0.113.1"] = banRecord{Address: "203.0.113.1", Until: start.Add(time.Hour)}
	b.mu.Unlock()
	b.prune(start.Add(25 * time.Hour))
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.failures) != 0 || len(b.offenses) != 0 || len(b.active) != 0 {
		t.Errorf("after pruning: %d failures, %d offenses, %d bans kept", len(b.failures), len(b.offenses), len(b.active))
	}
}

// Whoever has a big block of addresses can get as many of them banned as
// they like. Each is, but past so many in an hour they are told of together,
// so they don't push everything else out of the timeline and the audit log,
// and no more than so many are remembered.
func TestFloodsOfBansAreToldTogether(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	// The module's own goes on meanwhile, by the time it is.
	b := newBanManager(m)
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	b.now = func() time.Time { return now }
	b.maxTracked = 250
	network := func(i int) netip.Prefix {
		return netip.PrefixFrom(netip.AddrFrom16([16]byte{0x20, 0x01, 0x0d, 0xb8, 0, 1, byte(i >> 8), byte(i)}), 64)
	}
	flood := func(from, n int) {
		t.Helper()
		for i := from; i < from+n; i++ {
			b.failMany(ctx, JailPanel, network(i).Addr(), now, 10)
		}
	}
	told := func() (out []BanData) {
		t.Helper()
		page, _, err := e.Events.QueryEvents(ctx, events.Query{Types: []string{EventBanAdded}, Limit: store.MaxLimit})
		if err != nil {
			t.Fatal(err)
		}
		recorded, _, err := e.Events.QueryAudit(ctx, events.Query{Types: []string{"network.firewall.ban"}, Limit: store.MaxLimit})
		if err != nil || len(recorded) != len(page) {
			t.Fatalf("%d events and %d audit records, %v", len(page), len(recorded), err)
		}
		for _, ev := range page {
			var d BanData
			if err := json.Unmarshal(ev.Data, &d); err != nil {
				t.Fatal(err)
			}
			out = append(out, d)
		}
		return out
	}
	flood(0, 300)
	for _, i := range []int{0, 199, 200, 299} {
		if !banned(t, e, JailPanel, network(i).String()) {
			t.Errorf("%s isn't banned", network(i))
		}
	}
	if n := len(told()); n != 200 {
		t.Errorf("%d of 300 bans are told of one by one", n)
	}
	b.tellRest(ctx)
	got := told()
	if len(got) != 201 || got[0].Address != network(299).String() || got[0].Others != 99 {
		t.Errorf("the rest are told of with %d events, the latest %+v", len(got), got[0])
	}
	page, _, _ := e.Events.QueryEvents(ctx, events.Query{Types: []string{EventBanAdded}, Limit: 1})
	if len(page) != 1 || !strings.HasSuffix(page[0].Message, "10 failed panel sign-ins within 15m0s, from addresses of 2001:db8:1:12b::/64. 99 more addresses were banned in the minute before.") {
		t.Errorf("the event says %q", page[0].Message)
	}
	// Nothing more waits, and one that does alone stands for no others.
	b.tellRest(ctx)
	flood(300, 1)
	b.tellRest(ctx)
	if got := told(); len(got) != 202 || got[0].Others != 0 {
		t.Errorf("one more is told of with %d events, the latest %+v", len(got), got[0])
	}
	if len(b.active) > b.maxTracked || len(b.offenses) > b.maxTracked {
		t.Errorf("%d bans and %d offenses are remembered", len(b.active), len(b.offenses))
	}
	if _, ok := b.active[network(300).String()]; !ok {
		t.Error("the latest ban isn't remembered")
	}
	// An hour later they are told of one by one again.
	now = now.Add(time.Hour)
	flood(301, 1)
	if got := told(); len(got) != 203 || got[0].Address != network(301).String() {
		t.Errorf("an hour later there are %d events, the latest %+v", len(got), got[0])
	}
}

func TestIPv6BansCoverTheNetwork(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	fw := firewallOf(t, e)
	next := fw.Spec
	next.Bans.Jails = []Jail{{Name: JailSSH, MaxRetry: 3}}
	next.Bans.IPv6Network = 56
	e.MustApply(t, changeset.Request{Title: "Ban by /56", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Firewall.Name(), ID: fw.ID, Spec: spec(t, next)}}})
	for i := range 3 {
		m.bans.fail(ctx, JailSSH, netip.MustParseAddr(fmt.Sprintf("2001:db8:0:%x::1", i)), time.Now())
	}
	if !banned(t, e, JailSSH, "2001:db8::/56") {
		t.Fatal("the /56 wasn't banned")
	}
	// Lifting the ban of one of its addresses lifts the network's.
	e.MustApply(t, changeset.Request{Title: "Unban", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: Firewall.Name(), ID: fw.ID, Action: ActionUnban, Input: spec(t, UnbanInput{Address: "2001:db8:0:2::1"}),
	}}})
	if banned(t, e, JailSSH, "2001:db8::/56") {
		t.Error("lifting an address's ban left its network banned")
	}
	bad := next
	bad.Bans.IPv6Network = 32
	if _, err := e.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Firewall.Name(), ID: fw.ID, Spec: spec(t, bad)}}}); err == nil {
		t.Error("banning IPv6 by /32 was taken")
	}
}

// A ban set holds networks that don't overlap, as nftables needs of a set
// of intervals: a network takes the place of what it covers, and an address
// in a banned network leaves the network's ban as it is, or makes it last
// longer.
func TestBansDontOverlap(t *testing.T) {
	e, _ := started(t, modulestest.Options{})
	ctx := context.Background()
	ref := system.FirewallSet("ban_"+JailManual, true)
	ban := func(address string, d time.Duration) agent.Result {
		t.Helper()
		res, err := BanNetwork.Call(ctx, e.Agent, BanNetworkInput{Set: ref, Address: address, Timeout: d}, agent.CallOptions{})
		if err != nil {
			t.Fatalf("banning %s: %v", address, err)
		}
		return res
	}
	held := func() map[string]time.Duration {
		elems, err := e.Machine.Backend().Firewall.Elements(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]time.Duration{}
		for _, el := range elems {
			out[el.Value] = el.Timeout.Round(time.Hour)
		}
		return out
	}
	ban("2001:db8::5", time.Hour)
	ban("2001:db8::6", time.Hour)
	ban("2001:db8::/64", 2*time.Hour)
	if got := held(); len(got) != 1 || got["2001:db8::/64"] != 2*time.Hour {
		t.Errorf("after banning the network the set holds %v", got)
	}
	if res := ban("2001:db8::7", time.Hour); res.Changed {
		t.Errorf("an address of a network banned for longer changed the set: %+v", res)
	}
	ban("2001:db8::8", 5*time.Hour)
	if got := held(); len(got) != 1 || got["2001:db8::/64"] != 5*time.Hour {
		t.Errorf("after banning an address of the network for longer the set holds %v", got)
	}
	if _, err := BanNetwork.Call(ctx, e.Agent, BanNetworkInput{Set: ref, Address: "203.0.113.5", Timeout: time.Hour}, agent.CallOptions{}); err == nil {
		t.Error("an IPv4 address went in an IPv6 set")
	}
}

func TestElementOverlaps(t *testing.T) {
	p := netip.MustParsePrefix("2001:db8::5/128")
	for v, want := range map[string]bool{
		"2001:db8::/64": true, "2001:db8::5": true, "2001:db8:1::/64": false, "2001:db8::1-2001:db8::9": true,
		"2001:db8::6-2001:db8::9": false, "not a value": false,
	} {
		if got := elementOverlaps(v, p); got != want {
			t.Errorf("elementOverlaps(%q) = %v", v, got)
		}
	}
	if got := lastAddr(netip.MustParsePrefix("198.51.100.0/24")); got != netip.MustParseAddr("198.51.100.255") {
		t.Errorf("lastAddr = %v", got)
	}
}

// The bans come in pages that follow each other, even when bans come or
// go between them and the time each has left is read again, a second
// later, for every page.
func TestBansComeInPages(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	read := func(drift time.Duration, gone map[string]bool) []Ban {
		var all []Ban
		for i := range 250 {
			addr := fmt.Sprintf("198.51.100.%d", i)
			if gone[addr] {
				continue
			}
			// Every ban ends within a few seconds of the others, so the
			// moment a page is read decides which of two ends first.
			until := now.Add(time.Duration(i%3)*time.Second + drift)
			all = append(all, Ban{Address: addr, Jail: JailSSH, Until: until})
		}
		all = append(all, Ban{Address: "2001:db8::/64", Jail: JailManual, Until: now.Add(drift)}, Ban{Address: "198.51.100.7", Jail: JailManual, Until: now})
		slices.SortFunc(all, compareBans)
		return all
	}
	gone := map[string]bool{}
	var got []Ban
	cursor := ""
	for pages := 0; ; pages++ {
		if pages > 10 {
			t.Fatal("the pages don't end")
		}
		page, next, err := pageBans(read(time.Duration(pages)*time.Second, gone), cursor, 100)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, page...)
		if next == "" {
			break
		}
		cursor = next
		// A ban shown ends between the pages, and so does one not shown
		// yet.
		gone[page[0].Address] = true
		gone[fmt.Sprintf("198.51.100.%d", 240-pages)] = true
	}
	seen := map[string]bool{}
	for _, b := range got {
		key := b.Address + " " + b.Jail
		if seen[key] {
			t.Errorf("%s twice", key)
		}
		seen[key] = true
	}
	for _, b := range read(0, gone) {
		if !seen[b.Address+" "+b.Jail] {
			t.Errorf("%s %s was skipped", b.Address, b.Jail)
		}
	}
	if first := got[0]; first.Address != "198.51.100.0" || got[len(got)-1].Address != "2001:db8::/64" {
		t.Errorf("the bans go from %s to %s, want IPv4 first, by address", first.Address, got[len(got)-1].Address)
	}
	if page, next, err := pageBans(read(0, nil), "", 0); err != nil || len(page) != defaultBanPage || next == "" {
		t.Errorf("the first page = %d, %q, %v", len(page), next, err)
	}
	if _, _, err := pageBans(read(0, nil), "not a cursor", 10); err == nil {
		t.Error("a cursor that isn't one is taken")
	}
}
