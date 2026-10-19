package network

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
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
		"banner exchange: Connection from 203.0.113.70 port 40000: invalid format":                                {"203.0.113.70", ""},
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
	} {
		if _, _, ok := ParseSSH(msg); ok {
			t.Errorf("ParseSSH(%q) found a failure", msg)
		}
	}
}

func TestParseMailAndWordPress(t *testing.T) {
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
	for msg, want := range map[string]string{
		`{"level":"info","msg":"handled request","request":{"remote_ip":"203.0.113.90","method":"POST","uri":"/wp-login.php"},"status":200}`: "203.0.113.90",
		`level=INFO msg="handled request" client_ip=203.0.113.91 method=POST uri=/blog/xmlrpc.php status=200`:                                "203.0.113.91",
		`{"msg":"handled request","request":{"client_ip":"2001:db8::92","method":"POST","uri":"/xmlrpc.php"},"status":405}`:                  "2001:db8::92",
	} {
		if addr, ok := ParseWordPress(msg); !ok || addr.String() != want {
			t.Errorf("ParseWordPress(%q) = %v, %v", msg, addr, ok)
		}
	}
	for _, msg := range []string{
		`{"msg":"handled request","request":{"remote_ip":"203.0.113.90","method":"POST","uri":"/wp-login.php"},"status":302}`,
		`{"msg":"handled request","request":{"remote_ip":"203.0.113.90","method":"GET","uri":"/wp-login.php"},"status":200}`,
		`{"msg":"handled request","request":{"remote_ip":"203.0.113.90","method":"POST","uri":"/contact"},"status":200}`,
	} {
		if _, ok := ParseWordPress(msg); ok {
			t.Errorf("ParseWordPress(%q) found a failure", msg)
		}
	}
}

func FuzzParsers(f *testing.F) {
	f.Add("Failed password for root from 203.0.113.66 port 4242 ssh2")
	f.Add(`{"request":{"remote_ip":"203.0.113.90","method":"POST","uri":"/wp-login.php"},"status":200}`)
	f.Add("warning: unknown[203.0.113.80]: SASL LOGIN authentication failed")
	f.Fuzz(func(t *testing.T, msg string) {
		for _, addr := range []netip.Addr{parsedSSH(msg), parsedMail(msg), parsedWP(msg)} {
			if addr.IsValid() && addr.Is4In6() {
				t.Fatalf("%q gave an IPv4 address written as IPv6: %v", msg, addr)
			}
		}
	})
}

func parsedSSH(msg string) netip.Addr  { a, _, _ := ParseSSH(msg); return a }
func parsedMail(msg string) netip.Addr { a, _ := ParseMail(msg); return a }
func parsedWP(msg string) netip.Addr   { a, _ := ParseWordPress(msg); return a }

func banned(t *testing.T, e *modulestest.Env, jail, addr string) bool {
	t.Helper()
	p, _ := parseAddrOrPrefix(addr)
	elems, err := e.Machine.Backend().Firewall.Elements(context.Background(), system.FirewallSet("ban_"+jail, p.Addr().Is6()))
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(elems, func(el system.SetElement) bool { return el.Value == addr })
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
	time.Sleep(3 * m.bans.pollEvery)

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
	for range 10 {
		e.Machine.Log("racksail-edge.service", system.PriorityInfo,
			`{"msg":"handled request","request":{"remote_ip":"203.0.113.90","method":"POST","uri":"/wp-login.php"},"status":200}`)
	}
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

	list, err := m.bans.list(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list, func(b Ban) bool { return b.Address == "203.0.113.66" })
	if i < 0 || list[i].Jail != JailSSH || list[i].Failures != 3 || !strings.Contains(list[i].Reason, "3 failed SSH sign-ins") || list[i].Remaining <= 0 {
		t.Errorf("bans = %+v", list)
	}
	page, _, err := e.Events.QueryEvents(ctx, events.Query{Types: []string{EventBanAdded}})
	if err != nil || len(page) < 4 {
		t.Errorf("ban events = %d, %v", len(page), err)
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
