package linux

import (
	"bytes"
	"context"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The network adapter sends datagrams, which a listener on the loopback
// interface receives as they were sent.
func TestSendUDP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b, _, _, _ := newTestBackend(t, nil)
	sender, ok := b.Network.(system.PacketSender)
	if !ok {
		t.Fatal("the linux network adapter doesn't send packets")
	}
	l, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no loopback socket here: %v", err)
	}
	defer l.Close()
	port := uint16(l.LocalAddr().(*net.UDPAddr).Port)
	payload, err := system.WakePacket{MAC: "52:54:00:12:34:56"}.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if err := sender.SendUDP(ctx, system.UDPPacket{Address: netip.MustParseAddr("127.0.0.1"), Port: port, Payload: payload}); err != nil {
		t.Fatal(err)
	}
	_ = l.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 2048)
	n, _, err := l.ReadFrom(buf)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf[:n], payload) {
		t.Errorf("received % x", buf[:n])
	}

	for _, bad := range []system.UDPPacket{
		{Address: netip.MustParseAddr("224.0.0.1"), Port: 9, Payload: payload},
		{Address: netip.MustParseAddr("192.0.2.255"), Port: 0, Payload: payload},
		{Address: netip.MustParseAddr("192.0.2.255"), Port: 9},
		{Interface: "eth0; rm", Address: netip.MustParseAddr("192.0.2.255"), Port: 9, Payload: payload},
	} {
		if err := sender.SendUDP(ctx, bad); err == nil {
			t.Errorf("%+v was sent", bad)
		}
	}
}
