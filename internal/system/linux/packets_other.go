//go:build !linux

package linux

import (
	"fmt"
	"runtime"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// bindToDevice is only possible on Linux; elsewhere the adapters are only
// built for their tests, which send without naming an interface.
func bindToDevice(uintptr, string) error {
	return fmt.Errorf("binding a socket to an interface on %s: %w", runtime.GOOS, system.ErrInvalid)
}
