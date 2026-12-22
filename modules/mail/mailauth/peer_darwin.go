//go:build darwin

package mailauth

import (
	"net"

	"golang.org/x/sys/unix"
)

// peerUID is the user of the process at the other end of a Unix socket, as
// the kernel recorded it when that process connected. Racksail's servers
// run Linux; this is for development and tests on a Mac.
func peerUID(c net.Conn) (uint32, error) {
	var uid uint32
	err := controlSocket(c, func(fd int) error {
		cred, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		if err == nil {
			uid = cred.Uid
		}
		return err
	})
	return uid, err
}
