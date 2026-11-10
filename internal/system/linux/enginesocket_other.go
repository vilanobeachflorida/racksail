//go:build !linux && !darwin

package linux

import (
	"fmt"
	"net"
	"path"
	"runtime"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// socketAddress is the socket's path; the adapters are built here only for
// their tests.
func socketAddress(h *host, dir *fdDir, name string) string {
	return h.path(path.Join(dir.path, name))
}

// peerUID can't tell who listens on a socket here, so no engine is
// trusted.
func peerUID(conn net.Conn) (int, error) {
	return -1, fmt.Errorf("who listens on %s can't be told on %s: %w", conn.RemoteAddr(), runtime.GOOS, system.ErrInvalid)
}
