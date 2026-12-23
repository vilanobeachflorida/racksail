//go:build linux

package linux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// pathFlags open what a pin mounts by itself: the last name isn't
// followed, so a link there opens as the link, which is refused.
const pathFlags = unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC

// maxStacked bounds the mounts unmounted from one pin.
const maxStacked = 64

// source opens what rel names below root: root as usual, the directories
// below it one at a time without following links, and the last name
// itself. The caller closes the descriptor.
func (p *pins) source(root, rel string) (int, unix.Stat_t, error) {
	var st unix.Stat_t
	clean, err := system.CleanTreeName(rel)
	if err != nil {
		return -1, st, err
	}
	parts, err := nameParts(clean)
	if err != nil {
		return -1, st, err
	}
	if len(parts) == 0 {
		return -1, st, fmt.Errorf("%s itself isn't pinned: %w", root, system.ErrInvalid)
	}
	dir, err := p.h.openBelow(root, strings.Join(parts[:len(parts)-1], "/"))
	if err != nil {
		return -1, st, err
	}
	defer dir.close()
	last, full := parts[len(parts)-1], path.Join(root, rel)
	fd, err := unix.Openat(dir.fd, last, pathFlags, 0)
	if err != nil {
		return -1, st, mapErr("open", full, err)
	}
	if err := unix.Fstat(fd, &st); err != nil {
		unix.Close(fd)
		return -1, st, mapErr("stat", full, err)
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		unix.Close(fd)
		return -1, st, fmt.Errorf("%s is a symbolic link, which isn't followed here: %w", full, system.ErrInvalid)
	}
	return fd, st, nil
}

// unmountAll unmounts every mount stacked on p.
func unmountAll(p string) error {
	for range maxStacked {
		err := unix.Unmount(p, unix.MNT_DETACH|unix.UMOUNT_NOFOLLOW)
		switch {
		case errors.Is(err, unix.EINVAL), errors.Is(err, unix.ENOENT):
			return nil
		case err != nil:
			return err
		}
	}
	return fmt.Errorf("%s has more than %d mounts on it: %w", p, maxStacked, system.ErrInvalid)
}

// place makes target ready for a pin: the directories on the way, which
// only root may enter, and target, a directory for a directory and an
// empty file for anything else. A pin of the same kind already there stays
// mounted, for the new one to cover: taken away first, it would leave for a
// moment an empty directory that an engine starting the container would
// mount instead.
func (p *pins) place(target string, dir bool) error {
	base := p.h.path(system.PinsDir)
	if err := unix.Mkdir(base, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
		return mapErr("mkdir", system.PinsDir, err)
	}
	fd, err := unix.Open(base, dirFlags, 0)
	if err != nil {
		return componentError(unix.AT_FDCWD, base, system.PinsDir, err)
	}
	defer func() { unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return mapErr("stat", system.PinsDir, err)
	}
	if st.Uid != 0 {
		return fmt.Errorf("%s doesn't belong to root: %w", system.PinsDir, system.ErrInvalid)
	}
	if err := unix.Fchmod(fd, 0o700); err != nil {
		return mapErr("chmod", system.PinsDir, err)
	}
	parts := strings.Split(strings.TrimPrefix(target, system.PinsDir+"/"), "/")
	where := system.PinsDir
	for _, part := range parts[:len(parts)-1] {
		where = path.Join(where, part)
		if err := unix.Mkdirat(fd, part, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
			return mapErr("mkdir", where, err)
		}
		next, err := unix.Openat(fd, part, dirFlags, 0)
		if err != nil {
			return componentError(fd, part, where, err)
		}
		unix.Close(fd)
		fd = next
	}
	last := parts[len(parts)-1]
	err = unix.Fstatat(fd, last, &st, unix.AT_SYMLINK_NOFOLLOW)
	kind := st.Mode & unix.S_IFMT
	switch {
	case errors.Is(err, unix.ENOENT):
	case err != nil:
		return mapErr("stat", target, err)
	case dir && kind == unix.S_IFDIR, !dir && kind != unix.S_IFDIR && kind != unix.S_IFLNK:
		// An older version's pin would have the new one mounted over what it
		// was made from too. Where nothing is mounted there is nothing to do.
		err := unix.Mount("", p.h.path(target), "", unix.MS_SLAVE|unix.MS_REC, "")
		if err != nil && !errors.Is(err, unix.EINVAL) {
			return mapErr("pin", target, err)
		}
		return nil
	default:
		// The pin held something else before, a directory in place of a
		// file or the other way round, which the new one can't cover.
		if err := unmountAll(p.h.path(target)); err != nil {
			return mapErr("unmount", target, err)
		}
		if err := unix.Fstatat(fd, last, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return mapErr("stat", target, err)
		}
		flags := 0
		if st.Mode&unix.S_IFMT == unix.S_IFDIR {
			flags = unix.AT_REMOVEDIR
		}
		if err := unix.Unlinkat(fd, last, flags); err != nil {
			return mapErr("remove", target, err)
		}
	}
	if dir {
		return mapErr("mkdir", target, unix.Mkdirat(fd, last, 0o700))
	}
	f, err := unix.Openat(fd, last, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return mapErr("create", target, err)
	}
	return unix.Close(f)
}

// discard removes target unless something is mounted on it, so that a pin
// that couldn't be made leaves no empty directory for an engine to mount.
func (p *pins) discard(target string) {
	var base, st unix.Stat_t
	real := p.h.path(target)
	if unix.Lstat(p.h.path(system.PinsDir), &base) != nil || unix.Lstat(real, &st) != nil || st.Dev != base.Dev {
		return
	}
	if st.Mode&unix.S_IFMT == unix.S_IFDIR {
		_ = unix.Rmdir(real)
		return
	}
	_ = unix.Unlink(real)
}

func (p *pins) Pin(ctx context.Context, root, rel, target string, readOnly bool) error {
	if err := system.CheckPinTarget(target); err != nil {
		return err
	}
	src, st, err := p.source(root, rel)
	if err != nil {
		return err
	}
	defer unix.Close(src)
	// The copy is made detached and made read-only before it is attached,
	// so the pin is never writable for a moment when it shouldn't be, and
	// before target is touched, so that what fails here leaves it as it was.
	// It only follows what is mounted below what it was made from: the
	// other way round, a pin that covers it would be mounted there too.
	tree, err := unix.OpenTree(src, "", unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_EMPTY_PATH|unix.AT_RECURSIVE)
	if err != nil {
		return mapErr("pin", target, err)
	}
	defer unix.Close(tree)
	attr := &unix.MountAttr{Propagation: unix.MS_SLAVE}
	if readOnly {
		attr.Attr_set = unix.MOUNT_ATTR_RDONLY
	}
	if err := unix.MountSetattr(tree, "", unix.AT_EMPTY_PATH|unix.AT_RECURSIVE, attr); err != nil {
		return mapErr("pin", target, err)
	}
	if err := p.place(target, st.Mode&unix.S_IFMT == unix.S_IFDIR); err != nil {
		p.discard(target)
		return err
	}
	if err := unix.MoveMount(tree, "", unix.AT_FDCWD, p.h.path(target), unix.MOVE_MOUNT_F_EMPTY_PATH); err != nil {
		p.discard(target)
		return mapErr("pin", target, err)
	}
	return nil
}

func (p *pins) Pinned(ctx context.Context, root, rel, target string, readOnly bool) (bool, error) {
	if err := system.CheckPinTarget(target); err != nil {
		return false, err
	}
	src, want, err := p.source(root, rel)
	if err != nil {
		return false, err
	}
	defer unix.Close(src)
	var have unix.Stat_t
	if err := unix.Lstat(p.h.path(target), &have); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return false, nil
		}
		return false, mapErr("stat", target, err)
	}
	if want.Dev != have.Dev || want.Ino != have.Ino {
		return false, nil
	}
	ro, err := mountedReadOnly(p.h.path(target))
	if err != nil || readOnly {
		return ro, err
	}
	// A pin stays read-only as what it was made from was mounted then, such
	// as a pool that was made writable since.
	var st unix.Statfs_t
	if err := unix.Fstatfs(src, &st); err != nil {
		return false, mapErr("statfs", path.Join(root, rel), err)
	}
	return ro == (st.Flags&unix.ST_RDONLY != 0), nil
}

func (p *pins) Unpin(ctx context.Context, target string) error {
	if err := system.CheckPinTarget(target); err != nil {
		return err
	}
	var base unix.Stat_t
	if err := unix.Lstat(p.h.path(system.PinsDir), &base); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return mapErr("stat", system.PinsDir, err)
	}
	return p.unpin(p.h.path(target), target, base.Dev)
}

// unpin unmounts what is mounted on p, then removes p and, for a
// directory, what is in it the same way. Only what lies on the pins' own
// file system again is looked into or removed, so nothing a pin mounted
// is ever touched.
func (p *pins) unpin(real, shown string, dev uint64) error {
	if err := unmountAll(real); err != nil {
		return mapErr("unmount", shown, err)
	}
	var st unix.Stat_t
	if err := unix.Lstat(real, &st); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return mapErr("stat", shown, err)
	}
	if st.Dev != dev {
		return fmt.Errorf("%s is still mounted: %w", shown, system.ErrInvalid)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return mapErr("remove", shown, unix.Unlink(real))
	}
	entries, err := os.ReadDir(real)
	if err != nil {
		return mapErr("read", shown, err)
	}
	for _, e := range entries {
		if err := p.unpin(filepath.Join(real, e.Name()), path.Join(shown, e.Name()), dev); err != nil {
			return err
		}
	}
	return mapErr("remove", shown, unix.Rmdir(real))
}
