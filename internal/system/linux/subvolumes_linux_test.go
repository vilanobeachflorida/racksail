package linux

import (
	"testing"

	"golang.org/x/sys/unix"
)

// The calls have the numbers that Linux gives them, and the kernel's structs
// their sizes, which are in the numbers.
func TestBtrfsCalls(t *testing.T) {
	for name, tc := range map[string]struct{ is, want uintptr }{
		"BTRFS_IOC_TREE_SEARCH":     {btrfsCall[treeSearch](ioRead|ioWrite, 17), 0xd0009411},
		"BTRFS_IOC_INO_LOOKUP":      {btrfsCall[dirLookup](ioRead|ioWrite, 18), 0xd0009412},
		"BTRFS_IOC_GET_SUBVOL_INFO": {btrfsCall[subvolumeInfo](ioRead, 60), 0x81f8943c},
	} {
		if tc.is != tc.want {
			t.Errorf("%s is %#x, not %#x", name, tc.is, tc.want)
		}
	}
}

// A directory that isn't the top of a subvolume is none, whatever filesystem
// it is on.
func TestNoSubvolume(t *testing.T) {
	fd, err := unix.Open(t.TempDir(), dirFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	dir := &fdDir{fd: fd, path: "/"}
	defer dir.close()
	if sv, ok, err := (kernelSubvolumes{}).at(dir); ok || err != nil {
		t.Errorf("an ordinary directory is the subvolume %+v, %v", sv, err)
	}
}
