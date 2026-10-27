package dns

import (
	"context"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// zoneSet is what building a zone's file reads besides the zone's own
// records: every zone, for the zones below it that it delegates to, the
// secondaries, whose names join its NS records, and the name servers zones
// name. Publishing every zone, as changes to the settings, the name
// servers and the secondaries do, reads them once for all the zones rather
// than once for each, which would take time growing with the square of
// their number.
type zoneSet struct {
	zones []*store.Object[ZoneSpec, ZoneStatus]
	// below are the primary zones each zone is the nearest zone above,
	// which it delegates to, by the zone's name.
	below       map[string][]*store.Object[ZoneSpec, ZoneStatus]
	secondaries []*store.Object[SecondarySpec, SecondaryStatus]
	ns          *nsLookup
}

// readZoneSet reads what building zones' files needs.
func readZoneSet(ctx context.Context, rd store.Reader) (*zoneSet, error) {
	zones, err := allZones(ctx, rd)
	if err != nil {
		return nil, err
	}
	secondaries, err := listTyped(ctx, rd, Secondary, store.Query{})
	if err != nil {
		return nil, err
	}
	s := &zoneSet{zones: zones, below: map[string][]*store.Object[ZoneSpec, ZoneStatus]{}, secondaries: secondaries, ns: newNSLookup(rd)}
	hosted := make(map[string]bool, len(zones))
	for _, z := range zones {
		hosted[z.Spec.Name] = true
	}
	for _, z := range zones {
		if z.Spec.mode() != ModePrimary {
			continue
		}
		// Only the nearest zone above delegates, whoever serves it.
		for p := parentZone(z.Spec.Name); p != ""; p = parentZone(p) {
			if hosted[p] {
				s.below[p] = append(s.below[p], z)
				break
			}
		}
	}
	return s, nil
}

// secondariesOf lists the secondaries that copy a zone.
func (s *zoneSet) secondariesOf(zone store.ID) []*store.Object[SecondarySpec, SecondaryStatus] {
	var out []*store.Object[SecondarySpec, SecondaryStatus]
	for _, sec := range s.secondaries {
		if len(sec.Spec.Zones) == 0 || slices.Contains(sec.Spec.Zones, zone) {
			out = append(out, sec)
		}
	}
	return out
}

// nsLookup reads the sets of name servers zones name, and the resellers of
// the accounts zones belong to, once each however many zones ask.
type nsLookup struct {
	rd        store.Reader
	sets      map[store.Scope]*NameserversSpec
	resellers map[store.ID]store.ID
}

func newNSLookup(rd store.Reader) *nsLookup {
	return &nsLookup{rd: rd, sets: map[store.Scope]*NameserversSpec{}, resellers: map[store.ID]store.ID{}}
}

// set reads the set of name servers at a scope; nil when none was saved.
func (l *nsLookup) set(ctx context.Context, scope store.Scope) (*NameserversSpec, error) {
	if s, ok := l.sets[scope]; ok {
		return s, nil
	}
	list, _, err := Nameservers.List(ctx, l.rd, store.Query{Scope: &scope, Limit: 1})
	if err != nil {
		return nil, err
	}
	var s *NameserversSpec
	if len(list) > 0 {
		s = &list[0].Spec
	}
	l.sets[scope] = s
	return s, nil
}

// resellerOf returns the reseller a scope belongs to, if any: a reseller's
// own, or the one an account belongs to.
func (l *nsLookup) resellerOf(ctx context.Context, scope store.Scope) store.ID {
	switch scope.Level {
	case store.ScopeReseller:
		return scope.ID
	case store.ScopeAccount:
	default:
		return ""
	}
	if r, ok := l.resellers[scope.ID]; ok {
		return r
	}
	var r store.ID
	if a, err := account.Kind.Get(ctx, l.rd, scope.ID); err == nil {
		r = a.Spec.Reseller
	}
	l.resellers[scope.ID] = r
	return r
}

// names works out the name servers a zone of a scope names: its own, its
// reseller's vanity ones, the server's, or names in the server's domain,
// each with its addresses.
func (l *nsLookup) names(ctx context.Context, scope store.Scope, own []string, zone string, env environment) (nsSet, error) {
	var base *NameserversSpec
	if r := l.resellerOf(ctx, scope); r != "" {
		set, err := l.set(ctx, store.ResellerScope(r))
		if err != nil {
			return nsSet{}, err
		}
		base = set
	}
	server, err := l.set(ctx, store.ServerScope())
	if err != nil {
		return nsSet{}, err
	}
	if base == nil {
		base = server
	}
	var set nsSet
	if base != nil {
		set.hosts, set.contact = slices.Clone(base.Hosts), base.Contact
	} else {
		domain := env.baseDomain()
		if domain == "" {
			domain = zone
		}
		set.hosts = []NameserverHost{{Name: "ns1." + domain}, {Name: "ns2." + domain}}
	}
	defaults := env.nameserverAddresses()
	known := map[string][]string{}
	for _, list := range []*NameserversSpec{base, server} {
		if list == nil {
			continue
		}
		for _, h := range list.Hosts {
			if _, ok := known[h.Name]; !ok {
				known[h.Name] = h.Addresses
			}
		}
	}
	for i, h := range set.hosts {
		if len(h.Addresses) == 0 {
			set.hosts[i].Addresses = defaults
		}
	}
	if len(own) > 0 {
		set.hosts = nil
		for _, name := range own {
			addrs, ok := known[name]
			if ok && len(addrs) == 0 {
				addrs = defaults
			}
			set.hosts = append(set.hosts, NameserverHost{Name: name, Addresses: addrs})
		}
	}
	return set, nil
}

// nameserversFor works out the name servers one zone names; see
// nsLookup.names.
func nameserversFor(ctx context.Context, rd store.Reader, scope store.Scope, own []string, zone string, env environment) (nsSet, error) {
	return newNSLookup(rd).names(ctx, scope, own, zone, env)
}

// sameGlue reports whether two lists of host records are the same.
func sameGlue(a, b []GlueHost) bool {
	return slices.EqualFunc(a, b, func(x, y GlueHost) bool {
		return x.Name == y.Name && slices.Equal(x.Addresses, y.Addresses)
	})
}
