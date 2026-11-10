package system

import (
	"bytes"
	"testing"
)

func TestParseMAC(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"AA:BB:CC:DD:EE:FF", "aa:bb:cc:dd:ee:ff", true},
		{"aa-bb-cc-dd-ee-ff", "aa:bb:cc:dd:ee:ff", true},
		{"aabb.ccdd.eeff", "aa:bb:cc:dd:ee:ff", true},
		{"aabbccddeeff", "aa:bb:cc:dd:ee:ff", true},
		{" 00:11:22:33:44:55 ", "00:11:22:33:44:55", true},
		{"00:11:22:33:44", "", false},
		{"00:11:22:33:44:55:66:77", "", false},
		{"zz:11:22:33:44:55", "", false},
		{"", "", false},
	} {
		got, err := ParseMAC(tc.in)
		if (err == nil) != tc.ok {
			t.Errorf("ParseMAC(%q) error = %v, want ok %v", tc.in, err, tc.ok)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseMAC(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestWakePacket(t *testing.T) {
	pkt, err := WakePacket{MAC: "01:23:45:67:89:ab"}.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if len(pkt) != 102 {
		t.Fatalf("packet is %d bytes, want 102", len(pkt))
	}
	if !bytes.Equal(pkt[:6], bytes.Repeat([]byte{0xff}, 6)) {
		t.Errorf("packet starts with % x", pkt[:6])
	}
	mac := []byte{0x01, 0x23, 0x45, 0x67, 0x89, 0xab}
	for i := range 16 {
		if got := pkt[6+i*6 : 12+i*6]; !bytes.Equal(got, mac) {
			t.Errorf("repetition %d is % x", i, got)
		}
	}

	pkt, err = WakePacket{MAC: "01:23:45:67:89:ab", SecureOn: "11-22-33-44-55-66"}.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if len(pkt) != 108 || !bytes.Equal(pkt[102:], []byte{0x11, 0x22, 0x33, 0x44, 0x55, 0x66}) {
		t.Errorf("SecureOn packet ends with % x", pkt[102:])
	}

	if _, err := (WakePacket{MAC: "nope"}).Bytes(); err == nil {
		t.Error("a bad MAC built a packet")
	}
	if _, err := (WakePacket{MAC: "01:23:45:67:89:ab", SecureOn: "12"}).Bytes(); err == nil {
		t.Error("a bad SecureOn password built a packet")
	}
}
