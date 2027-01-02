package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"time"
)

// Prefixes of the secrets Racksail hands out, so they're recognizable in a
// leaked log or a code scanner, and so a token pasted where a session is
// expected fails clearly.
const (
	TokenPrefix   = "rsk_"
	SessionPrefix = "rss_"
	DevicePrefix  = "rsd_"
	InvitePrefix  = "rsi_"
)

// NewSecret returns a random secret with the given prefix: 32 random bytes,
// base64url-encoded, so it can't be guessed and survives URLs and headers.
func NewSecret(prefix string) string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand never fails on the platforms Racksail runs on; going
		// on with a weak secret would be worse than stopping.
		panic("auth: no randomness: " + err.Error())
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

// HashSecret returns the hex SHA-256 of a secret, which is what gets
// stored: secrets carry 256 bits of randomness, so a fast hash is enough,
// and a stolen database holds nothing that signs anyone in.
func HashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// codeAlphabet leaves out letters and digits people confuse: 0 and O, 1, I
// and L, and U, which turns codes into words.
const codeAlphabet = "23456789ABCDEFGHJKMNPQRSTVWXYZ"

// NewCode returns a code people type, such as a recovery code or the setup
// code: groups of five characters joined by dashes.
func NewCode(groups int) string {
	b := make([]byte, groups*5)
	max := byte(256 - 256%len(codeAlphabet))
	out := make([]byte, 0, groups*6)
	for i := 0; i < len(b); {
		var r [1]byte
		if _, err := rand.Read(r[:]); err != nil {
			panic("auth: no randomness: " + err.Error())
		}
		// Rejecting the top of the range keeps every character equally
		// likely.
		if r[0] >= max {
			continue
		}
		if i > 0 && i%5 == 0 {
			out = append(out, '-')
		}
		out = append(out, codeAlphabet[int(r[0])%len(codeAlphabet)])
		i++
	}
	return string(out)
}

// NormalizeCode reads a code the way people type it: any case, with or
// without the dashes and spaces.
func NormalizeCode(code string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(code) {
		if r != '-' && r != ' ' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// HashCode hashes a code as typed, after NormalizeCode, with a fast hash.
// It is for codes long enough that guessing them from the hash is out of
// reach, such as the setup code's 20 characters, about 98 bits; shorter
// ones, such as recovery codes, are hashed with KeyedCodeHash.
func HashCode(code string) string { return HashSecret(NormalizeCode(code)) }

// KeyedCodeHash hashes a code as typed, after NormalizeCode, with
// HMAC-SHA-256 and a key kept apart from the hashes. A recovery code's ten
// characters are about 49 bits, few enough to try them all against a hash
// taken from a stolen database; without the key, the hash gives nothing.
func KeyedCodeHash(key []byte, code string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(NormalizeCode(code)))
	return hex.EncodeToString(mac.Sum(nil))
}

// CodeKeySize is the size of the keys KeyedCodeHash takes.
const CodeKeySize = 32

// NewCodeKey returns a random key for KeyedCodeHash.
func NewCodeKey() []byte {
	key := make([]byte, CodeKeySize)
	if _, err := rand.Read(key); err != nil {
		panic("auth: no randomness: " + err.Error())
	}
	return key
}

// SameHash compares two hashes in constant time.
func SameHash(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// RecoveryCodeCount is how many recovery codes a person gets at a time.
const RecoveryCodeCount = 10

// NewRecoveryCodes returns a fresh set of recovery codes.
func NewRecoveryCodes() []string {
	codes := make([]string, RecoveryCodeCount)
	for i := range codes {
		codes[i] = NewCode(2)
	}
	return codes
}

// Cookies the panel sets. All are HTTP-only, Secure and SameSite=Strict.
const (
	// SessionCookie holds the secret of the browser's session. Over HTTPS
	// it goes by another name (CookieName).
	SessionCookie = "racksail_session"
	// DeviceCookie holds the secret of a device someone chose to trust, so
	// it skips the second sign-in step.
	DeviceCookie = "racksail_device"
	// KnownCookie marks a browser someone signed in with, for KnownFor, so
	// others who fail to sign in under their name don't lock them out there.
	// Over HTTPS it goes by another name too, so no other page can take the
	// mark away.
	KnownCookie = "racksail_known"
)

// KnownFor is as long as browsers keep a cookie.
const KnownFor = 400 * 24 * time.Hour

// HostCookie starts the names of cookies that a browser takes only from an
// answer over HTTPS, for that host alone and all of it. One that knows no
// more than the first half still takes them for nothing else.
const HostCookie = "__Host-Http-"

// CookieName is what one of the panel's cookies is called in a browser that
// reaches it over HTTPS, or without, as in development. Pages at other ports
// of the server, and at names below the panel's, can set cookies the browser
// sends along to the panel, before the panel's own if they like. Under its
// plain name, one of those could sign people out, or in as someone else.
func CookieName(name string, secure bool) string {
	if secure {
		return HostCookie + name
	}
	return name
}
