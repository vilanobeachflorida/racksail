//go:build linux

package linux

import (
	"context"
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

// dialOwnSocket opens a socket file without following a link, checks it
// is a socket of uid, and connects to it through the open file, so nothing
// swapped in after the check is reached.
func dialOwnSocket(ctx context.Context, p string, uid int) (net.Conn, error) {
	fd, err := unix.Open(p, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFSOCK || int(st.Uid) != uid {
		return nil, errNotOwnSocket
	}
	d := net.Dialer{Timeout: fastCGIDialTimeout}
	return d.DialContext(ctx, "unix", fmt.Sprintf("/proc/self/fd/%d", fd))
}
