package edge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// HandlerType is what a route does with a request.
type HandlerType string

// Handler types.
const (
	HandleStatic   HandlerType = "static"
	HandleProxy    HandlerType = "proxy"
	HandleFastCGI  HandlerType = "fastcgi"
	HandleRedirect HandlerType = "redirect"
	HandleRespond  HandlerType = "respond"
	// HandlePreview serves another route's site at names of its own; see
	// Preview.
	HandlePreview HandlerType = "preview"
)

// Upstream is a backend a route sends requests to.
type Upstream struct {
	// Network is tcp or unix.
	Network string `json:"network" enum:"tcp,unix"`
	// Address is host:port for tcp and a socket path for unix.
	Address string `json:"address"`
	Weight  int    `json:"weight,omitempty"`
	// TLS speaks HTTPS to an upstream on this machine, such as the panel,
	// trusting its certificate since nothing else can answer on loopback.
	TLS bool `json:"tls,omitempty" doc:"Speak HTTPS to an upstream on a loopback address"`
}

func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Handler says how a route answers.
type Handler struct {
	Type HandlerType `json:"type" enum:"static,proxy,fastcgi,redirect,respond,preview"`
	// Root is the document root for static files and FastCGI scripts.
	Root string `json:"root,omitempty"`
	// Within is a directory that holds Root and that every file the edge
	// serves from it must be found in, wherever links on the way lead: for
	// a root whose owner can change it, such as a site's in its account's
	// directory, since the edge may read other accounts' sites too. It is
	// one its owner can't replace, such as the account's directory itself.
	Within    string     `json:"within,omitempty" doc:"A directory holding the root that every file served from it must be in, wherever links lead; one its owner can't replace"`
	Upstreams []Upstream `json:"upstreams,omitempty"`
	// Index is the front controller for FastCGI, such as index.php.
	Index string `json:"index,omitempty"`
	// Fronts are other front controllers for FastCGI, each taking in
	// Index's place the paths that don't exist below its own.
	Fronts []Front `json:"fronts,omitempty" doc:"Other front controllers for FastCGI, each taking the paths that don't exist below its own"`
	// SplitPath ends FastCGI script names, .php by default.
	SplitPath []string `json:"splitPath,omitempty" doc:"Extensions that end a FastCGI script name; .php by default"`
	// Env adds FastCGI parameters, such as APP_ENV.
	Env map[string]string `json:"env,omitempty" doc:"Extra FastCGI parameters"`
	// Fallback is served for static paths that don't exist, such as
	// /index.html for an application that routes in the browser.
	Fallback string `json:"fallback,omitempty" doc:"File served when a static path doesn't exist"`
	// StripPath removes the route's path prefix before proxying.
	StripPath bool `json:"stripPath,omitempty" doc:"Remove the route's path prefix before proxying"`
	// HealthPath has the edge check each of several upstreams there, and go
	// round those that fail. A lone upstream isn't checked.
	HealthPath string `json:"healthPath,omitempty" doc:"Path upstreams answer health checks on, when there are several"`
	// To is where a redirect points; it may end with {uri}.
	To   string `json:"to,omitempty"`
	Code int    `json:"code,omitempty"`
	Body string `json:"body,omitempty"`
	// WakeTimeout allows a sleeping, socket-activated upstream time to start
	// on the first request.
	WakeTimeout time.Duration `json:"wakeTimeout,omitempty"`
	// Preview is what a preview route shows.
	Preview *Preview `json:"preview,omitempty" doc:"The site a preview route shows, by the names that stand for its own"`
}

// Front is a FastCGI front controller for the paths below one that don't
// exist, such as Magento's get.php, which makes the images missing below
// /media/ when they are first asked for.
type Front struct {
	// Path ends with a slash.
	Path  string `json:"path" doc:"The path below which it takes what doesn't exist, ending with a slash" example:"/media/"`
	Index string `json:"index" doc:"The script, a file name in the root" example:"get.php"`
}

// maxFronts bounds a handler's front controllers.
const maxFronts = 8

// TLSMode says how a route gets its certificate.
type TLSMode string

// TLS modes.
const (
	TLSAuto        TLSMode = "auto"
	TLSOnDemand    TLSMode = "on-demand"
	TLSCertificate TLSMode = "certificate"
	TLSOff         TLSMode = "off"
	// TLSBundle has the edge obtain and renew one certificate for every
	// host of the route, which services other than the edge that answer on
	// those names, such as mail, take from it (Edge.RouteCertificate). The
	// edge serves the route with it too.
	TLSBundle TLSMode = "bundle"
)

// TLS configures HTTPS for a route.
type TLS struct {
	Mode TLSMode `json:"mode" enum:"auto,on-demand,certificate,off,bundle"`
	// Certificate names an installed certificate for the certificate mode.
	Certificate string `json:"certificate,omitempty"`
	// Ask has the panel approve every name before an on-demand certificate
	// is obtained for it, for routes that match names nobody listed, such
	// as customers' own domains on a catch-all route.
	Ask bool `json:"ask,omitempty" doc:"Ask the panel before obtaining an on-demand certificate for a name"`
}

// Header is a response header a route adds.
type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Auth has the edge ask the panel about every request of a route before
// its handler sees it (forward authentication), for web interfaces people
// reach only once the panel has signed them in.
type Auth struct {
	// Panel is where the panel answers the edge: its edge-facing socket, or
	// its own port on a loopback address.
	Panel Upstream `json:"panel"`
	// Check is the path and query the edge asks the panel at, as a GET,
	// with the request's method and address in X-Forwarded-Method and
	// X-Forwarded-Uri. An answer of 2xx lets the request through with the
	// headers Headers names taken from it; any other is what the client
	// gets, such as a redirect to sign in.
	Check string `json:"check"`
	// SignIn is the path, below the route's own, where the panel's sign-in
	// sends the browser back with a one-time code. The edge passes those
	// requests to the panel at SignInTo, with their query, without asking
	// it first.
	SignIn   string `json:"signIn"`
	SignInTo string `json:"signInTo"`
	// Headers are what the panel's answer says about the person, such as
	// Remote-User. The edge removes any of them a client sent, also spelled
	// with underscores, which some servers read as the same, so only the
	// panel's reach the upstream.
	Headers []string `json:"headers,omitempty"`
	// Cookie is the cookie the panel's sign-in sets on the route's hosts,
	// which the edge keeps from the upstream.
	Cookie string `json:"cookie,omitempty"`
}

var (
	authCookiePattern = lazyregexp.New(`^[A-Za-z0-9_-]{1,64}$`)
	// checkPattern is a path with an optional query of the characters a
	// URL's query has without escapes and percent-escapes, and no braces,
	// which Caddy would read as placeholders.
	checkPattern = lazyregexp.New(`^/[A-Za-z0-9._~!$&'()*+,;=:@%/-]*(\?[A-Za-z0-9._~!$&'()*+,;=:@%/?-]*)?$`)
)

// maxAuthHeaders bounds the headers a route's check passes on.
const maxAuthHeaders = 16

// validate checks a route's forward authentication: the panel on this
// machine, clean paths and the headers and cookie it names.
func (a *Auth) validate(route string) error {
	switch a.Panel.Network {
	case "unix":
		if !cleanFSPath(a.Panel.Address) {
			return fmt.Errorf("route %s: the panel's socket %q must be absolute", route, a.Panel.Address)
		}
	case "tcp":
		host, port, err := net.SplitHostPort(a.Panel.Address)
		if err != nil || port == "" || !loopbackHost(host) {
			return fmt.Errorf("route %s: the panel is asked on this machine, at a socket or a loopback address, not %q", route, a.Panel.Address)
		}
	default:
		return fmt.Errorf("route %s: the panel's network %q", route, a.Panel.Network)
	}
	if a.Panel.Weight != 0 {
		return fmt.Errorf("route %s: the panel is one upstream, without a weight", route)
	}
	path, _, _ := strings.Cut(a.Check, "?")
	switch {
	case len(a.Check) > 2048 || !checkPattern.MatchString(a.Check) || !cleanURLPath(path):
		return fmt.Errorf("route %s: the check %q must be a clean path, with its query", route, a.Check)
	case !cleanURLPath(a.SignIn) || a.SignIn == "/":
		return fmt.Errorf("route %s: the sign-in path %q must be a clean path below the route's", route, a.SignIn)
	case !cleanURLPath(a.SignInTo):
		return fmt.Errorf("route %s: the panel's sign-in path %q must be a clean path", route, a.SignInTo)
	case len(a.Headers) > maxAuthHeaders:
		return fmt.Errorf("route %s: the check passes on more than %d headers", route, maxAuthHeaders)
	case a.Cookie != "" && !authCookiePattern.MatchString(a.Cookie):
		return fmt.Errorf("route %s: cookie %q", route, a.Cookie)
	}
	for _, h := range a.Headers {
		if !headerPattern.MatchString(h) {
			return fmt.Errorf("route %s: the check's header %q", route, h)
		}
	}
	return nil
}

// Route sends requests for some hosts, or at a port of its own, and a path
// prefix to a handler.
type Route struct {
	// ID names the route within its owner, such as "main" or "webmail".
	ID    string   `json:"id"`
	Owner store.ID `json:"owner"`
	// Hosts are names, wildcards such as *.example.com, IP addresses, or
	// "*" for any name no other route has.
	Hosts []string `json:"hosts"`
	// Port, in place of hosts, has the edge listen on a port for the route,
	// over HTTPS with the panel's certificate (PanelTLS), and answer there
	// whatever name or address of the server people use. Nothing else is
	// served on that port, and the route on no other.
	Port     int      `json:"port,omitempty" minimum:"1024" maximum:"65535" doc:"A port of the server the edge serves the route at in place of hosts, whatever name or address it is reached by"`
	Path     string   `json:"path,omitempty"`
	Priority int      `json:"priority,omitempty"`
	Handler  Handler  `json:"handler"`
	TLS      TLS      `json:"tls"`
	Headers  []Header `json:"headers,omitempty"`
	// Auth has the panel decide on every request first, before the
	// route's rules.
	Auth *Auth `json:"auth,omitempty" doc:"Ask the panel about every request first"`
	// Passive routes are served only while the table has other routes with
	// hosts, so they never start the edge on their own, nor have it listen
	// on its own ports. The panel's own hostname is one.
	Passive bool `json:"passive,omitempty" doc:"Serve only while other routes with hosts exist"`
	// Rules adjust how the route answers before its handler does, such as
	// a site's redirects, protected paths and page cache.
	Rules *Rules `json:"rules,omitempty" doc:"What the edge does before the handler answers"`
	// SignIns names the sign-ins the route's upstream asks for, which the
	// edge logs when they fail, for the brute-force watchers: AppWebDAV
	// for HTTP sign-ins. Elsewhere it watches WordPress's.
	SignIns string `json:"signIns,omitempty" enum:"webdav" doc:"The sign-ins the upstream asks for, which the edge logs when they fail"`
}

// CatchAll is the host of a route that answers names no other route has.
const CatchAll = "*"

// Limits of a route.
const (
	maxHosts       = 100
	maxUpstreams   = 64
	maxHeaders     = 50
	maxWakeTimeout = 10 * time.Minute
)

var (
	hostPattern    = lazyregexp.New(`^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)*[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	routeIDPattern = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,62}$`)
	headerPattern  = lazyregexp.New(`^[A-Za-z0-9-]{1,64}$`)
	envPattern     = lazyregexp.New(`^[A-Z_][A-Z0-9_]{0,63}$`)
	splitPattern   = lazyregexp.New(`^\.[a-z0-9]{1,15}$`)
	certPattern    = lazyregexp.New(`^[a-z0-9][a-z0-9._-]{0,127}$`)
)

// cleanURLPath reports whether p is a clean path starting with /. Braces
// are refused because Caddy would read them as placeholders.
func cleanURLPath(p string) bool {
	return strings.HasPrefix(p, "/") && path.Clean(p) == p && !strings.ContainsAny(p, "\x00\r\n{}")
}

// ValidPath reports whether a web interface can be served under p: a clean
// path and nothing else, so no query, no spaces and no braces.
func ValidPath(p string) bool {
	return cleanURLPath(p) && !strings.ContainsFunc(p, func(r rune) bool {
		return r <= ' ' || r == 0x7f || r == '?' || r == '#' || r == '\\'
	})
}

// ValidHealthPath reports whether the edge can check an upstream on p: a
// valid path, or one with a slash after it, since some applications answer
// only there.
func ValidHealthPath(p string) bool {
	if p == "/" {
		return true
	}
	p = strings.TrimSuffix(p, "/")
	return p != "/" && ValidPath(p)
}

// scriptName reports whether s is a file name FastCGI can be given as a
// script in a route's root.
func scriptName(s string) bool {
	return s != "" && !strings.ContainsAny(s, "/\x00\r\n{}") && s != "." && s != ".."
}

// cleanFSPath reports whether p is an absolute, clean filesystem path
// without the braces of Caddy's placeholders.
func cleanFSPath(p string) bool {
	return path.IsAbs(p) && path.Clean(p) == p && !strings.ContainsAny(p, "\x00\r\n{}")
}

// Validate checks a route.
func (r Route) Validate() error {
	if !routeIDPattern.MatchString(r.ID) {
		return fmt.Errorf("route id %q", r.ID)
	}
	if !r.Owner.Valid() {
		return fmt.Errorf("route %s: owner %q isn't an id", r.ID, r.Owner)
	}
	switch {
	case r.Port != 0:
		if err := r.validatePort(); err != nil {
			return err
		}
	case len(r.Hosts) == 0 || len(r.Hosts) > maxHosts:
		return fmt.Errorf("route %s needs between 1 and %d hosts", r.ID, maxHosts)
	}
	for _, h := range r.Hosts {
		switch {
		case h == CatchAll:
			// A catch-all route can only get certificates the panel
			// approves name by name.
			if r.TLS.Mode != TLSOff && !(r.TLS.Mode == TLSOnDemand && r.TLS.Ask) {
				return fmt.Errorf("route %s: a catch-all route needs TLS off, or on-demand with ask", r.ID)
			}
		case hostPattern.MatchString(h), net.ParseIP(h) != nil:
		default:
			return fmt.Errorf("route %s: host %q", r.ID, h)
		}
	}
	if r.Path != "" && !cleanURLPath(r.Path) {
		return fmt.Errorf("route %s: path %q must be a clean prefix starting with /", r.ID, r.Path)
	}
	if len(r.Headers) > maxHeaders {
		return fmt.Errorf("route %s has more than %d headers", r.ID, maxHeaders)
	}
	for _, h := range r.Headers {
		if !headerPattern.MatchString(h.Name) || strings.ContainsAny(h.Value, "\r\n\x00") || len(h.Value) > 4096 {
			return fmt.Errorf("route %s: header %q", r.ID, h.Name)
		}
	}
	switch r.TLS.Mode {
	case TLSAuto, TLSOnDemand, TLSOff, "":
	case TLSCertificate:
		if !certPattern.MatchString(r.TLS.Certificate) {
			return fmt.Errorf("route %s: the certificate mode needs a certificate name", r.ID)
		}
	case TLSBundle:
		// One certificate has every host, so they are names one issuer
		// validates the same way: no wildcards, addresses or catch-all.
		for _, h := range r.Hosts {
			if h == CatchAll || strings.HasPrefix(h, "*.") || net.ParseIP(h) != nil {
				return fmt.Errorf("route %s: a bundle's hosts are names, not %q", r.ID, h)
			}
		}
	default:
		return fmt.Errorf("route %s: TLS mode %q", r.ID, r.TLS.Mode)
	}
	if r.Auth != nil {
		if err := r.Auth.validate(r.ID); err != nil {
			return err
		}
	}
	if r.TLS.Ask && r.TLS.Mode != TLSOnDemand {
		return fmt.Errorf("route %s: only on-demand certificates are asked for", r.ID)
	}
	if r.SignIns != "" && r.SignIns != AppWebDAV {
		return fmt.Errorf("route %s: the edge doesn't watch sign-ins of %q", r.ID, r.SignIns)
	}
	h := r.Handler
	switch h.Type {
	case HandleStatic:
		if !cleanFSPath(h.Root) {
			return fmt.Errorf("route %s: static files need an absolute root", r.ID)
		}
		if h.Fallback != "" && !cleanURLPath(h.Fallback) {
			return fmt.Errorf("route %s: fallback %q must be a path starting with /", r.ID, h.Fallback)
		}
	case HandleFastCGI:
		if !cleanFSPath(h.Root) || len(h.Upstreams) == 0 {
			return fmt.Errorf("route %s: FastCGI needs an absolute root and an upstream", r.ID)
		}
		if h.Index != "" && !scriptName(h.Index) {
			return fmt.Errorf("route %s: index %q must be a file name", r.ID, h.Index)
		}
		if len(h.Fronts) > maxFronts {
			return fmt.Errorf("route %s: more than %d front controllers", r.ID, maxFronts)
		}
		for _, f := range h.Fronts {
			if !strings.HasSuffix(f.Path, "/") || len(f.Path) < 3 || !cleanURLPath(strings.TrimSuffix(f.Path, "/")) || strings.ContainsAny(f.Path, "*?[]\\") {
				return fmt.Errorf("route %s: a front controller's path %q must be a path ending with a slash", r.ID, f.Path)
			}
			if !scriptName(f.Index) {
				return fmt.Errorf("route %s: front controller %q must be a file name", r.ID, f.Index)
			}
		}
		for _, s := range h.SplitPath {
			if !splitPattern.MatchString(s) {
				return fmt.Errorf("route %s: split path %q", r.ID, s)
			}
		}
		for k, v := range h.Env {
			if !envPattern.MatchString(k) || strings.ContainsAny(v, "\x00\r\n") || len(v) > 4096 {
				return fmt.Errorf("route %s: FastCGI parameter %q", r.ID, k)
			}
		}
	case HandleProxy:
		if len(h.Upstreams) == 0 {
			return fmt.Errorf("route %s: a proxy needs upstreams", r.ID)
		}
	case HandleRedirect:
		if h.To == "" || strings.ContainsAny(h.To, "\r\n\x00") || (h.Code != 0 && (h.Code < 300 || h.Code > 308)) {
			return fmt.Errorf("route %s: a redirect needs a target and a 3xx code", r.ID)
		}
	case HandleRespond:
		if h.Code != 0 && (h.Code < 200 || h.Code > 599) {
			return fmt.Errorf("route %s: status %d", r.ID, h.Code)
		}
		if len(h.Body) > 64<<10 {
			return fmt.Errorf("route %s: the body is larger than 64 KiB", r.ID)
		}
	case HandlePreview:
		if err := r.validatePreview(); err != nil {
			return err
		}
	default:
		return fmt.Errorf("route %s: handler type %q", r.ID, h.Type)
	}
	if h.Preview != nil && h.Type != HandlePreview {
		return fmt.Errorf("route %s: only a preview route shows another site", r.ID)
	}
	if h.Within != "" {
		switch {
		case h.Type != HandleStatic && h.Type != HandleFastCGI:
			return fmt.Errorf("route %s: only static and FastCGI roots are kept within a directory", r.ID)
		case !cleanFSPath(h.Within) || h.Within == "/" || !within(h.Root, h.Within):
			return fmt.Errorf("route %s: the root %s must be inside %q", r.ID, h.Root, h.Within)
		}
	}
	if h.HealthPath != "" && !ValidHealthPath(h.HealthPath) {
		return fmt.Errorf("route %s: health path %q isn't a clean path", r.ID, h.HealthPath)
	}
	if err := r.Rules.Validate(); err != nil {
		return fmt.Errorf("route %s: %w", r.ID, err)
	}
	if h.WakeTimeout < 0 || h.WakeTimeout > maxWakeTimeout {
		return fmt.Errorf("route %s: wake timeout must be at most %s", r.ID, maxWakeTimeout)
	}
	if len(h.Upstreams) > maxUpstreams {
		return fmt.Errorf("route %s has more than %d upstreams", r.ID, maxUpstreams)
	}
	for _, u := range h.Upstreams {
		if u.TLS != h.Upstreams[0].TLS || (u.TLS && h.Type != HandleProxy) {
			return fmt.Errorf("route %s: every upstream of a proxy speaks HTTPS or none does", r.ID)
		}
	}
	for _, u := range h.Upstreams {
		if u.Weight < 0 || u.Weight > 100 {
			return fmt.Errorf("route %s: upstream weight %d must be between 0 and 100", r.ID, u.Weight)
		}
		switch u.Network {
		case "unix":
			if !cleanFSPath(u.Address) {
				return fmt.Errorf("route %s: socket %q must be absolute", r.ID, u.Address)
			}
		case "tcp":
			host, port, err := net.SplitHostPort(u.Address)
			if err != nil || host == "" || port == "" || strings.ContainsAny(u.Address, "/\x00 {}") {
				return fmt.Errorf("route %s: upstream %q isn't host:port", r.ID, u.Address)
			}
			if u.TLS && !loopbackHost(host) {
				return fmt.Errorf("route %s: HTTPS upstreams must be on a loopback address, not %s", r.ID, host)
			}
		default:
			return fmt.Errorf("route %s: upstream network %q", r.ID, u.Network)
		}
	}
	return nil
}

// validatePort checks a route at a port of its own: one the edge may
// listen on, without hosts, since it answers whatever name or address
// people use, and with the panel's certificate rather than one of its own.
func (r Route) validatePort() error {
	switch {
	case r.Port < 1024 || r.Port > 65535:
		return fmt.Errorf("route %s: port %d must be from 1024 to 65535", r.ID, r.Port)
	case len(r.Hosts) > 0:
		return fmt.Errorf("route %s: a route at a port of its own has no hosts", r.ID)
	case r.tlsMode() != TLSAuto || r.TLS.Ask:
		return fmt.Errorf("route %s: a route at a port of its own has the panel's certificate", r.ID)
	case r.Passive:
		return fmt.Errorf("route %s: a route at a port of its own isn't passive", r.ID)
	}
	return nil
}

// tlsMode is the route's TLS mode with the default filled in.
func (r Route) tlsMode() TLSMode {
	if r.TLS.Mode == "" {
		return TLSAuto
	}
	return r.TLS.Mode
}

// key identifies a route in the table.
func (r Route) key() string { return string(r.Owner) + "/" + r.ID }

// Router manages the routing table.
type Router interface {
	// SetRoutes replaces every route of an owner.
	SetRoutes(ctx context.Context, owner store.ID, routes []Route) error
	DeleteRoutes(ctx context.Context, owner store.ID) error
	Routes(ctx context.Context) ([]Route, error)
}

// CertificateKeeper is what the panel asks the edge about the
// certificates it keeps, besides its routes: Link and AdminClient for an
// edge in another process, and racksail dev's router for its own.
type CertificateKeeper interface {
	Certificates(ctx context.Context) ([]Certificate, error)
	// RouteCertificate returns a bundle route's certificate and key;
	// fs.ErrNotExist says there is none yet.
	RouteCertificate(ctx context.Context, owner store.ID, route string) (ExportedCertificate, error)
}

// CertificateRenewer is a Router whose edge renews a certificate it
// obtained when asked, ahead of its own schedule.
type CertificateRenewer interface {
	// RenewCertificate starts renewing the certificate of a subject an
	// auto route serves; fs.ErrNotExist says the edge keeps none for it.
	RenewCertificate(ctx context.Context, subject string) error
}

var (
	_ CertificateKeeper  = (*Link)(nil)
	_ CertificateKeeper  = (*AdminClient)(nil)
	_ CertificateRenewer = (*Link)(nil)
	_ CertificateRenewer = (*AdminClient)(nil)
)

// Table is the routing table. It is safe for concurrent use.
type Table struct {
	mu      sync.RWMutex
	byOwner map[store.ID][]Route
	sorted  []Route
	active  int
	named   int
	version uint64
	watch   []chan struct{}
	// look is the error template of the routes without one of their own
	// and of the pages for names no route serves: the server's theme's,
	// or Racksail's look when empty. lookSet says the panel set it, so a
	// look kept from an earlier run doesn't replace it.
	look    string
	lookSet bool
	// check refuses routes for reasons only the edge serving the table
	// knows, such as where its own files are.
	check func(Route) error
}

// checkWith has the table refuse the routes check refuses, besides those
// Route.Validate refuses.
func (t *Table) checkWith(check func(Route) error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.check = check
}

// validate checks a route with Validate and the table's own check.
func (t *Table) validate(r Route) error {
	if err := r.Validate(); err != nil {
		return err
	}
	t.mu.RLock()
	check := t.check
	t.mu.RUnlock()
	if check != nil {
		return check(r)
	}
	return nil
}

// NewTable returns an empty table.
func NewTable() *Table { return &Table{byOwner: map[store.ID][]Route{}} }

// ownedRoutes copies an owner's routes, filling in the owner, and checks
// them with validate.
func ownedRoutes(owner store.ID, routes []Route, validate func(Route) error) ([]Route, error) {
	if !owner.Valid() {
		return nil, fmt.Errorf("owner %q isn't an id", owner)
	}
	routes = append([]Route(nil), routes...)
	seen := map[string]bool{}
	for i := range routes {
		if routes[i].Owner == "" {
			routes[i].Owner = owner
		}
		if routes[i].Owner != owner {
			return nil, fmt.Errorf("route %s belongs to %s, not %s", routes[i].ID, routes[i].Owner, owner)
		}
		if err := validate(routes[i]); err != nil {
			return nil, err
		}
		if seen[routes[i].ID] {
			return nil, fmt.Errorf("route %s is listed twice for %s", routes[i].ID, owner)
		}
		seen[routes[i].ID] = true
	}
	return routes, nil
}

// SetRoutes implements Router.
func (t *Table) SetRoutes(ctx context.Context, owner store.ID, routes []Route) error {
	routes, err := ownedRoutes(owner, routes, t.validate)
	if err != nil {
		return err
	}
	t.mu.Lock()
	if len(routes) == 0 {
		delete(t.byOwner, owner)
	} else {
		t.byOwner[owner] = routes
	}
	t.rebuild()
	t.mu.Unlock()
	return nil
}

// DeleteRoutes implements Router.
func (t *Table) DeleteRoutes(ctx context.Context, owner store.ID) error {
	return t.SetRoutes(ctx, owner, nil)
}

// Routes implements Router, in matching order.
func (t *Table) Routes(ctx context.Context) ([]Route, error) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return append([]Route(nil), t.sorted...), nil
}

// LookSetter is a Router whose edge takes the look of its own pages for
// routes without an error template of their own, such as the panel's and
// publications', and for names no route serves.
type LookSetter interface {
	// SetLook sets that look: an error template with the marks a route's
	// Rules.ErrorTemplate has, or Racksail's look when empty.
	SetLook(ctx context.Context, look string) error
}

// LookKeeper is a LookSetter that keeps the look it was set to, such as
// the router of the panel's own edge, whose look the panel passes on to
// the edges of the cluster's other servers.
type LookKeeper interface {
	LookSetter
	// KeptLook returns the look last set, and whether one was.
	KeptLook() (string, bool)
}

var (
	_ LookKeeper = (*Table)(nil)
	_ LookKeeper = (*Link)(nil)
	_ LookSetter = (*AdminClient)(nil)
)

// checkLook checks a look as a route's error template is checked.
func checkLook(look string) error {
	if len(look) > MaxPage {
		return fmt.Errorf("the look of the edge's pages is %d bytes, more than %d", len(look), MaxPage)
	}
	if !utf8.ValidString(look) {
		return fmt.Errorf("the look of the edge's pages isn't valid UTF-8")
	}
	return nil
}

// SetLook implements LookSetter. The routes whose rules show it are
// compiled again with it.
func (t *Table) SetLook(ctx context.Context, look string) error {
	return t.setLook(look, true)
}

// restoreLook sets a look an earlier run kept, unless the panel set one
// meanwhile.
func (t *Table) restoreLook(look string) error {
	return t.setLook(look, false)
}

func (t *Table) setLook(look string, set bool) error {
	if err := checkLook(look); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !set && t.lookSet {
		return nil
	}
	t.lookSet = t.lookSet || set
	if t.look == look {
		return nil
	}
	t.look = look
	t.rebuild()
	return nil
}

// Look returns the look of the routes without one of their own, empty
// for Racksail's.
func (t *Table) Look() string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.look
}

// KeptLook implements LookKeeper: a look kept from an earlier run counts
// as set until the panel sets one.
func (t *Table) KeptLook() (string, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.look, t.lookSet || t.look != ""
}

// lookOf is the look of a route's pages: its own error template, else the
// table's look.
func (t *Table) lookOf(r Route) string {
	if look := r.look(); look != "" {
		return look
	}
	return t.Look()
}

// served is a route as the edge compiles it: rules without an error
// template of their own refuse requests in the table's look. A route
// without rules compiles nothing that shows a page, so it stays as it is
// and isn't compiled again when the look changes.
func (t *Table) served(r Route) Route {
	if r.Rules == nil || r.Rules.ErrorTemplate != "" {
		return r
	}
	look := t.Look()
	if look == "" {
		return r
	}
	rules := *r.Rules
	rules.ErrorTemplate = look
	r.Rules = &rules
	return r
}

// Len returns how many routes the table has.
func (t *Table) Len() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return len(t.sorted)
}

// Active returns how many routes aren't passive. The edge serves only
// while there is one.
func (t *Table) Active() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.active
}

// Named returns how many of the routes that aren't passive have hosts, not
// a port of their own. The edge listens on its own ports, 80 and 443 on a
// server, and serves the passive ones there, only while there is one.
func (t *Table) Named() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.named
}

// serving reports whether there is a route that isn't passive, and whether
// one of those has hosts, both at the same moment.
func (t *Table) serving() (active, named bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.active > 0, t.named > 0
}

// Version increases with every change.
func (t *Table) Version() uint64 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.version
}

// Changed returns a channel that is closed at the next change.
func (t *Table) Changed() <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	ch := make(chan struct{})
	t.watch = append(t.watch, ch)
	return ch
}

// rebuild orders routes for matching: higher priority, then longer paths,
// then exact hosts before wildcards. The caller holds t.mu.
func (t *Table) rebuild() {
	var all []Route
	active, named := 0, 0
	for _, rs := range t.byOwner {
		for _, r := range rs {
			all = append(all, r)
			if !r.Passive {
				active++
				if r.Port == 0 {
					named++
				}
			}
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.Priority != b.Priority {
			return a.Priority > b.Priority
		}
		if len(a.Path) != len(b.Path) {
			return len(a.Path) > len(b.Path)
		}
		if a.Owner != b.Owner {
			return a.Owner < b.Owner
		}
		return a.ID < b.ID
	})
	t.sorted, t.active, t.named = all, active, named
	t.version++
	for _, ch := range t.watch {
		close(ch)
	}
	t.watch = nil
}

// NormalizeHost lowercases a request's host and drops its port and the
// brackets of an IPv6 address.
func NormalizeHost(host string) string {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
}

// Match finds the route for a host and path. Exact host names win over
// wildcards, and wildcards over a catch-all route.
func (t *Table) Match(host, reqPath string) (Route, bool) {
	host = NormalizeHost(host)
	t.mu.RLock()
	defer t.mu.RUnlock()
	for _, pass := range []int{0, 1, 2} {
		for _, r := range t.sorted {
			if !pathMatches(r.Path, reqPath) {
				continue
			}
			for _, h := range r.Hosts {
				switch {
				case pass == 0 && h == host:
					return r, true
				case pass == 1 && wildcardMatches(h, host):
					return r, true
				case pass == 2 && h == CatchAll:
					return r, true
				}
			}
		}
	}
	return Route{}, false
}

// MatchPort finds the route for a path at a port routes have of their own.
func (t *Table) MatchPort(port int, reqPath string) (Route, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	for _, r := range t.sorted {
		if r.Port != 0 && r.Port == port && pathMatches(r.Path, reqPath) {
			return r, true
		}
	}
	return Route{}, false
}

// ports are the ports routes have of their own.
func (t *Table) ports() map[int]bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := map[int]bool{}
	for _, r := range t.sorted {
		if r.Port != 0 {
			out[r.Port] = true
		}
	}
	return out
}

// MatchHost finds the route that decides a host's certificate. TLS is
// chosen per name, before any path is known, so every route of the host
// counts: exact names win over wildcards and wildcards over a catch-all
// route, as in Match, and among the routes of the same host the one for
// the whole site wins over those for a path below it.
func (t *Table) MatchHost(host string) (Route, bool) {
	host = NormalizeHost(host)
	t.mu.RLock()
	defer t.mu.RUnlock()
	for _, pass := range []int{0, 1, 2} {
		var found *Route
		for i := range t.sorted {
			r := &t.sorted[i]
			for _, h := range r.Hosts {
				hit := (pass == 0 && h == host) || (pass == 1 && wildcardMatches(h, host)) || (pass == 2 && h == CatchAll)
				if !hit {
					continue
				}
				if found == nil || (r.Path == "" || r.Path == "/") && found.Path != "" && found.Path != "/" {
					found = r
				}
			}
		}
		if found != nil {
			return *found, true
		}
	}
	return Route{}, false
}

// names reports whether a route is for host, by name or by a wildcard,
// rather than only answering for it as for any name no other route has. A
// passive one is for none while nothing else is served under a name.
func (t *Table) names(host string) bool {
	host = NormalizeHost(host)
	r, ok := t.MatchHost(host)
	if !ok || r.Passive && t.Named() == 0 {
		return false
	}
	return slices.ContainsFunc(r.Hosts, func(h string) bool { return h == host || wildcardMatches(h, host) })
}

// wildcardMatches reports whether a pattern such as *.example.com covers
// host, one label deep.
func wildcardMatches(pattern, host string) bool {
	if !strings.HasPrefix(pattern, "*.") {
		return false
	}
	suffix := pattern[1:]
	return strings.HasSuffix(host, suffix) && len(host) > len(suffix) && !strings.Contains(strings.TrimSuffix(host, suffix), ".")
}

func pathMatches(prefix, p string) bool {
	if prefix == "" || prefix == "/" {
		return true
	}
	return p == prefix || strings.HasPrefix(p, prefix+"/")
}

// save writes the table as JSON, every owner's routes in matching order.
func (t *Table) save(w io.Writer) error {
	routes, _ := t.Routes(context.Background())
	if routes == nil {
		routes = []Route{}
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(routes)
}

// load replaces the table with routes saved by save, and returns its
// version with them. Routes that no longer validate are dropped and
// reported.
func (t *Table) load(r io.Reader) (uint64, []error, error) {
	var routes []Route
	if err := json.NewDecoder(r).Decode(&routes); err != nil {
		return 0, nil, err
	}
	byOwner := map[store.ID][]Route{}
	var dropped []error
	for _, rt := range routes {
		if err := t.validate(rt); err != nil {
			dropped = append(dropped, err)
			continue
		}
		byOwner[rt.Owner] = append(byOwner[rt.Owner], rt)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.byOwner = byOwner
	t.rebuild()
	return t.version, dropped, nil
}
