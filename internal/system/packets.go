package system

import (
	"context"
	"fmt"
	"net/netip"
)

// maxUDPPayload keeps a datagram inside one Ethernet frame, so nothing an
// operation sends is fragmented on its way across the local network.
const maxUDPPayload = 1472

// UDPPacket is one datagram an operation sends, such as a Wake-on-LAN magic
// packet broadcast on the local network.
type UDPPacket struct {
	// Interface is the network interface the packet leaves on; the routing
	// table chooses when it is empty.
	Interface string `json:"interface,omitempty" doc:"The network interface the packet leaves on; the routing table chooses when left out"`
	// Address is where it goes: a broadcast address such as
	// 255.255.255.255 or 192.168.1.255, or one machine's address.
	Address netip.Addr `json:"address" doc:"Where the packet goes, such as 255.255.255.255"`
	Port    uint16     `json:"port" maximum:"65535" doc:"The UDP port it goes to"`
	Payload []byte     `json:"payload" doc:"What the packet carries"`
}

// Validate checks a packet before it is sent.
func (p UDPPacket) Validate() error {
	switch {
	case p.Interface != "" && !ifaceNamePattern.MatchString(p.Interface):
		return fmt.Errorf("interface %q: %w", p.Interface, ErrInvalid)
	case !p.Address.IsValid() || p.Address.Zone() != "" || p.Address.IsUnspecified() || p.Address.IsMulticast():
		return fmt.Errorf("packets go to a unicast or broadcast address, not %v: %w", p.Address, ErrInvalid)
	case p.Port == 0:
		return fmt.Errorf("packets need a port: %w", ErrInvalid)
	case len(p.Payload) == 0 || len(p.Payload) > maxUDPPayload:
		return fmt.Errorf("a packet carries 1 to %d bytes, not %d: %w", maxUDPPayload, len(p.Payload), ErrInvalid)
	}
	return nil
}

// PacketSender is implemented by network adapters that send UDP datagrams
// for operations, such as Wake-on-LAN broadcasts. Operations ask for it
// with a type assertion on Backend.Network.
type PacketSender interface {
	// SendUDP sends one datagram, broadcasting it when its address is a
	// broadcast address.
	SendUDP(ctx context.Context, p UDPPacket) error
}
