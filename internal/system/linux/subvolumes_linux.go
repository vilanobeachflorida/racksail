package linux

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// kernelSubvolumes asks with the calls Btrfs has for it.
type kernelSubvolumes struct{}

func (kernelSubvolumes) at(dir *fdDir) (system.Subvolume, bool, error) {
	var st unix.Stat_t
	if err := unix.Fstat(dir.fd, &st); err != nil {
		return system.Subvolume{}, false, err
	}
	if st.Ino != firstID {
		return system.Subvolume{}, false, nil
	}
	// BTRFS_IOC_GET_SUBVOL_INFO
	var info subvolumeInfo
	err := askBtrfs(dir.fd, ioRead, 60, &info)
	if errors.Is(err, unix.ENOTTY) || errors.Is(err, unix.ENOENT) {
		// Another filesystem has a directory with that number too, and a
		// subvolume that was deleted is in no other.
		return system.Subvolume{}, false, nil
	}
	return info.subvolume(), err == nil, err
}

func (kernelSubvolumes) all(dir *fdDir) ([]nestedSubvolume, error) {
	return readSubvolumes(func(args *treeSearch) error {
		return askBtrfs(dir.fd, ioRead|ioWrite, 17, args) // BTRFS_IOC_TREE_SEARCH
	}, func(args *dirLookup) error {
		return askBtrfs(dir.fd, ioRead|ioWrite, 18, args) // BTRFS_IOC_INO_LOOKUP
	})
}

// Whether the kernel writes what a call is given, reads it, or both.
const (
	ioWrite = 1 << 30
	ioRead  = 2 << 30
)

// askBtrfs makes one of the calls Btrfs has for an open file.
func askBtrfs[T any](fd int, how, number uintptr, what *T) error {
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), btrfsCall[T](how, number), uintptr(unsafe.Pointer(what))); errno != 0 {
		return errno
	}
	return nil
}

// btrfsCall is the number of a call, which the size of what it is given is part
// of.
func btrfsCall[T any](how, number uintptr) uintptr {
	var what T
	return how | unsafe.Sizeof(what)<<16 | 0x94<<8 | number
}
