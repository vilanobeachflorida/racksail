package edge

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
)

// A server at home often has no full hostname, so no name of its own to
// serve an app under. A route can have a port there instead (Route.Port),
// which people reach at whatever name or address they reach the server by.
//
// The edge listens on those ports itself and speaks TLS there with the
// panel's certificate, then hands the connections to a server of Caddy's
// that listens nowhere else. So ports come and go with their routes without
// Caddy loading its configuration again, which would cut off what is open,
// and a port something else on the server took holds up its own route
// alone.

// PanelCookies starts the name of every cookie the panel sets, and of
// those its sign-in sets at what the edge serves.
const PanelCookies = "racksail_"

const (
	// portsNetwork is the network Caddy's server for the routes at ports of
	// their own listens on: the connections ownPorts hands over.
	portsNetwork = "racksail-ports"
	// acceptRetry is how long the edge waits when it can't accept a
	// connection, as when it has too many files open.
	acceptRetry = 100 * time.Millisecond
)

// ownPorts listens on the ports routes have of their own.
type ownPorts struct {
	edge *Edge
	// conns are the connections waiting for Caddy to take them.
	conns chan net.Conn
	// retry is how long a port that something else listens on waits before
	// the edge tries it again. Tests shorten it.
	retry time.Duration

	mu     sync.Mutex
	open   map[int]*openPort
	failed map[int]error
}

// openPort is a port the edge listens on, until done.
type openPort struct {
	ln   net.Listener
	done chan struct{}
}

func (o *openPort) close() {
	close(o.done)
	o.ln.Close()
}

func newOwnPorts(e *Edge) *ownPorts {
	return &ownPorts{edge: e, conns: make(chan net.Conn), retry: 10 * time.Second, open: map[int]*openPort{}, failed: map[int]error{}}
}

// sync listens on the ports the table's routes have, while the edge serves,
// and on no other. It reports whether it couldn't listen on one of them.
func (p *ownPorts) sync() (failed bool) {
	want := map[int]bool{}
	if p.edge.Running() {
		want = p.edge.table.ports()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for port, o := range p.open {
		if !want[port] {
			o.close()
			delete(p.open, port)
		}
	}
	maps.DeleteFunc(p.failed, func(port int, _ error) bool { return !want[port] })
	for port := range want {
		if p.open[port] != nil {
			continue
		}
		ln, err := p.listen(port)
		if err != nil {
			if p.failed[port] == nil {
				p.edge.log.Error("listening on a route's port", "port", port, "error", err)
			}
			p.failed[port] = err
			continue
		}
		delete(p.failed, port)
		o := &openPort{ln: ln, done: make(chan struct{})}
		p.open[port] = o
		go p.accept(o)
	}
	return len(p.failed) > 0
}

// listen opens a port on the addresses the edge serves HTTPS on. A browser
// that is given the address without https:// is sent there with it.
func (p *ownPorts) listen(port int) (net.Listener, error) {
	host, _, err := net.SplitHostPort(p.edge.opts.HTTPS)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	return tls.NewListener(new(caddyhttp.HTTPRedirectListenerWrapper).WrapListener(ln), &tls.Config{
		MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}, GetCertificate: p.edge.portCertificate,
	}), nil
}

// accept hands a port's connections to Caddy until the port closes.
func (p *ownPorts) accept(o *openPort) {
	for {
		conn, err := o.ln.Accept()
		if err != nil {
			select {
			case <-o.done:
				return
			case <-time.After(acceptRetry):
				continue
			}
		}
		select {
		case p.conns <- conn:
		case <-o.done:
			conn.Close()
			return
		}
	}
}

// close stops listening on every port.
func (p *ownPorts) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for port, o := range p.open {
		o.close()
		delete(p.open, port)
	}
	clear(p.failed)
}

// state returns the ports the edge listens on, and why it can't listen on
// one it should.
func (p *ownPorts) state() (open []int, failed error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if ports := slices.Sorted(maps.Keys(p.failed)); len(ports) > 0 {
		failed = fmt.Errorf("listening on port %d: %w", ports[0], p.failed[ports[0]])
	}
	return slices.Sorted(maps.Keys(p.open)), failed
}

// listenAtPorts gives Caddy's server for the routes at ports of their own
// what it listens on; host is the edge's instance. It listens as long as
// the configuration it is for lasts: Caddy leaves the servers of one that
// failed to start running, which would take connections nobody answers.
func listenAtPorts(ctx context.Context, _, host, _ string, _ uint, _ net.ListenConfig) (any, error) {
	e, err := lookup(host)
	if err != nil {
		return nil, err
	}
	l := &portsListener{conns: e.ports.conns, closed: make(chan struct{})}
	context.AfterFunc(ctx, func() { l.Close() })
	return l, nil
}

// portsListener accepts the connections of every port the edge listens on.
// While Caddy goes from one configuration to the next there are two, and
// either takes a connection.
type portsListener struct {
	conns  <-chan net.Conn
	once   sync.Once
	closed chan struct{}
}

// Accept implements net.Listener.
func (l *portsListener) Accept() (net.Conn, error) {
	select {
	case <-l.closed:
		return nil, net.ErrClosed
	default:
	}
	select {
	case <-l.closed:
		return nil, net.ErrClosed
	case conn := <-l.conns:
		return conn, nil
	}
}

// Close implements net.Listener.
func (l *portsListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

// Addr implements net.Listener.
func (l *portsListener) Addr() net.Addr { return portsAddr{} }

type portsAddr struct{}

func (portsAddr) Network() string { return portsNetwork }
func (portsAddr) String() string  { return "the ports of routes" }

// arrivedAt is the port of the server a request arrived at.
func arrivedAt(r *http.Request) int {
	addr, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if tcp, ok := addr.(*net.TCPAddr); ok {
		return tcp.Port
	}
	return 0
}

// portHandler stands between a route at a port of its own and what
// answers it. Browsers share cookies among all ports of a host, so the
// panel's come along with every request, and the ones its sign-in set at
// other ports: the upstream gets none of them and sets none. Nor does it
// have browsers insist on HTTPS, which would count for every port of the
// host too, those of apps that only speak HTTP among them.
type portHandler struct{}

// CaddyModule implements caddy.Module.
func (portHandler) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "http.handlers.racksail_port", New: func() caddy.Module { return new(portHandler) }}
}

// ServeHTTP implements caddyhttp.MiddlewareHandler.
func (portHandler) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	if cookies := r.Header.Values("Cookie"); len(cookies) > 0 {
		r.Header.Del("Cookie")
		for _, c := range cookies {
			if c = withoutPanelCookies(c); c != "" {
				r.Header.Add("Cookie", c)
			}
		}
	}
	// Some programs only make addresses of their own with the port when they
	// are told it apart from the host.
	r.Header.Set("X-Forwarded-Port", strconv.Itoa(arrivedAt(r)))
	return next.ServeHTTP(&portWriter{ResponseWriterWrapper: &caddyhttp.ResponseWriterWrapper{ResponseWriter: w}}, r)
}

// withoutPanelCookies is a Cookie header without the panel's cookies, nor
// the gaps that taking one out earlier left.
func withoutPanelCookies(header string) string {
	return strings.TrimSpace(strings.Join(slices.DeleteFunc(strings.Split(header, ";"), func(c string) bool {
		return panelCookie(c) || strings.TrimSpace(c) == ""
	}), ";"))
}

// panelCookie reports whether a cookie, as name=value with whatever follows
// it, is one of the panel's.
func panelCookie(c string) bool { return strings.HasPrefix(strings.TrimSpace(c), PanelCookies) }

// portWriter leaves out of an answer what would count for other ports of
// the host than the route's.
type portWriter struct {
	*caddyhttp.ResponseWriterWrapper
	wrote bool
}

// WriteHeader implements http.ResponseWriter.
func (w *portWriter) WriteHeader(code int) {
	h := w.Header()
	h.Del("Strict-Transport-Security")
	if cookies := h.Values("Set-Cookie"); slices.ContainsFunc(cookies, panelCookie) {
		h["Set-Cookie"] = slices.DeleteFunc(slices.Clone(cookies), panelCookie)
	}
	w.wrote = w.wrote || code >= 200 || code == http.StatusSwitchingProtocols
	w.ResponseWriterWrapper.WriteHeader(code)
}

// Write implements http.ResponseWriter.
func (w *portWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriterWrapper.Write(b)
}

var (
	_ caddyhttp.MiddlewareHandler = portHandler{}
	_ net.Listener                = (*portsListener)(nil)

	errNoPanelTLS = errors.New("the panel hasn't given the edge its certificate yet")
)
