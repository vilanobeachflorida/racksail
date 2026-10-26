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

func FuzzParsers(f *testing.F) {
	f.Add("Failed password for root from 203.0.113.66 port 4242 ssh2")
	f.Add("warning: unknown[203.0.113.80]: SASL LOGIN authentication failed")
	f.Fuzz(func(t *testing.T, msg string) {
		for _, addr := range []netip.Addr{parsedSSH(msg), parsedMail(msg)} {
			if addr.IsValid() && addr.Is4In6() {
				t.Fatalf("%q gave an IPv4 address written as IPv6: %v", msg, addr)
			}
		}
	})
}

func parsedSSH(msg string) netip.Addr  { a, _, _ := ParseSSH(msg); return a }
func parsedMail(msg string) netip.Addr { a, _ := ParseMail(msg); return a }

// edgeLine is a line the edge logs for a request whose WordPress sign-ins
// failed, as its log writes it, as text or JSON.
func edgeLine(t *testing.T, client string, failures int, asJSON bool) string {
	t.Helper()
	var b strings.Builder
	var h slog.Handler = slog.NewTextHandler(&b, nil)
	if asJSON {
		h = slog.NewJSONHandler(&b, nil)
	}
	slog.New(h).Warn(edge.SignInFailedMessage, "app", edge.AppWordPress, "client", client, "host", "blog.test", "failures", failures)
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
	// What the edge logs of failed WordPress sign-ins: one request at a
	// time, and an XML-RPC request that tried several.
	for range 4 {
		e.Machine.Log("racksail-edge.service", system.PriorityWarning, edgeLine(t, "203.0.113.90", 1, false))
	}
	e.Machine.Log("racksail-edge.service", system.PriorityWarning, edgeLine(t, "203.0.113.90", 6, true))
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
