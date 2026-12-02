package web

import (
	"encoding/json"
	"fmt"
	"html"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// A site's rules become the rules of its edge routes, with what its preset,
// its runtime and its state add: the preset's page cache cookies, the
// firewall blocking for end-of-life runtimes, the maintenance and
// suspension pages, robots.txt and the files that verify its domains.

// hotlinkDefaults are the file types hotlink protection covers when the
// site names none.
var hotlinkDefaults = []string{"jpg", "jpeg", "png", "gif", "webp", "avif", "svg", "mp4", "webm", "mp3", "ogg", "pdf"}

// aiCrawlerTokens are the robots.txt names of the AI crawlers.
var aiCrawlerTokens = []string{
	"GPTBot", "OAI-SearchBot", "CCBot",
	"PerplexityBot", "Google-Extended", "Applebot-Extended", "Bytespider", "Amazonbot", "meta-externalagent",
	"FacebookBot", "cohere-ai", "Diffbot", "YouBot", "ImagesiftBot", "Omgilibot", "Timpibot", "AI2Bot", "MistralAI-User",
}

// credentials are the bcrypt hashes of protected paths' passwords, by path
// and username, kept as one secret.
type credentials map[string]map[string]string

// parseCredentials reads the credentials secret.
func parseCredentials(data []byte) (credentials, error) {
	c := credentials{}
	if len(data) == 0 {
		return c, nil
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("the protected paths' passwords can't be read: %w", err)
	}
	return c, nil
}

// securityHeaders are the headers each preset adds.
func securityHeaders(preset string) []edge.Header {
	switch preset {
	case "off":
		return nil
	case "strict":
		return []edge.Header{
			{Name: "X-Content-Type-Options", Value: "nosniff"},
			{Name: "X-Frame-Options", Value: "DENY"},
			{Name: "Referrer-Policy", Value: "no-referrer"},
			{Name: "Permissions-Policy", Value: "camera=(), microphone=(), geolocation=(), payment=(), usb=()"},
			{Name: "Cross-Origin-Opener-Policy", Value: "same-origin"},
			{Name: "Content-Security-Policy", Value: "default-src 'self'; img-src 'self' data: https:; style-src 'self' 'unsafe-inline'; font-src 'self' data:; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"},
		}
	}
	return []edge.Header{
		{Name: "X-Content-Type-Options", Value: "nosniff"},
		{Name: "X-Frame-Options", Value: "SAMEORIGIN"},
		{Name: "Referrer-Policy", Value: "strict-origin-when-cross-origin"},
	}
}

// routeHeaders are the headers every answer of a site gets.
func routeHeaders(r SiteRules) []edge.Header {
	headers := securityHeaders(r.SecurityHeaders)
	if h := r.HSTS; h != nil {
		age := h.MaxAgeSeconds
		if age == 0 {
			age = 31536000
		}
		v := "max-age=" + strconv.Itoa(age)
		if h.IncludeSubdomains {
			v += "; includeSubDomains"
		}
		if h.Preload {
			v += "; preload"
		}
		headers = append(headers, edge.Header{Name: "Strict-Transport-Security", Value: v})
	}
	for _, h := range r.Headers {
		// A site's own header replaces a preset's of the same name.
		headers = slices.DeleteFunc(headers, func(x edge.Header) bool { return strings.EqualFold(x.Name, h.Name) })
		headers = append(headers, edge.Header{Name: h.Name, Value: h.Value})
	}
	return headers
}

// robotsTxt is what robots.txt says in a mode, or "" when the site serves
// its own. Keeping AI crawlers out names the site's own besides those
// Racksail knows.
func robotsTxt(r *RobotsRule, ai []string) string {
	if r == nil {
		return ""
	}
	switch r.Mode {
	case "block-ai":
		var b strings.Builder
		names := slices.Clone(aiCrawlerTokens)
		for _, name := range ai {
			if !slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, name) }) {
				names = append(names, name)
			}
		}
		for _, name := range names {
			b.WriteString("User-agent: " + name + "\n")
		}
		b.WriteString("Disallow: /\n\nUser-agent: *\nAllow: /\n")
		return b.String()
	case "block-all":
		return "User-agent: *\nDisallow: /\n"
	case "custom":
		return r.Content
	}
	return ""
}

// renderPage renders a page the edge shows a site's visitors instead of
// the site, in the theme of whoever hosts it: the account's reseller, the
// server, or Racksail's own.
func renderPage(c ruleContext, kind, title, message, extra string) string {
	t := theme.Default()
	if c.Theme != nil {
		t = *c.Theme
	}
	brand := c.Brand
	if brand == "" {
		brand = "Racksail"
	}
	src, err := theme.DefaultTemplate(kind)
	if err != nil {
		return "<!doctype html><title>" + html.EscapeString(title) + "</title><h1>" + html.EscapeString(title) + "</h1><p>" + html.EscapeString(message) + "</p>"
	}
	vars := map[string]string{"brandName": brand, "siteName": c.SiteName, "title": title, "message": message}
	switch kind {
	case theme.TemplateMaintenance:
		vars["until"] = extra
	case theme.TemplateSuspended:
		vars["contact"] = extra
	}
	page, err := t.RenderTemplate(kind, src, vars, nil)
	if err != nil {
		return "<!doctype html><title>" + html.EscapeString(title) + "</title><h1>" + html.EscapeString(title) + "</h1><p>" + html.EscapeString(message) + "</p>"
	}
	return page
}

// ruleContext is what turning a site's rules into the edge's needs besides
// the rules.
type ruleContext struct {
	SiteName string
	// Theme and Brand dress the pages visitors see instead of the site;
	// Racksail's own theme and name when nil and empty.
	Theme  *theme.Theme
	Brand  string
	Preset *Preset
	Legacy bool
	// Credentials are the protected paths' password hashes.
	Credentials credentials
	// Tokens are the domains' verification tokens.
	Tokens    []string
	Suspended *Suspension
	Now       time.Time
}

// edgeRules turns a site's rules into its routes' rules.
func edgeRules(r SiteRules, c ruleContext) (*edge.Rules, error) {
	out := &edge.Rules{}
	if c.Suspended != nil {
		msg := c.Suspended.Message
		if msg == "" {
			msg = "This site is suspended. If it's yours, get in touch with whoever hosts it."
		}
		out.Maintenance = &edge.MaintenanceRule{Body: renderPage(c, theme.TemplateSuspended, "This site is suspended", msg, "")}
		return out, nil
	}
	if b := r.Bots; b != nil {
		out.Bots = &edge.BotPolicy{
			Search: edge.BotAction(b.Search), AI: edge.BotAction(b.AI), Other: edge.BotAction(b.Other), Limit: b.PerMinute,
			UserAgents: edge.BotUserAgents{Search: b.UserAgents.Search, AI: b.UserAgents.AI, Other: b.UserAgents.Other},
		}
	}
	for _, a := range r.Access {
		out.Access = append(out.Access, edge.AccessRule{Path: a.Path, Allow: a.Allow, Deny: a.Deny})
	}
	// The framework's private paths stay closed whatever the site's own
	// rules say; one the site already closes to everyone isn't closed twice.
	if c.Preset != nil {
		for _, p := range c.Preset.Deny {
			if !slices.ContainsFunc(out.Access, func(a edge.AccessRule) bool { return a.Path == p && closedToEveryone(a) }) {
				out.Access = append(out.Access, edge.AccessRule{Path: p, Deny: everyone()})
			}
		}
	}
	switch {
	case c.Legacy:
		out.WAF = edge.WAFBlock
	case r.WAF == "detect":
		out.WAF = edge.WAFDetect
	case r.WAF == "block":
		out.WAF = edge.WAFBlock
	}
	if m := r.Maintenance; m != nil && m.Enabled {
		msg := m.Message
		if msg == "" {
			msg = "We're doing some work on the site. It will be back soon."
		}
		until, retry := "", 0
		if m.Until != nil && m.Until.After(c.Now) {
			until = m.Until.UTC().Format("2 January 2006, 15:04 UTC")
			retry = int(m.Until.Sub(c.Now).Seconds())
		}
		out.Maintenance = &edge.MaintenanceRule{
			Body: renderPage(c, theme.TemplateMaintenance, "Back soon", msg, until), AllowFrom: m.AllowFrom, RetryAfter: min(retry, 7*24*3600),
		}
	}
	var ai []string
	if r.Bots != nil {
		ai = r.Bots.UserAgents.AI
	}
	if robots := robotsTxt(r.Robots, ai); robots != "" {
		out.Answers = append(out.Answers, edge.FixedAnswer{Path: "/robots.txt", Body: robots})
	}
	for _, token := range c.Tokens {
		out.Answers = append(out.Answers, edge.FixedAnswer{Path: verificationPath(token), Body: token})
	}
	for _, rd := range r.Redirects {
		out.Redirects = append(out.Redirects, edge.RedirectRule{From: rd.From, To: rd.To, Code: rd.Code})
	}
	for _, p := range r.Protected {
		var users []edge.BasicUser
		for _, u := range p.Users {
			hash, ok := c.Credentials[p.Path][u]
			if !ok {
				// A user whose password isn't set yet can't sign in; the
				// path stays protected.
				continue
			}
			users = append(users, edge.BasicUser{Username: u, Hash: hash})
		}
		if len(users) == 0 {
			// Nobody may open it until someone has a password.
			out.Access = append(out.Access, edge.AccessRule{Path: p.Path, Deny: everyone()})
			continue
		}
		out.Protected = append(out.Protected, edge.ProtectedPath{Path: p.Path, Realm: p.Realm, Users: users})
	}
	if h := r.Hotlink; h != nil {
		exts := h.Extensions
		if len(exts) == 0 {
			exts = hotlinkDefaults
		}
		out.Hotlink = &edge.HotlinkRule{Extensions: exts, Allow: h.Allow}
	}
	if cors := r.CORS; cors != nil {
		out.CORS = &edge.CORSRule{Origins: cors.Origins, Methods: cors.Methods, Headers: cors.Headers, Credentials: cors.Credentials, MaxAge: cors.MaxAgeSec}
	}
	if cache := r.Cache; cache != nil && cache.Enabled {
		ttl := time.Duration(cache.TTLSeconds) * time.Second
		if ttl == 0 {
			ttl = 10 * time.Minute
		}
		cookies := slices.Clone(cache.BypassCookies)
		exclude := slices.Clone(cache.Exclude)
		if c.Preset != nil {
			cookies = mergeStrings(c.Preset.CacheCookies, cookies)
			exclude = mergeStrings(c.Preset.CacheExclude, exclude)
		}
		out.Cache = &edge.CacheRule{TTL: ttl, BypassCookies: cookies, Exclude: exclude}
	}
	for _, rw := range r.Rewrites {
		out.Rewrites = append(out.Rewrites, edge.RewriteRule{From: rw.From, To: rw.To})
	}
	for _, p := range r.ErrorPages {
		out.ErrorPages = append(out.ErrorPages, edge.ErrorPage{Status: p.Status, Body: p.Body})
	}
	if err := out.Validate(); err != nil {
		return nil, err
	}
	return out, nil
}

// everyone are the networks of every address.
func everyone() []string { return []string{"0.0.0.0/0", "::/0"} }

// closedToEveryone reports whether an access rule keeps every address out.
func closedToEveryone(a edge.AccessRule) bool {
	return len(a.Allow) == 0 && slices.Contains(a.Deny, "0.0.0.0/0") && slices.Contains(a.Deny, "::/0")
}

// mergeStrings adds to a list what it doesn't have yet, keeping the order.
func mergeStrings(base, more []string) []string {
	out := slices.Clone(base)
	for _, s := range more {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
