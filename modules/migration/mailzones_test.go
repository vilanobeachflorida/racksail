package migration

import (
	"context"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/dns"
	"github.com/vilanobeachflorida/racksail/modules/mail"
	"github.com/vilanobeachflorida/racksail/modules/migration/cwp"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

// A CWP account's zone and its mail domain come over together to the DNS
// and mail modules themselves. The zone keeps the mail module's policies
// for the domain and not the old server's beside them: one MX set, one
// SPF policy and one DMARC policy, and the zone's checks find neither a
// second SPF policy nor a record set whose TTLs differ.
func TestMigratedZonesKeepTheMailModulesPolicies(t *testing.T) {
	ctx := context.Background()
	shared := netip.MustParseAddr("203.0.113.10")
	addrs := capabilitiestest.NewAddresses(capabilities.NetworkAddress{ID: "addr_shared", IP: shared, Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared})
	f := newFlowWith(t, "192.0.2.112", fixtures.CWP(), cwp.Queries,
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall()), capabilities.Addresses.Provide(addrs)),
		dns.New(), mail.New())
	f.TurnOn(t, "dns")
	id := f.create(t, CutoverSettings{})
	f.act(t, id, ActionScan, nil)
	f.act(t, id, ActionSync, nil)
	f.importAll(t, id, "acme")

	zone := func() (*store.Object[dns.ZoneSpec, dns.ZoneStatus], []*store.Object[dns.RecordSpec, dns.RecordStatus]) {
		t.Helper()
		zones, _, err := dns.Zone.List(ctx, f.Store, store.Query{Kind: dns.Zone.Name(), Limit: store.MaxLimit})
		if err != nil {
			t.Fatal(err)
		}
		for _, z := range zones {
			if z.Spec.Name != "example.com" || z.Deleted() {
				continue
			}
			list, _, err := dns.Record.List(ctx, f.Store, store.Query{Kind: dns.Record.Name(), Scopes: []store.Scope{z.Scope}, Limit: store.MaxLimit})
			if err != nil {
				t.Fatal(err)
			}
			var recs []*store.Object[dns.RecordSpec, dns.RecordStatus]
			for _, r := range list {
				if r.Spec.Zone == z.ID && !r.Deleted() {
					recs = append(recs, r)
				}
			}
			return z, recs
		}
		return nil, nil
	}
	// fromMail reports whether the mail module keeps a record for the
	// domain.
	fromMail := func(r *store.Object[dns.RecordSpec, dns.RecordStatus]) bool {
		t.Helper()
		domains, _, err := mail.Domain.List(ctx, f.Store, store.Query{Kind: mail.Domain.Name(), Limit: store.MaxLimit})
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range domains {
			if d.Spec.Name == "example.com" && r.Labels[capabilities.OwnerLabel] == string(d.ID) {
				return true
			}
		}
		return false
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		z, recs := zone()
		mx := 0
		for _, r := range recs {
			if r.Spec.Name == "@" && r.Spec.Type == dns.TypeMX && fromMail(r) {
				mx++
			}
		}
		if z != nil && mx > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the zone %v doesn't have the mail module's records: %d records", z != nil, len(recs))
		}
		time.Sleep(10 * time.Millisecond)
	}

	z, recs := zone()
	var mx, spf, dmarc []string
	var list []dns.LintRecord
	for _, r := range recs {
		list = append(list, dns.LintRecord{Key: string(r.ID), Name: r.Spec.Name, Type: r.Spec.Type, TTL: r.Spec.TTL, Value: r.Spec.Value})
		who := "the old server's"
		if fromMail(r) {
			who = "the mail module's"
		}
		switch {
		case r.Spec.Name == "@" && r.Spec.Type == dns.TypeMX:
			mx = append(mx, who+" "+r.Spec.Value)
		case r.Spec.Name == "@" && r.Spec.Type == dns.TypeTXT && strings.HasPrefix(r.Spec.Value, "v=spf1"):
			spf = append(spf, who+" "+r.Spec.Value)
		case r.Spec.Name == "_dmarc" && r.Spec.Type == dns.TypeTXT:
			dmarc = append(dmarc, who+" "+r.Spec.Value)
		}
		if r.Spec.Type == dns.TypeA && r.Spec.Value != shared.String() {
			t.Errorf("%s A leads elsewhere than here: %s", r.Spec.Name, r.Spec.Value)
		}
	}
	for what, got := range map[string][]string{"MX records": mx, "SPF policies": spf, "DMARC policies": dmarc} {
		if len(got) != 1 || !strings.HasPrefix(got[0], "the mail module's ") {
			t.Errorf("the zone's %s: %q", what, got)
		}
	}
	for _, finding := range dns.Lint(dns.LintZone{Name: z.Spec.Name, TTL: z.Spec.TTL, Nameservers: z.Status.Nameservers}, list) {
		if finding.Code == "spf_multiple" || finding.Code == "ttl_mismatch" || finding.Severity == dns.SeverityError {
			t.Errorf("the zone's checks found %s at %s: %s", finding.Code, finding.Name, finding.Message)
		}
	}
}
