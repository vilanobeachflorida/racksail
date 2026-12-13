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
	ID     string `json:"id" enum:"records,dkim,spf,dmarc,alignment,mta_sts,tls_reports,hostname,reverse_dns,port25,blocklists,certificate" doc:"What is checked"`
	Title  string `json:"title" doc:"What is checked, in a few words"`
	State  string `json:"state" enum:"pass,warn,fail,unknown" doc:"pass, warn when it could be better, fail when mail suffers, or unknown when it couldn't be checked"`
	Detail string `json:"detail" doc:"What was found, and what to do about it, in English"`
	// Code and Params say what Detail says, for clients that word it in
	// their reader's language, as the panel's pages do.
	Code    string            `json:"code" doc:"What was found, as a code: the check's ID and the case, such as records.missing"`
	Params  map[string]string `json:"params,omitempty" doc:"The values the detail names, such as count, address or hostname"`
	Fix     string            `json:"fix,omitempty" enum:"publish_records,dkim_on,dmarc_quarantine,mta_sts_testing,tls_reports_on" doc:"The change that fixes it, when the panel can make it"`
	Records []RecordCheck     `json:"records,omitempty" doc:"For the records check, each record and what the world answers"`
}

// checkDetails is what the checks find, by code, in English with the
// placeholders of the UI's messages: the UI's catalog words each code as
// mail.check.detail.<code>.
var checkDetails = map[string]string{
	"records.unknown":      "The records couldn't be checked: this server's DNS isn't on, or the world's name servers didn't answer.",
	"records.pass":         "The world sees every record the domain's mail needs.",
	"records.conflicts":    "{count, plural, one {# of the records clashes} other {# of the records clash}} with records already in the zone, which stay as they are. Remove or change those, as listed, and publish the records again.",
	"records.missing_here": "{count, plural, one {# of the records isn't there yet} other {# of the records aren't there yet}}. This server's DNS can keep them; records it just made take a few minutes to show.",
	"records.missing":      "{count, plural, one {# of the records isn't there yet} other {# of the records aren't there yet}}. Make them where the domain's DNS is hosted, as listed.",

	"dkim.off":     "The domain's mail isn't signed, so receivers can't tell it from forgeries. Turn signing on.",
	"dkim.pass":    "Mail is signed, and receivers find the key.",
	"dkim.fail":    "Mail is signed, but receivers don't find the key yet: publish the DKIM record.",
	"dkim.unknown": "Mail is signed; whether receivers find the key couldn't be checked.",

	"spf.pass":     "Receivers know which servers send the domain's mail.",
	"spf.fail":     "Receivers don't find the domain's SPF record: publish it.",
	"spf.unknown":  "The SPF record couldn't be checked.",
	"spf.neutral":  "The SPF record says nothing about other servers (?all), so forgeries pass it. Use softfail or fail.",
	"spf.multiple": "Receivers find {count} SPF records for the domain, and with more than one none of them counts. Remove those that aren't the panel's, as the records list shows.",

	"dmarc.pass":     "Receivers know what to do with mail that isn't the domain's.",
	"dmarc.fail":     "Receivers don't find the domain's DMARC record: publish it.",
	"dmarc.unknown":  "The DMARC record couldn't be checked.",
	"dmarc.none":     "The policy only asks for reports, so receivers deliver forgeries. Once the reports show only your servers, quarantine what fails.",
	"dmarc.multiple": "Receivers find {count} DMARC records for the domain, and with more than one none of them applies. Remove those that aren't the panel's, as the records list shows.",

	"mta_sts.off":     "Other servers may send here without TLS when someone in between strips it. Publish a policy in testing mode first.",
	"mta_sts.testing": "The policy is in testing mode: servers report TLS problems but still send. Enforce it once the TLS reports are clean.",
	"mta_sts.enforce": "Other servers must use TLS to send here.",

	"tls_reports.off": "Nobody tells you when servers fail to reach this one over TLS. Ask for reports.",
	"tls_reports.on":  "Servers report the TLS problems they have sending here, which the reports page shows.",

	"hostname.invalid":      "The server greets others as {hostname}, which isn't a name on the internet. Set the mail hostname in the mail server's settings.",
	"hostname.no_addresses": "The server greets others as {hostname}; whether the name leads here couldn't be checked without the server's addresses.",
	"hostname.unknown":      "The server greets others as {hostname}; whether the name leads here couldn't be checked.",
	"hostname.no_address":   "{hostname} has no address, so mail sent to the domains' MX can't arrive. Give it the server's address, {address}.",
	"hostname.pass":         "The server greets others as {hostname}, which leads to {address}.",
	"hostname.elsewhere":    "{hostname} leads to {answers}, not to this server. Point it at {address}.",

	"reverse_dns.no_address": "The address mail leaves from isn't known.",
	"reverse_dns.unknown":    "The reverse DNS of {address} couldn't be checked.",
	"reverse_dns.pass":       "{address} is {hostname} both ways.",
	"reverse_dns.mismatch":   "The reverse DNS of {address} says {answers}, not {hostname}. Ask whoever gave you the address to set it to {hostname}.",
	"reverse_dns.missing":    "{address} has no reverse DNS, and many receivers refuse mail from such addresses. Ask whoever gave you the address to set it to {hostname}.",

	"blocklists.no_address": "The address mail leaves from isn't known.",
	"blocklists.unknown":    "The blocklists couldn't be asked.",
	"blocklists.ipv6":       "Blocklists are checked for IPv4 addresses.",
	"blocklists.listed":     "{address} is listed by {lists}. Find out why from each list's site, fix it, and ask to be removed.",
	"blocklists.pass":       "{address} isn't on the blocklists most receivers consult.",

	"port25.unknown": "Port 25 couldn't be checked.",
	"port25.relay":   "Mail goes out through a relay, so port 25 doesn't matter.",
	"port25.pass":    "The server reaches other mail servers on port 25.",
	"port25.blocked": "The server can't reach other mail servers on port 25, which many providers block. Ask yours to open it, or send through a relay.",

	"certificate.trusted": "Mail clients and servers see a trusted certificate for {hostname}.",
	"certificate.error":   "The server uses its own certificate, since a trusted one couldn't be had: {error}",
	"certificate.pending": "The server uses its own certificate until a trusted one for {hostname} comes; mail clients warn about it.",

	"alignment.no_reports":  "No DMARC reports came in the last 30 days. Receivers send them daily once the domain's DMARC record asks for them.",
	"alignment.pass":        "Receivers reported {total, plural, one {# message} other {# messages}} in the last 30 days, and every one passed DKIM or SPF aligned with {domain}.",
	"alignment.failed":      "{failed} of the {total} messages receivers reported in the last 30 days passed neither DKIM nor SPF aligned with {domain}. If those are services that send for you, add them to the SPF record or have them sign with DKIM; otherwise someone is sending as you, which a stricter DMARC policy stops.",
	"alignment.failed_from": "{failed} of the {total} messages receivers reported in the last 30 days passed neither DKIM nor SPF aligned with {domain}, most of them from {sources}. If those are services that send for you, add them to the SPF record or have them sign with DKIM; otherwise someone is sending as you, which a stricter DMARC policy stops.",
}

// found says what a check found: its state, and its detail as a code of
// checkDetails with the values it names, given as name and value pairs.
func (c *DeliverabilityCheck) found(state, code string, params ...any) {
	values := map[string]any{}
	for i := 0; i+1 < len(params); i += 2 {
		values[fmt.Sprint(params[i])] = params[i+1]
	}
	c.State, c.Code, c.Params = state, code, nil
	c.Detail = i18n.Format(checkDetails[code], values)
	for k, v := range values {
		if c.Params == nil {
			c.Params = map[string]string{}
		}
		c.Params[k] = fmt.Sprint(v)
	}
}

// policiesIn counts the answers that are policies of a version, such as
// v=spf1, which a policy starts with, before a space, a semicolon or its
// end.
func policiesIn(answers []string, version string) int {
	n := 0
	for _, a := range answers {
		rest, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(a)), version)
		if ok && (rest == "" || rest[0] == ' ' || rest[0] == ';') {
			n++
		}
	}
	return n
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
	Score     int                   `json:"score" doc:"The share of checks that pass, from 0 to 100; those that couldn't run don't"`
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
// address the default route has. A domain that names an address that isn't
// for outgoing mail, which its reconcile refuses until it is, is checked
// at the address it names; one that names another account's leaves from
// elsewhere, and is checked there.
func (m *Module) outboundAddress(ctx context.Context, rd store.Reader, d *store.Object[DomainSpec, DomainStatus]) netip.Addr {
	mail := m.mailAddresses(ctx, rd)
	if a, ok := outboundOf(mail, d.Spec, d.Scope); ok {
		return a.Reached()
	}
	if _, _, named := ownOutbound(mail, d.Spec, d.Scope); named {
		if ip, err := netip.ParseAddr(d.Spec.OutboundAddress); err == nil {
			return ip
		}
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
		rc.found(stateUnknown, "records.unknown")
	case missing == 0:
		rc.found(statePass, "records.pass")
	case conflicts > 0:
		rc.found(stateFail, "records.conflicts", "count", conflicts)
		rc.Fix = FixPublishRecords
	case missingHere > 0 || d.Spec.DNS == "manual":
		rc.found(stateFail, "records.missing_here", "count", missing)
		rc.Fix = FixPublishRecords
	default:
		rc.found(stateFail, "records.missing", "count", missing)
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
		dkim.found(stateFail, "dkim.off")
		dkim.Fix = FixDKIM
	} else {
		state := checkRecord("dkim")
		dkim.found(state, "dkim."+state)
	}

	// policies counts the policies of a version the world answers with
	// at the name of the domain's record for a purpose, as a second SPF
	// or DMARC policy beside the domain's own voids both.
	policies := func(purpose, version string) int {
		n := 0
		for _, c := range rc.Records {
			if c.Purpose == purpose {
				n = max(n, policiesIn(c.Answers, version))
			}
		}
		return n
	}
	spfs, dmarcs := policies("spf", "v=spf1"), policies("dmarc", "v=dmarc1")

	spf := DeliverabilityCheck{ID: "spf", Title: "SPF"}
	switch state := checkRecord("spf"); {
	case known && spfs > 1:
		spf.found(stateFail, "spf.multiple", "count", spfs)
	case state == statePass && d.Spec.SPF.Policy == "neutral":
		spf.found(stateWarn, "spf.neutral")
	default:
		spf.found(state, "spf."+state)
	}

	dmarc := DeliverabilityCheck{ID: "dmarc", Title: "DMARC"}
	switch state := checkRecord("dmarc"); {
	case known && dmarcs > 1:
		dmarc.found(stateFail, "dmarc.multiple", "count", dmarcs)
	case state != statePass:
		dmarc.found(state, "dmarc."+state)
	case orDefault(d.Spec.DMARC.Policy, "none") == "none":
		dmarc.found(stateWarn, "dmarc.none")
		dmarc.Fix = FixDMARC
	default:
		dmarc.found(statePass, "dmarc.pass")
	}

	sts := DeliverabilityCheck{ID: "mta_sts", Title: "MTA-STS"}
	switch d.Spec.MTASTS.Mode {
	case "off":
		sts.found(stateWarn, "mta_sts.off")
		sts.Fix = FixMTASTS
	case "enforce":
		sts.found(statePass, "mta_sts.enforce")
	default:
		sts.found(statePass, "mta_sts.testing")
	}

	tlsrpt := DeliverabilityCheck{ID: "tls_reports", Title: "TLS reports"}
	if d.Spec.TLSReports == "off" {
		tlsrpt.found(stateWarn, "tls_reports.off")
		tlsrpt.Fix = FixTLSReports
	} else {
		tlsrpt.found(statePass, "tls_reports.on")
	}

	host := DeliverabilityCheck{ID: "hostname", Title: "Mail hostname"}
	if !strings.Contains(hostname, ".") || strings.HasSuffix(hostname, ".local") || strings.HasSuffix(hostname, ".localhost") || strings.HasSuffix(hostname, ".internal") {
		host.found(stateFail, "hostname.invalid", "hostname", hostname)
	} else {
		m.hostnameCheck(ctx, rd, &host, hostname, ask)
	}

	ip := m.outboundAddress(ctx, rd, d)
	if ip.IsValid() {
		out.Address = ip.String()
	}
	// The reverse DNS of the address mail leaves from gives the name mail
	// greets other servers with.
	greeting := hostname
	if a, ok := outboundOf(m.mailAddresses(ctx, rd), d.Spec, d.Scope); ok {
		greeting = greetsAs(a, hostname)
	}
	ptr := DeliverabilityCheck{ID: "reverse_dns", Title: "Reverse DNS"}
	lists := DeliverabilityCheck{ID: "blocklists", Title: "Blocklists"}
	if !ip.IsValid() {
		ptr.found(stateUnknown, "reverse_dns.no_address")
		lists.found(stateUnknown, "blocklists.no_address")
	} else {
		res := ask([]capabilities.DNSRecord{{Name: reverseName(ip, "in-addr.arpa"), Type: capabilities.DNSPTR, Value: greeting + "."}})
		if ip.Is6() {
			res = ask([]capabilities.DNSRecord{{Name: reverseName(ip, "ip6.arpa"), Type: capabilities.DNSPTR, Value: greeting + "."}})
		}
		switch {
		case len(res) == 0:
			ptr.found(stateUnknown, "reverse_dns.unknown", "address", ip)
		case res[0].Found:
			ptr.found(statePass, "reverse_dns.pass", "address", ip, "hostname", greeting)
		case len(res[0].Answers) > 0:
			ptr.found(stateFail, "reverse_dns.mismatch", "address", ip, "answers", strings.Join(res[0].Answers, ", "), "hostname", greeting)
		default:
			ptr.found(stateFail, "reverse_dns.missing", "address", ip, "hostname", greeting)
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
				lists.found(stateUnknown, "blocklists.unknown")
			case len(listed) > 0:
				lists.found(stateFail, "blocklists.listed", "address", ip, "lists", strings.Join(listed, ", "))
			default:
				lists.found(statePass, "blocklists.pass", "address", ip)
			}
		} else {
			lists.found(stateUnknown, "blocklists.ipv6")
		}
	}

	port := DeliverabilityCheck{ID: "port25", Title: "Outgoing port 25"}
	port.found(stateUnknown, "port25.unknown")
	srv, _ := serverOf(ctx, rd)
	relayed := d.Spec.Relay.Host != "" || srv != nil && srv.Spec.Relay.Host != ""
	if relayed {
		port.found(statePass, "port25.relay")
	} else if svc != nil && svc.Agent != nil {
		if p, err := ProbeSMTP.Call(ctx, svc.Agent, ProbeInput{Host: probeHost}, agent.CallOptions{}); err == nil {
			if p.Reachable {
				port.found(statePass, "port25.pass")
			} else {
				port.found(stateFail, "port25.blocked")
			}
		}
	}

	cert := DeliverabilityCheck{ID: "certificate", Title: "Certificate"}
	switch {
	case srv != nil && srv.Status.Certificate.Trusted:
		cert.found(statePass, "certificate.trusted", "hostname", hostname)
	case srv != nil && srv.Status.Certificate.Error != "":
		cert.found(stateWarn, "certificate.error", "error", srv.Status.Certificate.Error)
	default:
		cert.found(stateWarn, "certificate.pending", "hostname", hostname)
	}

	align := m.alignmentCheck(ctx, d.Spec.Name)

	out.Checks = []DeliverabilityCheck{rc, ptr, host, port, lists, dkim, spf, dmarc, align, cert, sts, tlsrpt}
	// A check that couldn't run hasn't passed.
	pass := 0
	for _, c := range out.Checks {
		if c.State == statePass {
			pass++
		}
	}
	out.Score = pass * 100 / len(out.Checks)
	return out
}

// hostnameCheck says whether the mail hostname, which the domains' MX
// records name, leads to this server.
func (m *Module) hostnameCheck(ctx context.Context, rd store.Reader, c *DeliverabilityCheck, hostname string, ask func([]capabilities.DNSRecord) []capabilities.DNSRecordCheck) {
	ours := m.serverAddresses(ctx, rd)
	if len(ours) == 0 {
		c.found(stateUnknown, "hostname.no_addresses", "hostname", hostname)
		return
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
		c.found(stateUnknown, "hostname.unknown", "hostname", hostname)
		return
	case len(res[0].Answers) == 0:
		c.found(stateFail, "hostname.no_address", "hostname", hostname, "address", want)
		return
	}
	for _, answer := range res[0].Answers {
		if a, err := netip.ParseAddr(answer); err == nil && slices.Contains(ours, a) {
			c.found(statePass, "hostname.pass", "hostname", hostname, "address", a)
			return
		}
	}
	c.found(stateFail, "hostname.elsewhere", "hostname", hostname, "answers", strings.Join(res[0].Answers, ", "), "address", want)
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
	c := DeliverabilityCheck{ID: "alignment", Title: "DMARC alignment"}
	c.found(stateUnknown, "alignment.no_reports")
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
		c.found(statePass, "alignment.pass", "total", total, "domain", domain)
		return c
	}
	sources := sortedNames(bySource)
	slices.SortStableFunc(sources, func(a, b string) int { return int(bySource[b] - bySource[a]) })
	if len(sources) > 3 {
		sources = sources[:3]
	}
	state := stateWarn
	if failed*10 >= total {
		state = stateFail
	}
	if len(sources) == 0 {
		c.found(state, "alignment.failed", "failed", failed, "total", total, "domain", domain)
	} else {
		c.found(state, "alignment.failed_from", "failed", failed, "total", total, "domain", domain, "sources", strings.Join(sources, ", "))
	}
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
