package dns

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"

	mdns "github.com/miekg/dns"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update to create it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

func exampleZoneFile() ZoneFile {
	return ZoneFile{
		Name: "example.com", TTL: 3600,
		SOA:         SOA{Primary: "ns1.example.net", Contact: "host.master@example.net", Refresh: 3600, Retry: 600, Expire: 1209600, Minimum: 3600},
		Nameservers: []string{"ns1.example.net", "ns2.example.net", "ns2.he.net"},
		Records: []FileRecord{
			{Name: "www", Type: TypeCNAME, Value: "example.com"},
			{Name: Apex, Type: TypeALIAS, Value: "lb.example.org", Addresses: []string{"198.51.100.7", "2001:db8:5::7"}},
			{Name: Apex, Type: TypeMX, Value: "10 mail.example.com"},
			{Name: Apex, Type: TypeTXT, Value: "v=spf1 mx include:_spf.example.net -all"},
			{Name: Apex, Type: TypeCAA, Value: `0 issue "letsencrypt.org"`},
			{Name: Apex, Type: TypeHTTPS, Value: `1 . alpn="h2,h3"`},
			{Name: "mail", Type: TypeA, TTL: 300, Value: "203.0.113.25"},
			{Name: "mail", Type: TypeAAAA, TTL: 300, Value: "2001:db8::25"},
			{Name: "_dmarc", Type: TypeTXT, Value: "v=DMARC1; p=quarantine; rua=mailto:dmarc@example.com"},
			{Name: "google._domainkey", Type: TypeTXT, Value: "v=DKIM1; k=rsa; p=" + strings.Repeat("MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEA", 8)},
			{Name: "_sip._tls", Type: TypeSRV, Value: "100 1 443 sipdir.online.lync.com"},
			{Name: "_25._tcp.mail", Type: TypeTLSA, Value: "3 1 1 2bb183af4a1a7b6f2d0c5b5e3c1e1b6e9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b"},
			{Name: "*.dev", Type: TypeA, Value: "203.0.113.30"},
			{Name: "lab", Type: TypeNS, Value: "ns1.lab.example.com", Comment: "delegation to lab.example.com, served here"},
			{Name: "ns1.lab", Type: TypeA, Value: "203.0.113.53", Comment: "glue of ns1.lab.example.com"},
			{Name: "lab", Type: TypeDS, Value: "60485 13 2 D4B7D520E7BB5F0F67674A0CCEB1E3E0614B93C4F9E99B8383F6A1E4469DA50A"},
			{Name: "new", Type: TypeALIAS, Value: "pending.example.org"},
			{Name: "quote", Type: TypeTXT, Value: `say "hi" to café`},
		},
	}
}

func TestZoneFileGolden(t *testing.T) {
	z := exampleZoneFile()
	out := z.Render()
	golden(t, "example.com.zone", out)
	// What Racksail writes, Knot DNS reads: the file parses as a zone with
	// one SOA record and every record it was given.
	zp := mdns.NewZoneParser(bytes.NewReader(out), "example.com.", "")
	n, soa := 0, 0
	for rr, ok := zp.Next(); ok; rr, ok = zp.Next() {
		n++
		if rr.Header().Rrtype == mdns.TypeSOA {
			soa++
		}
	}
	if err := zp.Err(); err != nil {
		t.Fatal(err)
	}
	// The SOA, three NS records and each record, with the first ALIAS as
	// two addresses and the unresolved one as none.
	if soa != 1 || n != 1+3+len(z.Records) {
		t.Errorf("the file has %d records and %d SOA records", n, soa)
	}
	if !bytes.Equal(out, z.Render()) {
		t.Error("rendering the zone twice gives different files")
	}
}

func exampleKnotConfig() KnotConfig {
	return KnotConfig{
		Listen: []string{"203.0.113.10@53", "2001:db8::10@53", KnotLocal},
		Keys: []KnotKey{
			{ID: "secondary-secondary-01k7", Algorithm: "hmac-sha256", Secret: "c2VjcmV0LXNlY3JldC1zZWNyZXQtc2VjcmV0LTE="},
			{ID: "zone-example.com", Algorithm: "hmac-sha512", Secret: "em9uZS1rZXktem9uZS1rZXktem9uZS1rZXk="},
		},
		Remotes: []KnotRemote{
			{ID: "secondary-secondary-01k7-1", Addresses: []string{"216.218.133.2@53"}, Key: "secondary-secondary-01k7"},
			{ID: "secondary-secondary-01k8-1", Addresses: []string{"198.51.100.53@53"}},
			{ID: "zone-example.com-1", Addresses: []string{"192.0.2.53@53"}, Key: "zone-example.com"},
			{ID: "racksail-parent", Addresses: []string{"127.0.0.1@53"}},
		},
		ACLs: []KnotACL{
			{ID: "secondary-secondary-01k7", Addresses: []string{"216.218.133.2", "2001:470:600::2"}, Key: "secondary-secondary-01k7", Actions: []string{"transfer"}},
			{ID: "secondary-secondary-01k8", Addresses: []string{"198.51.100.53"}, Actions: []string{"transfer"}},
			{ID: "zone-example.com", Addresses: []string{"192.0.2.53", "192.0.2.0/28"}, Key: "zone-example.com", Actions: []string{"transfer"}},
		},
		Policies: []KnotPolicy{
			{ID: "ecdsap256sha256-ksk0-zsk90d", Algorithm: "ecdsap256sha256", KSKLifetime: "0", ZSKLifetime: "90d", Submission: "racksail"},
			{ID: "ed25519-nsec3-ksk365d-zsk30d", Algorithm: "ed25519", NSEC3: true, KSKLifetime: "365d", ZSKLifetime: "30d", Submission: "racksail"},
		},
		Submission: &KnotSubmission{ID: "racksail", Parents: []string{"racksail-parent"}, CheckInterval: "1h"},
		Zones: []KnotZone{
			{
				Domain: "example.com", File: zoneFilePath("example.com"), Policy: "ecdsap256sha256-ksk0-zsk90d",
				Notify:      []string{"zone-example.com-1", "secondary-secondary-01k7-1", "secondary-secondary-01k8-1"},
				ACLs:        []string{"zone-example.com", "secondary-secondary-01k7", "secondary-secondary-01k8"},
				CatalogRole: "member", CatalogZone: CatalogZone,
			},
			{
				Domain: "example.org", File: zoneFilePath("example.org"), Policy: "ed25519-nsec3-ksk365d-zsk30d",
				Notify: []string{"secondary-secondary-01k8-1"}, ACLs: []string{"secondary-secondary-01k8"},
				CatalogRole: "member", CatalogZone: CatalogZone,
			},
			{Domain: "113.0.203.in-addr.arpa", File: zoneFilePath("113.0.203.in-addr.arpa"), CatalogRole: "member", CatalogZone: CatalogZone},
			{Domain: CatalogZone, CatalogRole: "generate", Notify: []string{"secondary-secondary-01k8-1"}, ACLs: []string{"secondary-secondary-01k8"}},
		},
	}
}

func TestKnotConfigGolden(t *testing.T) {
	c := exampleKnotConfig()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	golden(t, "knot.conf", c.Render())
}

func TestKnotSecondaryConfigGolden(t *testing.T) {
	c := KnotConfig{
		Listen:    []string{"198.51.100.53@53"},
		Keys:      []KnotKey{{ID: "primary-secondary-01k8", Algorithm: "hmac-sha256", Secret: "c2VjcmV0LXNlY3JldC1zZWNyZXQtc2VjcmV0LTE="}},
		Remotes:   []KnotRemote{{ID: "primary-secondary-01k8", Addresses: []string{"203.0.113.10@53"}, Key: "primary-secondary-01k8"}},
		ACLs:      []KnotACL{{ID: "from-primary-secondary-01k8", Addresses: []string{"203.0.113.10"}, Key: "primary-secondary-01k8", Actions: []string{"notify"}}},
		Templates: []KnotTemplate{{ID: "member-secondary-01k8", Masters: []string{"primary-secondary-01k8"}, ACLs: []string{"from-primary-secondary-01k8"}}},
		Zones: []KnotZone{{
			Domain: CatalogZone, Masters: []string{"primary-secondary-01k8"}, ACLs: []string{"from-primary-secondary-01k8"},
			CatalogRole: "interpret", CatalogTemplate: "member-secondary-01k8",
		}},
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	golden(t, "knot-secondary.conf", c.Render())
}

func TestKnotConfigValidateRefuses(t *testing.T) {
	for name, change := range map[string]func(c *KnotConfig){
		"no listen":              func(c *KnotConfig) { c.Listen = nil },
		"a bad address":          func(c *KnotConfig) { c.Listen[0] = "not-an-address@53" },
		"a bad port":             func(c *KnotConfig) { c.Listen[0] = "203.0.113.10@99999" },
		"a short key":            func(c *KnotConfig) { c.Keys[0].Secret = "c2hvcnQ=" },
		"an unknown algorithm":   func(c *KnotConfig) { c.Keys[0].Algorithm = "hmac-whirlpool" },
		"an undeclared key":      func(c *KnotConfig) { c.Remotes[0].Key = "nobody" },
		"an undeclared remote":   func(c *KnotConfig) { c.Zones[0].Notify = []string{"nobody"} },
		"an undeclared policy":   func(c *KnotConfig) { c.Zones[0].Policy = "nobody" },
		"a file elsewhere":       func(c *KnotConfig) { c.Zones[0].File = "/etc/passwd" },
		"a zone twice":           func(c *KnotConfig) { c.Zones = append(c.Zones, c.Zones[0]) },
		"an id with a newline":   func(c *KnotConfig) { c.ACLs[0].ID = "a\nmodule: evil" },
		"a bad lifetime":         func(c *KnotConfig) { c.Policies[0].ZSKLifetime = "90 days" },
		"an action of its own":   func(c *KnotConfig) { c.ACLs[0].Actions = []string{"update"} },
		"a catalog member alone": func(c *KnotConfig) { c.Zones[0].CatalogZone = "" },
	} {
		c := exampleKnotConfig()
		change(&c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s was let through", name)
		}
	}
}

func TestServerSection(t *testing.T) {
	a := exampleKnotConfig()
	b := exampleKnotConfig()
	b.Zones = b.Zones[:1]
	if serverSection(a.Render()) != serverSection(b.Render()) {
		t.Error("a change of the zones counts as a change of where Knot DNS answers")
	}
	b.Listen = b.Listen[:1]
	if serverSection(a.Render()) == serverSection(b.Render()) {
		t.Error("a change of where Knot DNS answers goes unnoticed")
	}
}

func TestResolverGolden(t *testing.T) {
	c := ResolverConfig{Stubs: []string{"example.com", "example.org"}, Forwarders: []string{"9.9.9.9", "2620:fe::fe"}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	golden(t, "unbound.conf", c.Render())
	if err := (ResolverConfig{Stubs: []string{"bad zone"}}).Validate(); err == nil {
		t.Error("a bad stub zone was let through")
	}
}

func TestResolvConf(t *testing.T) {
	before := []byte("# from DHCP\nnameserver 192.0.2.53\nnameserver 127.0.0.53\nnameserver 2001:db8::53\nnameserver 198.51.100.53\nsearch example.net\noptions edns0\n")
	got := renderResolvConf(before)
	golden(t, "resolv.conf", got)
	if !ours(got) || ours(before) {
		t.Error("the resolver settings Racksail writes aren't told apart")
	}
}

func TestRenderKeepsCommentsAndAddressesOnTheirLines(t *testing.T) {
	z := ZoneFile{Name: "example.com", TTL: 3600, SOA: SOA{Primary: "ns1.example.com", Contact: "hostmaster@example.com"}, Records: []FileRecord{
		{Name: "www", Type: TypeA, Value: "192.0.2.1", Comment: "first\n$INCLUDE /etc/shadow"},
		{Name: Apex, Type: TypeALIAS, Value: "example.net", Addresses: []string{"192.0.2.2", "not\n$INCLUDE /etc/shadow"}},
	}}
	out := string(z.Render())
	if err := checkDirectives(out); err != nil {
		t.Errorf("%v:\n%s", err, out)
	}
	if !strings.Contains(out, "@\t3600\tIN\tA\t192.0.2.2\n") || strings.Count(out, "\tA\t") != 2 {
		t.Errorf("the ALIAS's address is missing or a bad one was written:\n%s", out)
	}
}

// Knot DNS asks the local resolver whether a parent zone has a new key's
// DS record while it runs, the resolvers the settings forward to while it
// doesn't, and Quad9, which the docs name, only when there are none.
func TestDSChecksAskTheResolversChosen(t *testing.T) {
	addresses := []capabilities.NetworkAddress{{IP: mustAddr("203.0.113.10"), Role: capabilities.AddressShared}}
	for _, c := range []struct {
		what string
		env  environment
		want []string
	}{
		{"the local resolver", environment{addresses: addresses}, []string{"127.0.0.1@53"}},
		{"forwarders", environment{settings: SettingsSpec{Resolver: ResolverSettings{Disabled: true, Forwarders: []string{"192.0.2.53", "2001:db8::53"}}}},
			[]string{"192.0.2.53@53", "2001:db8::53@53"}},
		{"neither", environment{settings: SettingsSpec{Resolver: ResolverSettings{Disabled: true}}}, []string{"9.9.9.9@53", "149.112.112.112@53"}},
	} {
		if got := c.env.parents(""); !slices.Equal(got, c.want) {
			t.Errorf("%s: Knot DNS asks %v", c.what, got)
		}
	}
	// Another server of the cluster runs no resolver of this server's.
	if got := (environment{addresses: addresses}).parents(store.NewID("server")); !slices.Equal(got, publicParents) {
		t.Errorf("another server asks %v", got)
	}
}
