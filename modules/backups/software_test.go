package backups

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The key the module embeds is restic's maintainer's, with nothing but its
// own signatures on it; it signed the checksums of the release the module
// pins, and those are the checksums pinned for each architecture.
func TestResticIsPinnedToItsSignedRelease(t *testing.T) {
	keyring, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(resticKey))
	if err != nil || len(keyring) != 1 {
		t.Fatalf("reading the embedded key: %d keys, %v", len(keyring), err)
	}
	key := keyring[0]
	if got := fmt.Sprintf("%X", key.PrimaryKey.Fingerprint); got != "CF8F18F2844575973F79D4E191A6868BD3F7A907" {
		t.Errorf("the embedded key is %s", got)
	}
	for name, id := range key.Identities {
		for _, sig := range append(id.Signatures, id.SelfSignature) {
			if sig != nil && sig.IssuerKeyId != nil && *sig.IssuerKeyId != key.PrimaryKey.KeyId {
				t.Errorf("%s carries a signature by %X", name, *sig.IssuerKeyId)
			}
		}
	}

	sums, err := os.ReadFile("testdata/restic-" + ResticVersion + "-SHA256SUMS")
	if err != nil {
		t.Fatal(err)
	}
	sig, err := os.ReadFile("testdata/restic-" + ResticVersion + "-SHA256SUMS.asc")
	if err != nil {
		t.Fatal(err)
	}
	if err := system.VerifySignature(resticKey, bytes.NewReader(sums), sig); err != nil {
		t.Fatalf("the release's checksums aren't signed by the embedded key: %v", err)
	}
	tampered := bytes.Replace(sums, []byte(resticBuilds["amd64"].SHA256), []byte(strings.Repeat("0", 64)), 1)
	if err := system.VerifySignature(resticKey, bytes.NewReader(tampered), sig); err == nil {
		t.Error("changed checksums pass as signed")
	}

	for arch, build := range resticBuilds {
		a, err := resticArchive(arch)
		if err != nil {
			t.Fatal(err)
		}
		name := "restic_" + ResticVersion + "_linux_" + arch + ".bz2"
		listed, err := system.ChecksumFor(sums, name)
		if err != nil || listed != build.SHA256 || a.SHA256 != build.SHA256 {
			t.Errorf("%s: pinned %s, the release lists %s (%v)", arch, build.SHA256, listed, err)
		}
		if a.URL != resticRelease+name || a.Signature == nil || a.Signature.Name != name || a.Signature.Key != resticSigningKey ||
			a.Signature.Checksums != resticRelease+"SHA256SUMS" || a.Signature.URL != resticRelease+"SHA256SUMS.asc" || a.Size != build.Size {
			t.Errorf("%s: the download is %+v, its signature %+v", arch, a, a.Signature)
		}
	}
	if _, err := resticArchive("riscv64"); !ErrArchitecture.Is(err) {
		t.Errorf("an architecture restic has no build for: %v", err)
	}
}
