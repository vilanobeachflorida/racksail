//go:build linux

package main

import (
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// discardTyped drops what was typed on a terminal and not read yet.
func discardTyped(in io.Reader) {
	f, ok := in.(*os.File)
	if !ok {
		return
	}
	raw, err := f.SyscallConn()
	if err != nil {
		return
	}
	// Anything but a terminal refuses, having nothing typed to drop.
	_ = raw.Control(func(fd uintptr) { _ = unix.IoctlSetInt(int(fd), unix.TCFLSH, unix.TCIFLUSH) })
}
