package linux

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// probe looks names up with Go's own resolver, which reads the machine's
// /etc/resolv.conf as the C library would, and opens connections with the
// standard dialer.
type probe struct {
	resolver *net.Resolver
	// dial connects from a local address, which is nil when routing picks
	// it; tests replace it.
	dial func(ctx context.Context, local *net.TCPAddr, address string) (net.Conn, error)
	// h reaches the machine's files, for the users FastCGI sockets must
	// belong to and the sockets themselves.
	h *host
}

func newProbe(resolver *net.Resolver) *probe {
	if resolver == nil {
		resolver = &net.Resolver{PreferGo: true}
	}
	return &probe{resolver: resolver, dial: func(ctx context.Context, local *net.TCPAddr, address string) (net.Conn, error) {
		d := net.Dialer{}
		if local != nil {
			d.LocalAddr = local
		}
		return d.DialContext(ctx, "tcp", address)
	}}
}

// dnsNotFound turns a resolver's answer that a name has no records into
// system.ErrNotFound.
func dnsNotFound(err error, what string) error {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		return fmt.Errorf("%s: %w", what, system.ErrNotFound)
	}
	return fmt.Errorf("looking up %s: %w", what, err)
}

func (p *probe) LookupAddr(ctx context.Context, addr netip.Addr) ([]string, error) {
	if !addr.IsValid() {
		return nil, fmt.Errorf("address: %w", system.ErrInvalid)
	}
	names, err := p.resolver.LookupAddr(ctx, addr.Unmap().String())
	if err != nil {
		return nil, dnsNotFound(err, "the PTR records of "+addr.String())
	}
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, strings.TrimSuffix(strings.ToLower(n), "."))
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

func (p *probe) LookupIP(ctx context.Context, name string) ([]netip.Addr, error) {
	if !system.ValidProbeName(name) {
		return nil, fmt.Errorf("name %q: %w", name, system.ErrInvalid)
	}
	addrs, err := p.resolver.LookupNetIP(ctx, "ip", name)
	if err != nil {
		return nil, dnsNotFound(err, name)
	}
	out := make([]netip.Addr, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, a.Unmap())
	}
	slices.SortFunc(out, func(x, y netip.Addr) int { return x.Compare(y) })
	return slices.Compact(out), nil
}

func (p *probe) Dial(ctx context.Context, req system.DialRequest) (system.DialResult, error) {
	if err := req.Validate(); err != nil {
		return system.DialResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, req.EffectiveTimeout())
	defer cancel()
	var local *net.TCPAddr
	if req.Source.IsValid() {
		local = net.TCPAddrFromAddrPort(netip.AddrPortFrom(req.Source.Unmap(), 0))
	}
	start := time.Now()
	conn, err := p.dial(ctx, local, req.Address)
	res := system.DialResult{Duration: time.Since(start)}
	if err != nil {
		// A port the network blocks looks like a timeout or a refusal; the
		// result says which, and the probe itself worked.
		res.Error = err.Error()
		return res, nil
	}
	defer conn.Close()
	res.Connected = true
	res.Remote = conn.RemoteAddr().String()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetReadDeadline(deadline)
	}
	line, err := bufio.NewReaderSize(conn, 1024).ReadString('\n')
	if err == nil || line != "" {
		res.Greeting = system.CleanGreeting(line)
	}
	res.Duration = time.Since(start)
	return res, nil
}
