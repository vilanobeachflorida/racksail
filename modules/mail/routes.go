package mail

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
	"github.com/vilanobeachflorida/racksail/modules/mail/render"
)

// What the mail module serves through the edge: each domain's MTA-STS
// policy, client setup documents and webmail, and on the mail hostname
// Outlook's autodiscover, JMAP and webmail. The edge keeps serving them,
// with their certificates, while the panel is down.

// cachedFacts returns what the agent last said of the server, asking it
// again after a while.
func (m *Module) cachedFacts(ctx context.Context) system.MachineFacts {
	m.mu.Lock()
	f := m.facts
	svc := m.svc
	m.mu.Unlock()
	if f != nil && time.Since(f.CollectedAt) < 10*time.Minute {
		return *f
	}
	if svc == nil || svc.Agent == nil {
		if f != nil {
			return *f
		}
		return system.MachineFacts{}
	}
	got, err := agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		if f != nil {
			return *f
		}
		return system.MachineFacts{}
	}
	if got.CollectedAt.IsZero() {
		got.CollectedAt = time.Now()
	}
	m.mu.Lock()
	m.facts = &got
	m.mu.Unlock()
	return got
}

// hostname is the mail hostname, from the settings in rd or the machine.
func (m *Module) hostname(ctx context.Context, rd store.Reader) string {
	spec := ServerSpec{}
	if srv, err := serverOf(ctx, rd); err == nil && srv != nil {
		spec = srv.Spec
	}
	return hostnameOf(spec, m.cachedFacts(ctx))
}

// serviceStates reads the state of each of the mail services.
func (m *Module) serviceStates(ctx context.Context) []ServiceState {
	svc := m.services()
	if svc == nil {
		return nil
	}
	var out []ServiceState
	for _, u := range []string{render.AuthService, "postfix.service", "rspamd.service", render.ValkeyService, "cyrus-imapd.service"} {
		st, err := agent.UnitStatus.Call(ctx, svc.Agent, agent.UnitStatusInput{Name: u}, agent.CallOptions{})
		if err != nil || st.LoadState == "not-found" {
			continue
		}
		out = append(out, ServiceState{Unit: u, Active: st.ActiveState})
	}
	return out
}

// router is where routes go; nil while the panel has no edge, as in
// tests that leave it out.
func (m *Module) router() edge.Router {
	if svc := m.services(); svc != nil {
		return svc.Edge
	}
	return nil
}

var routesMu sync.Mutex

func respond(id string, owner store.ID, hosts []string, path, contentType string, body []byte) edge.Route {
	return edge.Route{
		ID: id, Owner: owner, Hosts: hosts, Path: path,
		Handler: edge.Handler{Type: edge.HandleRespond, Code: 200, Body: string(body)},
		TLS:     edge.TLS{Mode: edge.TLSAuto},
		Headers: []edge.Header{{Name: "Content-Type", Value: contentType}, {Name: "Cache-Control", Value: "max-age=3600"}},
	}
}

// webmailRoute serves Roundcube at hosts through its FastCGI socket.
func webmailRoute(id string, owner store.ID, hosts []string) edge.Route {
	return edge.Route{
		ID: id, Owner: owner, Hosts: hosts,
		Handler: edge.Handler{
			Type: edge.HandleFastCGI, Root: render.RoundcubeRoot, Index: "index.php",
			Upstreams:   []edge.Upstream{{Network: "unix", Address: render.WebmailSocket}},
			WakeTimeout: 30 * time.Second,
		},
		TLS: edge.TLS{Mode: edge.TLSAuto},
		Headers: []edge.Header{
			{Name: "X-Frame-Options", Value: "SAMEORIGIN"}, {Name: "Referrer-Policy", Value: "same-origin"},
			{Name: "Strict-Transport-Security", Value: "max-age=31536000"},
		},
	}
}

// domainRoutes are what the edge serves for a domain.
func (m *Module) domainRoutes(ctx context.Context, rd store.Reader, d *store.Object[DomainSpec, DomainStatus]) ([]edge.Route, error) {
	hostname := m.hostname(ctx, rd)
	name := d.Spec.Name
	var routes []edge.Route
	if mode := d.Spec.MTASTS.Mode; mode != "off" {
		policy := render.MTASTSPolicy(orDefault(mode, "testing"), hostname, orDefaultInt(d.Spec.MTASTS.MaxAgeDays, defaultMTASTSMaxAge))
		routes = append(routes, respond("mta-sts", d.ID, []string{"mta-sts." + name}, "/.well-known/mta-sts.txt", "text/plain; charset=utf-8", policy))
	}
	if d.Spec.ClientSetup != "off" {
		srv, _ := serverOf(ctx, rd)
		pop3 := srv != nil && srv.Spec.Protocols.POP3
		setup := render.ClientSetup{Domain: name, Hostname: hostname, DisplayName: name, POP3: pop3}
		routes = append(routes,
			respond("autoconfig", d.ID, []string{"autoconfig." + name}, "/mail/config-v1.1.xml", "application/xml; charset=utf-8", render.Autoconfig(setup)),
			respond("apple-profile", d.ID, []string{"autoconfig." + name}, "/apple.mobileconfig", "application/x-apple-aspen-config",
				render.MobileConfig(render.AppleProfile{ClientSetup: setup, Identifier: reverseDNS(name) + ".mail",
					UUID: render.ProfileUUID("profile", name), AccountID: render.ProfileUUID("account", name)})),
			respond("autodiscover", d.ID, []string{"autodiscover." + name}, "/autodiscover/autodiscover.xml", "application/xml; charset=utf-8", render.Autodiscover(setup)),
			respond("autodiscover-upper", d.ID, []string{"autodiscover." + name}, "/Autodiscover/Autodiscover.xml", "application/xml; charset=utf-8", render.Autodiscover(setup)),
			respond("autodiscover-json", d.ID, []string{"autodiscover." + name}, "/autodiscover/autodiscover.json", "application/json", render.AutodiscoverJSON(name)),
		)
	}
	if d.Spec.Webmail != "off" {
		if w, err := webmailOf(ctx, rd); err == nil && w != nil {
			routes = append(routes, webmailRoute("webmail", d.ID, []string{"webmail." + name}))
		}
	}
	// The edge's own pages at the domain's names, such as its missing
	// page, wear the theme of whoever hosts the domain's account.
	if svc := m.services(); svc != nil && svc.Themes != nil && len(routes) > 0 {
		page, err := svc.Themes.ErrorTemplate(ctx, rd, d.Scope)
		if err != nil && svc.Log != nil {
			svc.Log.Warn("dressing a mail domain's error pages in its host's theme", "domain", name, "error", err)
		}
		if page != "" {
			for i := range routes {
				routes[i].Rules = &edge.Rules{ErrorTemplate: page}
			}
		}
	}
	return routes, nil
}

// resellerThemesChanged has the domains of the accounts whose resellers'
// themes changed reconciled again, so the edge's pages at their names
// wear them as they are now.
func (m *Module) resellerThemesChanged(ctx context.Context, resellers []store.ID) {
	svc := m.services()
	if svc == nil || svc.Store == nil || svc.Modules == nil {
		return
	}
	warn := func(msg string, args ...any) {
		if svc.Log != nil {
			svc.Log.Warn(msg, args...)
		}
	}
	hosts := map[store.Scope]store.ID{}
	q := store.Query{Limit: store.MaxLimit}
	for {
		domains, next, err := Domain.List(ctx, svc.Store, q)
		if err != nil {
			warn("finding the mail domains a reseller's theme dresses", "error", err)
			return
		}
		for _, d := range domains {
			if d.Deleted() {
				continue
			}
			reseller, ok := hosts[d.Scope]
			if !ok {
				if reseller, err = themes.ResellerOf(ctx, svc.Store, d.Scope); err != nil {
					warn("finding who hosts a mail domain", "domain", d.Spec.Name, "error", err)
					continue
				}
				hosts[d.Scope] = reseller
			}
			if reseller != "" && slices.Contains(resellers, reseller) {
				svc.Modules.Enqueue(d.ID, "the theme of its pages changed")
			}
		}
		if next == "" {
			return
		}
		q.Cursor = next
	}
}

// reverseDNS writes a domain backwards, as Apple's identifiers are.
func reverseDNS(domain string) string {
	parts := strings.Split(domain, ".")
	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}
	return strings.Join(parts, ".")
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func orDefaultInt(n, d int) int {
	if n == 0 {
		return d
	}
	return n
}

// setDomainRoutes puts a domain's routes on the edge.
func (m *Module) setDomainRoutes(ctx context.Context, d *store.Object[DomainSpec, DomainStatus]) error {
	r, svc := m.router(), m.services()
	if r == nil || svc == nil {
		return nil
	}
	routes, err := m.domainRoutes(ctx, svc.Store, d)
	if err != nil {
		return err
	}
	routesMu.Lock()
	defer routesMu.Unlock()
	if len(routes) == 0 {
		return r.DeleteRoutes(ctx, d.ID)
	}
	return r.SetRoutes(ctx, d.ID, routes)
}

// deleteRoutes takes a resource's routes off the edge.
func (m *Module) deleteRoutes(ctx context.Context, owner store.ID) {
	if r := m.router(); r != nil {
		routesMu.Lock()
		defer routesMu.Unlock()
		_ = r.DeleteRoutes(ctx, owner)
	}
}

// setServerRoutes puts what the mail hostname serves on the edge:
// autodiscover, which the SRV records point at, and JMAP when it's on.
func (m *Module) setServerRoutes(ctx context.Context, srv *store.Object[ServerSpec, ServerStatus]) error {
	r, svc := m.router(), m.services()
	if r == nil || svc == nil {
		return nil
	}
	hostname := hostnameOf(effectiveServer(srv.Spec), m.cachedFacts(ctx))
	setup := render.ClientSetup{Domain: hostname, Hostname: hostname, DisplayName: hostname, POP3: srv.Spec.Protocols.POP3}
	routes := []edge.Route{
		respond("autodiscover", srv.ID, []string{hostname}, "/autodiscover/autodiscover.xml", "application/xml; charset=utf-8", render.Autodiscover(setup)),
		respond("autodiscover-upper", srv.ID, []string{hostname}, "/Autodiscover/Autodiscover.xml", "application/xml; charset=utf-8", render.Autodiscover(setup)),
	}
	if srv.Spec.Protocols.JMAP {
		routes = append(routes, edge.Route{
			ID: "jmap", Owner: srv.ID, Hosts: []string{hostname}, Path: "/jmap",
			Handler: edge.Handler{Type: edge.HandleProxy, Upstreams: []edge.Upstream{{Network: "tcp", Address: render.JMAPListen}}},
			TLS:     edge.TLS{Mode: edge.TLSAuto},
		}, edge.Route{
			// Where mail apps look first. Cyrus sends them on too, but to
			// http://, as the edge asks it, and an app that follows sends
			// its password there in the clear.
			ID: "jmap-well-known", Owner: srv.ID, Hosts: []string{hostname}, Path: "/.well-known/jmap",
			Handler: edge.Handler{Type: edge.HandleRedirect, To: "https://" + hostname + "/jmap/", Code: http.StatusTemporaryRedirect},
			TLS:     edge.TLS{Mode: edge.TLSAuto},
		})
	}
	routesMu.Lock()
	defer routesMu.Unlock()
	return r.SetRoutes(ctx, srv.ID, routes)
}

// webmailOf reads webmail's settings, nil when webmail isn't set up.
func webmailOf(ctx context.Context, rd store.Reader) (*store.Object[WebmailSpec, WebmailStatus], error) {
	list, _, err := Webmail.List(ctx, rd, store.Query{Limit: 2})
	if err != nil {
		return nil, err
	}
	for _, w := range list {
		if !w.Deleted() {
			return w, nil
		}
	}
	return nil, nil
}

// senders is what a domain's SPF record says: the mail hostname, the
// senders its settings add, and the address its mail leaves from, as the
// world reaches it, which may be none the MX's name points at.
func senders(spec DomainSpec, scope store.Scope, hostname string, addrs []capabilities.NetworkAddress) render.DomainDNS {
	in := render.DomainDNS{
		Domain: spec.Name, Hostname: hostname, SPFPolicy: orDefault(spec.SPF.Policy, "softfail"), SPFInclude: spec.SPF.Include, SPFIPs: spec.SPF.IPs,
	}
	if a, ok := outboundOf(addrs, spec, scope); ok {
		in.Outbound = a.Reached().String()
	}
	return in
}

// domainInfo is what a domain publishes, worked out from its settings.
type domainInfo struct {
	keys []DKIMKey
	dns  render.DomainDNS
}

// domainDNS works out a domain's DKIM keys and the DNS records it needs.
func (m *Module) domainDNS(ctx context.Context, rd store.Reader, sr secrets.Reader, d *store.Object[DomainSpec, DomainStatus]) (domainInfo, error) {
	return m.domainDNSKnown(ctx, rd, sr, d, false)
}

// domainDNSKnown is domainDNS, taking the published keys from the
// domain's status when known says so and the status is of its spec as it
// is, rather than deriving them.
func (m *Module) domainDNSKnown(ctx context.Context, rd store.Reader, sr secrets.Reader, d *store.Object[DomainSpec, DomainStatus], known bool) (domainInfo, error) {
	spec := d.Spec
	current := known && d.Status.ObservedGeneration == d.Generation
	hostname := m.hostname(ctx, rd)
	var info domainInfo
	in := senders(spec, d.Scope, hostname, m.mailAddresses(ctx, rd))
	in.DMARCPolicy, in.DMARCPercent, in.DMARCAlignment = orDefault(spec.DMARC.Policy, "none"), orDefaultInt(spec.DMARC.Percent, 100), orDefault(spec.DMARC.Alignment, "relaxed")
	in.ClientSetup, in.Webmail = spec.ClientSetup != "off", spec.Webmail != "off"
	if spec.DMARC.Reports != "off" {
		in.DMARCReports = append([]string{"reports@" + hostname}, spec.DMARC.ReportsTo...)
	} else {
		in.DMARCReports = spec.DMARC.ReportsTo
	}
	if spec.TLSReports != "off" {
		in.TLSReports = "reports@" + hostname
	}
	if srv, _ := serverOf(ctx, rd); srv != nil {
		in.POP3 = srv.Spec.Protocols.POP3
	}
	if mode := spec.MTASTS.Mode; mode != "off" {
		in.MTASTSID = render.MTASTSID(render.MTASTSPolicy(orDefault(mode, "testing"), hostname, orDefaultInt(spec.MTASTS.MaxAgeDays, defaultMTASTSMaxAge)))
	}
	for _, k := range selectors(spec) {
		if i := slices.IndexFunc(d.Status.DKIM, func(s DKIMKey) bool {
			return s.Selector == k.Selector && s.Algorithm == k.Algorithm && s.Record != ""
		}); current && i >= 0 {
			k.Record = d.Status.DKIM[i].Record
			info.keys = append(info.keys, k)
			in.DKIM = append(in.DKIM, render.DKIMRecord{Selector: k.Selector, Record: k.Record})
			continue
		}
		key, err := m.dkimKeyFor(ctx, sr, d.ID, k.Selector, dkimAlgorithm(spec), dkimBits(spec))
		if err != nil {
			return info, err
		}
		k.Record = key.Record
		info.keys = append(info.keys, k)
		in.DKIM = append(in.DKIM, render.DKIMRecord{Selector: k.Selector, Record: key.Record})
	}
	info.dns = in
	return info, nil
}
