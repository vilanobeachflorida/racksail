package migration

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Previews show each imported site before its domain points here: the
// edge answers names of the site's own under the server's, such as
// example-com-1a2b3c4d.server.example.net, as the site's own route would
// answer example.com, and rewrites the links in what it answers to the
// preview's names, so visitors stay on this server.

var labelChars = lazyregexp.New(`[^a-z0-9-]+`)

// previewHost is the preview name of one of a site's names: its labels
// joined by dashes, the migration's ID after them, under the server's own
// name when it has a fully qualified one, otherwise under a name that
// resolves to its address through sslip.io, as the web module names sites
// before their domains point here, otherwise under localhost, which
// browsers send to this machine.
func previewHost(name string, id store.ID, fqdn string, address netip.Addr) string {
	suffix := string(id)
	if i := strings.LastIndexByte(suffix, '_'); i >= 0 {
		suffix = suffix[i+1:]
	}
	if len(suffix) > 8 {
		suffix = suffix[len(suffix)-8:]
	}
	label := strings.Trim(labelChars.ReplaceAllString(strings.ReplaceAll(strings.ToLower(name), ".", "-"), "-"), "-")
	if max := 62 - len(suffix); len(label) > max {
		sum := sha256.Sum256([]byte(name))
		label = strings.Trim(label[:max-9], "-") + "-" + hex.EncodeToString(sum[:4])
	}
	label += "-" + suffix
	fqdn = strings.ToLower(strings.TrimSuffix(fqdn, "."))
	switch {
	case strings.Contains(fqdn, ".") && !strings.HasSuffix(fqdn, ".local") && !strings.HasSuffix(fqdn, ".localdomain"):
		return label + "." + fqdn
	case address.IsValid():
		return label + "." + strings.NewReplacer(".", "-", ":", "-").Replace(address.Unmap().String()) + ".sslip.io"
	}
	return label + ".localhost"
}

// importedSites are the sites a migration imported and hasn't rolled
// back, by item, with every name each answers on here.
func importedSites(mig *store.Object[MigrationSpec, MigrationStatus]) []capabilities.ArchiveItem {
	if mig.Status.Inventory == nil {
		return nil
	}
	made := map[string]bool{}
	for _, rec := range mig.Status.Imports {
		if rec.State == "rolled_back" || rec.State == "failed" {
			continue
		}
		for key := range rec.Resources {
			made[key] = true
		}
	}
	var out []capabilities.ArchiveItem
	for _, a := range mig.Status.Inventory.Accounts {
		for _, it := range a.Items {
			if it.Type == capabilities.ItemSite && made[it.Key] {
				out = append(out, it)
			}
		}
	}
	return out
}

// siteNames are a site item's names here, renamed as the selection says: none
// for a site that has no domain of its own.
func siteNames(spec MigrationSpec, it capabilities.ArchiveItem) []string {
	rename := func(n string) string {
		if to, ok := spec.Selection.Domains[n]; ok {
			return strings.ToLower(to)
		}
		return n
	}
	var out []string
	for _, n := range append([]string{it.Site.Domain}, it.Site.Aliases...) {
		if n = rename(n); n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// siteTitle is what people call a site item: its domain, or what its source
// calls it when it has none of its own.
func siteTitle(it capabilities.ArchiveItem) string { return cmp.Or(it.Site.Domain, it.Title) }

// previewRoutes are the edge's routes of a migration's previews, and the
// links people open them at.
func previewRoutes(mig *store.Object[MigrationSpec, MigrationStatus], fqdn string, address netip.Addr) ([]edge.Route, []PreviewLink) {
	var routes []edge.Route
	var links []PreviewLink
	for i, it := range importedSites(mig) {
		names := map[string]string{}
		var hosts []string
		for _, n := range siteNames(mig.Spec, it) {
			if strings.HasPrefix(n, "*.") {
				continue
			}
			p := previewHost(n, mig.ID, fqdn, address)
			names[n], hosts = p, append(hosts, p)
		}
		if len(names) == 0 {
			continue
		}
		r := edge.Route{
			ID: fmt.Sprintf("preview-%d", i+1), Owner: mig.ID, Hosts: hosts,
			Handler: edge.Handler{Type: edge.HandlePreview, Preview: &edge.Preview{Names: names}},
			TLS:     edge.TLS{Mode: edge.TLSOnDemand, Ask: true},
		}
		if r.Validate() != nil {
			continue
		}
		routes = append(routes, r)
		links = append(links, PreviewLink{Item: it.Key, Domain: siteNames(mig.Spec, it)[0], URL: "https://" + hosts[0], Hosts: hosts})
	}
	return routes, links
}

// publishPreviews has the edge serve a migration's previews while it
// lasts, and takes them down once it is finished or rolled back.
func (m *Module) publishPreviews(ctx context.Context, mig *store.Object[MigrationSpec, MigrationStatus]) ([]PreviewLink, error) {
	svc := m.services()
	if svc == nil || svc.Edge == nil {
		return nil, nil
	}
	switch mig.Status.Stage {
	case StageFinished, StageRolledBack:
		return nil, svc.Edge.DeleteRoutes(ctx, mig.ID)
	}
	routes, links := previewRoutes(mig, m.serverName(), m.previewAddress(ctx))
	if len(routes) == 0 {
		return nil, svc.Edge.DeleteRoutes(ctx, mig.ID)
	}
	return links, svc.Edge.SetRoutes(ctx, mig.ID, routes)
}

// previewAddress is the address previews' names resolve to when the server
// has no name of its own: its first IPv4 address the world reaches, or
// IPv6 one without it.
func (m *Module) previewAddress(ctx context.Context) netip.Addr {
	addrs, err := m.serverAddresses(ctx)
	if err != nil || len(addrs) == 0 {
		return netip.Addr{}
	}
	for _, a := range addrs {
		if a.Unmap().Is4() {
			return a.Unmap()
		}
	}
	return addrs[0]
}
