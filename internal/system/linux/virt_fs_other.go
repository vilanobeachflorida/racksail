//go:build !linux

package linux

import (
	"fmt"
	"runtime"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// fsMagic is only needed on Linux; elsewhere the adapters are only built
// for their tests, whose storage pools use the dir driver.
func fsMagic(p string) (int64, error) {
	return 0, fmt.Errorf("filesystem types on %s: %w", runtime.GOOS, system.ErrInvalid)
}
