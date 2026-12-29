package edge

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"slices"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Link is the panel's Router for an edge in another process. systemd
// starts the edge the first time anything connects to its admin socket, and
// the edge should only run once something needs it, so the link reaches the
// edge only while the panel routes something the edge serves, or while the
// edge runs anyway. Until then changes wait, nobody polls for the edge's
// questions and the edge stays stopped.
//
// With the first route that isn't passive, the link sends what waited,
// the look of the edge's pages and how the panel serves itself among it,
// the route and the panel's own route, starts answering the edge's
// questions and has the edge start at boot, so sites come back after a
// reboot even when the panel doesn't.
// When the last such route goes, it takes the panel's route away, stops
// answering and the edge no longer starts at boot.
type Link struct {
	opts LinkOptions
	base context.Context

	mu      sync.Mutex
	active  map[store.ID]bool
	pending map[store.ID][]Route
	// hosts are the names and addresses the panel has the edge serve, by
	// owner, but for the panel's own.
	hosts map[store.ID][]string
	// look is the look of the edge's pages the panel last set, lookSet
	// says it set one and lookSent that the edge has it.
	look     string
	lookSet  bool
	lookSent bool
	// tls is how the panel serves itself, once it said so, and tlsSent
	// says that the edge knows.
	tls     *PanelTLS
	tlsSent bool
	stop    context.CancelFunc
	done    chan struct{}
}

// LinkOptions configure a Link.
type LinkOptions struct {
	Client *AdminClient
	// Responder answers the edge's questions.
	Responder Responder
	// Panel is the passive route that serves the panel under its hostname
	// and at the server's addresses, or nil. SetPanel changes it.
	Panel *Route
	// Running reports whether the edge runs, so a running edge gets changes
	// at once and a stopped one isn't started for them.
	Running func(ctx context.Context) (bool, error)
	// Boot has the edge start at boot, or not. Nil leaves that alone.
	Boot func(ctx context.Context, start bool) error
	// Look, unless nil, is the look of the edge's pages to start with, as
	// SetLook would set it before the edge is reached. Without one the
	// edge keeps its own until SetLook.
	Look *string
	// Signs says that the server's own authority signs for this edge, as
	// it does for the panel's own. Another server's edge has its local CA:
	// the devices that trust this server haven't said they trust that one.
	Signs bool
	Log   *slog.Logger
}

// NewLink returns a link that answers questions until ctx is done.
func NewLink(ctx context.Context, opts LinkOptions) *Link {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	l := &Link{opts: opts, base: ctx, active: map[store.ID]bool{}, pending: map[store.ID][]Route{}, hosts: map[store.ID][]string{}}
	if opts.Look != nil {
		if err := checkLook(*opts.Look); err != nil {
			opts.Log.Warn("the edge's pages keep the look they have", "error", err)
		} else {
			l.look, l.lookSet = *opts.Look, true
		}
	}
	return l
}

// Active reports whether the panel routes something the edge serves.
func (l *Link) Active() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.active) > 0
}

// Answering reports whether the link answers the edge's questions.
func (l *Link) Answering() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.stop != nil
}

// running asks whether the edge runs. When that can't be told, the change
// goes to the edge, which keeps it consistent at the cost of starting it.
func (l *Link) running(ctx context.Context) bool {
	if l.opts.Running == nil {
		return true
	}
	ok, err := l.opts.Running(ctx)
	if err != nil {
		l.opts.Log.Warn("checking whether the edge runs", "error", err)
		return true
	}
	return ok
}

// SetRoutes implements Router.
func (l *Link) SetRoutes(ctx context.Context, owner store.ID, routes []Route) error {
	routes, err := ownedRoutes(owner, routes, Route.Validate)
	if err != nil {
		return err
	}
	serves := slices.ContainsFunc(routes, func(r Route) bool { return !r.Passive })
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.hosts, owner)
	for _, r := range routes {
		l.hosts[owner] = append(l.hosts[owner], r.Hosts...)
	}
	wasActive := len(l.active) > 0
	switch {
	case serves && !wasActive:
		// The edge starts with this request, if it isn't running yet.
		if err := l.flush(ctx); err != nil {
			return err
		}
		if err := l.opts.Client.SetRoutes(ctx, owner, routes); err != nil {
			return err
		}
		l.active[owner] = true
		l.activate(ctx)
	case wasActive:
		l.catchUp(ctx)
		if err := l.opts.Client.SetRoutes(ctx, owner, routes); err != nil {
			return err
		}
		if serves {
			l.active[owner] = true
		} else {
			delete(l.active, owner)
		}
		if len(l.active) == 0 {
			l.deactivate(ctx)
		}
	case l.running(ctx):
		// The edge runs anyway, so what waited goes along.
		delete(l.pending, owner)
		if err := l.flush(ctx); err != nil {
			return err
		}
		return l.opts.Client.SetRoutes(ctx, owner, routes)
	default:
		// Nothing the edge serves needs it yet: the change waits.
		if routes == nil {
			routes = []Route{}
		}
		l.pending[owner] = routes
	}
	return nil
}

// SetPanel changes the route that serves the panel, as the names and
// addresses it is reached at change; nil takes it away. The route is
// passive: an active link sends it at once, otherwise it goes along with
// the first route the edge serves.
func (l *Link) SetPanel(ctx context.Context, route *Route) error {
	if route != nil {
		if route.Owner != PanelOwner || !route.Passive {
			return fmt.Errorf("the panel's route is a passive route of %s", PanelOwner)
		}
		if err := route.Validate(); err != nil {
			return err
		}
		r := *route
		r.Hosts = slices.Clone(route.Hosts)
		route = &r
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.opts.Panel = route
	switch {
	case len(l.active) == 0:
		return nil
	case route == nil:
		return l.opts.Client.DeleteRoutes(ctx, PanelOwner)
	default:
		return l.opts.Client.SetRoutes(ctx, PanelOwner, []Route{*route})
	}
}

// SetLook implements LookSetter. Like a change of routes, it waits for
// the first route the edge serves while the edge is stopped, and the edge
// keeps it with its routes.
func (l *Link) SetLook(ctx context.Context, look string) error {
	if err := checkLook(look); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lookSet && look == l.look && l.lookSent {
		return nil
	}
	l.look, l.lookSet, l.lookSent = look, true, false
	if len(l.active) == 0 && !l.running(ctx) {
		return nil
	}
	return l.sendLook(ctx)
}

// KeptLook implements LookKeeper.
func (l *Link) KeptLook() (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.look, l.lookSet
}

// sendLook sends the look the panel set when the edge doesn't have it
// yet. The caller holds l.mu.
func (l *Link) sendLook(ctx context.Context) error {
	if !l.lookSet || l.lookSent {
		return nil
	}
	if err := l.opts.Client.SetLook(ctx, l.look); err != nil {
		return err
	}
	l.lookSent = true
	return nil
}

// SetPanelTLS says how the panel serves itself, for the routes at ports of
// their own. Like the look of the edge's pages, it waits for the first
// route the edge serves while the edge is stopped.
func (l *Link) SetPanelTLS(ctx context.Context, t PanelTLS) error {
	if _, err := readPanelTLS(t); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.tls != nil && l.tlsSent && l.tls.equal(t) {
		return nil
	}
	l.tls, l.tlsSent = &t, false
	if len(l.active) == 0 && !l.running(ctx) {
		return nil
	}
	return l.sendTLS(ctx)
}

// sendTLS sends how the panel serves itself when the edge doesn't know
// yet. The caller holds l.mu.
func (l *Link) sendTLS(ctx context.Context) error {
	if l.tls == nil || l.tlsSent {
		return nil
	}
	if err := l.opts.Client.SetPanelTLS(ctx, *l.tls); err != nil {
		return err
	}
	l.tlsSent = true
	return nil
}

// catchUp sends what the edge didn't take before, such as through a
// server's agent that doesn't pass it on yet. Sites matter more than the
// look of the edge's own pages, or than what is at a port of its own, so
// what goes along goes either way, and this is tried again with the next
// change. The caller holds l.mu.
func (l *Link) catchUp(ctx context.Context) {
	if err := l.sendLook(ctx); err != nil {
		l.opts.Log.Warn("the edge's pages keep the look they have", "error", err)
	}
	if err := l.sendTLS(ctx); err != nil {
		l.opts.Log.Warn("the edge serves ports of their own with the certificate it has", "error", err)
	}
}

// DeleteRoutes implements Router.
func (l *Link) DeleteRoutes(ctx context.Context, owner store.ID) error {
	return l.SetRoutes(ctx, owner, nil)
}

// Routes implements Router: the routes the edge serves. A stopped edge
// serves none and isn't started to say so.
func (l *Link) Routes(ctx context.Context) ([]Route, error) {
	l.mu.Lock()
	active := len(l.active) > 0
	l.mu.Unlock()
	if !active && !l.running(ctx) {
		return []Route{}, nil
	}
	return l.opts.Client.Routes(ctx)
}

// Certificates lists the certificates the edge serves, with their state. A
// stopped edge serves none and isn't started to say so.
func (l *Link) Certificates(ctx context.Context) ([]Certificate, error) {
	l.mu.Lock()
	active := len(l.active) > 0
	l.mu.Unlock()
	if !active && !l.running(ctx) {
		return []Certificate{}, nil
	}
	return l.opts.Client.Certificates(ctx)
}

// serving reports whether the edge serves anything, without starting it.
func (l *Link) serving(ctx context.Context) bool {
	l.mu.Lock()
	active := len(l.active) > 0
	l.mu.Unlock()
	return active || l.running(ctx)
}

// ExportCertificate returns a certificate the edge obtained, and its key.
func (l *Link) ExportCertificate(ctx context.Context, subject string) (ExportedCertificate, error) {
	if !l.serving(ctx) {
		return ExportedCertificate{}, fmt.Errorf("the edge isn't running, so it has no certificate for %s: %w", subject, fs.ErrNotExist)
	}
	return l.opts.Client.ExportCertificate(ctx, subject)
}

// RenewCertificate has the edge renew a certificate it obtained now. A
// stopped edge keeps none, and isn't started to renew one.
func (l *Link) RenewCertificate(ctx context.Context, subject string) error {
	if !l.serving(ctx) {
		return fmt.Errorf("the edge isn't running, so it keeps no certificate for %s: %w", subject, fs.ErrNotExist)
	}
	return l.opts.Client.RenewCertificate(ctx, subject)
}

// Activity returns how much each route was used. A stopped edge served
// nothing and isn't started to say so.
func (l *Link) Activity(ctx context.Context) ([]RouteActivity, error) {
	if !l.serving(ctx) {
		return []RouteActivity{}, nil
	}
	return l.opts.Client.Activity(ctx)
}

// PurgeCache drops an owner's cached answers. A stopped edge caches
// nothing.
func (l *Link) PurgeCache(ctx context.Context, owner store.ID, paths []string) (int, error) {
	if !l.serving(ctx) {
		return 0, nil
	}
	return l.opts.Client.PurgeCache(ctx, owner, paths)
}

// AccessLog returns entries of an owner's access log. The logs are the
// edge's files, which it reads whether or not it serves anything, so a
// stopped edge is started to read them only while something is routed.
func (l *Link) AccessLog(ctx context.Context, owner store.ID, q AccessQuery) ([]AccessEntry, error) {
	if !l.serving(ctx) {
		return []AccessEntry{}, nil
	}
	return l.opts.Client.AccessLog(ctx, owner, q)
}

// RouteCertificate returns a bundle route's certificate and key. A
// stopped edge has none and isn't started to say so.
func (l *Link) RouteCertificate(ctx context.Context, owner store.ID, route string) (ExportedCertificate, error) {
	if !l.serving(ctx) {
		return ExportedCertificate{}, fmt.Errorf("the edge isn't running: %w", fs.ErrNotExist)
	}
	return l.opts.Client.RouteCertificate(ctx, owner, route)
}

// flush sends the changes that waited, the look of the edge's pages and
// how the panel serves itself first, so the routes are served with them
// from the start. The caller holds l.mu.
func (l *Link) flush(ctx context.Context) error {
	l.catchUp(ctx)
	for _, owner := range slices.Sorted(maps.Keys(l.pending)) {
		if err := l.opts.Client.SetRoutes(ctx, owner, l.pending[owner]); err != nil {
			return err
		}
		delete(l.pending, owner)
	}
	return nil
}

// activate sends the panel's route, starts answering questions and has the
// edge start at boot. The caller holds l.mu.
func (l *Link) activate(ctx context.Context) {
	if l.opts.Panel != nil {
		if err := l.opts.Client.SetRoutes(ctx, PanelOwner, []Route{*l.opts.Panel}); err != nil {
			l.opts.Log.Warn("the edge won't serve the panel at its hostname and addresses", "error", err)
		}
	}
	if l.stop == nil && l.opts.Responder != nil {
		qctx, cancel := context.WithCancel(l.base)
		done := make(chan struct{})
		l.stop, l.done = cancel, done
		go func() {
			defer close(done)
			AnswerQuestions(qctx, l.opts.Client, linkResponder{l.opts.Responder, l}, l.opts.Log)
		}()
	}
	if l.opts.Boot != nil {
		if err := l.opts.Boot(ctx, true); err != nil {
			l.opts.Log.Warn("having the edge start at boot", "error", err)
		}
	}
	l.opts.Log.Info("the edge serves routes; the panel answers its questions")
}

// deactivate undoes activate. The caller holds l.mu.
func (l *Link) deactivate(ctx context.Context) {
	if l.opts.Panel != nil {
		if err := l.opts.Client.DeleteRoutes(ctx, PanelOwner); err != nil {
			l.opts.Log.Warn("taking the panel's route off the edge", "error", err)
		}
	}
	// The loop ends on its own once cancelled; waiting for it here could
	// hold up a question whose answer sets routes.
	if l.stop != nil {
		l.stop()
		l.stop, l.done = nil, nil
	}
	if l.opts.Boot != nil {
		if err := l.opts.Boot(ctx, false); err != nil {
			l.opts.Log.Warn("keeping the edge from starting at boot", "error", err)
		}
	}
	l.opts.Log.Info("the edge has no routes left; the panel stops answering its questions")
}

// Close stops answering questions and waits until the last answer is
// sent.
func (l *Link) Close() {
	l.mu.Lock()
	stop, done := l.stop, l.done
	l.stop, l.done = nil, nil
	l.mu.Unlock()
	if stop != nil {
		stop()
		<-done
	}
}

// Traffic implements TrafficReader: what the edge served for each owner
// since it started. A stopped edge served nothing since and isn't started
// to say so.
func (l *Link) Traffic(ctx context.Context) (Traffic, error) {
	l.mu.Lock()
	active := len(l.active) > 0
	l.mu.Unlock()
	if !active && !l.running(ctx) {
		return Traffic{Owners: []OwnerTraffic{}}, nil
	}
	return l.opts.Client.Traffic(ctx)
}

// linkResponder answers the questions of a link's edge. An edge is what the
// internet reaches first, so the server's own authority, which devices at
// home trust, signs for it only what the panel has it serve, by the hosts
// of its routes. That a module lets a name have an on-demand certificate
// isn't enough, as it may be served by another edge.
type linkResponder struct {
	Responder
	l *Link
}

// SignCertificate implements Responder.
func (r linkResponder) SignCertificate(ctx context.Context, request string) (string, error) {
	if !r.l.opts.Signs {
		return "", ErrNoSigner
	}
	block, _ := pem.Decode([]byte(request))
	if block == nil {
		return "", errors.New("the question has no certificate request")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return "", fmt.Errorf("the certificate request: %w", err)
	}
	names := slices.Clone(csr.DNSNames)
	for _, ip := range csr.IPAddresses {
		names = append(names, ip.String())
	}
	for _, n := range names {
		if !r.l.serves(n) {
			return "", fmt.Errorf("the panel has the edge serve nothing at %s: %w", n, ErrDenied)
		}
	}
	return r.Responder.SignCertificate(ctx, request)
}

// serves reports whether the panel has the edge serve a name or an address,
// by itself or by a wildcard.
func (l *Link) serves(name string) bool {
	name = NormalizeHost(name)
	is := func(h string) bool { return h == name || wildcardMatches(h, name) }
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.opts.Panel != nil && slices.ContainsFunc(l.opts.Panel.Hosts, is) {
		return true
	}
	for _, hosts := range l.hosts {
		if slices.ContainsFunc(hosts, is) {
			return true
		}
	}
	return false
}
