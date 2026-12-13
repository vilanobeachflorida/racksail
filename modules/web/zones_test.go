package web

import (
	"context"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// domainsByName indexes a site's domains by name.
func domainsByName(s *store.Object[SiteSpec, SiteStatus]) map[string]DomainStatus {
	out := map[string]DomainStatus{}
	for _, d := range s.Status.Domains {
		out[d.Name] = d
	}
	return out
}

// worldChecker is the world's DNS for names outside the zones the DNS
// fake serves: point answers with the addresses it has for a name, and
// keeps the names it was asked about.
type worldChecker struct {
	fakeChecker
	names map[string][]string
	asked *[]string
}

func (c worldChecker) point(_ context.Context, domain string, own []netip.Addr, ds *DomainStatus) {
	*c.asked = append(*c.asked, domain)
	pointedAt(ds, own, c.names[domain])
}

// A domain in a zone of the account's here points wherever the zone's
// records send it, which the site's reconcile reads from the zone itself:
// here when the site's own records are there, or a CNAME leads to them,
// or to a name a wildcard covers that answers with them, and nowhere when
// that wildcard isn't the closest name's. A CNAME to a name outside the
// zones here points where the world's DNS says that name does, which is
// all it is asked about. A name in a zone of someone else's isn't
// verified by it.
func TestZoneDomainsPointWhereTheirRecordsSay(t *testing.T) {
	e := newTestEnvZones(t, []string{"example.org"})
	var asked []string
	e.mod.checker = worldChecker{names: map[string][]string{
		"shops.example.net":           {"198.51.100.7"},
		"server1.hosting.example.net": {serverIP.String()},
	}, asked: &asked}
	e.dns.AddZone("example.com", e.scope)
	for _, r := range []capabilities.DNSRecord{
		{Name: "away.example.com", Type: capabilities.DNSCNAME, Value: "shops.example.net"},
		{Name: "alias.example.com", Type: capabilities.DNSCNAME, Value: "shop.example.com"},
		{Name: "host.example.com", Type: capabilities.DNSCNAME, Value: "server1.hosting.example.net"},
		{Name: "*.example.com", Type: capabilities.DNSA, Value: "198.51.100.9"},
		{Name: "*.apps.example.com", Type: capabilities.DNSA, Value: serverIP.String()},
		{Name: "wild.example.com", Type: capabilities.DNSCNAME, Value: "x.apps.example.com"},
		{Name: "y.empty.example.com", Type: capabilities.DNSTXT, Value: "kept"},
		{Name: "gone.example.com", Type: capabilities.DNSCNAME, Value: "x.empty.example.com"},
	} {
		e.dns.AddRecord(r)
	}
	s := e.create(t, SiteSpec{Name: "shop", WWW: WWWOff, Stack: StackStatic, Domains: []SiteDomain{
		{Name: "shop.example.com"}, {Name: "away.example.com"}, {Name: "alias.example.com"}, {Name: "host.example.com"},
		{Name: "wild.example.com"}, {Name: "gone.example.com"}, {Name: "shop.example.org"},
	}}, nil)
	ds := domainsByName(s)
	here := []string{serverIP.String()}
	if d := ds["shop.example.com"]; !d.Verified || d.Method != "zone" || !d.Pointing || !slices.Equal(d.Addresses, here) || d.CheckedAt == nil {
		t.Errorf("a domain the site's own records point here: %+v", d)
	}
	if d := ds["alias.example.com"]; !d.Verified || !d.Pointing || !slices.Equal(d.Addresses, here) {
		t.Errorf("a domain a CNAME leads here: %+v", d)
	}
	if d := ds["wild.example.com"]; !d.Verified || !d.Pointing || !slices.Equal(d.Addresses, here) {
		t.Errorf("a domain a CNAME leads to a wildcard's name: %+v", d)
	}
	if d := ds["gone.example.com"]; !d.Verified || d.Pointing || len(d.Addresses) != 0 {
		t.Errorf("a domain a CNAME leads to a name the closest wildcard doesn't cover: %+v", d)
	}
	if d := ds["host.example.com"]; !d.Verified || d.Method != "zone" || !d.Pointing || !slices.Equal(d.Addresses, here) {
		t.Errorf("a domain a CNAME leads to a host name elsewhere that points here: %+v", d)
	}
	if d := ds["away.example.com"]; !d.Verified || d.Method != "zone" || d.Pointing || !slices.Equal(d.Addresses, []string{"198.51.100.7"}) {
		t.Errorf("a domain a person's CNAME sends elsewhere: %+v", d)
	}
	if d := ds["shop.example.org"]; d.Verified || d.Pointing {
		t.Errorf("a domain in a zone of someone else's: %+v", d)
	}
	for _, name := range asked {
		if name != "shops.example.net" && name != "server1.hosting.example.net" {
			t.Errorf("the world's DNS was asked about %s", name)
		}
	}
}

// movingChecker verifies every domain by its TXT record, and finds it
// pointing wherever at says, as a domain's records move once it is
// verified.
type movingChecker struct {
	at     *string
	points *int
}

func (c movingChecker) verify(ctx context.Context, domain, _ string, own []netip.Addr, ds *DomainStatus) string {
	c.point(ctx, domain, own, ds)
	return "dns"
}

func (c movingChecker) point(_ context.Context, _ string, own []netip.Addr, ds *DomainStatus) {
	*c.points++
	pointedAt(ds, own, []string{*c.at})
}

func (movingChecker) lookup(ctx context.Context, records []capabilities.DNSRecord) []capabilities.DNSRecordCheck {
	return fakeChecker{}.lookup(ctx, records)
}

// Where a verified domain points is checked again now and then, so it
// doesn't keep saying where it pointed when it was verified.
func TestVerifiedDomainsAreCheckedAgainForWhereTheyPoint(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	at, points := "198.51.100.7", 0
	e.mod.checker = movingChecker{at: &at, points: &points}
	s := e.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.org"}}, Stack: StackStatic}, nil)
	d := s.Status.Domains[0]
	if !d.Verified || d.Method != "dns" || d.Pointing || d.CheckedAt == nil {
		t.Fatalf("the domain once verified: %+v", d)
	}
	at = serverIP.String()
	r := &siteReconciler{m: e.mod}
	res, err := e.Store.Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	req := reconcile.Request{Resource: res, Read: e.Store}
	before := points
	soon := r.verifyDomains(ctx, s, req, s.Status.Domains, d.CheckedAt.Add(30*time.Minute), false)
	if soon[0].Pointing || points != before {
		t.Errorf("checked again within the hour: %+v", soon[0])
	}
	later := r.verifyDomains(ctx, s, req, s.Status.Domains, d.CheckedAt.Add(2*time.Hour), false)
	if got := later[0]; !got.Pointing || !slices.Equal(got.Addresses, []string{serverIP.String()}) || !got.Verified || got.Method != "dns" || got.VerifiedAt == nil || !got.VerifiedAt.Equal(*d.VerifiedAt) {
		t.Errorf("checked again after an hour: %+v", got)
	}
}

// A zone domain's records are read at every reconcile, but the name a
// CNAME of it leads to elsewhere is looked up only as often as where a
// verified domain elsewhere points: where it pointed stands for an hour,
// unless the domain is checked at once.
func TestZoneDomainsLookUpNamesElsewhereHourly(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	var asked []string
	world := worldChecker{names: map[string][]string{"shops.example.net": {"198.51.100.7"}}, asked: &asked}
	e.mod.checker = world
	e.dns.AddZone("example.com", e.scope)
	e.dns.AddRecord(capabilities.DNSRecord{Name: "away.example.com", Type: capabilities.DNSCNAME, Value: "shops.example.net"})
	s := e.create(t, SiteSpec{Name: "shop", WWW: WWWOff, Stack: StackStatic, Domains: []SiteDomain{{Name: "away.example.com"}}}, nil)
	d := s.Status.Domains[0]
	away := []string{"198.51.100.7"}
	if !d.Verified || d.Method != "zone" || d.Pointing || !slices.Equal(d.Addresses, away) || d.CheckedAt == nil {
		t.Fatalf("the domain once its zone verified it: %+v", d)
	}
	world.names["shops.example.net"] = []string{serverIP.String()}
	r := &siteReconciler{m: e.mod}
	res, err := e.Store.Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	req := reconcile.Request{Resource: res, Read: e.Store}
	n := len(asked)
	soon := r.verifyDomains(ctx, s, req, s.Status.Domains, d.CheckedAt.Add(30*time.Minute), false)
	if got := soon[0]; len(asked) != n || got.Pointing || !slices.Equal(got.Addresses, away) || !got.CheckedAt.Equal(*d.CheckedAt) {
		t.Errorf("looked up %v again within the hour: %+v", asked[n:], got)
	}
	at := d.CheckedAt.Add(2 * time.Hour)
	later := r.verifyDomains(ctx, s, req, s.Status.Domains, at, false)
	if got := later[0]; len(asked) != n+1 || !got.Pointing || !slices.Equal(got.Addresses, []string{serverIP.String()}) || !got.CheckedAt.Equal(at) {
		t.Errorf("looked up %v after an hour: %+v", asked[n:], got)
	}
	again := r.verifyDomains(ctx, s, req, later, at.Add(time.Minute), false)
	if len(asked) != n+1 || !again[0].CheckedAt.Equal(at) {
		t.Errorf("looked up %v again a minute after: %+v", asked[n:], again[0])
	}
	if r.verifyDomains(ctx, s, req, again, at.Add(2*time.Minute), true); len(asked) != n+2 {
		t.Errorf("checking at once looked up %v", asked[n:])
	}
}

// A zone created after a site whose names it serves gets the site's
// records, which had nowhere to go before, and the site's domain is then
// verified by it and points here. Another account's site with a name in
// the zone gets none.
func TestSitesGetRecordsInAZoneCreatedAfterThem(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	ours := e.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackStatic}, nil)
	if d := ours.Status.Domains[0]; d.Verified || len(e.dns.Owned(ours.ID)) != 0 {
		t.Fatalf("before the zone: %+v with records %+v", d, e.dns.Owned(ours.ID))
	}
	theirScope, _ := e.account(t)
	ourScope := e.scope
	e.scope = theirScope
	theirs := e.create(t, SiteSpec{Name: "blog", Domains: []SiteDomain{{Name: "blog.example.com"}}, Stack: StackStatic}, nil)
	e.scope = ourScope

	e.dns.AddZone("example.com", ourScope)
	zone, _, err := e.dns.Zone(ctx, e.Store, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Events.Publish(ctx, events.Event{Type: capabilities.DNSZoneCreated, Subject: zone.ID, Kind: "dns.zone", Scope: ourScope, Message: "Zone example.com created."}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !slices.ContainsFunc(e.dns.Owned(ours.ID), func(r capabilities.DNSRecord) bool {
		return r.Name == "shop.example.com" && r.Type == capabilities.DNSA && r.Value == serverIP.String()
	}) {
		if time.Now().After(deadline) {
			t.Fatalf("the shop's records in the new zone: %+v", e.dns.Owned(ours.ID))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := e.dns.Owned(theirs.ID); len(got) != 0 {
		t.Errorf("the other account's site got %+v", got)
	}
	e.reconcile(t, ours.ID)
	if d := e.site(t, ours.ID).Status.Domains[0]; !d.Verified || d.Method != "zone" || !d.Pointing {
		t.Errorf("the shop's domain once its zone is here: %+v", d)
	}
}

// A zone created while the module didn't hear of it, as while the panel
// restarted, gets the records of a site whose names it serves as the site
// is reconciled, which then verifies the site's domain by it.
func TestSitesGetRecordsInAZoneTheyDidntHearOf(t *testing.T) {
	e := newTestEnv(t)
	s := e.create(t, SiteSpec{Name: "shop", Domains: []SiteDomain{{Name: "shop.example.com"}}, Stack: StackStatic}, nil)
	if got := e.dns.Owned(s.ID); len(got) != 0 {
		t.Fatalf("records before the zone: %+v", got)
	}
	e.dns.AddZone("example.com", e.scope)
	e.reconcile(t, s.ID)
	if got := e.dns.Owned(s.ID); !slices.ContainsFunc(got, func(r capabilities.DNSRecord) bool {
		return r.Name == "shop.example.com" && r.Type == capabilities.DNSA && r.Value == serverIP.String()
	}) {
		t.Errorf("the shop's records once it was reconciled: %+v", got)
	}
	if d := e.site(t, s.ID).Status.Domains[0]; !d.Verified || d.Method != "zone" || !d.Pointing {
		t.Errorf("the shop's domain once it was reconciled: %+v", d)
	}
	// It asked only for zones that hold none of the site's records, so
	// those it has elsewhere stay as moves and addresses leave them.
	if !slices.ContainsFunc(e.dns.Requests(), func(r capabilities.DNSRecordsRequest) bool { return r.NewZones && r.Owner.ID == s.ID }) {
		t.Error("the reconcile asked for every record of the site's")
	}
}

// The site's DNS records say which this server's DNS answers with: one a
// zone of the site's owner has, or leads to through a CNAME, is kept
// here; one a record there keeps out says what keeps it out; and one in a
// zone of someone else's is for whoever has that zone, so it is neither,
// and the domain still has its verification record to make.
func TestSiteDNSSaysWhatTheZoneHas(t *testing.T) {
	ctx := context.Background()
	e := newTestEnvZones(t, []string{"example.org"})
	e.dns.AddZone("example.com", e.scope)
	away := capabilities.DNSRecord{Name: "away.example.com", Type: capabilities.DNSCNAME, Value: "shops.example.net"}
	e.dns.AddRecord(away)
	e.dns.AddRecord(capabilities.DNSRecord{Name: "www.example.com", Type: capabilities.DNSCNAME, Value: "example.com"})
	s := e.create(t, SiteSpec{Name: "shop", Stack: StackStatic, Domains: []SiteDomain{
		{Name: "example.com"}, {Name: "away.example.com"}, {Name: "shop.example.org"},
	}}, nil)
	view, err := e.mod.siteDNS(ctx, e.Services, e.site(t, s.ID), false)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]DNSRecordView{}
	var verifying []string
	for _, r := range view.Records {
		if r.Purpose == "verification" {
			verifying = append(verifying, r.Name)
			continue
		}
		if r.Type == capabilities.DNSA {
			rows[r.Name] = r
		}
	}
	if r := rows["example.com"]; !r.Hosted || len(r.Conflicts) != 0 {
		t.Errorf("the record the zone has: %+v", r)
	}
	if r := rows["www.example.com"]; !r.Hosted || len(r.Conflicts) != 0 {
		t.Errorf("the record a CNAME there leads to: %+v", r)
	}
	if r := rows["away.example.com"]; r.Hosted || len(r.Conflicts) != 1 || r.Conflicts[0].Type != away.Type || r.Conflicts[0].Value != away.Value {
		t.Errorf("the record a person's CNAME keeps out: %+v", r)
	}
	if r := rows["shop.example.org"]; r.Hosted || len(r.Conflicts) != 0 {
		t.Errorf("the record in a zone of someone else's: %+v", r)
	}
	if !slices.Equal(verifying, []string{verificationRecord("shop.example.org")}) {
		t.Errorf("verification records for %q", verifying)
	}
	if !slices.Equal(view.Zones, []string{"example.com"}) {
		t.Errorf("the zones where records are made for the site: %q", view.Zones)
	}

	// When someone looks, the world's DNS says where a CNAME that leads
	// out of the zones here goes, and one that goes here keeps the record
	// here after all.
	var asked []string
	e.mod.checker = worldChecker{names: map[string][]string{"shops.example.net": {serverIP.String()}}, asked: &asked}
	view, err = e.mod.siteDNS(ctx, e.Services, e.site(t, s.ID), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range view.Records {
		if r.Name == "away.example.com" && r.Type == capabilities.DNSA && (!r.Hosted || len(r.Conflicts) != 0) {
			t.Errorf("the record a CNAME elsewhere leads back to: %+v", r)
		}
	}
	if !slices.Equal(asked, []string{"shops.example.net"}) {
		t.Errorf("the world's DNS was asked about %q", asked)
	}
}
