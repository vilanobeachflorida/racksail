package storage

import (
	"context"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// installZFS returns the steps that set ZFS up the first time a pool needs
// it, once an admin allowed ZFS. A server that runs from a USB stick builds
// ZFS into the image on its stick as it installs the packages. One that was
// installed to a disk turns Debian's contrib on for ZFS alone, installs the
// headers of its kernels and of every kernel update, installs the packages,
// which compiles the ZFS module for the kernel, and loads the module. Each
// step does nothing once it is done, so they are planned every time; the
// last one compiles the module for a kernel that came without it.
func (m *Module) installZFS(ctx context.Context, req reconcile.Request) ([]agent.Step, error) {
	install, err := m.install(ctx, req.Read, "zfs")
	if err != nil {
		return nil, ErrZFSOptIn.Wrap(err)
	}
	if req.Facts.Stick != nil {
		return install, nil
	}
	for i := range install {
		if install[i].Op == agent.InstallPackages.Name() {
			install[i].Title = "Install OpenZFS, which compiles its kernel module and takes a few minutes"
		}
	}
	return slices.Concat(
		[]agent.Step{
			agent.EnsureZFSSource.Titled("Turn on Debian's contrib for ZFS", agent.Empty{}),
			agent.InstallKernelHeaders.Titled("Install the kernel headers ZFS is compiled against", agent.Empty{}),
		},
		install,
		[]agent.Step{agent.EnsureZFSModule.Titled("Load the ZFS module", agent.Empty{})},
	), nil
}

// unseenZPools are the ZFS pools on the disks of a server that has no ZFS
// running yet, as the disks name them. A server gets ZFS with the first
// pool that needs it, which may be one it has to take in, such as one an
// Unraid or TrueNAS server made, or the one with its own data on a new
// stick. How such a pool keeps its data and whether all of it is here
// shows once ZFS runs.
func unseenZPools(disks []system.Disk) []system.ZPool {
	var out []system.ZPool
	for _, d := range disks {
		// ZFS puts partitions on a disk it gets whole, and some versions of
		// blkid then say the same of the disk.
		for _, p := range append([]system.Partition{{FSType: d.FSType, Label: d.Label, UUID: d.UUID}}, d.Partitions...) {
			if p.FSType != "zfs_member" || d.ByID == "" || !system.ValidZPoolName(p.Label) {
				continue
			}
			i := slices.IndexFunc(out, func(z system.ZPool) bool { return z.GUID == p.UUID })
			if i < 0 {
				i, out = len(out), append(out, system.ZPool{Name: p.Label, GUID: p.UUID, Vdevs: []system.ZVdev{{}}})
			}
			group := &out[i].Vdevs[0]
			if !slices.ContainsFunc(group.Devices, func(dev system.ZDevice) bool { return dev.Path == d.ByID }) {
				group.Devices = append(group.Devices, system.ZDevice{Path: d.ByID})
			}
		}
	}
	return out
}
