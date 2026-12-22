//go:build linux

package mailauth

import (
	"net"

	"golang.org/x/sys/unix"
)

// peerUID is the user of the process at the other end of a Unix socket, as
// the kernel recorded it when that process connected.
func peerUID(c net.Conn) (uint32, error) {
	var uid uint32
	err := controlSocket(c, func(fd int) error {
		cred, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
		if err == nil {
			uid = cred.Uid
		}
		return err
	})
	return uid, err
}
