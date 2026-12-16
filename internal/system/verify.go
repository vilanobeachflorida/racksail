package system

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	pgperrors "github.com/ProtonMail/go-crypto/openpgp/errors"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// ArchiveSignature verifies a vendor archive with the vendor's OpenPGP key:
// either a detached signature of the archive itself, or a signed list of
// checksums that includes the archive, as many vendors publish
// (SHASUMS256.txt and SHASUMS256.txt.sig).
type ArchiveSignature struct {
	// Key names a signing key registered in the binary. The agent resolves
	// it into PublicKey; the panel can only name keys, never supply them.
	Key string `json:"key" doc:"Name of a vendor signing key built into Racksail"`
	// URL is the detached signature, armored or binary.
	URL string `json:"url" doc:"Detached OpenPGP signature"`
	// Checksums is the signed list of SHA-256 checksums. When it is empty,
	// the signature covers the archive itself.
	Checksums string `json:"checksums,omitempty" doc:"Signed list of SHA-256 checksums that includes the archive"`
	// Name is the archive's name in the checksums list; the last element of
	// the archive's URL when empty.
	Name string `json:"name,omitempty" doc:"The archive's name in the checksums list"`
	// PublicKey is the armored public key, filled in by the agent.
	PublicKey []byte `json:"-"`
}

// Size limits for signature downloads.
const (
	MaxSignatureBytes = 64 << 10
	MaxChecksumsBytes = 4 << 20
)

// VerifySignature checks a detached OpenPGP signature, armored or binary,
// of signed against an armored public key ring.
func VerifySignature(publicKey []byte, signed io.Reader, signature []byte) error {
	keys, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(publicKey))
	if err != nil {
		return fmt.Errorf("reading the signing key: %v: %w", err, ErrInvalid)
	}
	if err := CheckSignature(keys, signed, signature); err != nil {
		return fmt.Errorf("the signature doesn't verify: %v: %w", err, ErrInvalid)
	}
	return nil
}

// CheckSignature checks a detached OpenPGP signature, armored or binary, of
// signed against a key ring. A key that expired still vouches for what it
// signed before that: vendors let their keys expire, or renew them in a new
// copy, and go on publishing the releases they signed with them.
func CheckSignature(keys openpgp.EntityList, signed io.Reader, signature []byte) error {
	var body io.Reader = bytes.NewReader(signature)
	if bytes.Contains(signature, []byte("-----BEGIN PGP SIGNATURE-----")) {
		block, err := armor.Decode(body)
		if err != nil {
			return err
		}
		if block.Type != openpgp.SignatureType {
			return errors.New("it doesn't start with a signature")
		}
		body = block.Body
	}
	sig, signer, err := openpgp.VerifyDetachedSignature(keys, signed, body, nil)
	if errors.Is(err, pgperrors.ErrKeyExpired) && signedInTime(keys, signer, sig) {
		return nil
	}
	return err
}

// signedInTime reports whether the keys behind a signature that matches were
// valid when it was made, and it and the signatures that bind the keys
// still are. A revoked key never gets here: that is checked before its age.
func signedInTime(keys openpgp.EntityList, signer *openpgp.Entity, sig *packet.Signature) bool {
	now := time.Now()
	valid := func(key *packet.PublicKey, self *packet.Signature) bool {
		return self != nil && !self.SigExpired(now) && !key.KeyExpired(self, sig.CreationTime)
	}
	self, _ := signer.PrimarySelfSignature()
	if sig.SigExpired(now) || !valid(signer.PrimaryKey, self) {
		return false
	}
	for _, key := range keys.KeysById(*sig.IssuerKeyId) {
		if key.Entity == signer && !valid(key.PublicKey, key.SelfSignature) {
			return false
		}
	}
	return true
}

var (
	gnuSumLine = lazyregexp.New(`^([0-9a-fA-F]{64})\s+\*?(.+)$`)
	bsdSumLine = lazyregexp.New(`^SHA256 \((.+)\) = ([0-9a-fA-F]{64})$`)
)

// ChecksumFor finds the SHA-256 of name in a checksums list in the GNU
// (sha256sum) or BSD format. Names are compared by their last element, so
// lists that give paths still match.
func ChecksumFor(list []byte, name string) (string, error) {
	sc := bufio.NewScanner(bytes.NewReader(list))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	found := ""
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		var sum, file string
		if m := gnuSumLine.FindStringSubmatch(line); m != nil {
			sum, file = m[1], m[2]
		} else if m := bsdSumLine.FindStringSubmatch(line); m != nil {
			file, sum = m[1], m[2]
		} else {
			continue
		}
		file = strings.TrimPrefix(strings.TrimSpace(file), "./")
		if file != name && !strings.HasSuffix(file, "/"+name) {
			continue
		}
		sum = strings.ToLower(sum)
		if found != "" && found != sum {
			return "", fmt.Errorf("the checksums list gives %s two different checksums: %w", name, ErrInvalid)
		}
		found = sum
	}
	if found == "" {
		return "", fmt.Errorf("the checksums list doesn't include %s: %w", name, ErrNotFound)
	}
	return found, nil
}
