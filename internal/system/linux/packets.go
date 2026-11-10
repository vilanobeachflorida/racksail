package linux

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"syscall"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// SendUDP implements system.PacketSender. The socket may broadcast, and is
// bound to the interface asked for, so a broadcast reaches the network on
// that side of the server rather than the one the default route points at.
func (n *network) SendUDP(ctx context.Context, p system.UDPPacket) error {
	if err := p.Validate(); err != nil {
		return err
	}
	network, local := "udp4", "0.0.0.0:0"
	if p.Address.Is6() && !p.Address.Is4In6() {
		network, local = "udp6", "[::]:0"
	}
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		err := c.Control(func(fd uintptr) {
			if serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_BROADCAST, 1); serr != nil {
				return
			}
			if p.Interface != "" {
				serr = bindToDevice(fd, p.Interface)
			}
		})
		if err != nil {
			return err
		}
		return serr
	}}
	conn, err := lc.ListenPacket(ctx, network, local)
	if err != nil {
		return fmt.Errorf("opening a socket to send from: %w", err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetWriteDeadline(deadline)
	}
	to := net.UDPAddrFromAddrPort(netip.AddrPortFrom(p.Address.Unmap(), p.Port))
	if _, err := conn.WriteTo(p.Payload, to); err != nil {
		return fmt.Errorf("sending to %s: %w", to, err)
	}
	return nil
}
