package hosting

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Errors of resellers' host names for the panel.
var (
	ErrPanelHostOwn   = i18n.Define("hosting.panel_host_own", http.StatusConflict, "{host} is one of the server's own names, or a name under the panel's, so no reseller can have it.")
	ErrPanelHostTaken = i18n.Define("hosting.panel_host_taken", http.StatusConflict, "{host} is already served on this server for someone else.")
	ErrZoneNotSeller  = i18n.Define("hosting.zone_not_seller", http.StatusForbidden, "{name} is in a DNS zone on this server that is neither the reseller's nor one of its customers', so only the server's admins can give it to the reseller.")
)

// Why the panel isn't served under a reseller's host name, as
// PanelStatus.Reason says it.
const (
	panelNoEdge     = "no_edge"
	panelHostOwn    = "panel_host"
	panelHostTaken  = "host_taken"
	panelEdgeFailed = "edge_failed"
)

// ownPanelHost is the panel's own host name, in lowercase, when it has one.
func (m *Module) ownPanelHost() string {
	svc := m.services()
	if svc == nil {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(svc.Config.Panel.Hostname)), ".")
}

// panelHostProblem says why owner can't serve the panel at host: the
// panel's own name, the names under it and those the server goes by at
// home are the server's, and a name the edge serves for anyone else, a
// site, an app or another reseller, is theirs. Edge routes of the same
// priority go by their owners' IDs, so a name served twice would go to
// whichever sorts first; this keeps that from happening.
func (m *Module) panelHostProblem(ctx context.Context, owner store.ID, host string) error {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" {
		return nil
	}
	if own := m.ownPanelHost(); own != "" && (host == own || strings.HasSuffix(host, "."+own)) {
		return ErrPanelHostOwn.New("host", host)
	}
	svc := m.services()
	if svc != nil && svc.OwnCA != nil && svc.OwnCA.GoesBy(host) {
		return ErrPanelHostOwn.New("host", host)
	}
	if svc == nil || svc.Edge == nil {
		return nil
	}
	routes, err := svc.Edge.Routes(ctx)
	if err != nil {
		return err
	}
	for _, r := range routes {
		if r.Owner == owner {
			continue
		}
		for _, h := range r.Hosts {
			if hostCovers(strings.ToLower(h), host) {
				return ErrPanelHostTaken.New("host", host)
			}
		}
	}
	return nil
}

// hostCovers reports whether a route's host, a name or a wildcard such as
// *.example.com, serves host.
func hostCovers(pattern, host string) bool {
	if pattern == host {
		return true
	}
	suffix, ok := strings.CutPrefix(pattern, "*")
	if !ok || !strings.HasPrefix(suffix, ".") || !strings.HasSuffix(host, suffix) {
		return false
	}
	return !strings.Contains(strings.TrimSuffix(host, suffix), ".")
}

// checkPanelHost refuses a reseller a host name for the panel that is the
// panel's own or someone else's. A name the reseller already has is
// checked again where the edge is told about it, so a reseller whose name
// came to be claimed can still change the rest of its settings.
func (m *Module) checkPanelHost(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || (ch.Op != changeset.OpCreate && ch.Op != changeset.OpUpdate) {
		return nil
	}
	var after, before ResellerSpec
	if err := json.Unmarshal(ch.After, &after); err != nil {
		return nil
	}
	if len(ch.Before) > 0 {
		_ = json.Unmarshal(ch.Before, &before)
	}
	rd, _ := store.ReaderFrom(ctx)
	for _, ns := range after.Nameservers {
		if slices.ContainsFunc(before.Nameservers, func(s string) bool { return strings.EqualFold(s, ns) }) {
			continue
		}
		if err := m.zoneProblem(ctx, rd, ch.ID, ns); err != nil {
			return err
		}
	}
	host := after.Branding.PanelHostname
	if host == "" || strings.EqualFold(host, before.Branding.PanelHostname) {
		return nil
	}
	if err := m.panelHostProblem(ctx, ch.ID, host); err != nil {
		return err
	}
	return m.zoneProblem(ctx, rd, ch.ID, host)
}

// zoneProblem refuses a reseller a name inside a DNS zone on this server
// that is neither its own nor one of its customers'. The DNS module puts a
// name's records in whichever zone here holds it, and the edge would serve
// the reseller's panel there, so such a name would reach into someone
// else's zone. The server's admins may still give one, as they own the
// server's zones and answer for the rest.
func (m *Module) zoneProblem(ctx context.Context, rd store.Reader, reseller store.ID, name string) error {
	svc := m.services()
	if svc == nil || rd == nil {
		return nil
	}
	dns, err := capabilities.DNS.Get(svc.Capabilities)
	if err != nil {
		return nil
	}
	zone, found, err := dns.Zone(ctx, rd, strings.TrimSuffix(strings.ToLower(name), "."))
	if err != nil || !found {
		return err
	}
	switch zone.Scope.Level {
	case store.ScopeReseller:
		if zone.Scope.ID == reseller {
			return nil
		}
	case store.ScopeAccount:
		acct, err := account.Kind.Get(ctx, rd, zone.Scope.ID)
		if err != nil && !store.ErrNotFound.Is(err) {
			return err
		}
		if acct != nil && acct.Spec.Reseller == reseller {
			return nil
		}
	}
	if checkAdmin(ctx) == nil {
		return nil
	}
	return ErrZoneNotSeller.New("name", name)
}
