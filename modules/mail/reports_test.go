package mail

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
)

const dmarcXML = `<?xml version="1.0" encoding="UTF-8" ?>
<feedback>
  <report_metadata>
    <org_name>google.com</org_name>
    <email>noreply-dmarc-support@google.com</email>
    <report_id>13467185421234567890</report_id>
    <date_range><begin>%d</begin><end>%d</end></date_range>
  </report_metadata>
  <policy_published><domain>%s</domain><adkim>r</adkim><aspf>r</aspf><p>none</p><sp>none</sp><pct>100</pct></policy_published>
  <record>
    <row><source_ip>203.0.113.10</source_ip><count>12</count><policy_evaluated><disposition>none</disposition><dkim>pass</dkim><spf>pass</spf></policy_evaluated></row>
    <identifiers><header_from>example.com</header_from></identifiers>
    <auth_results><dkim><domain>example.com</domain><result>pass</result><selector>rs1</selector></dkim><spf><domain>example.com</domain><result>pass</result></spf></auth_results>
  </record>
  <record>
    <row><source_ip>192.0.2.99</source_ip><count>3</count><policy_evaluated><disposition>none</disposition><dkim>fail</dkim><spf>fail</spf></policy_evaluated></row>
    <identifiers><header_from>example.com</header_from></identifiers>
    <auth_results><spf><domain>spoofer.example</domain><result>softfail</result></spf></auth_results>
  </record>
</feedback>`

const tlsJSON = `{"organization-name":"Google Inc.","date-range":{"start-datetime":"%[1]sT00:00:00Z","end-datetime":"%[1]sT23:59:59Z"},
"contact-info":"smtp-tls-reporting@google.com","report-id":"%[1]sT00:00:00Z_example.com",
"policies":[{"policy":{"policy-type":"sts","policy-string":["version: STSv1","mode: testing"],"policy-domain":"example.com","mx-host":["mail.example.net"]},
"summary":{"total-successful-session-count":40,"total-failure-session-count":2},
"failure-details":[{"result-type":"certificate-expired","sending-mta-ip":"198.51.100.4","receiving-mx-hostname":"mail.example.net","failed-session-count":2}]}]}`

func wrap76(s string) string {
	var b strings.Builder
	for len(s) > 76 {
		b.WriteString(s[:76] + "\r\n")
		s = s[76:]
	}
	return b.String() + s + "\r\n"
}

// reportDay is the day the reports cover: yesterday, so the collection
// doesn't prune them as old.
var reportDay = time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -1)

// dmarcMessage is an aggregate report as Google sends it: the XML zipped
// and attached.
func dmarcMessage(t testing.TB) []byte { return dmarcMessageFor(t, "Example.com") }

func dmarcMessageFor(t testing.TB, domain string) []byte {
	var z bytes.Buffer
	zw := zip.NewWriter(&z)
	f, err := zw.Create("google.com!example.com!1760918400!1761004799.xml")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(f, dmarcXML, reportDay.Unix(), reportDay.Unix()+86399, domain)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return []byte("From: noreply-dmarc-support@google.com\r\nTo: reports@mail.example.net\r\n" +
		"Subject: Report domain: example.com Submitter: google.com Report-ID: 13467185421234567890\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\"b1\"\r\n\r\n" +
		"--b1\r\nContent-Type: text/plain\r\n\r\nThis is an aggregate report from google.com.\r\n" +
		"--b1\r\nContent-Type: application/zip; name=\"google.com!example.com!1760918400!1761004799.zip\"\r\n" +
		"Content-Transfer-Encoding: base64\r\nContent-Disposition: attachment\r\n\r\n" +
		wrap76(base64.StdEncoding.EncodeToString(z.Bytes())) + "--b1--\r\n")
}

// tlsMessage is a TLS report as RFC 8460 has it sent: gzipped JSON in a
// multipart/report.
func tlsMessage(t testing.TB) []byte {
	var g bytes.Buffer
	gw := gzip.NewWriter(&g)
	fmt.Fprintf(gw, tlsJSON, reportDay.Format(time.DateOnly))
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return []byte("From: noreply-smtp-tls-reporting@google.com\r\nTo: reports@mail.example.net\r\nSubject: Report Domain: example.com\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: multipart/report; report-type=\"tlsrpt\"; boundary=\"r1\"\r\n\r\n" +
		"--r1\r\nContent-Type: text/plain\r\n\r\nThis is a TLS report.\r\n" +
		"--r1\r\nContent-Type: application/tlsrpt+gzip; name=\"google.com!example.com!1760832000!1760918399.json.gz\"\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" + wrap76(base64.StdEncoding.EncodeToString(g.Bytes())) + "--r1--\r\n")
}

func TestParseReportMessages(t *testing.T) {
	received := time.Date(2026, 10, 20, 1, 0, 0, 0, time.UTC)
	dmarc, tls, err := ParseReportMessage(dmarcMessage(t), received)
	if err != nil || len(dmarc) != 1 || len(tls) != 0 {
		t.Fatalf("the DMARC report reads %+v %+v, %v", dmarc, tls, err)
	}
	d := dmarc[0]
	if d.Domain != "example.com" || d.Org != "google.com" || d.ReportID != "13467185421234567890" || d.Messages != 15 || d.Failed != 3 ||
		len(d.Rows) != 2 || d.Rows[0].DKIMResult != "pass" || d.Rows[1].SPFDomain != "spoofer.example" || !d.Received.Equal(received) ||
		!d.Begin.Equal(reportDay) || d.ID == "" {
		t.Errorf("the DMARC report: %+v", d)
	}
	dmarc, tls, err = ParseReportMessage(tlsMessage(t), received)
	if err != nil || len(dmarc) != 0 || len(tls) != 1 {
		t.Fatalf("the TLS report reads %+v %+v, %v", dmarc, tls, err)
	}
	r := tls[0]
	if r.Domain != "example.com" || r.Org != "Google Inc." || r.PolicyType != "sts" || r.Successful != 40 || r.Failed != 2 ||
		len(r.Failures) != 1 || r.Failures[0].ResultType != "certificate-expired" || r.ID == "" {
		t.Errorf("the TLS report: %+v", r)
	}
	// A report sent twice is the same report.
	again, _, _ := ParseReportMessage(dmarcMessage(t), received.Add(time.Hour))
	if again[0].ID != d.ID {
		t.Error("a report sent twice has two IDs")
	}
	for name, msg := range map[string]string{
		"plain mail":   "From: a@example.org\r\nSubject: hi\r\n\r\nhello\r\n",
		"broken zip":   "Content-Type: application/zip\r\nContent-Transfer-Encoding: base64\r\n\r\nUEsDBAoAAAAAA\r\n",
		"no report id": "Content-Type: text/xml\r\n\r\n<feedback><policy_published><domain>example.com</domain></policy_published></feedback>\r\n",
	} {
		if _, _, err := ParseReportMessage([]byte(msg), received); err == nil {
			t.Errorf("%s read as a report", name)
		}
	}
}

// The collection job reads what the mail service received, keeps the
// reports about the server's domains, and takes them off the server.
func TestCollectReports(t *testing.T) {
	e := newMailEnv(t)
	ctx := context.Background()
	files := e.Machine.Backend().Files
	now := time.Now()
	names := map[string][]byte{
		fmt.Sprintf("%d-%016x.eml", now.UnixNano(), 1):   dmarcMessage(t),
		fmt.Sprintf("%d-%016x.eml", now.UnixNano()+1, 2): tlsMessage(t),
		fmt.Sprintf("%d-%016x.eml", now.UnixNano()+2, 3): []byte("From: a@example.org\r\nSubject: hi\r\n\r\nnot a report\r\n"),
		fmt.Sprintf("%d-%016x.eml", now.UnixNano()+3, 4): dmarcMessageFor(t, "elsewhere.example"),
	}
	for name, data := range names {
		if err := files.WriteFile(ctx, mailauth.ReportsDir+"/"+name, data, fs.FileMode(0o640), system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	job, err := e.Queue.Enqueue(ctx, JobCollect, struct{}{}, jobs.Options{Title: "Collect", Actor: auth.System("mail")})
	if err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if done, err := e.Queue.Wait(wctx, job.ID); err != nil || done.State != jobs.StateSucceeded {
		t.Fatalf("the collection ended %+v, %v", done, err)
	}
	dmarc, err := e.mod.reportStore().DMARC(ctx, ReportFilter{Domains: []string{"example.com"}})
	if err != nil || len(dmarc) != 1 || dmarc[0].Failed != 3 {
		t.Errorf("DMARC reports kept: %+v, %v", dmarc, err)
	}
	tls, err := e.mod.reportStore().TLS(ctx, ReportFilter{Domains: []string{"example.com"}})
	if err != nil || len(tls) != 1 || tls[0].Failed != 2 {
		t.Errorf("TLS reports kept: %+v, %v", tls, err)
	}
	if other, _ := e.mod.reportStore().DMARC(ctx, ReportFilter{Domains: []string{"elsewhere.example"}}); len(other) != 0 {
		t.Errorf("a report about a domain elsewhere was kept: %+v", other)
	}
	left, err := files.ReadDir(ctx, mailauth.ReportsDir)
	if err != nil || len(left) != 0 {
		t.Errorf("the mail service still holds %+v, %v", left, err)
	}
}
