//go:build !linux

package linux

import (
	"context"
	"fmt"
	"runtime"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Pins are mounts, which are only made on Linux; elsewhere the adapters are
// only built for their tests, which leave them out.

func (p *pins) Pin(ctx context.Context, root, rel, target string, readOnly bool) error {
	return fmt.Errorf("pins on %s: %w", runtime.GOOS, system.ErrInvalid)
}

func (p *pins) Pinned(ctx context.Context, root, rel, target string, readOnly bool) (bool, error) {
	return false, fmt.Errorf("pins on %s: %w", runtime.GOOS, system.ErrInvalid)
}

func (p *pins) Unpin(ctx context.Context, target string) error {
	return fmt.Errorf("pins on %s: %w", runtime.GOOS, system.ErrInvalid)
}
