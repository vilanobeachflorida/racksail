package web

import (
	"context"
	"net/url"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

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
