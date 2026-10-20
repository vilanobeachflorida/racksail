package hosting

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Errors of resellers' host names for the panel.
var (
	ErrPanelHostOwn   = i18n.Define("hosting.panel_host_own", http.StatusConflict, "{host} is the panel's own host name, or a name under it, so no reseller can have it.")
	ErrPanelHostTaken = i18n.Define("hosting.panel_host_taken", http.StatusConflict, "{host} is already served on this server for someone else.")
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
// panel's own name and the names under it are the server's, and a name
// the edge serves for anyone else, a site, an app or another reseller, is
// theirs. Edge routes of the same priority go by their owners' IDs, so a
// name served twice would go to whichever sorts first; this keeps that
// from happening.
func (m *Module) panelHostProblem(ctx context.Context, owner store.ID, host string) error {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" {
		return nil
	}
	if own := m.ownPanelHost(); own != "" && (host == own || strings.HasSuffix(host, "."+own)) {
		return ErrPanelHostOwn.New("host", host)
	}
	svc := m.services()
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
	host := after.Branding.PanelHostname
	if host == "" || strings.EqualFold(host, before.Branding.PanelHostname) {
		return nil
	}
	return m.panelHostProblem(ctx, ch.ID, host)
}
