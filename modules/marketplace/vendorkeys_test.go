package marketplace

import (
	"bytes"
	"encoding/hex"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
)

// TestVendorKeys holds each upstream key to the fingerprint its project
// publishes, so a key file can't be swapped unnoticed.
func TestVendorKeys(t *testing.T) {
	want := map[string]string{
		"nextcloud": "28806a878ae423a28372792ed75899b9a724937a",
	}
	if len(want) != len(vendorKeys) {
		t.Fatalf("the keys are %d, the fingerprints %d", len(vendorKeys), len(want))
	}
	for name, armored := range vendorKeys {
		keys, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(armored))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(keys) != 1 || hex.EncodeToString(keys[0].PrimaryKey.Fingerprint) != want[name] {
			t.Errorf("%s isn't the key with fingerprint %s", name, want[name])
		}
	}
}
