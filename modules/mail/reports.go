package mail

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// DMARC aggregate reports (RFC 7489) and SMTP TLS reports (RFC 8460)
// arrive by mail at the reports address, usually as a zip or gzip
// attachment. The panel collects them from the mail service, keeps what
// they say about each domain and shows it.

// DMARCReport is one aggregate report about one domain.
type DMARCReport struct {
	ID       string     `json:"id" doc:"The report's ID here"`
	Domain   string     `json:"domain" doc:"The domain it is about"`
	Org      string     `json:"org" doc:"Who sent it, such as google.com"`
	Email    string     `json:"email,omitempty" doc:"Where its sender takes questions"`
	ReportID string     `json:"reportId" doc:"The sender's ID of the report"`
	Begin    time.Time  `json:"begin" doc:"The start of the time it covers"`
	End      time.Time  `json:"end" doc:"The end of the time it covers"`
	Received time.Time  `json:"received" doc:"When it arrived"`
	Policy   string     `json:"policy,omitempty" doc:"The domain's DMARC policy as the sender found it"`
	Messages int64      `json:"messages" doc:"Messages the report counts"`
	Failed   int64      `json:"failed" doc:"Messages that passed neither DKIM nor SPF aligned with the domain"`
	Rows     []DMARCRow `json:"rows,omitempty" doc:"What the sender saw, by sending address"`
}

// DMARCRow is what a report says of mail from one address.
type DMARCRow struct {
	SourceIP    string `json:"sourceIp" doc:"The address the mail came from"`
	Count       int64  `json:"count" doc:"How many messages"`
	Disposition string `json:"disposition,omitempty" doc:"What the receiver did with them: none, quarantine or reject"`
	DKIM        string `json:"dkim,omitempty" doc:"Whether DKIM passed aligned with the domain"`
	SPF         string `json:"spf,omitempty" doc:"Whether SPF passed aligned with the domain"`
	HeaderFrom  string `json:"headerFrom,omitempty" doc:"The domain of the From header"`
	DKIMDomain  string `json:"dkimDomain,omitempty" doc:"The domain of the DKIM signature"`
	DKIMResult  string `json:"dkimResult,omitempty" doc:"The DKIM check's own result"`
	SPFDomain   string `json:"spfDomain,omitempty" doc:"The domain SPF was checked for"`
	SPFResult   string `json:"spfResult,omitempty" doc:"The SPF check's own result"`
}

// TLSReport is one SMTP TLS report about one domain.
type TLSReport struct {
	ID         string       `json:"id" doc:"The report's ID here"`
	Domain     string       `json:"domain" doc:"The domain it is about"`
	Org        string       `json:"org" doc:"Who sent it"`
	ReportID   string       `json:"reportId" doc:"The sender's ID of the report"`
	Begin      time.Time    `json:"begin" doc:"The start of the time it covers"`
	End        time.Time    `json:"end" doc:"The end of the time it covers"`
	Received   time.Time    `json:"received" doc:"When it arrived"`
	PolicyType string       `json:"policyType,omitempty" doc:"The policy the sender applied: sts, tlsa or no-policy-found"`
	Successful int64        `json:"successful" doc:"Connections that used TLS as the policy asks"`
	Failed     int64        `json:"failed" doc:"Connections that couldn't"`
	Failures   []TLSFailure `json:"failures,omitempty" doc:"Why they couldn't"`
}

// TLSFailure is a kind of failure a TLS report counts.
type TLSFailure struct {
	ResultType  string `json:"resultType" doc:"What went wrong, such as certificate-expired"`
	SendingIP   string `json:"sendingIp,omitempty" doc:"The sending server's address"`
	ReceivingMX string `json:"receivingMx,omitempty" doc:"The MX it tried"`
	Count       int64  `json:"count" doc:"How many connections"`
}

// maxExpanded bounds what a report's attachment may expand to, so a small
// archive can't fill the panel's memory.
const maxExpanded = 32 << 20

// ErrNotReport says a message holds no report the panel reads.
var ErrNotReport = errors.New("the message holds no DMARC or TLS report")

// ParseReportMessage reads the DMARC and TLS reports a message carries.
func ParseReportMessage(data []byte, received time.Time) ([]DMARCReport, []TLSReport, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		return nil, nil, err
	}
	var parts []attachment
	if err := collectParts(msg.Header.Get("Content-Type"), msg.Header.Get("Content-Transfer-Encoding"), msg.Body, &parts, 0); err != nil {
		return nil, nil, err
	}
	var dmarc []DMARCReport
	var tls []TLSReport
	for _, p := range parts {
		for _, doc := range expand(p) {
			trimmed := bytes.TrimSpace(doc)
			switch {
			case bytes.HasPrefix(trimmed, []byte("{")):
				if r, err := ParseTLSReport(trimmed, received); err == nil {
					tls = append(tls, r...)
				}
			case bytes.HasPrefix(trimmed, []byte("<")):
				if r, err := ParseDMARCReport(trimmed, received); err == nil {
					dmarc = append(dmarc, r)
				}
			}
		}
	}
	if len(dmarc) == 0 && len(tls) == 0 {
		return nil, nil, ErrNotReport
	}
	return dmarc, tls, nil
}

type attachment struct {
	contentType string
	name        string
	data        []byte
}

// collectParts walks a MIME tree, decoding each leaf.
func collectParts(contentType, encoding string, body io.Reader, out *[]attachment, depth int) error {
	if depth > 5 || len(*out) > 20 {
		return nil
	}
	media, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		media = "text/plain"
	}
	if strings.HasPrefix(media, "multipart/") {
		mr := multipart.NewReader(body, params["boundary"])
		for {
			part, err := mr.NextRawPart()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			if err := collectParts(part.Header.Get("Content-Type"), part.Header.Get("Content-Transfer-Encoding"), part, out, depth+1); err != nil {
				return err
			}
		}
	}
	raw, err := io.ReadAll(io.LimitReader(body, maxExpanded))
	if err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		clean := bytes.Map(func(r rune) rune {
			if r == '\r' || r == '\n' || r == ' ' || r == '\t' {
				return -1
			}
			return r
		}, raw)
		dec := make([]byte, base64.StdEncoding.DecodedLen(len(clean)))
		n, err := base64.StdEncoding.Decode(dec, clean)
		if err != nil {
			return nil
		}
		raw = dec[:n]
	case "quoted-printable":
		if dec, err := io.ReadAll(io.LimitReader(quotedprintable.NewReader(bytes.NewReader(raw)), maxExpanded)); err == nil {
			raw = dec
		}
	}
	*out = append(*out, attachment{contentType: media, name: params["name"], data: raw})
	return nil
}

// expand unpacks an attachment that is a zip or a gzip, as reports
// usually are.
func expand(a attachment) [][]byte {
	data := a.data
	switch {
	case len(data) > 4 && bytes.Equal(data[:4], []byte("PK\x03\x04")):
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return nil
		}
		var out [][]byte
		total := 0
		for _, f := range zr.File {
			if len(out) >= 5 || f.UncompressedSize64 > maxExpanded {
				break
			}
			rc, err := f.Open()
			if err != nil {
				continue
			}
			b, err := io.ReadAll(io.LimitReader(rc, int64(maxExpanded-total)))
			rc.Close()
			if err != nil {
				continue
			}
			total += len(b)
			out = append(out, b)
		}
		return out
	case len(data) > 2 && data[0] == 0x1f && data[1] == 0x8b:
		gr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil
		}
		b, err := io.ReadAll(io.LimitReader(gr, maxExpanded))
		if err != nil {
			return nil
		}
		return [][]byte{b}
	}
	if strings.Contains(a.contentType, "xml") || strings.Contains(a.contentType, "json") || strings.Contains(a.contentType, "tlsrpt") {
		return [][]byte{data}
	}
	return nil
}

// ParseDMARCReport reads an aggregate report's XML.
func ParseDMARCReport(data []byte, received time.Time) (DMARCReport, error) {
	var x struct {
		Metadata struct {
			Org       string `xml:"org_name"`
			Email     string `xml:"email"`
			ReportID  string `xml:"report_id"`
			DateRange struct {
				Begin int64 `xml:"begin"`
				End   int64 `xml:"end"`
			} `xml:"date_range"`
		} `xml:"report_metadata"`
		Policy struct {
			Domain string `xml:"domain"`
			P      string `xml:"p"`
		} `xml:"policy_published"`
		Records []struct {
			Row struct {
				SourceIP string `xml:"source_ip"`
				Count    int64  `xml:"count"`
				Eval     struct {
					Disposition string `xml:"disposition"`
					DKIM        string `xml:"dkim"`
					SPF         string `xml:"spf"`
				} `xml:"policy_evaluated"`
			} `xml:"row"`
			Identifiers struct {
				HeaderFrom string `xml:"header_from"`
			} `xml:"identifiers"`
			Auth struct {
				DKIM []struct {
					Domain string `xml:"domain"`
					Result string `xml:"result"`
				} `xml:"dkim"`
				SPF []struct {
					Domain string `xml:"domain"`
					Result string `xml:"result"`
				} `xml:"spf"`
			} `xml:"auth_results"`
		} `xml:"record"`
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = false
	if err := dec.Decode(&x); err != nil {
		return DMARCReport{}, err
	}
	domain := strings.ToLower(strings.TrimSpace(x.Policy.Domain))
	if domain == "" || x.Metadata.ReportID == "" {
		return DMARCReport{}, ErrNotReport
	}
	r := DMARCReport{
		Domain: domain, Org: strings.TrimSpace(x.Metadata.Org), Email: strings.TrimSpace(x.Metadata.Email),
		ReportID: strings.TrimSpace(x.Metadata.ReportID), Policy: x.Policy.P, Received: received.UTC(),
		Begin: time.Unix(x.Metadata.DateRange.Begin, 0).UTC(), End: time.Unix(x.Metadata.DateRange.End, 0).UTC(),
	}
	for _, rec := range x.Records {
		row := DMARCRow{
			SourceIP: rec.Row.SourceIP, Count: rec.Row.Count, Disposition: rec.Row.Eval.Disposition,
			DKIM: rec.Row.Eval.DKIM, SPF: rec.Row.Eval.SPF, HeaderFrom: strings.ToLower(rec.Identifiers.HeaderFrom),
		}
		if len(rec.Auth.DKIM) > 0 {
			row.DKIMDomain, row.DKIMResult = rec.Auth.DKIM[0].Domain, rec.Auth.DKIM[0].Result
		}
		if len(rec.Auth.SPF) > 0 {
			row.SPFDomain, row.SPFResult = rec.Auth.SPF[0].Domain, rec.Auth.SPF[0].Result
		}
		r.Messages += row.Count
		if row.DKIM != "pass" && row.SPF != "pass" {
			r.Failed += row.Count
		}
		r.Rows = append(r.Rows, row)
	}
	r.ID = reportKey("dmarc", r.Domain, r.Org, r.ReportID)
	return r, nil
}

// ParseTLSReport reads an SMTP TLS report's JSON, one report per policy
// domain it covers.
func ParseTLSReport(data []byte, received time.Time) ([]TLSReport, error) {
	var x struct {
		Org       string `json:"organization-name"`
		ReportID  string `json:"report-id"`
		DateRange struct {
			Start time.Time `json:"start-datetime"`
			End   time.Time `json:"end-datetime"`
		} `json:"date-range"`
		Policies []struct {
			Policy struct {
				Type   string `json:"policy-type"`
				Domain string `json:"policy-domain"`
			} `json:"policy"`
			Summary struct {
				Successful int64 `json:"total-successful-session-count"`
				Failed     int64 `json:"total-failure-session-count"`
			} `json:"summary"`
			Failures []struct {
				ResultType  string `json:"result-type"`
				SendingIP   string `json:"sending-mta-ip"`
				ReceivingMX string `json:"receiving-mx-hostname"`
				Count       int64  `json:"failed-session-count"`
			} `json:"failure-details"`
		} `json:"policies"`
	}
	if err := json.Unmarshal(data, &x); err != nil {
		return nil, err
	}
	if x.ReportID == "" || len(x.Policies) == 0 {
		return nil, ErrNotReport
	}
	var out []TLSReport
	for _, p := range x.Policies {
		domain := strings.ToLower(strings.TrimSpace(p.Policy.Domain))
		if domain == "" {
			continue
		}
		r := TLSReport{
			Domain: domain, Org: strings.TrimSpace(x.Org), ReportID: x.ReportID, Begin: x.DateRange.Start.UTC(), End: x.DateRange.End.UTC(),
			Received: received.UTC(), PolicyType: p.Policy.Type, Successful: p.Summary.Successful, Failed: p.Summary.Failed,
		}
		for _, f := range p.Failures {
			r.Failures = append(r.Failures, TLSFailure{ResultType: f.ResultType, SendingIP: f.SendingIP, ReceivingMX: f.ReceivingMX, Count: f.Count})
		}
		r.ID = reportKey("tls", r.Domain, r.Org, r.ReportID)
		out = append(out, r)
	}
	return out, nil
}

// reportKey identifies a report, so the same report sent twice is kept
// once.
func reportKey(kind, domain, org, id string) string {
	sum := strings.NewReplacer(" ", "", "/", "", ":", "").Replace(kind + "-" + domain + "-" + org + "-" + id)
	if len(sum) > 200 {
		sum = sum[:200]
	}
	return sum
}

// ReportFilter narrows what reports are read.
type ReportFilter struct {
	// Domains keeps reports about these domains; all of them when nil.
	Domains []string
	Since   time.Time
	Limit   int
}

// ReportStore keeps reports.
type ReportStore interface {
	AddDMARC(ctx context.Context, r DMARCReport) (bool, error)
	AddTLS(ctx context.Context, r TLSReport) (bool, error)
	DMARC(ctx context.Context, f ReportFilter) ([]DMARCReport, error)
	TLS(ctx context.Context, f ReportFilter) ([]TLSReport, error)
	// Prune forgets reports that ended before a time.
	Prune(ctx context.Context, before time.Time) error
}

// newReportStore keeps reports in the panel's database when the store has
// one, and in memory otherwise.
func newReportStore(st store.Store) ReportStore {
	if s, ok := st.(*store.SQLite); ok {
		return &sqlReports{db: s.DB()}
	}
	return &memoryReports{}
}

type sqlReports struct{ db *store.DB }

func (s *sqlReports) add(ctx context.Context, table, id, domain, org, reportID string, begin, end, received time.Time, a, b int64, data any) (bool, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return false, err
	}
	cols := "messages, failed"
	if table == "mail_tls_reports" {
		cols = "successful, failed"
	}
	added := false
	err = s.db.Write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO "+table+" (id, domain, org, report_id, begin_at, end_at, received_at, "+cols+", data) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			id, domain, org, reportID, begin.Unix(), end.Unix(), received.Unix(), a, b, string(raw))
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		added = n > 0
		return nil
	})
	return added, err
}

func (s *sqlReports) AddDMARC(ctx context.Context, r DMARCReport) (bool, error) {
	return s.add(ctx, "mail_dmarc_reports", r.ID, r.Domain, r.Org, r.ReportID, r.Begin, r.End, r.Received, r.Messages, r.Failed, r)
}

func (s *sqlReports) AddTLS(ctx context.Context, r TLSReport) (bool, error) {
	return s.add(ctx, "mail_tls_reports", r.ID, r.Domain, r.Org, r.ReportID, r.Begin, r.End, r.Received, r.Successful, r.Failed, r)
}

func (s *sqlReports) query(ctx context.Context, table string, f ReportFilter) (*sql.Rows, error) {
	q := "SELECT data FROM " + table + " WHERE end_at >= ?"
	args := []any{f.Since.Unix()}
	if f.Domains != nil {
		if len(f.Domains) == 0 {
			q += " AND 0"
		} else {
			q += " AND domain IN (" + strings.TrimSuffix(strings.Repeat("?, ", len(f.Domains)), ", ") + ")"
			for _, d := range f.Domains {
				args = append(args, d)
			}
		}
	}
	limit := f.Limit
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	q += " ORDER BY end_at DESC, id LIMIT " + strconv.Itoa(limit)
	return s.db.Reader().QueryContext(ctx, q, args...)
}

func scanReports[T any](rows *sql.Rows, err error) ([]T, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var r T
		if err := json.Unmarshal([]byte(data), &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *sqlReports) DMARC(ctx context.Context, f ReportFilter) ([]DMARCReport, error) {
	return scanReports[DMARCReport](s.query(ctx, "mail_dmarc_reports", f))
}

func (s *sqlReports) TLS(ctx context.Context, f ReportFilter) ([]TLSReport, error) {
	return scanReports[TLSReport](s.query(ctx, "mail_tls_reports", f))
}

func (s *sqlReports) Prune(ctx context.Context, before time.Time) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		for _, t := range []string{"mail_dmarc_reports", "mail_tls_reports"} {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+t+" WHERE end_at < ?", before.Unix()); err != nil {
				return err
			}
		}
		return nil
	})
}

// memoryReports keeps reports in memory, for tests and tools.
type memoryReports struct {
	mu    sync.Mutex
	dmarc map[string]DMARCReport
	tls   map[string]TLSReport
}

func (m *memoryReports) AddDMARC(_ context.Context, r DMARCReport) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dmarc == nil {
		m.dmarc = map[string]DMARCReport{}
	}
	if _, ok := m.dmarc[r.ID]; ok {
		return false, nil
	}
	m.dmarc[r.ID] = r
	return true, nil
}

func (m *memoryReports) AddTLS(_ context.Context, r TLSReport) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tls == nil {
		m.tls = map[string]TLSReport{}
	}
	if _, ok := m.tls[r.ID]; ok {
		return false, nil
	}
	m.tls[r.ID] = r
	return true, nil
}

func keep(f ReportFilter, domain string, end time.Time) bool {
	return !end.Before(f.Since) && (f.Domains == nil || slices.Contains(f.Domains, domain))
}

func (m *memoryReports) DMARC(_ context.Context, f ReportFilter) ([]DMARCReport, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []DMARCReport
	for _, r := range m.dmarc {
		if keep(f, r.Domain, r.End) {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].End.After(out[j].End) || out[i].End.Equal(out[j].End) && out[i].ID < out[j].ID
	})
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (m *memoryReports) TLS(_ context.Context, f ReportFilter) ([]TLSReport, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []TLSReport
	for _, r := range m.tls {
		if keep(f, r.Domain, r.End) {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].End.After(out[j].End) || out[i].End.Equal(out[j].End) && out[i].ID < out[j].ID
	})
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (m *memoryReports) Prune(_ context.Context, before time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, r := range m.dmarc {
		if r.End.Before(before) {
			delete(m.dmarc, k)
		}
	}
	for k, r := range m.tls {
		if r.End.Before(before) {
			delete(m.tls, k)
		}
	}
	return nil
}
