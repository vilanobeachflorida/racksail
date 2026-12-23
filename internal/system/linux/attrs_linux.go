package linux

import (
	"errors"

	"golang.org/x/sys/unix"
)

// noAttr is what reading an extended attribute that isn't there gives.
const noAttr = unix.ENODATA

// dropCapabilities takes from an open file, which uid and gid own, what it
// lets whoever runs it do beyond their own rights. Linux does that when a
// file is given to its owner once more, while removing the attribute takes a
// right the agent may not have.
func dropCapabilities(fd, uid, gid int) error {
	_, err := unix.Fgetxattr(fd, "security.capability", nil)
	if errors.Is(err, unix.ENODATA) || errors.Is(err, unix.ENOTSUP) {
		return nil
	}
	if err != nil {
		return err
	}
	return unix.Fchown(fd, uid, gid)
}

// noCOWFlag is FS_NOCOW_FL, which Btrfs gives what is made in a directory
// that has it.
const noCOWFlag = 0x00800000

// noCOW reports whether copy-on-write is off for an open file, or for what is
// made in an open directory.
func noCOW(fd int) bool {
	flags, err := unix.IoctlGetUint32(fd, unix.FS_IOC_GETFLAGS)
	return err == nil && flags&noCOWFlag != 0
}

// flush writes out what the filesystem an open directory is on holds. Linux
// doesn't pass that on to a filesystem that runs as a program, such as
// mergerfs, whose files are on others, so all of them are written out then.
func flush(fd int) error {
	var st unix.Statfs_t
	if err := unix.Fstatfs(fd, &st); err != nil {
		return err
	}
	if st.Type == unix.FUSE_SUPER_MAGIC {
		unix.Sync()
		return nil
	}
	return unix.Syncfs(fd)
}
