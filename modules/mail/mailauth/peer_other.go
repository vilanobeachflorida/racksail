//go:build !linux && !darwin

package mailauth

import (
	"errors"
	"net"
)

// peerUID can't tell who connected on this system.
func peerUID(net.Conn) (uint32, error) {
	return 0, errors.New("this system doesn't say who is at the other end of a Unix socket")
}
