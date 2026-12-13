package all

import (
	"context"
	"net/netip"
	"slices"
	"strings"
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
	"github.com/vilanobeachflorida/racksail/modules/mail"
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

// A mail domain made before the zone that serves it gets its records once
// the zone is created: where its mail goes, who may send it, its DKIM key
// and its DMARC policy, one of each, which the zone's checks find nothing
// wrong with.
func TestMailDomainsGetRecordsInAZoneCreatedAfterThem(t *testing.T) {
	ctx := context.Background()
	shared := netip.MustParseAddr("203.0.113.10")
	addrs := capabilitiestest.NewAddresses(capabilities.NetworkAddress{ID: "addr_shared", IP: shared, Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared})
	e := modulestest.New(t, modulestest.Options{},
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall()), capabilities.Addresses.Provide(addrs)),
		modulestest.StandIn("web"), dns.New(), mail.New())
	running(t, e)
	e.TurnOn(t, "dns")
	e.TurnOn(t, "mail")
	scope := e.Account(t)
	domain := store.NewID(mail.Domain.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: mail.Domain.Name(), ID: domain, Scope: scope, Spec: modulestest.JSON(t, mail.DomainSpec{Name: "example.com"}),
	}}})
	e.Settle(t)
	records := func() []*store.Object[dns.RecordSpec, dns.RecordStatus] {
		t.Helper()
		list, _, err := dns.Record.List(ctx, e.Store, store.Query{Kind: dns.Record.Name(), Scopes: []store.Scope{scope}, Limit: store.MaxLimit})
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(list, func(r *store.Object[dns.RecordSpec, dns.RecordStatus]) bool { return r.Deleted() })
	}
	mine := func() []string {
		var out []string
		for _, r := range records() {
			if r.Labels[capabilities.OwnerLabel] == string(domain) {
				out = append(out, r.Spec.Name+" "+string(r.Spec.Type))
			}
		}
		slices.Sort(out)
		return out
	}
	if got := records(); len(got) != 0 {
		t.Fatalf("records before the zone: %d", len(got))
	}

	zone := store.NewID("zone")
	e.MustApply(t, changeset.Request{Title: "Create the zone example.com", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: dns.Zone.Name(), ID: zone, Scope: scope, Spec: modulestest.JSON(t, dns.ZoneSpec{Name: "example.com"}),
	}}})
	until(t, "the mail domain's records in the new zone", func() bool {
		return slices.Contains(mine(), "@ MX")
	})
	got := mine()
	for _, want := range []string{"@ MX", "@ TXT", "_dmarc TXT", "rs1._domainkey TXT"} {
		if !slices.Contains(got, want) {
			t.Errorf("the mail domain's records lack %q: %q", want, got)
		}
	}
	var spf, dmarc, mx int
	var list []dns.LintRecord
	for _, r := range records() {
		list = append(list, dns.LintRecord{Key: string(r.ID), Name: r.Spec.Name, Type: r.Spec.Type, TTL: r.Spec.TTL, Value: r.Spec.Value})
		switch {
		case r.Spec.Name == "@" && r.Spec.Type == dns.TypeMX:
			mx++
		case r.Spec.Name == "@" && r.Spec.Type == dns.TypeTXT && strings.HasPrefix(r.Spec.Value, "v=spf1"):
			spf++
		case r.Spec.Name == "_dmarc" && r.Spec.Type == dns.TypeTXT:
			dmarc++
		}
	}
	if mx != 1 || spf != 1 || dmarc != 1 {
		t.Errorf("the zone has %d MX records, %d SPF policies and %d DMARC policies", mx, spf, dmarc)
	}
	z, err := dns.Zone.Get(ctx, e.Store, zone)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range dns.Lint(dns.LintZone{Name: z.Spec.Name, TTL: z.Status.TTL, Nameservers: z.Status.Nameservers}, list) {
		if f.Code == "spf_multiple" || f.Code == "ttl_mismatch" || f.Severity == dns.SeverityError {
			t.Errorf("the zone's checks found %s at %s: %s", f.Code, f.Name, f.Message)
		}
	}
}

// unheardZone makes a zone no event tells the modules of, as one created
// while the panel restarted would be to them.
func unheardZone(t *testing.T, e *modulestest.Env, scope store.Scope, name string) {
	t.Helper()
	ctx := context.Background()
	res, err := dns.Zone.Encode(&store.Object[dns.ZoneSpec, dns.ZoneStatus]{
		Meta: store.Meta{ID: store.NewID("zone"), Kind: dns.Zone.Name(), Scope: scope}, Spec: dns.ZoneSpec{Name: name},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error { return tx.Create(ctx, res) }); err != nil {
		t.Fatal(err)
	}
}

// A zone whose creation the web module didn't hear of still gets the
// records of the sites whose names it serves, each as it is reconciled,
// and verifies their domains; another account's site with a name in it
// gets none, and reconciling again adds nothing more.
func TestSitesGetRecordsInAZoneTheyDidntHearOf(t *testing.T) {
	ctx := context.Background()
	shared := netip.MustParseAddr("203.0.113.10")
	addrs := capabilitiestest.NewAddresses(capabilities.NetworkAddress{ID: "addr_shared", IP: shared, Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared})
	e := modulestest.New(t, modulestest.Options{},
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall()), capabilities.Addresses.Provide(addrs)),
		dns.New(), web.New())
	running(t, e)
	e.TurnOn(t, "dns")
	e.TurnOn(t, "web")
	sites := map[string]store.ID{}
	var ours store.Scope
	for i, name := range []string{"shop", "blog"} {
		scope := e.Account(t)
		if i == 0 {
			ours = scope
		}
		acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
		if err != nil {
			t.Fatal(err)
		}
		steps, err := account.Steps(acct.Spec, system.AccountUIDMin+1+i)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := agent.Execute(ctx, e.Agent, steps, agent.CallOptions{}, nil); err != nil {
			t.Fatal(err)
		}
		sites[name] = store.NewID(web.Site.Info().Prefix)
		e.MustApply(t, changeset.Request{Title: "Create " + name, Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: web.Site.Name(), ID: sites[name], Scope: scope,
			Spec: modulestest.JSON(t, web.SiteSpec{Name: name, Stack: web.StackStatic, Domains: []web.SiteDomain{{Name: name + ".example.com"}}}),
		}}})
	}
	e.Settle(t)
	kept := func(owner store.ID) []string {
		t.Helper()
		list, _, err := dns.Record.List(ctx, e.Store, store.Query{Kind: dns.Record.Name(), Labels: map[string]string{capabilities.OwnerLabel: string(owner)}, Limit: store.MaxLimit})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range list {
			if !r.Deleted() {
				out = append(out, r.Spec.Name+" "+string(r.Spec.Type)+" "+r.Spec.Value)
			}
		}
		return out
	}

	unheardZone(t, e, ours, "example.com")
	for range 2 {
		for _, id := range sites {
			if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
				t.Fatalf("reconciling %s: %v", id, err)
			}
		}
	}
	if got := kept(sites["shop"]); !slices.Equal(got, []string{"shop A " + shared.String()}) {
		t.Errorf("the shop's records in the zone: %q", got)
	}
	if got := kept(sites["blog"]); len(got) != 0 {
		t.Errorf("the other account's blog got %q", got)
	}
	obj, err := web.Site.Get(ctx, e.Store, sites["shop"])
	if err != nil {
		t.Fatal(err)
	}
	if d := obj.Status.Domains[0]; !d.Verified || d.Method != "zone" || !d.Pointing {
		t.Errorf("the shop's domain: %+v", d)
	}
}

// A zone whose creation the mail module didn't hear of still gets a mail
// domain's records as the domain is reconciled, and the mail hostname's
// as the mail server is, once each.
func TestMailDomainsGetRecordsInAZoneTheyDidntHearOf(t *testing.T) {
	ctx := context.Background()
	shared := netip.MustParseAddr("203.0.113.10")
	addrs := capabilitiestest.NewAddresses(capabilities.NetworkAddress{ID: "addr_shared", IP: shared, Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared})
	e := modulestest.New(t, modulestest.Options{},
		modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall()), capabilities.Addresses.Provide(addrs)),
		modulestest.StandIn("web"), dns.New(), mail.New())
	running(t, e)
	e.TurnOn(t, "dns")
	e.TurnOn(t, "mail")
	scope := e.Account(t)
	domain := store.NewID(mail.Domain.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: mail.Domain.Name(), ID: domain, Scope: scope, Spec: modulestest.JSON(t, mail.DomainSpec{Name: "example.com"}),
	}}})
	e.Settle(t)
	servers, _, err := mail.Server.List(ctx, e.Store, store.Query{Kind: mail.Server.Name(), Limit: 1})
	if err != nil || len(servers) != 1 {
		t.Fatalf("the mail server: %d, %v", len(servers), err)
	}
	srv := servers[0]
	srv.Spec.Hostname = "mail.example.com"
	e.MustApply(t, changeset.Request{Title: "Name the mail server", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: mail.Server.Name(), ID: srv.ID, Scope: srv.Scope, Spec: modulestest.JSON(t, srv.Spec), Labels: srv.Labels,
	}}})
	e.Settle(t)
	counted := func(owner store.ID) map[string]int {
		t.Helper()
		list, _, err := dns.Record.List(ctx, e.Store, store.Query{Kind: dns.Record.Name(), Labels: map[string]string{capabilities.OwnerLabel: string(owner)}, Limit: store.MaxLimit})
		if err != nil {
			t.Fatal(err)
		}
		count := map[string]int{}
		for _, r := range list {
			if !r.Deleted() {
				count[r.Spec.Name+" "+string(r.Spec.Type)]++
			}
		}
		return count
	}
	if got := counted(srv.ID); len(got) != 0 {
		t.Fatalf("the mail hostname's records before the zone: %v", got)
	}

	unheardZone(t, e, scope, "example.com")
	for range 2 {
		for _, id := range []store.ID{domain, srv.ID} {
			if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
				t.Fatalf("reconciling %s: %v", id, err)
			}
		}
	}
	count := counted(domain)
	for _, want := range []string{"@ MX", "_dmarc TXT", "rs1._domainkey TXT"} {
		if count[want] != 1 {
			t.Errorf("the mail domain has %d %s records: %v", count[want], want, count)
		}
	}
	if count["@ TXT"] == 0 {
		t.Errorf("the mail domain has no SPF record: %v", count)
	}
	if got := counted(srv.ID); got["mail A"] != 1 || got["*._report._dmarc.mail TXT"] != 1 {
		t.Errorf("the mail hostname's records: %v", got)
	}
}
