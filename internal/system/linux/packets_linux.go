//go:build linux

package linux

import "syscall"

// bindToDevice keeps a socket's packets on one interface.
func bindToDevice(fd uintptr, iface string) error {
	return syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, iface)
}
