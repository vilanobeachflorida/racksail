package mail

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// check runs a domain's checklist and returns one check.
func (e *mailEnv) check(t *testing.T, id string) DeliverabilityCheck {
	t.Helper()
	d, err := Domain.Get(context.Background(), e.Store, e.u.domain)
	if err != nil {
		t.Fatal(err)
	}
	var found *DeliverabilityCheck
	for _, c := range e.mod.deliverability(context.Background(), e.Store, d).Checks {
		if _, known := checkDetails[c.Code]; !known || !strings.HasPrefix(c.Code, c.ID+".") || c.Detail == "" {
			t.Errorf("the %s check found %q: %q", c.ID, c.Code, c.Detail)
		}
		if c.ID == id {
			found = &c
		}
	}
	if found != nil {
		return *found
	}
	t.Fatalf("the checklist has no %s check", id)
	return DeliverabilityCheck{}
}

func TestCustomHostname(t *testing.T) {
	e := newMailEnv(t)
	srv := e.server(t)
	spec := srv.Spec
	spec.Hostname = "mail.example.com"
	e.MustApply(t, changeset.Request{Title: "Name the mail server", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: kindServer, ID: srv.ID, Spec: modulestest.JSON(t, spec),
	}}})
	// The hostname's address, and the record that takes every domain's
	// DMARC reports, are the server's.
	owned := e.dns.Owned(srv.ID)
	if len(owned) != 2 || !slices.Contains(owned, capabilities.DNSRecord{Name: "mail.example.com", Type: capabilities.DNSA, Value: "203.0.113.10", Owner: srv.ID}) ||
		!slices.Contains(owned, capabilities.DNSRecord{Name: "*._report._dmarc.mail.example.com", Type: capabilities.DNSTXT, Value: "v=DMARC1", Owner: srv.ID}) {
		t.Fatalf("the hostname's records are %+v", owned)
	}
	if c := e.check(t, "hostname"); c.State != statePass {
		t.Errorf("the hostname check: %+v", c)
	}
	// Every domain's MX follows the hostname.
	mx := false
	for _, r := range e.dns.Owned(e.u.domain) {
		mx = mx || r.Type == capabilities.DNSMX && r.Value == "10 mail.example.com"
	}
	if !mx {
		t.Errorf("the domain's MX doesn't name the new hostname: %+v", e.dns.Owned(e.u.domain))
	}

	// A hostname that leads elsewhere fails the check.
	spec.Hostname = "mx.elsewhere.example"
	e.MustApply(t, changeset.Request{Title: "Rename the mail server", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: kindServer, ID: srv.ID, Spec: modulestest.JSON(t, spec),
	}}})
	if owned := e.dns.Owned(srv.ID); len(owned) != 0 {
		t.Errorf("records of a zone this server doesn't serve were kept: %+v", owned)
	}
	e.dns.Publish(capabilities.DNSRecord{Name: "mx.elsewhere.example", Type: capabilities.DNSA, Value: "192.0.2.80"})
	if c := e.check(t, "hostname"); c.State != stateFail || !strings.Contains(c.Detail, "192.0.2.80") {
		t.Errorf("the hostname check: %+v", c)
	}
}

func TestRecordConflicts(t *testing.T) {
	e := newMailEnv(t)
	ctx := context.Background()
	// Someone pointed autoconfig at a site of their own before mail came.
	e.dns.AddRecord(capabilities.DNSRecord{Name: "autoconfig.example.com", Type: capabilities.DNSA, Value: "192.0.2.10"})
	d, err := Domain.Get(ctx, e.Store, e.u.domain)
	if err != nil {
		t.Fatal(err)
	}
	c, err := fixChange(d, FixPublishRecords)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: fixTitle(FixPublishRecords, "example.com"), Changes: []changeset.Change{c}})
	d, _ = Domain.Get(ctx, e.Store, e.u.domain)
	var conflict string
	for _, r := range d.Status.Records {
		if r.Name == "autoconfig.example.com" {
			conflict = r.Conflict
			if r.Managed {
				t.Error("a record the zone can't hold is counted as kept")
			}
		}
	}
	if conflict == "" {
		t.Fatalf("no conflict among %+v", d.Status.Records)
	}
	if rc := e.check(t, "records"); rc.State != stateFail || rc.Fix != FixPublishRecords || !strings.Contains(rc.Detail, "clash") {
		t.Errorf("the records check: %+v", rc)
	}
}

func TestPublishRecordsFix(t *testing.T) {
	e := newMailEnv(t)
	ctx := context.Background()
	d, _ := Domain.Get(ctx, e.Store, e.u.domain)
	spec := d.Spec
	spec.DNS = "manual"
	e.MustApply(t, changeset.Request{Title: "Keep the records by hand", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: kindDomain, ID: d.ID, Spec: modulestest.JSON(t, spec),
	}}})
	if owned := e.dns.Owned(d.ID); len(owned) != 0 {
		t.Fatalf("records kept by hand stayed in this server's DNS: %+v", owned)
	}
	if rc := e.check(t, "records"); rc.State != stateFail || rc.Fix != FixPublishRecords {
		t.Errorf("the records check: %+v", rc)
	}
	d, _ = Domain.Get(ctx, e.Store, e.u.domain)
	c, err := fixChange(d, FixPublishRecords)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: fixTitle(FixPublishRecords, "example.com"), Changes: []changeset.Change{c}})
	if owned := e.dns.Owned(d.ID); len(owned) < 5 {
		t.Errorf("publishing kept %+v", owned)
	}
	// Every record the domain needs is in its own zone: the one that lets
	// the hostname take its reports is the server's.
	rc := e.check(t, "records")
	if rc.State != statePass {
		t.Errorf("after the fix: %+v", rc)
	}
	for _, r := range rc.Records {
		if !r.Managed || !r.Found || strings.Contains(r.Name, "._report._dmarc.") {
			t.Errorf("%s %s: kept %v, found %v", r.Name, r.Type, r.Managed, r.Found)
		}
	}
}

func TestAlignmentCheck(t *testing.T) {
	e := newMailEnv(t)
	ctx := context.Background()
	if c := e.check(t, "alignment"); c.State != stateUnknown {
		t.Errorf("without reports: %+v", c)
	}
	now := time.Now().UTC()
	add := func(id string, messages, failed int64, rows ...DMARCRow) {
		t.Helper()
		if _, err := e.mod.reportStore().AddDMARC(ctx, DMARCReport{
			ID: id, Domain: "example.com", Org: "receiver.example", ReportID: id,
			Begin: now.Add(-48 * time.Hour), End: now.Add(-24 * time.Hour), Received: now,
			Messages: messages, Failed: failed, Rows: rows,
		}); err != nil {
			t.Fatal(err)
		}
	}
	add("r1", 40, 0, DMARCRow{SourceIP: "203.0.113.10", Count: 40, DKIM: "pass", SPF: "pass"})
	if c := e.check(t, "alignment"); c.State != statePass {
		t.Errorf("with clean reports: %+v", c)
	}
	add("r2", 60, 20,
		DMARCRow{SourceIP: "203.0.113.10", Count: 40, DKIM: "pass", SPF: "pass"},
		DMARCRow{SourceIP: "198.51.100.7", Count: 15, DKIM: "fail", SPF: "fail"},
		DMARCRow{SourceIP: "198.51.100.8", Count: 5, DKIM: "fail", SPF: "fail"})
	c := e.check(t, "alignment")
	if c.State != stateFail || !strings.Contains(c.Detail, "20 of the 100") || !strings.HasPrefix(strings.SplitN(c.Detail, "most of them from ", 2)[1], "198.51.100.7") {
		t.Errorf("with forgeries: %+v", c)
	}
	// Reports of another domain don't count.
	if _, err := e.mod.reportStore().AddDMARC(ctx, DMARCReport{ID: "r3", Domain: "example.org", Org: "x", ReportID: "r3", End: now, Messages: 9, Failed: 9}); err != nil {
		t.Fatal(err)
	}
	if again := e.check(t, "alignment"); again.Detail != c.Detail {
		t.Errorf("another domain's report counted: %+v", again)
	}
}

func TestClientSetup(t *testing.T) {
	e := newMailEnv(t)
	ctx := context.Background()
	mb, err := Mailbox.Get(ctx, e.Store, e.u.mailbox)
	if err != nil {
		t.Fatal(err)
	}
	setup := e.mod.clientSetup(ctx, e.Store, mb)
	host := e.mod.hostname(ctx, e.Store)
	if setup.Username != "jo@example.com" || len(setup.Incoming) != 2 || setup.Incoming[0] != (ClientServer{Protocol: "imap", Host: host, Port: 993, Security: "tls"}) {
		t.Errorf("the setup is %+v", setup)
	}
	if setup.Autoconfig != "https://autoconfig.example.com/mail/config-v1.1.xml" || setup.Webmail != "" || setup.JMAP != "" {
		t.Errorf("where apps find it: %+v", setup)
	}
	srv := e.server(t)
	spec := srv.Spec
	spec.Protocols.POP3 = true
	e.MustApply(t, changeset.Request{Title: "POP3", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: kindServer, ID: srv.ID, Spec: modulestest.JSON(t, spec)}}})
	if setup := e.mod.clientSetup(ctx, e.Store, mb); len(setup.Incoming) != 4 || setup.Incoming[2].Port != 995 {
		t.Errorf("with POP3: %+v", setup.Incoming)
	}
}

func TestLearnFromTheQuarantine(t *testing.T) {
	e := newMailEnv(t)
	ctx := context.Background()
	msg := "From: <spammer@example.net>\r\nTo: <jo@example.com>\r\nSubject: Win\r\nMessage-ID: <q2@example.net>\r\nX-Racksail-Test: quarantine\r\n\r\nWin big.\r\n"
	if _, err := e.Machine.Backend().Exec.Run(ctx, system.Command{Path: sendmail, Args: []string{"-i", "-f", "spammer@example.net", "--", "jo@example.com"}, Stdin: []byte(msg)}); err != nil {
		t.Fatal(err)
	}
	held, err := e.mod.quarantined(ctx, "")
	if err != nil || len(held) != 1 {
		t.Fatalf("held %+v, %v", held, err)
	}
	srv := e.server(t)
	cs := e.action(t, kindServer, srv.ID, "learn_messages", LearnInput{IDs: []string{held[0].ID}, As: "spam"})
	if cs.State != "applied" {
		t.Fatalf("learning: %+v", cs)
	}
	if held, _ := e.mod.quarantined(ctx, ""); len(held) != 0 {
		t.Errorf("spam stayed held: %+v", held)
	}
	learned := false
	for _, c := range e.Machine.Calls() {
		learned = learned || c.Op == "run" && strings.HasSuffix(c.Target, rspamc)
	}
	if !learned {
		t.Errorf("Rspamd wasn't taught: %v", e.Machine.Calls())
	}
	again, err := e.Submit(t, changeset.Request{Title: "again", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: kindServer, ID: srv.ID, Action: "learn_messages", Input: modulestest.JSON(t, LearnInput{IDs: []string{held[0].ID}, As: "ham"}),
	}}})
	if err == nil && again.State == changeset.StateApplied {
		t.Error("learning from a message that isn't held went through")
	}
}

// TestCheckDetailsHaveUIWords holds the UI's catalog to the checklist:
// every code a check finds has its words there, the same in English, and
// the catalog words no code the checks don't find.
func TestCheckDetailsHaveUIWords(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "ui", "src", "modules", "mail", "screens", "messages", "en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var catalog map[string]string
	if err := json.Unmarshal(raw, &catalog); err != nil {
		t.Fatal(err)
	}
	for code, english := range checkDetails {
		if got, ok := catalog["mail.check.detail."+code]; !ok {
			t.Errorf("the UI's catalog doesn't word %s", code)
		} else if got != english {
			t.Errorf("the UI words %s as %q, the API as %q", code, got, english)
		}
	}
	for id := range catalog {
		if code, ok := strings.CutPrefix(id, "mail.check.detail."); ok {
			if _, known := checkDetails[code]; !known {
				t.Errorf("the UI's catalog words %s, which no check finds", code)
			}
		}
	}
}

// A second SPF or DMARC policy where the domain's own is voids both, so
// the check fails though receivers find the domain's own, as when a zone
// kept the old server's beside it. Other TXT records there don't count.
func TestSecondPoliciesFailTheirChecks(t *testing.T) {
	e := newMailEnv(t)
	e.dns.Publish(capabilities.DNSRecord{Name: "example.com", Type: capabilities.DNSTXT, Value: "site-verification=v=spf1"})
	if c := e.check(t, "spf"); c.State != statePass {
		t.Fatalf("the SPF check with the domain's own policy: %+v", c)
	}
	if c := e.check(t, "dmarc"); c.Code != "dmarc.none" {
		t.Fatalf("the DMARC check with the domain's own policy: %+v", c)
	}
	e.dns.Publish(
		capabilities.DNSRecord{Name: "example.com", Type: capabilities.DNSTXT, Value: "v=spf1 +a +mx ~all"},
		capabilities.DNSRecord{Name: "_dmarc.example.com", Type: capabilities.DNSTXT, Value: "V=DMARC1; p=reject"},
	)
	if c := e.check(t, "spf"); c.State != stateFail || c.Code != "spf.multiple" || c.Params["count"] != "2" || !strings.Contains(c.Detail, "find 2 SPF records") {
		t.Errorf("the SPF check with a second policy: %+v", c)
	}
	if c := e.check(t, "dmarc"); c.State != stateFail || c.Code != "dmarc.multiple" || c.Params["count"] != "2" || c.Fix != "" {
		t.Errorf("the DMARC check with a second policy: %+v", c)
	}
}

func TestCheckDetailsCountAndName(t *testing.T) {
	var c DeliverabilityCheck
	c.found(stateFail, "records.missing", "count", 1)
	if c.Detail != "1 of the records isn't there yet. Make them where the domain's DNS is hosted, as listed." || c.Params["count"] != "1" {
		t.Errorf("one record: %q %v", c.Detail, c.Params)
	}
	c.found(stateFail, "records.missing", "count", 3)
	if !strings.HasPrefix(c.Detail, "3 of the records aren't there yet.") {
		t.Errorf("three records: %q", c.Detail)
	}
	c.found(statePass, "reverse_dns.pass", "address", netip.MustParseAddr("203.0.113.10"), "hostname", "mail.example.com")
	if c.Detail != "203.0.113.10 is mail.example.com both ways." || c.Params["address"] != "203.0.113.10" || c.State != statePass {
		t.Errorf("reverse DNS: %+v", c)
	}
	c.found(statePass, "dkim.pass")
	if c.Params != nil || c.Code != "dkim.pass" {
		t.Errorf("a detail without values keeps the last one's: %+v", c)
	}
}
