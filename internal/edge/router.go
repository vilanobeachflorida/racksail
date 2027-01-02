package edge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"github.com/caddyserver/caddy/v2/modules/caddytls"
	"go.uber.org/zap"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// caddyRouter serves the routing table. The HTTPS server's router serves
// routes with TLS and the HTTP server's serves those without, redirecting
// the others to HTTPS. The routes at ports of their own have a third
// server, whose router tells them apart by the port alone. Each compiles
// its routes as the table changes.
type caddyRouter struct {
	Instance string `json:"instance"`
	// Plain marks the router of the HTTP server.
	Plain bool `json:"plain,omitempty"`
	// Ports marks the router of the server for ports of their own.
	Ports bool `json:"ports,omitempty"`

	edge   *Edge
	ctx    caddy.Context
	logger *zap.Logger
	stop   chan struct{}
	done   chan struct{}

	mu     sync.Mutex
	routes map[string]*compiledRoute
	failed map[string]failedCompile
}

// failedCompile remembers a route that didn't compile, so requests to it
// don't each try again.
type failedCompile struct {
	hash string
	err  error
	at   time.Time
}

// retryCompile is how long a route that didn't compile waits before it is
// tried again.
const retryCompile = 30 * time.Second

// CaddyModule implements caddy.Module.
func (*caddyRouter) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "http.handlers.racksail", New: func() caddy.Module { return new(caddyRouter) }}
}

// retireAfter lets requests that started on a replaced route finish
// before its handlers are cleaned up.
const retireAfter = time.Minute

// Provision implements caddy.Provisioner.
func (h *caddyRouter) Provision(ctx caddy.Context) error {
	e, err := lookup(h.Instance)
	if err != nil {
		return err
	}
	h.edge, h.ctx, h.logger = e, ctx, ctx.Logger()
	if app, err := ctx.App("tls"); err == nil {
		e.setTLS(app.(*caddytls.TLS), nil)
	}
	h.routes, h.failed = map[string]*compiledRoute{}, map[string]failedCompile{}
	h.stop, h.done = make(chan struct{}), make(chan struct{})
	changed := e.table.Changed()
	h.sync()
	go h.watch(changed)
	return nil
}

// Cleanup implements caddy.CleanerUpper. Requests still come in over the
// connections the router's server took before a reload, which Caddy lets
// finish, so the routes stay a while longer.
func (h *caddyRouter) Cleanup() error {
	close(h.stop)
	<-h.done
	time.AfterFunc(retireAfter, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, c := range h.routes {
			c.cancel()
		}
		h.routes = nil
	})
	return nil
}

func (h *caddyRouter) watch(changed <-chan struct{}) {
	defer close(h.done)
	for {
		select {
		case <-h.stop:
			return
		case <-changed:
			changed = h.edge.table.Changed()
			h.sync()
		}
	}
}

// serves reports whether this router serves a route.
func (h *caddyRouter) serves(r Route) bool {
	if r.Port != 0 || h.Ports {
		return r.Port != 0 && h.Ports
	}
	return (r.tlsMode() == TLSOff) == h.Plain
}

// match finds the route a request is for.
func (h *caddyRouter) match(r *http.Request) (Route, bool) {
	if h.Ports {
		return h.edge.table.MatchPort(arrivedAt(r), r.URL.Path)
	}
	return h.edge.table.Match(r.Host, r.URL.Path)
}

// sync compiles the routes this router serves that are new or changed
// and retires the others.
func (h *caddyRouter) sync() {
	routes, _ := h.edge.table.Routes(h.ctx)
	want := map[string]Route{}
	for _, r := range routes {
		// A preview has no handlers of its own: it is served by the route
		// it shows.
		if h.serves(r) && r.Handler.Type != HandlePreview {
			want[r.key()] = h.edge.table.served(r)
		}
	}
	h.mu.Lock()
	for key := range h.failed {
		if _, ok := want[key]; !ok {
			delete(h.failed, key)
		}
	}
	var retire []*compiledRoute
	for key, c := range h.routes {
		if r, ok := want[key]; !ok || routeHash(r) != c.hash {
			retire = append(retire, c)
			delete(h.routes, key)
		}
	}
	var todo []Route
	for key, r := range want {
		if _, ok := h.routes[key]; !ok {
			todo = append(todo, r)
		}
	}
	h.mu.Unlock()
	for _, r := range todo {
		if _, err := h.compiled(r); err != nil {
			h.edge.log.Error("compiling a route", "owner", r.Owner, "route", r.ID, "error", err)
		}
	}
	if len(retire) > 0 {
		time.AfterFunc(retireAfter, func() {
			for _, c := range retire {
				c.cancel()
			}
		})
	}
}

// compiled returns the route's handlers, compiling them when needed.
func (h *caddyRouter) compiled(r Route) (*compiledRoute, error) {
	key, hash := r.key(), routeHash(r)
	h.mu.Lock()
	if c, ok := h.routes[key]; ok && c.hash == hash {
		h.mu.Unlock()
		return c, nil
	}
	if f, ok := h.failed[key]; ok && f.hash == hash && time.Since(f.at) < retryCompile {
		h.mu.Unlock()
		return nil, f.err
	}
	h.mu.Unlock()

	ctx, cancel := caddy.NewContext(h.ctx)
	fsName := ""
	if root := h.edge.staticRoot(r); root != "" {
		fsName = fsKey(r, hash)
		ctx.FileSystems().Register(fsName, h.edge.staticFS(r))
	}
	cleanup := func() {
		cancel()
		if fsName != "" {
			ctx.FileSystems().Unregister(fsName)
		}
	}
	list, err := h.edge.compile(r, fsName)
	if err == nil {
		err = list.Provision(ctx)
	}
	if err != nil {
		cleanup()
		err = fmt.Errorf("route %s of %s: %w", r.ID, r.Owner, err)
		h.mu.Lock()
		if h.failed != nil {
			h.failed[key] = failedCompile{hash: hash, err: err, at: time.Now()}
		}
		h.mu.Unlock()
		return nil, err
	}
	c := &compiledRoute{route: r, hash: hash, cancel: cleanup, handler: list.Compile(caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		return caddyhttp.Error(http.StatusNotFound, errors.New("no handler answered"))
	}))}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.routes == nil {
		// The router was cleaned up meanwhile.
		cleanup()
		return nil, errors.New("the edge is reloading")
	}
	if old, ok := h.routes[key]; ok {
		if old.hash == hash {
			cleanup()
			return old, nil
		}
		time.AfterFunc(retireAfter, old.cancel)
	}
	h.routes[key] = c
	return c, nil
}

// ServeHTTP implements caddyhttp.MiddlewareHandler.
func (h *caddyRouter) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	e := h.edge
	route, ok := h.match(r)
	if !ok || (route.Passive && e.table.Named() == 0) {
		writePage(w, r, e.table.Look(), http.StatusNotFound, PageNoSite)
		return nil
	}
	route = e.table.served(route)
	if !h.serves(route) {
		h.redirect(w, r, route.tlsMode() != TLSOff)
		return nil
	}
	// Whatever answers from here on is the owner's, its error pages too.
	w = e.traffic.count(w, route.Owner)

	// A preview is answered by the route of the site it shows, as a
	// request for the site's own name.
	served, asked := route, r
	if route.Handler.Type == HandlePreview {
		target, name, ok := e.previewTarget(route, r)
		if !ok {
			writePage(w, r, e.table.lookOf(route), http.StatusNotFound, PageNoPreview)
			return nil
		}
		served, r = e.table.served(target), previewRequest(r, name, route.Handler.Preview)
	}
	c, err := h.compiled(served)
	if err != nil {
		h.logger.Error("serving a route", zap.String("route", served.key()), zap.Error(err))
		writePage(w, r, e.table.lookOf(served), http.StatusBadGateway, PageMisconfigured)
		return nil
	}
	e.activity.seen(route)
	w, signIns := watchSignIns(w, r, served.SignIns)
	tooMany := false
	if signIns != nil {
		if signIns.foreign = fromElsewhere(asked); signIns.foreign {
			tooMany = !e.foreign.begin(clientAddress(asked))
		}
		if !tooMany {
			defer e.logSignIns(asked, signIns)
		}
	}
	start := time.Now()
	tw := &trackingWriter{ResponseWriterWrapper: &caddyhttp.ResponseWriterWrapper{ResponseWriter: w}}
	defer func() { e.logAccess(route, asked, tw, start) }()
	// The access log keeps what answers from here on, so a page the edge
	// answers with gets an ID a visitor can quote.
	caddyhttp.SetVar(r.Context(), varPage, "")
	if tooMany {
		tw.Header().Set("Retry-After", strconv.Itoa(int(foreignEvery.Seconds())))
		writePage(tw, r, e.table.lookOf(served), http.StatusTooManyRequests, PageRateLimited)
		return nil
	}
	if route.Handler.Type == HandlePreview {
		pw := newPreviewWriter(tw, route.Handler.Preview, requestPort(asked.Host))
		err = c.handler.ServeHTTP(pw, r)
		if ferr := pw.finish(); err == nil {
			err = ferr
		}
	} else {
		err = c.handler.ServeHTTP(tw, r)
	}
	if err == nil || tw.wrote {
		return err
	}
	status := http.StatusInternalServerError
	var he caddyhttp.HandlerError
	if errors.As(err, &he) && he.StatusCode != 0 {
		status = he.StatusCode
	}
	if status >= 500 {
		h.logger.Warn("route failed", zap.String("route", route.key()), zap.Int("status", status), zap.Error(err))
	}
	if body, ok := route.Rules.errorPage(status); ok {
		tw.Header().Set("Content-Type", "text/html; charset=utf-8")
		tw.Header().Set("Cache-Control", "no-store")
		tw.WriteHeader(status)
		io.WriteString(tw, body)
		return nil
	}
	writePage(tw, r, e.table.lookOf(served), status, pageFor(status))
	return nil
}

// pageFor picks the page that says what went wrong when a route's handler
// fails with status: the problem's own where the edge's handlers have one,
// or else whether the request or the site was at fault.
func pageFor(status int) string {
	switch status {
	case http.StatusNotFound, http.StatusGone:
		return PageNotFound
	case http.StatusForbidden:
		return PageForbidden
	case http.StatusUnauthorized:
		return PagePassword
	case http.StatusMethodNotAllowed:
		return PageMethod
	case http.StatusRequestEntityTooLarge:
		return PageTooLarge
	case http.StatusTooManyRequests:
		return PageRateLimited
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return PageUnavailable
	}
	if status < 500 {
		return PageBadRequest
	}
	return PageError
}

// logAccess writes a request a route answered to its owner's access log.
func (e *Edge) logAccess(route Route, r *http.Request, tw *trackingWriter, start time.Time) {
	str := func(name string) string {
		s, _ := caddyhttp.GetVar(r.Context(), name).(string)
		return s
	}
	status := tw.status
	if status == 0 {
		status = http.StatusOK
	}
	bot := str(varBot)
	if bot == "" {
		bot = string(ClassifyBot(r.UserAgent()))
	}
	e.access.write(route.Owner, AccessEntry{
		Time: start.UTC(), Route: route.ID, Host: NormalizeHost(r.Host), Method: r.Method, Path: r.URL.Path,
		Status: status, Bytes: tw.bytes, DurationMS: float64(time.Since(start).Microseconds()) / 1000,
		IP: clientIP(r), Referer: r.Referer(), UserAgent: r.UserAgent(),
		Bot: bot, Cache: str(varCache), WAF: str(varWAF), Page: str(varPage),
	})
}

// redirect sends a request to the other server: HTTPS for routes with
// TLS, plain HTTP for those without.
func (h *caddyRouter) redirect(w http.ResponseWriter, r *http.Request, toHTTPS bool) {
	httpAddr, httpsAddr := h.edge.Addrs()
	scheme, port, standard := "http", portOf(httpAddr), 80
	if toHTTPS {
		scheme, port, standard = "https", portOf(httpsAddr), 443
	}
	host := NormalizeHost(r.Host)
	if ip := net.ParseIP(host); ip != nil && ip.To4() == nil {
		host = "[" + host + "]"
	}
	if port != standard && port != 0 {
		host += ":" + strconv.Itoa(port)
	}
	http.Redirect(w, r, scheme+"://"+host+r.URL.RequestURI(), http.StatusPermanentRedirect)
}

// trackingWriter notes whether a response was started, so an error after
// that isn't answered twice.
type trackingWriter struct {
	*caddyhttp.ResponseWriterWrapper
	wrote bool
	// status and bytes are what the access log records.
	status int
	bytes  int64
}

func (t *trackingWriter) WriteHeader(code int) {
	if code >= 200 || code == http.StatusSwitchingProtocols {
		t.wrote = true
		if t.status == 0 {
			t.status = code
		}
	}
	t.ResponseWriterWrapper.WriteHeader(code)
}

func (t *trackingWriter) Write(b []byte) (int, error) {
	t.wrote = true
	if t.status == 0 {
		t.status = http.StatusOK
	}
	n, err := t.ResponseWriterWrapper.Write(b)
	t.bytes += int64(n)
	return n, err
}

// look is the error template the route's pages are written in.
func (r Route) look() string {
	if r.Rules == nil {
		return ""
	}
	return r.Rules.ErrorTemplate
}

// activity counts requests per route, for the panel to see which sites
// are used.
type activity struct {
	mu     sync.Mutex
	routes map[string]*routeActivity
}

type routeActivity struct {
	owner    store.ID
	id       string
	requests atomic.Int64
	last     atomic.Int64
}

func newActivity() *activity { return &activity{routes: map[string]*routeActivity{}} }

func (a *activity) seen(r Route) {
	key := r.key()
	a.mu.Lock()
	ra, ok := a.routes[key]
	if !ok {
		ra = &routeActivity{owner: r.Owner, id: r.ID}
		a.routes[key] = ra
	}
	a.mu.Unlock()
	ra.requests.Add(1)
	ra.last.Store(time.Now().UnixNano())
}

// RouteActivity is how much a route was used since the edge started.
type RouteActivity struct {
	Owner       store.ID  `json:"owner"`
	Route       string    `json:"route"`
	Requests    int64     `json:"requests"`
	LastRequest time.Time `json:"lastRequest"`
}

// Activity lists how much each route in the table was used, most recently
// used first.
func (e *Edge) Activity() []RouteActivity {
	routes, _ := e.table.Routes(context.Background())
	current := make(map[string]bool, len(routes))
	for _, r := range routes {
		current[r.key()] = true
	}
	e.activity.mu.Lock()
	out := make([]RouteActivity, 0, len(e.activity.routes))
	for key, ra := range e.activity.routes {
		if !current[key] {
			// Routes that went away are forgotten.
			delete(e.activity.routes, key)
			continue
		}
		out = append(out, RouteActivity{Owner: ra.owner, Route: ra.id, Requests: ra.requests.Load(), LastRequest: time.Unix(0, ra.last.Load()).UTC()})
	}
	e.activity.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].LastRequest.After(out[j].LastRequest) })
	return out
}
