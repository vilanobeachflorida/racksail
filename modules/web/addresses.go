package web

import (
	"context"
	"encoding/json"
	"net/netip"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Sites follow the addresses they are reached at. When the network
// dedicates an address to a site, its account or its account's reseller,
// or frees one, whichever change did it, the site's records point its names
// at where it is reached now, and it is reconciled again, so what it serves
// listens there too. A site whose account runs on another server of the
// cluster is reached at that server's public addresses instead, which a
// move points its records at. A zone created after the sites it serves
// gets their records too, which had nowhere to go before, and a site's
// reconcile puts them there when the zone's creation went unheard since it
// last looked.

// reachedAt are the addresses the world reaches an owner at: while its
// account runs on another server of the cluster, that server's, and
// otherwise those the network gives it here. Without the network module
// there are none.
func (m *Module) reachedAt(ctx context.Context, rd store.Reader, owner capabilities.Owner) ([]netip.Addr, error) {
	if owner.Scope.Level == store.ScopeAccount {
		list, ok, err := capabilities.AccountAddressesOf(ctx, m.caps(), rd, owner.Scope.ID)
		if err != nil || ok {
			return list, err
		}
	}
	addrs, err := capabilities.Addresses.Get(m.caps())
	if err != nil {
		return nil, nil
	}
	list, err := addrs.For(ctx, rd, owner)
	if err != nil {
		return nil, err
	}
	out := make([]netip.Addr, 0, len(list))
	for _, a := range list {
		out = append(out, a.Reached())
	}
	return out, nil
}

// subscribeAddresses starts following the network's assignments of
// addresses, and the zones created after the sites they serve.
func subscribeAddresses(svc *modules.Services) *events.Subscription {
	return svc.Follow(64, capabilities.AddressAssigned, capabilities.DNSZoneCreated)
}

// followAddresses goes by what subscribeAddresses follows until ctx ends.
func (m *Module) followAddresses(ctx context.Context, sub *events.Subscription) {
	if sub == nil {
		return
	}
	defer sub.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-sub.C:
			if !ok {
				return
			}
			if e.Type == capabilities.DNSZoneCreated {
				if err := m.zoneCreated(ctx, e.Subject); err != nil && ctx.Err() == nil {
					m.log().Warn("adding the records of the sites a new zone serves", "zone", e.Subject, "error", err)
				}
				continue
			}
			var a capabilities.AddressAssignment
			if json.Unmarshal(e.Data, &a) != nil {
				continue
			}
			if err := m.addressAssigned(ctx, a); err != nil && ctx.Err() == nil {
				m.log().Warn("pointing sites at the addresses they are reached at", "address", a.Address, "error", err)
			}
		}
	}
}

// addressAssigned points the names of the sites an assignment concerns at
// where they are reached now, in one change set, and has them reconciled
// again.
func (m *Module) addressAssigned(ctx context.Context, a capabilities.AddressAssignment) error {
	svc := m.svc()
	if svc == nil || svc.Store == nil {
		return nil
	}
	resellers := map[store.ID]store.ID{}
	resellerOf := func(acct store.ID) store.ID {
		if r, ok := resellers[acct]; ok {
			return r
		}
		var r store.ID
		if obj, err := account.Kind.Get(ctx, svc.Store, acct); err == nil {
			r = obj.Spec.Reseller
		}
		resellers[acct] = r
		return r
	}
	var sites []*store.Object[SiteSpec, SiteStatus]
	err := eachSite(ctx, svc.Store, store.Query{}, func(s *store.Object[SiteSpec, SiteStatus]) {
		owners := []store.ID{s.ID, s.Scope.ID}
		if s.Scope.Level == store.ScopeAccount {
			owners = append(owners, resellerOf(s.Scope.ID))
		}
		if a.Concerns(owners...) {
			sites = append(sites, s)
		}
	})
	if err != nil || len(sites) == 0 {
		return err
	}
	// What a site listens on comes from the addresses it is reached at, not
	// from its records, so the sites are reconciled again whether or not
	// their records could be moved; the records are planned afresh when
	// another change to the zones got in first.
	title := "Point the sites reached at " + a.Address + " at it"
	if a.Owner == "" {
		title = "Point the sites that were reached at " + a.Address + " at their addresses"
	}
	for range recordAttempts {
		if err = m.pointSites(ctx, title, sites); !store.ErrConflict.Is(err) {
			break
		}
	}
	if svc.Modules != nil {
		for _, s := range sites {
			svc.Modules.Enqueue(s.ID, "the address it is reached at changed")
		}
	}
	return err
}

// recordAttempts is how many times the records an assignment moves are
// planned and submitted while other changes to the zones keep getting in
// first.
const recordAttempts = 3

// zoneCreated puts the records of the sites a new zone serves in it, in
// one change set: they asked for them while no zone here served their
// names. The zone's owner's sites are reconciled again, which verifies
// their domains by it.
func (m *Module) zoneCreated(ctx context.Context, zone store.ID) error {
	svc := m.svc()
	if svc == nil || svc.Store == nil {
		return nil
	}
	dns, err := capabilities.DNS.Get(m.caps())
	if err != nil {
		return nil
	}
	var sites []*store.Object[SiteSpec, SiteStatus]
	var name string
	err = eachSite(ctx, svc.Store, store.Query{}, func(s *store.Object[SiteSpec, SiteStatus]) {
		for _, n := range siteNames(s.Spec) {
			z, ok, err := dns.Zone(ctx, svc.Store, n)
			if err != nil || !ok || z.ID != zone {
				continue
			}
			// Records go only in their owner's own zones, besides the
			// server's own sites', which may use any.
			if z.Scope == s.Scope || s.Scope.Level == store.ScopeServer {
				sites, name = append(sites, s), z.Name
			}
			return
		}
	})
	if err != nil || len(sites) == 0 {
		return err
	}
	for range recordAttempts {
		if err = m.pointSites(ctx, "Point the sites in "+name+" at their addresses", sites); !store.ErrConflict.Is(err) {
			break
		}
	}
	if svc.Modules != nil {
		for _, s := range sites {
			svc.Modules.Enqueue(s.ID, "the zone of one of its domains was created")
		}
	}
	return err
}

// fillRecords puts a site's records in the zones here made since it last
// asked that serve its names but hold none of them, as a zone created
// after the site does when the event that adds them went by unheard,
// while the panel restarted or was too busy to keep up. The site's records
// in other zones are left to what keeps them: the site's own changes, the
// addresses it is reached at and moves between servers. So is a zone made
// before it last asked that holds none of them, as one whose record of the
// site's address someone added before the site did, and then pointed the
// name elsewhere with: the site's record would sit beside theirs. The
// site's reconcile calls it.
func (m *Module) fillRecords(ctx context.Context, s *store.Object[SiteSpec, SiteStatus], since time.Time) error {
	svc := m.svc()
	if svc == nil || svc.Store == nil || svc.Pipeline == nil {
		return nil
	}
	dns, err := capabilities.DNS.Get(m.caps())
	if err != nil {
		return nil
	}
	owner := capabilities.Owner{ID: s.ID, Kind: Site.Name(), Scope: s.Scope}
	plan, err := dns.Ensure(ctx, svc.Store, capabilities.DNSRecordsRequest{
		Owner: owner, Records: m.addressRecords(ctx, svc.Store, owner, siteNames(s.Spec)), NewZones: true, Since: since,
	})
	if err != nil || len(plan.Changes) == 0 {
		return err
	}
	_, err = svc.Pipeline.Submit(ctx, changeset.Request{Actor: recordsActor(), Title: "Add the records of " + siteTitle(s.Spec) + " to the zones made after it", Changes: plan.Changes})
	return err
}

// zonesSince is when a site last asked for its records in the zones made
// since, which the next ask goes from. A site that never asked goes from
// when it was made, as its records went into every zone there with it; one
// that reconciled before sites kept the time had every zone there filled
// already, so it goes from now.
func zonesSince(s *store.Object[SiteSpec, SiteStatus], now time.Time) time.Time {
	switch {
	case s.Status.ZonesCheckedAt != nil:
		return *s.Status.ZonesCheckedAt
	case s.Status.ObservedGeneration == 0:
		return s.CreatedAt
	}
	return now
}

// recordsActor is who changes the zones for the sites as their addresses
// and zones come and go.
func recordsActor() *auth.Actor {
	return &auth.Actor{Type: auth.ActorSystem, Name: "web hosting", Source: auth.SourceSystem,
		Grants: []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}}
}

// pointSites submits the change set that points the sites' names at where
// they are reached now.
func (m *Module) pointSites(ctx context.Context, title string, sites []*store.Object[SiteSpec, SiteStatus]) error {
	svc := m.svc()
	var changes []changeset.Change
	for _, s := range sites {
		records, err := m.siteRecords(ctx, svc.Store, changeset.ResourceChange{ID: s.ID, Kind: Site.Name(), Scope: s.Scope}, s.Spec)
		if err != nil {
			return err
		}
		changes = append(changes, records...)
	}
	if len(changes) == 0 || svc.Pipeline == nil {
		return nil
	}
	_, err := svc.Pipeline.Submit(ctx, changeset.Request{Actor: recordsActor(), Title: title, Changes: changes})
	return err
}
