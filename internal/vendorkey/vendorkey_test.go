package vendorkey

import (
	"bytes"
	"context"
	"errors"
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
	if err := pinned.Check(env, "somewhere", other.Armored()); !errors.As(err, &found) || found.Fingerprint != other.Fingerprint() || found.From != "somewhere" {
		t.Errorf("someone else's key: %v", err)
	}
}
