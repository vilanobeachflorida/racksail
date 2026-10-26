package sim

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A simulated server has no network, so what its resolver answers and which
// hosts it can reach are what tests and development set: SetDNS, SetPTR and
// SetReachable. A new machine's addresses have PTR records naming it, and
// the large mail providers' servers answer on port 25, as from a server
// whose provider doesn't block mail.

// probeState is the simulated world as seen from the machine.
type probeState struct {
	dns       map[string][]netip.Addr
	ptr       map[netip.Addr][]string
	reachable map[string]string
}

// mailHost is a mail server a new simulated machine reaches.
type mailHost struct {
	name     string
	addr     netip.Addr
	greeting string
}

// defaultMailHosts are the large mail providers' servers, at addresses of
// the simulated internet, answering on port 25.
var defaultMailHosts = []mailHost{
	{"gmail-smtp-in.l.google.com", netip.MustParseAddr("192.0.2.25"), "220 mx.google.com ESMTP ready"},
	{"outlook-com.olc.protection.outlook.com", netip.MustParseAddr("192.0.2.26"), "220 outlook.com Microsoft ESMTP MAIL Service ready"},
	{"mx1.mail.icloud.com", netip.MustParseAddr("192.0.2.27"), "220 mx1.mail.icloud.com ESMTP"},
	{"mta5.am0.yahoodns.net", netip.MustParseAddr("192.0.2.28"), "220 mtaproxy.mail.yahoo.com ESMTP ready"},
}

func (m *Machine) probes() *probeState {
	if m.probe == nil {
		m.probe = &probeState{dns: map[string][]netip.Addr{}, ptr: map[netip.Addr][]string{}, reachable: map[string]string{}}
		for _, h := range defaultMailHosts {
			m.probe.dns[h.name] = []netip.Addr{h.addr}
			m.probe.reachable[h.name+":25"] = h.greeting
		}
		// The machine's own addresses point back at it, as a provider sets
		// up a server's reverse DNS.
		name := m.hostname + ".racksail.test"
		for _, ifc := range m.ifaces {
			for _, a := range ifc.Addresses {
				if p, err := netip.ParsePrefix(a.CIDR); err == nil && a.Scope == "global" {
					m.probe.ptr[p.Addr()] = []string{name}
				}
			}
		}
		m.probe.dns[name] = nil
		for addr := range m.probe.ptr {
			m.probe.dns[name] = append(m.probe.dns[name], addr)
		}
		slices.SortFunc(m.probe.dns[name], func(x, y netip.Addr) int { return x.Compare(y) })
	}
	return m.probe
}

// SetDNS makes the machine's resolver answer name with addrs; no
// addresses makes the name not exist.
func (m *Machine) SetDNS(name string, addrs ...netip.Addr) {
	m.mu.Lock()
	defer m.mu.Unlock()
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	if len(addrs) == 0 {
		delete(m.probes().dns, name)
		return
	}
	m.probes().dns[name] = slices.Clone(addrs)
}

// SetPTR makes the machine's resolver answer the reverse lookup of addr
// with names; no names removes its PTR records.
func (m *Machine) SetPTR(addr netip.Addr, names ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(names) == 0 {
		delete(m.probes().ptr, addr.Unmap())
		return
	}
	m.probes().ptr[addr.Unmap()] = slices.Clone(names)
}

// SetReachable makes host:port answer connections from the machine with a
// greeting; reachable false makes it time out, as a blocked port does.
func (m *Machine) SetReachable(address string, reachable bool, greeting string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !reachable {
		delete(m.probes().reachable, address)
		return
	}
	m.probes().reachable[address] = greeting
}

type simProbe struct{ m *Machine }

func (p simProbe) LookupAddr(ctx context.Context, addr netip.Addr) ([]string, error) {
	if !addr.IsValid() {
		return nil, invalid("address")
	}
	m := p.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	if err := m.record("probe", "lookup_addr", addr.String()); err != nil {
		return nil, err
	}
	names, ok := m.probes().ptr[addr.Unmap()]
	if !ok {
		return nil, notFound("the PTR records of " + addr.String())
	}
	return slices.Clone(names), nil
}

func (p simProbe) LookupIP(ctx context.Context, name string) ([]netip.Addr, error) {
	if !system.ValidProbeName(name) {
		return nil, invalid("name %q", name)
	}
	m := p.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	if err := m.record("probe", "lookup_ip", name); err != nil {
		return nil, err
	}
	addrs, ok := m.probes().dns[strings.TrimSuffix(strings.ToLower(name), ".")]
	if !ok || len(addrs) == 0 {
		return nil, notFound(name)
	}
	return slices.Clone(addrs), nil
}

func (p simProbe) Dial(ctx context.Context, req system.DialRequest) (system.DialResult, error) {
	if err := req.Validate(); err != nil {
		return system.DialResult{}, err
	}
	m := p.m
	if err := m.lock(ctx); err != nil {
		return system.DialResult{}, err
	}
	defer m.mu.Unlock()
	if err := m.record("probe", "dial", req.Address); err != nil {
		return system.DialResult{}, err
	}
	if req.Source.IsValid() && !m.hasAddress(req.Source) {
		return system.DialResult{Error: fmt.Sprintf("dial tcp %s: bind: cannot assign requested address", req.Address)}, nil
	}
	host, port, _ := net.SplitHostPort(req.Address)
	remote := host
	if addrs := m.probes().dns[strings.ToLower(host)]; len(addrs) > 0 {
		remote = addrs[0].String()
	}
	greeting, ok := m.probes().reachable[req.Address]
	if !ok {
		// An address answers as the host whose name resolves to it does.
		if addr, err := netip.ParseAddr(host); err == nil {
			for name, addrs := range m.probes().dns {
				if g, found := m.probes().reachable[net.JoinHostPort(name, port)]; found && slices.Contains(addrs, addr) {
					greeting, ok = g, true
				}
			}
		}
	}
	if !ok {
		return system.DialResult{Error: fmt.Sprintf("dial tcp %s: i/o timeout", net.JoinHostPort(remote, port)), Duration: req.EffectiveTimeout()}, nil
	}
	return system.DialResult{Connected: true, Greeting: system.CleanGreeting(greeting), Remote: net.JoinHostPort(remote, port), Duration: 40 * time.Millisecond}, nil
}

// hasAddress reports whether one of the machine's interfaces has addr.
// The caller holds m.mu.
func (m *Machine) hasAddress(addr netip.Addr) bool {
	for _, ifc := range m.ifaces {
		for _, a := range ifc.Addresses {
			if p, err := netip.ParsePrefix(a.CIDR); err == nil && p.Addr() == addr.Unmap() {
				return true
			}
		}
	}
	return false
}
