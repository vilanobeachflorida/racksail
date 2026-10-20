package network

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func TestBlocklistName(t *testing.T) {
	if got := blocklistName(netip.MustParseAddr("203.0.113.10"), "zen.spamhaus.org"); got != "10.113.0.203.zen.spamhaus.org" {
		t.Errorf("IPv4 = %s", got)
	}
	got := blocklistName(netip.MustParseAddr("2001:db8::1"), "zen.spamhaus.org")
	if want := "1.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.8.b.d.0.1.0.0.2.zen.spamhaus.org"; got != want {
		t.Errorf("IPv6 = %s", got)
	}
	if got := reverseName(netip.MustParseAddr("203.0.113.10")); got != "10.113.0.203.in-addr.arpa" {
		t.Errorf("reverse name = %s", got)
	}
	if !refused([]netip.Addr{netip.MustParseAddr("127.255.255.254")}) || refused([]netip.Addr{netip.MustParseAddr("127.0.0.2")}) || !refused([]netip.Addr{netip.MustParseAddr("192.0.2.1")}) {
		t.Error("refusals aren't told apart from listings")
	}
}

func TestAddressChecks(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	a := addressOf(t, e, "203.0.113.10")
	sub := e.Events.Subscribe(events.Filter{Types: []string{EventAddressListed, EventAddressDelisted}}, 8)
	defer sub.Close()

	next := a.Spec
	next.ReverseName = "mail.example.com"
	e.MustApply(t, changeset.Request{Title: "Name it", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Address.Name(), ID: a.ID, Spec: spec(t, next)}}})
	e.Machine.SetDNS("10.113.0.203.zen.spamhaus.org", netip.MustParseAddr("127.0.0.4"))
	e.Machine.SetDNS("10.113.0.203.bl.spamcop.net", netip.MustParseAddr("127.255.255.254"))
	res, err := m.checkAddress(ctx, e.Services, addressOf(t, e, "203.0.113.10"), defaultBlocklists)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Listed || res.ReverseMatches == nil || *res.ReverseMatches || len(res.ReverseNames) != 1 {
		t.Errorf("check = %+v", res)
	}
	zen := res.Blocklists[slices.IndexFunc(res.Blocklists, func(b BlocklistResult) bool { return b.Zone == "zen.spamhaus.org" })]
	spamcop := res.Blocklists[slices.IndexFunc(res.Blocklists, func(b BlocklistResult) bool { return b.Zone == "bl.spamcop.net" })]
	if !zen.Listed || !slices.Equal(zen.Codes, []string{"127.0.0.4"}) || spamcop.Listed || spamcop.Error == "" {
		t.Errorf("zen = %+v, spamcop = %+v", zen, spamcop)
	}
	if st := addressOf(t, e, "203.0.113.10").Status; !st.Listed || st.CheckedAt == nil {
		t.Errorf("status = %+v", st)
	}
	select {
	case ev := <-sub.C:
		if ev.Type != EventAddressListed || !strings.Contains(ev.Message, "zen.spamhaus.org") {
			t.Errorf("event = %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no listing event")
	}
	items, err := m.attention(ctx, e.Services, time.Now())
	if err != nil || !slices.ContainsFunc(items, func(i inbox.Item) bool { return i.Code == InboxListed && i.Params["address"] == "203.0.113.10" }) {
		t.Errorf("inbox = %+v, %v", items, err)
	}

	e.Machine.SetDNS("10.113.0.203.zen.spamhaus.org")
	e.Machine.SetPTR(netip.MustParseAddr("203.0.113.10"), "mail.example.com")
	res, err = m.checkAddress(ctx, e.Services, addressOf(t, e, "203.0.113.10"), defaultBlocklists)
	if err != nil || res.Listed || res.ReverseMatches == nil || !*res.ReverseMatches {
		t.Errorf("after delisting = %+v, %v", res, err)
	}
	select {
	case ev := <-sub.C:
		if ev.Type != EventAddressDelisted {
			t.Errorf("event = %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no delisting event")
	}
	// A private address with no public one isn't checked: nobody sees it.
	private := addressOf(t, e, "2001:db8::10")
	private.Spec.Address = "10.0.0.5"
	if res, err := m.checkAddress(ctx, e.Services, private, defaultBlocklists); err != nil || res.Skipped == "" || len(res.Blocklists) != 0 {
		t.Errorf("a private address = %+v, %v", res, err)
	}
}

func TestMailCheck(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	res, err := m.checkMail(ctx, e.Services)
	if err != nil || !res.Open || !strings.HasPrefix(res.Result, "220") {
		t.Fatalf("mail check = %+v, %v", res, err)
	}
	e.Machine.SetReachable("gmail-smtp-in.l.google.com:25", false, "")
	res, err = m.checkMail(ctx, e.Services)
	if err != nil || res.Open || !strings.Contains(res.Result, "timeout") {
		t.Fatalf("a blocked port = %+v, %v", res, err)
	}
	if st := settingsOf(t, e).Status; st.Mail == nil || st.Mail.Open {
		t.Errorf("status = %+v", st.Mail)
	}
	items, err := m.attention(ctx, e.Services, time.Now())
	if err != nil || !slices.ContainsFunc(items, func(i inbox.Item) bool { return i.Code == InboxMailBlocked }) {
		t.Errorf("inbox = %+v, %v", items, err)
	}
	page, _, err := e.Events.QueryEvents(ctx, events.Query{Types: []string{EventMailBlocked}})
	if err != nil || len(page) != 1 {
		t.Errorf("blocked events = %d, %v", len(page), err)
	}
}

func TestDailyChecksRunAsJobs(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	m.queueChecks(context.Background())
	e.Settle(t)
	// What the checks found stays, even when a reconcile that read the
	// status before them writes it.
	waitFor(t, "the mail check", func() bool { st := settingsOf(t, e).Status; return st.Mail != nil && st.Mail.Open })
	waitFor(t, "the address check", func() bool { return addressOf(t, e, "203.0.113.10").Status.CheckedAt != nil })
	s := settingsOf(t, e)
	e.Runner.Enqueue(s.ID, "test")
	e.Settle(t)
	waitFor(t, "the mail check after a reconcile", func() bool { st := settingsOf(t, e).Status; return st.Mail != nil && st.Mail.Open })
}

// A status write that leaves out what a check wrote, as a reconcile that
// read the status before it makes, is followed by the check's own again.
func TestWhatChecksWroteOutlivesAReconcile(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	s := settingsOf(t, e)
	check := MailCheck{Target: "mx.example.net", Open: true, At: time.Now().UTC().Truncate(time.Second)}
	if err := m.setSettingsStatus(ctx, "mail", func(st *SettingsStatus) { st.Mail = &check }); err != nil {
		t.Fatal(err)
	}
	stale := s.Status
	stale.Mail = nil
	raw, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:reconciler"}, func(tx store.Tx) error { return tx.UpdateStatus(ctx, s.ID, raw) }); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the mail check to be written again", func() bool {
		st := settingsOf(t, e).Status
		return st.Mail != nil && st.Mail.Target == "mx.example.net"
	})
}
