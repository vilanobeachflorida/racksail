//go:build !linux

package linux

import (
	"context"
	"net"

	"golang.org/x/sys/unix"
)

// dialOwnSocket checks a socket file is a socket of uid, not a link, and
// connects to it. Only Linux connects through the file it checked; other
// systems run the tests.
func dialOwnSocket(ctx context.Context, p string, uid int) (net.Conn, error) {
	var st unix.Stat_t
	if err := unix.Lstat(p, &st); err != nil {
		return nil, err
	}
	if uint32(st.Mode)&unix.S_IFMT != unix.S_IFSOCK || int(st.Uid) != uid {
		return nil, errNotOwnSocket
	}
	d := net.Dialer{Timeout: fastCGIDialTimeout}
	return d.DialContext(ctx, "unix", p)
}
