package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"reflect"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/vilanobeachflorida/racksail/internal/api/httpapi"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/events/webhook"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/logspace"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
	"github.com/vilanobeachflorida/racksail/internal/updates"
)

// Version is the version of the API document.
const Version = "1.0.0"

// Prefix is where the API lives.
const Prefix = "/api/v1"

// Security scheme names in the OpenAPI document.
const (
	SessionScheme = "session"
	TokenScheme   = "token"
)

// Protected is the security requirement of operations that need a signed-in
// actor: a session cookie or an API token.
var Protected = []map[string][]string{{SessionScheme: {}}, {TokenScheme: {}}}

// Check is one health check.
type Check struct {
	Name   string `json:"name" example:"agent" doc:"What the check looks at, such as the agent or a module's service"`
	Status string `json:"status" enum:"ok,failing" example:"ok" doc:"Whether it passes"`
	// Message explains a failing check.
	Message string `json:"message,omitempty" doc:"Why it fails"`
}

// HealthReport is the answer of the health endpoint.
type HealthReport struct {
	Status string  `json:"status" enum:"ok,degraded" example:"ok" doc:"ok when every check passes"`
	Checks []Check `json:"checks" doc:"Each check, in the order they're listed, for those who may read the server; empty for anyone else"`
}

// HealthCheck runs one check; a nil error means it passed.
type HealthCheck struct {
	Name  string
	Check func(ctx context.Context) error
	// Active reports whether the check applies right now, such as the checks
	// of a module only while it is on. Nil means always.
	Active func() bool
}

// healthTimeout bounds each health check. The checks run side by side, so
// it also bounds the whole report.
const healthTimeout = 5 * time.Second

// Options are the dependencies of the server.
type Options struct {
	// Auth identifies callers. Without one, operations that need a
	// signed-in actor are refused, except in development mode.
	Auth auth.Authenticator
	// Dev is racksail dev: without Auth, every request is signed in as the
	// developer, an administrator, which the log says when the server is
	// built.
	Dev bool
	// Identity is who signs in and how: the sign-in operations, sessions,
	// tokens and users are its. Without it they answer api.no_sign_in.
	Identity *identity.Service
	// ModuleStates reports each module's state for the session document.
	ModuleStates func() map[string]modules.State
	// Accounts says which reseller each account belongs to, and learns
	// which accounts are being opened for whom.
	Accounts *account.Ownership
	// PanelHosts are the other names the panel is served under, such as
	// resellers' own, where it wears their theme before anyone signs in.
	PanelHosts auth.PanelHosts
	Modules    *modules.Registry
	// Services are what operations work with, and what modules that add
	// operations are given. Services.Kinds, when nil, is the process-wide
	// kind registry, so the document lists every kind.
	Services *modules.Services
	// Timeline serves the event timeline and its live stream.
	Timeline *events.Log
	// Webhooks serves the delivery logs of webhooks.
	Webhooks *webhook.Dispatcher
	// Inbox serves the attention inbox.
	Inbox  *inbox.Service
	Health []HealthCheck
	// AllowFrom limits who may reach the panel to these networks when it
	// isn't empty: panel.allow_from in racksail.toml. Requests from anywhere
	// else are refused before anything else happens.
	AllowFrom []netip.Prefix
	// ReachedFrom hears of the address of each request the panel lets in,
	// whoever sent it.
	ReachedFrom func(ip string)
	// Stranger reports whether an address is one on the internet, outside
	// the networks the server is in. Nil means that none is.
	Stranger func(ip netip.Addr) bool
	// RateLimit bounds how often callers may call the API.
	RateLimit RateLimit
	// StrictTransport reports whether browsers are told to use nothing but
	// HTTPS with the host a request names. They hold to it for a year, at
	// every port of that host. Nil means never.
	StrictTransport func(r *http.Request) bool
	// SignedInAt hears of each request of someone who is signed in, for the
	// hosts people reach the panel at.
	SignedInAt func(r *http.Request, actor *auth.Actor)
	// Metrics returns the panel's metrics for GET /api/v1/metrics, besides
	// those of the API itself; nil means those alone.
	Metrics func(ctx context.Context) ([]Metric, error)
	// Answers keeps the answers of keyed requests that don't go through the
	// change pipeline; in memory when nil.
	Answers Answers
	// Themes keeps the files of the themes' packages; without it, packages
	// can't be uploaded and themes' files aren't served.
	Themes *themes.Service
	// UI serves everything outside /api.
	UI  http.Handler
	Log *slog.Logger
	Now func() time.Time
	// Documented builds a server for its document rather than to serve it,
	// as the racksail command does: one that documents the operations of
	// kinds, which the panel's server leaves to one built when its document
	// or its operations are asked for.
	Documented bool
}

// Errors of the API itself.
var (
	// ErrAddressNotAllowed refuses requests from outside panel.allow_from.
	ErrAddressNotAllowed = i18n.Define("api.address_not_allowed", http.StatusForbidden, "The panel doesn't accept requests from {address}.")
	// ErrNoSignIn refuses operations that need a signed-in actor on a panel
	// that has no way to sign anyone in.
	ErrNoSignIn = i18n.Define("api.no_sign_in", http.StatusServiceUnavailable, "This panel has no way to sign anyone in yet, so it refuses requests that need a signed-in user.")
)

// Server is the panel API.
type Server struct {
	opts    Options
	mux     *http.ServeMux
	api     huma.API
	kinds   *store.KindRegistry
	limiter *limiter
	// operations is the operations catalog, built the first time it is
	// asked for.
	operations func() []Operation
	// documented builds the server that documents every operation, and
	// document the API document, when they are asked for (documentation).
	documented shared[*Server]
	document   shared[openAPIDocument]
	// catalog is the answer of GET /events/types.
	catalog eventCatalog
	// crossOrigin keeps other sites' pages from changing anything with the
	// session, and credentials are the paths that carry a token of their
	// own instead.
	crossOrigin *http.CrossOriginProtection
	credentials []pathCredential
	// noSignIn is set when no authenticator is configured outside
	// development mode.
	noSignIn bool
	// closing ends when Close is called: live streams and waits for jobs
	// end with it, so shutting down isn't held up by them.
	closing context.Context
	close   context.CancelFunc
	// following is what streams follow besides what they stream.
	following *following
	// patience is how long it waits for whoever it talks to.
	patience patience
	// crowd counts the strangers it works for, people those who are signed
	// in and ask for its own files, and refused whom it turns away.
	crowd, people crowd
	refused       *auth.Places
	// sparing logs what strangers do, as long as that isn't too much.
	sparing *slog.Logger
	// glance is what strangers are told of the panel's health.
	glance   glance
	streams  atomic.Int64
	requests atomic.Int64
	// rawRoutes are the patterns extensions serve outside the OpenAPI
	// document, each with its extension's name, and routes what the router
	// serves while kinds' operations are generated, to check them against.
	rawRoutes [][2]string
	routes    *routeProbe
}

// Close ends the live streams and the waits for actions to finish, at once
// and for requests that come later, so the HTTP server's Shutdown, which
// waits for every request to finish, isn't held up by clients that would
// otherwise stay connected. Clients reconnect to streams by themselves. The
// panel calls it from http.Server.RegisterOnShutdown.
func (s *Server) Close() { s.close() }

// New builds the server.
func New(opts Options) *Server {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Answers == nil {
		opts.Answers = NewMemoryAnswers()
	}
	if opts.Services == nil {
		opts.Services = &modules.Services{}
	}
	var noSignIn bool
	if opts.Auth == nil {
		if opts.Dev {
			opts.Auth = auth.DevAuthenticator{}
			opts.Log.Warn("development mode: every request is signed in as the developer, an administrator; the panel only listens on loopback addresses")
		} else {
			opts.Auth = auth.NoAuthenticator{}
			noSignIn = true
		}
	}
	kinds := opts.Services.Kinds
	if kinds == nil {
		kinds = store.Kinds()
	}
	mux := http.NewServeMux()
	cfg := httpapi.Config("Racksail API", Version)
	cfg.Transformers = append(cfg.Transformers, retryAfterHeader)
	cfg.Info.Description = "The API of the Racksail panel. Every change goes through the change pipeline: " +
		"mutating calls accept dryRun=true to preview the change set without applying it, and an Idempotency-Key header. " +
		"Errors are RFC 9457 problem details with a stable code."
	cfg.Info.License = &huma.License{Name: "AGPL-3.0-or-later", Identifier: "AGPL-3.0-or-later"}
	cfg.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		SessionScheme: {
			Type: "apiKey", In: "cookie", Name: auth.CookieName(auth.SessionCookie, true),
			Description: "The session cookie set when signing in to the panel. Without HTTPS, as in development, it is called " + auth.SessionCookie + ".",
		},
		TokenScheme: {Type: "http", Scheme: "bearer", Description: "An API token, scoped to permissions and accounts."},
	}
	closing, close := context.WithCancel(context.Background())
	s := &Server{
		opts: opts, mux: mux, api: humago.New(mux, cfg), kinds: kinds,
		limiter: newLimiter(opts.RateLimit, opts.Now), noSignIn: noSignIn, closing: closing, close: close,
		crossOrigin: http.NewCrossOriginProtection(), patience: defaultPatience(), crowd: newCrowd(), people: newCrowd(), refused: auth.NewPlaces(refusedEach, refusedAll),
		sparing: slog.New(logspace.Sparing(opts.Log.Handler())),
	}
	s.following = &following{closing: closing, ids: opts.Identity}
	s.operations = sync.OnceValue(func() []Operation { return Catalog(s.documentation().api.OpenAPI()) })
	s.documented.build = func() *Server {
		return New(Options{Modules: opts.Modules, Services: &modules.Services{Kinds: kinds}, Documented: true})
	}
	s.document.build = func() openAPIDocument {
		doc, err := json.MarshalIndent(s.documentation().api.OpenAPI(), "", "  ")
		return openAPIDocument{doc, err}
	}
	if noSignIn && opts.Services.Store != nil {
		opts.Log.Error("the panel has no way to sign anyone in, so it refuses every request that needs a signed-in user")
	}
	s.api.UseMiddleware(s.requireActor, s.gate)
	s.registerSystem()
	s.registerAuth()
	s.registerSession()
	s.registerMe()
	s.registerUsers()
	s.registerCatalog()
	s.registerKindDocs()
	s.registerSchemaKinds()
	s.registerResources()
	s.registerChangeSets()
	s.registerJobs()
	s.registerTimeline()
	s.registerSearch()
	s.registerHelp()
	s.registerInbox()
	s.registerMetrics()
	s.registerThemes()
	if opts.Modules != nil {
		for _, m := range opts.Modules.All() {
			if p, ok := m.(modules.APIProvider); ok {
				p.RegisterAPI(moduleAPI{API: s.api, server: s}, opts.Services)
			}
		}
	}
	s.addExtensions()
	// The operations of kinds come last, so the schemas they build take
	// names no Go type has.
	s.registerKinds()
	if _, err := s.eventTypeList(); err != nil {
		// Like a schema Huma can't build, this is a mistake in the code.
		panic(fmt.Sprintf("api: describing event types: %v", err))
	}
	if !s.opts.Documented {
		s.forgetAnswers()
	}
	mux.HandleFunc("GET "+Prefix+"/openapi.json", s.serveOpenAPI)
	// Everything under /api is the API's, so paths no operation matches get
	// a problem rather than the UI's page.
	mux.HandleFunc(apiRoot, s.unmatched)
	mux.HandleFunc(apiRoot+"/", s.unmatched)
	if opts.UI != nil {
		mux.Handle("/", opts.UI)
	}
	return s
}

const apiRoot = "/api"

// methods are the methods operations use, in the order Allow lists them.
var methods = []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

// unmatched answers requests under /api that no operation matches: 405 with
// an Allow header when the path has operations for other methods, and 404
// otherwise.
func (s *Server) unmatched(w http.ResponseWriter, r *http.Request) {
	var allowed []string
	for _, m := range methods {
		if m == r.Method {
			continue
		}
		probe := &http.Request{Method: m, URL: r.URL, Host: r.Host, Header: http.Header{}}
		if _, pattern := s.mux.Handler(probe); pattern != "" && pattern != apiRoot && pattern != apiRoot+"/" {
			allowed = append(allowed, m)
		}
	}
	if len(allowed) == 0 {
		writeProblem(w, i18n.ErrNotFound.New("what", "The API path "+r.URL.Path))
		return
	}
	w.Header().Set("Allow", strings.Join(allowed, ", "))
	choices := strings.Join(allowed[:len(allowed)-1], ", ")
	if choices != "" {
		choices += " or "
	}
	choices += allowed[len(allowed)-1]
	writeProblem(w, i18n.ErrMethodNotAllowed.New("path", r.URL.Path, "method", r.Method, "allowed", choices))
}

// API returns the Huma API, for registering operations.
func (s *Server) API() huma.API { return s.api }

// openAPIDocument is the API document as it is served, or why it couldn't
// be written.
type openAPIDocument struct {
	doc []byte
	err error
}

// OpenAPI returns the OpenAPI document. Whatever asks for it while it is
// being written gets the same one, so callers mustn't change it.
func (s *Server) OpenAPI() ([]byte, error) {
	d := s.document.get()
	return d.doc, d.err
}

// documentation returns a server that documents every operation: this one
// when it does, otherwise one built like it. Modules don't use their
// services while they register operations, and only keep services that
// hold a store, so it needs none but the kinds.
//
// The panel's server builds it when something asks: the API document, the
// operations catalog its screens load, or the assistant's tools. Building
// it and writing the document out take a fraction of a second and about
// 85 MiB of heap at their height, so whatever asks while they are under
// way waits for them, and requests that come at once cost one of each.
//
// Nothing keeps either. The server holds about 25 MiB, five times the rest
// of the panel's API, and nearly every panel builds one when its home
// screen first loads the catalog, which keeps only what it needs of it, as
// the tools do; the document, nearly 6 MB, is seldom asked for. Keeping
// them would hold that memory for as long as the panel runs, to spare a
// rare later request a fraction of a second.
func (s *Server) documentation() *Server {
	if s.opts.Documented {
		return s
	}
	return s.documented.get()
}

// moduleAPI is the API a server gives modules to register their operations
// on: the server's own, through which Document finds the server.
type moduleAPI struct {
	huma.API
	server *Server
}

// Config is the API's configuration, which Huma reads from the API it
// registers operations on.
func (a moduleAPI) Config() huma.Config {
	if c, ok := a.API.(interface{ Config() huma.Config }); ok {
		return c.Config()
	}
	return huma.Config{}
}

// Document returns the whole API document of the server that gave a module
// its API. The document of that API leaves out the operations of kinds,
// which the panel's server doesn't document, so Document builds a server
// that does: it takes a while and a lot of memory, so keep what you need
// of it rather than the document.
func Document(a huma.API) *huma.OpenAPI {
	if m, ok := a.(moduleAPI); ok {
		return m.server.documentation().api.OpenAPI()
	}
	return a.OpenAPI()
}

// serveOpenAPI serves the document to those who are signed in. It takes a
// quarter of a gigabyte to build and is sent whole, which is no more for
// strangers to ask for than what it describes is.
func (s *Server) serveOpenAPI(w http.ResponseWriter, r *http.Request) {
	err := s.signedIn(r.Context())
	if err != nil {
		writeProblem(w, err)
		return
	}
	doc, err := s.OpenAPI()
	if err != nil {
		writeProblem(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.oai.openapi+json")
	w.Write(doc)
}

type healthOutput struct {
	Status int
	Body   HealthReport
}

type versionOutput struct {
	Body updates.BuildInfo
}

func (s *Server) registerSystem() {
	report := s.api.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[HealthReport](), true, "HealthReport")
	op := huma.Operation{
		OperationID: "getHealth",
		Method:      http.MethodGet,
		Path:        Prefix + "/health",
		Summary:     "Check that the panel is working",
		Description: "Runs the panel's health checks, such as whether the agent answers, and those of every module that is on. " +
			"Answers 200 when every check passes and 503 when one fails, so load balancers and uptime monitors can use it. " +
			"It needs no sign-in, and lists the checks only for those who may read the server: they name what it runs and what is wrong with it. " +
			"Anyone else learns whether all of them pass, as of the last few seconds.",
		Tags: []string{"System"},
		Responses: map[string]*huma.Response{
			"503": {Description: "A check failed", Content: map[string]*huma.MediaType{"application/json": {Schema: report}}},
		},
	}
	Describe(&op, Info{Risk: store.RiskRead})
	huma.Register(s.api, op, func(ctx context.Context, _ *struct{}) (*healthOutput, error) {
		out := &healthOutput{Status: http.StatusOK, Body: s.health(ctx)}
		if out.Body.Status != "ok" {
			out.Status = http.StatusServiceUnavailable
		}
		return out, nil
	})
	op = huma.Operation{
		OperationID: "getVersion",
		Method:      http.MethodGet,
		Path:        Prefix + "/version",
		Summary:     "Show the Racksail version",
		Description: "Reports the version, release channel and build of the running panel, to anyone signed in. A panel on the internet doesn't tell strangers which release it runs.",
		Tags:        []string{"System"},
		Security:    Protected,
	}
	Describe(&op, Info{Risk: store.RiskRead})
	huma.Register(s.api, op, func(ctx context.Context, _ *struct{}) (*versionOutput, error) {
		if _, err := Actor(ctx); err != nil {
			return nil, err
		}
		return &versionOutput{Body: updates.Build()}, nil
	})
}

// services returns what operations work with; parts may be missing, as
// when the document is exported without a running panel.
func (s *Server) services() *modules.Services { return s.opts.Services }

func (s *Server) store() store.Store           { return s.opts.Services.Store }
func (s *Server) pipeline() changeset.Pipeline { return s.opts.Services.Pipeline }
func (s *Server) jobs() jobs.Queue             { return s.opts.Services.Jobs }
func (s *Server) authorizer() auth.Authorizer  { return s.opts.Services.Authorizer }

// health is what the caller may know of the panel's health. The checks name
// what the server runs and what is wrong with it, so only those who may read
// the server see them, run for them. Strangers, who may be the whole
// internet, learn whether all of them pass.
func (s *Server) health(ctx context.Context) HealthReport {
	actor, err := Actor(ctx)
	if err == nil && PendingError(actor) == nil && allowed(ctx, s.authorizer(), inbox.PermServerRead, auth.Target{Scope: store.ServerScope()}) == nil {
		return CheckHealth(ctx, s.opts.Health, s.opts.Log)
	}
	status := s.glance.read(s.opts.Now, func() string {
		// Others wait for the same checks, so they go on when the first to
		// ask has left.
		return CheckHealth(context.WithoutCancel(ctx), s.opts.Health, s.opts.Log).Status
	})
	return HealthReport{Status: status, Checks: []Check{}}
}

// glanceFor is how long strangers get the same answer about the panel's
// health, so that the checks run no more often however many ask. Nothing
// else limits how often anyone may.
const glanceFor = 5 * time.Second

// glance is whether the panel's health checks passed when a stranger last
// had them run.
type glance struct {
	mu     sync.Mutex
	status string
	at     time.Time
	// looking is closed once the checks that run now are done, and nil while
	// none do.
	looking chan struct{}
}

// read returns the status check finds, or the one it found last while that
// is recent. Whoever asks while it looks gets the last one too, so that
// strangers who keep asking don't have the panel work for all of them as long
// as its checks take, or waits for what it finds when that one is old.
func (g *glance) read(now func() time.Time, check func() string) string {
	g.mu.Lock()
	for {
		age := now().Sub(g.at)
		if g.status != "" && (age < glanceFor || g.looking != nil && age < glanceFor+healthTimeout) {
			defer g.mu.Unlock()
			return g.status
		}
		looking := g.looking
		if looking == nil {
			break
		}
		g.mu.Unlock()
		<-looking
		g.mu.Lock()
	}
	looking, status := make(chan struct{}), ""
	g.looking = looking
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if status != "" {
			g.status, g.at = status, now()
		}
		g.looking = nil
		close(looking)
	}()
	status = check()
	return status
}

// CheckHealth runs the health checks that apply, side by side, and reports
// them in their order.
func CheckHealth(ctx context.Context, checks []HealthCheck, log *slog.Logger) HealthReport {
	var active []HealthCheck
	for _, hc := range checks {
		if hc.Active == nil || hc.Active() {
			active = append(active, hc)
		}
	}
	out := HealthReport{Status: "ok", Checks: make([]Check, len(active))}
	var wg sync.WaitGroup
	for i, hc := range active {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := Check{Name: hc.Name, Status: "ok"}
			checkCtx, cancel := context.WithTimeout(ctx, healthTimeout)
			defer cancel()
			if err := hc.Check(checkCtx); err != nil {
				c.Status, c.Message = "failing", i18n.From(err).Message
				// The answer says only what an error's code means, so
				// the rest, such as all of an error without one, is
				// logged for whoever looks into it.
				if err.Error() != c.Message {
					log.Warn("a health check failed", "check", hc.Name, "error", err)
				}
			}
			out.Checks[i] = c
		}()
	}
	wg.Wait()
	for _, c := range out.Checks {
		if c.Status != "ok" {
			out.Status = "degraded"
		}
	}
	return out
}

// authErrorKey carries the error of a request whose credentials weren't
// valid, for the operations that need them.
type authErrorKey struct{}

// requireActor refuses protected operations without a signed-in actor. A
// request whose credentials weren't valid gets the authenticator's error, so
// the person learns their session expired rather than that they never signed
// in.
func (s *Server) requireActor(ctx huma.Context, next func(huma.Context)) {
	if len(ctx.Operation().Security) == 0 {
		next(ctx)
		return
	}
	if err := s.signedIn(ctx.Context()); err != nil {
		p := httpapi.FromError(err)
		huma.WriteErr(s.api, ctx, p.Status, p.Detail, err)
		return
	}
	next(ctx)
}

// signedIn is nil for a request of someone who is signed in, and says why
// what needs that refuses any other.
func (s *Server) signedIn(ctx context.Context) error {
	if s.noSignIn {
		return ErrNoSignIn.New()
	}
	if err, ok := ctx.Value(authErrorKey{}).(error); ok {
		return err
	}
	_, err := Actor(ctx)
	return err
}

var requestIDPattern = lazyregexp.New(`^[A-Za-z0-9_.-]{8,128}$`)

// How much of a request's method and path the access log keeps.
const (
	maxLoggedMethod = 32
	maxLoggedPath   = 512
)

type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
	// started says the status line went out; a status set after it, as
	// Huma sets 499 when the client goes away while the body is written,
	// is only kept for the access log.
	started bool
	// conn is the client's connection, or its stream on one, take how long
	// the client has to take a part of the answer, and linger how long the
	// request may stay once it has to go: not at all on a connection of its
	// own.
	conn         *http.ResponseController
	take, linger time.Duration
	// guest is what the request has in the crowd of strangers' requests, and
	// errand in the connection it came over.
	guest  guest
	errand *auth.Errand

	// mu guards the deadlines of conn, which others set as well: once cut is
	// true the client has no time left, and once over is the handler is done
	// and conn no longer the request's. late is for when it isn't over soon.
	mu        sync.Mutex
	cut, over bool
	late      *time.Timer
}

// record returns the writer an answer goes through, whose client has take to
// take each part of it.
func record(w http.ResponseWriter, take time.Duration) *statusRecorder {
	return &statusRecorder{ResponseWriter: w, conn: http.NewResponseController(w), take: take}
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	if r.started {
		return
	}
	r.started = true
	r.ResponseWriter.WriteHeader(code)
}

// Write sends an answer in parts, each of which the client has to take in
// time. In between, as while an event stream has nothing to say, it has all
// the time there is.
func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	r.started = true
	written := 0
	for {
		r.hurry()
		n, err := r.ResponseWriter.Write(b[written:min(written+answerPart, len(b))])
		r.relax()
		written += n
		r.bytes += n
		if err != nil || written >= len(b) {
			return written, err
		}
	}
}

// Flush lets streaming responses such as Server-Sent Events through, and
// FlushError says whether they got there.
func (r *statusRecorder) Flush() { _ = r.FlushError() }

func (r *statusRecorder) FlushError() error {
	r.hurry()
	defer r.relax()
	return r.conn.Flush()
}

// hurry ends the request unless the client takes what is sent next in time,
// and relax lets it be again.
func (r *statusRecorder) hurry() {
	now := time.Now()
	r.deadline(r.conn.SetWriteDeadline, now.Add(r.take))
	r.waits(now)
}

func (r *statusRecorder) relax() {
	r.works()
	r.deadline(r.conn.SetWriteDeadline, time.Time{})
}

// waits says since when the panel waits for the client, and works that it
// has something to do for them again.
func (r *statusRecorder) waits(since time.Time) {
	r.guest.idle(since)
	r.errand.Idle(since)
}

func (r *statusRecorder) works() {
	r.errand.Busy()
	r.guest.busy()
}

// readBy ends the request unless what it is sent next comes by then.
func (r *statusRecorder) readBy(by time.Time) { r.deadline(r.conn.SetReadDeadline, by) }

// deadline sets one of the connection's, as long as that is for the request
// to do: a proxy may still read the body of one that is answered. A writer
// that isn't a connection's, such as the one of a request made in the panel's
// own process, has none.
func (r *statusRecorder) deadline(set func(time.Time) error, at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.cut && !r.over {
		_ = set(at)
	}
}

// end has the panel wait for the client no longer, which ends the request. It
// closes the connection as well when the request has to be over now, or isn't
// soon. Others call it, who need its place.
func (r *statusRecorder) end(now bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.over {
		return
	}
	if !r.cut {
		r.cut = true
		past := time.Now().Add(-time.Minute)
		_ = r.conn.SetReadDeadline(past)
		_ = r.conn.SetWriteDeadline(past)
		if !now {
			r.late = time.AfterFunc(r.linger, func() { r.end(true) })
		}
	}
	if now {
		r.errand.HangUp()
	}
}

// finish sees what is left of the answer on its way, and gives back what the
// request has: its handler is done.
func (r *statusRecorder) finish() {
	if r.started {
		if len(r.guest) > 0 {
			// The HTTP server would only send it once the place is free.
			_ = r.FlushError()
		}
		r.hurry()
	}
	r.guest.leave()
	r.errand.Leave()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.over = true
	if r.late != nil {
		r.late.Stop()
	}
}

// Unwrap gives http.ResponseController access to the original writer.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Handler returns the server wrapped in its middleware: request IDs,
// recovery, access logs, panel.allow_from, authentication, rate limits and
// how long the panel waits for whoever asks.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		s.requests.Add(1)
		isAPI := r.URL.Path == apiRoot || strings.HasPrefix(r.URL.Path, apiRoot+"/")
		id := r.Header.Get("X-Request-Id")
		if !requestIDPattern.MatchString(id) {
			id = string(store.NewID(store.PrefixRequest))
		}
		w.Header().Set("X-Request-Id", id)
		connection := auth.ConnectionFrom(r.Context())
		rec := record(w, s.patience.refused)
		rec.errand = connection.Begin()
		if r.ProtoMajor > 1 {
			rec.linger = s.patience.linger
		}
		// The time the HTTP server gives a request is for those it answers by
		// itself. A body has it until the panel waits for that (limitBody).
		rec.relax()
		var actor *auth.Actor
		var client auth.Client
		defer func() {
			p := recover()
			if p != nil && rec.status == 0 {
				writeProblem(rec, i18n.ErrInternal.New())
			}
			rec.finish()
			// What strangers ask for, and what is refused for being too much,
			// comes as often as they like.
			log := s.opts.Log
			if actor == nil || rec.status == http.StatusTooManyRequests {
				log = s.sparing
			}
			method, path := logspace.Cut(r.Method, maxLoggedMethod), logspace.Cut(s.loggedPath(r.URL.Path), maxLoggedPath)
			if p != nil {
				log.Error("request panicked", "request", id, "method", method, "path", path, "panic", p, "stack", string(debug.Stack()))
			}
			level := slog.LevelInfo
			if r.URL.Path == Prefix+"/health" || !isAPI && rec.status < http.StatusBadRequest {
				// Load balancers ask for the health often, and every look at
				// the panel for dozens of its files.
				level = slog.LevelDebug
			}
			log.Log(r.Context(), level, "request", "request", id, "method", method, "path", path,
				"status", rec.status, "bytes", rec.bytes, "duration", time.Since(start).Round(time.Microsecond),
				"actor", actor.String(), "remote", r.RemoteAddr, "client", client.IP)
		}()
		client = clientOf(r, trustedForwarder(r, s.opts.Dev))
		setSecurityHeaders(rec.Header(), isAPI)
		if client.Secure {
			setStrictTransport(rec.Header(), s.opts.StrictTransport != nil && s.opts.StrictTransport(r))
		}
		if len(s.opts.AllowFrom) > 0 && !s.allowed(addrPort(client.IP)) {
			s.turnAway(rec, r, client.IP, ErrAddressNotAllowed.New("address", client.IP))
			return
		}
		if s.opts.ReachedFrom != nil {
			s.opts.ReachedFrom(client.IP)
		}
		if ip, err := netip.ParseAddr(client.IP); err == nil && s.opts.Stranger != nil {
			client.Stranger = s.opts.Stranger(ip)
		}
		if isAPI && r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			if err := s.crossSite(r); err != nil {
				s.turnAway(rec, r, client.IP, err)
				return
			}
		}
		ctx := withAudit(events.WithRequestID(r.Context(), id), s.services().Audit, s.opts.Log)
		ctx = withConfirmer(withOrigin(auth.WithClient(ctx, client), r, client), s)
		ctx = context.WithValue(ctx, followingKey{}, s.following)
		if strings.HasPrefix(r.URL.Path, providerPath+"/") {
			ctx = context.WithValue(ctx, queryKey{}, r.URL.Query())
		}
		ctx, reissued := identity.WithReissue(ctx)
		found, err := s.opts.Auth.Authenticate(ctx, r)
		if reissued.Issued != nil {
			// The session got a new secret because what its person may do
			// changed; the browser keeps the new one from this answer on.
			cookie := sessionCookie(reissued.Issued, client.Secure)
			http.SetCookie(rec, &cookie)
		}
		switch {
		case err != nil:
			// Credentials that aren't valid, such as an expired session
			// cookie, only matter to operations that need a signed-in actor.
			// Everything else, the UI and its sign-in screen included,
			// treats the request as anonymous.
			ctx = context.WithValue(ctx, authErrorKey{}, err)
		case found != nil:
			actor = found
			ctx = auth.WithActor(ctx, actor)
			connection.Known()
			if s.opts.SignedInAt != nil {
				s.opts.SignedInAt(r, actor)
			}
		}
		if who, ok := s.pathActor(r.URL.Path); ok {
			// The token in the path signs the request in, never the
			// session it carries.
			actor = who
			ctx = auth.WithActor(ctx, who)
		}
		// The panel's own files are the same for everyone, and so is how it
		// gives them out, but nobody who is signed in waits for strangers.
		known := actor != nil && isAPI
		if known {
			rec.take = s.patience.take
		} else {
			crowd := s.crowd
			if actor != nil {
				crowd = s.people
			}
			g, ok := crowd.enter(client.IP, r.ContentLength, rec.end)
			if !ok {
				rec.Header().Set("Retry-After", "1")
				s.turnAway(rec, r, client.IP, i18n.ErrRateLimited.New("retryAfter", "1"))
				return
			}
			rec.guest, rec.take = g, s.patience.stranger
		}
		s.patience.limitBody(rec, r, known)
		if isAPI {
			rec.Header().Set("Cache-Control", "no-store")
			// Load balancers ask for the health often; it is never limited.
			if r.URL.Path != Prefix+"/health" {
				// The headers describe the caller's bucket: how many requests
				// it holds when full, how many are left, and the seconds
				// until it is full again.
				ok, q, wait := s.limiter.allow(actor, client.IP)
				if q.limit > 0 {
					rec.Header().Set("RateLimit-Limit", strconv.Itoa(q.limit))
					rec.Header().Set("RateLimit-Remaining", strconv.Itoa(q.remaining))
					rec.Header().Set("RateLimit-Reset", retryAfter(q.reset))
				}
				if !ok {
					after := retryAfter(wait)
					rec.Header().Set("Retry-After", after)
					writeProblem(rec, i18n.ErrRateLimited.New("retryAfter", after))
					return
				}
			}
		}
		s.mux.ServeHTTP(rec, r.WithContext(ctx))
	})
}

// allowed reports whether a client address is inside panel.allow_from.
func (s *Server) allowed(remote string) bool {
	ap, err := netip.ParseAddrPort(remote)
	if err != nil {
		return false
	}
	// A client on IPv4 reaches a dual-stack listener as an IPv4-mapped IPv6
	// address.
	addr := ap.Addr().Unmap()
	for _, p := range s.opts.AllowFrom {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// turnAway refuses a request before the panel does anything for it. One whose
// body is still on its way is over with the answer: the HTTP server would
// read the rest first, and wait for it as long as that takes. Once more
// refusals are on their way than the panel keeps, it hangs up instead.
func (s *Server) turnAway(rec *statusRecorder, r *http.Request, ip string, err error) {
	if at, ok := s.refused.Take(ip, rec.end); ok {
		rec.guest = guest{at}
	} else if rec.errand != nil {
		rec.errand.HangUp()
		return
	}
	if r.ProtoMajor == 1 && r.ContentLength != 0 {
		rec.Header().Set("Connection", "close")
	}
	rec.readBy(time.Now().Add(rec.take))
	writeProblem(rec, err)
}

func writeProblem(w http.ResponseWriter, err error) {
	p := httpapi.FromError(err)
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(p.Status)
	if encErr := json.NewEncoder(w).Encode(p); encErr != nil {
		slog.Error("writing a problem response", "error", fmt.Sprint(encErr))
	}
}
