package monitoring

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/netip"
	"syscall"

	"github.com/vilanobeachflorida/racksail/internal/notify"
)

// Network is what checks reach what they check through. On a server it is
// the panel's own network, the server's, from which checks reach the
// server and the internet as visitors' requests would; racksail dev, whose
// server is simulated and has no network, has them reach the simulation
// instead (UseNetwork).
type Network interface {
	// Dial connects to address, a host and port whose host may be a name.
	// With public set, as for an account's check, an address that isn't
	// public is refused with ErrNotPublic, however the name led there.
	Dial(ctx context.Context, network, address string, public bool) (net.Conn, error)
	// LookupHost returns the addresses a name has, in a slice the caller
	// may change.
	LookupHost(ctx context.Context, name string) ([]string, error)
	// Public reports whether an address is one an account's check may
	// reach and learn.
	Public(ctx context.Context, addr netip.Addr) bool
	// RootCAs are the authorities certificates are checked against; nil
	// means the system's.
	RootCAs() *x509.CertPool
}

// ErrNotPublic is why an account's check didn't connect. It doesn't say
// where the name led, since that may be an address only the server's own
// network knows.
var ErrNotPublic error = problem{code: ProblemNotPublic, err: errors.New("it leads to an address that isn't public, and an account's checks may only reach public addresses")}

// UseNetwork makes checks reach what they check through n rather than the
// panel's own network, for development servers without one.
func (m *Module) UseNetwork(n Network) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.net = n
}

// network is what checks reach what they check through.
func (m *Module) network() Network {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.net != nil {
		return m.net
	}
	return panelNetwork{}
}

// panelNetwork is the panel's own network.
type panelNetwork struct{}

func (panelNetwork) Dial(ctx context.Context, network, address string, public bool) (net.Conn, error) {
	var d net.Dialer
	if public {
		d.Control = publicOnly
	}
	return d.DialContext(ctx, network, address)
}

func (panelNetwork) LookupHost(ctx context.Context, name string) ([]string, error) {
	return net.DefaultResolver.LookupHost(ctx, name)
}

func (panelNetwork) Public(_ context.Context, addr netip.Addr) bool {
	return (notify.Guard{}).Allowed(addr)
}

func (panelNetwork) RootCAs() *x509.CertPool { return nil }

// publicOnly refuses connections to addresses that aren't public, checked
// once a name is resolved, so a name that resolves to a private address
// is refused however it was written.
func publicOnly(network, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || !(notify.Guard{}).Allowed(ap.Addr()) {
		return ErrNotPublic
	}
	return nil
}
