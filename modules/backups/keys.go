package backups

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"filippo.io/age"
	"golang.org/x/crypto/hkdf"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The backup key is the one thing someone must keep to restore a server
// whose panel is gone: it opens every destination's repository, and the
// age identity made from it opens the secrets of every backup and archive.
// It is written in Crockford's base32, which reads aloud and types without
// mixing up 0 and O or 1 and l, in groups of four, and its last group is a
// checksum, so a key typed wrong is found before it is used.

// crockford is Crockford's base32 alphabet.
const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// keyBytes is how much randomness a key holds: 160 bits.
const keyBytes = 20

// keyGroups is how many groups of four a key is written in, the checksum
// among them.
const keyGroups = keyBytes*8/5/4 + 1

// newBackupKey makes a key.
func newBackupKey() (string, error) {
	b := make([]byte, keyBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return formatKey(encodeBase32(b)), nil
}

// encodeBase32 writes bytes in Crockford's base32, five bits a character.
func encodeBase32(b []byte) string {
	var out strings.Builder
	var acc uint32
	bits := 0
	for _, c := range b {
		acc = acc<<8 | uint32(c)
		bits += 8
		for bits >= 5 {
			bits -= 5
			out.WriteByte(crockford[(acc>>bits)&31])
		}
	}
	if bits > 0 {
		out.WriteByte(crockford[(acc<<(5-bits))&31])
	}
	return out.String()
}

// keyChecksum is the group that checks the rest of a key.
func keyChecksum(body string) string {
	sum := sha256.Sum256([]byte("racksail backup key " + body))
	return encodeBase32(sum[:3])[:4]
}

// formatKey writes a key's characters in groups, with its checksum.
func formatKey(body string) string {
	full := body + keyChecksum(body)
	groups := make([]string, 0, len(full)/4)
	for i := 0; i < len(full); i += 4 {
		groups = append(groups, full[i:i+4])
	}
	return strings.Join(groups, "-")
}

// normalizeKey reads a key as someone typed or pasted it: in either case,
// with or without its dashes and spaces, taking O for 0 and I or L for 1.
// It answers with the key as Racksail writes it, or false when what was
// typed isn't a key or its checksum doesn't match.
func normalizeKey(typed string) (string, bool) {
	var b strings.Builder
	for _, c := range strings.ToUpper(typed) {
		switch {
		case c == '-' || c == ' ' || c == '\t' || c == '\n' || c == '\r':
			continue
		case c == 'O':
			c = '0'
		case c == 'I' || c == 'L':
			c = '1'
		}
		if !strings.ContainsRune(crockford, c) {
			return "", false
		}
		b.WriteRune(c)
	}
	s := b.String()
	if len(s) != keyGroups*4 {
		return "", false
	}
	body := s[:len(s)-4]
	if keyChecksum(body) != s[len(s)-4:] {
		return "", false
	}
	return formatKey(body), true
}

// keyFingerprint tells keys apart without showing them.
func keyFingerprint(key string) string {
	sum := sha256.Sum256([]byte("racksail backup key fingerprint " + key))
	h := hex.EncodeToString(sum[:4])
	return h[:4] + "-" + h[4:]
}

// keyIdentity is the age identity made from a key, which the secrets of
// backups and archives are encrypted to.
func keyIdentity(key string) (*age.X25519Identity, error) {
	scalar := make([]byte, 32)
	r := hkdf.New(sha256.New, []byte(key), []byte("racksail backups"), []byte("age X25519 identity"))
	if _, err := io.ReadFull(r, scalar); err != nil {
		return nil, err
	}
	s, err := bech32Encode("age-secret-key-", scalar)
	if err != nil {
		return nil, err
	}
	return age.ParseX25519Identity(strings.ToUpper(s))
}

// keyRecipient is the age recipient of a key's identity.
func keyRecipient(key string) (string, error) {
	id, err := keyIdentity(key)
	if err != nil {
		return "", err
	}
	return id.Recipient().String(), nil
}

// bech32Encode writes data as BIP 173's bech32 with the human-readable
// part given, as age writes its keys.
func bech32Encode(hrp string, data []byte) (string, error) {
	const charset = "qpzry9x8gf2tvdw0s3jn54khce6mua7l"
	values, err := convertBits(data, 8, 5)
	if err != nil {
		return "", err
	}
	polymod := func(values []byte) uint32 {
		gen := []uint32{0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3}
		chk := uint32(1)
		for _, v := range values {
			b := chk >> 25
			chk = (chk&0x1ffffff)<<5 ^ uint32(v)
			for i := range 5 {
				if (b>>uint(i))&1 == 1 {
					chk ^= gen[i]
				}
			}
		}
		return chk
	}
	var expanded []byte
	for _, c := range hrp {
		expanded = append(expanded, byte(c>>5))
	}
	expanded = append(expanded, 0)
	for _, c := range hrp {
		expanded = append(expanded, byte(c&31))
	}
	mod := polymod(append(append(expanded, values...), 0, 0, 0, 0, 0, 0)) ^ 1
	var b strings.Builder
	b.WriteString(hrp)
	b.WriteByte('1')
	for _, v := range values {
		b.WriteByte(charset[v])
	}
	for i := range 6 {
		b.WriteByte(charset[(mod>>uint(5*(5-i)))&31])
	}
	return b.String(), nil
}

// convertBits regroups bits, padding the last group with zeros.
func convertBits(data []byte, from, to uint) ([]byte, error) {
	var acc uint32
	var bits uint
	var out []byte
	maxv := uint32(1)<<to - 1
	for _, v := range data {
		if uint32(v)>>from != 0 {
			return nil, fmt.Errorf("invalid data")
		}
		acc = acc<<from | uint32(v)
		bits += from
		for bits >= to {
			bits -= to
			out = append(out, byte((acc>>bits)&maxv))
		}
	}
	if bits > 0 {
		out = append(out, byte((acc<<(to-bits))&maxv))
	}
	return out, nil
}

// ceremonyTTL is how long a key shown in a ceremony waits to be typed
// back.
const ceremonyTTL = 30 * time.Minute

// ceremony is a key shown once, waiting for the person shown it to type
// it back.
type ceremony struct {
	Key     string
	Actor   string
	Expires time.Time
}

// ceremonies keeps the keys shown that wait to be confirmed, in the
// panel's memory only: a key nobody confirmed is never kept.
type ceremonies struct {
	mu   sync.Mutex
	byID map[string]ceremony
}

func newCeremonies() *ceremonies { return &ceremonies{byID: map[string]ceremony{}} }

// begin makes a key for an actor and keeps it until it is confirmed or
// expires. Each person has one ceremony at a time.
func (c *ceremonies) begin(actor string, now time.Time) (string, ceremony, error) {
	key, err := newBackupKey()
	if err != nil {
		return "", ceremony{}, err
	}
	id := string(store.NewID("bkcer"))
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, v := range c.byID {
		if v.Actor == actor || now.After(v.Expires) {
			delete(c.byID, k)
		}
	}
	cer := ceremony{Key: key, Actor: actor, Expires: now.Add(ceremonyTTL)}
	c.byID[id] = cer
	return id, cer, nil
}

// check returns the key of a ceremony when what the actor typed is that
// key, and keeps the ceremony; take does the same and ends it.
func (c *ceremonies) check(id, actor, typed string, now time.Time) (string, error) {
	return c.find(id, actor, typed, now, false)
}

func (c *ceremonies) take(id, actor, typed string, now time.Time) (string, error) {
	return c.find(id, actor, typed, now, true)
}

func (c *ceremonies) find(id, actor, typed string, now time.Time, end bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cer, ok := c.byID[id]
	if !ok || cer.Actor != actor || now.After(cer.Expires) {
		return "", ErrCeremonyGone.New()
	}
	key, valid := normalizeKey(typed)
	if !valid || key != cer.Key {
		return "", ErrCeremonyTyped.New()
	}
	if end {
		delete(c.byID, id)
	}
	return cer.Key, nil
}
