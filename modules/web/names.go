package web

import (
	"context"
	"encoding/json"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// dnsNames is dns.names: the domains sites serve, with the name with or
// without www that the edge sends to them too.
type dnsNames struct{}

// NamesUnder implements capabilities.DNSNameUsers.
func (dnsNames) NamesUnder(ctx context.Context, rd store.Reader, domain string) ([]capabilities.DNSNameUse, error) {
	var out []capabilities.DNSNameUse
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
			var spec SiteSpec
			if err := json.Unmarshal(r.Spec, &spec); err != nil {
				return nil, err
			}
			for _, d := range spec.Domains {
				names := []string{d.Name}
				if other := alternateName(d.Name); other != "" && spec.WWW != WWWOff {
					names = append(names, other)
				}
				for _, n := range names {
					if capabilities.NameUnder(n, domain) {
						out = append(out, capabilities.DNSNameUse{Name: n, Resource: r.ID, Kind: r.Kind, Scope: r.Scope})
					}
				}
			}
		}
		if page.Next == "" {
			return out, nil
		}
		q.Cursor = page.Next
	}
}
