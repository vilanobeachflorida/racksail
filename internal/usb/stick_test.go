package usb

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

const testUUID = "4A1B-22C3"

const testDevice = "/dev/disk/by-uuid/" + testUUID

func sum(s string) string { return checksum([]byte(s)) }

func testImage(version, debian string) Image {
	return Image{
		Version: version, Kernel: "6.12.57+deb13-amd64", Built: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC),
		Boot: []File{
			{Name: KernelFile, SHA256: sum("kernel"), Size: 6}, {Name: InitrdFile, SHA256: sum("initrd"), Size: 6}, {Name: HeadersFile, SHA256: sum("headers"), Size: 7},
		},
		Layers: []Layer{{Kind: LayerDebian, SHA256: sum(debian), Size: int64(len(debian))}, {Kind: LayerRacksail, SHA256: sum("racksail"), Size: 8}},
	}
}

// newStick puts a stick with one image in a machine.
func newStick(t *testing.T) (*machine, *Stick) {
	t.Helper()
	m := newMachine(t)
	i := testImage("1.2.3+20261215", "debian")
	desc, err := i.Encode()
	if err != nil {
		t.Fatal(err)
	}
	choice, err := Choice{Image: i.Version}.Render()
	if err != nil {
		t.Fatal(err)
	}
	trial, err := Trial{}.Render()
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		ChoiceFile: string(choice), TrialFile: string(trial),
		"images/1.2.3+20261215/image.json": string(desc), "images/1.2.3+20261215/layers": string(i.LayersList()),
		"images/1.2.3+20261215/vmlinuz": "kernel", "images/1.2.3+20261215/initrd": "initrd", "images/1.2.3+20261215/headers": "headers",
		"layers/" + i.Layers[0].Name(): "debian", "layers/" + i.Layers[1].Name(): "racksail",
	} {
		m.write(testDevice+"/"+name, data)
	}
	s, err := Open(m.sys, testUUID)
	if err != nil {
		t.Fatal(err)
	}
	s.lock = ""
	return m, s
}

func testSettings(t *testing.T, hostname string) []byte {
	t.Helper()
	cfg, err := Config{Pool: &Pool{Name: "tank", Type: PoolBtrfs, FSType: "btrfs", UUID: "0c3f5a6e-1111-4222-8333-444455556666"}}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	data, err := Pack([]Entry{{Path: "/etc/hostname", Mode: 0o644, Data: []byte(hostname + "\n")}, {Path: ConfigFile, Mode: 0o600, Data: cfg}})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestReadStick(t *testing.T) {
	m, s := newStick(t)
	// An image whose writing was cut off isn't one the stick can start.
	m.write(testDevice+"/images/1.2.4+20261220/vmlinuz.new", "ker")
	on, err := s.Read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if on.Choice.Image != "1.2.3+20261215" || len(on.Images) != 1 || on.Settings != "" {
		t.Errorf("read %+v", on)
	}
	if !slices.Equal(on.leftovers, []string{"images/1.2.4+20261220/vmlinuz.new"}) {
		t.Errorf("leftovers %v", on.leftovers)
	}
	if len(m.mounted) != 0 {
		t.Error("the stick is still mounted")
	}
	if !strings.Contains(m.ran[0], "-o ro,") {
		t.Errorf("reading mounts the stick with %s", m.ran[0])
	}
}

func TestPutSettings(t *testing.T) {
	m, s := newStick(t)
	ctx := t.Context()
	put := func(number int, name string) string {
		t.Helper()
		packed := testSettings(t, name)
		if err := s.PutSettings(ctx, Named(number, packed), packed); err != nil {
			t.Fatalf("writing the settings of %s: %v", name, err)
		}
		return Named(number, packed)
	}
	one := put(1, "one")
	before := len(m.ran)
	put(1, "one")
	// Settings the stick has already aren't written again.
	if n := len(m.ran) - before; n != 2 {
		t.Errorf("writing the same settings took %d commands, not mounting and unmounting once", n)
	}
	two, four := put(2, "two"), put(4, "four")
	if names := m.list(testDevice + "/settings"); !slices.Equal(names, []string{two, four}) {
		t.Fatalf("the stick keeps %v, not the newest settings and the ones before, and no %s", names, one)
	}
	name, got, err := s.Settings(ctx)
	if err != nil || name != four || string(got) != string(testSettings(t, "four")) {
		t.Errorf("the newest settings are %q, not the last ones written (%v)", name, err)
	}
	// Damaged settings are passed over for the ones before them, and can be
	// written again.
	m.write(testDevice+"/settings/"+four, "nonsense")
	if name, got, err = s.Settings(ctx); err != nil || name != two || string(got) != string(testSettings(t, "two")) {
		t.Errorf("damaged settings weren't passed over: %q, %v", name, err)
	}
	put(4, "four")
	if name, _, err = s.Settings(ctx); err != nil || name != four {
		t.Errorf("the settings written again are %q, %v", name, err)
	}
	if err := s.PutSettings(ctx, four, testSettings(t, "two")); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("settings were written under the name of others: %v", err)
	}
}

// A stick that doesn't keep what is written to it must not lose what it
// had.
func TestDamagedWrite(t *testing.T) {
	m, s := newStick(t)
	one, two := testSettings(t, "one"), testSettings(t, "two")
	if err := s.PutSettings(t.Context(), Named(1, one), one); err != nil {
		t.Fatal(err)
	}
	before := m.list(testDevice)
	m.onUnmount = func(_, dir string) {
		found, _ := filepath.Glob(filepath.Join(dir, "settings", "*"+half))
		for _, f := range found {
			if err := os.WriteFile(f, []byte("flipped"), 0o600); err != nil {
				t.Error(err)
			}
		}
	}
	err := s.PutSettings(t.Context(), Named(2, two), two)
	if !errors.Is(err, errDamaged) {
		t.Errorf("a stick that damages files gave %v", err)
	}
	if after := m.list(testDevice); !slices.Equal(before, after) {
		t.Errorf("the stick went from %v to %v", before, after)
	}
}

// Something may have the stick open for longer than is waited for as it is
// let go of. It stays mounted then, but only until it is used again.
func TestStickInUse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, s := newStick(t)
		inUse := true
		m.fail = func(line string) error {
			if inUse && strings.HasPrefix(line, "/usr/bin/umount ") {
				return &system.ExitError{Program: "/usr/bin/umount", ExitCode: 32, Stderr: "umount: " + StickDir + ": target is busy.\n"}
			}
			return nil
		}
		one, two := testSettings(t, "one"), testSettings(t, "two")
		if err := s.PutSettings(t.Context(), Named(1, one), one); err == nil || !strings.Contains(err.Error(), "target is busy") {
			t.Errorf("writing to a stick in use gave %v", err)
		}
		if len(m.mounted) != 1 {
			t.Errorf("a stick in use is mounted as %v", m.mounted)
		}
		inUse = false
		if err := s.PutSettings(t.Context(), Named(2, two), two); err != nil {
			t.Errorf("writing to the stick once nothing uses it: %v", err)
		}
		if len(m.mounted) != 0 {
			t.Errorf("the stick is still mounted: %v", m.mounted)
		}
		if names := m.list(testDevice + "/settings"); !slices.Contains(names, Named(2, two)) {
			t.Errorf("the stick holds %v", names)
		}
	})
}

func TestStickGone(t *testing.T) {
	m, s := newStick(t)
	if err := os.RemoveAll(m.path(testDevice)); err != nil {
		t.Fatal(err)
	}
	one := testSettings(t, "one")
	if err := s.PutSettings(t.Context(), Named(1, one), one); !errors.Is(err, ErrNoStick) {
		t.Errorf("without the stick: %v", err)
	}
	if s.Present(t.Context()) {
		t.Error("the stick counts as plugged in")
	}
	if _, err := Open(m.sys, "../sda1"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a stick named after another device was taken: %v", err)
	}
}

// A look for the stick that is cut short doesn't say it was pulled out.
func TestStickNobodyCanLookFor(t *testing.T) {
	m, s := newStick(t)
	m.sys.Files = unreadable{m.sys.Files, context.Canceled}
	if !s.Present(t.Context()) {
		t.Error("the stick counts as pulled out")
	}
}

// unreadable are files nothing can be said of.
type unreadable struct {
	system.Files
	err error
}

func (u unreadable) Stat(context.Context, string) (system.FileInfo, error) {
	return system.FileInfo{}, u.err
}

// A folder that can't be looked at isn't missing, and neither is the one it is
// in: going up from one to the next would never end.
func TestNoFolderIsMadeWhereNoneCanBeSeen(t *testing.T) {
	m := newMachine(t)
	const dir = "/run/racksail-usb/stick"
	if err := mkdirAll(t.Context(), unreadable{m.sys.Files, context.Canceled}, dir); !errors.Is(err, context.Canceled) {
		t.Errorf("making a folder once the call is over: %v", err)
	}
	if err := mkdirAll(t.Context(), m.sys.Files, dir); err != nil {
		t.Errorf("making it: %v", err)
	}
	if fi, err := os.Stat(m.path(dir)); err != nil || !fi.IsDir() {
		t.Errorf("the folder isn't there: %v", err)
	}
}
