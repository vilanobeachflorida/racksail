package marketplace

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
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

// TestCatalogNamesCarriedKeys holds the official catalog's recipes to the
// keys the panel carries: a recipe only names the key a download's gpg
// signature is checked against, so a name the panel doesn't know would
// fail every install of it.
func TestCatalogNamesCarriedKeys(t *testing.T) {
	paths, err := filepath.Glob("../../catalog/*/*/recipe.yaml")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no recipes found: %v", err)
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		r, err := recipes.Parse(data)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		for _, d := range r.Downloads {
			if s := d.Signature; s != nil && s.Type == recipes.SignatureGPG && !slices.Contains(SigningKeys(), s.Key) {
				t.Errorf("%s: %s is checked against the key %q, which the panel doesn't carry", p, d.URL, s.Key)
			}
		}
	}
}
