package mail

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

func journal(lines ...string) []system.JournalEntry {
	at := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	var out []system.JournalEntry
	for i, l := range lines {
		program, msg, _ := strings.Cut(l, ": ")
		out = append(out, system.JournalEntry{Time: at.Add(time.Duration(i) * time.Second), Identifier: program, Message: msg, Unit: "postfix@-.service"})
	}
	return out
}

func TestParseTrace(t *testing.T) {
	entries := journal(
		"postfix/smtpd: 4bQxYk2rLzz9vQ: client=mail-wr1.example.org[203.0.113.7]",
		"postfix/cleanup: 4bQxYk2rLzz9vQ: message-id=<CAF1@example.org>",
		"postfix/qmgr: 4bQxYk2rLzz9vQ: from=<ann@example.org>, size=2210, nrcpt=2 (queue active)",
		"rspamd: rspamd_task_write_log: id: <CAF1@example.org>, qid: <4bQxYk2rLzz9vQ>, ip: 203.0.113.7, from: <ann@example.org>, (default: F (no action): [-1.20/15.00] [BAYES_HAM(-3.00){99.99%;},R_SPF_ALLOW(-0.20){+ip4:203.0.113.0/24;},MIME_GOOD(-0.10){text/plain;}]), len: 2210",
		"postfix/lmtp: 4bQxYk2rLzz9vQ: to=<jo@example.com>, relay=/var/spool/racksail-mail/lmtp/cyrus.sock[/var/spool/racksail-mail/lmtp/cyrus.sock], delay=0.21, delays=0.1/0.01/0.01/0.09, dsn=2.1.5, status=sent (250 2.1.5 Ok SESSIONID=<cyrus-1>)",
		"postfix/smtp: 4bQxYk2rLzz9vQ: to=<sam@example.net>, orig_to=<sales@example.com>, relay=mx.example.net[198.51.100.25]:25, delay=31, delays=0.1/0/30/0, dsn=4.4.1, status=deferred (connect to mx.example.net[198.51.100.25]:25: Connection timed out)",
		"postfix/smtpd: NOQUEUE: reject: RCPT from unknown[192.0.2.66]: 554 5.7.1 <x@example.com>: Relay access denied; from=<spam@example.biz> to=<x@example.com> proto=ESMTP helo=<spam>",
		"postfix/cleanup: 4bQxZ01Wkcz9vR: message-id=<win@example.biz>",
		"postfix/qmgr: 4bQxZ01Wkcz9vR: from=<win@example.biz>, size=900, nrcpt=1 (queue active)",
		"postfix/cleanup: 4bQxZ01Wkcz9vR: milter-hold: END-OF-MESSAGE from unknown[192.0.2.67]: milter triggers HOLD action; from=<win@example.biz> to=<jo@example.com>",
		"postfix/smtp: 4bQxZ9pQrsz9vS: to=<nobody@example.net>, relay=mx.example.net[198.51.100.25]:25, delay=1, delays=0.1/0/0.4/0.5, dsn=5.1.1, status=bounced (host mx.example.net[198.51.100.25] said: 550 5.1.1 User unknown (in reply to RCPT TO command))",
		"postfix/qmgr: 4bQxZ9pQrsz9vS: removed",
	)
	msgs := ParseTrace(entries)
	if len(msgs) != 4 {
		t.Fatalf("found %d messages: %+v", len(msgs), msgs)
	}
	byID := map[string]TraceMessage{}
	for _, m := range msgs {
		byID[m.QueueID] = m
	}
	first := byID["4bQxYk2rLzz9vQ"]
	if first.MessageID != "CAF1@example.org" || first.From != "ann@example.org" || first.Size != 2210 || first.Client != "mail-wr1.example.org[203.0.113.7]" {
		t.Errorf("the first message: %+v", first)
	}
	if first.Status != "deferred" || len(first.Recipients) != 2 || first.Recipients[0].Status != "sent" || first.Recipients[1].DSN != "4.4.1" {
		t.Errorf("its recipients: %s %+v", first.Status, first.Recipients)
	}
	if first.Spam == nil || first.Spam.Action != "no action" || first.Spam.Score != -1.2 || !slices.Equal(first.Spam.Symbols, []string{"BAYES_HAM", "R_SPF_ALLOW", "MIME_GOOD"}) {
		t.Errorf("its verdict: %+v", first.Spam)
	}
	if byID["4bQxZ01Wkcz9vR"].Status != "held" || byID["4bQxZ9pQrsz9vS"].Status != "bounced" {
		t.Errorf("held %q, bounced %q", byID["4bQxZ01Wkcz9vR"].Status, byID["4bQxZ9pQrsz9vS"].Status)
	}
	rejected := byID[""]
	if rejected.Status != "rejected" || rejected.From != "spam@example.biz" || rejected.Recipients[0].DSN != "5.7.1" {
		t.Errorf("the refusal: %+v", rejected)
	}
	if !msgs[0].Received.After(msgs[len(msgs)-1].Received) {
		t.Error("the newest message isn't first")
	}
	for q, want := range map[string]int{"jo@example.com": 2, "4bQxYk2rLzz9vQ": 1, "<CAF1@example.org>": 1, "example.net": 2, "@example.biz": 2, "nobody@else.example": 0} {
		n := 0
		for _, m := range msgs {
			if m.matches(q) {
				n++
			}
		}
		if n != want {
			t.Errorf("%q matches %d messages, not %d", q, n, want)
		}
	}
}

func TestReverseName(t *testing.T) {
	if got := reverseName(netip.MustParseAddr("203.0.113.10"), "in-addr.arpa"); got != "10.113.0.203.in-addr.arpa" {
		t.Errorf("IPv4: %s", got)
	}
	got := reverseName(netip.MustParseAddr("2001:db8::1"), "ip6.arpa")
	if !strings.HasPrefix(got, "1.0.0.0.") || !strings.HasSuffix(got, ".8.b.d.0.1.0.0.2.ip6.arpa") {
		t.Errorf("IPv6: %s", got)
	}
}

func TestDescribeMessage(t *testing.T) {
	raw := "From: =?utf-8?q?J=C3=B6rg?= <jorg@example.org>\r\nTo: jo@example.com\r\nSubject: Invoice\r\nX-Spamd-Result: default: False [11.20 / 15.00]\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b1\r\n\r\n--b1\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\n" +
		"UGxlYXNlIHBheS4=\r\n--b1\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=invoice.pdf\r\n\r\nJVBERi0=\r\n--b1--\r\n"
	v := describeMessage([]byte(raw))
	if v.From != "Jörg <jorg@example.org>" || v.Subject != "Invoice" || v.Text != "Please pay." {
		t.Errorf("read %+v", v)
	}
	if len(v.Parts) != 1 || v.Parts[0].Name != "invoice.pdf" || v.Spam == nil {
		t.Errorf("parts %+v, spam %+v", v.Parts, v.Spam)
	}
	if v.Headers[0].Name != "From" || len(v.Headers) != 6 {
		t.Errorf("headers %+v", v.Headers)
	}
}

func TestDeriveDKIM(t *testing.T) {
	material := make([]byte, 32)
	for i := range material {
		material[i] = byte(i)
	}
	a, err := deriveDKIM(material, "rs1", "rsa", 2048)
	if err != nil {
		t.Fatal(err)
	}
	b, err := deriveDKIM(material, "rs1", "rsa", 2048)
	if err != nil {
		t.Fatal(err)
	}
	if string(a.Private) != string(b.Private) || a.Record != b.Record {
		t.Error("the same material gave two keys")
	}
	block, _ := pem.Decode(a.Private)
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := key.Validate(); err != nil || key.N.BitLen() != 2048 {
		t.Errorf("the key: %d bits, %v", key.N.BitLen(), err)
	}
	var _ *rsa.PrivateKey = key
	ed, err := deriveDKIM(material, "ed1", "ed25519", 0)
	if err != nil || !strings.HasPrefix(ed.Record, "v=DKIM1; k=ed25519; p=") {
		t.Errorf("ed25519: %+v, %v", ed, err)
	}
	material[0] = 99
	c, _ := deriveDKIM(material, "rs1", "rsa", 2048)
	if c.Record == a.Record {
		t.Error("other material gave the same key")
	}
}

func TestFixChange(t *testing.T) {
	d := testDomain(DomainSpec{Name: "example.com", DKIM: DKIMSettings{Mode: "off"}, MTASTS: MTASTSSettings{Mode: "off"}, TLSReports: "off"})
	for _, fix := range Fixes {
		c, err := fixChange(d, fix)
		if fix == FixPublishRecords {
			if err != nil || c.Op != "update" {
				t.Errorf("%s: %+v, %v", fix, c, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", fix, err)
		}
		if fixTitle(fix, "example.com") == "" {
			t.Errorf("%s has no title", fix)
		}
	}
	if _, err := fixChange(d, "make_coffee"); !ErrNoFix.Is(err) {
		t.Errorf("an unknown fix: %v", err)
	}
}

func testDomain(spec DomainSpec) *store.Object[DomainSpec, DomainStatus] {
	return &store.Object[DomainSpec, DomainStatus]{Meta: store.Meta{ID: store.NewID("mdom"), Kind: kindDomain, Revision: 3}, Spec: spec}
}

func TestPruneKeepsLongerDomains(t *testing.T) {
	in := PruneFilesInput{Dir: "/etc/racksail/generated/mail/dkim", Prefix: "example.co.", Suffix: ".key", Keep: []string{"example.co.rs2.key"}}
	for name, want := range map[string]bool{
		"example.co.rs1.key":    true,
		"example.co.rs2.key":    false,
		"example.co.uk.rs1.key": false,
		"example.co..key":       false,
		"example.com.rs1.key":   false,
		"example.co.rs1.pub":    false,
	} {
		if got := in.pruned(name); got != want {
			t.Errorf("pruned(%s) = %v", name, got)
		}
	}
}

func TestParseQueue(t *testing.T) {
	data := []byte(`{"queue_name":"deferred","queue_id":"4bQxYk2rLzz9vQ","arrival_time":1760918500,"message_size":2210,"sender":"ann@example.org","recipients":[{"address":"sam@example.net","delay_reason":"connect to mx.example.net[198.51.100.25]:25: Connection timed out"}]}
{"queue_name":"hold","queue_id":"4bQxZ01Wkcz9vR","arrival_time":1760918400,"message_size":900,"sender":"win@example.biz","recipients":[{"address":"jo@example.com"}]}

`)
	msgs, err := ParseQueue(data)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("read %+v, %v", msgs, err)
	}
	// Oldest first.
	if msgs[0].ID != "4bQxZ01Wkcz9vR" || msgs[0].Queue != "hold" || msgs[1].Recipients[0].Reason == "" || msgs[1].Size != 2210 || msgs[1].Arrived.Unix() != 1760918500 {
		t.Errorf("the queue: %+v", msgs)
	}
	if _, err := ParseQueue([]byte("not json\n")); err == nil {
		t.Error("a broken queue listing read")
	}
}

func TestTraceForADomain(t *testing.T) {
	msgs := ParseTrace(journal(
		"postfix/qmgr: 4bQyAAAAAAz9vQ: from=<SRS0=Hk3d=ZZ=example.org=ann@mail.example.net>, size=900, nrcpt=2 (queue active)",
		"rspamd: rspamd_task_write_log: id: <x1@example.org>, qid: <4bQyAAAAAAz9vQ>, ip: 203.0.113.7, from: <ann@example.org>, (default: F (no action): [0.10/15.00] [MIME_GOOD(-0.10){text/plain;}]), len: 900, rcpts: <jo@example.com,lee@other.example>",
		"postfix/lmtp: 4bQyAAAAAAz9vQ: to=<jo@example.com>, relay=cyrus, dsn=2.1.5, status=sent (250 2.1.5 Ok)",
		"postfix/lmtp: 4bQyAAAAAAz9vQ: to=<lee@other.example>, relay=cyrus, dsn=2.1.5, status=sent (250 2.1.5 Ok)",
	))
	if len(msgs) != 1 || msgs[0].From != "ann@example.org" || !msgs[0].matches("ann@example.org") {
		t.Fatalf("the sender isn't the one who wrote: %+v", msgs)
	}
	mine := msgs[0].within("example.com")
	if len(mine.Recipients) != 1 || mine.Recipients[0].Address != "jo@example.com" {
		t.Errorf("example.com sees recipients %+v", mine.Recipients)
	}
	for _, e := range mine.Events {
		if strings.Contains(e.Text, "lee@other.example") {
			t.Errorf("example.com sees another domain's recipient: %s", e.Text)
		}
	}
	if len(mine.Events) != 3 || len(msgs[0].Recipients) != 2 {
		t.Errorf("events %+v; the whole message still has %+v", mine.Events, msgs[0].Recipients)
	}
	// What a domain sends, it sees all of.
	sent := TraceMessage{From: "jo@example.com", Recipients: []TraceRecipient{{Address: "lee@other.example"}}}
	if got := sent.within("example.com"); len(got.Recipients) != 1 {
		t.Errorf("the sender doesn't see its recipients: %+v", got)
	}
	for in, want := range map[string]string{
		"SRS0=Hk3d=ZZ=example.org=ann@mail.example.net": "ann@example.org",
		"srs0=Hk3d=ZZ=example.org=a=b@mail.example.net": "a=b@example.org",
		"SRS0=broken@mail.example.net":                  "SRS0=broken@mail.example.net",
		"ann@example.org":                               "ann@example.org",
	} {
		if got := srsOriginal(in); got != want {
			t.Errorf("srsOriginal(%s) = %s", in, got)
		}
	}
}
