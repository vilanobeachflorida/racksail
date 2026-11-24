package marketplace

import (
	_ "embed"
	"maps"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
)

// The OpenPGP keys upstream projects sign their releases with, which the
// official catalog's recipes name to have their downloads checked against
// the signatures: a recipe only names a key, so the binary carries them.
var vendorKeys = map[string][]byte{
	"nextcloud": nextcloudKey,
}

// nextcloudKey is Nextcloud Security's release key, fingerprint
// 2880 6A87 8AE4 23A2 8372 792E D758 99B9 A724 937A.
//
//go:embed keys/nextcloud.asc
var nextcloudKey []byte

func init() {
	for name, key := range vendorKeys {
		if err := recipes.RegisterSigningKey(name, key); err != nil {
			panic(err)
		}
	}
}

// SigningKeys names the upstream keys the panel carries, which recipes may
// name for gpg signatures.
func SigningKeys() []string { return slices.Sorted(maps.Keys(vendorKeys)) }
