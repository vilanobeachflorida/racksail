//go:build !linux

package linux

import "golang.org/x/sys/unix"

// noAttr is what reading an extended attribute that isn't there gives.
const noAttr = unix.ENOATTR

// Files have no capabilities elsewhere, and copy-on-write isn't turned off.
func dropCapabilities(fd, uid, gid int) error { return nil }

func noCOW(fd int) bool { return false }

func flush(fd int) error { return unix.Sync() }
