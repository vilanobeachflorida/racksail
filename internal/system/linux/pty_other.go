//go:build !linux

package linux

import (
	"fmt"
	"os"
	"runtime"
	"syscall"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Pseudo-terminals are only started on Linux; elsewhere the adapters are
// only built for their tests.

func openPTY() (ptm, pts *os.File, err error) {
	return nil, nil, fmt.Errorf("pseudo-terminals on %s: %w", runtime.GOOS, system.ErrInvalid)
}

func setWinsize(ptm *os.File, cols, rows int) error {
	return fmt.Errorf("pseudo-terminals on %s: %w", runtime.GOOS, system.ErrInvalid)
}

func ptyProcAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }

func isHangup(err error) bool { return false }
