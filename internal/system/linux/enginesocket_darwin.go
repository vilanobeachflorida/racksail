//go:build darwin

package linux

import (
	"fmt"
	"net"
	"path"

	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// socketAddress is the socket's path: macOS has no /proc to reach it
// through the directory held open, and the adapters are built there only
// for their tests.
func socketAddress(h *host, dir *fdDir, name string) string {
	return h.path(path.Join(dir.path, name))
}

// peerUID is the user the process listening at the other end of a Unix
// socket runs as, as the kernel tells it (LOCAL_PEERCRED).
func peerUID(conn net.Conn) (int, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return -1, fmt.Errorf("%s isn't a Unix socket: %w", conn.RemoteAddr(), system.ErrInvalid)
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return -1, err
	}
	var cred *unix.Xucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil {
		return -1, err
	}
	if credErr != nil {
		return -1, fmt.Errorf("asking who listens on %s: %w", conn.RemoteAddr(), credErr)
	}
	return int(cred.Uid), nil
}
