package migration

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
)

func TestPointedHere(t *testing.T) {
	rec := func(name string, typ capabilities.DNSRecordType, value string) capabilities.DNSRecord {
		return capabilities.DNSRecord{Name: name, Type: typ, Value: value, TTL: 300}
	}
	z := capabilities.DNSZoneItem{Name: "example.com", Records: []capabilities.DNSRecord{
		rec("example.com", capabilities.DNSA, "198.51.100.24"),
		rec("example.com", capabilities.DNSAAAA, "2001:db8::24"),
		rec("www.example.com", capabilities.DNSCNAME, "example.com"),
		rec("mail.example.com", capabilities.DNSA, "198.51.100.24"),
		rec("panel.example.com", capabilities.DNSA, "192.0.2.10"),
		rec("shop.example.com", capabilities.DNSAAAA, "2001:db8::24"),
		rec("elsewhere.example.com", capabilities.DNSA, "203.0.113.5"),
		rec("example.com", capabilities.DNSMX, "10 mail.example.com"),
		rec("example.com", capabilities.DNSTXT, "v=spf1 a mx ip4:198.51.100.24 -ip6:2001:db8::24/128 ip4:198.51.100.0/24 ~all"),
	}}
	reached := []netip.Addr{netip.MustParseAddr("192.0.2.10")}
	show := func(z capabilities.DNSZoneItem) []string {
		var out []string
		for _, r := range z.Records {
			out = append(out, fmt.Sprintf("%s %s %s %d", r.Name, r.Type, r.Value, r.TTL))
		}
		slices.Sort(out)
		return out
	}

	// The apex's addresses and the one the migration reaches the old
	// server at are the old server's; every record of them points here.
	got := show(pointedHere(z, reached, []netip.Addr{netip.MustParseAddr("203.0.113.80"), netip.MustParseAddr("2001:db8:1::80")}, nil))
	want := []string{
		"elsewhere.example.com A 203.0.113.5 300",
		"example.com A 203.0.113.80 300",
		"example.com AAAA 2001:db8:1::80 300",
		"example.com MX 10 mail.example.com 300",
		"example.com TXT v=spf1 a mx ip4:203.0.113.80 -ip6:2001:db8:1::80 ip4:198.51.100.0/24 ~all 300",
		"mail.example.com A 203.0.113.80 300",
		"panel.example.com A 203.0.113.80 300",
		"shop.example.com AAAA 2001:db8:1::80 300",
		"www.example.com CNAME example.com 300",
	}
	if !slices.Equal(got, want) {
		t.Errorf("pointed here:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// Without an IPv6 address here, the AAAA records that led to the old
	// server go rather than keep leading there.
	got = show(pointedHere(z, nil, []netip.Addr{netip.MustParseAddr("203.0.113.80")}, nil))
	for _, r := range got {
		if strings.Contains(r, "AAAA") || strings.Contains(r, "198.51.100.24") {
			t.Errorf("a record still leads to the old server: %s", r)
		}
	}
	if !slices.Contains(got, "panel.example.com A 192.0.2.10 300") {
		t.Errorf("a record of an address that isn't the old server's changed: %q", got)
	}
	if !slices.Contains(got, "example.com TXT v=spf1 a mx ip4:203.0.113.80 ip4:198.51.100.0/24 ~all 300") {
		t.Errorf("the SPF policy without an IPv6 address here: %q", got)
	}
	if len(z.Records) != 9 || z.Records[0].Value != "198.51.100.24" || !strings.Contains(z.Records[8].Value, "ip4:198.51.100.24") {
		t.Errorf("the zone it was given changed: %+v", z.Records)
	}
}

// A mail domain that comes over with its zone has its mail policies from
// the mail module, so the source's go rather than stand beside them: a
// second SPF, DMARC, MTA-STS or TLS reporting policy voids both, and the
// MX records would mix the old mail host with this one. The rest stays,
// the mail policies of a name whose mail doesn't come over included.
func TestPointedHereLeavesMailPoliciesToTheMailModule(t *testing.T) {
	rec := func(name string, typ capabilities.DNSRecordType, value string) capabilities.DNSRecord {
		return capabilities.DNSRecord{Name: name, Type: typ, Value: value, TTL: 14400}
	}
	z := capabilities.DNSZoneItem{Name: "example.com", Records: []capabilities.DNSRecord{
		rec("example.com", capabilities.DNSA, "198.51.100.24"),
		rec("mail.example.com", capabilities.DNSA, "198.51.100.24"),
		rec("example.com", capabilities.DNSMX, "10 mail.example.com"),
		rec("example.com", capabilities.DNSMX, "20 backup-mx.example.net"),
		rec("example.com", capabilities.DNSTXT, "v=spf1 +a +mx ~all"),
		rec("example.com", capabilities.DNSTXT, "google-site-verification=abc123"),
		rec("_dmarc.example.com", capabilities.DNSTXT, "v=DMARC1; p=none"),
		rec("_mta-sts.example.com", capabilities.DNSTXT, "v=STSv1; id=20240101"),
		rec("_smtp._tls.example.com", capabilities.DNSTXT, "v=TLSRPTv1; rua=mailto:tls@example.com"),
		rec("default._domainkey.example.com", capabilities.DNSTXT, "v=DKIM1; k=rsa; p=MIGf"),
		rec("lists.example.com", capabilities.DNSMX, "10 lists.example.net"),
		rec("lists.example.com", capabilities.DNSTXT, "v=spf1 include:lists.example.net -all"),
		rec("_dmarc.lists.example.com", capabilities.DNSTXT, "v=DMARC1; p=reject"),
	}}
	var got []string
	for _, r := range pointedHere(z, nil, []netip.Addr{netip.MustParseAddr("203.0.113.80")}, []string{"Example.com"}).Records {
		got = append(got, fmt.Sprintf("%s %s %s", r.Name, r.Type, r.Value))
	}
	slices.Sort(got)
	want := []string{
		"_dmarc.lists.example.com TXT v=DMARC1; p=reject",
		"default._domainkey.example.com TXT v=DKIM1; k=rsa; p=MIGf",
		"example.com A 203.0.113.80",
		"example.com TXT google-site-verification=abc123",
		"lists.example.com MX 10 lists.example.net",
		"lists.example.com TXT v=spf1 include:lists.example.net -all",
		"mail.example.com A 203.0.113.80",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the zone with its mail domain coming over:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestRenamedValue(t *testing.T) {
	spec := MigrationSpec{Selection: Selection{Domains: map[string]string{"example.com": "example.org", "shop.example.net": "store.example.org"}}}
	for _, c := range []struct {
		typ         capabilities.DNSRecordType
		value, want string
	}{
		{capabilities.DNSCNAME, "example.com", "example.org"},
		{capabilities.DNSCNAME, "www.example.com.", "www.example.org."},
		{capabilities.DNSCNAME, "Example.NET", "Example.NET"},
		{capabilities.DNSMX, "10 mail.example.com", "10 mail.example.org"},
		{capabilities.DNSMX, "10 mx.otherexample.com", "10 mx.otherexample.com"},
		{capabilities.DNSSRV, "10 60 5060 sip.example.com", "10 60 5060 sip.example.org"},
		{capabilities.DNSNS, "ns1.example.com", "ns1.example.org"},
		{capabilities.DNSHTTPS, "1 shop.example.net alpn=h2", "1 store.example.org alpn=h2"},
		{capabilities.DNSTXT, "v=spf1 include:_spf.example.com a:mail.example.com/24 mx -all", "v=spf1 include:_spf.example.org a:mail.example.org/24 mx -all"},
		{capabilities.DNSTXT, "example.com is ours", "example.com is ours"},
		{capabilities.DNSA, "198.51.100.24", "198.51.100.24"},
		{capabilities.DNSCAA, `0 issue "example.com"`, `0 issue "example.com"`},
	} {
		if got := renamedValue(spec, capabilities.DNSRecord{Name: "example.com", Type: c.typ, Value: c.value}); got != c.want {
			t.Errorf("%s %q renamed = %q, want %q", c.typ, c.value, got, c.want)
		}
	}
	if got := renamedValue(MigrationSpec{}, capabilities.DNSRecord{Type: capabilities.DNSCNAME, Value: "Example.com."}); got != "Example.com." {
		t.Errorf("without renames = %q", got)
	}
}
