//go:build linux

package linux

import (
	"errors"

	"golang.org/x/sys/unix"
)

// bindDir mounts the directory open as srcFD on target. The mount is made
// detached, given its flags and only then attached, so it is never
// writable, nor lets set-ID programs or devices work, for a moment; and the
// directory is the one that was opened, whatever happened to its path since.
// Mounts below it aren't carried along.
func bindDir(srcFD int, target string, readOnly bool) error {
	tree, err := unix.OpenTree(srcFD, "", unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_EMPTY_PATH)
	if err != nil {
		return err
	}
	defer unix.Close(tree)
	attr := &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_NOSUID | unix.MOUNT_ATTR_NODEV | unix.MOUNT_ATTR_NOEXEC}
	if readOnly {
		attr.Attr_set |= unix.MOUNT_ATTR_RDONLY
	}
	if err := unix.MountSetattr(tree, "", unix.AT_EMPTY_PATH, attr); err != nil {
		return err
	}
	return unix.MoveMount(tree, "", unix.AT_FDCWD, target, unix.MOVE_MOUNT_F_EMPTY_PATH)
}

// unbindDir unmounts what is mounted on target, leaving it be when nothing
// is.
func unbindDir(target string) error {
	err := unix.Unmount(target, unix.MNT_DETACH|unix.UMOUNT_NOFOLLOW)
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOENT) {
		return nil
	}
	return err
}

// mountedReadOnly reports whether the mount p is on is read-only.
func mountedReadOnly(p string) (bool, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(p, &st); err != nil {
		return false, err
	}
	return st.Flags&unix.ST_RDONLY != 0, nil
}
