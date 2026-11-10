//go:build !linux

package linux

import (
	"fmt"
	"runtime"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Bind mounts are only made on Linux; elsewhere the adapters are only built
// for their tests, which leave them out.

func bindDir(srcFD int, target string, readOnly bool) error {
	return fmt.Errorf("bind mounts on %s: %w", runtime.GOOS, system.ErrInvalid)
}

func unbindDir(target string) error {
	return fmt.Errorf("bind mounts on %s: %w", runtime.GOOS, system.ErrInvalid)
}

func mountedReadOnly(p string) (bool, error) {
	return false, fmt.Errorf("mount flags on %s: %w", runtime.GOOS, system.ErrInvalid)
}
