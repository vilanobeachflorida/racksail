//go:build linux

package linux

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// openPTY opens a new pseudo-terminal: its controlling side, which the
// runtime's poller reads so closing it stops a read, and the terminal
// side, opened through the controlling side rather than by a path under
// /dev/pts that could be another's.
func openPTY() (ptm, pts *os.File, err error) {
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		unix.Close(fd)
		return nil, nil, err
	}
	peer, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.TIOCGPTPEER, uintptr(unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC))
	if errno != 0 {
		unix.Close(fd)
		return nil, nil, errno
	}
	return os.NewFile(uintptr(fd), "/dev/ptmx"), os.NewFile(peer, "pts"), nil
}

// setWinsize tells the terminal its size.
func setWinsize(ptm *os.File, cols, rows int) error {
	raw, err := ptm.SyscallConn()
	if err != nil {
		return err
	}
	ws := &unix.Winsize{Col: uint16(max(1, min(cols, 1000))), Row: uint16(max(1, min(rows, 1000)))}
	var ioctlErr error
	if err := raw.Control(func(fd uintptr) { ioctlErr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, ws) }); err != nil {
		return err
	}
	return ioctlErr
}

// ptyProcAttr starts the program in a session of its own whose
// controlling terminal is its standard input.
func ptyProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
}

// isHangup reports whether a read failed because the terminal side was
// closed, which Linux reports as EIO.
func isHangup(err error) bool { return errors.Is(err, unix.EIO) }
