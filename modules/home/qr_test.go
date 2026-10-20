package home

import (
	"bytes"
	"encoding/base64"
	"image/png"
	"strings"
	"testing"
)

func TestPeerQR(t *testing.T) {
	conf, err := phoneConfig(t, TunnelFull).Render()
	if err != nil {
		t.Fatal(err)
	}
	url, err := PeerQR(conf)
	if err != nil {
		t.Fatal(err)
	}
	data, ok := strings.CutPrefix(url, "data:image/png;base64,")
	if !ok {
		t.Fatalf("QR is not a PNG data URL: %.40s", url)
	}
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != qrSize || b.Dy() != qrSize {
		t.Errorf("QR is %dx%d, want %dx%d", b.Dx(), b.Dy(), qrSize, qrSize)
	}

	if _, err := PeerQR(bytes.Repeat([]byte("x"), 4000)); err == nil {
		t.Error("a configuration too large for a QR code was encoded")
	}
}
