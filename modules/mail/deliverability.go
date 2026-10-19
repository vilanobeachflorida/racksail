package mail

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The deliverability checklist: what decides whether a domain's mail
// lands in inboxes, checked against the world when someone looks, each
// with what to do about it and, when the panel can do it, a fix that is
// one change.

// Check states.
const (
	statePass    = "pass"
	stateWarn    = "warn"
	stateFail    = "fail"
	stateUnknown = "unknown"
)

// Fixes the checklist offers.
const (
	FixPublishRecords = "publish_records"
	FixDKIM           = "dkim_on"
	FixDMARC          = "dmarc_quarantine"
	FixMTASTS         = "mta_sts_testing"
	FixTLSReports     = "tls_reports_on"
)

// Fixes lists every fix, for the API's enum.
var Fixes = []string{FixPublishRecords, FixDKIM, FixDMARC, FixMTASTS, FixTLSReports}

// ErrNoFix says a fix doesn't apply to the domain as it is.
var ErrNoFix = i18n.Define("mail.no_fix", http.StatusConflict, "There is nothing for {fix} to fix on {domain}.")

// DeliverabilityCheck is one thing that decides whether mail arrives.
type DeliverabilityCheck struct {
	ID      string        `json:"id" enum:"records,dkim,spf,dmarc,alignment,mta_sts,tls_reports,hostname,reverse_dns,port25,blocklists,certificate" doc:"What is checked"`
	Title   string        `json:"title" doc:"What is checked, in a few words"`
	State   string        `json:"state" enum:"pass,warn,fail,unknown" doc:"pass, warn when it could be better, fail when mail suffers, or unknown when it couldn't be checked"`
	Detail  string        `json:"detail" doc:"What was found, and what to do about it"`
	Fix     string        `json:"fix,omitempty" enum:"publish_records,dkim_on,dmarc_quarantine,mta_sts_testing,tls_reports_on" doc:"The change that fixes it, when the panel can make it"`
	Records []RecordCheck `json:"records,omitempty" doc:"For the records check, each record and what the world answers"`
}

// RecordCheck is a record a domain needs and what the world answers.
type RecordCheck struct {
	ExpectedRecord
	Found   bool     `json:"found" doc:"Whether the domain's name servers answer with it"`
	Answers []string `json:"answers,omitempty" doc:"What they answer with for the name and type"`
	Error   string   `json:"error,omitempty" doc:"Why the name couldn't be checked"`
}

// Deliverability is a domain's checklist.
type Deliverability struct {
	Domain    string                `json:"domain" doc:"The domain"`
	Address   string                `json:"address,omitempty" doc:"The address its mail leaves from"`
	Score     int                   `json:"score" doc:"The share of checks that pass, from 0 to 100"`
	Checks    []DeliverabilityCheck `json:"checks" doc:"The checks, the most important first"`
	CheckedAt time.Time             `json:"checkedAt" doc:"When the checks ran"`
}

// blocklists are the DNS blocklists most receivers consult.
var blocklists = []string{"zen.spamhaus.org", "bl.spamcop.net", "b.barracudacentral.org"}

// probeHost is a mail server that always answers on port 25.
const probeHost = "gmail-smtp-in.l.google.com"

// reverseName is the name of an address's PTR record, or of its entry
// in a blocklist zone.
func reverseName(ip netip.Addr, zone string) string {
	if ip.Is4() {
		b := ip.As4()
		return fmt.Sprintf("%d.%d.%d.%d.%s", b[3], b[2], b[1], b[0], zone)
	}
	b := ip.As16()
	var parts []string
	for i := len(b) - 1; i >= 0; i-- {
		parts = append(parts, fmt.Sprintf("%x", b[i]&0xf), fmt.Sprintf("%x", b[i]>>4))
	}
	return strings.Join(parts, ".") + "." + zone
}

// outboundAddress is the address a domain's mail leaves from, as the world
// sees it: its own or the server's for outgoing mail, or else the shared
// address the default route has.
func (m *Module) outboundAddress(ctx context.Context, rd store.Reader, d *store.Object[DomainSpec, DomainStatus]) netip.Addr {
	if a, ok := outboundOf(m.mailAddresses(ctx, rd), d.Spec, d.Scope); ok {
		return a.Reached()
	}
	if ip, err := netip.ParseAddr(d.Spec.OutboundAddress); err == nil {
		return ip
	}
	svc := m.services()
	if svc == nil {
		return netip.Addr{}
	}
	addrs, err := capabilities.Addresses.Get(svc.Capabilities)
	if err != nil {
		return netip.Addr{}
	}
	list, err := addrs.Addresses(ctx, rd, capabilities.AddressFilter{Role: capabilities.AddressShared, Family: 4})
	if err == nil && len(list) > 0 {
		return list[0].Reached()
	}
	return netip.Addr{}
}

// deliverability runs a domain's checklist.
func (m *Module) deliverability(ctx context.Context, rd store.Reader, d *store.Object[DomainSpec, DomainStatus]) Deliverability {
	svc := m.services()
	out := Deliverability{Domain: d.Spec.Name, CheckedAt: time.Now().UTC()}
	hostname := m.hostname(ctx, rd)
	expected := d.Status.Records
	if len(expected) == 0 {
		if info, err := m.domainDNS(ctx, rd, nil, d); err == nil {
			expected = m.expectedRecords(ctx, rd, d, info.dns)
		}
	}
	var dns capabilities.DNSRecords
	if svc != nil {
		dns, _ = capabilities.DNS.Get(svc.Capabilities)
	}
	ask := func(records []capabilities.DNSRecord) []capabilities.DNSRecordCheck {
		if dns == nil || len(records) == 0 {
			return nil
		}
		res, err := dns.Check(ctx, records)
		if err != nil {
			return nil
		}
		return res
	}

	// The records the domain needs.
	answers := ask(recordsToCheck(expected))
	found := map[string]bool{}
	rc := DeliverabilityCheck{ID: "records", Title: "DNS records"}
	missing, missingHere, conflicts := 0, 0, 0
	for i, r := range expected {
		c := RecordCheck{ExpectedRecord: r}
		if i < len(answers) {
			c.Found, c.Answers, c.Error = answers[i].Found, answers[i].Answers, answers[i].Error
		}
		found[r.Purpose] = found[r.Purpose] || c.Found
		if !c.Found {
			missing++
			if r.Managed {
				missingHere++
			}
			if r.Conflict != "" {
				conflicts++
			}
		}
		rc.Records = append(rc.Records, c)
	}
	switch {
	case answers == nil:
		rc.State, rc.Detail = stateUnknown, "The records couldn't be checked: this server's DNS isn't on, or the world's name servers didn't answer."
	case missing == 0:
		rc.State, rc.Detail = statePass, "The world sees every record the domain's mail needs."
	case conflicts > 0:
		rc.State = stateFail
		rc.Detail = fmt.Sprintf("%d of the records clash with records already in the zone, which stay as they are. Remove or change those, as listed, and publish the records again.", conflicts)
		rc.Fix = FixPublishRecords
	case missingHere > 0 || d.Spec.DNS == "manual":
		rc.State, rc.Fix = stateFail, FixPublishRecords
		rc.Detail = fmt.Sprintf("%d of the records aren't there yet. This server's DNS can keep them; records it just made take a few minutes to show.", missing)
	default:
		rc.State = stateFail
		rc.Detail = fmt.Sprintf("%d of the records aren't there yet. Make them where the domain's DNS is hosted, as listed.", missing)
	}
	known := answers != nil
	checkRecord := func(purpose string) string {
		switch {
		case !known:
			return stateUnknown
		case found[purpose]:
			return statePass
		}
		return stateFail
	}

	dkim := DeliverabilityCheck{ID: "dkim", Title: "DKIM signing"}
	if d.Spec.DKIM.Mode == "off" {
		dkim.State, dkim.Fix = stateFail, FixDKIM
		dkim.Detail = "The domain's mail isn't signed, so receivers can't tell it from forgeries. Turn signing on."
	} else {
		dkim.State = checkRecord("dkim")
		dkim.Detail = map[string]string{
			statePass: "Mail is signed, and receivers find the key.", stateFail: "Mail is signed, but receivers don't find the key yet: publish the DKIM record.",
			stateUnknown: "Mail is signed; whether receivers find the key couldn't be checked.",
		}[dkim.State]
	}

	spf := DeliverabilityCheck{ID: "spf", Title: "SPF", State: checkRecord("spf")}
	spf.Detail = map[string]string{
		statePass: "Receivers know which servers send the domain's mail.", stateFail: "Receivers don't find the domain's SPF record: publish it.",
		stateUnknown: "The SPF record couldn't be checked.",
	}[spf.State]
	if spf.State == statePass && d.Spec.SPF.Policy == "neutral" {
		spf.State, spf.Detail = stateWarn, "The SPF record says nothing about other servers (?all), so forgeries pass it. Use softfail or fail."
	}

	dmarc := DeliverabilityCheck{ID: "dmarc", Title: "DMARC", State: checkRecord("dmarc")}
	switch {
	case dmarc.State == stateFail:
		dmarc.Detail = "Receivers don't find the domain's DMARC record: publish it."
	case dmarc.State == stateUnknown:
		dmarc.Detail = "The DMARC record couldn't be checked."
	case orDefault(d.Spec.DMARC.Policy, "none") == "none":
		dmarc.State, dmarc.Fix = stateWarn, FixDMARC
		dmarc.Detail = "The policy only asks for reports, so receivers deliver forgeries. Once the reports show only your servers, quarantine what fails."
	default:
		dmarc.Detail = "Receivers know what to do with mail that isn't the domain's."
	}

	sts := DeliverabilityCheck{ID: "mta_sts", Title: "MTA-STS"}
	switch d.Spec.MTASTS.Mode {
	case "off":
		sts.State, sts.Fix, sts.Detail = stateWarn, FixMTASTS, "Other servers may send here without TLS when someone in between strips it. Publish a policy in testing mode first."
	case "enforce":
		sts.State, sts.Detail = statePass, "Other servers must use TLS to send here."
	default:
		sts.State, sts.Detail = statePass, "The policy is in testing mode: servers report TLS problems but still send. Enforce it once the TLS reports are clean."
	}

	tlsrpt := DeliverabilityCheck{ID: "tls_reports", Title: "TLS reports"}
	if d.Spec.TLSReports == "off" {
		tlsrpt.State, tlsrpt.Fix, tlsrpt.Detail = stateWarn, FixTLSReports, "Nobody tells you when servers fail to reach this one over TLS. Ask for reports."
	} else {
		tlsrpt.State, tlsrpt.Detail = statePass, "Servers report the TLS problems they have sending here, which the reports page shows."
	}

	host := DeliverabilityCheck{ID: "hostname", Title: "Mail hostname"}
	if !strings.Contains(hostname, ".") || strings.HasSuffix(hostname, ".local") || strings.HasSuffix(hostname, ".localhost") || strings.HasSuffix(hostname, ".internal") {
		host.State = stateFail
		host.Detail = fmt.Sprintf("The server greets others as %s, which isn't a name on the internet. Set the mail hostname in the mail server's settings.", hostname)
	} else {
		host.State, host.Detail = m.hostnameCheck(ctx, rd, hostname, ask)
	}

	ip := m.outboundAddress(ctx, rd, d)
	if ip.IsValid() {
		out.Address = ip.String()
	}
	ptr := DeliverabilityCheck{ID: "reverse_dns", Title: "Reverse DNS", State: stateUnknown, Detail: "The address mail leaves from isn't known."}
	lists := DeliverabilityCheck{ID: "blocklists", Title: "Blocklists", State: stateUnknown, Detail: "The address mail leaves from isn't known."}
	if ip.IsValid() {
		res := ask([]capabilities.DNSRecord{{Name: reverseName(ip, "in-addr.arpa"), Type: capabilities.DNSPTR, Value: hostname + "."}})
		if ip.Is6() {
			res = ask([]capabilities.DNSRecord{{Name: reverseName(ip, "ip6.arpa"), Type: capabilities.DNSPTR, Value: hostname + "."}})
		}
		switch {
		case len(res) == 0:
			ptr.Detail = "The reverse DNS of " + ip.String() + " couldn't be checked."
		case res[0].Found:
			ptr.State, ptr.Detail = statePass, ip.String()+" is "+hostname+" both ways."
		case len(res[0].Answers) > 0:
			ptr.State = stateFail
			ptr.Detail = fmt.Sprintf("%s's reverse DNS says %s, not %s. Ask whoever gave you the address to set it to %s.", ip, strings.Join(res[0].Answers, ", "), hostname, hostname)
		default:
			ptr.State = stateFail
			ptr.Detail = fmt.Sprintf("%s has no reverse DNS, and many receivers refuse mail from such addresses. Ask whoever gave you the address to set it to %s.", ip, hostname)
		}
		if ip.Is4() {
			var queries []capabilities.DNSRecord
			for _, zone := range blocklists {
				queries = append(queries, capabilities.DNSRecord{Name: reverseName(ip, zone), Type: capabilities.DNSA, Value: "127.0.0.2"})
			}
			res := ask(queries)
			var listed []string
			for i, r := range res {
				if len(r.Answers) > 0 && i < len(blocklists) {
					listed = append(listed, blocklists[i])
				}
			}
			switch {
			case len(res) == 0:
				lists.Detail = "The blocklists couldn't be asked."
			case len(listed) > 0:
				lists.State = stateFail
				lists.Detail = fmt.Sprintf("%s is listed by %s. Find out why from each list's site, fix it, and ask to be removed.", ip, strings.Join(listed, ", "))
			default:
				lists.State, lists.Detail = statePass, ip.String()+" isn't on the blocklists most receivers consult."
			}
		} else {
			lists.Detail = "Blocklists are checked for IPv4 addresses."
		}
	}

	port := DeliverabilityCheck{ID: "port25", Title: "Outgoing port 25", State: stateUnknown, Detail: "Port 25 couldn't be checked."}
	srv, _ := serverOf(ctx, rd)
	relayed := d.Spec.Relay.Host != "" || srv != nil && srv.Spec.Relay.Host != ""
	if relayed {
		port.State, port.Detail = statePass, "Mail goes out through a relay, so port 25 doesn't matter."
	} else if svc != nil && svc.Agent != nil {
		if p, err := ProbeSMTP.Call(ctx, svc.Agent, ProbeInput{Host: probeHost}, agent.CallOptions{}); err == nil {
			if p.Reachable {
				port.State, port.Detail = statePass, "The server reaches other mail servers on port 25."
			} else {
				port.State = stateFail
				port.Detail = "The server can't reach other mail servers on port 25, which many providers block. Ask yours to open it, or send through a relay."
			}
		}
	}

	cert := DeliverabilityCheck{ID: "certificate", Title: "Certificate"}
	switch {
	case srv != nil && srv.Status.Certificate.Trusted:
		cert.State, cert.Detail = statePass, "Mail clients and servers see a trusted certificate for "+hostname+"."
	case srv != nil && srv.Status.Certificate.Error != "":
		cert.State, cert.Detail = stateWarn, "The server uses its own certificate, since a trusted one couldn't be had: "+srv.Status.Certificate.Error
	default:
		cert.State, cert.Detail = stateWarn, "The server uses its own certificate until a trusted one for "+hostname+" comes; mail clients warn about it."
	}

	align := m.alignmentCheck(ctx, d.Spec.Name)

	out.Checks = []DeliverabilityCheck{rc, ptr, host, port, lists, dkim, spf, dmarc, align, cert, sts, tlsrpt}
	pass, total := 0, 0
	for _, c := range out.Checks {
		if c.State == stateUnknown {
			continue
		}
		total++
		if c.State == statePass {
			pass++
		}
	}
	if total > 0 {
		out.Score = pass * 100 / total
	}
	return out
}

// hostnameCheck says whether the mail hostname, which the domains' MX
// records name, leads to this server.
func (m *Module) hostnameCheck(ctx context.Context, rd store.Reader, hostname string, ask func([]capabilities.DNSRecord) []capabilities.DNSRecordCheck) (string, string) {
	ours := m.serverAddresses(ctx, rd)
	if len(ours) == 0 {
		return stateUnknown, "The server greets others as " + hostname + "; whether the name leads here couldn't be checked without the server's addresses."
	}
	var want netip.Addr
	for _, a := range ours {
		if a.Is4() {
			want = a
			break
		}
	}
	if !want.IsValid() {
		want = ours[0]
	}
	typ := capabilities.DNSA
	if want.Is6() {
		typ = capabilities.DNSAAAA
	}
	res := ask([]capabilities.DNSRecord{{Name: hostname, Type: typ, Value: want.String()}})
	switch {
	case len(res) == 0:
		return stateUnknown, "The server greets others as " + hostname + "; whether the name leads here couldn't be checked."
	case len(res[0].Answers) == 0:
		return stateFail, fmt.Sprintf("%s has no address, so mail sent to the domains' MX can't arrive. Give it the server's address, %s.", hostname, want)
	}
	for _, answer := range res[0].Answers {
		if a, err := netip.ParseAddr(answer); err == nil && slices.Contains(ours, a) {
			return statePass, fmt.Sprintf("The server greets others as %s, which leads to %s.", hostname, a)
		}
	}
	return stateFail, fmt.Sprintf("%s leads to %s, not to this server. Point it at %s.", hostname, strings.Join(res[0].Answers, ", "), want)
}

// serverAddresses are every address of the server's, as the world
// reaches them.
func (m *Module) serverAddresses(ctx context.Context, rd store.Reader) []netip.Addr {
	svc := m.services()
	if svc == nil {
		return nil
	}
	addrs, err := capabilities.Addresses.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	list, err := addrs.Addresses(ctx, rd, capabilities.AddressFilter{})
	if err != nil {
		return nil
	}
	var out []netip.Addr
	for _, a := range list {
		if r := a.Reached(); r.IsValid() && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out
}

// alignmentWindow is how far back the alignment check reads DMARC reports.
const alignmentWindow = 30 * 24 * time.Hour

// alignmentCheck reads what receivers reported in DMARC reports: how much
// of the mail bearing the domain passed neither DKIM nor SPF aligned with
// it, and where that mail came from.
func (m *Module) alignmentCheck(ctx context.Context, domain string) DeliverabilityCheck {
	c := DeliverabilityCheck{ID: "alignment", Title: "DMARC alignment", State: stateUnknown,
		Detail: "No DMARC reports came in the last 30 days. Receivers send them daily once the domain's DMARC record asks for them."}
	kept := m.reportStore()
	if kept == nil {
		return c
	}
	reports, err := kept.DMARC(ctx, ReportFilter{Domains: []string{domain}, Since: time.Now().Add(-alignmentWindow), Limit: 500})
	if err != nil || len(reports) == 0 {
		return c
	}
	var total, failed int64
	bySource := map[string]int64{}
	for _, r := range reports {
		total += r.Messages
		failed += r.Failed
		for _, row := range r.Rows {
			if row.DKIM != "pass" && row.SPF != "pass" {
				bySource[row.SourceIP] += row.Count
			}
		}
	}
	if total == 0 {
		return c
	}
	if failed == 0 {
		c.State = statePass
		c.Detail = fmt.Sprintf("Receivers reported %d messages in the last 30 days, and every one passed DKIM or SPF aligned with %s.", total, domain)
		return c
	}
	sources := sortedNames(bySource)
	slices.SortStableFunc(sources, func(a, b string) int { return int(bySource[b] - bySource[a]) })
	if len(sources) > 3 {
		sources = sources[:3]
	}
	c.State = stateWarn
	if failed*10 >= total {
		c.State = stateFail
	}
	c.Detail = fmt.Sprintf("%d of the %d messages receivers reported in the last 30 days passed neither DKIM nor SPF aligned with %s", failed, total, domain)
	if len(sources) > 0 {
		c.Detail += ", most of them from " + strings.Join(sources, ", ")
	}
	c.Detail += ". If those are services that send for you, add them to the SPF record or have them sign with DKIM; otherwise someone is sending as you, which a stricter DMARC policy stops."
	return c
}

// fixChange is the change that makes a fix.
func fixChange(d *store.Object[DomainSpec, DomainStatus], fix string) (changeset.Change, error) {
	spec := d.Spec
	none := ErrNoFix.New("fix", fix, "domain", d.Spec.Name)
	switch fix {
	case FixPublishRecords:
		// Planning the domain again has the DNS keep its records.
		spec.DNS = ""
	case FixDKIM:
		if spec.DKIM.Mode != "off" {
			return changeset.Change{}, none
		}
		spec.DKIM.Mode = ""
	case FixDMARC:
		if orDefault(spec.DMARC.Policy, "none") != "none" {
			return changeset.Change{}, none
		}
		spec.DMARC.Policy = "quarantine"
	case FixMTASTS:
		if spec.MTASTS.Mode != "off" {
			return changeset.Change{}, none
		}
		spec.MTASTS.Mode = "testing"
	case FixTLSReports:
		if spec.TLSReports != "off" {
			return changeset.Change{}, none
		}
		spec.TLSReports = ""
	default:
		return changeset.Change{}, none
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return changeset.Change{}, err
	}
	return changeset.Change{Op: changeset.OpUpdate, Kind: kindDomain, ID: d.ID, Revision: d.Revision, Spec: raw}, nil
}

// fixTitle says what a fix does, as its change set's title.
func fixTitle(fix, domain string) string {
	return map[string]string{
		FixPublishRecords: "Publish " + domain + "'s mail records",
		FixDKIM:           "Sign " + domain + "'s mail with DKIM",
		FixDMARC:          "Quarantine mail that fails " + domain + "'s DMARC",
		FixMTASTS:         "Publish an MTA-STS policy for " + domain,
		FixTLSReports:     "Ask for TLS reports about " + domain,
	}[fix]
}

// fixable reports whether a fix is one the API takes.
func fixable(fix string) bool { return slices.Contains(Fixes, fix) }
