package dns

import (
	"context"
	"encoding/json"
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

// resellerKind is the hosting module's kind of resellers. A reseller's own
// names for the server's name servers, which it sets in its settings, are
// what its customers' zones name; the module reads them there rather than
// keeping a copy that could fall behind.
const resellerKind = "hosting.reseller"

// resellerNameservers is the part of a reseller's settings zones read.
type resellerNameservers struct {
	Nameservers []string `json:"nameservers"`
}

// nsLookup reads the server's name servers, the resellers of the accounts
// zones belong to and those resellers' own names for the name servers,
// once each however many zones ask.
type nsLookup struct {
	rd        store.Reader
	server    *NameserversSpec
	read      bool
	resellers map[store.ID]store.ID
	vanity    map[store.ID][]string
}

func newNSLookup(rd store.Reader) *nsLookup {
	return &nsLookup{rd: rd, resellers: map[store.ID]store.ID{}, vanity: map[store.ID][]string{}}
}

// serverSet reads the server's name servers; nil when none were saved.
func (l *nsLookup) serverSet(ctx context.Context) (*NameserversSpec, error) {
	if l.read {
		return l.server, nil
	}
	scope := store.ServerScope()
	list, _, err := Nameservers.List(ctx, l.rd, store.Query{Scope: &scope, Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(list) > 0 {
		l.server = &list[0].Spec
	}
	l.read = true
	return l.server, nil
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

// vanityOf returns a reseller's own names for the server's name servers,
// as its settings list them; none when it has none, or is gone.
func (l *nsLookup) vanityOf(ctx context.Context, reseller store.ID) ([]string, error) {
	if names, ok := l.vanity[reseller]; ok {
		return names, nil
	}
	var names []string
	res, err := l.rd.Get(ctx, reseller)
	switch {
	case store.ErrNotFound.Is(err):
	case err != nil:
		return nil, err
	case res.Kind == resellerKind && !res.Deleted():
		var spec resellerNameservers
		if json.Unmarshal(res.Spec, &spec) == nil {
			for _, n := range spec.Nameservers {
				if n = cleanName(n); validHostname(n) {
					names = appendNew(names, n)
				}
			}
		}
	}
	l.vanity[reseller] = names
	return names, nil
}

// names works out the name servers a zone of a scope names, each with its
// addresses: its own, its reseller's vanity ones, the server's, or names
// in the server's domain.
func (l *nsLookup) names(ctx context.Context, scope store.Scope, own []string, zone string, env environment) (nsSet, error) {
	server, err := l.serverSet(ctx)
	if err != nil {
		return nsSet{}, err
	}
	var vanity []string
	reseller := l.resellerOf(ctx, scope)
	if reseller != "" {
		if vanity, err = l.vanityOf(ctx, reseller); err != nil {
			return nsSet{}, err
		}
	}
	defaults := env.nameserverAddresses()
	var set nsSet
	// The addresses of the names a zone may name itself: the reseller's
	// and the server's own.
	known := map[string][]string{}
	if len(vanity) > 0 {
		// A reseller's names are the server's name servers under its own
		// brand, so its customers' zones show nothing of the server's.
		addrs := env.vanityAddresses(reseller)
		for _, name := range vanity {
			set.hosts = append(set.hosts, NameserverHost{Name: name, Addresses: slices.Clone(addrs)})
			known[name] = addrs
		}
		set.contact = "hostmaster@" + domainOf(vanity[0])
	}
	if server != nil {
		for _, h := range server.Hosts {
			addrs := h.Addresses
			if len(addrs) == 0 {
				addrs = defaults
			}
			if _, ok := known[h.Name]; !ok {
				known[h.Name] = addrs
			}
			if len(vanity) == 0 {
				set.hosts = append(set.hosts, NameserverHost{Name: h.Name, Addresses: addrs})
			}
		}
		if len(vanity) == 0 {
			set.contact = server.Contact
		}
	}
	if len(set.hosts) == 0 {
		domain := env.baseDomain()
		if domain == "" {
			domain = zone
		}
		set.hosts = []NameserverHost{{Name: "ns1." + domain, Addresses: defaults}, {Name: "ns2." + domain, Addresses: defaults}}
	}
	if len(own) > 0 {
		set.hosts = nil
		for _, name := range own {
			set.hosts = append(set.hosts, NameserverHost{Name: name, Addresses: known[name]})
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
