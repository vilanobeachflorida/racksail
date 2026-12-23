package system

import (
	"context"
	"io"
	"time"
)

// Btrfs manages Btrfs filesystems, subvolumes, snapshots and quotas. Paths
// are absolute paths inside a mounted Btrfs filesystem.
type Btrfs interface {
	// Subvolumes lists the subvolumes of the filesystem mounted at mount, by
	// where they can be reached. It leaves out those that no mount shows.
	Subvolumes(ctx context.Context, mount string) ([]Subvolume, error)
	// TopLevel reports whether the filesystem is mounted at mount from its
	// top: the subvolume all the others are in, which Subvolumes leaves out.
	TopLevel(ctx context.Context, mount string) (bool, error)
	CreateSubvolume(ctx context.Context, path string) error
	DeleteSubvolume(ctx context.Context, path string) error
	// Snapshot takes a snapshot of the subvolume at source. No symbolic link
	// may be on the way there.
	Snapshot(ctx context.Context, source, dest string, readOnly bool) error
	// SetQuota limits the space a subvolume can use. A zero limit removes it.
	// Quotas are switched on for the filesystem when needed.
	SetQuota(ctx context.Context, path string, limitBytes int64) error
	Quota(ctx context.Context, path string) (QuotaUsage, error)
	Usage(ctx context.Context, mount string) (FilesystemUsage, error)
	// Send writes a send stream of snapshot to w, incremental from parent
	// when parent isn't empty.
	Send(ctx context.Context, snapshot, parent string, w io.Writer) error
	// Receive reads a send stream from r into the directory dir. Set-user-ID
	// and set-group-ID bits, device nodes, file capabilities and security
	// labels in the stream never arrive. Every other subvolume the stream
	// takes data from, such as the parent of an incremental stream, is
	// passed to allow by UUID first, and the stream is refused unless allow
	// accepts it.
	Receive(ctx context.Context, dir string, r io.Reader, allow func(uuid string) error) error
	AddDevice(ctx context.Context, mount, device string) error
	RemoveDevice(ctx context.Context, mount, device string) error
	// Balance converts the filesystem to new data and metadata profiles.
	Balance(ctx context.Context, mount string, profiles BtrfsProfiles) error
	ScrubStart(ctx context.Context, mount string) error
	ScrubStatus(ctx context.Context, mount string) (ScrubStatus, error)
	// SetNoCOW turns off copy-on-write for new files in a directory, as
	// databases need.
	SetNoCOW(ctx context.Context, path string) error
}

// Subvolume is a Btrfs subvolume or snapshot.
type Subvolume struct {
	ID         uint64 `json:"id"`
	Path       string `json:"path"`
	UUID       string `json:"uuid,omitempty"`
	ParentUUID string `json:"parentUuid,omitempty"`
	// ReceivedUUID is the UUID the subvolume had where it was sent from,
	// for a subvolume that arrived by Btrfs receive.
	ReceivedUUID string    `json:"receivedUuid,omitempty" doc:"The UUID it had where it was sent from, when it was received"`
	ReadOnly     bool      `json:"readOnly"`
	CreatedAt    time.Time `json:"createdAt,omitzero" doc:"When it was made"`
}

// QuotaUsage is the space a subvolume uses and its limit.
type QuotaUsage struct {
	ReferencedBytes int64 `json:"referencedBytes"`
	ExclusiveBytes  int64 `json:"exclusiveBytes"`
	LimitBytes      int64 `json:"limitBytes"`
}

// FilesystemUsage is the space use of a filesystem.
type FilesystemUsage struct {
	SizeBytes int64 `json:"sizeBytes"`
	UsedBytes int64 `json:"usedBytes"`
	FreeBytes int64 `json:"freeBytes"`
	BtrfsProfiles
	Devices []string `json:"devices,omitempty"`
	// MissingDevices and MissingBytes are the devices that are gone, and
	// their size, which a filesystem mounted degraded runs without.
	MissingDevices int   `json:"missingDevices,omitempty"`
	MissingBytes   int64 `json:"missingBytes,omitempty"`
	// MultipleProfiles says part of the data or metadata keeps another
	// profile than the rest, as what a filesystem wrote while it ran
	// degraded does until a balance converts it. Data and Metadata are
	// then the weaker ones.
	MultipleProfiles bool `json:"multipleProfiles,omitempty"`
}

// BtrfsProfiles are the data and metadata profiles of a Btrfs filesystem:
// single, dup, raid1, raid1c3, raid1c4 or raid10.
type BtrfsProfiles struct {
	Data     string `json:"data,omitempty" doc:"How file data is kept across the devices: single, dup, raid1, raid1c3, raid1c4 or raid10"`
	Metadata string `json:"metadata,omitempty" doc:"How the filesystem's metadata is kept across the devices"`
}

// ScrubStatus reports the progress of a scrub.
type ScrubStatus struct {
	Running        bool      `json:"running"`
	StartedAt      time.Time `json:"startedAt,omitzero"`
	BytesScrubbed  int64     `json:"bytesScrubbed"`
	Errors         int64     `json:"errors"`
	CorrectedCount int64     `json:"corrected"`
}

// Mounts manages mounted filesystems. Mounts that must survive a reboot are
// systemd .mount units written through Units.
type Mounts interface {
	List(ctx context.Context) ([]Mount, error)
	Mount(ctx context.Context, m Mount) error
	Unmount(ctx context.Context, target string) error
	// Usage reports the space of the filesystem mounted at target, of any
	// type: a disk's, a pool's or a union of them.
	Usage(ctx context.Context, target string) (FSUsage, error)
	// Unclean reports whether a filesystem wasn't unmounted cleanly, as
	// after a power cut: its journal then holds changes the next mount
	// makes, and a mount that makes none (see UntouchedOption) can miss
	// files, up to all of them.
	Unclean(ctx context.Context, device, fstype string) (bool, error)
	// Users lists the processes that keep what is mounted at target from
	// being unmounted, since they work in a directory there or have a file
	// open. Those of containers, which have mounts of their own, aren't
	// among them.
	Users(ctx context.Context, target string) ([]MountUser, error)
	// UnionOption reads an option of the mergerfs union mounted at target,
	// such as func.mkdir, as it is now. SetUnionOption changes it for as
	// long as the union stays mounted, without interrupting what uses it.
	UnionOption(ctx context.Context, target, name string) (string, error)
	SetUnionOption(ctx context.Context, target, name, value string) error
}

// MountUser is a process with something open on a mount.
type MountUser struct {
	PID int `json:"pid"`
	// Command is the program's name, as the kernel shortens it, and Unit
	// the systemd unit it runs in, if any.
	Command string `json:"command"`
	Unit    string `json:"unit,omitempty"`
	// Path is the first thing found open: a directory or file.
	Path string `json:"path"`
}

// UntouchedOption is the mount option that, with ro, keeps a mount from
// writing to the disk at all, or "" for a filesystem that needs none. Being
// read-only isn't enough: the changes a journal still holds are made all the
// same, and XFS writes to its log and superblock with every mount, however
// cleanly it was unmounted.
func UntouchedOption(fstype string) string {
	switch fstype {
	case "xfs":
		return "norecovery"
	case "ext4":
		return "noload"
	case "btrfs":
		return "rescue=nologreplay"
	}
	return ""
}

// Mount is a mounted filesystem.
type Mount struct {
	Source  string   `json:"source"`
	Target  string   `json:"target"`
	FSType  string   `json:"fsType"`
	Options []string `json:"options,omitempty"`
}

// Disks inventories and prepares block devices.
type Disks interface {
	List(ctx context.Context) ([]Disk, error)
	// Optical lists the optical drives, such as CD and DVD drives, each with
	// the filesystem of the disc in it, if any. List leaves them out, since
	// nothing is installed or kept on a disc, but the installer reads its
	// answers from one.
	Optical(ctx context.Context) ([]Disk, error)
	SMART(ctx context.Context, name string) (SMARTReport, error)
	// SelfTest starts a SMART self-test; long tests take hours.
	SelfTest(ctx context.Context, name string, long bool) error
	// Wipe removes filesystem and partition signatures from a device.
	Wipe(ctx context.Context, device string) error
	// Partition writes a new GPT partition table with the given partitions.
	Partition(ctx context.Context, disk string, parts []PartitionSpec) error
	Format(ctx context.Context, spec FormatSpec) error
}

// Disk is a whole block device.
type Disk struct {
	// Name is the kernel name, such as sda or nvme0n1.
	Name string `json:"name"`
	Path string `json:"path"`
	// ByID is a stable /dev/disk/by-id path.
	ByID        string      `json:"byId,omitempty"`
	Model       string      `json:"model,omitempty"`
	Serial      string      `json:"serial,omitempty"`
	WWN         string      `json:"wwn,omitempty"`
	SizeBytes   int64       `json:"sizeBytes"`
	Rotational  bool        `json:"rotational"`
	Transport   string      `json:"transport,omitempty" doc:"sata, nvme, usb, sas or virtio"`
	Removable   bool        `json:"removable"`
	FSType      string      `json:"fsType,omitempty"`
	Label       string      `json:"label,omitempty"`
	UUID        string      `json:"uuid,omitempty"`
	MountPoints []string    `json:"mountPoints,omitempty"`
	Partitions  []Partition `json:"partitions,omitempty"`
	// Holders are devices built on the whole disk, such as a RAID array or
	// an LVM volume, which keep it in use.
	Holders []string `json:"holders,omitempty" doc:"Devices built on the disk, such as RAID arrays, LVM volumes or encrypted volumes"`
	// System is true for the disk the running system lives on.
	System bool `json:"system"`
}

// Fact is what the machine's facts say of the disk. The facts are made from
// the inventory's disks, so a disk has the same serial in both, which is how
// a disk picked from the inventory is found again when a change is planned.
func (d Disk) Fact() DiskFact {
	return DiskFact{
		Name: d.Name, Model: d.Model, Serial: d.Serial, SizeBytes: d.SizeBytes,
		Rotational: d.Rotational, Removable: d.Removable, Transport: d.Transport, ByID: d.ByID,
	}
}

// Partition is a partition of a disk.
type Partition struct {
	Name        string   `json:"name"`
	Path        string   `json:"path"`
	Number      int      `json:"number"`
	SizeBytes   int64    `json:"sizeBytes"`
	FSType      string   `json:"fsType,omitempty"`
	Label       string   `json:"label,omitempty"`
	UUID        string   `json:"uuid,omitempty"`
	PartUUID    string   `json:"partUuid,omitempty"`
	MountPoints []string `json:"mountPoints,omitempty"`
	// Holders are devices built on the partition, which keep it in use.
	Holders []string `json:"holders,omitempty" doc:"Devices built on the partition, such as RAID arrays, LVM volumes or encrypted volumes"`
}

// SMARTReport is the health of a disk, as smartctl reports it.
type SMARTReport struct {
	Supported bool `json:"supported"`
	Healthy   bool `json:"healthy"`
	// Protocol is ATA, NVMe or SCSI.
	Protocol     string `json:"protocol,omitempty"`
	Model        string `json:"model,omitempty"`
	Serial       string `json:"serial,omitempty"`
	Firmware     string `json:"firmware,omitempty"`
	TemperatureC int    `json:"temperatureC,omitempty"`
	PowerOnHours int    `json:"powerOnHours,omitempty"`
	PowerCycles  int    `json:"powerCycles,omitempty"`
	// ReallocatedSectors and PendingSectors are the ATA attributes that
	// most often warn of a failing disk.
	ReallocatedSectors int64 `json:"reallocatedSectors,omitempty"`
	PendingSectors     int64 `json:"pendingSectors,omitempty"`
	// NVMe health: wear in percent of the rated endurance, spare capacity
	// left, and error counts.
	PercentageUsed   int              `json:"percentageUsed,omitempty"`
	AvailableSpare   int              `json:"availableSpare,omitempty"`
	MediaErrors      int64            `json:"mediaErrors,omitempty"`
	UnsafeShutdowns  int64            `json:"unsafeShutdowns,omitempty"`
	CriticalWarning  int              `json:"criticalWarning,omitempty"`
	DataReadBytes    int64            `json:"dataReadBytes,omitempty"`
	DataWrittenBytes int64            `json:"dataWrittenBytes,omitempty"`
	SelfTest         *SMARTSelfTest   `json:"selfTest,omitempty"`
	Attributes       []SMARTAttribute `json:"attributes,omitempty"`
}

// SMARTSelfTest is the state of the latest self-test.
type SMARTSelfTest struct {
	// Status is running, passed, failed or aborted.
	Status string `json:"status" enum:"running,passed,failed,aborted" doc:"Whether the test runs, passed, failed or was aborted"`
	// Type is short or long.
	Type             string `json:"type,omitempty" doc:"short or long"`
	RemainingPercent int    `json:"remainingPercent,omitempty" doc:"How much of a running test is left, in percent"`
	// LifetimeHours is the disk's power-on hours when the test ran.
	LifetimeHours int `json:"lifetimeHours,omitempty" doc:"How long the disk had run when the test ran, in hours"`
}

// SMARTAttribute is one SMART attribute.
type SMARTAttribute struct {
	ID        int    `json:"id" doc:"The attribute's number"`
	Name      string `json:"name" doc:"The attribute's name"`
	Value     int    `json:"value" doc:"Its normalized value now, where lower is worse"`
	Worst     int    `json:"worst" doc:"The worst normalized value it had"`
	Threshold int    `json:"threshold" doc:"The value below which the disk counts it as failing"`
	Raw       int64  `json:"raw" doc:"The raw value the disk counts, such as sectors or hours"`
	// Failing and FailedInPast are what smartctl shows as FAILING_NOW and
	// In_the_past, and PreFailure is its Pre-fail type, the other being
	// Old_age.
	Failing      bool `json:"failing" doc:"Whether the attribute is past its threshold now"`
	FailedInPast bool `json:"failedInPast,omitempty" doc:"Whether the attribute was past its threshold at some time, though it isn't now"`
	PreFailure   bool `json:"preFailure,omitempty" doc:"Whether the attribute warns of a coming failure when past its threshold, rather than of age or wear"`
}

// PartitionSpec is a partition to create.
type PartitionSpec struct {
	Number int `json:"number"`
	// SizeBytes of zero uses the rest of the disk.
	SizeBytes int64 `json:"sizeBytes"`
	// Type is efi, linux, raid or swap, or bios for the small partition
	// GRUB keeps its core image in on a BIOS machine's GPT disk.
	Type string `json:"type"`
	Name string `json:"name,omitempty"`
}

// FormatSpec is a filesystem to create.
type FormatSpec struct {
	// Type is btrfs, ext4, xfs, vfat or swap.
	Type string `json:"type"`
	// Devices lists the devices; only btrfs accepts more than one.
	Devices []string `json:"devices"`
	Label   string   `json:"label,omitempty"`
	// Profiles apply to btrfs.
	Profiles BtrfsProfiles `json:"profiles,omitzero"`
	// OneFile is for a filesystem that only keeps one large file, such as a
	// parity disk's. It leaves out what xfs and ext4 set aside for anything
	// else, which takes 155 GB of an 8 TB disk with xfs.
	OneFile bool `json:"oneFile,omitempty"`
}
