// Package vendorkey fetches the OpenPGP keys vendors sign their package
// repositories and releases with, from where each publishes its own, and
// takes one only when its fingerprint is the one Racksail pins for the
// vendor. The module that installs a vendor's software says which key that
// is and where the checked key is kept.
package vendorkey

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// MaxBytes bounds a vendor key.
const MaxBytes = 64 << 10

// Key is a vendor's OpenPGP key, pinned by its fingerprint.
type Key struct {
	// Title says whose key it is.
	Title string
	// URL is where the vendor publishes the key, armored.
	URL string
	// Fingerprint is the primary key's, in hex without spaces.
	Fingerprint string
	// Until is a day the copy of the key at URL is still valid on, for a
	// key its vendor lets expire: before it does, the vendor publishes a
	// copy that is valid for longer, and signs releases that only verify
	// with that one.
	Until time.Time
}

// ErrUnpinned is a key that isn't the pinned one, or no key at all.
var ErrUnpinned = errors.New("the key isn't the one Racksail pins")

// UnpinnedError says which key was found in place of the pinned one.
type UnpinnedError struct {
	// From is where the key was read.
	From string
	// Fingerprint is the found key's.
	Fingerprint string
}

// Error implements error.
func (e *UnpinnedError) Error() string {
	return fmt.Sprintf("%s holds the key %s: %s", e.From, e.Fingerprint, ErrUnpinned)
}

// Unwrap implements errors.Unwrap.
func (e *UnpinnedError) Unwrap() error { return ErrUnpinned }

// The packets a key's file is made of, by their tags in OpenPGP.
const (
	tagSignature     = 2
	tagSecretKey     = 5
	tagPublicKey     = 6
	tagSecretSubkey  = 7
	tagMarker        = 10
	tagTrust         = 12
	tagUserID        = 13
	tagPublicSubkey  = 14
	tagUserAttribute = 17
	tagPadding       = 21
)

// read reads the one public key an armored file holds, and writes the key
// out again by itself. That copy is the one to use: apt and others read a
// key's file in ways of their own, and what they would find in it besides
// the key that was checked, such as after its end, they'd trust as much.
func read(armored []byte) (key *openpgp.Entity, alone []byte, err error) {
	block, err := armor.Decode(bytes.NewReader(armored))
	if err != nil {
		return nil, nil, fmt.Errorf("reading the key: %w", err)
	}
	if block.Type != openpgp.PublicKeyType {
		return nil, nil, fmt.Errorf("the file holds a %s, not a public key", strings.ToLower(block.Type))
	}
	// The library passes over keys it can't use, and others may use them, so
	// they are counted here.
	var packets bytes.Buffer
	keys := 0
	for r := packet.NewOpaqueReader(block.Body); ; {
		p, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("reading the key: %w", err)
		}
		switch p.Tag {
		case tagPublicKey:
			keys++
		case tagSecretKey, tagSecretSubkey:
			return nil, nil, errors.New("the file holds a private key")
		case tagSignature, tagMarker, tagTrust, tagUserID, tagPublicSubkey, tagUserAttribute, tagPadding:
		default:
			return nil, nil, fmt.Errorf("the file holds something other than a key: a packet %d", p.Tag)
		}
		if err := p.Serialize(&packets); err != nil {
			return nil, nil, fmt.Errorf("reading the key: %w", err)
		}
	}
	if keys != 1 {
		return nil, nil, fmt.Errorf("the file holds %d keys, not one", keys)
	}
	ring, err := openpgp.ReadKeyRing(bytes.NewReader(packets.Bytes()))
	if err != nil {
		return nil, nil, fmt.Errorf("reading the key: %w", err)
	}
	if len(ring) != 1 || ring[0].PrimaryKey == nil {
		return nil, nil, errors.New("the file holds a key that can't be used")
	}
	var out bytes.Buffer
	w, err := armor.Encode(&out, openpgp.PublicKeyType, nil)
	if err != nil {
		return nil, nil, err
	}
	if _, err := w.Write(packets.Bytes()); err != nil {
		return nil, nil, err
	}
	if err := w.Close(); err != nil {
		return nil, nil, err
	}
	out.WriteByte('\n')
	return ring[0], out.Bytes(), nil
}

// fingerprint is a key's fingerprint, as it is pinned.
func fingerprint(key *packet.PublicKey) string {
	return strings.ToUpper(hex.EncodeToString(key.Fingerprint))
}

// Fingerprint returns the fingerprint of the one public key an armored file
// holds.
func Fingerprint(armored []byte) (string, error) {
	key, _, err := read(armored)
	if err != nil {
		return "", err
	}
	return fingerprint(key.PrimaryKey), nil
}

// Outdated reports whether a kept copy of the key expires before the copy
// the vendor publishes now.
func (k Key) Outdated(kept []byte) bool {
	if k.Until.IsZero() {
		return false
	}
	key, _, err := read(kept)
	if err != nil {
		return true
	}
	self, _ := key.PrimarySelfSignature()
	expires := self != nil && self.KeyLifetimeSecs != nil && *self.KeyLifetimeSecs != 0
	return expires && key.PrimaryKey.KeyExpired(self, k.Until)
}

// Expired reports whether a kept copy of the key has expired at a time, as
// a key whose vendor lets it expire does until the copy with a later date
// is fetched.
func (k Key) Expired(kept []byte, at time.Time) bool {
	key, _, err := read(kept)
	if err != nil {
		return true
	}
	self, _ := key.PrimarySelfSignature()
	return self != nil && key.PrimaryKey.KeyExpired(self, at)
}

// Trusted reports whether a key with this fingerprint is the vendor's
// pinned one. A simulated server has no network: its vendors publish the
// simulation's own key, which a simulated server takes in their place, and
// no other.
func (k Key) Trusted(env *agent.Env, fingerprint string) bool {
	if fingerprint == k.Fingerprint {
		return true
	}
	return env.System.Name == "sim" && simulated.fingerprint != "" && fingerprint == simulated.fingerprint
}

// checked checks an armored file read from somewhere against the pin, and
// returns the key in it by itself.
func (k Key) checked(env *agent.Env, from string, armored []byte) ([]byte, error) {
	key, alone, err := read(armored)
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %w", from, ErrUnpinned, err)
	}
	if fp := fingerprint(key.PrimaryKey); !k.Trusted(env, fp) {
		return nil, &UnpinnedError{From: from, Fingerprint: fp}
	}
	return alone, nil
}

// Kept reads the copy of the key at path and checks it against the pin
// again: only the binary says what the key must be. It returns the key by
// itself, whatever else the file holds.
func (k Key) Kept(ctx context.Context, env *agent.Env, path string) ([]byte, error) {
	data, err := env.System.Files.ReadFile(ctx, path, MaxBytes)
	if err != nil {
		return nil, err
	}
	return k.checked(env, path, data)
}

// Fetch downloads the key from its vendor and returns it, by itself, once
// its fingerprint is the pinned one.
func (k Key) Fetch(ctx context.Context, env *agent.Env) ([]byte, error) {
	r, err := env.System.Packages.Fetch(ctx, k.URL)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, MaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("downloading %s: %w", k.URL, err)
	}
	if len(data) > MaxBytes {
		return nil, fmt.Errorf("%s is larger than a key: %w", k.URL, system.ErrTooLarge)
	}
	return k.checked(env, k.URL, data)
}

// simulated is the key the simulated vendors publish, made afresh for each
// process, with its fingerprint: a simulated server takes this key alone in
// place of the vendors' own, which nothing but their vendors can sign with.
var simulated = NewSimulated()

// SimulatedKey is a key made for a simulation, without its private half.
type SimulatedKey struct {
	armored     []byte
	fingerprint string
}

// NewSimulated makes a key for a simulation, and none when it can't.
func NewSimulated() SimulatedKey {
	e, err := openpgp.NewEntity("Simulated vendor", "", "vendor@racksail.com", &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA})
	if err != nil {
		return SimulatedKey{}
	}
	var b bytes.Buffer
	w, err := armor.Encode(&b, openpgp.PublicKeyType, nil)
	if err != nil {
		return SimulatedKey{}
	}
	if err := e.Serialize(w); err != nil {
		return SimulatedKey{}
	}
	if err := w.Close(); err != nil {
		return SimulatedKey{}
	}
	key, alone, err := read(b.Bytes())
	if err != nil {
		return SimulatedKey{}
	}
	return SimulatedKey{armored: alone, fingerprint: fingerprint(key.PrimaryKey)}
}

// Armored is the public key, as a vendor publishes it, and Fingerprint its
// fingerprint.
func (s SimulatedKey) Armored() []byte     { return s.armored }
func (s SimulatedKey) Fingerprint() string { return s.fingerprint }

// Simulated is the key the vendors of a simulated server publish.
func Simulated() SimulatedKey { return simulated }
