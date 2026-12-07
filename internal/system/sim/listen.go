package sim

import (
	"context"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A simulated server runs no programs, so nothing answers on its ports
// unless the simulation of a program says how it would: RegisterService
// for the server a unit runs, such as Adminer's PHP on loopback, and
// RegisterImage for what the containers of an image serve. Connect reaches
// them as a program on the server would, which is how racksail dev's edge
// hands visitors to what the simulated server runs. They speak HTTP/1.1,
// as the edge does with its upstreams, but for those RegisterStream
// simulates, which speak a protocol of their own, such as a mail server's.

// Handler answers the HTTP requests a simulated server takes. It runs
// without the machine's lock held, so it may use the machine's adapters.
type Handler func(m *Machine, w http.ResponseWriter, r *http.Request)

// StreamHandler serves one connection to a simulated server that doesn't
// speak HTTP, until either end closes it. It runs without the machine's
// lock held, and closes the connection when it returns.
type StreamHandler func(m *Machine, conn net.Conn)

// Container is the running container a connection reached.
type Container struct {
	ID   string
	Spec system.ContainerSpec
	// Hostname is the machine's name as the container's programs see it.
	Hostname string
	// Addresses are the container's own, loopback first.
	Addresses []netip.Addr
	// Port is the port in the container the connection reached.
	Port uint16
}

// Image is what the containers of an image serve.
type Image struct {
	// Ports are the ports a container listens on inside, by how it was
	// created, such as by its environment or its command.
	Ports func(spec system.ContainerSpec) []uint16
	// Serve answers the HTTP requests a container takes on them. It runs
	// without the machine's lock held.
	Serve func(m *Machine, c Container, w http.ResponseWriter, r *http.Request)
}

var (
	listenMu sync.RWMutex
	services []service
	images   = map[string]Image{}
	// ephemeral numbers the ports connections on a machine come from.
	ephemeral atomic.Uint32
)

// service is the server a unit runs: serve for one that speaks HTTP,
// stream for one that doesn't.
type service struct {
	unit, network, address string
	serve                  Handler
	stream                 StreamHandler
}

// RegisterService simulates the server a unit runs while it is active, on
// address: host:port on the tcp network, where an unspecified host such as
// 0.0.0.0 listens on every address of the machine, or a socket's path on
// the unix network. Modules call it from init functions in their
// simulation code.
func RegisterService(unit, network, address string, serve Handler) {
	listenMu.Lock()
	defer listenMu.Unlock()
	services = append(services, service{unit: unit, network: network, address: address, serve: serve})
}

// RegisterStream simulates a server a unit runs that speaks a protocol of
// its own, such as SMTP, on address, as RegisterService does one that
// speaks HTTP.
func RegisterStream(unit, network, address string, serve StreamHandler) {
	listenMu.Lock()
	defer listenMu.Unlock()
	services = append(services, service{unit: unit, network: network, address: address, stream: serve})
}

// RegisterImage simulates what the containers of an image serve, by the
// image's repository as system.ImageRef's Repository names it, such as
// docker.io/traefik/whoami.
func RegisterImage(repository string, img Image) {
	listenMu.Lock()
	defer listenMu.Unlock()
	images[repository] = img
}

// Connect connects to what listens on address on the machine, as a program
// on the machine would: the server of a unit while the unit runs and isn't
// frozen, and a running container on the ports it publishes, or on its own
// with the host's network. Where nothing listens, the connection is
// refused with system.ErrNotFound.
func (m *Machine) Connect(ctx context.Context, network, address string) (net.Conn, error) {
	l, err := m.listening(ctx, network, address)
	if err != nil {
		return nil, err
	}
	client, server := net.Pipe()
	there := &pipeConn{Conn: server, local: l.local, remote: l.remote}
	if l.stream != nil {
		go func() {
			defer there.Close()
			l.stream(there)
		}()
	} else {
		go serveConn(there, l.serve)
	}
	return &pipeConn{Conn: client, local: l.remote, remote: l.local}, nil
}

// listener is what answers on an address of the machine: its handler, or
// what serves a connection that doesn't speak HTTP, the address that
// answers, and where the connection comes from as it sees it.
type listener struct {
	serve         http.Handler
	stream        func(net.Conn)
	local, remote net.Addr
}

func (m *Machine) listening(ctx context.Context, network, address string) (listener, error) {
	listenMu.RLock()
	svcs, imgs := slices.Clone(services), maps.Clone(images)
	listenMu.RUnlock()
	if err := m.lock(ctx); err != nil {
		return listener{}, err
	}
	defer m.mu.Unlock()
	if err := m.record("probe", "connect", network+" "+address); err != nil {
		return listener{}, err
	}
	refused := fmt.Errorf("dial %s %s: connect: connection refused: %w", network, address, system.ErrNotFound)
	switch network {
	case "unix":
		for _, s := range svcs {
			if s.network == "unix" && s.address == address && m.runs(s.unit) {
				return m.serviceListener(s, &net.UnixAddr{Name: address, Net: "unix"}, &net.UnixAddr{Net: "unix"}), nil
			}
		}
		return listener{}, refused
	case "tcp", "tcp4", "tcp6":
	default:
		return listener{}, invalid("network %q", network)
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return listener{}, invalid("address %q", address)
	}
	if host == "localhost" {
		host = "127.0.0.1"
	}
	addr, err := netip.ParseAddr(host)
	n, perr := strconv.ParseUint(port, 10, 16)
	if err != nil || perr != nil || n == 0 {
		return listener{}, invalid("address %q", address)
	}
	to := netip.AddrPortFrom(addr.Unmap(), uint16(n))
	if !to.Addr().IsLoopback() && !m.hasAddress(to.Addr()) {
		return listener{}, refused
	}
	// A connection made on the machine comes from the address it went to.
	from := netip.AddrPortFrom(to.Addr(), nextEphemeral())
	for _, s := range svcs {
		at, err := netip.ParseAddrPort(s.address)
		if s.network != "tcp" || err != nil || at.Port() != to.Port() {
			continue
		}
		if (at.Addr().Unmap() == to.Addr() || at.Addr().IsUnspecified()) && m.runs(s.unit) {
			return m.serviceListener(s, net.TCPAddrFromAddrPort(to), net.TCPAddrFromAddrPort(from)), nil
		}
	}
	if l, ok := m.containerListening(to, from, imgs); ok {
		return l, nil
	}
	return listener{}, refused
}

// runs reports whether a unit runs and answers. The caller holds m.mu.
func (m *Machine) runs(unit string) bool {
	return m.unitState(unit).Active() && !m.frozenUnit(unit)
}

// serviceListener is what answers for a unit's server on an address.
func (m *Machine) serviceListener(s service, local, remote net.Addr) listener {
	if s.stream != nil {
		serve := s.stream
		return listener{stream: func(conn net.Conn) { serve(m, conn) }, local: local, remote: remote}
	}
	serve := s.serve
	return listener{serve: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serve(m, w, r) }), local: local, remote: remote}
}

// containerListening finds the running container that answers on an
// address of the machine: on a port it publishes there, or with the host's
// network, on a port it listens on. A container sharing another's network
// answers on the ports the other publishes. The caller holds m.mu.
func (m *Machine) containerListening(to, from netip.AddrPort, imgs map[string]Image) (listener, bool) {
	for _, key := range slices.Sorted(maps.Keys(m.engines)) {
		eng := m.engines[key]
		for _, name := range sortedContainers(eng) {
			c := eng.Containers[name]
			if c.State != "running" {
				continue
			}
			ns := c
			if other, shared := c.Spec.SharesNetworkOf(); shared {
				if ns = eng.container(other); ns == nil || ns.State != "running" {
					continue
				}
			}
			port := to.Port()
			if ns.Spec.Network != "host" {
				if port = published(ns.Spec.Ports, to); port == 0 {
					continue
				}
			}
			img, ok := imageOf(eng, c, imgs)
			if !ok || img.Serve == nil || img.Ports == nil || !slices.Contains(img.Ports(c.Spec), port) {
				continue
			}
			ctr := Container{ID: c.ID, Spec: c.Spec, Hostname: c.Spec.Hostname, Addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}, Port: port}
			local, remote := to, from
			if ns.Spec.Network == "host" {
				if ctr.Hostname == "" {
					ctr.Hostname = m.hostname
				}
			} else {
				if ctr.Hostname == "" {
					ctr.Hostname = ns.ID[:min(12, len(ns.ID))]
				}
				for _, network := range slices.Sorted(maps.Keys(ns.Networks)) {
					for _, a := range []string{ns.Networks[network].IPv4, ns.Networks[network].IPv6} {
						if ip, err := netip.ParseAddr(a); err == nil {
							ctr.Addresses = append(ctr.Addresses, ip)
						}
					}
				}
				// The engine's proxy hands the connection on from the
				// gateway of the container's network.
				if len(ctr.Addresses) > 1 {
					local = netip.AddrPortFrom(ctr.Addresses[1], port)
					if gw, ok := eng.gateway(ns); ok {
						remote = netip.AddrPortFrom(gw, from.Port())
					}
				}
			}
			serve := img.Serve
			return listener{
				serve:  http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serve(m, ctr, w, r) }),
				local:  net.TCPAddrFromAddrPort(local),
				remote: net.TCPAddrFromAddrPort(remote),
			}, true
		}
	}
	return listener{}, false
}

// published returns the port in the container a binding publishes at an
// address of the machine, or 0 when none does.
func published(ports []system.PortBinding, to netip.AddrPort) uint16 {
	for _, p := range ports {
		if p.HostPort != to.Port() || (p.Protocol != "" && p.Protocol != "tcp") {
			continue
		}
		if p.HostIP == "" {
			return p.ContainerPort
		}
		if ip, err := netip.ParseAddr(p.HostIP); err == nil && (ip.IsUnspecified() || ip.Unmap() == to.Addr()) {
			return p.ContainerPort
		}
	}
	return 0
}

// gateway is the gateway of the first network a container joined. The
// caller holds m.mu.
func (eng *simEngine) gateway(c *simContainer) (netip.Addr, bool) {
	network := c.Spec.Network
	if _, ok := c.Networks[network]; !ok {
		names := slices.Sorted(maps.Keys(c.Networks))
		if len(names) == 0 {
			return netip.Addr{}, false
		}
		network = names[0]
	}
	n, ok := eng.Networks[network]
	if !ok {
		return netip.Addr{}, false
	}
	for _, s := range n.Subnets {
		if gw, err := netip.ParseAddr(s.Gateway); err == nil {
			return gw, true
		}
		if p, err := netip.ParsePrefix(s.Subnet); err == nil {
			return p.Addr().Next(), true
		}
	}
	return netip.Addr{}, false
}

// imageOf finds what a container's image serves, by the repositories its
// image is known by. The caller holds m.mu.
func imageOf(eng *simEngine, c *simContainer, imgs map[string]Image) (Image, bool) {
	var refs []string
	if img, ok := eng.Images[c.ImageID]; ok {
		refs = append(append(refs, img.RepoTags...), img.RepoDigests...)
	}
	for _, ref := range append(refs, c.Spec.Image) {
		if r, err := system.ParseImageRef(ref); err == nil {
			if img, ok := imgs[r.Repository()]; ok {
				return img, true
			}
		}
	}
	return Image{}, false
}

// nextEphemeral returns a port from Linux's ephemeral range.
func nextEphemeral() uint16 {
	return uint16(32768 + ephemeral.Add(1)%28232)
}

// pipeConn is one end of a connection on the machine, with the addresses
// each end has there.
type pipeConn struct {
	net.Conn
	local, remote net.Addr
}

func (c *pipeConn) LocalAddr() net.Addr  { return c.local }
func (c *pipeConn) RemoteAddr() net.Addr { return c.remote }

// serveConn serves HTTP on one connection until either end closes it.
func serveConn(conn net.Conn, h http.Handler) {
	ln := &connListener{conn: conn, closed: make(chan struct{})}
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ConnState: func(_ net.Conn, s http.ConnState) {
			if s == http.StateClosed || s == http.StateHijacked {
				ln.Close()
			}
		},
	}
	_ = srv.Serve(ln)
}

// connListener hands an HTTP server one connection, and stops it once the
// connection is closed.
type connListener struct {
	conn     net.Conn
	accepted bool
	once     sync.Once
	closed   chan struct{}
}

// Accept is called by one goroutine at a time, the server's.
func (l *connListener) Accept() (net.Conn, error) {
	if !l.accepted {
		l.accepted = true
		return l.conn, nil
	}
	<-l.closed
	return nil, net.ErrClosed
}

func (l *connListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *connListener) Addr() net.Addr { return l.conn.LocalAddr() }
