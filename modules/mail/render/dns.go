package render

import (
	"fmt"
	"net/netip"
	"strings"

	"github.com/vilanobeachflorida/racksail/modules/mail/mailauth"
)

// The DNS records a mail domain needs: where its mail goes, who may send
// it, how its signatures are checked, what receivers do with mail that
// isn't its own, how other servers must reach it, and how mail clients and
// webmail find it.

// Record is a DNS record as the DNS capability takes it.
type Record struct {
	Name    string
	Type    string
	Value   string
	Purpose string
}

// Purposes of records.
const (
	PurposeMX          = "mx"
	PurposeSPF         = "spf"
	PurposeDKIM        = "dkim"
	PurposeDMARC       = "dmarc"
	PurposeMTASTS      = "mta-sts"
	PurposeTLSRPT      = "tls-rpt"
	PurposeClientSetup = "client-setup"
	PurposeWebmail     = "webmail"
)

// DKIMRecord is a published DKIM key.
type DKIMRecord struct {
	Selector string
	// Record is the TXT value: v=DKIM1; k=...; p=....
	Record string
}

// DomainDNS is what a domain's records depend on.
type DomainDNS struct {
	Domain   string
	Hostname string
	// SPFPolicy is softfail, fail or neutral; SPFInclude and SPFIPs are
	// further senders, and Outbound the server's own address the domain's
	// mail leaves from when it has one.
	SPFPolicy  string
	SPFInclude []string
	SPFIPs     []string
	Outbound   string
	DKIM       []DKIMRecord
	// DMARC* say what the DMARC record asks; DMARCReports is where the
	// reports go, empty for none.
	DMARCPolicy    string
	DMARCPercent   int
	DMARCAlignment string
	DMARCReports   []string
	// MTASTSID is the published policy's ID; empty publishes none.
	MTASTSID string
	// TLSReports is where TLS reports go; empty asks for none.
	TLSReports  string
	ClientSetup bool
	POP3        bool
	Webmail     bool
}

// SPF is the domain's SPF record.
func SPF(d DomainDNS) string {
	parts := []string{"v=spf1", "mx", "a:" + d.Hostname}
	ip := func(s string) string {
		if p, err := netip.ParsePrefix(s); err == nil {
			if p.Addr().Is4() {
				return "ip4:" + p.String()
			}
			return "ip6:" + p.String()
		}
		if a, err := netip.ParseAddr(s); err == nil {
			if a.Is4() {
				return "ip4:" + a.String()
			}
			return "ip6:" + a.String()
		}
		return ""
	}
	if d.Outbound != "" {
		if m := ip(d.Outbound); m != "" {
			parts = append(parts, m)
		}
	}
	for _, s := range d.SPFIPs {
		if m := ip(s); m != "" {
			parts = append(parts, m)
		}
	}
	for _, inc := range d.SPFInclude {
		parts = append(parts, "include:"+inc)
	}
	all := map[string]string{"softfail": "~all", "fail": "-all", "neutral": "?all"}[d.SPFPolicy]
	if all == "" {
		all = "~all"
	}
	return strings.Join(append(parts, all), " ")
}

// DMARC is the domain's DMARC record.
func DMARC(d DomainDNS) string {
	policy := d.DMARCPolicy
	if policy == "" {
		policy = "none"
	}
	parts := []string{"v=DMARC1", "p=" + policy}
	if d.DMARCPercent > 0 && d.DMARCPercent < 100 {
		parts = append(parts, fmt.Sprintf("pct=%d", d.DMARCPercent))
	}
	if len(d.DMARCReports) > 0 {
		uris := make([]string, len(d.DMARCReports))
		for i, a := range d.DMARCReports {
			uris[i] = "mailto:" + a
		}
		parts = append(parts, "rua="+strings.Join(uris, ","))
	}
	if d.DMARCAlignment == "strict" {
		parts = append(parts, "adkim=s", "aspf=s")
	}
	return strings.Join(parts, "; ")
}

// Records lists every record the domain needs.
func Records(d DomainDNS) []Record {
	rec := func(name, typ, value, purpose string) Record {
		return Record{Name: name, Type: typ, Value: value, Purpose: purpose}
	}
	out := []Record{
		rec(d.Domain, "MX", "10 "+d.Hostname, PurposeMX),
		rec(d.Domain, "TXT", SPF(d), PurposeSPF),
	}
	for _, k := range d.DKIM {
		out = append(out, rec(k.Selector+"._domainkey."+d.Domain, "TXT", k.Record, PurposeDKIM))
	}
	out = append(out, rec("_dmarc."+d.Domain, "TXT", DMARC(d), PurposeDMARC))
	// Reports sent to an address of another domain need that domain's
	// leave (RFC 7489, 7.1): the mail hostname's zone says it takes them.
	for _, a := range d.DMARCReports {
		if _, rd, ok := mailauth.SplitAddress(a); ok && rd == d.Hostname && rd != d.Domain && !strings.HasSuffix(rd, "."+d.Domain) {
			out = append(out, rec(d.Domain+"._report._dmarc."+rd, "TXT", "v=DMARC1", PurposeDMARC))
		}
	}
	if d.MTASTSID != "" {
		out = append(out,
			rec("_mta-sts."+d.Domain, "TXT", "v=STSv1; id="+d.MTASTSID, PurposeMTASTS),
			rec("mta-sts."+d.Domain, "CNAME", d.Hostname, PurposeMTASTS))
	}
	if d.TLSReports != "" {
		out = append(out, rec("_smtp._tls."+d.Domain, "TXT", "v=TLSRPTv1; rua=mailto:"+d.TLSReports, PurposeTLSRPT))
	}
	if d.ClientSetup {
		out = append(out,
			rec("autoconfig."+d.Domain, "CNAME", d.Hostname, PurposeClientSetup),
			rec("autodiscover."+d.Domain, "CNAME", d.Hostname, PurposeClientSetup),
			rec("_autodiscover._tcp."+d.Domain, "SRV", "0 1 443 "+d.Hostname, PurposeClientSetup),
			rec("_imaps._tcp."+d.Domain, "SRV", fmt.Sprintf("0 1 %d %s", PortIMAPS, d.Hostname), PurposeClientSetup),
			rec("_imap._tcp."+d.Domain, "SRV", fmt.Sprintf("0 1 %d %s", PortIMAP, d.Hostname), PurposeClientSetup),
			rec("_submissions._tcp."+d.Domain, "SRV", fmt.Sprintf("0 1 %d %s", PortSubmissions, d.Hostname), PurposeClientSetup),
			rec("_submission._tcp."+d.Domain, "SRV", fmt.Sprintf("0 1 %d %s", PortSubmission, d.Hostname), PurposeClientSetup))
		if d.POP3 {
			out = append(out, rec("_pop3s._tcp."+d.Domain, "SRV", fmt.Sprintf("0 1 %d %s", PortPOP3S, d.Hostname), PurposeClientSetup))
		}
	}
	if d.Webmail {
		out = append(out, rec("webmail."+d.Domain, "CNAME", d.Hostname, PurposeWebmail))
	}
	return out
}
