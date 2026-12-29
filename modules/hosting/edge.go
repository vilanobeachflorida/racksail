package hosting

import (
	"context"
	"fmt"
	"net"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// While an account is suspended or terminated, the edge answers every name
// its sites and apps are served at with the suspension page, and every port
// of the server an app has in place of a name. The page's routes belong to
// the account's customer and come before the routes they cover, which stay
// as they are, so lifting the suspension only takes the page's routes away.

// suspensionPriority puts the page's routes before any site's.
const suspensionPriority = 1_000_000

// panelPriority puts a reseller's panel after any site's at the same name.
const panelPriority = -1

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
// account's sites see at one of their names, site, in its seller's theme
// and its customer's words.
func suspensionPage(pkg *theme.Package, c *addressee, state State, site string) (string, error) {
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
		"lang": locale, "dir": textDirection(locale), "brandName": c.brand, "siteName": site,
		"title": words(c.locale, title, nil), "message": msg, "contact": contact,
	})
}

// accountHosts finds the names the edge serves an account's resources at:
// those of every route whose owner belongs to the account, with the TLS
// each is served with; and the ports routes have in place of names.
func accountHosts(ctx context.Context, router edge.Router, rd store.Reader, acct store.ID, self store.ID) (hosts map[string]edge.TLS, ports []int, err error) {
	routes, err := router.Routes(ctx)
	if err != nil {
		return nil, nil, err
	}
	scope := store.AccountScope(acct)
	owners := map[store.ID]bool{}
	hosts = map[string]edge.TLS{}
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
				return nil, nil, err
			default:
				ours = res.Scope == scope
			}
			owners[r.Owner] = ours
		}
		if !ours {
			continue
		}
		if r.Port != 0 && !slices.Contains(ports, r.Port) {
			ports = append(ports, r.Port)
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
	slices.Sort(ports)
	return hosts, ports, nil
}

// suspensionRoutes are the routes that show the suspension page at hosts,
// one for each name, since the page names the site it stands in for, with
// the certificate each name has, and at ports of the server, where the page
// goes by the server's own name.
func suspensionRoutes(owner store.ID, hosts map[string]edge.TLS, ports []int, server string, page func(site string) (string, error)) ([]edge.Route, error) {
	names := make([]string, 0, len(hosts))
	for h := range hosts {
		names = append(names, h)
	}
	sort.Strings(names)
	out := make([]edge.Route, 0, len(names)+len(ports))
	add := func(r edge.Route, site string) error {
		body, err := page(site)
		if err != nil {
			return err
		}
		r.Owner, r.Priority = owner, suspensionPriority
		r.Handler = edge.Handler{Type: edge.HandleRespond, Code: 503, Body: body}
		r.Headers = []edge.Header{
			{Name: "Content-Type", Value: "text/html; charset=utf-8"},
			{Name: "Cache-Control", Value: "no-store"},
			{Name: "X-Robots-Tag", Value: "noindex"},
		}
		out = append(out, r)
		return nil
	}
	for i, h := range names {
		if err := add(edge.Route{ID: fmt.Sprintf("suspended-%d", i+1), Hosts: []string{h}, TLS: hosts[h]}, h); err != nil {
			return nil, err
		}
	}
	for _, p := range ports {
		if err := add(edge.Route{ID: fmt.Sprintf("suspended-port-%d", p), Port: p}, net.JoinHostPort(server, strconv.Itoa(p))); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// panelRoute serves the panel under a reseller's host name, the way the
// edge serves it under the server's: proxied to the panel as the panel's
// own route is, or to its port when it has none.
func (m *Module) panelRoute(ctx context.Context, owner store.ID, hostname string) (edge.Route, error) {
	svc := m.services()
	// The name gives way to any site or app the edge comes to serve there
	// before the reseller's next reconcile takes it down: routes of equal
	// priority would go by their owners' IDs.
	route := edge.Route{ID: edge.PanelRouteID, Owner: owner, Hosts: []string{strings.ToLower(hostname)}, Priority: panelPriority, TLS: edge.TLS{Mode: edge.TLSAuto}}
	routes, err := svc.Edge.Routes(ctx)
	if err != nil {
		return edge.Route{}, err
	}
	// The edge's own pages there, such as the one for a panel that doesn't
	// answer, wear the reseller's theme, as the panel's sign-in there does.
	if svc.Themes != nil {
		page, err := svc.Themes.ErrorTemplate(ctx, svc.Store, store.ResellerScope(owner))
		if err != nil {
			m.log().Warn("dressing a reseller's panel's error pages in its theme", "reseller", owner, "error", err)
		}
		if page != "" {
			route.Rules = &edge.Rules{ErrorTemplate: page}
		}
	}
	for _, r := range routes {
		if r.Owner == edge.PanelOwner && r.ID == edge.PanelRouteID {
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

// resellerThemesChanged has the resellers whose themes changed reconciled
// again, so the edge's pages at their panels' host names wear them as they
// are now.
func (m *Module) resellerThemesChanged(ctx context.Context, resellers []store.ID) {
	svc := m.services()
	if svc == nil || svc.Modules == nil {
		return
	}
	for _, id := range resellers {
		svc.Modules.Enqueue(id, "the theme of its panel's pages changed")
	}
}
