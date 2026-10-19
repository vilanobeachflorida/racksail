package hosting

import (
	"context"
	"fmt"
	"net"
	"slices"
	"sort"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// While an account is suspended or terminated, the edge answers every name
// its sites and apps are served at with the suspension page. The page's
// routes belong to the account's customer and come before the routes
// they cover, which stay as they are, so lifting the suspension only takes
// the page's routes away.

// suspensionPriority puts the page's routes before any site's.
const suspensionPriority = 1_000_000

// maxRouteHosts is how many names one route of the page holds.
const maxRouteHosts = 100

// rtlLanguages are written right to left.
var rtlLanguages = []string{"ar", "fa", "he", "ur"}

// textDirection is how text of a locale runs.
func textDirection(locale string) string {
	if slices.Contains(rtlLanguages, string(i18n.Locale(locale).Base())) {
		return "rtl"
	}
	return "ltr"
}

// sellerTheme is the theme a seller's customers see: the seller's own, the
// server's, or Racksail's, with the files its templates use. A theme that
// can't be read gives way to Racksail's, so a suspension never waits for
// one.
func (m *Module) sellerTheme(ctx context.Context, rd store.Reader, seller store.Scope) *theme.Package {
	if svc := m.services(); svc != nil && svc.Themes != nil {
		pkg, _, err := svc.Themes.Package(ctx, rd, seller)
		if err == nil {
			return pkg
		}
		m.log().Warn("reading the theme of a seller", "seller", seller.String(), "error", err)
		return &theme.Package{Theme: theme.Default()}
	}
	// Without the themes' files, the tokens alone still give the pages
	// the seller's colors.
	scopes := []store.Scope{seller}
	if seller.Level != store.ScopeServer {
		scopes = append(scopes, store.ServerScope())
	}
	for _, scope := range scopes {
		obj, err := themes.Of(ctx, rd, scope)
		if err != nil || obj == nil {
			continue
		}
		if t, err := obj.Spec.Parse(); err == nil {
			return &theme.Package{Theme: *t}
		}
	}
	return &theme.Package{Theme: theme.Default()}
}

// suspensionPage renders the page visitors of a suspended or terminated
// account's sites see, in its seller's theme and its customer's words.
func suspensionPage(pkg *theme.Package, c *addressee, state State) (string, error) {
	title, message := "hosting.page.suspended.title", "hosting.page.suspended.message"
	if state == StateTerminated {
		title, message = "hosting.page.terminated.title", "hosting.page.terminated.message"
	}
	msg := words(c.locale, message, nil)
	if sus := c.sub.Spec.Suspension; state == StateSuspended && sus != nil && sus.Message != "" {
		msg = sus.Message
	}
	contact := words(c.locale, "hosting.page.contact.none", nil)
	if c.support != "" {
		contact = words(c.locale, "hosting.page.contact", map[string]any{"support": c.support})
	}
	locale := c.locale
	if locale == "" {
		locale = string(i18n.English)
	}
	return pkg.Render(theme.TemplateSuspended, map[string]string{
		"lang": locale, "dir": textDirection(locale), "brandName": c.brand,
		"title": words(c.locale, title, nil), "message": msg, "contact": contact,
	})
}

// accountHosts finds the names the edge serves an account's resources at:
// those of every route whose owner belongs to the account, with the TLS
// each is served with.
func accountHosts(ctx context.Context, router edge.Router, rd store.Reader, acct store.ID, self store.ID) (map[string]edge.TLS, error) {
	routes, err := router.Routes(ctx)
	if err != nil {
		return nil, err
	}
	scope := store.AccountScope(acct)
	owners := map[store.ID]bool{}
	hosts := map[string]edge.TLS{}
	for _, r := range routes {
		if r.Owner == self || r.Owner == edge.PanelOwner {
			continue
		}
		ours, seen := owners[r.Owner]
		if !seen {
			res, err := rd.Get(ctx, r.Owner)
			switch {
			case store.ErrNotFound.Is(err):
			case err != nil:
				return nil, err
			default:
				ours = res.Scope == scope
			}
			owners[r.Owner] = ours
		}
		if !ours {
			continue
		}
		for _, h := range r.Hosts {
			if h == edge.CatchAll || net.ParseIP(h) != nil {
				continue
			}
			// A route for the whole site decides the name's certificate,
			// as the edge's own matching does.
			if _, ok := hosts[h]; !ok || r.Path == "" || r.Path == "/" {
				hosts[h] = r.TLS
			}
		}
	}
	return hosts, nil
}

// suspensionRoutes are the routes that show page for hosts, grouped by how
// each name gets its certificate.
func suspensionRoutes(owner store.ID, hosts map[string]edge.TLS, page string) []edge.Route {
	groups := map[edge.TLS][]string{}
	for h, tls := range hosts {
		groups[tls] = append(groups[tls], h)
	}
	keys := make([]edge.TLS, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		return fmt.Sprint(a.Mode, a.Certificate, a.Ask) < fmt.Sprint(b.Mode, b.Certificate, b.Ask)
	})
	var out []edge.Route
	for _, tls := range keys {
		names := groups[tls]
		sort.Strings(names)
		for start := 0; start < len(names); start += maxRouteHosts {
			end := min(start+maxRouteHosts, len(names))
			id := "suspended"
			if len(out) > 0 {
				id = fmt.Sprintf("suspended-%d", len(out)+1)
			}
			out = append(out, edge.Route{
				ID: id, Owner: owner, Hosts: names[start:end], Priority: suspensionPriority, TLS: tls,
				Handler: edge.Handler{Type: edge.HandleRespond, Code: 503, Body: page},
				Headers: []edge.Header{
					{Name: "Content-Type", Value: "text/html; charset=utf-8"},
					{Name: "Cache-Control", Value: "no-store"},
					{Name: "X-Robots-Tag", Value: "noindex"},
				},
			})
		}
	}
	return out
}

// panelRoute serves the panel under a reseller's host name, the way the
// edge serves it under the server's: proxied to the panel as the panel's
// own route is, or to its port when it has none.
func (m *Module) panelRoute(ctx context.Context, owner store.ID, hostname string) (edge.Route, error) {
	svc := m.services()
	route := edge.Route{ID: "panel", Owner: owner, Hosts: []string{strings.ToLower(hostname)}, TLS: edge.TLS{Mode: edge.TLSAuto}}
	routes, err := svc.Edge.Routes(ctx)
	if err != nil {
		return edge.Route{}, err
	}
	for _, r := range routes {
		if r.Owner == edge.PanelOwner && r.ID == "panel" {
			route.Handler = r.Handler
			return route, route.Validate()
		}
	}
	listen := svc.Config.Panel.Listen
	if listen == "" {
		listen = config.Default().Panel.Listen
	}
	base, err := edge.PanelRoute(route.Hosts[0], listen, "", !svc.Config.Panel.Insecure)
	if err != nil {
		return edge.Route{}, err
	}
	route.Handler = base.Handler
	return route, route.Validate()
}
