//go:build linux

package linux

import (
	"fmt"
	"net"
	"strconv"

	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// socketAddress is where to connect to a socket in a directory held open:
// through the directory itself, so none of the directories checked on the
// way to it can be swapped before the connection is made.
func socketAddress(_ *host, dir *fdDir, name string) string {
	return "/proc/self/fd/" + strconv.Itoa(dir.fd) + "/" + name
}

// peerUID is the user the process listening at the other end of a Unix
// socket runs as, which the kernel recorded when it began to listen
// (SO_PEERCRED).
func peerUID(conn net.Conn) (int, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return -1, fmt.Errorf("%s isn't a Unix socket: %w", conn.RemoteAddr(), system.ErrInvalid)
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return -1, err
	}
	var cred *unix.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return -1, err
	}
	if credErr != nil {
		return -1, fmt.Errorf("asking who listens on %s: %w", conn.RemoteAddr(), credErr)
	}
	return int(cred.Uid), nil
}
