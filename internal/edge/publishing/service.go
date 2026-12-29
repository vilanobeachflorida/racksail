package publishing

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// Options configure the service.
type Options struct {
	// Store is where publications and certificates are read from outside
	// the change pipeline, as the edge's checks do.
	Store store.Reader
	// Capabilities has what Publish asks other modules for: DNS records
	// where the server serves a host's zone, and the addresses they name.
	Capabilities *capabilities.Registry
	// Router is the edge's routing table. The certificates of bundle routes
	// come from it too when it is an edge.CertificateKeeper.
	Router edge.Router
	// Users, SignedIn and Authorizer decide who the panel's sign-in lets
	// through: who a person is, whether what they signed in with still
	// works, and whether they may use what a publication belongs to.
	Users      auth.Directory
	SignedIn   auth.SignInChecker
	Authorizer auth.Authorizer
	// Sessions keeps sign-ins to publications; in memory when nil.
	Sessions Sessions
	// Enqueue asks for a resource to be reconciled again, as when the edge
	// has renewed a certificate a service reads.
	Enqueue func(id store.ID, reason string)
	// Hostname is the server's, which the panel is reached at and
	// temporary hosts are under. Without a full one, what is published
	// without a host gets a port of the server.
	Hostname string
	// GoesBy reports whether the server goes by a name at home, where
	// people reach the panel on its own port. Only what is the server's own
	// is published under those.
	GoesBy func(host string) bool
	// UsedPorts returns the TCP ports of the server modules' resources
	// take, and PortFree reports whether nothing listens on one now. No
	// publication is given a port that is taken; either may be nil, as
	// where there is nothing else.
	UsedPorts func(ctx context.Context, rd store.Reader) ([]int, error)
	PortFree  func(port int) bool
	// RunDir holds the platform's own sockets, which no publication's
	// upstream may be.
	RunDir string
	// Panel is where the edge asks the panel about requests: its
	// edge-facing socket, or its own port on a loopback address.
	Panel func() (edge.Upstream, error)
	// PanelURL is where browsers reach the panel to sign in, such as
	// https://panel.example.com, without a trailing slash.
	PanelURL func() string
	// PanelAt is where a browser that reaches the server at host, a name or
	// an address, reaches the panel, for what is published at a port of the
	// server. It is at another host when the panel only listens on that.
	PanelAt func(host string) string
	// Themes dress the edge's own pages for what a reseller's customers
	// publish in the reseller's theme. Without them, or for what the
	// server hosts, they wear the server's, as the edge does itself.
	Themes *themes.Service
	Log    *slog.Logger
	Now    func() time.Time
}

// Service is the core's side of publishing through the edge: it provides
// capabilities.Edge and capabilities.Certificates, reconciles what they
// make into the edge's routes and the services' certificate files, and
// answers the edge's questions about who may reach a publication with the
// panel's sign-in in front.
type Service struct {
	opts Options
	// under is the hostname temporary names are put under: the server's
	// when it is a full one.
	under string
	codes *codes
	seen  *verdicts
	// catalog has the words of the pages people see while signing in.
	catalog *i18n.Catalog

	mu       sync.Mutex
	panel    func() (edge.Upstream, error)
	panelURL func() string
	panelAt  func(host string) string
}

var (
	_ capabilities.EdgePublishing      = (*Service)(nil)
	_ capabilities.ServiceCertificates = (*Service)(nil)
)

// New returns the service.
func New(opts Options) *Service {
	if opts.Sessions == nil {
		opts.Sessions = NewMemorySessions()
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	opts.Hostname = strings.ToLower(strings.TrimSuffix(opts.Hostname, "."))
	catalog, err := Messages()
	if err != nil {
		// The translations that can't be read are left out; English and the
		// rest still serve.
		opts.Log.Warn("reading the translations of the sign-in pages", "error", err)
	}
	s := &Service{opts: opts, codes: newCodes(), seen: newVerdicts(), catalog: catalog, panel: opts.Panel, panelURL: opts.PanelURL, panelAt: opts.PanelAt}
	if FullHostname(opts.Hostname) {
		s.under = opts.Hostname
	}
	return s
}

// UsePanel changes where the edge and browsers reach the panel, for a
// panel whose address is only known once it listens, as in tests.
func (s *Service) UsePanel(upstream edge.Upstream, url string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.panel = func() (edge.Upstream, error) { return upstream, nil }
	s.panelURL = func() string { return strings.TrimSuffix(url, "/") }
	s.panelAt = func(string) string { return strings.TrimSuffix(url, "/") }
}

// ErrNoPanel says the edge has no way to ask the panel about requests.
var ErrNoPanel = errors.New("the edge can't reach the panel to ask about requests: it serves neither the edge's socket nor a loopback address")

func (s *Service) panelUpstream() (edge.Upstream, error) {
	s.mu.Lock()
	panel := s.panel
	s.mu.Unlock()
	if panel == nil {
		return edge.Upstream{}, ErrNoPanel
	}
	return panel()
}

func (s *Service) panelBase() string {
	s.mu.Lock()
	url := s.panelURL
	s.mu.Unlock()
	if url == nil {
		return ""
	}
	return strings.TrimSuffix(url(), "/")
}

// panelFor is where a browser at host reaches the panel.
func (s *Service) panelFor(host string) string {
	s.mu.Lock()
	at := s.panelAt
	s.mu.Unlock()
	if at == nil {
		return ""
	}
	return strings.TrimSuffix(at(host), "/")
}

// Hooks follow changes of the resellers' themes, which the edge's pages for
// what their customers publish wear.
func (s *Service) Hooks() []hooks.Registration {
	if s.opts.Themes == nil || s.opts.Store == nil {
		return nil
	}
	return themes.ChangedHooks(hooks.OwnerCore+":publishing", "Publishing through the edge", s.resellerThemesChanged)
}

// resellerThemesChanged has the publications of what the resellers host
// reconciled again, so the edge's pages for them wear the resellers'
// themes as they are now.
func (s *Service) resellerThemesChanged(ctx context.Context, resellers []store.ID) {
	if s.opts.Enqueue == nil {
		return
	}
	hosts := map[store.Scope]store.ID{}
	q := store.Query{Limit: store.MaxLimit}
	for {
		pubs, next, err := PublicationKind.List(ctx, s.opts.Store, q)
		if err != nil {
			s.opts.Log.Warn("finding the publications a reseller's theme dresses", "error", err)
			return
		}
		for _, p := range pubs {
			if p.Deleted() {
				continue
			}
			reseller, ok := hosts[p.Scope]
			if !ok {
				if reseller, err = themes.ResellerOf(ctx, s.opts.Store, p.Scope); err != nil {
					s.opts.Log.Warn("finding who hosts a publication", "publication", p.ID, "error", err)
					continue
				}
				hosts[p.Scope] = reseller
			}
			if reseller != "" && slices.Contains(resellers, reseller) {
				s.opts.Enqueue(p.ID, "the theme of its pages changed")
			}
		}
		if next == "" {
			return
		}
		q.Cursor = next
	}
}

// Reconcilers returns the reconcilers of publications and service
// certificates.
func (s *Service) Reconcilers() []reconcile.Reconciler {
	return []reconcile.Reconciler{
		reconcile.Typed(PublicationKind, publicationReconciler{s}),
		reconcile.Typed(CertificateKind, certificateReconciler{s}),
	}
}

// Handler serves the edge's questions about requests, and the browser
// coming back from the panel's sign-in to a publication's host, in front
// of next, which serves everything else. Both come through the edge rather
// than the API, so every request to a publication doesn't count against a
// rate limit or fill the access log.
func (s *Service) Handler(next http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+CheckPrefix+"{publication}", s.check)
	mux.HandleFunc("GET "+CallbackPrefix+"{publication}", s.callback)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, edgePaths) {
			if !s.fromEdge(r) {
				http.NotFound(w, r)
				return
			}
			mux.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// fromEdge reports whether a request reached the panel the way the edge
// reaches it: over the panel's socket, which only the edge connects to, or,
// when the panel has no socket and the edge reaches it on its own port, as
// in development, from this machine. Loopback peers aren't trusted while
// the panel has its socket, since sandboxed sites reach its port over
// loopback too, and the edge's route for the panel's hostname answers these
// paths itself (edge.PanelEdgePaths), so nobody reaches them through it.
func (s *Service) fromEdge(r *http.Request) bool {
	if local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && local.Network() == "unix" {
		return true
	}
	if up, err := s.panelUpstream(); err != nil || up.Network != "tcp" {
		return false
	}
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	return err == nil && peer.Addr().Unmap().IsLoopback()
}

// SignIn is the handler of GET /api/v1/edge/sign-in, which the panel's API
// serves signed in like its other routes.
func (s *Service) SignIn() http.Handler { return http.HandlerFunc(s.start) }

// How often the service looks after what it keeps.
const (
	watchEvery   = time.Minute
	pruneEvery   = time.Hour
	maxSessions  = 100000
	sessionLife  = 24 * time.Hour
	codeLife     = time.Minute
	verdictLife  = 30 * time.Second
	maxCodes     = 10000
	maxCodesEach = 16
	maxVerdicts  = 50000
	certRouteID  = "certificate"
	webRouteID   = "web"
	bundleTarget = "nothing is served here"
)

// Run looks after what the service keeps until ctx is done: certificates
// the edge obtained or renewed are installed where their services read
// them, and sign-ins that expired go.
func (s *Service) Run(ctx context.Context) {
	watch := time.NewTicker(watchEvery)
	defer watch.Stop()
	prune := time.NewTicker(pruneEvery)
	defer prune.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-watch.C:
			s.followCertificates(ctx)
		case <-prune.C:
			if _, err := s.opts.Sessions.Prune(ctx, s.opts.Now(), maxSessions); err != nil && ctx.Err() == nil {
				s.opts.Log.Warn("removing expired sign-ins to publications", "error", err)
			}
		}
	}
}

// followCertificates has the certificates for services reconciled again
// when the edge has one that isn't what is installed, or its state changed,
// so a renewal reaches the service's files soon after the edge made it.
func (s *Service) followCertificates(ctx context.Context) {
	keeper, ok := s.opts.Router.(edge.CertificateKeeper)
	if !ok || s.opts.Enqueue == nil || s.opts.Store == nil {
		return
	}
	var edgeOf map[string]edge.Certificate
	q := store.Query{Kind: CertificateKind.Name(), Limit: store.MaxLimit}
	for {
		page, err := s.opts.Store.List(ctx, q)
		if err != nil || len(page.Items) == 0 {
			return
		}
		// The edge's certificates are read once, when there is something
		// to compare them with.
		if edgeOf == nil {
			certs, err := keeper.Certificates(ctx)
			if err != nil {
				return
			}
			edgeOf = map[string]edge.Certificate{}
			for _, c := range certs {
				if c.Bundle != "" {
					edgeOf[c.Bundle] = c
				}
			}
		}
		for _, r := range page.Items {
			s.follow(r, edgeOf)
		}
		if page.Next == "" {
			return
		}
		q.Cursor = page.Next
	}
}

// follow has a certificate for a service reconciled again when what the
// edge has of it differs from what is installed.
func (s *Service) follow(r *store.Resource, edgeOf map[string]edge.Certificate) {
	obj, err := CertificateKind.Decode(r)
	if err != nil || r.Deleted() {
		return
	}
	c, ok := edgeOf[string(r.ID)+"/"+certRouteID]
	if !ok {
		return
	}
	switch {
	case c.Status == edge.CertValid && !c.NotAfter.Equal(obj.Status.NotAfter):
		s.opts.Enqueue(r.ID, "the edge has a new certificate")
	case c.Status == edge.CertFailed && c.Error != obj.Status.Error:
		s.opts.Enqueue(r.ID, "the edge couldn't obtain the certificate")
	}
}
