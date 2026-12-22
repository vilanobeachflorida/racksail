package system

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Debian has ZFS's kernel module as source code, which DKMS compiles on the
// server for each kernel, against that kernel's headers, and installs among
// the kernel's modules. Installing ZFS compiles it for the kernel that runs
// and the newest one installed; a kernel installed later gets it from DKMS
// once its headers come, which the package of the headers of the kernels
// of its flavor, such as linux-headers-amd64, brings along with each.

// ZFSKernel is a kernel installed on the server.
type ZFSKernel struct {
	// Release is the kernel's, as uname -r says, such as
	// 6.12.48+deb13-amd64.
	Release string `json:"release" doc:"The kernel's release, as uname -r says"`
	Module  bool   `json:"module" doc:"Whether the ZFS module is compiled for it"`
}

// ModuleFor reports whether the ZFS module is compiled for a kernel.
func (s ZFSStatus) ModuleFor(release string) bool {
	return slices.ContainsFunc(s.Kernels, func(k ZFSKernel) bool { return k.Release == release && k.Module })
}

// NextKernel is the kernel the server starts with next: the newest one
// installed, or the one that runs when none is.
func (s ZFSStatus) NextKernel() string {
	if len(s.Kernels) == 0 {
		return s.Kernel
	}
	return s.Kernels[len(s.Kernels)-1].Release
}

// ZFSBuildLog has what the compiler said when ZFS's module failed to
// compile.
const ZFSBuildLog = "/var/log/racksail-zfs-build.log"

// ZFSModuleDir has the ZFS module DKMS compiled for a kernel.
func ZFSModuleDir(kernel string) string { return "/usr/lib/modules/" + kernel + "/updates/dkms" }

// DKMSDir has what DKMS knows of the modules it compiles, ZFS's below zfs,
// and the key it signs them with.
const DKMSDir = "/var/lib/dkms"

// kernelRelease matches a kernel's release.
var kernelRelease = lazyregexp.New(`^[0-9][A-Za-z0-9.+_~-]{0,127}$`)

// ValidKernel reports whether a name can be a kernel's release.
func ValidKernel(release string) bool { return kernelRelease.MatchString(release) }

// CompareKernels compares two kernels' releases by the numbers in them, as
// GRUB orders the kernels it starts: 6.12.57+deb13-amd64 comes after
// 6.12.48+deb13-amd64.
func CompareKernels(a, b string) int {
	notDigit := func(r rune) bool { return r < '0' || r > '9' }
	pa, pb := strings.FieldsFunc(a, notDigit), strings.FieldsFunc(b, notDigit)
	for i := range max(len(pa), len(pb)) {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return strings.Compare(a, b)
}

// KeepZFSBuildLog copies the log of DKMS's last build of ZFS's module to
// ZFSBuildLog, where it outlasts the next build, and reports whether there
// was one.
func KeepZFSBuildLog(ctx context.Context, files Files) (bool, error) {
	versions, err := files.ReadDir(ctx, DKMSDir+"/zfs")
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, v := range slices.Backward(versions) {
		in, err := files.Open(ctx, path.Join(DKMSDir, "zfs", path.Base(v.Path), "build/make.log"))
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return false, err
		}
		err = files.WriteFrom(ctx, ZFSBuildLog, in, 0o644, Owner{})
		in.Close()
		if err != nil {
			return false, fmt.Errorf("keeping what the compiler said: %w", err)
		}
		return true, nil
	}
	return false, nil
}
