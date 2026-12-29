package vendorkey

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

var pinned = Key{Title: "A vendor", URL: "https://downloads.racksail.com/keys/vendor.asc", Fingerprint: strings.Repeat("AB", 20)}

// Only the pinned key is trusted on a real server, and on a simulated one
// the simulation's own key besides.
func TestTrusted(t *testing.T) {
	linux := &agent.Env{System: &system.Backend{Name: "linux"}}
	simulation := &agent.Env{System: &system.Backend{Name: "sim"}}
	if pinned.Trusted(linux, strings.Repeat("0", 40)) || pinned.Trusted(simulation, strings.Repeat("0", 40)) {
		t.Error("another key was trusted")
	}
	if !pinned.Trusted(linux, pinned.Fingerprint) || !pinned.Trusted(simulation, pinned.Fingerprint) {
		t.Error("the pinned key wasn't trusted")
	}
	own := Simulated()
	fp, err := Fingerprint(own.Armored())
	if err != nil || fp != own.Fingerprint() || len(fp) != 40 || fp != strings.ToUpper(fp) {
		t.Errorf("the simulation's key: %q %v", fp, err)
	}
	if pinned.Trusted(linux, own.Fingerprint()) || !pinned.Trusted(simulation, own.Fingerprint()) {
		t.Error("the simulation's key is trusted where it shouldn't be, or not where it should")
	}
	if _, err := Fingerprint([]byte("-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nnot a key\n-----END PGP PUBLIC KEY BLOCK-----\n")); err == nil {
		t.Error("garbage read as a key")
	}
}

// A kept key is expired once its own date passed, and so is one that can't
// be read, so either is fetched again.
func TestExpired(t *testing.T) {
	made := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	year := &packet.Config{Time: func() time.Time { return made }, KeyLifetimeSecs: 365 * 24 * 3600}
	e, err := openpgp.NewEntity("Vendor", "", "release@vendor.test", year)
	if err != nil {
		t.Fatal(err)
	}
	var kept bytes.Buffer
	w, err := armor.Encode(&kept, openpgp.PublicKeyType, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(e.Serialize(w), w.Close()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		kept []byte
		at   time.Time
		want bool
	}{
		{"a key within its year", kept.Bytes(), made.AddDate(0, 11, 0), false},
		{"a key past its year", kept.Bytes(), made.AddDate(1, 0, 1), true},
		{"a key that never expires", Simulated().Armored(), made.AddDate(50, 0, 0), false},
		{"no key", []byte("not a key"), made, true},
	} {
		if got := pinned.Expired(tc.kept, tc.at); got != tc.want {
			t.Errorf("%s: expired %v, want %v", tc.name, got, tc.want)
		}
	}
}

// What a vendor's address serves is kept only when it is the pinned key,
// and a kept copy is checked again each time it is read.
func TestFetchAndKept(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{})
	env := &agent.Env{System: m.Backend()}
	const path = "/etc/racksail/keys/vendor.asc"
	other := NewSimulated()
	for _, tc := range []struct {
		name   string
		served []byte
		want   error
	}{
		{"the vendor's key", Simulated().Armored(), nil},
		{"someone else's key", other.Armored(), ErrUnpinned},
		{"no key", []byte("not found"), ErrUnpinned},
		{"far too much", make([]byte, MaxBytes+1), system.ErrTooLarge},
	} {
		m.SetDownload(pinned.URL, tc.served)
		if _, err := pinned.Fetch(ctx, env); !errors.Is(err, tc.want) || (err == nil) != (tc.want == nil) {
			t.Errorf("fetching %s: %v", tc.name, err)
		}
	}
	if _, err := pinned.Kept(ctx, env, path); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("a key that was never kept: %v", err)
	}
	files := m.Backend().Files
	for _, dir := range []string{"/etc/racksail", "/etc/racksail/keys"} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		key  []byte
		want error
	}{{Simulated().Armored(), nil}, {other.Armored(), ErrUnpinned}} {
		if err := files.WriteFile(ctx, path, tc.key, 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
		if _, err := pinned.Kept(ctx, env, path); !errors.Is(err, tc.want) || (err == nil) != (tc.want == nil) {
			t.Errorf("a kept key: %v, want %v", err, tc.want)
		}
	}
	var found *UnpinnedError
	if _, err := pinned.checked(env, "somewhere", other.Armored()); !errors.As(err, &found) || found.Fingerprint != other.Fingerprint() || found.From != "somewhere" {
		t.Errorf("someone else's key: %v", err)
	}
}

// Of a vendor's file, only the key that was checked is used: another one in
// it is refused, even one this program can't use itself, as others may, and
// whatever others would find outside the part this one reads is left out.
func TestOnlyTheCheckedKey(t *testing.T) {
	ctx := t.Context()
	m := sim.New(sim.Options{})
	env := &agent.Env{System: m.Backend()}
	entity := func(name string) *openpgp.Entity {
		t.Helper()
		e, err := openpgp.NewEntity(name, "", "release@example.com", &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA})
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	armored := func(write ...func(io.Writer) error) []byte {
		t.Helper()
		var b bytes.Buffer
		w, err := armor.Encode(&b, openpgp.PublicKeyType, map[string]string{"Comment": "A vendor's"})
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range write {
			if err := f(w); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	vendor, stranger := entity("Vendor"), entity("Stranger")
	key := Key{Title: "Vendor", URL: "https://downloads.example.com/key.asc", Fingerprint: fingerprint(vendor.PrimaryKey)}
	fetch := func(served []byte) ([]byte, error) {
		m.SetDownload(key.URL, served)
		return key.Fetch(ctx, env)
	}

	published := armored(vendor.Serialize)
	alone, err := fetch(published)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := fetch(alone); err != nil || !bytes.Equal(again, alone) {
		t.Errorf("the key written out again changed: %v\n%s\n%s", err, alone, again)
	}
	var signature bytes.Buffer
	if err := openpgp.DetachSign(&signature, vendor, strings.NewReader("a release"), nil); err != nil {
		t.Fatal(err)
	}
	ring, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(alone))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openpgp.CheckDetachedSignature(ring, strings.NewReader("a release"), &signature, nil); err != nil {
		t.Errorf("a release the vendor signed doesn't verify with the key: %v", err)
	}

	for name, served := range map[string][]byte{
		"another key":                             armored(vendor.Serialize, stranger.Serialize),
		"another key before it":                   armored(stranger.Serialize, vendor.Serialize),
		"a key without a name, which others take": armored(vendor.Serialize, stranger.PrimaryKey.Serialize),
		"a key without a name in front of it":     armored(stranger.PrimaryKey.Serialize, vendor.Serialize),
		"the private key":                         armored(func(w io.Writer) error { return vendor.SerializePrivateWithoutSigning(w, nil) }),
		"something else": armored(vendor.Serialize, func(w io.Writer) error {
			return (&packet.OpaquePacket{Tag: 11, Contents: []byte("b\x00\x00\x00\x00\x00text")}).Serialize(w)
		}),
	} {
		if got, err := fetch(served); !errors.Is(err, ErrUnpinned) || got != nil {
			t.Errorf("a file with %s: %q, %v", name, got, err)
		}
	}

	// What comes after the key's end isn't read here, and mustn't be there
	// for others to read either.
	theirs := armored(stranger.Serialize)
	for name, served := range map[string][]byte{
		"a second block":              slices.Concat(published, []byte("\n"), theirs),
		"more after the check digits": bytes.Replace(published, []byte("\n-----END"), slices.Concat([]byte("\n"), body(theirs), []byte("-----END")), 1),
	} {
		if got, err := fetch(served); err != nil || !bytes.Equal(got, alone) {
			t.Errorf("a file with %s: %v\n%s", name, err, got)
		}
	}
}

// body is what an armored block has between its header and its check digits.
func body(armored []byte) []byte {
	_, rest, _ := bytes.Cut(armored, []byte("\n\n"))
	at := bytes.LastIndex(rest, []byte("\n="))
	return rest[:at+1]
}

// The files vendors really publish are read too, some with comments and
// line lengths of their own.
func TestPublishedKeys(t *testing.T) {
	for _, name := range []string{"backups/keys/restic.asc", "marketplace/keys/nextcloud.asc", "web/keys/sury.asc"} {
		raw, err := os.ReadFile("../../modules/" + name)
		if err != nil {
			t.Fatal(err)
		}
		key, alone, err := read(raw)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		again, same, err := read(alone)
		if err != nil || !bytes.Equal(same, alone) || fingerprint(again.PrimaryKey) != fingerprint(key.PrimaryKey) || len(again.Subkeys) != len(key.Subkeys) || len(again.Identities) != len(key.Identities) {
			t.Errorf("%s changed when it was written out by itself: %v", name, err)
		}
	}
}
