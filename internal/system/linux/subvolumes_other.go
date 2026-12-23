//go:build !linux

package linux

import "github.com/vilanobeachflorida/racksail/internal/system"

// kernelSubvolumes is only needed on Linux; elsewhere the adapters are only
// built for their tests, which say themselves where subvolumes are.
type kernelSubvolumes struct{}

func (kernelSubvolumes) at(*fdDir) (system.Subvolume, bool, error) {
	return system.Subvolume{}, false, nil
}

func (kernelSubvolumes) all(*fdDir) ([]nestedSubvolume, error) { return nil, nil }
