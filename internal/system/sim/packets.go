package sim

import (
	"bytes"
	"context"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// maxPackets is how many sent datagrams a machine keeps for tests.
const maxPackets = 1000

// SendUDP implements system.PacketSender. A simulated server has no
// network, so the packets go nowhere; the machine keeps them, which
// SentPackets returns.
func (n simNetwork) SendUDP(ctx context.Context, p system.UDPPacket) error {
	if err := p.Validate(); err != nil {
		return err
	}
	m := n.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if p.Interface != "" && !slices.ContainsFunc(m.ifaces, func(i system.Interface) bool { return i.Name == p.Interface }) {
		return notFound("interface " + p.Interface)
	}
	if err := m.record("network", "send_udp", p.Address.String()); err != nil {
		return err
	}
	p.Payload = bytes.Clone(p.Payload)
	m.packets = append(m.packets, p)
	if len(m.packets) > maxPackets {
		m.packets = slices.Clone(m.packets[len(m.packets)-maxPackets:])
	}
	return nil
}

// SentPackets returns the datagrams operations sent, oldest first.
func (m *Machine) SentPackets() []system.UDPPacket {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]system.UDPPacket, len(m.packets))
	for i, p := range m.packets {
		p.Payload = bytes.Clone(p.Payload)
		out[i] = p
	}
	return out
}
