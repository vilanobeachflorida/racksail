package system

import (
	"bytes"
	"fmt"
	"net"
	"strings"
)

// WakePacket describes a Wake-on-LAN magic packet. The agent sends it as a
// UDP broadcast, so the panel never needs a raw socket.
type WakePacket struct {
	// MAC is the hardware address of the machine to wake.
	MAC string
	// SecureOn is the optional six-byte password some network cards
	// require, written like a MAC address.
	SecureOn string
}

// ParseMAC reads a 48-bit hardware address written with colons, hyphens or
// dots, or as twelve bare hex digits, and returns it in lowercase colon form.
func ParseMAC(s string) (string, error) {
	hw, err := parseMAC48(s)
	if err != nil {
		return "", err
	}
	return hw.String(), nil
}

func parseMAC48(s string) (net.HardwareAddr, error) {
	s = strings.TrimSpace(s)
	if len(s) == 12 && !strings.ContainsAny(s, ":-.") {
		var b strings.Builder
		for i := 0; i < 12; i += 2 {
			if i > 0 {
				b.WriteByte(':')
			}
			b.WriteString(s[i : i+2])
		}
		s = b.String()
	}
	hw, err := net.ParseMAC(s)
	if err != nil {
		return nil, fmt.Errorf("%q is not a hardware address: %w", s, err)
	}
	if len(hw) != 6 {
		return nil, fmt.Errorf("%q is not a 48-bit hardware address", s)
	}
	return hw, nil
}

// Bytes returns the packet: six 0xff bytes, the MAC sixteen times, then the
// SecureOn password if there is one.
func (p WakePacket) Bytes() ([]byte, error) {
	hw, err := parseMAC48(p.MAC)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	b.Grow(108)
	b.Write(bytes.Repeat([]byte{0xff}, 6))
	for range 16 {
		b.Write(hw)
	}
	if p.SecureOn != "" {
		pw, err := parseMAC48(p.SecureOn)
		if err != nil {
			return nil, fmt.Errorf("SecureOn password: %w", err)
		}
		b.Write(pw)
	}
	return b.Bytes(), nil
}
