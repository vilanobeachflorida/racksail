package capabilities

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Storage is storage.pools: volumes in the server's pools, Btrfs
// subvolumes or ZFS datasets with their own quotas and settings, for
// shares, apps, VMs and backups, and the pools of disks moved in from
// another server, for migrations. The storage module provides it. Without
// it, consumers keep their data on the system disk under /srv/racksail.
var Storage = Define[StorageAllocation](Info{
	Name: "storage.pools", Title: "Storage pools",
	Description: "Makes volumes in the server's pools for shares, apps, VMs and backups, with their own quotas and settings, and takes in pools of disks moved in from another server.",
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
	// owner, and unmount the disks Adopt mounted for it alone. With
	// keepData the volumes' data stays on its pool, out of the owner's
	// reach, and the storage module lists it as kept. Pools Adopt made are
	// the server's, and stay.
	Release(ctx context.Context, rd store.Reader, owner store.ID, keepData bool) ([]changeset.Change, error)
	// Volumes lists the volumes made for an owner.
	Volumes(ctx context.Context, rd store.Reader, owner store.ID) ([]StorageVolume, error)
	// Adopt returns the changes that take in the disks of another server's
	// pool once they are moved into this one, such as an Unraid server's
	// array or one of its pools, which a migration's inventory describes.
	// The storage module finds the disks by their serials and mounts their
	// file systems read-only, every file where it is, and says up front
	// where (AdoptPlan.Mounts), for the migration's mounted and adopt
	// transfers. With Keep the disks become a pool of this server's, which
	// stays read-only until a person makes it writable with a typed
	// confirmation, when its parity is rebuilt; without it they are the
	// owner's to copy from until Release. Disks someone took in before are
	// used as the pool they are, which stays after Release.
	Adopt(ctx context.Context, rd store.Reader, req AdoptRequest) (AdoptPlan, error)
}

// AdoptRequest asks for the disks of another server's pool.
type AdoptRequest struct {
	// Owner is what the disks are mounted for, such as a migration.
	Owner Owner
	// Pool is the pool as the source kept it.
	Pool PoolItem
	// Name is the pool's name here when Keep makes it one; the source's
	// when empty.
	Name string
	// Keep makes the disks a pool of this server's: a parity pool, its
	// data disks keeping their file systems with mergerfs over them, for
	// an array or one XFS disk, and a Btrfs or ZFS pool for a pool that is
	// one of those.
	Keep bool
	// Key opens the LUKS containers an encrypted pool's disks keep their
	// file systems in: the bytes of the passphrase or key file the source
	// opened them with, as the pool item's key secret carries it. The
	// storage module keeps it as the pool's secret, never in its settings.
	Key []byte
}

// Validate checks the owner, the pool and the name.
func (req AdoptRequest) Validate() error {
	if err := req.Owner.Validate(); err != nil {
		return err
	}
	if req.Name != "" && !poolNamePattern.MatchString(req.Name) {
		return fmt.Errorf("the pool can't be called %q", req.Name)
	}
	return req.Pool.Validate()
}

// AdoptPlan is what Adopt answers.
type AdoptPlan struct {
	Changes []changeset.Change
	// Pool is the pool the disks become with Keep, its ID chosen up front;
	// empty without it.
	Pool StoragePool
	// Mounts are where the pool's data is mounted here, read-only, by the
	// names on the source that mounted and adopt transfers' paths start
	// with (PoolItem.Places): the pool's name for all of it, on its disk
	// itself when it has only one, and a parity pool's data disks by their
	// slots. ImportTransfer.Under resolves those paths with them.
	Mounts map[string]string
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
	// ReadOnly is true while the disks of a pool Adopt made stay as they
	// came, until a person makes it writable.
	ReadOnly bool `json:"readOnly,omitempty" doc:"Whether its disks are mounted read-only, as an adopted pool's are until a person makes it writable"`
	// DiskMounts are where a parity pool's data disks are mounted on their
	// own, each with what is on it of what Mount has from all of them.
	DiskMounts []string `json:"-"`
	// Server is the other server of a cluster the pool's disks are in; empty
	// for the panel's own.
	Server store.ID `json:"-"`
}

// Holds reports whether a directory is in the pool, and where it is in
// Mount when it is given by one of the pool's disks.
func (p StoragePool) Holds(dir string) (string, bool) {
	for _, m := range append([]string{p.Mount}, p.DiskMounts...) {
		if rest, ok := strings.CutPrefix(dir, strings.TrimSuffix(m, "/")+"/"); ok && m != "" {
			return path.Join(p.Mount, rest), true
		}
	}
	return "", false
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
	// Existing is a directory of the pool's that becomes the volume as it
	// is, data and all, instead of a new one: data an import takes in
	// place (ImportData.InPlace), such as a share on an adopted pool. The
	// volume's Path is the directory.
	Existing string
	// KeepOwner leaves the owner and permissions of an Existing directory
	// as they are, rather than giving it FileOwner and Mode, as for files
	// that go on being used by what came along with them.
	KeepOwner bool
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
	// Snapshots says how the volume takes snapshots: btrfs for a Btrfs
	// subvolume, zfs for a ZFS dataset. It is empty for a directory, which
	// takes none, such as a volume made from data in place or one on a
	// parity pool.
	Snapshots string `json:"snapshots,omitempty" enum:"btrfs,zfs" doc:"How the volume takes snapshots: as a Btrfs subvolume or a ZFS dataset; none when left out"`
	// Dataset is a ZFS volume's dataset, mounted at Path, which shows its
	// snapshots read-only in the .zfs/snapshot directory of Path.
	Dataset string `json:"dataset,omitempty" doc:"A ZFS volume's dataset, mounted at its path" example:"tank/shares/share_01j9x3k4m5n6p7q8r9s0t1u2v3/data"`
}

// ServerDataPools is what a provider of storage.pools may also offer: the
// pools a server that runs from a USB stick can keep its own data on, as an
// installed server keeps it on its system disk. Without it, such a server
// forgets everything when it stops.
type ServerDataPools interface {
	// ServerDataPools says of each of the server's pools whether its own
	// data can go there. disks are the server's, as its facts list them.
	ServerDataPools(ctx context.Context, rd store.Reader, disks []system.DiskFact) ([]ServerDataPool, error)
}

// ServerDataPool is a pool as a place for the server's own data.
type ServerDataPool struct {
	StoragePool
	// Place is the name in system.DataDisksDir of the file system the data
	// goes on: the pool's, or that of its one disk.
	Place string
	// Rotational says that the pool has hard disks, which the server's own
	// data keeps awake.
	Rotational bool
	// Refused says why the data can't go there; nil when it can.
	Refused error
}

// ExistingChecker is what a provider of storage.pools may also offer: a
// check of a directory a person chose to become a volume as it is
// (VolumeRequest.Existing), such as a folder at the top of a pool shared
// where it is. Allocate takes any directory of a pool, as a migration
// takes in the folders it found; a person's choice is held to more.
// Consumers check for it and go without the check where it is missing.
type ExistingChecker interface {
	// CheckExisting says why dir can't become a volume of the pool for
	// owner: the pool isn't mounted, dir isn't one of its directories or
	// is one of the provider's own, such as where it puts the volumes it
	// makes, or another volume is there, holds dir or lies inside it. It
	// answers nil when dir can, and leaves out owner's own volumes, as a
	// change that makes one checks it again.
	CheckExisting(ctx context.Context, rd store.Reader, pool store.ID, dir string, owner store.ID) error
}

// VolumeSnapshotter is what a provider of storage.pools may also offer:
// snapshots of the volumes it made, taken and deleted when their owner's
// module asks, for owners that keep snapshots on a schedule of their own,
// as shares do for Windows' previous versions. Consumers check for it and
// go without those snapshots where it is missing.
type VolumeSnapshotter interface {
	// SnapshotSteps returns the agent steps that take the snapshot Take of
	// a volume made for an owner, when Take isn't empty, and delete the
	// snapshots named in Delete. Taking one that is there already, or
	// deleting one that is gone, does nothing. It refuses a volume that
	// takes no snapshots (StorageVolume.Snapshots) and one on a pool that
	// is read-only.
	SnapshotSteps(ctx context.Context, rd store.Reader, req VolumeSnapshotRequest) ([]agent.Step, error)
}

// VolumeSnapshotRequest asks for snapshots of a volume to be taken or
// deleted.
type VolumeSnapshotRequest struct {
	// Owner and Name are the volume's, as Allocate was asked for it.
	Owner store.ID
	Name  string
	// Take names the snapshot to take, and Delete those to delete.
	Take   string
	Delete []string
}

// maxSnapshotDeletes bounds how many snapshots one request deletes.
const maxSnapshotDeletes = 1000

// Validate checks the volume and the snapshots' names, which ZFS and the
// storage module's Btrfs snapshots both take.
func (req VolumeSnapshotRequest) Validate() error {
	switch {
	case !req.Owner.Valid():
		return fmt.Errorf("the volume's owner %q isn't a resource's ID", req.Owner)
	case req.Name == "":
		return fmt.Errorf("name the volume of %s to snapshot", req.Owner)
	case req.Take == "" && len(req.Delete) == 0:
		return fmt.Errorf("name a snapshot of %s to take or delete", req.Owner)
	case len(req.Delete) > maxSnapshotDeletes:
		return fmt.Errorf("delete at most %d snapshots at once", maxSnapshotDeletes)
	case req.Take != "" && !system.ValidZSnapshot(req.Take):
		return fmt.Errorf("a snapshot can't be called %q", req.Take)
	}
	for _, name := range req.Delete {
		if !system.ValidZSnapshot(name) {
			return fmt.Errorf("a snapshot can't be called %q", name)
		}
	}
	return nil
}
