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
	got := show(pointedHere(z, reached, []netip.Addr{netip.MustParseAddr("203.0.113.80"), netip.MustParseAddr("2001:db8:1::80")}))
	want := []string{
		"elsewhere.example.com A 203.0.113.5 300",
		"example.com A 203.0.113.80 300",
		"example.com AAAA 2001:db8:1::80 300",
		"example.com MX 10 mail.example.com 300",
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
	got = show(pointedHere(z, nil, []netip.Addr{netip.MustParseAddr("203.0.113.80")}))
	for _, r := range got {
		if strings.Contains(r, "AAAA") || strings.Contains(r, "198.51.100.24") {
			t.Errorf("a record still leads to the old server: %s", r)
		}
	}
	if !slices.Contains(got, "panel.example.com A 192.0.2.10 300") {
		t.Errorf("a record of an address that isn't the old server's changed: %q", got)
	}
	if len(z.Records) != 8 || z.Records[0].Value != "198.51.100.24" {
		t.Errorf("the zone it was given changed: %+v", z.Records)
	}
}
