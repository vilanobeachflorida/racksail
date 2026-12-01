package sim

import "sync"

// LAN is a network between simulated machines, each at an address on it,
// so what a module simulates on one, such as a database replica, can reach
// another the way it would across a real network between servers. A
// machine is on one LAN at a time, at one address, and reaches only the
// machines on the same LAN, so networks built apart, such as by tests
// that run in parallel, share nothing.
type LAN struct {
	mu sync.Mutex
	at map[string]*Machine
	// outside stands for what the network's machines reach beyond it.
	outside *Machine
}

// NewLAN returns a network with no machine on it.
func NewLAN() *LAN { return &LAN{at: map[string]*Machine{}} }

// Join puts a machine on the network at an address, taking it off the
// network it was on before, if any. A machine that already had the
// address stays plugged in without one, and so reaches nothing, as two
// servers that took the same address would.
func (l *LAN) Join(addr string, m *Machine) {
	// Joins of one machine take turns, so it never ends up on two
	// networks' maps at once. The machine's lock and a network's are never
	// held together, so joining never waits on a machine that is busy
	// reaching another.
	m.joining.Lock()
	defer m.joining.Unlock()
	m.mu.Lock()
	before := m.lan
	m.lan = l
	m.mu.Unlock()
	if before != nil && before != l {
		before.forget(m)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.drop(m)
	l.at[addr] = m
}

// At returns the machine at an address on the network, or nil.
func (l *LAN) At(addr string) *Machine {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.at[addr]
}

// AddressOf returns a machine's address on the network, or "" when it
// isn't on it.
func (l *LAN) AddressOf(m *Machine) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for addr, at := range l.at {
		if at == m {
			return addr
		}
	}
	return ""
}

// Outside returns the machine that stands for what the machines on the
// network reach beyond it, such as storage over the network that all the
// servers of a cluster back up to: the same one for each of them, made the
// first time it is asked for. It has no address on the network.
func (l *LAN) Outside() *Machine {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.outside == nil {
		l.outside = New(Options{Hostname: "outside"})
	}
	return l.outside
}

// forget takes a machine off the network.
func (l *LAN) forget(m *Machine) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.drop(m)
}

// drop removes a machine's address; l.mu is held.
func (l *LAN) drop(m *Machine) {
	for addr, at := range l.at {
		if at == m {
			delete(l.at, addr)
		}
	}
}

// LAN returns the network the machine was put on, or nil when it is on
// none.
func (m *Machine) LAN() *LAN {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lan
}
