package system

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// RAID manages Linux software RAID arrays with mdadm. Arrays are named by
// the name they carry in their superblock, which is also their device under
// /dev/md, such as /dev/md/tank. Member devices are named by their links
// under /dev/disk.
type RAID interface {
	// Arrays lists the arrays the kernel runs.
	Arrays(ctx context.Context) ([]MDArray, error)
	// Foreign lists the arrays whose members carry md superblocks but
	// aren't running, such as the disks of an array moved in from another
	// server, one entry per array with the members found.
	Foreign(ctx context.Context) ([]MDArray, error)
	Create(ctx context.Context, spec MDCreate) error
	// Assemble starts an array that isn't running from the devices that
	// carry its UUID, read-only when asked.
	Assemble(ctx context.Context, uuid, name string, readOnly bool) error
	// SetReadOnly switches a running array between read-only and
	// read-write.
	SetReadOnly(ctx context.Context, name string, readOnly bool) error
	Stop(ctx context.Context, name string) error
	// Add adds a device to an array: a spare, or a member in the place of
	// a missing one, which the array rebuilds onto.
	Add(ctx context.Context, name, device string) error
	// Remove marks a member as failed and takes it out of the array.
	Remove(ctx context.Context, name, device string) error
	// Replace copies a member onto a spare added for it, then takes the
	// old member out, so the array never runs without its redundancy.
	Replace(ctx context.Context, name, old, device string) error
	// Grow changes the number of active members, and the level when one
	// is given, such as raid5 to raid6.
	Grow(ctx context.Context, name string, devices int, level string) error
	// Action starts a check or a repair of an array's redundancy, or
	// stops one with idle.
	Action(ctx context.Context, name, action string) error
	// Zero removes the md superblock from a device that left its array.
	Zero(ctx context.Context, device string) error
	// FilesystemRoom says how much larger an array is than the XFS or ext4
	// filesystem on it, mounted at mount, as once it grew onto a new
	// member; 0 for other filesystems.
	FilesystemRoom(ctx context.Context, name, mount string) (int64, error)
	// GrowFilesystem grows the filesystem on an array, mounted at mount,
	// to fill the array.
	GrowFilesystem(ctx context.Context, name, mount string) error
}

// MDArray is a Linux software RAID array.
type MDArray struct {
	// Name is the array's name, as /dev/md/<name> has it.
	Name string `json:"name" doc:"The array's name, as /dev/md has it" example:"tank"`
	// Device is the kernel's path, such as /dev/md127; empty for an array
	// that isn't running.
	Device string `json:"device,omitempty" doc:"The kernel's path of the running array"`
	// UUID is the array's, as mdadm writes it.
	UUID        string `json:"uuid" doc:"The array's UUID, as mdadm writes it"`
	Level       string `json:"level" enum:"raid0,raid1,raid4,raid5,raid6,raid10,linear" doc:"The RAID level"`
	RaidDevices int    `json:"raidDevices" doc:"How many active members the array has when it is whole"`
	SizeBytes   int64  `json:"sizeBytes,omitempty" doc:"The array's usable size, in bytes"`
	// State is clean, active, degraded, resyncing, recovering, reshaping,
	// inactive or foreign.
	State    string `json:"state" doc:"clean, active, degraded, resyncing, recovering, reshaping, inactive or foreign"`
	Degraded bool   `json:"degraded,omitempty" doc:"Whether members are missing"`
	ReadOnly bool   `json:"readOnly,omitempty" doc:"Whether the array is running read-only"`
	// SyncAction is what the array is doing: idle, check, repair, resync,
	// recover or reshape, and SyncPercent how far along it is.
	SyncAction  string  `json:"syncAction,omitempty" doc:"What the array is doing: idle, check, repair, resync, recover or reshape"`
	SyncPercent float64 `json:"syncPercent,omitempty" doc:"How far along the work is, in percent"`
	// MismatchSectors is what the last check found out of step.
	MismatchSectors int64      `json:"mismatchSectors,omitempty" doc:"Sectors the last check found out of step"`
	Members         []MDMember `json:"members" doc:"The member devices"`
	// HomeHost is the host the array was made on, from its superblock.
	HomeHost string `json:"homeHost,omitempty" doc:"The server the array was made on"`
	// FSType, FSLabel and FSUUID are the filesystem on a running array.
	FSType  string `json:"fsType,omitempty" doc:"The filesystem on the array"`
	FSLabel string `json:"fsLabel,omitempty" doc:"The label of the filesystem on the array"`
	FSUUID  string `json:"fsUuid,omitempty" doc:"The UUID of the filesystem on the array"`
}

// MDMember is a device of an array.
type MDMember struct {
	// Device is the kernel's path, such as /dev/sdb.
	Device string `json:"device" doc:"The member's kernel path"`
	// Slot is the member's place in the array; -1 for spares.
	Slot int `json:"slot" doc:"The member's place in the array; -1 for a spare"`
	// State is active, spare, faulty or rebuilding.
	State string `json:"state" enum:"active,spare,faulty,rebuilding" doc:"active, spare, faulty or rebuilding"`
}

// MDCreate is an array to create.
type MDCreate struct {
	Name string `json:"name" doc:"The array's name" example:"tank"`
	// UUID is chosen up front, so the array's link under /dev/disk is
	// known before it exists.
	UUID    string   `json:"uuid" doc:"The UUID the array gets"`
	Level   string   `json:"level" enum:"raid1,raid5,raid6,raid10" doc:"The RAID level"`
	Devices []string `json:"devices" doc:"The member devices, by their links under /dev/disk"`
}

var (
	mdNamePattern = lazyregexp.New(`^[a-z][a-z0-9_-]{0,31}$`)
	mdUUIDPattern = lazyregexp.New(`^[0-9a-f]{8}:[0-9a-f]{8}:[0-9a-f]{8}:[0-9a-f]{8}$`)
)

// ValidMDName reports whether a name may name an array.
func ValidMDName(name string) bool { return mdNamePattern.MatchString(name) }

// ValidMDUUID reports whether a UUID is written as mdadm writes it.
func ValidMDUUID(uuid string) bool { return mdUUIDPattern.MatchString(uuid) }

// MDByID is the link udev keeps for an array, by its UUID.
func MDByID(uuid string) string { return DiskByIDDir + "/md-uuid-" + uuid }

// MDMinDevices is the fewest active members an array of a level has.
func MDMinDevices(level string) int {
	switch level {
	case "raid1", "raid10":
		return 2
	case "raid5":
		return 3
	case "raid6":
		return 4
	}
	return 0
}

// MDRedundancy is how many members an array of a level can lose and keep
// its data.
func MDRedundancy(level string, devices int) int {
	switch level {
	case "raid1":
		return devices - 1
	case "raid5":
		return 1
	case "raid6":
		return 2
	case "raid10":
		return 1
	}
	return 0
}

// Validate checks an array to create.
func (c MDCreate) Validate() error {
	switch {
	case !ValidMDName(c.Name):
		return fmt.Errorf("array name %q: %w", c.Name, ErrInvalid)
	case !ValidMDUUID(c.UUID):
		return fmt.Errorf("array UUID %q: %w", c.UUID, ErrInvalid)
	case MDMinDevices(c.Level) == 0:
		return fmt.Errorf("RAID level %q: %w", c.Level, ErrInvalid)
	case len(c.Devices) < MDMinDevices(c.Level) || len(c.Devices) > 64:
		return fmt.Errorf("%s takes between %d and 64 devices, not %d: %w", c.Level, MDMinDevices(c.Level), len(c.Devices), ErrInvalid)
	}
	seen := map[string]bool{}
	for _, d := range c.Devices {
		if !StableDevicePath(d) || seen[d] {
			return fmt.Errorf("array member %q: %w", d, ErrInvalid)
		}
		seen[d] = true
	}
	return nil
}

// ZFS manages OpenZFS pools and datasets. Pools are named by their name,
// datasets by pool/path and snapshots by their name after the @.
type ZFS interface {
	// Status says whether ZFS is installed and its kernel module loaded,
	// which kernels the module is compiled for, and where the key that
	// signs the module for Secure Boot stands.
	Status(ctx context.Context) (ZFSStatus, error)
	// Build compiles the ZFS module for an installed kernel with DKMS,
	// against the kernel's headers, which have to be installed. A build
	// that fails leaves what the compiler said in ZFSBuildLog.
	Build(ctx context.Context, kernel string) error
	// Load loads the ZFS module, which has to be compiled for the kernel
	// that runs.
	Load(ctx context.Context) error
	Pools(ctx context.Context) ([]ZPool, error)
	// Importable lists pools on this server's disks that aren't imported,
	// such as those of disks moved in from another server.
	Importable(ctx context.Context) ([]ZPool, error)
	Create(ctx context.Context, spec ZPoolCreate) error
	// Import imports a pool with its datasets mounted under mountpoint,
	// read-only when asked.
	Import(ctx context.Context, name, mountpoint string, readOnly bool) error
	// Mount mounts the datasets of a pool that was imported without
	// mounting them under mountpoint, read-only there when asked, or
	// switches those that are mounted. Datasets with a place of their own
	// aren't touched, and the pool itself can still be written to.
	Mount(ctx context.Context, name, mountpoint string, readOnly bool) error
	Export(ctx context.Context, name string) error
	// AddVdev adds a group of devices to a pool, which stripes across it.
	AddVdev(ctx context.Context, pool string, vdev ZVdevSpec) error
	// Attach mirrors a device of a pool onto another.
	Attach(ctx context.Context, pool, existing, device string) error
	Replace(ctx context.Context, pool, old, device string) error
	Scrub(ctx context.Context, pool string) error
	Datasets(ctx context.Context, pool string) ([]ZDataset, error)
	CreateDataset(ctx context.Context, name string, props map[string]string) error
	SetProperties(ctx context.Context, name string, props map[string]string) error
	// Properties returns the dataset's values of the properties Racksail
	// sets, with quotas in bytes and 0 for none.
	Properties(ctx context.Context, name string) (map[string]string, error)
	DestroyDataset(ctx context.Context, name string) error
	Snapshots(ctx context.Context, dataset string) ([]ZSnapshot, error)
	Snapshot(ctx context.Context, dataset, snapshot string) error
	// Rollback puts a dataset back as a snapshot has it, destroying the
	// snapshots taken after it.
	Rollback(ctx context.Context, dataset, snapshot string) error
	DestroySnapshot(ctx context.Context, dataset, snapshot string) error
	// EnrollKey asks the firmware to enroll the key DKMS signs kernel
	// modules with; the person confirms it with the password at the next
	// boot.
	EnrollKey(ctx context.Context, password string) error
}

// ZFSStatus is where ZFS stands on the server.
type ZFSStatus struct {
	Installed bool   `json:"installed" doc:"Whether the ZFS tools are installed"`
	Loaded    bool   `json:"loaded" doc:"Whether the ZFS kernel module is loaded"`
	Version   string `json:"version,omitempty" doc:"The version of the ZFS tools"`
	// SecureBoot says the firmware only loads signed kernel modules, so
	// the module DKMS builds must be signed with an enrolled key.
	SecureBoot bool `json:"secureBoot" doc:"Whether Secure Boot is on, so the ZFS module must be signed with an enrolled key"`
	// KeyEnrolled says the firmware trusts the key DKMS signs modules
	// with; KeyPending that enrolling it waits for the next boot.
	KeyEnrolled bool `json:"keyEnrolled,omitempty" doc:"Whether the firmware trusts the key the ZFS module is signed with"`
	KeyPending  bool `json:"keyPending,omitempty" doc:"Whether enrolling the key waits for the next boot"`
	// Kernel is the kernel the server runs, and Kernels are those
	// installed, the oldest first, with whether the ZFS module is compiled
	// for each. The server starts with the last.
	Kernel  string      `json:"kernel,omitempty" doc:"The kernel the server runs"`
	Kernels []ZFSKernel `json:"kernels,omitempty" doc:"The kernels installed, the oldest first, with whether the ZFS module is compiled for each; the server starts with the last"`
}

// ZPool is a ZFS pool.
type ZPool struct {
	Name string `json:"name" doc:"The pool's name" example:"tank"`
	GUID string `json:"guid,omitempty" doc:"The pool's GUID"`
	// State is ONLINE, DEGRADED, FAULTED, OFFLINE, UNAVAIL or REMOVED.
	State      string    `json:"state" doc:"ONLINE, DEGRADED, FAULTED, OFFLINE, UNAVAIL or REMOVED"`
	SizeBytes  int64     `json:"sizeBytes,omitempty" doc:"The pool's raw size, in bytes"`
	AllocBytes int64     `json:"allocBytes,omitempty" doc:"What its data takes, in bytes"`
	FreeBytes  int64     `json:"freeBytes,omitempty" doc:"The space left, in bytes"`
	ReadOnly   bool      `json:"readOnly,omitempty" doc:"Whether the pool is imported read-only"`
	Mountpoint string    `json:"mountpoint,omitempty" doc:"Where the pool's top dataset is mounted"`
	Vdevs      []ZVdev   `json:"vdevs" doc:"The pool's groups of devices"`
	Scan       ZPoolScan `json:"scan,omitzero" doc:"The latest scrub or resilver"`
	// Errors counts the data errors the pool knows of.
	Errors int64 `json:"errors,omitempty" doc:"The data errors the pool knows of"`
}

// ZVdev is a group of devices in a pool.
type ZVdev struct {
	// Type is disk, mirror, raidz1, raidz2 or raidz3.
	Type    string    `json:"type" enum:"disk,mirror,raidz1,raidz2,raidz3" doc:"How the group keeps its data"`
	State   string    `json:"state,omitempty" doc:"ONLINE, DEGRADED, FAULTED, OFFLINE, UNAVAIL or REMOVED"`
	Devices []ZDevice `json:"devices" doc:"The group's devices"`
}

// ZDevice is a device of a pool.
type ZDevice struct {
	// Path is how the pool names it, a link under /dev/disk.
	Path   string `json:"path" doc:"How the pool names the device"`
	State  string `json:"state" doc:"ONLINE, DEGRADED, FAULTED, OFFLINE, UNAVAIL or REMOVED"`
	Errors int64  `json:"errors,omitempty" doc:"Read, write and checksum errors"`
}

// ZPoolScan is a pool's latest scrub or resilver.
type ZPoolScan struct {
	// Function is scrub or resilver; State is scanning, finished or
	// canceled.
	Function string    `json:"function,omitempty" doc:"scrub or resilver"`
	State    string    `json:"state,omitempty" doc:"scanning, finished or canceled"`
	Percent  float64   `json:"percent,omitempty" doc:"How far along it is, in percent"`
	Errors   int64     `json:"errors,omitempty" doc:"What it found wrong"`
	Repaired int64     `json:"repairedBytes,omitempty" doc:"What it repaired, in bytes"`
	Finished time.Time `json:"finished,omitzero" doc:"When it finished"`
}

// ZVdevSpec is a group of devices for a new pool or to add to one.
type ZVdevSpec struct {
	// Type is disk, mirror, raidz1, raidz2 or raidz3.
	Type    string   `json:"type" enum:"disk,mirror,raidz1,raidz2,raidz3" doc:"How the group keeps its data"`
	Devices []string `json:"devices" doc:"The devices, by their links under /dev/disk"`
}

// ZPoolCreate is a pool to create.
type ZPoolCreate struct {
	Name       string      `json:"name" doc:"The pool's name"`
	Mountpoint string      `json:"mountpoint" doc:"Where its top dataset is mounted"`
	Vdevs      []ZVdevSpec `json:"vdevs" doc:"Its groups of devices"`
	// Compression is the top dataset's, which datasets inherit.
	Compression string `json:"compression,omitempty" enum:"lz4,zstd,off" doc:"The compression its datasets inherit"`
}

// ZDataset is a ZFS dataset.
type ZDataset struct {
	Name        string `json:"name" doc:"pool/path"`
	Mountpoint  string `json:"mountpoint,omitempty" doc:"Where it is mounted"`
	UsedBytes   int64  `json:"usedBytes" doc:"What it and its snapshots take, in bytes"`
	AvailBytes  int64  `json:"availBytes" doc:"The space it may still use, in bytes"`
	QuotaBytes  int64  `json:"quotaBytes,omitempty" doc:"Its quota in bytes; none when left out"`
	Compression string `json:"compression,omitempty" doc:"Its compression"`
}

// ZSnapshot is a snapshot of a dataset.
type ZSnapshot struct {
	// Name is the part after the @.
	Name      string    `json:"name" doc:"The snapshot's name, after the @"`
	Created   time.Time `json:"created" doc:"When it was taken"`
	UsedBytes int64     `json:"usedBytes" doc:"What keeping it takes, in bytes"`
}

var (
	zpoolNamePattern   = lazyregexp.New(`^[a-z][a-z0-9_-]{0,47}$`)
	zdatasetPattern    = lazyregexp.New(`^[a-z][a-z0-9_-]{0,47}(/[A-Za-z0-9][A-Za-z0-9_.:-]{0,63}){0,8}$`)
	zsnapshotPattern   = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,99}$`)
	zfsPropertyPattern = lazyregexp.New(`^[a-z][a-z0-9:_.]{0,63}$`)
	zfsValuePattern    = lazyregexp.New(`^[A-Za-z0-9_./:@+-]{1,255}$`)
)

// reservedZPoolPrefixes are the starts zpool refuses in a new pool's name,
// since it would read them as a vdev type. Unraid's usual pool name, cache,
// isn't among them.
var reservedZPoolPrefixes = []string{"mirror", "raidz", "draid", "spare"}

// ValidZPoolName reports whether a name may name a pool. Besides the
// reserved starts, zpool refuses log itself and names that read like a
// Solaris disk, a c and a digit.
func ValidZPoolName(name string) bool {
	if !zpoolNamePattern.MatchString(name) || name == "log" {
		return false
	}
	if len(name) > 1 && name[0] == 'c' && name[1] >= '0' && name[1] <= '9' {
		return false
	}
	for _, prefix := range reservedZPoolPrefixes {
		if strings.HasPrefix(name, prefix) {
			return false
		}
	}
	return true
}

// ValidZDataset reports whether a name may name a dataset: pool/path.
func ValidZDataset(name string) bool {
	pool, _, _ := strings.Cut(name, "/")
	return zdatasetPattern.MatchString(name) && ValidZPoolName(pool) && !strings.Contains(name, "/..") && !strings.Contains(name, "/./")
}

// ValidZSnapshot reports whether a name may name a snapshot, after the @.
func ValidZSnapshot(name string) bool { return zsnapshotPattern.MatchString(name) }

// zfsProperties are the dataset properties Racksail sets.
var zfsProperties = []string{"quota", "refquota", "compression", "recordsize", "atime", "xattr", "acltype", "mountpoint", "readonly", "logbias", "sync", "primarycache", "canmount"}

// ZFSProperties lists the dataset properties Racksail sets.
func ZFSProperties() []string { return slices.Clone(zfsProperties) }

// NormalizeZFSValue writes a property's value the way Properties reports
// it: quotas in bytes, with 0 for none.
func NormalizeZFSValue(key, value string) string {
	if (key == "quota" || key == "refquota") && (value == "none" || value == "" || value == "-") {
		return "0"
	}
	return value
}

// CheckZFSProperties checks dataset properties against those Racksail sets.
func CheckZFSProperties(props map[string]string) error {
	for k, v := range props {
		if !zfsPropertyPattern.MatchString(k) || !slices.Contains(zfsProperties, k) {
			return fmt.Errorf("ZFS property %q isn't one Racksail sets: %w", k, ErrInvalid)
		}
		if !zfsValuePattern.MatchString(v) {
			return fmt.Errorf("ZFS property %s=%q: %w", k, v, ErrInvalid)
		}
	}
	return nil
}

// ZVdevMinDevices is the fewest devices a group of a type takes.
func ZVdevMinDevices(t string) int {
	switch t {
	case "disk":
		return 1
	case "mirror", "raidz1":
		return 2
	case "raidz2":
		return 3
	case "raidz3":
		return 4
	}
	return 0
}

// Validate checks a group of devices.
func (v ZVdevSpec) Validate() error {
	min := ZVdevMinDevices(v.Type)
	if min == 0 {
		return fmt.Errorf("vdev type %q: %w", v.Type, ErrInvalid)
	}
	if len(v.Devices) < min || len(v.Devices) > 64 || v.Type == "disk" && len(v.Devices) != 1 {
		return fmt.Errorf("a %s group takes at least %d devices, not %d: %w", v.Type, min, len(v.Devices), ErrInvalid)
	}
	for _, d := range v.Devices {
		if !StableDevicePath(d) {
			return fmt.Errorf("pool device %q: %w", d, ErrInvalid)
		}
	}
	return nil
}

// Validate checks a pool to create.
func (c ZPoolCreate) Validate() error {
	if !ValidZPoolName(c.Name) {
		return fmt.Errorf("pool name %q: %w", c.Name, ErrInvalid)
	}
	if c.Mountpoint != DataDisksDir+"/"+c.Name {
		return fmt.Errorf("a pool is mounted at %s/<name>, not %q: %w", DataDisksDir, c.Mountpoint, ErrInvalid)
	}
	if len(c.Vdevs) == 0 || len(c.Vdevs) > 16 {
		return fmt.Errorf("a pool takes between 1 and 16 groups of devices: %w", ErrInvalid)
	}
	seen := map[string]bool{}
	for _, v := range c.Vdevs {
		if err := v.Validate(); err != nil {
			return err
		}
		for _, d := range v.Devices {
			if seen[d] {
				return fmt.Errorf("%s is in the pool twice: %w", d, ErrInvalid)
			}
			seen[d] = true
		}
	}
	switch c.Compression {
	case "", "lz4", "zstd", "off":
	default:
		return fmt.Errorf("compression %q: %w", c.Compression, ErrInvalid)
	}
	return nil
}

// StorageTasks runs the storage module's work that outlasts a call, such
// as a disk's burn-in test or a parity pool's sync, and spins disks down.
type StorageTasks interface {
	// Queue starts a oneshot service without waiting for it to finish,
	// for runs that take hours, such as a parity sync or the mover.
	Queue(ctx context.Context, unit string) error
	// StartBurnIn starts writing and reading back test patterns across
	// the whole of a disk, which destroys everything on it. It runs in
	// the background; BurnIn says how far it got.
	StartBurnIn(ctx context.Context, name string, spec BurnInSpec) error
	BurnIn(ctx context.Context, name string) (BurnInState, error)
	StopBurnIn(ctx context.Context, name string) error
	// SpinDown spins a disk down now; the next read spins it up.
	SpinDown(ctx context.Context, name string) error
	// PowerState says whether a disk spins, without waking it: active or
	// standby.
	PowerState(ctx context.Context, name string) (string, error)
}

// BurnInSpec says how to test a disk.
type BurnInSpec struct {
	// Passes is how many times every pattern is written and read back.
	Passes int `json:"passes" minimum:"1" maximum:"4" doc:"How many times the patterns are written and read back"`
}

// BurnInState is how a disk's surface test is going.
type BurnInState struct {
	// State is idle when no test ran since the server started, running,
	// passed, failed or stopped.
	State   string    `json:"state" enum:"idle,running,passed,failed,stopped" doc:"idle, running, passed, failed or stopped"`
	Started time.Time `json:"started,omitzero" doc:"When the test started"`
	// Pass and Pattern say where it is: the pass, and the pattern of the
	// four it writes and reads back.
	Pass    int     `json:"pass,omitempty" doc:"The pass the test is on"`
	Pattern int     `json:"pattern,omitempty" doc:"The pattern of the pass, from 1 to 4"`
	Percent float64 `json:"percent" doc:"How far along the whole test is, in percent"`
	// BadBlocks counts the blocks that didn't read back as written.
	BadBlocks int64     `json:"badBlocks" doc:"The blocks that didn't read back as written"`
	Finished  time.Time `json:"finished,omitzero" doc:"When the test ended"`
}

// Done reports whether the test ended.
func (s BurnInState) Done() bool {
	return s.State == "passed" || s.State == "failed" || s.State == "stopped"
}

// BurnInPatterns is how many patterns a pass writes and reads back.
const BurnInPatterns = 4

// Power states of a disk.
const (
	PowerActive  = "active"
	PowerStandby = "standby"
)
