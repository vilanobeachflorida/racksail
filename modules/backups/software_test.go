package backups

import (
	"bytes"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The key the module embeds is restic's maintainer's, with nothing but its
// own signatures on it, and it signs the checksums of restic's releases.
// Servers check the pinned release against the list it has of those, which
// is beside it.
func TestResticIsCheckedWithItsSignedList(t *testing.T) {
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

	// The list of one release, whichever is pinned by now.
	sums, err := os.ReadFile("testdata/restic-0.19.1-SHA256SUMS")
	if err != nil {
		t.Fatal(err)
	}
	sig, err := os.ReadFile("testdata/restic-0.19.1-SHA256SUMS.asc")
	if err != nil {
		t.Fatal(err)
	}
	if err := system.VerifySignature(resticKey, bytes.NewReader(sums), sig); err != nil {
		t.Fatalf("the release's checksums aren't signed by the embedded key: %v", err)
	}
	listed, err := system.ChecksumFor(sums, "restic_0.19.1_linux_amd64.bz2")
	if err != nil {
		t.Fatal(err)
	}
	tampered := bytes.Replace(sums, []byte(listed), []byte(strings.Repeat("0", 64)), 1)
	if err := system.VerifySignature(resticKey, bytes.NewReader(tampered), sig); err == nil {
		t.Error("changed checksums pass as signed")
	}

	dir := "https://github.com/restic/restic/releases/download/v" + resticRelease.Version + "/"
	for _, arch := range []string{"amd64", "arm64"} {
		a, err := resticArchive(arch)
		if err != nil {
			t.Fatal(err)
		}
		name := "restic_" + resticRelease.Version + "_linux_" + arch + ".bz2"
		if f := resticRelease.Files[arch]; a.URL != dir+name || a.SHA256 != f.SHA256 || a.Size != f.Size {
			t.Errorf("%s: the download is %+v, and pinned is %+v", arch, a, f)
		}
		if want := (system.ArchiveSignature{Key: resticSigningKey, URL: dir + "SHA256SUMS.asc", Checksums: dir + "SHA256SUMS", Name: name}); !reflect.DeepEqual(a.Signature, &want) {
			t.Errorf("%s: the download is checked with %+v, not %+v", arch, a.Signature, want)
		}
	}
	if _, err := resticArchive("riscv64"); !ErrArchitecture.Is(err) {
		t.Errorf("an architecture restic has no build for: %v", err)
	}
}
