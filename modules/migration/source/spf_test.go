package source

import (
	"net/netip"
	"strings"
	"testing"
)

func TestSPFPointedAt(t *testing.T) {
	from := []netip.Addr{netip.MustParseAddr("198.51.100.24"), netip.MustParseAddr("2001:db8::24")}
	both := []netip.Addr{netip.MustParseAddr("203.0.113.80"), netip.MustParseAddr("2001:db8:1::80")}
	v4 := both[:1]
	for _, c := range []struct {
		value string
		to    []netip.Addr
		want  string
		ok    bool
	}{
		{"v=spf1 +a +mx +ip4:198.51.100.24 ~all", both, "v=spf1 +a +mx +ip4:203.0.113.80 ~all", true},
		{"v=spf1 ip4:198.51.100.24/32 IP6:2001:DB8::24 -all", both, "v=spf1 ip4:203.0.113.80 ip6:2001:db8:1::80 -all", true},
		{"v=spf1 ip4:198.51.100.24 ip6:2001:db8::24/128 -all", v4, "v=spf1 ip4:203.0.113.80 -all", true},
		// One new address for two old ones, and one named already.
		{"v=spf1 ip4:203.0.113.80 ip4:198.51.100.24 ?ip4:198.51.100.24 -all", v4, "v=spf1 ip4:203.0.113.80 ?ip4:203.0.113.80 -all", true},
		// Networks, other servers and other records stay.
		{"v=spf1 ip4:198.51.100.0/24 ip4:198.51.100.24/31 ip4:192.0.2.1 -all", both, "v=spf1 ip4:198.51.100.0/24 ip4:198.51.100.24/31 ip4:192.0.2.1 -all", false},
		{"v=spf1 ip6:198.51.100.24 ip4:2001:db8::24 -all", both, "v=spf1 ip6:198.51.100.24 ip4:2001:db8::24 -all", false},
		{"v=spf10 ip4:198.51.100.24", both, "v=spf10 ip4:198.51.100.24", false},
		{"google-site-verification=ip4:198.51.100.24", both, "google-site-verification=ip4:198.51.100.24", false},
		{"", both, "", false},
	} {
		got, ok := SPFPointedAt(c.value, from, c.to)
		if got != c.want || ok != c.ok {
			t.Errorf("SPFPointedAt(%q) = %q, %v, want %q, %v", c.value, got, ok, c.want, c.ok)
		}
	}
}

func TestSPFRenamed(t *testing.T) {
	rename := func(n string) string {
		if n == "example.com" || strings.HasSuffix(n, ".example.com") {
			return strings.TrimSuffix(n, "example.com") + "example.org"
		}
		return n
	}
	for _, c := range []struct {
		value, want string
		ok          bool
	}{
		{"v=spf1 include:_spf.example.com a:mail.example.com/24//64 mx:example.com ~all", "v=spf1 include:_spf.example.org a:mail.example.org/24//64 mx:example.org ~all", true},
		{"v=spf1 -exists:%{i}._spf.example.com redirect=example.com exp=explain.example.com", "v=spf1 -exists:%{i}._spf.example.org redirect=example.org exp=explain.example.org", true},
		{"v=spf1 a mx include:example.net ip4:192.0.2.1 -all", "v=spf1 a mx include:example.net ip4:192.0.2.1 -all", false},
		{"v=spf1 include=example.com redirect:example.com", "v=spf1 include=example.com redirect:example.com", false},
		{"include:example.com", "include:example.com", false},
	} {
		got, ok := SPFRenamed(c.value, rename)
		if got != c.want || ok != c.ok {
			t.Errorf("SPFRenamed(%q) = %q, %v, want %q, %v", c.value, got, ok, c.want, c.ok)
		}
	}
}

// The switch's rewrite of a zone on the old server points its SPF policy
// here, however many strings the record is written in.
func TestRewriteZoneSPF(t *testing.T) {
	long := strings.Repeat("include:spf.example.net ", 12)
	data := "@\tIN\tSOA\tns1.old.example. admin.example.com. ( 1 3600 7200 1209600 300 )\n" +
		"@\tIN\tA\t198.51.100.24\n" +
		"@\tIN\tTXT\t\"v=spf1 +a +mx \" \"+ip4:198.51.100.24 ~all\"\n" +
		"long\tIN\tTXT\t\"v=spf1 " + long[:200] + "\" \"" + long[200:] + "ip4:198.51.100.24 -all\"\n" +
		"_dmarc\tIN\tTXT\t\"v=DMARC1; p=none\"\n"
	from := []netip.Addr{netip.MustParseAddr("198.51.100.24")}
	out, err := RewriteZone("example.com", []byte(data), 0, from, []netip.Addr{netip.MustParseAddr("203.0.113.80")}, 0, "20261027")
	if err != nil {
		t.Fatal(err)
	}
	z, err := ParseZone("example.com", out)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, r := range z.Item.Records {
		if r.Type == "TXT" {
			values[r.Name] = r.Value
		}
	}
	if values["example.com"] != "v=spf1 +a +mx +ip4:203.0.113.80 ~all" {
		t.Errorf("the apex's SPF = %q", values["example.com"])
	}
	if want := "v=spf1 " + strings.TrimSpace(long) + " ip4:203.0.113.80 -all"; values["long.example.com"] != want {
		t.Errorf("the long SPF = %q, want %q", values["long.example.com"], want)
	}
	if values["_dmarc.example.com"] != "v=DMARC1; p=none" {
		t.Errorf("another TXT record changed: %q", values["_dmarc.example.com"])
	}
}

func FuzzSPF(f *testing.F) {
	f.Add("v=spf1 +a +mx +ip4:198.51.100.24 ip6:2001:db8::24/128 include:example.com ~all")
	f.Add("v=spf1 ip4:198.51.100.24/32 redirect=example.com")
	from := []netip.Addr{netip.MustParseAddr("198.51.100.24"), netip.MustParseAddr("2001:db8::24")}
	to := []netip.Addr{netip.MustParseAddr("203.0.113.80")}
	f.Fuzz(func(t *testing.T, value string) {
		got, ok := SPFPointedAt(value, from, to)
		if !ok {
			if got != value {
				t.Fatalf("an unchanged policy came back as %q", got)
			}
		} else {
			if !strings.HasPrefix(strings.ToLower(got), "v=spf1") {
				t.Fatalf("a policy lost its version: %q", got)
			}
			for _, term := range strings.Fields(got)[1:] {
				_, rest := qualified(term)
				mech, arg, _ := strings.Cut(rest, ":")
				if a, ok := spfAddress(strings.ToLower(mech), arg); ok && (a == from[0] || a == from[1]) {
					t.Fatalf("%q still names the old server", got)
				}
			}
		}
		if again, ok := SPFRenamed(value, func(n string) string { return n }); ok || again != value {
			t.Fatalf("renaming nothing changed %q to %q", value, again)
		}
	})
}
