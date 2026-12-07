//go:build linux

package linux

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// What a pin would mount is reached without following links, on the way
// or at the end, and a pin refused for it leaves nothing behind. No mount
// is made for that, so it holds for any user.
func TestPinsFollowNoLinks(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	write(t, root, "/srv/racksail/apps/tools/data/index.html", "page")
	for link, to := range map[string]string{"/srv/racksail/apps/tools/etc": "/etc", "/srv/racksail/apps/linked": "tools"} {
		if err := os.Symlink(to, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	target := system.PinsDir + "/docker/tools/0"
	for _, rel := range []string{"apps/tools/etc", "apps/linked/data", "."} {
		if err := b.Pins.Pin(ctx, "/srv/racksail", rel, target, false); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("pinning %s: %v", rel, err)
		}
		if _, err := b.Pins.Pinned(ctx, "/srv/racksail", rel, target, false); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("asking whether %s is pinned: %v", rel, err)
		}
	}
	if err := b.Pins.Pin(ctx, "/srv/racksail", "apps/tools/missing", target, false); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("pinning what isn't there: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, system.PinsDir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused pin left %s: %v", system.PinsDir, err)
	}
	if err := b.Pins.Pin(ctx, "/srv/racksail", "apps/tools/data", "/run/elsewhere/0", false); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("pinning outside %s: %v", system.PinsDir, err)
	}
	if err := b.Pins.Unpin(ctx, system.PinsDir+"/docker"); err != nil {
		t.Errorf("unpinning what isn't there: %v", err)
	}
}

// As root, a pin mounts the directory or file that was opened, read-only
// when asked, below a directory only root enters; it stays that directory
// when another takes its path, a new pin covers it, and unpinning takes
// every pin away without touching what they mounted.
func TestPinsMountWhatWasOpened(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("mounting needs root")
	}
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	if err := os.MkdirAll(filepath.Join(root, "run"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, root, "/srv/racksail/apps/tools/data/index.html", "first")
	write(t, root, "/srv/racksail/apps/tools/app.conf", "listen 80")
	data, conf := system.PinsDir+"/docker/tools/0", system.PinsDir+"/docker/tools/1"
	defer b.Pins.Unpin(ctx, system.PinsDir+"/docker")
	if err := b.Pins.Pin(ctx, "/srv/racksail", "apps/tools/data", data, false); err != nil {
		t.Fatal(err)
	}
	if err := b.Pins.Pin(ctx, "/srv/racksail", "apps/tools/app.conf", conf, true); err != nil {
		t.Fatal(err)
	}
	read := func(p string) string {
		t.Helper()
		got, err := os.ReadFile(filepath.Join(root, p))
		if err != nil {
			t.Fatal(err)
		}
		return string(got)
	}
	if read(data+"/index.html") != "first" || read(conf) != "listen 80" {
		t.Error("the pins don't show what was pinned")
	}
	if err := os.WriteFile(filepath.Join(root, data, "written"), []byte("x"), 0o644); err != nil {
		t.Errorf("writing through the data's pin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, conf), []byte("x"), 0o644); !errors.Is(err, unix.EROFS) {
		t.Errorf("writing through a read-only pin: %v", err)
	}
	if info, err := os.Stat(filepath.Join(root, system.PinsDir)); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("%s = %v, %v", system.PinsDir, info, err)
	}
	pinned := func(rel, target string, readOnly bool) bool {
		t.Helper()
		ok, err := b.Pins.Pinned(ctx, "/srv/racksail", rel, target, readOnly)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !pinned("apps/tools/data", data, false) || pinned("apps/tools/data", data, true) || !pinned("apps/tools/app.conf", conf, true) {
		t.Error("the pins don't hold what was pinned")
	}

	// A link in the place of the directory isn't pinned, and the pin keeps
	// showing the directory that was opened.
	src := filepath.Join(root, "/srv/racksail/apps/tools/data")
	if err := os.Rename(src, src+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", src); err != nil {
		t.Fatal(err)
	}
	if err := b.Pins.Pin(ctx, "/srv/racksail", "apps/tools/data", data, false); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("pinning a link: %v", err)
	}
	if read(data+"/index.html") != "first" {
		t.Error("the pin changed")
	}
	// A directory in its place is pinned over the old pin.
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	write(t, root, "/srv/racksail/apps/tools/data/index.html", "second")
	if pinned("apps/tools/data", data, false) {
		t.Error("the new directory is taken for the one pinned")
	}
	if err := b.Pins.Pin(ctx, "/srv/racksail", "apps/tools/data", data, false); err != nil {
		t.Fatal(err)
	}
	if read(data+"/index.html") != "second" || !pinned("apps/tools/data", data, false) {
		t.Error("the new directory isn't pinned")
	}

	if err := b.Pins.Unpin(ctx, system.PinsDir+"/docker/tools"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, system.PinsDir, "docker", "tools")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the pins are there: %v", err)
	}
	if read("/srv/racksail/apps/tools/data/index.html") != "second" || read("/srv/racksail/apps/tools/data.old/written") != "x" || read("/srv/racksail/apps/tools/app.conf") != "listen 80" {
		t.Error("unpinning touched what the pins mounted")
	}
}
