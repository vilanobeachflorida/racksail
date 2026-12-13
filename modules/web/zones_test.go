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

// A domain in a zone of the account's here points wherever the zone's
// records send it, which the site's reconcile reads from the zone itself:
// here when the site's own records are there, or a CNAME leads to them,
// and elsewhere when a record a person made sends it away. A name in a
// zone of someone else's isn't verified by it.
func TestZoneDomainsPointWhereTheirRecordsSay(t *testing.T) {
	e := newTestEnvZones(t, []string{"example.org"})
	e.dns.AddZone("example.com", e.scope)
	e.dns.AddRecord(capabilities.DNSRecord{Name: "away.example.com", Type: capabilities.DNSCNAME, Value: "shops.example.net"})
	e.dns.AddRecord(capabilities.DNSRecord{Name: "alias.example.com", Type: capabilities.DNSCNAME, Value: "shop.example.com"})
	s := e.create(t, SiteSpec{Name: "shop", WWW: WWWOff, Stack: StackStatic, Domains: []SiteDomain{
		{Name: "shop.example.com"}, {Name: "away.example.com"}, {Name: "alias.example.com"}, {Name: "shop.example.org"},
	}}, nil)
	ds := domainsByName(s)
	here := []string{serverIP.String()}
	if d := ds["shop.example.com"]; !d.Verified || d.Method != "zone" || !d.Pointing || !slices.Equal(d.Addresses, here) || d.CheckedAt == nil {
		t.Errorf("a domain the site's own records point here: %+v", d)
	}
	if d := ds["alias.example.com"]; !d.Verified || !d.Pointing || !slices.Equal(d.Addresses, here) {
		t.Errorf("a domain a CNAME leads here: %+v", d)
	}
	if d := ds["away.example.com"]; !d.Verified || d.Method != "zone" || d.Pointing || len(d.Addresses) != 0 {
		t.Errorf("a domain a person's CNAME sends elsewhere: %+v", d)
	}
	if d := ds["shop.example.org"]; d.Verified || d.Pointing {
		t.Errorf("a domain in a zone of someone else's: %+v", d)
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
}
