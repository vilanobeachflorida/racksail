package sim

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The simulated server keeps the packets it is asked to send, as they
// were sent, and refuses an interface it doesn't have.
func TestSendUDP(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	sender, ok := m.Backend().Network.(system.PacketSender)
	if !ok {
		t.Fatal("the simulated network doesn't send packets")
	}
	payload, err := system.WakePacket{MAC: "aa:bb:cc:dd:ee:ff"}.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	p := system.UDPPacket{Interface: "enp1s0", Address: netip.MustParseAddr("203.0.113.255"), Port: 9, Payload: payload}
	if err := sender.SendUDP(ctx, p); err != nil {
		t.Fatal(err)
	}
	payload[0] = 0
	sent := m.SentPackets()
	if len(sent) != 1 || sent[0].Interface != "enp1s0" || sent[0].Port != 9 || sent[0].Address != p.Address || len(sent[0].Payload) != 102 || sent[0].Payload[0] != 0xff {
		t.Errorf("sent = %+v", sent)
	}
	if err := sender.SendUDP(ctx, system.UDPPacket{Interface: "wlan9", Address: p.Address, Port: 9, Payload: sent[0].Payload}); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("an interface the server lacks: %v", err)
	}
	if err := sender.SendUDP(ctx, system.UDPPacket{Address: netip.MustParseAddr("ff02::1"), Port: 9, Payload: sent[0].Payload}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a multicast address: %v", err)
	}
	if got := m.SentPackets(); len(got) != 1 || !bytes.Equal(got[0].Payload, sent[0].Payload) {
		t.Errorf("refused packets were kept: %+v", got)
	}
}
