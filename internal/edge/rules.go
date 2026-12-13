package edge

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Rules adjust how a route answers before its handler does: what a site's
// rules in the panel come down to. Every part is optional, and each runs
// in a fixed order: bots, addresses, the firewall, maintenance, fixed
// answers such as robots.txt, redirects, protected paths, hotlinking,
// CORS, the page cache and rewrites, then the route's handler with its
// error pages. A route with Auth asks the panel before any of them, so
// nothing they answer, cached pages among it, reaches anyone it refuses.
type Rules struct {
	// Bots decides what happens to each class of automated client.
	Bots *BotPolicy `json:"bots,omitempty"`
	// Access allows or denies client addresses.
	Access []AccessRule `json:"access,omitempty"`
	// WAF inspects requests with the OWASP Core Rule Set.
	WAF WAFMode `json:"waf,omitempty" enum:",detect,block"`
	// Maintenance answers with a page while a site is being worked on.
	Maintenance *MaintenanceRule `json:"maintenance,omitempty"`
	// Answers are fixed files the edge answers with, such as robots.txt.
	Answers   []FixedAnswer   `json:"answers,omitempty"`
	Redirects []RedirectRule  `json:"redirects,omitempty"`
	Protected []ProtectedPath `json:"protected,omitempty"`
	Hotlink   *HotlinkRule    `json:"hotlink,omitempty"`
	CORS      *CORSRule       `json:"cors,omitempty"`
	Cache     *CacheRule      `json:"cache,omitempty"`
	Rewrites  []RewriteRule   `json:"rewrites,omitempty"`
	// ErrorPages replace the bodies of error answers.
	ErrorPages []ErrorPage `json:"errorPages,omitempty"`
	// ErrorTemplate is the page the edge's own answers for the route are
	// written in, such as a missing page or the firewall's refusal, with
	// the marks it fills in for each visitor, as ErrorTemplate renders a
	// theme's; the edge's own look when empty.
	ErrorTemplate string `json:"errorTemplate,omitempty"`
}

// WAFMode is what the web application firewall does with what it finds.
type WAFMode string

// Firewall modes.
const (
	WAFOff    WAFMode = ""
	WAFDetect WAFMode = "detect"
	WAFBlock  WAFMode = "block"
)

// BotAction is what the edge does with a class of clients.
type BotAction string

// Bot actions.
const (
	BotAllow BotAction = "allow"
	BotLimit BotAction = "limit"
	BotBlock BotAction = "block"
)

// BotPolicy says what each class of automated client gets. People always
// get through; classes left empty are allowed.
type BotPolicy struct {
	Search BotAction `json:"search,omitempty" enum:",allow,limit,block"`
	AI     BotAction `json:"ai,omitempty" enum:",allow,limit,block"`
	Other  BotAction `json:"other,omitempty" enum:",allow,limit,block"`
	// Limit is how many requests a minute one address of a limited class
	// may make; 60 when left out.
	Limit int `json:"limit,omitempty"`
	// UserAgents are names counted in a class besides those the edge's
	// lists know, which the route's access log counts by too.
	UserAgents BotUserAgents `json:"userAgents,omitzero"`
}

// AccessRule allows or denies client addresses, on the whole site or
// under a path.
type AccessRule struct {
	// Path limits the rule to a path and what is below it.
	Path string `json:"path,omitempty"`
	// Allow lets only these addresses or networks in, when set.
	Allow []string `json:"allow,omitempty"`
	// Deny keeps these addresses or networks out.
	Deny []string `json:"deny,omitempty"`
}

// MaintenanceRule answers every request with a page and 503, except from
// the addresses allowed through.
type MaintenanceRule struct {
	// Body is the page, as HTML, with any marks the edge fills in.
	Body string `json:"body"`
	// Page names the words its marks take: maintenance, or suspended.
	Page       string   `json:"page,omitempty" enum:",maintenance,suspended"`
	AllowFrom  []string `json:"allowFrom,omitempty"`
	RetryAfter int      `json:"retryAfter,omitempty"`
}

// FixedAnswer is a file the edge answers with itself.
type FixedAnswer struct {
	Path        string `json:"path"`
	ContentType string `json:"contentType,omitempty"`
	Body        string `json:"body"`
}

// RedirectRule sends requests for a path somewhere else. From is an exact
// path, or a prefix ending in /*; To may use {uri}, {path} and {query}.
type RedirectRule struct {
	From string `json:"from"`
	To   string `json:"to"`
	Code int    `json:"code,omitempty"`
}

// RewriteRule serves a path from another one without the browser seeing
// it, such as a front controller. To may use {path} and {query}.
type RewriteRule struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// ProtectedPath asks for a username and password under a path.
type ProtectedPath struct {
	Path  string      `json:"path"`
	Realm string      `json:"realm,omitempty"`
	Users []BasicUser `json:"users"`
}

// BasicUser is someone who may open a protected path, with their password
// hashed with bcrypt.
type BasicUser struct {
	Username string `json:"username"`
	Hash     string `json:"hash"`
}

// HotlinkRule refuses files of some types to pages on other sites.
// Requests without a Referer, as from people opening the file themselves,
// always get through.
type HotlinkRule struct {
	Extensions []string `json:"extensions"`
	// Allow are more hosts whose pages may embed the files, besides the
	// route's own; *.example.com covers its subdomains.
	Allow []string `json:"allow,omitempty"`
}

// CORSRule lets pages of other origins call the site from browsers.
type CORSRule struct {
	// Origins are origins such as https://app.example.com, or * for any.
	Origins     []string `json:"origins"`
	Methods     []string `json:"methods,omitempty"`
	Headers     []string `json:"headers,omitempty"`
	Credentials bool     `json:"credentials,omitempty"`
	MaxAge      int      `json:"maxAge,omitempty"`
}

// CacheRule keeps answers the edge may reuse for everyone, so the site's
// application isn't asked for every request.
type CacheRule struct {
	// TTL is how long an answer is kept, unless the answer says shorter.
	TTL time.Duration `json:"ttl"`
	// BypassCookies are prefixes of cookie names that mark a signed-in
	// visitor, whose requests are never cached, such as
	// wordpress_logged_in_.
	BypassCookies []string `json:"bypassCookies,omitempty"`
	// Exclude are path prefixes that are never cached.
	Exclude []string `json:"exclude,omitempty"`
}

// ErrorPage replaces the body of answers with a status.
type ErrorPage struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
}

// Limits of rules.
const (
	maxRuleItems    = 200
	maxRuleBody     = 64 << 10
	maxRulePatterns = 50
	maxCacheTTL     = 7 * 24 * time.Hour
)

var (
	rulePathPattern   = lazyregexp.New(`^/[A-Za-z0-9._~!$&'()*+,;=:@%/-]*$`)
	extensionPattern  = lazyregexp.New(`^[a-z0-9]{1,10}$`)
	tokenPattern      = lazyregexp.New(`^[A-Za-z0-9!#$%&'*+.^_|~-]{1,64}$`)
	originPattern     = lazyregexp.New(`^(\*|https?://[a-z0-9.-]+(:[0-9]{1,5})?)$`)
	cookiePattern     = lazyregexp.New(`^[A-Za-z0-9!#$%&'*+.^_|~-]{1,64}$`)
	contentTypeRegexp = lazyregexp.New(`^[a-z]+/[a-z0-9.+-]+(; ?charset=[a-z0-9-]+)?$`)
	usernamePattern   = lazyregexp.New(`^[^:\s]{1,64}$`)
	realmPattern      = lazyregexp.New(`^[^"\r\n\x00]{0,64}$`)
	bcryptPattern     = lazyregexp.New(`^\$2[aby]?\$[0-9]{2}\$[./A-Za-z0-9]{53}$`)
	placeholderWords  = lazyregexp.New(`\{[a-z]+\}`)
)

// checkRulePath checks a path pattern of a rule: a path starting with /,
// with * as a wildcard and no braces, which Caddy reads as placeholders.
func checkRulePath(what, p string) error {
	if len(p) > 256 || !rulePathPattern.MatchString(p) || strings.Contains(p, "..") {
		return fmt.Errorf("%s %q must be a path starting with /", what, p)
	}
	return nil
}

// checkAddresses checks addresses and networks of a rule.
func checkAddresses(what string, list []string) error {
	if len(list) > maxRulePatterns*4 {
		return fmt.Errorf("%s has more than %d addresses", what, maxRulePatterns*4)
	}
	for _, a := range list {
		if _, err := netip.ParsePrefix(a); err == nil {
			continue
		}
		if _, err := netip.ParseAddr(a); err == nil {
			continue
		}
		return fmt.Errorf("%s: %q isn't an address or network", what, a)
	}
	return nil
}

// checkTarget checks a redirect's or rewrite's target: placeholders other
// than the ones named are refused, since Caddy would expand them.
func checkTarget(what, to string, allowed ...string) error {
	if to == "" || len(to) > 2048 || strings.ContainsAny(to, "\x00\r\n\\") {
		return fmt.Errorf("%s needs a target on one line", what)
	}
	rest := to
	for _, word := range placeholderWords.FindAllString(to, -1) {
		if !slices.Contains(allowed, word) {
			return fmt.Errorf("%s: %s isn't a placeholder rules can use", what, word)
		}
		rest = strings.ReplaceAll(rest, word, "")
	}
	if strings.ContainsAny(rest, "{}") {
		return fmt.Errorf("%s: braces only go around {uri}, {path} or {query}", what)
	}
	return nil
}

// Validate checks rules.
func (r *Rules) Validate() error {
	if r == nil {
		return nil
	}
	if p := r.Bots; p != nil {
		for _, a := range []BotAction{p.Search, p.AI, p.Other} {
			if a != "" && a != BotAllow && a != BotLimit && a != BotBlock {
				return fmt.Errorf("bot action %q", a)
			}
		}
		if p.Limit < 0 || p.Limit > 100000 {
			return fmt.Errorf("bot limit %d must be between 1 and 100000 requests a minute", p.Limit)
		}
		for _, names := range [][]string{p.UserAgents.Search, p.UserAgents.AI, p.UserAgents.Other} {
			if len(names) > maxBotUserAgents {
				return fmt.Errorf("more than %d user agents added to a class of bots", maxBotUserAgents)
			}
			for _, name := range names {
				if !ValidBotUserAgent(name) {
					return fmt.Errorf("bot user agent %q", name)
				}
			}
		}
	}
	if len(r.Access) > maxRuleItems {
		return fmt.Errorf("more than %d address rules", maxRuleItems)
	}
	for _, a := range r.Access {
		if a.Path != "" {
			if err := checkRulePath("access path", a.Path); err != nil {
				return err
			}
		}
		if len(a.Allow) == 0 && len(a.Deny) == 0 {
			return fmt.Errorf("an address rule needs addresses to allow or deny")
		}
		if err := checkAddresses("allowed addresses", a.Allow); err != nil {
			return err
		}
		if err := checkAddresses("denied addresses", a.Deny); err != nil {
			return err
		}
	}
	switch r.WAF {
	case WAFOff, WAFDetect, WAFBlock:
	default:
		return fmt.Errorf("firewall mode %q", r.WAF)
	}
	if len(r.ErrorTemplate) > maxRuleBody {
		return fmt.Errorf("the error template is larger than %d bytes", maxRuleBody)
	}
	if m := r.Maintenance; m != nil {
		if len(m.Body) > maxRuleBody {
			return fmt.Errorf("the maintenance page is larger than %d bytes", maxRuleBody)
		}
		if m.Page != "" && m.Page != PageMaintenance && m.Page != PageSuspended {
			return fmt.Errorf("the maintenance page's words %q", m.Page)
		}
		if err := checkAddresses("addresses let through maintenance", m.AllowFrom); err != nil {
			return err
		}
		if m.RetryAfter < 0 || m.RetryAfter > 7*24*3600 {
			return fmt.Errorf("retry after %d seconds", m.RetryAfter)
		}
	}
	if len(r.Answers) > maxRulePatterns {
		return fmt.Errorf("more than %d fixed answers", maxRulePatterns)
	}
	for _, a := range r.Answers {
		if err := checkRulePath("answer path", a.Path); err != nil {
			return err
		}
		if strings.Contains(a.Path, "*") {
			return fmt.Errorf("answer path %q must be a single path", a.Path)
		}
		if a.ContentType != "" && !contentTypeRegexp.MatchString(a.ContentType) {
			return fmt.Errorf("content type %q", a.ContentType)
		}
		if len(a.Body) > maxRuleBody {
			return fmt.Errorf("the answer at %s is larger than %d bytes", a.Path, maxRuleBody)
		}
	}
	if len(r.Redirects) > maxRuleItems {
		return fmt.Errorf("more than %d redirects", maxRuleItems)
	}
	for _, rd := range r.Redirects {
		if err := checkRulePath("redirect source", rd.From); err != nil {
			return err
		}
		if err := checkTarget("redirect of "+rd.From, rd.To, "{uri}", "{path}", "{query}"); err != nil {
			return err
		}
		if rd.Code != 0 && (rd.Code < 300 || rd.Code > 308) {
			return fmt.Errorf("redirect of %s: status %d isn't a redirect", rd.From, rd.Code)
		}
	}
	if len(r.Rewrites) > maxRuleItems {
		return fmt.Errorf("more than %d rewrites", maxRuleItems)
	}
	for _, rw := range r.Rewrites {
		if err := checkRulePath("rewrite source", rw.From); err != nil {
			return err
		}
		if err := checkTarget("rewrite of "+rw.From, rw.To, "{path}", "{query}"); err != nil {
			return err
		}
		if !strings.HasPrefix(rw.To, "/") {
			return fmt.Errorf("rewrite of %s must point to a path on the site", rw.From)
		}
	}
	if len(r.Protected) > maxRulePatterns {
		return fmt.Errorf("more than %d protected paths", maxRulePatterns)
	}
	for _, p := range r.Protected {
		if err := checkRulePath("protected path", p.Path); err != nil {
			return err
		}
		if !realmPattern.MatchString(p.Realm) {
			return fmt.Errorf("the realm of %s", p.Path)
		}
		if len(p.Users) == 0 || len(p.Users) > maxRuleItems {
			return fmt.Errorf("protected path %s needs between 1 and %d users", p.Path, maxRuleItems)
		}
		for _, u := range p.Users {
			if !usernamePattern.MatchString(u.Username) || !bcryptPattern.MatchString(u.Hash) {
				return fmt.Errorf("protected path %s: user %q needs a name and a bcrypt hash", p.Path, u.Username)
			}
		}
	}
	if h := r.Hotlink; h != nil {
		if len(h.Extensions) == 0 || len(h.Extensions) > maxRulePatterns {
			return fmt.Errorf("hotlink protection needs between 1 and %d file types", maxRulePatterns)
		}
		for _, x := range h.Extensions {
			if !extensionPattern.MatchString(x) {
				return fmt.Errorf("file type %q", x)
			}
		}
		for _, host := range h.Allow {
			if !hostPattern.MatchString(host) {
				return fmt.Errorf("allowed host %q", host)
			}
		}
	}
	if c := r.CORS; c != nil {
		if len(c.Origins) == 0 || len(c.Origins) > maxRulePatterns {
			return fmt.Errorf("CORS needs between 1 and %d origins", maxRulePatterns)
		}
		for _, o := range c.Origins {
			if !originPattern.MatchString(o) {
				return fmt.Errorf("origin %q", o)
			}
			if o == "*" && c.Credentials {
				return fmt.Errorf("browsers refuse credentials for any origin; name the origins")
			}
		}
		for _, m := range append(slices.Clone(c.Methods), c.Headers...) {
			if !tokenPattern.MatchString(m) {
				return fmt.Errorf("CORS method or header %q", m)
			}
		}
		if c.MaxAge < 0 || c.MaxAge > 86400 {
			return fmt.Errorf("CORS max age %d", c.MaxAge)
		}
	}
	if c := r.Cache; c != nil {
		if c.TTL <= 0 || c.TTL > maxCacheTTL {
			return fmt.Errorf("the cache keeps answers between a second and %s", maxCacheTTL)
		}
		for _, name := range c.BypassCookies {
			if !cookiePattern.MatchString(name) {
				return fmt.Errorf("cookie %q", name)
			}
		}
		for _, p := range c.Exclude {
			if err := checkRulePath("excluded path", p); err != nil {
				return err
			}
		}
	}
	seen := map[int]bool{}
	for _, p := range r.ErrorPages {
		if p.Status < 400 || p.Status > 599 || seen[p.Status] {
			return fmt.Errorf("error page for status %d", p.Status)
		}
		seen[p.Status] = true
		if len(p.Body) > maxRuleBody {
			return fmt.Errorf("the error page for %d is larger than %d bytes", p.Status, maxRuleBody)
		}
	}
	return nil
}

// errorPage returns the page for a status.
func (r *Rules) errorPage(status int) (string, bool) {
	if r == nil {
		return "", false
	}
	for _, p := range r.ErrorPages {
		if p.Status == status {
			return p.Body, true
		}
	}
	return "", false
}

// pathMatchers turns a rule's path into Caddy's path matcher: the path
// itself and, unless it has a wildcard, what is below it.
func pathMatchers(p string) []string {
	if p == "" || p == "/" {
		return []string{"*"}
	}
	if strings.Contains(p, "*") {
		return []string{p}
	}
	p = strings.TrimSuffix(p, "/")
	return []string{p, p + "/*"}
}

// replaceRuleTarget turns the placeholders rules may use into Caddy's and
// escapes every other brace.
func replaceRuleTarget(to string) string {
	out := escapePlaceholders(to)
	for word, caddy := range map[string]string{
		`\{uri\}`: "{http.request.uri}", `\{path\}`: "{http.request.uri.path}", `\{query\}`: "{http.request.uri.query}",
	} {
		out = strings.ReplaceAll(out, word, caddy)
	}
	return out
}

// forbidden refuses a request with a page in the route's look.
func forbidden(page, look string) json.RawMessage {
	return pageModule(http.StatusForbidden, page, look, 0)
}

func addressRanges(list []string) obj {
	return obj{"remote_ip": obj{"ranges": list}}
}

// compileRules turns a route's rules into Caddy routes that run before its
// handler. Routes that answer end the request; the others pass it on.
func (e *Edge) compileRules(r Route) caddyhttp.RouteList {
	rules := r.Rules
	if rules == nil {
		return nil
	}
	var out caddyhttp.RouteList
	add := func(match []caddy0, handlers ...json.RawMessage) {
		out = append(out, caddyhttp.Route{MatcherSetsRaw: matchers(match...), HandlersRaw: handlers})
	}
	if p := rules.Bots; p != nil {
		add(nil, module("racksail_bots", obj{
			"search": p.Search, "ai": p.AI, "other": p.Other, "limit": p.Limit, "userAgents": p.UserAgents, "look": rules.ErrorTemplate,
		}))
	}
	for _, a := range rules.Access {
		base := obj{}
		if a.Path != "" {
			base["path"] = pathMatchers(a.Path)
		}
		if len(a.Deny) > 0 {
			m := obj{}
			for k, v := range base {
				m[k] = v
			}
			m["remote_ip"] = obj{"ranges": a.Deny}
			add([]caddy0{m}, forbidden(PageAddress, rules.ErrorTemplate))
		}
		if len(a.Allow) > 0 {
			m := obj{}
			for k, v := range base {
				m[k] = v
			}
			m["not"] = []obj{addressRanges(a.Allow)}
			add([]caddy0{m}, forbidden(PageAddress, rules.ErrorTemplate))
		}
	}
	if rules.WAF != WAFOff {
		add(nil, module("racksail_waf", obj{"instance": e.id, "mode": rules.WAF, "owner": r.Owner, "look": rules.ErrorTemplate}))
	}
	if m := rules.Maintenance; m != nil {
		var match []caddy0
		if len(m.AllowFrom) > 0 {
			match = []caddy0{{"not": []obj{addressRanges(m.AllowFrom)}}}
		}
		page := m.Page
		if page == "" {
			page = PageMaintenance
		}
		add(match, pageModule(http.StatusServiceUnavailable, page, m.Body, m.RetryAfter))
	}
	for _, a := range rules.Answers {
		ct := a.ContentType
		if ct == "" {
			ct = "text/plain; charset=utf-8"
		}
		add([]caddy0{{"path": []string{a.Path}}}, module("static_response", obj{
			"status_code": strconv.Itoa(http.StatusOK), "headers": http.Header{"Content-Type": {ct}}, "body": escapePlaceholders(a.Body),
		}))
	}
	for _, rd := range rules.Redirects {
		code := rd.Code
		if code == 0 {
			code = http.StatusMovedPermanently
		}
		add([]caddy0{{"path": []string{rd.From}}}, module("static_response", obj{
			"status_code": strconv.Itoa(code), "headers": http.Header{"Location": {replaceRuleTarget(rd.To)}},
		}))
	}
	for _, p := range rules.Protected {
		var accounts []obj
		for _, u := range p.Users {
			accounts = append(accounts, obj{"username": u.Username, "password": u.Hash})
		}
		realm := p.Realm
		if realm == "" {
			realm = "Restricted"
		}
		add([]caddy0{{"path": pathMatchers(p.Path)}}, module("authentication", obj{"providers": obj{"http_basic": obj{
			"accounts": accounts, "realm": realm, "hash": obj{"algorithm": "bcrypt"}, "hash_cache": obj{},
		}}}))
	}
	if h := rules.Hotlink; h != nil {
		var files []string
		for _, x := range h.Extensions {
			files = append(files, "*."+x)
		}
		var allowed []string
		for _, host := range append(slices.Clone(r.Hosts), h.Allow...) {
			if host == CatchAll {
				continue
			}
			if strings.HasPrefix(host, "*.") {
				allowed = append(allowed, "*"+host[1:]+"/*", "*"+host[1:])
				continue
			}
			allowed = append(allowed, "*//"+host+"/*", "*//"+host)
		}
		match := obj{"path": files, "header": http.Header{"Referer": {"*"}}}
		if len(allowed) > 0 {
			match["not"] = []obj{{"header": http.Header{"Referer": allowed}}}
		}
		add([]caddy0{match}, forbidden(PageHotlink, rules.ErrorTemplate))
	}
	if c := rules.CORS; c != nil {
		out = append(out, corsRoutes(c)...)
	}
	if c := rules.Cache; c != nil {
		add(nil, module("racksail_cache", obj{
			"instance": e.id, "owner": r.Owner, "ttl": seconds(c.TTL), "bypass_cookies": c.BypassCookies, "exclude": c.Exclude,
		}))
	}
	for _, rw := range rules.Rewrites {
		add([]caddy0{{"path": []string{rw.From}}}, module("rewrite", obj{"uri": replaceRuleTarget(rw.To)}))
	}
	return out
}

// caddy0 is one matcher set before it is marshalled.
type caddy0 = obj

// corsRoutes answers preflight requests from allowed origins and adds the
// headers browsers look for to the other answers.
func corsRoutes(c *CORSRule) caddyhttp.RouteList {
	methods := c.Methods
	if len(methods) == 0 {
		methods = []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}
	}
	var out caddyhttp.RouteList
	for _, origin := range c.Origins {
		allow := origin
		originMatch := []string{origin}
		if origin == "*" {
			originMatch = []string{"*"}
		}
		headers := http.Header{
			"Access-Control-Allow-Origin": {allow},
			"Vary":                        {"Origin"},
		}
		if c.Credentials {
			headers.Set("Access-Control-Allow-Credentials", "true")
		}
		preflight := headers.Clone()
		preflight.Set("Access-Control-Allow-Methods", strings.Join(methods, ", "))
		if len(c.Headers) > 0 {
			preflight.Set("Access-Control-Allow-Headers", strings.Join(c.Headers, ", "))
		}
		if c.MaxAge > 0 {
			preflight.Set("Access-Control-Max-Age", strconv.Itoa(c.MaxAge))
		}
		out = append(out,
			caddyhttp.Route{
				MatcherSetsRaw: matchers(obj{
					"method": []string{http.MethodOptions},
					"header": http.Header{"Origin": originMatch, "Access-Control-Request-Method": {"*"}},
				}),
				HandlersRaw: []json.RawMessage{module("static_response", obj{
					"status_code": strconv.Itoa(http.StatusNoContent), "headers": preflight,
				})},
			},
			caddyhttp.Route{
				MatcherSetsRaw: matchers(obj{"header": http.Header{"Origin": originMatch}}),
				HandlersRaw:    []json.RawMessage{module("headers", obj{"response": obj{"set": headers, "deferred": true}})},
			},
		)
	}
	return out
}

// errorPagesHandler replaces the bodies of error answers from the route's
// handler with the rules' pages, keeping their status.
func errorPagesHandler(rules *Rules) json.RawMessage {
	if rules == nil || len(rules.ErrorPages) == 0 {
		return nil
	}
	var handle []obj
	for _, p := range rules.ErrorPages {
		handle = append(handle, obj{
			"match": obj{"status_code": []int{p.Status}},
			"routes": caddyhttp.RouteList{{HandlersRaw: []json.RawMessage{
				// The intercepted answer's headers are still set; those
				// that describe its body would describe the page wrongly.
				module("headers", obj{"response": obj{"delete": []string{
					"Content-Length", "Content-Encoding", "Content-Type", "Etag", "Last-Modified", "Content-Range",
				}}}),
				module("static_response", obj{
					"status_code": strconv.Itoa(p.Status),
					"headers":     http.Header{"Content-Type": {"text/html; charset=utf-8"}, "Cache-Control": {"no-store"}},
					"body":        escapePlaceholders(p.Body),
				}),
			}}},
		})
	}
	return module("intercept", obj{"handle_response": handle})
}
