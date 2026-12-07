package main

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/notify"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/dns"
	"github.com/vilanobeachflorida/racksail/modules/monitoring"
)

// devNetwork is what monitoring's checks reach what they check through in
// racksail dev, whose server is simulated and has no network: the
// simulated server and the world it finds, never the developer's own
// network or the internet. Names resolve as the simulated server resolves
// them, from its /etc/hosts and then the simulated world's DNS, with
// localhost's names on the loopback, sslip.io's at the address they
// spell, as the internet's sslip.io answers, and the server's fully
// qualified name and the names under it, where sites' temporary addresses
// are made, at the server's own addresses, as the records such a server
// needs would have them. The loopback and the simulated server's own
// addresses lead to it: its web ports to the edge here, the addresses the
// panel's process listens on to those listeners, and every other port to
// what the simulated server runs. No other address answers.
type devNetwork struct {
	machine *sim.Machine
	edge    *edge.Edge
	world   dns.Resolver
	// listening are the addresses the panel's process itself listens on,
	// which in racksail dev are the server's own, as on a server.
	listening func() []string
}

var _ monitoring.Network = devNetwork{}

// Dial implements monitoring.Network.
func (n devNetwork) Dial(ctx context.Context, network, address string, public bool) (net.Conn, error) {
	switch network {
	case "tcp", "tcp4", "tcp6":
	default:
		return nil, net.UnknownNetworkError(network)
	}
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		return nil, &net.OpError{Op: "dial", Net: network, Err: &net.AddrError{Err: "unknown port", Addr: address}}
	}
	addrs, err := n.lookup(ctx, host)
	if err != nil {
		return nil, &net.OpError{Op: "dial", Net: network, Err: err}
	}
	// As a dialer does, each address is tried in turn, and the first
	// failure is the one that says why.
	var first error
	for _, a := range addrs {
		a = a.Unmap()
		if network == "tcp4" && !a.Is4() || network == "tcp6" && !a.Is6() {
			continue
		}
		var conn net.Conn
		if public && !n.Public(ctx, a) {
			err = &net.OpError{Op: "dial", Net: network, Err: monitoring.ErrNotPublic}
		} else if conn, err = n.dial(ctx, network, netip.AddrPortFrom(a, uint16(port))); err == nil {
			return conn, nil
		}
		if first == nil {
			first = err
		}
	}
	if first == nil {
		first = &net.OpError{Op: "dial", Net: network, Err: &net.AddrError{Err: "no suitable address found", Addr: host}}
	}
	return nil, first
}

// dial connects to an address of the simulated world.
func (n devNetwork) dial(ctx context.Context, network string, to netip.AddrPort) (net.Conn, error) {
	addr := net.TCPAddrFromAddrPort(to)
	if !to.Addr().IsLoopback() && !n.own(ctx, to.Addr()) {
		return nil, &net.OpError{Op: "dial", Net: network, Addr: addr, Err: os.NewSyscallError("connect", syscall.EHOSTUNREACH)}
	}
	if target := n.listener(to); target != "" {
		var d net.Dialer
		conn, err := d.DialContext(ctx, "tcp", target)
		if err != nil {
			return nil, err
		}
		return reachedAt{Conn: conn, remote: addr}, nil
	}
	conn, err := n.machine.Connect(ctx, network, to.String())
	if errors.Is(err, system.ErrNotFound) {
		return nil, &net.OpError{Op: "dial", Net: network, Addr: addr, Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	}
	return conn, err
}

// listener is where this process listens for an address of the simulated
// server, if it does: the edge for the web ports, and what the panel's
// process listens on itself at the very address.
func (n devNetwork) listener(to netip.AddrPort) string {
	httpAddr, httpsAddr := n.edge.Addrs()
	switch to.Port() {
	case 80:
		return httpAddr
	case 443:
		return httpsAddr
	}
	for _, l := range n.listening() {
		if at, err := netip.ParseAddrPort(l); err == nil && at.Port() != 0 && at.Addr().Unmap() == to.Addr() && at.Port() == to.Port() {
			return l
		}
	}
	return ""
}

// LookupHost implements monitoring.Network.
func (n devNetwork) LookupHost(ctx context.Context, name string) ([]string, error) {
	addrs, err := n.lookup(ctx, name)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(addrs))
	for i, a := range addrs {
		out[i] = a.String()
	}
	return out, nil
}

// lookup resolves a name as the simulated server does.
func (n devNetwork) lookup(ctx context.Context, name string) ([]netip.Addr, error) {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if a, err := netip.ParseAddr(name); err == nil {
		return []netip.Addr{a.Unmap()}, nil
	}
	if addrs := n.hosts(ctx, name); len(addrs) > 0 {
		return addrs, nil
	}
	if name == "localhost" || strings.HasSuffix(name, ".localhost") {
		return []netip.Addr{netip.AddrFrom4([4]byte{127, 0, 0, 1}), netip.IPv6Loopback()}, nil
	}
	if a, ok := sslipAddr(name); ok {
		return []netip.Addr{a}, nil
	}
	if n.underServerName(ctx, name) {
		if addrs := n.serverAddrs(ctx); len(addrs) > 0 {
			return addrs, nil
		}
	}
	return n.world.LookupAddrs(ctx, name)
}

// underServerName reports whether a name is the simulated server's fully
// qualified name or one under it, when the server has a name the world
// could know it by: one with a dot that isn't a local one.
func (n devNetwork) underServerName(ctx context.Context, name string) bool {
	facts, err := n.machine.Backend().Facts.Facts(ctx)
	if err != nil {
		return false
	}
	fqdn := strings.ToLower(strings.TrimSuffix(facts.FQDN, "."))
	if !strings.Contains(fqdn, ".") || strings.HasSuffix(fqdn, ".localdomain") || strings.HasSuffix(fqdn, ".local") {
		return false
	}
	return name == fqdn || strings.HasSuffix(name, "."+fqdn)
}

// serverAddrs are the simulated server's own addresses that stand for
// public ones, IPv4 first.
func (n devNetwork) serverAddrs(ctx context.Context) []netip.Addr {
	ifaces, err := n.machine.Backend().Network.Interfaces(ctx)
	if err != nil {
		return nil
	}
	var out []netip.Addr
	for _, ifc := range ifaces {
		for _, addr := range ifc.Addresses {
			p, err := netip.ParsePrefix(addr.CIDR)
			if err != nil {
				continue
			}
			if a := p.Addr().Unmap().WithZone(""); a.IsGlobalUnicast() && !a.IsPrivate() && !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
	}
	slices.SortFunc(out, netip.Addr.Compare)
	return out
}

// hosts are the addresses the simulated server's /etc/hosts gives a name,
// which its lookups read before they ask a resolver.
func (n devNetwork) hosts(ctx context.Context, name string) []netip.Addr {
	data, err := n.machine.Backend().Files.ReadFile(ctx, system.HostsFile, 0)
	if err != nil {
		return nil
	}
	var out []netip.Addr
	for line := range strings.Lines(string(data)) {
		line, _, _ = strings.Cut(line, "#")
		fields := strings.Fields(line)
		if len(fields) < 2 || !slices.ContainsFunc(fields[1:], func(h string) bool { return strings.EqualFold(h, name) }) {
			continue
		}
		if a, err := netip.ParseAddr(fields[0]); err == nil {
			out = append(out, a.Unmap())
		}
	}
	return out
}

// sslipAddr is the address sslip.io answers a name of its own with: the
// one the name spells before the domain, in its last label with dashes
// for the dots or colons, as a site's temporary address has it, or in
// its last four labels.
func sslipAddr(name string) (netip.Addr, bool) {
	rest, ok := strings.CutSuffix(name, ".sslip.io")
	if !ok {
		return netip.Addr{}, false
	}
	labels := strings.Split(rest, ".")
	if len(labels) >= 4 {
		if a, err := netip.ParseAddr(strings.Join(labels[len(labels)-4:], ".")); err == nil && a.Is4() {
			return a, true
		}
	}
	last := labels[len(labels)-1]
	for _, sep := range []string{".", ":"} {
		if a, err := netip.ParseAddr(strings.ReplaceAll(last, "-", sep)); err == nil {
			return a.Unmap(), true
		}
	}
	return netip.Addr{}, false
}

// Public implements monitoring.Network: the addresses notifications may
// reach, and the simulated server's own, documentation addresses that
// stand for the public ones a server has. Its loopback and private ones
// stay closed to an account's checks.
func (n devNetwork) Public(ctx context.Context, a netip.Addr) bool {
	a = a.Unmap()
	if (notify.Guard{}).Allowed(a) {
		return true
	}
	return a.IsGlobalUnicast() && !a.IsPrivate() && n.own(ctx, a)
}

// own reports whether an address is one of the simulated server's
// interfaces'.
func (n devNetwork) own(ctx context.Context, a netip.Addr) bool {
	ifaces, err := n.machine.Backend().Network.Interfaces(ctx)
	if err != nil {
		return false
	}
	a = a.Unmap().WithZone("")
	for _, ifc := range ifaces {
		for _, addr := range ifc.Addresses {
			if p, err := netip.ParsePrefix(addr.CIDR); err == nil && p.Addr() == a {
				return true
			}
		}
	}
	return false
}

// RootCAs implements monitoring.Network: the system's authorities and,
// once the edge has made it, the local CA its certificates come from.
func (n devNetwork) RootCAs() *x509.CertPool {
	root, err := n.edge.LocalRoot()
	if err != nil {
		return nil
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	pool.AppendCertsFromPEM(root)
	return pool
}

// reachedAt is a connection to a listener of this process that says it
// reached the simulated server's address it was made to, as a check on a
// server would see it.
type reachedAt struct {
	net.Conn
	remote net.Addr
}

func (c reachedAt) RemoteAddr() net.Addr { return c.remote }
