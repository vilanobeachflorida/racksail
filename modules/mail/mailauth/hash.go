package mailauth

import (
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"strings"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/bcrypt"

	"github.com/vilanobeachflorida/racksail/internal/auth"
)

// Argon2id parameters of the hashes Racksail writes for mailboxes, the same
// as the panel's own: 19 MiB and two passes, so a sign-in stays quick on a
// small server while every guess costs the same memory.
const (
	argonMemory  = 19 * 1024
	argonTime    = 2
	argonThreads = 1
	argonKeyLen  = 32
)

// ErrUnknownScheme is what Verify answers for a hash it can't read.
var ErrUnknownScheme = errors.New("the password hash is in a scheme the mail service doesn't read")

// HashPassword returns an Argon2id hash of password in the PHC format,
// with salt, which the caller chooses: the reconciler derives it from the
// reference to the password, so planning a mailbox twice writes the same
// file.
func HashPassword(password string, salt []byte) string {
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads,
		b64.EncodeToString(salt), b64.EncodeToString(key))
}

// Schemes lists the schemes Verify reads, as Dovecot names them in a
// {SCHEME} prefix; hashes written without a prefix are recognised by
// their form.
var Schemes = []string{
	"ARGON2ID", "ARGON2I", "BLF-CRYPT", "SHA512-CRYPT", "SHA256-CRYPT", "MD5-CRYPT", "CRYPT",
	"SSHA512", "SSHA256", "SSHA", "SHA512", "SHA256", "SHA", "SHA1", "SMD5", "PLAIN-MD5", "LDAP-MD5", "PLAIN", "CLEARTEXT",
}

// KnownHash reports whether Verify reads hash, as importers check before
// they carry a hash over.
func KnownHash(h string) bool {
	_, rest := splitScheme(h)
	if strings.HasPrefix(rest, "$") {
		return cryptScheme(rest) != ""
	}
	scheme, _ := splitScheme(h)
	switch scheme {
	case "SSHA512", "SSHA256", "SSHA", "SHA512", "SHA256", "SHA", "SHA1", "SMD5", "PLAIN-MD5", "LDAP-MD5", "PLAIN", "CLEARTEXT":
		return true
	}
	return false
}

// splitScheme separates a {SCHEME} prefix, in upper case, from the hash.
func splitScheme(h string) (scheme, rest string) {
	if strings.HasPrefix(h, "{") {
		if end := strings.IndexByte(h, '}'); end > 1 {
			return strings.ToUpper(h[1:end]), h[end+1:]
		}
	}
	return "", h
}

// cryptScheme names the crypt(3) form of a hash by its prefix.
func cryptScheme(h string) string {
	switch {
	case strings.HasPrefix(h, "$argon2id$"), strings.HasPrefix(h, "$argon2i$"):
		return "argon2"
	case strings.HasPrefix(h, "$6$"):
		return "sha512"
	case strings.HasPrefix(h, "$5$"):
		return "sha256"
	case strings.HasPrefix(h, "$1$"):
		return "md5"
	case strings.HasPrefix(h, "$2a$"), strings.HasPrefix(h, "$2b$"), strings.HasPrefix(h, "$2y$"):
		return "bcrypt"
	case strings.HasPrefix(h, "$y$"):
		return "yescrypt"
	}
	return ""
}

// Verify checks password against a hash: Racksail's Argon2id, or one
// imported from another server in any scheme Schemes lists. Hashes from
// sources that kept the password itself ({PLAIN}) are compared in constant
// time. The CPU-heavy schemes take one of a few slots, so a flood of
// sign-ins can't take the server's memory.
func Verify(ctx context.Context, h, password string) (bool, error) {
	scheme, rest := splitScheme(h)
	if strings.HasPrefix(rest, "$") {
		switch cryptScheme(rest) {
		case "argon2":
			if strings.HasPrefix(rest, "$argon2i$") {
				return verifyArgon2i(ctx, rest, password)
			}
			ok, _, err := auth.VerifyPassword(ctx, rest, password)
			return ok, err
		case "sha512", "yescrypt":
			ok, _, err := auth.VerifyPassword(ctx, rest, password)
			return ok, err
		case "sha256":
			return slot(ctx, func() (bool, error) { return verifyShaCrypt(rest, password, sha256.New, 32) })
		case "md5":
			return verifyMD5Crypt(rest, password)
		case "bcrypt":
			return slot(ctx, func() (bool, error) {
				err := bcrypt.CompareHashAndPassword([]byte(rest), []byte(password))
				if errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
					return false, nil
				}
				return err == nil, err
			})
		}
		return false, ErrUnknownScheme
	}
	switch scheme {
	case "SSHA512":
		return verifySalted(rest, password, sha512.New, sha512.Size)
	case "SSHA256":
		return verifySalted(rest, password, sha256.New, sha256.Size)
	case "SSHA":
		return verifySalted(rest, password, sha1.New, sha1.Size)
	case "SMD5":
		return verifySalted(rest, password, md5.New, md5.Size)
	case "SHA512":
		return verifyDigest(rest, password, sha512.New)
	case "SHA256":
		return verifyDigest(rest, password, sha256.New)
	case "SHA", "SHA1":
		return verifyDigest(rest, password, sha1.New)
	case "PLAIN-MD5", "LDAP-MD5":
		return verifyDigest(rest, password, md5.New)
	case "PLAIN", "CLEARTEXT":
		return subtle.ConstantTimeCompare([]byte(rest), []byte(password)) == 1, nil
	}
	return false, ErrUnknownScheme
}

// slots bounds how many expensive hashes are computed at once.
var slots = make(chan struct{}, 4)

func slot(ctx context.Context, f func() (bool, error)) (bool, error) {
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	defer func() { <-slots }()
	return f()
}

// verifyArgon2i reads Argon2i hashes, which older Dovecot setups wrote.
func verifyArgon2i(ctx context.Context, h, password string) (bool, error) {
	parts := strings.Split(h, "$")
	if len(parts) != 6 {
		return false, ErrUnknownScheme
	}
	var memory, passes uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &passes, &threads); err != nil {
		return false, ErrUnknownScheme
	}
	if memory == 0 || memory > 256*1024 || passes == 0 || passes > 10 || threads == 0 {
		return false, ErrUnknownScheme
	}
	b64 := base64.RawStdEncoding
	salt, err1 := b64.DecodeString(parts[4])
	want, err2 := b64.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(want) < 16 || len(want) > 64 {
		return false, ErrUnknownScheme
	}
	return slot(ctx, func() (bool, error) {
		got := argon2.Key([]byte(password), salt, passes, memory, threads, uint32(len(want)))
		return subtle.ConstantTimeCompare(got, want) == 1, nil
	})
}

// decodeHash reads the digest of {SSHA} and friends, written in base64 or
// hex. A digest of size bytes written in hex is read as hex, since hex
// digits are base64 too.
func decodeHash(s string, size int) ([]byte, error) {
	if size > 0 && len(s) == 2*size {
		if b, err := hex.DecodeString(s); err == nil {
			return b, nil
		}
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	if b, err := hex.DecodeString(s); err == nil {
		return b, nil
	}
	return nil, ErrUnknownScheme
}

func verifySalted(h, password string, newHash func() hash.Hash, size int) (bool, error) {
	raw, err := decodeHash(h, 0)
	if err != nil || len(raw) <= size {
		return false, ErrUnknownScheme
	}
	digest, salt := raw[:size], raw[size:]
	d := newHash()
	d.Write([]byte(password))
	d.Write(salt)
	return subtle.ConstantTimeCompare(d.Sum(nil), digest) == 1, nil
}

func verifyDigest(h, password string, newHash func() hash.Hash) (bool, error) {
	d := newHash()
	want, err := decodeHash(h, d.Size())
	if err != nil {
		return false, err
	}
	d.Write([]byte(password))
	return subtle.ConstantTimeCompare(d.Sum(nil), want) == 1, nil
}

// Fingerprint returns what finds an app password among a mailbox's
// without trying each: the first eight bytes of its HMAC under the
// server's fingerprint key, in hex. It says nothing of the password to
// whoever lacks the key.
func Fingerprint(key, password string) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(password))
	return hex.EncodeToString(m.Sum(nil)[:8])
}
