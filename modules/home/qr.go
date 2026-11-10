package home

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image/png"

	"github.com/boombuler/barcode"
	"github.com/boombuler/barcode/qr"
)

// qrSize is the side of the QR image in pixels: large enough for phones
// to scan a full peer configuration from across a desk.
const qrSize = 360

// PeerQR draws a peer's configuration as a QR code the WireGuard apps scan,
// returned as a data: URL of a PNG image. The image holds the private key,
// so it is made on request and never stored.
func PeerQR(config []byte) (string, error) {
	code, err := qr.Encode(string(config), qr.M, qr.Auto)
	if err != nil {
		return "", fmt.Errorf("encode the peer's QR code: %w", err)
	}
	code, err = barcode.Scale(code, qrSize, qrSize)
	if err != nil {
		return "", fmt.Errorf("scale the peer's QR code: %w", err)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, code); err != nil {
		return "", fmt.Errorf("draw the peer's QR code: %w", err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}
