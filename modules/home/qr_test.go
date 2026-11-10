package home

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/boombuler/barcode/qr"
)

// decodeQR reads a data: URL of a QR code back into its picture.
func decodeQR(t *testing.T, url string) image.Image {
	t.Helper()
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
	return img
}

// qrModules samples a QR picture's modules from the centre of each, as a
// scanner reads them: true for dark. The picture is the code scaled by a
// whole factor and centred, as barcode.Scale draws it.
func qrModules(img image.Image, side int) [][]bool {
	b := img.Bounds()
	factor := b.Dx() / side
	offset := (b.Dx() - side*factor) / 2
	out := make([][]bool, side)
	for y := range side {
		out[y] = make([]bool, side)
		for x := range side {
			px := b.Min.X + offset + x*factor + factor/2
			py := b.Min.Y + offset + y*factor + factor/2
			r, g, bl, _ := img.At(px, py).RGBA()
			out[y][x] = (r+g+bl)/3 < 0x8000
		}
	}
	return out
}

// The QR code carries the peer's configuration: read module by module, the
// picture is the code of that configuration and of no other.
func TestPeerQR(t *testing.T) {
	conf, err := phoneConfig(t, TunnelFull).Render()
	if err != nil {
		t.Fatal(err)
	}
	url, err := PeerQR(conf)
	if err != nil {
		t.Fatal(err)
	}
	img := decodeQR(t, url)
	if b := img.Bounds(); b.Dx() != qrSize || b.Dy() != qrSize {
		t.Errorf("QR is %dx%d, want %dx%d", b.Dx(), b.Dy(), qrSize, qrSize)
	}
	want, err := qr.Encode(string(conf), qr.M, qr.Auto)
	if err != nil {
		t.Fatal(err)
	}
	side := want.Bounds().Dx()
	got := qrModules(img, side)
	diff := 0
	for y := range side {
		for x := range side {
			if got[y][x] != (want.At(x, y) == want.At(0, 0)) {
				diff++
			}
		}
	}
	if diff != 0 {
		t.Errorf("%d of %d modules differ from the code of the configuration", diff, side*side)
	}
	other, err := phoneConfig(t, TunnelSplit).Render()
	if err != nil {
		t.Fatal(err)
	}
	otherURL, err := PeerQR(other)
	if err != nil {
		t.Fatal(err)
	}
	if otherURL == url {
		t.Error("two configurations gave the same picture")
	}

	if _, err := PeerQR(bytes.Repeat([]byte("x"), 4000)); err == nil {
		t.Error("a configuration too large for a QR code was encoded")
	}
}
