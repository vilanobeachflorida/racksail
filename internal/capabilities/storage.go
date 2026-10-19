package capabilities

import (
	"context"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Storage is storage.pools: volumes in the server's pools, Btrfs
// subvolumes or ZFS datasets with their own quotas and settings, for
// shares, apps, VMs and backups. The storage module provides it. Without
// it, consumers keep their data on the system disk under /srv/racksail.
var Storage = Define[StorageAllocation](Info{
	Name: "storage.pools", Title: "Storage pools",
	Description: "Makes volumes in the server's pools for shares, apps, VMs and backups, with their own quotas and settings.",
})

// StorageAllocation makes volumes for the resources that keep data.
type StorageAllocation interface {
	// Pools lists the pools volumes can be made in, with their free space.
	Pools(ctx context.Context, rd store.Reader) ([]StoragePool, error)
	// Allocate returns the changes that make a volume for an owner, or that
	// change one made before with the same owner and name, such as its
	// quota. The volume's path is known up front, so the owner's spec can
	// use it in the same change set.
	Allocate(ctx context.Context, rd store.Reader, req VolumeRequest) (VolumePlan, error)
	// Release returns the changes that remove the volumes made for an
	// owner. With keepData the volumes' data stays on its pool, out of the
	// owner's reach, and the storage module lists it as kept.
	Release(ctx context.Context, rd store.Reader, owner store.ID, keepData bool) ([]changeset.Change, error)
	// Volumes lists the volumes made for an owner.
	Volumes(ctx context.Context, rd store.Reader, owner store.ID) ([]StorageVolume, error)
}

// StoragePool is a pool volumes can be made in.
type StoragePool struct {
	ID   store.ID `json:"id" doc:"The pool's resource"`
	Name string   `json:"name" doc:"The pool's name" example:"tank"`
	// Type is btrfs, zfs, mdadm or parity.
	Type string `json:"type" enum:"btrfs,zfs,mdadm,parity" doc:"How the pool keeps its data"`
	// Mount is where it is mounted, under /mnt/racksail.
	Mount     string `json:"mount" doc:"Where the pool is mounted"`
	SizeBytes int64  `json:"sizeBytes" doc:"The pool's usable size, in bytes"`
	FreeBytes int64  `json:"freeBytes" doc:"The space left in it, in bytes"`
	// Default is the pool volumes go in when a request names none.
	Default bool `json:"default,omitempty" doc:"Whether volumes go in it when no pool is chosen"`
	// Snapshots and Quotas say what its volumes support.
	Snapshots bool `json:"snapshots" doc:"Whether its volumes can be snapshotted"`
	Quotas    bool `json:"quotas" doc:"Whether its volumes can have quotas"`
	// Healthy is false while the pool is degraded, scrubbing found errors
	// or a disk is failing.
	Healthy bool `json:"healthy" doc:"Whether the pool and its disks are healthy"`
}

// VolumePurpose says what a volume holds, which picks its place in the
// pool and its defaults: VM disks and databases go without copy-on-write.
type VolumePurpose string

// Volume purposes.
const (
	VolumeShare  VolumePurpose = "share"
	VolumeApp    VolumePurpose = "app"
	VolumeVM     VolumePurpose = "vm"
	VolumeBackup VolumePurpose = "backup"
)

// VolumeRequest asks for a volume.
type VolumeRequest struct {
	Owner Owner
	// Name tells the owner's volumes apart, such as "data" or "config".
	Name    string
	Purpose VolumePurpose
	// Pool is the pool to make it in; the default pool when empty.
	Pool store.ID
	// QuotaBytes caps the volume; zero leaves it without a quota.
	QuotaBytes int64
	// NoCopyOnWrite turns copy-on-write off, for disk images and database
	// files; the purpose's default otherwise.
	NoCopyOnWrite bool
	// Compression is zstd, lzo or none; the pool's own when empty.
	Compression string
	// FileOwner and Mode are the volume's root directory's, so the owner's
	// processes can write to it.
	FileOwner system.Owner
	Mode      uint32
}

// VolumePlan is what Allocate answers.
type VolumePlan struct {
	Changes []changeset.Change
	Volume  StorageVolume
}

// StorageVolume is a volume made for an owner.
type StorageVolume struct {
	ID    store.ID `json:"id" doc:"The volume's resource"`
	Owner store.ID `json:"owner" doc:"The resource it was made for"`
	Name  string   `json:"name" doc:"What the owner calls it"`
	Pool  store.ID `json:"pool" doc:"The pool it is in"`
	// Path is where the volume is on the server, which the owner's units
	// and bind mounts use.
	Path       string `json:"path" doc:"Where the volume is on the server" example:"/mnt/racksail/tank/apps/app_01j9x3k4m5n6p7q8r9s0t1u2v3/data"`
	QuotaBytes int64  `json:"quotaBytes,omitempty" doc:"Its quota in bytes; none when left out"`
	UsedBytes  int64  `json:"usedBytes" doc:"What its data takes, in bytes"`
}
