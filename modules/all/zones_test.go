package all

import (
	"context"
	"net/netip"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/dns"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// The event a zone's creation publishes is the one consumers follow.
func TestZoneCreatedIsTheDNSModulesEvent(t *testing.T) {
	if capabilities.DNSZoneCreated != dns.Zone.Name()+".created" {
		t.Errorf("consumers follow %q", capabilities.DNSZoneCreated)
	}
}

// A site made before the zone that serves its names gets its records once
// the zone is created, beside those the zone starts with, and its domains
// are verified by the zone and point here. The www name the zone's own
// records send to the bare domain stays as it is.
func TestSitesGetRecordsInAZoneCreatedAfterThem(t *testing.T) {
	ctx := context.Background()
	shared := netip.MustParseAddr("203.0.113.10")
	addrs := capabilitiestest.NewAddresses(capabilities.NetworkAddress{ID: "addr_shared", IP: shared, Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared})
	e := modulestest.New(t, modulestest.Options{},
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall()), capabilities.Addresses.Provide(addrs)),
		dns.New(), web.New())
	running(t, e)
	e.TurnOn(t, "dns")
	e.TurnOn(t, "web")
	scope := e.Account(t)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := account.Steps(acct.Spec, system.AccountUIDMin+1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Execute(ctx, e.Agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	site := store.NewID(web.Site.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Create shop", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: web.Site.Name(), ID: site, Scope: scope,
		Spec: modulestest.JSON(t, web.SiteSpec{Name: "shop", Stack: web.StackStatic, Domains: []web.SiteDomain{{Name: "example.com"}, {Name: "shop.example.com"}}}),
	}}})
	e.Settle(t)
	records := func() []string {
		t.Helper()
		list, _, err := dns.Record.List(ctx, e.Store, store.Query{Kind: dns.Record.Name(), Scopes: []store.Scope{scope}, Limit: store.MaxLimit})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range list {
			if r.Deleted() {
				continue
			}
			who := "zone"
			if r.Labels[capabilities.OwnerLabel] == string(site) {
				who = "site"
			}
			out = append(out, who+" "+r.Spec.Name+" "+string(r.Spec.Type)+" "+r.Spec.Value)
		}
		slices.Sort(out)
		return out
	}
	if got := records(); len(got) != 0 {
		t.Fatalf("records before the zone: %q", got)
	}

	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: dns.Zone.Name(), ID: store.NewID("zone"), Scope: scope,
		Spec: modulestest.JSON(t, dns.ZoneSpec{Name: "example.com"}),
	}}})
	until(t, "the site's records in the new zone", func() bool {
		return slices.Contains(records(), "site shop A "+shared.String())
	})
	got := records()
	for _, want := range []string{"zone @ A " + shared.String(), "zone www CNAME example.com", "site shop A " + shared.String()} {
		if !slices.Contains(got, want) {
			t.Errorf("the zone's records lack %q: %q", want, got)
		}
	}
	for _, r := range got {
		if r == "site www A "+shared.String() || r == "site @ A "+shared.String() {
			t.Errorf("the site has %q beside what the zone starts with: %q", r, got)
		}
	}
	until(t, "the site's domains verified by the zone", func() bool {
		obj, err := web.Site.Get(ctx, e.Store, site)
		if err != nil || len(obj.Status.Domains) != 2 {
			return false
		}
		for _, d := range obj.Status.Domains {
			if !d.Verified || d.Method != "zone" || !d.Pointing {
				return false
			}
		}
		return true
	})
}
