//go:build linux

package linux

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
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
	if read("/srv/racksail/apps/tools/data.old/index.html") != "first" {
		t.Error("the new pin covers the old directory as well")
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

// A pin made while its disk was mounted read-only stays read-only, so it
// isn't what a container needs once the disk is writable.
func TestPinsFollowTheirDisk(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("mounting needs root")
	}
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	if err := os.MkdirAll(filepath.Join(root, "run"), 0o755); err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(root, "mnt", "disk")
	if err := os.MkdirAll(disk, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount("tmpfs", disk, "tmpfs", 0, "size=1m"); err != nil {
		t.Fatal(err)
	}
	defer unix.Unmount(disk, unix.MNT_DETACH)
	// As systemd mounts disks.
	if err := unix.Mount("", disk, "", unix.MS_SHARED, ""); err != nil {
		t.Fatal(err)
	}
	write(t, root, "/mnt/disk/app/film.mkv", "x")
	remount := func(flags uintptr) {
		t.Helper()
		if err := unix.Mount("", disk, "", unix.MS_REMOUNT|unix.MS_BIND|flags, ""); err != nil {
			t.Fatal(err)
		}
	}
	plain, readOnly := system.PinsDir+"/docker/app/0", system.PinsDir+"/docker/app/1"
	defer b.Pins.Unpin(ctx, system.PinsDir+"/docker")
	pin := func() {
		t.Helper()
		for target, ro := range map[string]bool{plain: false, readOnly: true} {
			if err := b.Pins.Pin(ctx, "/mnt/disk", "app", target, ro); err != nil {
				t.Fatal(err)
			}
		}
	}
	check := func(when string, want bool) {
		t.Helper()
		for target, w := range map[string]bool{plain: want, readOnly: true} {
			if ok, err := b.Pins.Pinned(ctx, "/mnt/disk", "app", target, target == readOnly); err != nil || ok != w {
				t.Errorf("%s: %s is right: %v, want %v (%v)", when, target, ok, w, err)
			}
		}
	}
	remount(unix.MS_RDONLY)
	pin()
	check("pinned read-only", true)
	remount(0)
	check("the disk became writable", false)
	pin()
	check("pinned again", true)
	if err := os.WriteFile(filepath.Join(root, plain, "new"), nil, 0o644); err != nil {
		t.Errorf("writing through the pin: %v", err)
	}
	// Neither pin is mounted over the disk's own directory, or over the
	// other: it would keep the disk from being unmounted.
	if err := os.WriteFile(filepath.Join(root, readOnly, "new"), nil, 0o644); !errors.Is(err, unix.EROFS) {
		t.Errorf("writing through the read-only pin: %v", err)
	}
	mounted, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(mounted), " "+filepath.Join(disk, "app")+" "); n != 0 {
		t.Errorf("%d mounts cover the disk's own directory", n)
	}
	remount(unix.MS_RDONLY)
	check("the disk became read-only", false)
}
