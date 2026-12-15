package usb

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// folder is a folder of the server that is on the data pool.
type folder struct {
	Path string
	// NoCOW says it holds databases, which are slow on a file system that
	// copies on write.
	NoCOW bool
	Mode  uint32
}

// name is the folder's name on the pool, such as var-lib-racksail.
func (f folder) name() string {
	return strings.ReplaceAll(strings.Trim(f.Path, "/."), "/", "-")
}

// snapshotsDir has the snapshots of the server's folders.
const snapshotsDir = "/.snapshots"

// folders are the folders of the server that are on the data pool, each
// after those it is in: whatever a service keeps, the accounts, apps and
// VMs, the logs, and the few folders of /etc that aren't written again from
// the panel's database. On Btrfs each is a subvolume, so each can have
// snapshots of its own.
var folders = []folder{
	{Path: "/var/lib"}, {Path: system.StateDir}, {Path: "/var/lib/racksail-db", NoCOW: true},
	{Path: "/var/log"}, {Path: "/var/spool"}, {Path: "/var/cache"}, {Path: "/var/tmp", Mode: 0o1777},
	{Path: "/srv"}, {Path: "/opt"}, {Path: "/home"}, {Path: "/root", Mode: 0o700}, {Path: snapshotsDir, Mode: 0o700},
	{Path: system.ConfigDir}, {Path: system.CredstoreDir, Mode: 0o700}, {Path: "/etc/ssh/racksail-keys"},
}

// imageFolders are the folders in those that describe the packages the
// image has installed, so they stay with it.
var imageFolders = []string{
	"/var/lib/dpkg", "/var/lib/ucf", "/var/lib/pam", "/var/lib/initramfs-tools",
	"/var/lib/systemd/deb-systemd-helper-enabled", "/var/lib/systemd/deb-systemd-helper-masked",
	"/var/lib/systemd/deb-systemd-user-helper-enabled", "/var/lib/systemd/deb-systemd-user-helper-masked",
}

// extendedStates says which of the installed packages were only installed
// because others need them. apt replaces the file, so it can't be mounted
// in its place and is copied there.
const extendedStates = "/var/lib/apt/extended_states"

// Files in the data folder besides the folders.
const (
	// accountsName has the accounts of the server, with their numbers.
	accountsName = "accounts"
	// keptSettings has the server's settings, as the stick's folder of
	// them does: for a stick that is made when the first one broke, and for
	// one that missed a change.
	keptSettings = "settings"
	// seenName names the image whose files were added last.
	seenName = "image"
)

// fillFolders makes the folders of the server's data that aren't there yet
// in data, from what is in from, a whole system.
func fillFolders(ctx context.Context, sys *system.Backend, from, data string) error {
	for _, f := range folders {
		if err := fillFolder(ctx, sys, f, from, data); err != nil {
			return fmt.Errorf("putting %s on the data pool: %w", f.Path, err)
		}
	}
	return nil
}

func fillFolder(ctx context.Context, sys *system.Backend, f folder, from, data string) error {
	to := path.Join(data, f.name())
	if _, err := sys.Files.Stat(ctx, to); err == nil || !errors.Is(err, system.ErrNotFound) {
		return err
	}
	// It is filled under another name, so that one whose copying was cut
	// off is never taken for the whole.
	tmp := to + half
	if err := removeFolder(ctx, sys, tmp); err != nil {
		return err
	}
	if err := makeFolder(ctx, sys, f, tmp); err != nil {
		return err
	}
	source := path.Join(from, f.Path)
	if _, err := sys.Files.Stat(ctx, source); errors.Is(err, system.ErrNotFound) {
		mode := f.Mode
		if mode == 0 {
			mode = 0o755
		}
		if err := sys.Files.Chmod(ctx, tmp, fileMode(mode)); err != nil {
			return err
		}
		return sys.Files.Rename(ctx, tmp, to)
	} else if err != nil {
		return err
	}
	if _, err := run(ctx, sys, progCp, "-a", "--", source+"/.", tmp+"/"); err != nil {
		return err
	}
	// What is mounted inside it from elsewhere isn't part of it.
	for _, inside := range insideOf(f.Path) {
		if err := empty(ctx, sys, path.Join(tmp, strings.TrimPrefix(inside, f.Path))); err != nil {
			return err
		}
	}
	return sys.Files.Rename(ctx, tmp, to)
}

// makeFolder makes an empty folder for data on the pool, a subvolume where
// the pool has them.
func makeFolder(ctx context.Context, sys *system.Backend, f folder, at string) error {
	if err := sys.Btrfs.CreateSubvolume(ctx, at); err != nil {
		if err := sys.Files.Mkdir(ctx, at, 0o755, system.Owner{}); err != nil {
			return err
		}
	}
	if f.NoCOW {
		// Only Btrfs copies on write; the others refuse, which is fine.
		_ = sys.Btrfs.SetNoCOW(ctx, at)
	}
	return nil
}

// OnPool reports whether a file or folder of a server that runs from a
// stick is on one of its pools, so that it is still there after a restart.
func OnPool(p string) bool {
	in := func(dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }
	return in(system.DataDisksDir) || !slices.ContainsFunc(imageFolders, in) && slices.ContainsFunc(folders, func(f folder) bool { return in(f.Path) })
}

// insideOf lists the folders that are mounted below dir from elsewhere.
func insideOf(dir string) []string {
	var out []string
	for _, f := range folders {
		if strings.HasPrefix(f.Path, dir+"/") {
			out = append(out, f.Path)
		}
	}
	for _, p := range imageFolders {
		if strings.HasPrefix(p, dir+"/") {
			out = append(out, p)
		}
	}
	return out
}

// empty removes what is in a folder, not the folder.
func empty(ctx context.Context, sys *system.Backend, dir string) error {
	list, err := sys.Files.ReadDir(ctx, dir)
	if errors.Is(err, system.ErrNotFound) {
		return mkdirAll(ctx, sys.Files, dir)
	}
	if err != nil {
		return err
	}
	for _, f := range list {
		if err := sys.Files.RemoveAll(ctx, f.Path); err != nil {
			return err
		}
	}
	return nil
}

// removeFolder removes a folder that may be a subvolume.
func removeFolder(ctx context.Context, sys *system.Backend, dir string) error {
	if _, err := sys.Files.Stat(ctx, dir); errors.Is(err, system.ErrNotFound) {
		return nil
	}
	if err := sys.Btrfs.DeleteSubvolume(ctx, dir); err == nil {
		return nil
	}
	return sys.Files.RemoveAll(ctx, dir)
}

// addNew adds to the folders on the pool what the image has in them and
// they lack, such as the folder of a service a newer image brings. What is
// there already stays as it is, changed or not: it is the server's.
func addNew(ctx context.Context, sys *system.Backend, from, data string) error {
	for _, f := range folders {
		source := path.Join(from, f.Path)
		if _, err := sys.Files.Stat(ctx, source); errors.Is(err, system.ErrNotFound) {
			continue
		}
		skip := make([]string, 0, len(imageFolders))
		for _, inside := range insideOf(f.Path) {
			skip = append(skip, path.Join(from, inside))
		}
		if err := addMissingFiles(ctx, sys, source, path.Join(data, f.name()), skip); err != nil {
			return fmt.Errorf("adding what the image has new in %s: %w", f.Path, err)
		}
	}
	return nil
}

func addMissingFiles(ctx context.Context, sys *system.Backend, from, to string, skip []string) error {
	have, err := sys.Files.ReadDir(ctx, to)
	if err != nil {
		return err
	}
	bring, err := sys.Files.ReadDir(ctx, from)
	if err != nil {
		return err
	}
	for _, f := range bring {
		if slices.Contains(skip, f.Path) {
			continue
		}
		name := path.Base(f.Path)
		i := slices.IndexFunc(have, func(h system.FileInfo) bool { return path.Base(h.Path) == name })
		switch {
		case i < 0:
			if _, err := run(ctx, sys, progCp, "-a", "--", f.Path, to+"/"); err != nil {
				return err
			}
		case f.IsDir() && have[i].IsDir():
			if err := addMissingFiles(ctx, sys, f.Path, path.Join(to, name), skip); err != nil {
				return err
			}
		}
	}
	return nil
}

// mountFolders puts the folders on the pool in their places, and back in
// them what stays with the image. root is another way to the system's own
// files, which the folders cover.
func mountFolders(ctx context.Context, sys *system.Backend, data, root string) error {
	for _, f := range folders {
		if err := mkdirAll(ctx, sys.Files, f.Path); err != nil {
			return err
		}
		if err := bind(ctx, sys, path.Join(data, f.name()), f.Path); err != nil {
			return err
		}
	}
	for _, p := range imageFolders {
		// A package installed while the server runs may be the first to
		// need one, and what it notes there has to go with it.
		for _, dir := range []string{path.Join(root, p), p} {
			if err := mkdirAll(ctx, sys.Files, dir); err != nil {
				return err
			}
		}
		if err := bind(ctx, sys, path.Join(root, p), p); err != nil {
			return err
		}
	}
	states, err := sys.Files.ReadFile(ctx, path.Join(root, extendedStates), 16<<20)
	if errors.Is(err, system.ErrNotFound) {
		if err := sys.Files.Remove(ctx, extendedStates); err != nil && !errors.Is(err, system.ErrNotFound) {
			return err
		}
		return nil
	}
	if err != nil {
		return err
	}
	return sys.Files.WriteFile(ctx, extendedStates, states, 0o644, system.Owner{})
}
