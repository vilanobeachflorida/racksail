package dns

import (
	"net/netip"
	"strings"
	"testing"

	mdns "github.com/miekg/dns"
)

func TestNormalizeValue(t *testing.T) {
	for _, tc := range []struct {
		t        RecordType
		in, want string
		bad      bool
	}{
		{t: TypeA, in: " 203.0.113.10 ", want: "203.0.113.10"},
		{t: TypeA, in: "2001:db8::1", bad: true},
		{t: TypeA, in: "203.0.113", bad: true},
		{t: TypeAAAA, in: "2001:DB8:0:0::1", want: "2001:db8::1"},
		{t: TypeAAAA, in: "::ffff:203.0.113.10", bad: true},
		{t: TypeCNAME, in: "Target.Example.NET.", want: "target.example.net"},
		{t: TypeCNAME, in: "example", bad: true},
		{t: TypeALIAS, in: "lb.example.net", want: "lb.example.net"},
		{t: TypeNS, in: "ns1.example.net.", want: "ns1.example.net"},
		{t: TypePTR, in: "mail.example.com", want: "mail.example.com"},
		{t: TypeMX, in: "10  Mail.Example.com.", want: "10 mail.example.com"},
		{t: TypeMX, in: "0 .", want: "0 ."},
		{t: TypeMX, in: "10 .", bad: true},
		{t: TypeMX, in: "mail.example.com", bad: true},
		{t: TypeMX, in: "70000 mail.example.com", bad: true},
		{t: TypeSRV, in: "10 5 5060 sip.example.com.", want: "10 5 5060 sip.example.com"},
		{t: TypeSRV, in: "0 0 0 .", want: "0 0 0 ."},
		{t: TypeSRV, in: "10 5 sip.example.com", bad: true},
		{t: TypeTXT, in: "v=spf1 mx -all", want: "v=spf1 mx -all"},
		{t: TypeTXT, in: `"v=spf1 " "include:_spf.google.com ~all"`, want: "v=spf1 include:_spf.google.com ~all"},
		{t: TypeTXT, in: `"say \"hi\""`, want: `say "hi"`},
		{t: TypeTXT, in: "two\nlines", bad: true},
		{t: TypeCAA, in: `0 issue "letsencrypt.org"`, want: `0 issue "letsencrypt.org"`},
		{t: TypeCAA, in: `0 ISSUE letsencrypt.org`, want: `0 issue "letsencrypt.org"`},
		{t: TypeCAA, in: `0 iodef "mailto:security@example.com"`, want: `0 iodef "mailto:security@example.com"`},
		{t: TypeCAA, in: `issue letsencrypt.org`, bad: true},
		{t: TypeTLSA, in: "3 1 1 2BB183AF4A1A7B6F2D0C5B5E3C1E1B6E9E8D7C6B5A4F3E2D1C0B9A8F7E6D5C4B", want: "3 1 1 2bb183af4a1a7b6f2d0c5b5e3c1e1b6e9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b"},
		{t: TypeTLSA, in: "3 1 1 nothex", bad: true},
		{t: TypeDS, in: "60485 13 2 d4b7d520e7bb5f0f67674a0cceb1e3e0614b93c4f9e99b8383f6a1e4469da50a", want: "60485 13 2 D4B7D520E7BB5F0F67674A0CCEB1E3E0614B93C4F9E99B8383F6A1E4469DA50A"},
		{t: TypeHTTPS, in: "1 . alpn=h2,h3", want: `1 . alpn="h2,h3"`},
		{t: TypeHTTPS, in: "0 Lb.Example.net.", want: "0 lb.example.net"},
		{t: TypeHTTPS, in: "0 lb.example.net alpn=h2", bad: true},
		{t: TypeSVCB, in: "1 svc.example.net port=8443", want: `1 svc.example.net port="8443"`},
		{t: TypeA, in: "   ", bad: true},
	} {
		got, err := NormalizeValue(tc.t, tc.in)
		switch {
		case tc.bad && err == nil:
			t.Errorf("%s %q: got %q, want an error", tc.t, tc.in, got)
		case !tc.bad && err != nil:
			t.Errorf("%s %q: %v", tc.t, tc.in, err)
		case !tc.bad && got != tc.want:
			t.Errorf("%s %q: got %q, want %q", tc.t, tc.in, got, tc.want)
		}
	}
}

// Every value, written as a zone file writes it, reads back the same.
func TestZoneDataRoundTrips(t *testing.T) {
	long := strings.Repeat("v=DKIM1; k=rsa; p=MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEA", 12)
	for _, tc := range []struct {
		t     RecordType
		value string
	}{
		{TypeA, "203.0.113.10"},
		{TypeAAAA, "2001:db8::10"},
		{TypeCNAME, "example.com"},
		{TypeNS, "ns1.example.net"},
		{TypePTR, "mail.example.com"},
		{TypeMX, "10 mail.example.com"},
		{TypeMX, "0 ."},
		{TypeSRV, "10 5 5060 sip.example.com"},
		{TypeTXT, "v=spf1 mx -all"},
		{TypeTXT, long},
		{TypeTXT, `quotes " and \ backslashes, and an accent: café`},
		{TypeCAA, `0 issue "letsencrypt.org"`},
		{TypeTLSA, "3 1 1 2bb183af4a1a7b6f2d0c5b5e3c1e1b6e9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b"},
		{TypeDS, "60485 13 2 D4B7D520E7BB5F0F67674A0CCEB1E3E0614B93C4F9E99B8383F6A1E4469DA50A"},
		{TypeHTTPS, `1 . alpn="h2,h3"`},
		{TypeSVCB, `1 svc.example.net port="8443"`},
	} {
		line := "x.example.com. 300 IN " + string(tc.t) + " " + zoneData(tc.t, tc.value)
		rr, err := mdns.NewRR(line)
		if err != nil {
			t.Errorf("%s doesn't parse: %v", line, err)
			continue
		}
		typ, back, ok := valueOf(rr)
		if !ok || typ != tc.t || back != tc.value {
			t.Errorf("%s %q came back as %s %q", tc.t, tc.value, typ, back)
		}
	}
}

func TestQuoteTXT(t *testing.T) {
	text := strings.Repeat("a", 300)
	got := quoteTXT(text)
	if got != `"`+strings.Repeat("a", 255)+`" "`+strings.Repeat("a", 45)+`"` {
		t.Errorf("a 300-byte text is split as %s", got)
	}
	// A character isn't cut in two between strings.
	text = strings.Repeat("a", 254) + "é" + "b"
	if got := quoteTXT(text); !strings.HasPrefix(got, `"`+strings.Repeat("a", 254)+`" "\195\169b"`) {
		t.Errorf("é was cut: %s", got)
	}
	if quoteTXT("") != `""` {
		t.Error("an empty text isn't an empty string")
	}
}

func TestTargetOf(t *testing.T) {
	for _, tc := range []struct {
		t           RecordType
		value, want string
	}{
		{TypeCNAME, "example.com", "example.com"},
		{TypeMX, "10 mail.example.com", "mail.example.com"},
		{TypeMX, "0 .", ""},
		{TypeSRV, "10 5 5060 sip.example.com", "sip.example.com"},
		{TypeHTTPS, `1 . alpn="h2"`, ""},
		{TypeHTTPS, "0 lb.example.net", "lb.example.net"},
		{TypeA, "203.0.113.10", ""},
	} {
		if got := targetOf(tc.t, tc.value); got != tc.want {
			t.Errorf("%s %q points at %q, want %q", tc.t, tc.value, got, tc.want)
		}
	}
}

func TestNames(t *testing.T) {
	for name, ok := range map[string]bool{
		"@": true, "www": true, "*.dev": true, "_dmarc": true, "_sip._tls": true, "a.b.c": true,
		"": false, "dev.*": false, "WWW": false, "-www": false, "www.": false, "a..b": false,
	} {
		if validRelativeName(name) != ok {
			t.Errorf("validRelativeName(%q) = %v", name, !ok)
		}
	}
	for name, ok := range map[string]bool{"example.com": true, "113.0.203.in-addr.arpa": true, "com": false, "*.example.com": false, "Example.com": false} {
		if validZoneName(name) != ok {
			t.Errorf("validZoneName(%q) = %v", name, !ok)
		}
	}
	if rel, ok := relativeName("WWW.Example.com.", "example.com"); !ok || rel != "www" {
		t.Errorf("www.example.com is %q in example.com", rel)
	}
	if rel, ok := relativeName("example.com", "example.com"); !ok || rel != Apex {
		t.Errorf("example.com is %q in example.com", rel)
	}
	if _, ok := relativeName("example.org", "example.com"); ok {
		t.Error("example.org is in example.com")
	}
	if absoluteName("@", "example.com") != "example.com" || absoluteName("www", "example.com") != "www.example.com" {
		t.Error("absoluteName")
	}
}

func TestReverseZones(t *testing.T) {
	for _, tc := range []struct{ block, zone string }{
		{"203.0.113.0/24", "113.0.203.in-addr.arpa"},
		{"10.20.0.0/16", "20.10.in-addr.arpa"},
		{"10.0.0.0/8", "10.in-addr.arpa"},
		{"2001:db8::/32", "8.b.d.0.1.0.0.2.ip6.arpa"},
		{"2001:db8:abcd:12::/64", "2.1.0.0.d.c.b.a.8.b.d.0.1.0.0.2.ip6.arpa"},
	} {
		zone, err := ReverseZone(netip.MustParsePrefix(tc.block))
		if err != nil || zone != tc.zone {
			t.Errorf("%s: %q, %v; want %s", tc.block, zone, err, tc.zone)
			continue
		}
		back, ok := reversePrefix(zone)
		if !ok || back != netip.MustParsePrefix(tc.block).Masked() {
			t.Errorf("%s reads back as %s", zone, back)
		}
	}
	for _, bad := range []string{"203.0.113.0/25", "2001:db8::/33"} {
		if _, err := ReverseZone(netip.MustParsePrefix(bad)); err == nil {
			t.Errorf("%s got a reverse zone", bad)
		}
	}
	if got := ReverseName(netip.MustParseAddr("203.0.113.10")); got != "10.113.0.203.in-addr.arpa" {
		t.Errorf("PTR name of 203.0.113.10: %s", got)
	}
	if got := ReverseName(netip.MustParseAddr("2001:db8::1")); got != "1.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.8.b.d.0.1.0.0.2.ip6.arpa" {
		t.Errorf("PTR name of 2001:db8::1: %s", got)
	}
	if _, ok := reversePrefix("300.in-addr.arpa"); ok {
		t.Error("300.in-addr.arpa covers a block")
	}
}

func TestClasslessNames(t *testing.T) {
	block, err := ParseClassless("203.0.113.8/29")
	if err != nil {
		t.Fatal(err)
	}
	if got := ClasslessZone(block); got != "8-29.113.0.203.in-addr.arpa" {
		t.Errorf("the zone RFC 2317 suggests: %s", got)
	}
	for _, name := range []string{"8-29.113.0.203.in-addr.arpa", "8-15.113.0.203.in-addr.arpa", "subnet8.113.0.203.in-addr.arpa"} {
		if err := checkClassless(name, block); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, name := range []string{"113.0.203.in-addr.arpa", "8-29.114.0.203.in-addr.arpa", "a.8-29.113.0.203.in-addr.arpa", "example.com"} {
		if err := checkClassless(name, block); err == nil {
			t.Errorf("%s was taken as the zone of %s", name, block)
		}
	}
	for _, bad := range []string{"203.0.113.9/29", "203.0.113.0/24", "2001:db8::/120", "203.0.113.8", "nonsense"} {
		if _, err := ParseClassless(bad); err == nil {
			t.Errorf("%s was taken as a classless block", bad)
		}
	}
	if _, err := ParseClassless("203.0.113.9/32"); err != nil {
		t.Errorf("a single address: %v", err)
	}
	if got := classlessName(mustAddr("203.0.113.12"), "8-29.113.0.203.in-addr.arpa"); got != "12.8-29.113.0.203.in-addr.arpa" {
		t.Errorf("a PTR record's name in the block's zone: %s", got)
	}
	if a, ok := reverseAddress("12.113.0.203.in-addr.arpa"); !ok || a != mustAddr("203.0.113.12") {
		t.Errorf("the address of a reverse name: %s %v", a, ok)
	}
	if _, ok := reverseAddress("113.0.203.in-addr.arpa"); ok {
		t.Error("a /24's reverse name stands for an address")
	}
}
