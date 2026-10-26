package mail

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// Report mail comes from anyone, and the mail log and the queue hold what
// senders wrote; reading them never panics, whatever they hold.

func FuzzReportMessage(f *testing.F) {
	f.Add(dmarcMessage(f))
	f.Add(tlsMessage(f))
	f.Add([]byte("Content-Type: multipart/mixed; boundary=x\r\n\r\n--x\r\nContent-Type: multipart/mixed; boundary=y\r\n\r\n--y\r\n\r\n--x--\r\n"))
	f.Add([]byte("Content-Type: application/gzip\r\nContent-Transfer-Encoding: base64\r\n\r\nH4sIAAAAAAAA\r\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _, _ = ParseReportMessage(data, time.Unix(0, 0))
		_, _ = ParseDMARCReport(data, time.Unix(0, 0))
		_, _ = ParseTLSReport(data, time.Unix(0, 0))
	})
}

func FuzzTrace(f *testing.F) {
	f.Add("postfix/qmgr: 4bQxYk2rLzz9vQ: from=<ann@example.org>, size=2210, nrcpt=2 (queue active)\n" +
		"rspamd: rspamd_task_write_log: id: <CAF1@example.org>, qid: <4bQxYk2rLzz9vQ>, ip: 203.0.113.7, from: <ann@example.org>, (default: F (no action): [-1.20/15.00] [BAYES_HAM(-3.00){99.99%;}]), len: 2210\n" +
		"postfix/smtp: 4bQxYk2rLzz9vQ: to=<sam@example.net>, orig_to=<sales@example.com>, relay=mx.example.net[198.51.100.25]:25, dsn=4.4.1, status=deferred (timed out)")
	f.Add("postfix/smtpd: NOQUEUE: reject: RCPT from unknown[192.0.2.66]: 554 5.7.1 <x@example.com>: Relay access denied; from=<> to=<x@example.com>")
	f.Add("rspamd: rspamd_task_write_log: qid: <>, (default: F (: [")
	f.Fuzz(func(t *testing.T, log string) {
		msgs := ParseTrace(journal(strings.Split(log, "\n")...))
		for _, m := range msgs {
			_ = m.matches("example.com")
			_ = m.about("example.com")
		}
	})
}

func FuzzQueue(f *testing.F) {
	f.Add([]byte(`{"queue_name":"deferred","queue_id":"4bQxYk2rLzz9vQ","arrival_time":1760918400,"message_size":2210,"sender":"ann@example.org","recipients":[{"address":"sam@example.net","delay_reason":"connect to mx.example.net: Connection timed out"}]}` + "\n"))
	f.Add([]byte("{}\n\n{\"recipients\":null}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if msgs, err := ParseQueue(data); err == nil && len(msgs) > bytes.Count(data, []byte("{")) {
			t.Errorf("%d messages from %q", len(msgs), data)
		}
	})
}
