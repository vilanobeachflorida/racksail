package sim

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The simulated server pins what it reaches without following links, as
// the server does: a link on the way or at the end is refused and leaves
// no pin, a directory put in the place of the one pinned is told from it,
// and a boot empties the pins with the rest of /run.
func TestPins(t *testing.T) {
	ctx := context.Background()
	m, b := newMachine(t)
	for _, dir := range []string{"/srv/racksail", "/srv/racksail/apps", "/srv/racksail/apps/tools", "/srv/racksail/apps/tools/data"} {
		if err := b.Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	if err := b.Files.WriteFile(ctx, "/srv/racksail/apps/tools/app.conf", []byte("x\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	for link, to := range map[string]string{"/srv/racksail/apps/tools/etc": "/etc", "/srv/racksail/apps/linked": "/srv/racksail/apps/tools"} {
		if err := b.Files.Symlink(ctx, to, link); err != nil {
			t.Fatal(err)
		}
	}
	const root = "/srv/racksail"
	data, conf := system.PinsDir+"/docker/tools/0", system.PinsDir+"/docker/tools/1"
	for _, c := range []struct {
		rel, target string
		want        error
	}{
		{"apps/tools/etc", data, system.ErrInvalid},
		{"apps/linked/data", data, system.ErrInvalid},
		{"apps/tools/missing", data, system.ErrNotFound},
		{".", data, system.ErrInvalid},
		{"../etc", data, system.ErrInvalid},
		{"apps/tools/data", "/run/elsewhere/0", system.ErrInvalid},
	} {
		if err := b.Pins.Pin(ctx, root, c.rel, c.target, false); !errors.Is(err, c.want) {
			t.Errorf("pinning %s on %s: %v, want %v", c.rel, c.target, err, c.want)
		}
		if _, err := b.Files.Stat(ctx, c.target); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("pinning %s left %s: %v", c.rel, c.target, err)
		}
	}

	if err := b.Pins.Pin(ctx, root, "apps/tools/data", data, false); err != nil {
		t.Fatal(err)
	}
	if err := b.Pins.Pin(ctx, root, "apps/tools/app.conf", conf, true); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{system.PinsDir: "drwx------", system.PinsDir + "/docker/tools": "drwx------", data: "drwx------", conf: "-rw-------"} {
		if info, err := b.Files.Stat(ctx, p); err != nil || info.Mode.String() != want || info.UID != 0 {
			t.Errorf("%s = %+v, %v, want %s", p, info, err, want)
		}
	}
	pinned := func(rel, target string, readOnly bool) bool {
		t.Helper()
		ok, err := b.Pins.Pinned(ctx, root, rel, target, readOnly)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !pinned("apps/tools/data", data, false) || pinned("apps/tools/data", data, true) || !pinned("apps/tools/app.conf", conf, true) {
		t.Error("the pins don't hold what was pinned")
	}
	if pinned("apps/tools/app.conf", data, false) {
		t.Error("the data's pin holds the file")
	}
	if want := map[string]string{data: "/srv/racksail/apps/tools/data", conf: "/srv/racksail/apps/tools/app.conf"}; !maps.Equal(m.Pins(), want) {
		t.Errorf("pins = %v, want %v", m.Pins(), want)
	}

	// A directory put in the place of the one pinned isn't what the pin
	// holds until it is pinned in turn.
	if err := b.Files.RemoveAll(ctx, "/srv/racksail/apps/tools/data"); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.Mkdir(ctx, "/srv/racksail/apps/tools/data", 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if pinned("apps/tools/data", data, false) {
		t.Error("the new directory is taken for the one pinned")
	}
	if err := b.Pins.Pin(ctx, root, "apps/tools/data", data, false); err != nil {
		t.Fatal(err)
	}
	if !pinned("apps/tools/data", data, false) {
		t.Error("the new directory isn't pinned")
	}

	// A saved machine keeps its pins.
	m.mu.Lock()
	saved, err := json.Marshal(m.snapshot())
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := load(saved, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := loaded.Backend().Pins.Pinned(ctx, root, "apps/tools/data", data, false); err != nil || !ok {
		t.Errorf("the loaded machine's pin: %v, %v", ok, err)
	}

	if err := b.Pins.Unpin(ctx, system.PinsDir+"/docker/tools"); err != nil {
		t.Fatal(err)
	}
	if len(m.Pins()) != 0 {
		t.Errorf("pins after unpinning = %v", m.Pins())
	}
	if _, err := b.Files.Stat(ctx, system.PinsDir+"/docker/tools"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the container's pins are there: %v", err)
	}
	if err := b.Pins.Unpin(ctx, system.PinsDir+"/docker/tools"); err != nil {
		t.Errorf("unpinning what isn't there: %v", err)
	}
	if err := b.Pins.Unpin(ctx, system.PinsDir); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("unpinning every pin at once: %v", err)
	}

	if err := b.Pins.Pin(ctx, root, "apps/tools/data", data, false); err != nil {
		t.Fatal(err)
	}
	m.Reboot()
	if len(m.Pins()) != 0 {
		t.Errorf("pins after a boot = %v", m.Pins())
	}
	if _, err := b.Files.Stat(ctx, system.PinsDir); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("%s after a boot: %v", system.PinsDir, err)
	}
}

// While something has a disk mounted read-only, mounting it writable gives
// it read-only as well, without an error, and what a program has open keeps
// it from being unmounted at all, as on a server.
func TestPinsKeepADiskReadOnly(t *testing.T) {
	ctx := context.Background()
	m, b := newMachine(t)
	disk := system.Disk{Name: "sdq", Model: "SIM HDD", Serial: "U0001", SizeBytes: 4e12, Transport: "sata"}
	disk.Partitions = []system.Partition{{Number: 1, SizeBytes: 3e12, FSType: "xfs", UUID: "uuid-U0001"}}
	if err := m.AddDisk(disk); err != nil {
		t.Fatal(err)
	}
	const where, unit = "/mnt/old", "mnt-old.mount"
	for _, dir := range []string{"/mnt", where} {
		if err := b.Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	mount := func(options string) error {
		t.Helper()
		if err := b.Units.Stop(ctx, unit); err != nil && !errors.Is(err, system.ErrNotFound) {
			return err
		}
		content := "[Unit]\nDescription=Old\n\n[Mount]\nWhat=/dev/sdq1\nWhere=" + where + "\nType=xfs\nOptions=" + options + "\n"
		if err := b.Units.WriteUnit(ctx, unit, []byte(content)); err != nil {
			t.Fatal(err)
		}
		if err := b.Units.Start(ctx, unit); err != nil {
			t.Fatal(err)
		}
		return nil
	}
	readOnly := func() bool {
		t.Helper()
		mounts, err := b.Mounts.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, mt := range mounts {
			if mt.Target == where {
				return slices.Contains(mt.Options, "ro")
			}
		}
		t.Fatal("the disk isn't mounted")
		return false
	}
	if err := mount("rw"); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.Mkdir(ctx, where+"/films", 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := mount("ro"); err != nil {
		t.Fatal(err)
	}
	pin := system.PinsDir + "/docker/plex/0"
	if err := b.Pins.Pin(ctx, where, "films", pin, false); err != nil {
		t.Fatal(err)
	}
	pinned := func() bool {
		t.Helper()
		ok, err := b.Pins.Pinned(ctx, where, "films", pin, false)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !readOnly() || !pinned() {
		t.Fatal("the disk isn't read-only, or its pin isn't right")
	}
	if err := mount("rw"); err != nil || !readOnly() || !pinned() {
		t.Errorf("with a read-only pin it is read-only: %v, %v", readOnly(), err)
	}
	if err := b.Pins.Unpin(ctx, pin); err != nil {
		t.Fatal(err)
	}
	if err := mount("rw"); err != nil || readOnly() {
		t.Errorf("without the pin it is read-only: %v, %v", readOnly(), err)
	}

	if err := b.Pins.Pin(ctx, where, "films", pin, false); err != nil {
		t.Fatal(err)
	}
	done := m.Open("vlc", "session-2.scope", where+"/films/film.mkv")
	if users, err := b.Mounts.Users(ctx, where); err != nil || len(users) != 1 || users[0].Command != "vlc" || users[0].Unit != "session-2.scope" {
		t.Errorf("the disk is used by %+v, %v", users, err)
	}
	if err := mount("ro"); err == nil {
		t.Error("unmounted under a program that has a file open")
	}
	done()
	if err := mount("ro"); err != nil || !readOnly() {
		t.Errorf("once the file is closed: %v", err)
	}
	if pinned() {
		t.Error("a writable pin of a disk that is read-only now is right")
	}
}
