package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The names a site may serve. A site's routes take every request for the
// names they list, and the edge orders routes of one priority by their
// owners' IDs, which a create may choose, so a name served for two owners
// goes to whichever sorts first, its scripts' paths included. Sites keep
// to names that are nobody else's here: never the server's own, where
// temporary addresses and the panel are, and never one the server serves
// for someone else. The names the server goes by at home, where people
// reach the panel on its port, are for its admins to give.

// Errors of the names a site asks for.
var (
	ErrDomainReserved = i18n.Define("web.domain_reserved", http.StatusConflict,
		"{domain} is one of the server's own names, or a name under one, where the panel and temporary addresses are, so no site can have it.")
	ErrDomainServed = i18n.Define("web.domain_served", http.StatusConflict,
		"{domain} is already served on this server, for another site or someone else, so this site can't have it.")
	ErrZoneServer = i18n.Define("web.zone_server", http.StatusForbidden,
		"{domain} is in one of the server's own DNS zones, so only the server's admins can give it to a site.")
	ErrDomainHome = i18n.Define("web.domain_home", http.StatusForbidden,
		"{domain} is a name people reach this server's panel at, so only the server's admins can give it to a site.")
)

// sslipDomain is the wildcard DNS service temporary addresses are under
// while the server has no name of its own: every name under it resolves
// to the address it spells.
const sslipDomain = "sslip.io"

// ownNames are the server's own names, which no site may have, nor a name
// under them: the server's name, which sites' and previews' temporary
// addresses are under, the panel's host name, which publications'
// temporary names are under and whose paths the panel's scripts are at,
// and the wildcard DNS service temporary addresses use when the server
// has no name.
func ownNames(fqdn, panel string) []string {
	out := []string{sslipDomain}
	for _, n := range []string{fqdn, panel} {
		n = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(n)), ".")
		if strings.Contains(n, ".") && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// reservedName reports whether a name a site serves, or a wildcard, is one
// of own, a name under one, or a wildcard that covers one.
func reservedName(name string, own []string) bool {
	name = strings.ToLower(name)
	return slices.ContainsFunc(own, func(o string) bool {
		return name == o || strings.HasSuffix(name, "."+o) || nameCovers(name, o)
	})
}

// nameCovers reports whether a name a site or a route serves, a name or a
// wildcard such as *.example.com, serves name: the name itself, or one a
// single label below the wildcard, as the edge matches them.
func nameCovers(pattern, name string) bool {
	if pattern == name {
		return true
	}
	suffix, ok := strings.CutPrefix(pattern, "*")
	label, under := strings.CutSuffix(name, suffix)
	return ok && strings.HasPrefix(suffix, ".") && under && label != "" && !strings.Contains(label, ".")
}

// panelHost is the panel's own host name, in lowercase, when it has one.
func (m *Module) panelHost() string {
	svc := m.svc()
	if svc == nil {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(svc.Config.Panel.Hostname)), ".")
}

// reserved are the server's own names as the module knows them: the
// panel's server's, whose name Start read.
func (m *Module) reserved() []string {
	fqdn, _ := m.serverName()
	return ownNames(fqdn, m.panelHost())
}

// tempHost is the host of a site's temporary address.
func tempHost(st SiteStatus) string {
	return strings.ToLower(strings.TrimPrefix(st.URL, "https://"))
}

// checkNames refuses a site the names that aren't its to serve. Names the
// site served before the change are left to the reconcile, which never
// serves the server's own, so a site whose name came to be taken can
// still change the rest of its settings; a domain in a DNS zone another
// account has is refused whenever the site changes, as it always was.
func (m *Module) checkNames(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Op == changeset.OpDelete || ch.Kind != Site.Name() {
		return nil
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	var spec, before SiteSpec
	if err := json.Unmarshal(ch.After, &spec); err != nil {
		return err
	}
	if len(ch.Before) > 0 {
		if err := json.Unmarshal(ch.Before, &before); err != nil {
			return err
		}
	}
	had := siteNames(before)
	var fields []i18n.FieldError
	refuse := func(i int, def *i18n.Def, name string) {
		fields = append(fields, i18n.Field(fmt.Sprintf("spec.domains[%d].name", i), def, "domain", name))
	}
	zones := m.zoneCheck(ctx, rd, c.Actor, ch.Scope)
	home := m.homeCheck(ctx, c.Actor)
	n := newNameCheck(m, ch.ID, ch.Scope)
	for i, d := range spec.Domains {
		def, err := zones(d.Name, !slices.Contains(had, d.Name))
		if err != nil {
			return err
		}
		if def != nil {
			refuse(i, def, d.Name)
			continue
		}
		taken, err := n.domainOfAnother(ctx, rd, d.Name)
		if err != nil {
			return err
		}
		if taken {
			// Refused as web.domain_taken, by the domains' index.
			continue
		}
		names := []string{d.Name}
		if alt := alternateName(d.Name); alt != "" && spec.WWW != WWWOff {
			names = append(names, alt)
		}
		for _, name := range names {
			if slices.Contains(had, name) {
				continue
			}
			def, err := n.problem(ctx, rd, name)
			if err != nil {
				return err
			}
			if def == nil && home(name) {
				def = ErrDomainHome
			}
			if def != nil {
				refuse(i, def, name)
				break
			}
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// zoneCheck returns what refuses a site's domain for the DNS zone here
// that holds it: a zone another account has is that account's alone, and
// a name in one of the server's own zones is for the server's admins to
// give, as they own them. Only fresh names are held to the second.
func (m *Module) zoneCheck(ctx context.Context, rd store.Reader, actor *auth.Actor, scope store.Scope) func(name string, fresh bool) (*i18n.Def, error) {
	dns, err := capabilities.DNS.Get(m.caps())
	if err != nil {
		return func(string, bool) (*i18n.Def, error) { return nil, nil }
	}
	return func(name string, fresh bool) (*i18n.Def, error) {
		zone, found, err := dns.Zone(ctx, rd, name)
		if err != nil || !found || zone.Scope == scope {
			return nil, err
		}
		switch {
		case zone.Scope.Level == store.ScopeAccount:
			return ErrZoneElsewhere, nil
		case fresh && !m.mayGiveZone(ctx, actor, zone):
			return ErrZoneServer, nil
		}
		return nil, nil
	}
}

// mayGiveZone reports whether the actor may change a zone, as whoever
// owns it may, and so give a name in it to a site.
func (m *Module) mayGiveZone(ctx context.Context, actor *auth.Actor, zone capabilities.DNSZone) bool {
	svc := m.svc()
	if actor == nil || svc == nil || svc.Authorizer == nil {
		return false
	}
	return svc.Authorizer.Authorize(ctx, actor, auth.KindPermission("dns.zone", "update"), auth.Target{Scope: zone.Scope, Object: zone.ID}) == nil
}

// homeCheck returns what says whether a name is one the server goes by at
// home, or a wildcard that covers one, which the actor may not give to a
// site. People reach the panel there on its own port, so a page at the name
// itself could pass for the panel's. Only those who may make sites for the
// server itself decide on that.
func (m *Module) homeCheck(ctx context.Context, actor *auth.Actor) func(name string) bool {
	svc := m.svc()
	if svc == nil || svc.OwnCA == nil {
		return func(string) bool { return false }
	}
	may := sync.OnceValue(func() bool {
		return actor != nil && svc.Authorizer != nil &&
			svc.Authorizer.Authorize(ctx, actor, auth.KindPermission(Site.Name(), "create"), auth.Target{Scope: store.ServerScope()}) == nil
	})
	names := svc.OwnCA.Names()
	return func(name string) bool {
		return slices.ContainsFunc(names, func(h string) bool { return nameCovers(name, h) }) && !may()
	}
}

// nameCheck holds what deciding on a site's names reads once: the
// server's own names, the other sites and the edge's routes.
type nameCheck struct {
	m     *Module
	self  store.ID
	scope store.Scope
	own   []string
	sites []*store.Object[SiteSpec, SiteStatus]
	read  bool
	// routes are the edge's, read the first time a name needs them.
	routes     []edge.Route
	readRoutes bool
}

func newNameCheck(m *Module, self store.ID, scope store.Scope) *nameCheck {
	return &nameCheck{m: m, self: self, scope: scope, own: m.reserved()}
}

// others returns the other sites, as the change set leaves them.
func (n *nameCheck) others(ctx context.Context, rd store.Reader) ([]*store.Object[SiteSpec, SiteStatus], error) {
	if !n.read {
		sites, err := sitesIn(ctx, rd)
		if err != nil {
			return nil, err
		}
		n.sites = slices.DeleteFunc(sites, func(s *store.Object[SiteSpec, SiteStatus]) bool { return s.ID == n.self })
		n.read = true
	}
	return n.sites, nil
}

// domainOfAnother reports whether name is a domain of another site.
func (n *nameCheck) domainOfAnother(ctx context.Context, rd store.Reader, name string) (bool, error) {
	sites, err := n.others(ctx, rd)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(sites, func(s *store.Object[SiteSpec, SiteStatus]) bool { return hasDomain(s.Spec, name) }), nil
}

// hasDomain reports whether name is one of a site's domains.
func hasDomain(spec SiteSpec, name string) bool {
	return slices.ContainsFunc(spec.Domains, func(d SiteDomain) bool { return d.Name == name })
}

// problem says why a site can't serve name, or nil when it can: the
// server's own names, a name another site serves or has as its temporary
// address, and one the edge serves for something else. A name that is
// another site's domain is refused as web.domain_taken already, by the
// domains' index or, for a www name, by checkWWWNames.
func (n *nameCheck) problem(ctx context.Context, rd store.Reader, name string) (*i18n.Def, error) {
	if reservedName(name, n.own) {
		return ErrDomainReserved, nil
	}
	sites, err := n.others(ctx, rd)
	if err != nil {
		return nil, err
	}
	for _, s := range sites {
		if hasDomain(s.Spec, name) {
			continue
		}
		names := siteNames(s.Spec)
		if t := tempHost(s.Status); t != "" {
			names = append(names, t)
		}
		if slices.ContainsFunc(names, func(h string) bool { return nameCovers(h, name) }) {
			return ErrDomainServed, nil
		}
	}
	return n.routeProblem(ctx, rd, name)
}

// routeProblem refuses a name the edge serves for what isn't a site, which
// the sites were looked at for already: the panel's route, which is the
// server's, and a resource's of another scope, such as another account's
// published app, or of the site's own scope for the whole name, where the
// site's routes would meet it. Routes of resources gone are on their way
// out.
func (n *nameCheck) routeProblem(ctx context.Context, rd store.Reader, name string) (*i18n.Def, error) {
	router := n.m.edge()
	if router == nil {
		return nil, nil
	}
	if !n.readRoutes {
		routes, err := router.Routes(ctx)
		if err != nil {
			return nil, err
		}
		n.routes, n.readRoutes = routes, true
	}
	for _, r := range n.routes {
		if r.Owner == n.self || !slices.ContainsFunc(r.Hosts, func(h string) bool { return nameCovers(strings.ToLower(h), name) }) {
			continue
		}
		if r.Owner == edge.PanelOwner {
			return ErrDomainReserved, nil
		}
		res, err := rd.Get(ctx, r.Owner)
		if store.ErrNotFound.Is(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if res.Deleted() || res.Kind == Site.Name() {
			continue
		}
		if res.Scope != n.scope || strings.TrimSuffix(r.Path, "/") == "" {
			return ErrDomainServed, nil
		}
	}
	return nil, nil
}

// dnsNames is dns.names: the domains sites serve, with the name with or
// without www that the edge sends to them too, the temporary addresses of
// sites and previews, and the server's own name, which those addresses
// are under and which is the server's.
type dnsNames struct{ m *Module }

// NamesUnder implements capabilities.DNSNameUsers.
func (n dnsNames) NamesUnder(ctx context.Context, rd store.Reader, domain string) ([]capabilities.DNSNameUse, error) {
	var out []capabilities.DNSNameUse
	use := func(name string, id store.ID, kind string, scope store.Scope) {
		if name != "" && capabilities.NameUnder(name, domain) {
			out = append(out, capabilities.DNSNameUse{Name: name, Resource: id, Kind: kind, Scope: scope})
		}
	}
	if n.m != nil {
		fqdn, _ := n.m.serverName()
		if parent, ok := serverDomain(fqdn); ok {
			use(parent, "", "", store.ServerScope())
		}
	}
	q := store.Query{Kind: siteKind, Limit: store.MaxLimit}
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, r := range page.Items {
			if r.Deleted() {
				continue
			}
			s, err := Site.Decode(r)
			if err != nil {
				return nil, err
			}
			for _, d := range s.Spec.Domains {
				use(d.Name, r.ID, r.Kind, r.Scope)
				if other := alternateName(d.Name); other != "" && s.Spec.WWW != WWWOff {
					use(other, r.ID, r.Kind, r.Scope)
				}
			}
			use(urlHost(s.Status.URL), r.ID, r.Kind, r.Scope)
		}
		if page.Next == "" {
			break
		}
		q.Cursor = page.Next
	}
	pq := store.Query{Kind: Preview.Name(), Limit: store.MaxLimit}
	for {
		previews, next, err := Preview.List(ctx, rd, pq)
		if err != nil {
			return nil, err
		}
		for _, p := range previews {
			if !p.Deleted() {
				use(urlHost(p.Status.URL), p.ID, Preview.Name(), p.Scope)
			}
		}
		if next == "" {
			return out, nil
		}
		pq.Cursor = next
	}
}

// urlHost is the name in an address such as a site's temporary one.
func urlHost(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}
