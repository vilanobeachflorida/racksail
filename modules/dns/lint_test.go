package dns

import (
	"slices"
	"sort"
	"strings"
	"testing"
)

func codes(findings []Finding) []string {
	var out []string
	for _, f := range findings {
		out = append(out, f.Record+":"+f.Code)
	}
	sort.Strings(out)
	return out
}

func lr(key, name string, t RecordType, value string) LintRecord {
	return LintRecord{Key: key, Name: name, Type: t, Value: value}
}

func TestLint(t *testing.T) {
	zone := LintZone{Name: "example.com", Nameservers: []string{"ns1.example.com", "ns2.example.net"}}
	for _, tc := range []struct {
		name    string
		records []LintRecord
		want    []string
	}{
		{"clean", []LintRecord{
			lr("1", "@", TypeA, "203.0.113.10"), lr("2", "www", TypeCNAME, "example.com"), lr("3", "@", TypeMX, "10 mail.example.com"),
			lr("4", "mail", TypeA, "203.0.113.25"), lr("5", "ns1", TypeA, "203.0.113.53"),
		}, nil},
		{"CNAME at the apex", []LintRecord{lr("1", "@", TypeCNAME, "other.example.net"), lr("2", "ns1", TypeA, "192.0.2.1")}, []string{"1:cname_apex"}},
		{"CNAME beside another record", []LintRecord{
			lr("1", "www", TypeCNAME, "example.net"), lr("2", "www", TypeTXT, "hello"), lr("3", "ns1", TypeA, "192.0.2.1"),
		}, []string{"1:cname_conflict"}},
		{"two CNAMEs", []LintRecord{
			lr("1", "www", TypeCNAME, "a.example.net"), lr("2", "www", TypeCNAME, "b.example.net"), lr("3", "ns1", TypeA, "192.0.2.1"),
		}, []string{"1:cname_conflict", "2:cname_conflict"}},
		{"duplicate", []LintRecord{
			lr("1", "@", TypeA, "203.0.113.10"), lr("2", "@", TypeA, "203.0.113.10"), lr("3", "ns1", TypeA, "192.0.2.1"),
		}, []string{"2:duplicate"}},
		{"ALIAS beside addresses", []LintRecord{
			lr("1", "@", TypeALIAS, "lb.example.net"), lr("2", "@", TypeA, "203.0.113.10"), lr("3", "ns1", TypeA, "192.0.2.1"),
		}, []string{"1:alias_conflict"}},
		{"NS and DS at the apex", []LintRecord{
			lr("1", "@", TypeNS, "ns9.example.net"), lr("2", "@", TypeDS, "1 13 2 AB"), lr("3", "ns1", TypeA, "192.0.2.1"),
		}, []string{"1:ns_apex", "2:ds_apex"}},
		{"dangling targets", []LintRecord{
			lr("1", "www", TypeCNAME, "web.example.com"), lr("2", "@", TypeMX, "10 mx.example.com"), lr("3", "ns1", TypeA, "192.0.2.1"),
		}, []string{"1:dangling", "2:dangling"}},
		{"a wildcard covers a target", []LintRecord{
			lr("1", "www", TypeCNAME, "web.example.com"), lr("2", "*", TypeA, "203.0.113.10"), lr("3", "ns1", TypeA, "192.0.2.1"),
		}, nil},
		{"targets without addresses", []LintRecord{
			lr("1", "www", TypeCNAME, "example.com"), lr("2", "@", TypeMX, "10 mail.example.com"), lr("3", "mail", TypeTXT, "v=spf1 -all"),
			lr("4", "_imaps._tcp", TypeSRV, "0 1 993 mail.example.com"), lr("5", "ns1", TypeA, "192.0.2.1"),
		}, []string{"2:target_no_address", "4:target_no_address"}},
		{"a CNAME to a zone's name with nothing there", []LintRecord{
			lr("1", "www", TypeCNAME, "example.com"), lr("2", "ns1", TypeA, "192.0.2.1"),
		}, []string{"1:target_no_address"}},
		{"a CNAME to a name with other records", []LintRecord{
			lr("1", "www", TypeCNAME, "info.example.com"), lr("2", "info", TypeTXT, "hello"), lr("3", "ns1", TypeA, "192.0.2.1"),
		}, nil},
		{"MX at a CNAME", []LintRecord{
			lr("1", "@", TypeMX, "10 mail.example.com"), lr("2", "mail", TypeCNAME, "ghs.example.net"), lr("3", "ns1", TypeA, "192.0.2.1"),
		}, []string{"1:target_cname"}},
		{"two SPF records", []LintRecord{
			lr("1", "@", TypeTXT, "v=spf1 mx -all"), lr("2", "@", TypeTXT, "v=spf1 include:example.net -all"), lr("3", "ns1", TypeA, "192.0.2.1"),
		}, []string{"1:spf_multiple", "2:spf_multiple"}},
		{"DMARC in the wrong place", []LintRecord{lr("1", "@", TypeTXT, "v=DMARC1; p=none"), lr("3", "ns1", TypeA, "192.0.2.1")}, []string{"1:dmarc_name"}},
		{"unknown CAA tag", []LintRecord{lr("1", "@", TypeCAA, `0 issuer "letsencrypt.org"`), lr("3", "ns1", TypeA, "192.0.2.1")}, []string{"1:caa_tag"}},
		{"different TTLs", []LintRecord{
			{Key: "1", Name: "@", Type: TypeA, TTL: 300, Value: "203.0.113.10"}, {Key: "2", Name: "@", Type: TypeA, TTL: 600, Value: "203.0.113.11"},
			lr("3", "ns1", TypeA, "192.0.2.1"),
		}, []string{"1:ttl_mismatch", "2:ttl_mismatch"}},
		{"a TTL of its own beside the zone's", []LintRecord{
			{Key: "1", Name: "@", Type: TypeTXT, TTL: 300, Value: "v=spf1 mx -all"}, lr("2", "@", TypeTXT, "site-verification=abc"),
			lr("3", "ns1", TypeA, "192.0.2.1"),
		}, []string{"1:ttl_mismatch", "2:ttl_mismatch"}},
		{"a delegation hides what is below it", []LintRecord{
			lr("1", "dev", TypeNS, "ns1.dev.example.com"), lr("2", "ns1.dev", TypeA, "203.0.113.60"), lr("3", "www.dev", TypeA, "203.0.113.61"),
			lr("4", "dev", TypeTXT, "hi"), lr("5", "dev", TypeDS, "1 13 2 ABCDEF"), lr("6", "ns1", TypeA, "192.0.2.1"),
		}, []string{"3:occluded", "4:occluded"}},
		{"a DS without a delegation", []LintRecord{lr("1", "dev", TypeDS, "1 13 2 ABCDEF"), lr("2", "ns1", TypeA, "192.0.2.1")}, []string{"1:ds_without_delegation"}},
		{"a name server without an address", nil, []string{":ns_no_address"}},
		{"bad values and names", []LintRecord{lr("1", "WWW", TypeA, "203.0.113.10"), lr("2", "www", TypeA, "nope"), lr("3", "ns1", TypeA, "192.0.2.1")}, []string{"1:bad_name", "2:bad_value"}},
	} {
		got := codes(Lint(zone, tc.records))
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A record without a TTL of its own is served with the zone's, so it only
// differs from another of its set whose TTL isn't the zone's, as when a
// module adds an SPF policy beside the TXT records an imported zone came
// with.
func TestLintTTLsAsServed(t *testing.T) {
	records := []LintRecord{
		{Key: "1", Name: "@", Type: TypeTXT, TTL: 14400, Value: "site-verification=abc"}, lr("2", "@", TypeTXT, "v=spf1 mx -all"),
		lr("3", "ns1", TypeA, "192.0.2.1"),
	}
	zone := LintZone{Name: "example.com", Nameservers: []string{"ns1.example.com", "ns2.example.net"}}
	for _, tc := range []struct {
		ttl  uint32
		want []string
	}{
		{14400, nil},
		{3600, []string{"1:ttl_mismatch", "2:ttl_mismatch"}},
	} {
		zone.TTL = tc.ttl
		if got := codes(Lint(zone, records)); !slices.Equal(got, tc.want) {
			t.Errorf("with the zone's TTL %d: got %v, want %v", tc.ttl, got, tc.want)
		}
	}
}

func TestLintSaysWhatIsAnError(t *testing.T) {
	findings := Lint(LintZone{Name: "example.com"}, []LintRecord{
		lr("1", "@", TypeCNAME, "example.net"), lr("2", "www", TypeCNAME, "nowhere.example.com"),
	})
	if !HasErrors(findings) {
		t.Fatal("a CNAME at the apex isn't an error")
	}
	for _, f := range findings {
		if f.Code == "dangling" && f.Severity != SeverityWarning {
			t.Error("a dangling CNAME is more than a warning")
		}
		if f.Message == "" || !strings.HasSuffix(f.Message, ".") {
			t.Errorf("finding %s has the message %q", f.Code, f.Message)
		}
	}
}
