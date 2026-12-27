package storage

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Errors.
var (
	ErrConfirm        = i18n.Define("storage.confirm_mismatch", http.StatusUnprocessableEntity, "Type {expected} to confirm.")
	ErrDiskInPool     = i18n.Define("storage.disk_in_pool", http.StatusConflict, "The disk {serial} is in the pool {pool}.")
	ErrDiskMissing    = i18n.Define("storage.disk_missing", http.StatusConflict, "The disk {serial} isn't in this server.")
	ErrDisksUnread    = i18n.Define("storage.disks_unread", http.StatusServiceUnavailable, "This server's disks couldn't be listed just now, so nothing was changed. Try again in a moment.")
	ErrSameSerial     = i18n.Define("storage.same_serial", http.StatusConflict, "More than one disk in this server has the serial number {serial}, as in some USB docks, so Racksail can't tell them apart. Unplug the others, or connect them another way.")
	ErrNotForType     = i18n.Define("storage.not_for_type", http.StatusUnprocessableEntity, "A {type} pool can't do that: {reason}.")
	ErrPoolReadOnly   = i18n.Define("storage.pool_read_only", http.StatusConflict, "The pool {pool} is read-only. Make it writable first.")
	ErrPoolWritable   = i18n.Define("storage.pool_writable", http.StatusConflict, "The pool {pool} is writable already.")
	ErrPoolHasVolumes = i18n.Define("storage.pool_has_volumes", http.StatusConflict, "The pool {pool} still has {count} volumes. Delete them or move their owners first.")
	ErrPoolMissing    = i18n.Define("storage.pool_missing", http.StatusConflict, "The pool {pool} doesn't exist or is being removed.")
	ErrNoQuotas       = i18n.Define("storage.no_quotas", http.StatusUnprocessableEntity, "Volumes on the {type} pool {pool} can't have quotas.")
	ErrNoSnapshots    = i18n.Define("storage.no_snapshots", http.StatusUnprocessableEntity, "Volumes on the {type} pool {pool} can't have snapshots.")
	ErrNoPool         = i18n.Define("storage.no_pool", http.StatusConflict, "There is no pool to make the volume in. Create a pool first.")
	ErrPoolFull       = i18n.Define("storage.pool_full", http.StatusConflict, "The pool {pool} has {free} free, less than the {quota} asked for.")
	ErrEncrypted      = i18n.Define("storage.encrypted_pool", http.StatusUnprocessableEntity, "The disks of {pool} are encrypted. Give the key the old server opened them with to take them in.")
	ErrNoKey          = i18n.Define("storage.key_missing", http.StatusConflict, "The key that opens the encrypted disks of {pool} is missing. Give it again on the pool's page.")
	ErrAdoptFS        = i18n.Define("storage.adopt_filesystem", http.StatusUnprocessableEntity, "The disk {slot} of {pool} keeps its files on {fs}, which Racksail can't take in.")
	ErrZFSOptIn       = i18n.Define("storage.zfs_not_allowed", http.StatusConflict, "ZFS isn't allowed yet. Allow it in the storage settings, which explain the Secure Boot step first.")
	ErrBusy           = i18n.Define("storage.busy", http.StatusConflict, "The pool {pool} is busy: {reason}.")
	ErrBurnInStopped  = i18n.Define("storage.burn_in_stopped", http.StatusConflict, "The burn-in was stopped before it finished.")
	ErrRunFailed      = i18n.Define("storage.run_failed", http.StatusConflict, "{run} failed. The job's log says why.")
	ErrNoRoom         = i18n.Define("storage.no_room", http.StatusConflict, "The disks {pool} would keep hold {room} of its data, less than the {need} it needs. Free some space or add a disk first.")
	ErrNotMounted     = i18n.Define("storage.not_mounted", http.StatusConflict, "The pool {pool} isn't mounted, so its disks can't change. Its problems say why.")
	ErrVolumeOwned    = i18n.Define("storage.volume_owned", http.StatusConflict, "The volume {volume} keeps the data of the {kind} {owner}, which still uses it. Delete the {kind} instead: the volume goes with it, or stays as a kept volume if the {kind} keeps its data.")
	ErrNoCopy         = i18n.Define("storage.no_copy", http.StatusConflict, "Nothing else in the pool {pool} kept a copy of what was on {serial}, so it can't be rebuilt. Copy what is left elsewhere and restore the rest from a backup.")
	ErrNoDamage       = i18n.Define("storage.no_damage", http.StatusConflict, "SnapRAID knows of no damaged blocks in the pool {pool}, so there is nothing to repair.")
	ErrUnreadable     = i18n.Define("storage.parity_unreadable", http.StatusConflict, "SnapRAID can't read its list of the files of the pool {pool} on any of its disks, so its parity gives nothing back. Build parity from scratch on the pool's page.")
	ErrSyncFirst      = i18n.Define("storage.sync_first", http.StatusConflict, "The last repair of the pool {pool} renamed the files it couldn't repair, whose blocks SnapRAID counts as damaged until a sync takes those files for deleted. Restore them from a backup if you have one, sync the parity, then repair what is still damaged.")

	// These are for a server that runs from a USB stick, which keeps its
	// own data on a pool.
	ErrServerData    = i18n.Define("storage.server_data", http.StatusConflict, "The server keeps its own data on the pool {pool}. Move that to another pool first.")
	ErrDataJoined    = i18n.Define("storage.server_data_joined", http.StatusConflict, "The pool {pool} joins several disks, each with files of its own, so the server can't keep its own data there. Choose a pool that is one disk, or a Btrfs, ZFS or mdadm pool.")
	ErrDataEncrypted = i18n.Define("storage.server_data_encrypted", http.StatusConflict, "The disks of the pool {pool} are encrypted, and the server needs its own data before anything can open them. Choose a pool that isn't encrypted.")
	ErrDataUnhealthy = i18n.Define("storage.server_data_unhealthy", http.StatusConflict, "The pool {pool} isn't mounted or isn't healthy. Put that right before the server keeps its own data there.")
)

// DiskSpec is a disk Racksail watches.
type DiskSpec struct {
	Serial string `json:"serial" minLength:"1" maxLength:"128" doc:"The disk's serial number, which finds it whatever the kernel calls it" example:"WD-WX12D3456789"`
	Label  string `json:"label,omitempty" maxLength:"64" doc:"What you call the disk, such as where it sits" example:"Bay 3"`
	// SpinDownMinutes is how long the disk must be idle before it spins
	// down; zero keeps it spinning.
	SpinDownMinutes int `json:"spinDownMinutes,omitempty" minimum:"0" maximum:"1440" doc:"How long the disk must be idle before it spins down, in minutes; 0 keeps it spinning"`
	// TemperatureWarnC and TemperatureCritC are when its temperature is a
	// warning and when it is critical; the storage settings' when zero.
	TemperatureWarnC int `json:"temperatureWarnC,omitempty" minimum:"0" maximum:"90" doc:"The temperature that is a warning, in °C; the storage settings' when 0"`
	TemperatureCritC int `json:"temperatureCritC,omitempty" minimum:"0" maximum:"95" doc:"The temperature that is critical, in °C; the storage settings' when 0"`
}

// Health of a disk or pool.
const (
	HealthHealthy  = "healthy"
	HealthWarning  = "warning"
	HealthFailing  = "failing"
	HealthDegraded = "degraded"
	HealthUnknown  = "unknown"
)

// DiskStatus is what Racksail last saw of a disk.
type DiskStatus struct {
	store.Status
	// Present says the disk is in the server.
	Present    bool   `json:"present" doc:"Whether the disk is in the server"`
	Name       string `json:"name,omitempty" doc:"The kernel's name for it, such as sda"`
	ByID       string `json:"byId,omitempty" doc:"Its link under /dev/disk/by-id"`
	Model      string `json:"model,omitempty" doc:"Its model"`
	SizeBytes  int64  `json:"sizeBytes,omitempty" doc:"Its size, in bytes"`
	Rotational bool   `json:"rotational,omitempty" doc:"Whether it spins"`
	Transport  string `json:"transport,omitempty" doc:"How it is attached: sata, nvme, usb, sas or virtio"`
	// Health is healthy, warning, failing or unknown, and Problems say
	// why when it isn't healthy.
	Health   string   `json:"health" enum:"healthy,warning,failing,unknown" doc:"healthy, warning, failing or unknown"`
	Problems []string `json:"problems,omitempty" doc:"Why the disk isn't healthy, such as reallocated_sectors or temperature"`
	// Power is active, standby or unknown.
	Power              string                  `json:"power,omitempty" enum:"active,standby,unknown" doc:"Whether it spins: active, standby, or unknown"`
	TemperatureC       int                     `json:"temperatureC,omitempty" doc:"Its temperature, in °C"`
	PowerOnHours       int                     `json:"powerOnHours,omitempty" doc:"How long it has run, in hours"`
	ReallocatedSectors int64                   `json:"reallocatedSectors,omitempty" doc:"Sectors the disk moved after they failed"`
	PendingSectors     int64                   `json:"pendingSectors,omitempty" doc:"Sectors waiting to be moved after they failed to read"`
	PercentageUsed     int                     `json:"percentageUsed,omitempty" doc:"How much of an SSD's rated endurance is used, in percent"`
	MediaErrors        int64                   `json:"mediaErrors,omitempty" doc:"Errors an NVMe disk reported reading or writing"`
	SelfTest           *system.SMARTSelfTest   `json:"selfTest,omitempty" doc:"The latest SMART self-test"`
	Attributes         []system.SMARTAttribute `json:"attributes,omitempty" doc:"The SMART attributes"`
	// CheckedAt is when the health was last read; it isn't read while the
	// disk sleeps.
	CheckedAt time.Time `json:"checkedAt,omitzero" doc:"When the disk's health was last read; a sleeping disk isn't woken for it"`
	// Pool is the pool the disk is in, if any.
	Pool store.ID `json:"pool,omitempty" doc:"The pool the disk is in"`
	// BurnIn is the latest burn-in test.
	BurnIn *system.BurnInState `json:"burnIn,omitempty" doc:"The latest burn-in test"`
}

// SelfTestInput starts a SMART self-test.
type SelfTestInput struct {
	Long bool `json:"long,omitempty" doc:"Run the long test, which reads the whole disk and takes hours"`
}

// BurnInInput starts a disk's burn-in test.
type BurnInInput struct {
	// Confirm is the disk's serial number, typed by the person.
	Confirm string `json:"confirm" minLength:"1" doc:"The disk's serial number, typed to confirm that everything on it is destroyed"`
	Passes  int    `json:"passes,omitempty" minimum:"0" maximum:"4" doc:"How many times every pattern is written and read back; 1 when 0"`
}

// BurnInOutput is the job that follows the test.
type BurnInOutput struct {
	Job store.ID `json:"job" doc:"The job that follows the test through its stages"`
}

// ConfirmInput confirms a destructive action by typing a name.
type ConfirmInput struct {
	Confirm string `json:"confirm" minLength:"1" doc:"The name asked for, typed to confirm"`
}

// Disk is storage.disk.
var Disk = store.Define[DiskSpec, DiskStatus](store.KindInfo{
	Name: "storage.disk", Prefix: "disk", Scope: store.ScopeServer,
	Title: "Disk", Plural: "disks",
	Description: "A disk Racksail watches: its SMART health, temperature and self-tests, with alerts when it starts to fail, and when it spins down. " +
		"Disks are found by their serial numbers, whatever the kernel calls them.",
	Indexes: []store.Index{{Name: "serial", Path: "serial", Unique: true}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskLow},
	Actions: []store.Action{
		{
			Name: "refresh", Title: "Read health now", ChangeTitle: "Read a disk's health", Summary: "Read the disk's health now",
			Description: "Reads the disk's SMART data now, waking it if it sleeps, and installs smartmontools the first time.",
			Risk:        store.RiskLow, Past: "refreshed",
		},
		{
			Name: "self_test", Title: "Run a self-test", ChangeTitle: "Run a disk's self-test", Summary: "Start a SMART self-test",
			Description: "Starts the disk's short self-test, or its long one, which reads the whole surface and takes hours. The disk keeps working meanwhile.",
			Risk:        store.RiskLow, Input: SelfTestInput{}, Past: "self_tested",
		},
		{
			Name: "spin_down", Title: "Spin down", ChangeTitle: "Spin a disk down", Summary: "Spin the disk down now",
			Description: "Spins the disk down at once; the next read or write spins it up again.",
			Risk:        store.RiskLow, Past: "spun_down",
		},
		{
			Name: "burn_in", Title: "Burn in", ChangeTitle: "Burn in a disk", Summary: "Test a new disk across its whole surface",
			Description: "Writes and reads back test patterns across the whole disk, then runs a long self-test, and compares what SMART " +
				"reports before and after. It destroys everything on the disk, so it only runs on a disk nothing uses, and takes hours to days. A job follows it.",
			Risk: store.RiskHigh, Input: BurnInInput{}, Output: BurnInOutput{}, Destructive: true, Long: true, Past: "burned_in",
		},
		{
			Name: "stop_burn_in", Title: "Stop burn-in", ChangeTitle: "Stop a disk's burn-in", Summary: "Stop the disk's burn-in test",
			Description: "Stops a burn-in test that runs. What it wrote stays on the disk.",
			Risk:        store.RiskLow, Past: "burn_in_stopped",
		},
		{
			Name: "wipe", Title: "Wipe", Summary: "Erase what identifies the disk's contents",
			Description: "Removes the partition table and every filesystem, RAID and ZFS signature from a disk nothing uses, so it can join a pool. " +
				"What was on it can't be reached any more.",
			Risk: store.RiskHigh, Input: ConfirmInput{}, Destructive: true, Past: "wiped",
		},
	},
	UI: store.UIHints{
		Icon: "hard-drive", TitleField: "label", SubtitleField: "serial",
		Columns: []store.Column{{Field: "spec.serial"}, {Field: "status.model"}, {Field: "status.sizeBytes", Format: "bytes"}, {Field: "status.health", Format: "status"}},
		Fields:  map[string]store.FieldHint{"serial": {CreateOnly: true}, "spinDownMinutes": {Widget: "duration"}},
	},
	Backup: store.Backup{Exclude: true, Reason: "A disk's settings say how Racksail watches hardware in this server; the data on it belongs to its pool's volumes."},
}).WithValidator(validateDisk)

func validateDisk(ctx context.Context, obj, old *store.Object[DiskSpec, DiskStatus]) error {
	var fields []i18n.FieldError
	if old != nil && obj.Spec.Serial != old.Spec.Serial {
		fields = append(fields, i18n.Field("spec.serial", i18n.ErrBadValue, "reason", "a disk's serial number can't change"))
	}
	if w, c := obj.Spec.TemperatureWarnC, obj.Spec.TemperatureCritC; w > 0 && c > 0 && w >= c {
		fields = append(fields, i18n.Field("spec.temperatureCritC", i18n.ErrBadValue, "reason", "it must be above the warning temperature"))
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// PoolDisk is a disk of a pool.
type PoolDisk struct {
	Serial string `json:"serial" minLength:"1" maxLength:"128" doc:"The disk's serial number" example:"WD-WX12D3456789"`
	// Role is data for a disk that holds files or part of the pool's
	// filesystem, parity for a parity pool's disk of parity, or spare for
	// a disk an array rebuilds onto when a member fails.
	Role string `json:"role,omitempty" enum:"data,parity,spare" doc:"data, parity for a parity pool's disk of parity, or spare for a disk an mdadm array rebuilds onto"`
	// Slot names a parity pool's disk, such as disk1 or parity1, which is
	// where it is mounted: /mnt/racksail/<pool>.<slot>.
	Slot string `json:"slot,omitempty" pattern:"^[a-z][a-z0-9_]{0,15}$" doc:"A parity pool's name for the disk, such as disk1 or parity1"`
	// Partition is the partition that holds an imported disk's data; 0
	// for the whole disk.
	Partition int `json:"partition,omitempty" minimum:"0" maximum:"128" doc:"The partition that holds an imported disk's data; 0 for the whole disk"`
	// FileSystem is a parity pool's imported data disk's own; zfs for a
	// disk that is a ZFS pool of its own, as Unraid formats array disks.
	FileSystem string `json:"fileSystem,omitempty" enum:"xfs,btrfs,ext4,zfs" doc:"The filesystem an imported parity pool's data disk keeps; zfs for a disk that is a ZFS pool of its own, as Unraid formats some; the pool's own for a disk the pool formats"`
	// ZPool is the ZFS pool such a disk is, as the old server named it;
	// its slot when empty, as Unraid names them.
	ZPool string `json:"zpool,omitempty" doc:"The ZFS pool an imported data disk formatted with ZFS is, as the old server named it; the disk's slot when empty"`
	// Encrypted says the disk keeps its filesystem in a LUKS container
	// that the pool's key opens.
	Encrypted bool `json:"encrypted,omitempty" doc:"Whether the disk keeps its filesystem in a LUKS container, which the pool's key opens"`
	// Joined says the disk joined a Btrfs or ZFS pool after the pool was
	// taken in, so it held nothing of the old server's: the pool formats
	// it, encrypted with the pool's key when its disks are encrypted.
	Joined bool `json:"joined,omitempty" doc:"Whether the disk joined a Btrfs or ZFS pool taken in after it was taken in, so the pool formats it: encrypted with the pool's key when its disks are"`
}

// PoolImport says a pool takes in disks that hold data already, rather
// than formatting them.
type PoolImport struct {
	// Source is what the disks come from: an Unraid array, a Btrfs
	// filesystem, an mdadm array, a ZFS pool, or disks with filesystems of
	// their own.
	Source string `json:"source" enum:"unraid,btrfs,mdadm,zfs,disks" doc:"What the disks come from: an Unraid array, a Btrfs filesystem, an mdadm array, a ZFS pool, or disks with filesystems of their own"`
	// ArrayUUID is an mdadm array's UUID, and ZPool a ZFS pool's name.
	ArrayUUID string `json:"arrayUuid,omitempty" doc:"The UUID of the mdadm array taken in"`
	ZPool     string `json:"zpool,omitempty" doc:"The name of the ZFS pool taken in"`
}

// PoolCache puts a fast pool in front of a parity pool: new files land on
// it, and the mover moves them onto the parity pool's disks on schedule.
type PoolCache struct {
	Pool store.ID `json:"pool" doc:"The pool the cache keeps its files on, usually SSDs"`
	// MinFreeGB sends new files past the cache while it has less free.
	MinFreeGB int             `json:"minFreeGB,omitempty" minimum:"0" maximum:"100000" doc:"New files skip the cache while it has less free than this, in GB"`
	Move      system.Schedule `json:"move" doc:"When the mover moves the cache's files onto the pool's disks"`
}

// PoolSpec is a pool of disks.
type PoolSpec struct {
	Name string `json:"name" pattern:"^[a-z][a-z0-9_]{0,31}$" doc:"The pool's name, which is also where it is mounted: /mnt/racksail/<name>" example:"tank"`
	// Type is btrfs, mdadm, zfs or parity.
	Type string `json:"type" enum:"btrfs,mdadm,zfs,parity" doc:"How the pool keeps its data: Btrfs, an mdadm array, ZFS, or parity disks beside data disks that each keep their own filesystem"`
	// Layout is how a Btrfs, mdadm or ZFS pool keeps its data across its
	// disks.
	Layout string `json:"layout,omitempty" enum:"single,raid1,raid1c3,raid10,raid5,raid6,mirror,raidz1,raidz2,raidz3" doc:"How the data is kept across the disks: single, raid1, raid1c3 or raid10 for Btrfs; raid1, raid5, raid6 or raid10 for mdadm; single, mirror, raidz1, raidz2 or raidz3 for ZFS"`
	// FileSystem is the one on an mdadm array or on each of a parity
	// pool's disks.
	FileSystem string     `json:"fileSystem,omitempty" enum:"xfs,ext4,btrfs" doc:"The filesystem on an mdadm array, or on each disk of a parity pool"`
	Disks      []PoolDisk `json:"disks" minItems:"1" maxItems:"64" doc:"The pool's disks"`
	// Compression is a Btrfs or ZFS pool's.
	Compression string `json:"compression,omitempty" enum:"zstd,lz4,lzo,none" doc:"How a Btrfs or ZFS pool compresses what is written"`
	// Default makes the pool the one volumes go in when none is chosen.
	Default bool `json:"default,omitempty" doc:"Whether volumes go in this pool when none is chosen"`
	// ReadOnly keeps an imported pool's disks as they came, until a person
	// makes it writable.
	ReadOnly bool        `json:"readOnly,omitempty" doc:"Whether the pool's disks are mounted read-only, as an imported pool's are until you make it writable"`
	Import   *PoolImport `json:"import,omitempty" doc:"Take in disks that hold data already, rather than formatting them"`
	// Scrub is when the pool is checked; a parity pool's scrub checks part
	// of the array each time.
	Scrub system.Schedule `json:"scrub,omitzero" doc:"When the pool is scrubbed: its data read back and checked"`
	// Sync is when a parity pool's parity is brought up to date.
	Sync system.Schedule `json:"sync,omitzero" doc:"When a parity pool's parity is brought up to date"`
	// ScrubPercent and ScrubOlderThanDays say how much of a parity pool
	// each scrub checks.
	ScrubPercent       int        `json:"scrubPercent,omitempty" minimum:"0" maximum:"100" doc:"How much of a parity pool each scrub checks, in percent"`
	ScrubOlderThanDays int        `json:"scrubOlderThanDays,omitempty" minimum:"0" maximum:"365" doc:"How old a block's last check must be for a parity pool's scrub to check it, in days"`
	Exclude            []string   `json:"exclude,omitempty" maxItems:"64" doc:"Patterns of files a parity pool's parity leaves out, as SnapRAID writes them"`
	Cache              *PoolCache `json:"cache,omitempty" doc:"A fast pool in front of a parity pool, which new files land on"`
	// EncryptionKey is the secret that opens the pool's encrypted disks:
	// the bytes of a passphrase or key file, in base64. A parity pool's
	// disks that it formats are encrypted with it too.
	EncryptionKey string `json:"encryptionKey,omitempty" doc:"The key that opens the pool's encrypted disks, a passphrase or key file in base64, set through the change's secrets; the disks a parity pool formats are encrypted with it too"`
}

// PoolDeviceStatus is what Racksail last saw of a pool's disk.
type PoolDeviceStatus struct {
	Serial string `json:"serial" doc:"The disk's serial number"`
	Role   string `json:"role" doc:"data, parity or spare"`
	Slot   string `json:"slot,omitempty" doc:"A parity pool's name for the disk"`
	Device string `json:"device,omitempty" doc:"The disk or partition, by its link under /dev/disk"`
	// PoolPath is how a ZFS pool names the device.
	PoolPath string `json:"poolPath,omitempty" doc:"How a ZFS pool names the device"`
	Present  bool   `json:"present" doc:"Whether the disk is in the server"`
	// State is online, rebuilding, spare, faulty, missing or removing.
	State     string `json:"state" enum:"online,rebuilding,spare,faulty,missing,pending,removing" doc:"online, rebuilding, spare, faulty, missing, pending until the pool is set up, or removing while its data moves onto the pool's other disks"`
	SizeBytes int64  `json:"sizeBytes,omitempty" doc:"A parity pool's disk's size, in bytes"`
	UsedBytes int64  `json:"usedBytes,omitempty" doc:"What a parity pool's disk holds, in bytes"`
}

// ScrubState is a pool's latest scrub.
type ScrubState struct {
	Running  bool      `json:"running" doc:"Whether a scrub runs"`
	Percent  float64   `json:"percent,omitempty" doc:"How far along it is, in percent"`
	Errors   int64     `json:"errors,omitempty" doc:"What it found wrong"`
	Finished time.Time `json:"finished,omitzero" doc:"When the latest one finished"`
}

// RebuildState is work that restores a pool's redundancy, or reshapes it.
type RebuildState struct {
	// Action is resync, recover, reshape, resilver or balance.
	Action  string  `json:"action" doc:"resync, recover, reshape, resilver, balance or fix"`
	Percent float64 `json:"percent,omitempty" doc:"How far along it is, in percent"`
}

// PoolStatus is what Racksail last saw of a pool.
type PoolStatus struct {
	store.Status
	Mount     string `json:"mount,omitempty" doc:"Where the pool is mounted"`
	Mounted   bool   `json:"mounted" doc:"Whether it is mounted"`
	SizeBytes int64  `json:"sizeBytes,omitempty" doc:"Its usable size, in bytes"`
	UsedBytes int64  `json:"usedBytes,omitempty" doc:"What its data takes, in bytes"`
	FreeBytes int64  `json:"freeBytes,omitempty" doc:"The space left, in bytes"`
	// Health is healthy, degraded, failing or unknown.
	Health   string             `json:"health" enum:"healthy,degraded,failing,unknown" doc:"healthy, degraded while it runs without the redundancy it should have, failing when it can't keep its data, or unknown"`
	Problems []string           `json:"problems,omitempty" doc:"Why the pool isn't healthy"`
	Devices  []PoolDeviceStatus `json:"devices,omitempty" doc:"Its disks"`
	// Redundancy is how many disks the pool can lose and keep its data.
	Redundancy int           `json:"redundancy" doc:"How many disks the pool can lose and keep its data"`
	Scrub      ScrubState    `json:"scrub,omitzero" doc:"The latest scrub"`
	Rebuild    *RebuildState `json:"rebuild,omitempty" doc:"Work that restores or reshapes the pool's redundancy"`
	// Parity is a parity pool's.
	Parity *agent.ParityReport `json:"parity,omitempty" doc:"A parity pool's parity"`
	// ParityBuilt says a parity pool's parity was built in full once since
	// the pool was made, or since it was last built from scratch, so its
	// schedule keeps it up to date from then on.
	ParityBuilt bool `json:"parityBuilt,omitempty" doc:"Whether a parity pool's parity was built in full at least once, since it was last built from scratch"`
	// Mover is a cache's mover: idle, running or failed.
	Mover string `json:"mover,omitempty" doc:"Whether a cache's mover runs, or the last run failed"`
	// Cache is where the cache in front of a parity pool keeps its files,
	// and Draining where caches it no longer uses still held files the
	// mover hadn't moved when it was last read: the pool keeps showing
	// those, but gives them no new files, until the mover has moved them
	// onto its disks.
	Cache    string   `json:"cache,omitempty" doc:"Where the cache in front of a parity pool keeps its new files"`
	Draining []string `json:"draining,omitempty" doc:"Where caches the parity pool no longer uses still hold its files, which it keeps showing, never giving them new files, until the mover has moved them onto its disks"`
	// Unread are those of Draining that couldn't be looked through when
	// the pool was last read, which it keeps since what they hold isn't
	// known.
	Unread []string `json:"unread,omitempty" doc:"Which of the caches the parity pool no longer uses couldn't be looked through when it was last read, as when reading a directory in them failed: it keeps them, since what they hold isn't known"`
	// Profiles are a Btrfs pool's.
	Profiles *system.BtrfsProfiles `json:"profiles,omitempty" doc:"A Btrfs pool's data and metadata profiles"`
	// ArrayUUID is an mdadm pool's array's.
	ArrayUUID string `json:"arrayUuid,omitempty" doc:"An mdadm pool's array's UUID"`
	// FSUUID is a Btrfs pool's filesystem's, which mounts it whichever of
	// its disks are there.
	FSUUID string `json:"fsUuid,omitempty" doc:"A Btrfs pool's filesystem's UUID"`
	// Usage is a measurement a day, and Forecast when the pool fills.
	Usage    []UsageSample `json:"usage,omitempty" doc:"The pool's space, measured once a day"`
	Forecast Forecast      `json:"forecast,omitzero" doc:"When the pool fills at the pace it grows"`
}

// BalanceInput converts a Btrfs pool to another layout.
type BalanceInput struct {
	Layout string `json:"layout" enum:"single,raid1,raid1c3,raid10" doc:"The layout to convert the pool to"`
}

// AddDiskInput adds a disk to a pool.
type AddDiskInput struct {
	Serial string `json:"serial" minLength:"1" doc:"The disk's serial number"`
	// Role is data, parity or spare.
	Role string `json:"role,omitempty" enum:"data,parity,spare" doc:"data, parity for a parity pool's disk of parity, or spare for an mdadm array; data when empty"`
	// Confirm is the disk's serial number, typed by the person, since the
	// disk is formatted.
	Confirm string `json:"confirm" minLength:"1" doc:"The disk's serial number, typed to confirm that everything on it is destroyed"`
}

// RemoveDiskInput takes a disk out of a pool.
type RemoveDiskInput struct {
	Serial string `json:"serial" minLength:"1" doc:"The disk's serial number"`
	// Confirm is the pool's name.
	Confirm string `json:"confirm" minLength:"1" doc:"The pool's name, typed to confirm"`
}

// RemoveOutput is the job that follows a disk out of a Btrfs pool.
type RemoveOutput struct {
	// Job is empty for the pools that let the disk go as the change
	// applies.
	Job store.ID `json:"job,omitempty" doc:"The job that follows the disk's data onto the pool's other disks and takes it out of the pool's settings once it is empty; none when the pool let it go at once"`
}

// ReplaceDiskInput puts a new disk in the place of one of a pool's.
type ReplaceDiskInput struct {
	Serial string `json:"serial" minLength:"1" doc:"The serial number of the disk to replace"`
	With   string `json:"with" minLength:"1" doc:"The serial number of the new disk"`
	// Confirm is the new disk's serial number.
	Confirm string `json:"confirm" minLength:"1" doc:"The new disk's serial number, typed to confirm that everything on it is destroyed"`
}

// ReplaceOutput is the job that follows the rebuild.
type ReplaceOutput struct {
	Job store.ID `json:"job" doc:"The job that follows the rebuild onto the new disk"`
}

// RepairOutput is the job that follows a parity pool's repair.
type RepairOutput struct {
	Job store.ID `json:"job" doc:"The job that follows the repair and reports what it repaired and what it couldn't"`
}

// Pool is storage.pool.
var Pool = store.Define[PoolSpec, PoolStatus](store.KindInfo{
	Name: "storage.pool", Prefix: "pool", Scope: store.ScopeServer,
	Title: "Pool", Plural: "pools",
	Description: "Disks that keep data together, mounted at /mnt/racksail/<name>: a Btrfs filesystem, an mdadm array, a ZFS pool, or a parity pool " +
		"of disks that each keep their own filesystem, joined with mergerfs and protected by SnapRAID parity, with a cache in front when one is set. " +
		"Creating a pool formats its disks; taking existing disks in mounts them read-only until you make the pool writable.",
	Indexes: []store.Index{{Name: "name", Path: "name", Unique: true}, {Name: "type", Path: "type"}, {Name: "disk", Path: "disks.serial", Unique: true}},
	Risks:   store.Risks{Create: store.RiskHigh, Update: store.RiskMedium, Delete: store.RiskHigh},
	// Making a pool formats its disks, so its name is typed again; taking
	// disks in formats nothing and needs no such thing.
	ConfirmCreate: "name",
	Actions: []store.Action{
		{
			Name: "scrub", Title: "Scrub now", ChangeTitle: "Scrub a pool", Summary: "Check the pool's data now",
			Description: "Reads the pool's data back and checks it, in the background: a Btrfs or ZFS pool against its checksums, repairing what it can from its other copies, " +
				"an mdadm array its disks against each other, and a parity pool part of its data against its parity. A parity pool's scrub repairs nothing: " +
				"it marks the blocks it finds damaged, which the pool's page lists with the files they belong to, for you to repair. Pools are scrubbed on schedule too.",
			Risk: store.RiskLow, Past: "scrubbed",
		},
		{
			Name: "sync", Title: "Sync parity now", ChangeTitle: "Sync a pool's parity", Summary: "Bring a parity pool's parity up to date now",
			Description: "Updates a parity pool's parity to cover the files written since the last sync, in the background. It runs on schedule too.",
			Risk:        store.RiskLow, Past: "synced",
		},
		{
			Name: "repair", Title: "Repair damaged files", ChangeTitle: "Repair a pool's damaged files", Summary: "Rewrite the blocks a parity pool found damaged from its parity",
			Description: "Rewrites the blocks a parity pool's sync or scrub found damaged from its parity, then checks them again, in the background. Only files that didn't " +
				"change since the last sync are repaired. A file whose blocks the parity can't give back is renamed with .unrecoverable added to its name, so restore it " +
				"from a backup. A job follows the repair and reports what it repaired and what it couldn't. Every disk of the pool must be in the server.",
			Risk: store.RiskMedium, Output: RepairOutput{}, Long: true, Past: "repair_started",
		},
		{
			Name: "build_parity", Title: "Build parity from scratch", ChangeTitle: "Build a pool's parity from scratch", Summary: "Give up a parity pool's parity and work it out anew from its files",
			Description: "Gives up what a parity pool's parity holds and works it out anew from every file on its disks, in the background, which takes hours, or a day for large disks. " +
				"It is for parity that can't be used, as when SnapRAID can't read its list of the pool's files on any disk, or that can't be trusted, as after the server's memory failed. " +
				"The files stay as they are, and a file that is damaged is taken as it is, so repair damaged files first if you can. Until the parity is built, it can't give back the files of a disk that fails. " +
				"Every disk of the pool must be in the server.",
			Risk: store.RiskHigh, Input: ConfirmInput{}, Destructive: true, Past: "parity_build_started",
		},
		{
			Name: "run_mover", Title: "Run the mover now", ChangeTitle: "Run a pool's mover", Summary: "Move the cache's files onto the pool's disks now",
			Description: "Moves what a parity pool's cache holds onto the pool's disks now rather than on schedule, in the background.",
			Risk:        store.RiskLow, Past: "mover_ran",
		},
		{
			Name: "balance", Title: "Change layout", ChangeTitle: "Change a pool's layout", Summary: "Convert a Btrfs pool to another layout",
			Description: "Rewrites a Btrfs pool's data in another layout, such as raid1 after adding a second disk, in the background. The pool stays usable meanwhile.",
			Risk:        store.RiskMedium, Input: BalanceInput{}, Past: "balanced",
		},
		{
			Name: "add_disk", Title: "Add a disk", ChangeTitle: "Add a disk to a pool", Summary: "Add a disk to the pool",
			Description: "Formats a disk nothing uses and adds it to the pool: to a Btrfs filesystem, as a member or spare of an mdadm array, to a ZFS mirror, " +
				"or as a data or parity disk of a parity pool. Everything on the disk is destroyed.",
			Risk: store.RiskHigh, Input: AddDiskInput{}, Destructive: true, Past: "disk_added",
		},
		{
			Name: "remove_disk", Title: "Remove a disk", ChangeTitle: "Take a disk out of a pool", Summary: "Take a disk out of the pool",
			Description: "Takes a disk out of the pool where the pool keeps all its data without it: a Btrfs pool first moves the disk's data onto its " +
				"other disks, which need room for it, converting its metadata to dup when one disk is left, and a job follows until the disk is empty, " +
				"when it leaves the pool's settings; an mdadm array gives up a spare or one disk of a mirror, and a parity pool gives up its highest " +
				"parity level, which leaves it surviving one disk failure fewer. A parity pool's data disks and a ZFS pool's disks are replaced instead.",
			Risk: store.RiskHigh, Input: RemoveDiskInput{}, Output: RemoveOutput{}, Long: true, Past: "disk_removal_started",
		},
		{
			Name: "replace_disk", Title: "Replace a disk", ChangeTitle: "Replace a pool's disk", Summary: "Rebuild a failing or missing disk onto a new one",
			Description: "Puts a new disk in the place of one that fails or is gone and rebuilds what it held from the pool's redundancy: Btrfs adds the " +
				"new disk and moves the old one's data onto the pool's disks, the old disk leaving the pool's settings once it is empty, ZFS resilvers onto " +
				"it, an mdadm array copies onto it, and a parity pool rebuilds a data disk's files from its parity. A job follows the rebuild.",
			Risk: store.RiskHigh, Input: ReplaceDiskInput{}, Output: ReplaceOutput{}, Destructive: true, Long: true, Past: "disk_replaced",
		},
		{
			Name: "make_writable", Title: "Make writable", ChangeTitle: "Make a pool writable", Summary: "Make an imported pool writable",
			Description: "Mounts an imported pool's disks read-write, so it becomes a pool of this server's. A parity pool's parity disks are formatted and its " +
				"parity built anew from its data disks, which takes hours; what was on the parity disks is gone.",
			Risk: store.RiskCritical, Input: ConfirmInput{}, Destructive: true, Past: "made_writable",
		},
	},
	UI: store.UIHints{
		Icon: "database", TitleField: "name", SubtitleField: "type",
		Columns: []store.Column{{Field: "spec.type", Format: "badge"}, {Field: "spec.layout"}, {Field: "status.sizeBytes", Format: "bytes"}, {Field: "status.health", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"name": {CreateOnly: true}, "type": {CreateOnly: true}, "fileSystem": {CreateOnly: true}, "import": {CreateOnly: true, Advanced: true},
			"exclude": {Advanced: true}, "scrubPercent": {Advanced: true}, "scrubOlderThanDays": {Advanced: true},
			"cache.pool": {Widget: "resource", Kind: "storage.pool"}, "encryptionKey": {Sensitive: true, Advanced: true},
		},
	},
	Backup: store.Backup{Exclude: true, Reason: "A pool is hardware in this server; the data on it is backed up through the volumes and resources that keep it."},
}).WithDefaults(poolDefaults)

// Default schedules.
var (
	defaultScrub     = system.Schedule{Every: "monthly", At: "03:00", Day: 1}
	defaultSync      = system.Schedule{Every: "daily", At: "02:30"}
	defaultMove      = system.Schedule{Every: "daily", At: "03:40"}
	defaultScrubPct  = 8
	defaultScrubDays = 10
)

func poolDefaults(ctx context.Context, obj *store.Object[PoolSpec, PoolStatus]) error {
	s := &obj.Spec
	keepWhatWasMade(ctx, obj)
	data := 0
	for i := range s.Disks {
		if s.Disks[i].Role == "" {
			s.Disks[i].Role = RoleData
		}
		if s.Disks[i].Role == RoleData {
			data++
		}
	}
	switch s.Type {
	case TypeBtrfs:
		if s.Layout == "" {
			s.Layout = map[bool]string{true: "raid1", false: "single"}[data >= 2]
		}
		if s.Compression == "" {
			s.Compression = "zstd"
		}
	case TypeMD:
		if s.Layout == "" {
			s.Layout = "raid1"
		}
		if s.FileSystem == "" {
			s.FileSystem = "xfs"
		}
	case TypeZFS:
		if s.Layout == "" {
			s.Layout = map[bool]string{true: "mirror", false: "single"}[data >= 2]
		}
		if s.Compression == "" {
			s.Compression = "lz4"
		}
	case TypeParity:
		if s.FileSystem == "" {
			s.FileSystem = "xfs"
		}
		s.Disks = defaultSlots(s.Disks)
		if s.Sync.Every == "" {
			s.Sync = defaultSync
		}
		if s.ScrubPercent == 0 {
			s.ScrubPercent = defaultScrubPct
		}
		if s.ScrubOlderThanDays == 0 {
			s.ScrubOlderThanDays = defaultScrubDays
		}
		if s.Cache != nil && s.Cache.Move.Every == "" {
			s.Cache.Move = defaultMove
		}
	}
	if s.Scrub.Every == "" {
		s.Scrub = defaultScrub
	}
	return nil
}

// keepWhatWasMade fills in, for new settings that leave them out, what the
// pool was made with and can't change: the filesystem its disks were
// formatted with, how it keeps its data across them, whether it took disks
// in, and each disk's role and, in a parity pool, its name, which is where
// it is mounted and how SnapRAID knows it. Choosing them again from the
// settings as they are now would format a parity pool's disks with
// another filesystem, or swap their names, which formats them too.
func keepWhatWasMade(ctx context.Context, obj *store.Object[PoolSpec, PoolStatus]) {
	was, ok := store.Previous(ctx, obj)
	s := &obj.Spec
	if !ok || was.Type != s.Type {
		return
	}
	if s.FileSystem == "" {
		s.FileSystem = was.FileSystem
	}
	if s.Layout == "" {
		s.Layout = was.Layout
	}
	if s.Import == nil {
		s.Import = was.Import
	}
	for i := range s.Disks {
		j := slices.IndexFunc(was.Disks, func(d PoolDisk) bool { return d.Serial == s.Disks[i].Serial })
		if j < 0 {
			continue
		}
		if s.Disks[i].Role == "" {
			s.Disks[i].Role = was.Disks[j].Role
		}
		if s.Disks[i].Slot == "" && s.Type == TypeParity {
			s.Disks[i].Slot = was.Disks[j].Slot
		}
	}
}

func validatePool(ctx context.Context, obj, old *store.Object[PoolSpec, PoolStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	bad := func(path, reason string) {
		fields = append(fields, i18n.Field(path, i18n.ErrBadValue, "reason", reason))
	}
	if !poolNamePattern.MatchString(s.Name) {
		bad("spec.name", "use up to 32 lowercase letters, digits and _, starting with a letter")
	}
	data, parity, spares := 0, 0, 0
	serials, slots := map[string]bool{}, map[string]bool{}
	for i, d := range s.Disks {
		p := fmt.Sprintf("spec.disks[%d]", i)
		if serials[d.Serial] {
			bad(p+".serial", "the disk is in the pool twice")
		}
		serials[d.Serial] = true
		switch d.Role {
		case RoleData:
			data++
		case RoleParity:
			parity++
			if s.Type != TypeParity {
				bad(p+".role", "only a parity pool has parity disks")
			}
		case RoleSpare:
			spares++
			if s.Type != TypeMD {
				bad(p+".role", "only an mdadm array keeps spares")
			}
		}
		if s.Type == TypeParity {
			if !slotPattern.MatchString(d.Slot) || slots[d.Slot] {
				bad(p+".slot", "each disk of a parity pool needs a name of its own, such as disk1")
			}
			slots[d.Slot] = true
			if len(memberMountName(s.Name, d.Slot)) > 64 {
				bad(p+".slot", "the pool's name and the disk's are too long together")
			}
		}
		if d.Partition > 0 && s.Import == nil {
			bad(p+".partition", "only disks taken in name a partition")
		}
		switch {
		case d.Encrypted && s.EncryptionKey == "":
			bad(p+".encrypted", "an encrypted disk is opened with the pool's key, which the pool needs")
		case d.Encrypted && s.Type == TypeMD:
			bad(p+".encrypted", "an mdadm array's disks aren't opened one by one")
		case d.Encrypted && s.Type != TypeParity && s.Import == nil:
			bad(p+".encrypted", "only a parity pool encrypts the disks it formats")
		case d.Joined && !d.Encrypted && s.EncryptionKey != "":
			bad(p+".encrypted", "a disk that joins a pool whose disks are encrypted is encrypted with its key")
		}
		switch {
		case d.Joined && (s.Import == nil || s.Type != TypeBtrfs && s.Type != TypeZFS):
			bad(p+".joined", "only a disk that joins a Btrfs or ZFS pool taken in is the pool's to format")
		case d.Joined && old == nil:
			bad(p+".joined", "a pool takes in the disks it is made with; a disk joins it later")
		}
		if d.FileSystem == "zfs" && (s.Type != TypeParity || s.Import == nil || d.Role != RoleData) {
			bad(p+".fileSystem", "only a data disk of a parity pool taken in is a ZFS pool of its own")
		}
		if d.ZPool != "" && (d.FileSystem != "zfs" || !system.ValidZPoolName(d.ZPool)) {
			bad(p+".zpool", "it names the ZFS pool of a data disk formatted with ZFS")
		}
	}
	if s.EncryptionKey != "" && s.Type == TypeMD {
		bad("spec.encryptionKey", "an mdadm array's disks aren't opened one by one")
	}
	if s.Type == TypeParity {
		if parity > 6 {
			bad("spec.disks", "a parity pool has at most 6 parity disks")
		}
		if s.Layout != "" {
			bad("spec.layout", "a parity pool's layout is its parity disks")
		}
	} else if minimum, ok := minDisks(s.Type, s.Layout); !ok {
		bad("spec.layout", "the layout isn't one a "+s.Type+" pool has")
	} else if data < minimum && s.Import == nil {
		// A pool taken in is what it is on its disks, even without one.
		bad("spec.disks", fmt.Sprintf("the %s layout needs at least %d disks", s.Layout, minimum))
	}
	if data == 0 {
		bad("spec.disks", "a pool needs a disk that holds its data")
	}
	switch s.FileSystem {
	case "":
	case "btrfs":
		if s.Type == TypeMD {
			bad("spec.fileSystem", "an mdadm array holds xfs or ext4; for Btrfs across disks, make a Btrfs pool")
		}
		if s.Type != TypeParity && s.Type != TypeMD {
			bad("spec.fileSystem", "only an mdadm array or a parity pool's disks take a filesystem of their own")
		}
	default:
		if s.Type != TypeParity && s.Type != TypeMD {
			bad("spec.fileSystem", "only an mdadm array or a parity pool's disks take a filesystem of their own")
		}
	}
	switch {
	case s.Compression == "":
	case s.Type == TypeBtrfs && slices.Contains([]string{"zstd", "lzo", "none"}, s.Compression):
	case s.Type == TypeZFS && slices.Contains([]string{"lz4", "zstd", "none"}, s.Compression):
	default:
		bad("spec.compression", "the pool's type doesn't compress that way")
	}
	if s.Type != TypeParity && (s.Sync.Every != "" || len(s.Exclude) > 0 || s.Cache != nil) {
		bad("spec.sync", "parity, exclusions and a cache are a parity pool's")
	}
	for _, sch := range []struct {
		path string
		s    system.Schedule
	}{{"spec.scrub", s.Scrub}, {"spec.sync", s.Sync}} {
		if sch.s.Every != "" {
			if err := sch.s.Validate(); err != nil {
				bad(sch.path, err.Error())
			}
		}
	}
	for i, e := range s.Exclude {
		if strings.ContainsAny(e, "\n\r\x00") || e == "" || len(e) > 200 {
			bad(fmt.Sprintf("spec.exclude[%d]", i), "a pattern is one line")
		}
	}
	if imp := s.Import; imp != nil {
		switch {
		case imp.Source == "mdadm" && (s.Type != TypeMD || !system.ValidMDUUID(imp.ArrayUUID)):
			bad("spec.import.arrayUuid", "an mdadm array is taken in by its UUID, as an mdadm pool")
		case imp.Source == "zfs" && (s.Type != TypeZFS || !system.ValidZPoolName(imp.ZPool)):
			bad("spec.import.zpool", "a ZFS pool is taken in by its name, as a ZFS pool")
		case imp.Source == "zfs" && imp.ZPool != s.Name:
			bad("spec.name", "a ZFS pool keeps its name when it is taken in")
		case imp.Source == "btrfs" && s.Type != TypeBtrfs:
			bad("spec.import.source", "a Btrfs filesystem is taken in as a Btrfs pool")
		case (imp.Source == "unraid" || imp.Source == "disks") && s.Type != TypeParity:
			bad("spec.import.source", "an Unraid array or disks with filesystems of their own are taken in as a parity pool")
		}
		// The disks a pool takes in keep the filesystems they have; a disk
		// that joins it later is the pool's to format.
		if s.Type == TypeParity && old == nil {
			for i, d := range s.Disks {
				if d.Role == RoleData && d.FileSystem == "" {
					bad(fmt.Sprintf("spec.disks[%d].fileSystem", i), "say which filesystem the disk keeps")
				}
			}
		}
	}
	if old != nil {
		if s.Name != old.Spec.Name {
			bad("spec.name", "a pool's name can't change")
		}
		if s.Type != old.Spec.Type {
			bad("spec.type", "a pool's type can't change")
		}
		if (s.Import == nil) != (old.Spec.Import == nil) {
			bad("spec.import", "whether a pool took disks in can't change")
		}
		switch {
		case s.FileSystem == old.Spec.FileSystem:
		case s.Type != TypeParity:
			bad("spec.fileSystem", "the filesystem on an array can't change")
		case !(old.Spec.ReadOnly && s.ReadOnly):
			// A parity pool formats its disks and its parity disks with it,
			// so another one would format them again. A pool taken in that
			// is still read-only has formatted none of them yet.
			bad("spec.fileSystem", "the filesystem on a parity pool's disks can't change")
		}
		if !old.Spec.ReadOnly && s.ReadOnly && s.Import == nil {
			bad("spec.readOnly", "only a pool that took disks in is read-only")
		}
		// A pool taken in that is read-only yet has written nothing with its
		// key, so a key mistyped can be given again.
		if s.EncryptionKey != old.Spec.EncryptionKey && !(old.Spec.ReadOnly && s.ReadOnly) {
			bad("spec.encryptionKey", "the key its disks are encrypted with can't change once the pool is writable")
		}
		if s.Type == TypeParity {
			if reason := parityDiskChange(old.Spec.Disks, s.Disks); reason != "" {
				bad("spec.disks", reason)
			}
		}
		// What a disk holds is what it held: a disk said to hold nothing of
		// its own would be formatted.
		for i, d := range s.Disks {
			j := slices.IndexFunc(old.Spec.Disks, func(o PoolDisk) bool { return o.Serial == d.Serial })
			if j < 0 {
				continue
			}
			o := old.Spec.Disks[j]
			if d.FileSystem != o.FileSystem || d.Partition != o.Partition || d.Encrypted != o.Encrypted || d.ZPool != o.ZPool || d.Joined != o.Joined {
				bad(fmt.Sprintf("spec.disks[%d]", i), "a disk's filesystem, partition and encryption can't change")
			}
			// A parity pool's disk is mounted, labelled and known to SnapRAID
			// by its name, and holds files or parity by its role: another
			// name would have it formatted, and another role would put
			// parity among the files or the files among the parity.
			if s.Type == TypeParity && d.Slot != o.Slot {
				bad(fmt.Sprintf("spec.disks[%d].slot", i), "a parity pool's disk keeps its name, "+o.Slot)
			}
			if s.Type == TypeParity && d.Role != o.Role {
				bad(fmt.Sprintf("spec.disks[%d].role", i), "a parity pool's disk keeps its role, "+o.Role)
			}
		}
	} else if s.ReadOnly && s.Import == nil {
		bad("spec.readOnly", "only a pool that takes disks in starts read-only")
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return checkPoolAgainstOthers(ctx, obj)
}

// parityDiskChange says what is wrong with how a parity pool's disks
// changed, if anything. SnapRAID's content files list every data disk, and
// it numbers its parity levels in order, so a data disk keeps its place
// until it is replaced and only the highest parity level goes.
func parityDiskChange(old, now []PoolDisk) string {
	slots := func(disks []PoolDisk, role string) []string {
		var out []string
		for _, d := range disks {
			if d.Role == role || role == RoleData && d.Role == "" {
				out = append(out, d.Slot)
			}
		}
		return out
	}
	data := slots(now, RoleData)
	for _, slot := range slots(old, RoleData) {
		if !slices.Contains(data, slot) {
			return "the data disk " + slot + " holds its own files, so it leaves the pool only by being replaced"
		}
	}
	was, is := slots(old, RoleParity), slots(now, RoleParity)
	if n := min(len(was), len(is)); !slices.Equal(was[:n], is[:n]) {
		return "the parity disks keep their levels, so only the highest parity level leaves"
	}
	return ""
}

// checkPoolAgainstOthers holds a pool to the rest: its cache is another
// pool, one that can take it. Whether ZFS is allowed is the plan's to say,
// since installing it is what an admin allows.
func checkPoolAgainstOthers(ctx context.Context, obj *store.Object[PoolSpec, PoolStatus]) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	s := obj.Spec
	if c := s.Cache; c != nil {
		cache, err := Pool.Get(ctx, rd, c.Pool)
		switch {
		case err != nil || cache.Deleted():
			return i18n.Invalid(i18n.Field("spec.cache.pool", i18n.ErrBadValue, "reason", "the cache's pool doesn't exist"))
		case cache.ID == obj.ID:
			return i18n.Invalid(i18n.Field("spec.cache.pool", i18n.ErrBadValue, "reason", "a pool can't be its own cache"))
		case cache.Spec.Type == TypeParity:
			return i18n.Invalid(i18n.Field("spec.cache.pool", i18n.ErrBadValue, "reason", "a cache is a Btrfs, mdadm or ZFS pool"))
		case cache.Spec.ReadOnly:
			return i18n.Invalid(i18n.Field("spec.cache.pool", i18n.ErrBadValue, "reason", "the cache's pool is read-only"))
		}
	}
	return nil
}

// VolumeSpec is a volume on a pool.
type VolumeSpec struct {
	Pool store.ID `json:"pool" doc:"The pool the volume is on"`
	Name string   `json:"name" pattern:"^[a-z0-9][a-z0-9_.-]{0,62}$" doc:"The volume's name" example:"media"`
	// Purpose says what the volume holds, which also picks where on its
	// pool it is.
	Purpose capabilities.VolumePurpose `json:"purpose" enum:"share,app,vm,backup" doc:"What the volume holds: a share's files, an app's data, a VM's disks or backups"`
	// QuotaBytes caps a Btrfs or ZFS volume.
	QuotaBytes int64 `json:"quotaBytes,omitempty" minimum:"0" doc:"A Btrfs or ZFS volume's quota, in bytes; none when 0"`
	// Compression is a ZFS volume's; the pool's when empty.
	Compression string `json:"compression,omitempty" enum:"zstd,lz4,lzo,none" doc:"A ZFS volume's compression; the pool's when empty"`
	// NoCopyOnWrite turns copy-on-write off, for disk images and databases.
	NoCopyOnWrite bool `json:"noCopyOnWrite,omitempty" doc:"Turn copy-on-write off, for disk images and databases; on for VM volumes"`
	// FileOwner and Mode are the volume's top directory's.
	FileOwner system.Owner `json:"fileOwner,omitzero" doc:"The user and group that own the volume's top directory; root when empty"`
	Mode      uint32       `json:"mode,omitempty" minimum:"0" maximum:"1023" doc:"The permission bits of its top directory; 0755 when 0"`
	// Existing is a directory of the pool that becomes the volume as it
	// is, as data an import takes in place.
	Existing string `json:"existing,omitempty" doc:"A directory of the pool that becomes the volume as it is, with its data"`
	// KeepOwner leaves an Existing directory's own owner and permissions
	// rather than giving it FileOwner and Mode.
	KeepOwner bool `json:"keepOwner,omitempty" doc:"Whether a directory that becomes the volume as it is keeps its own owner and permissions too"`
	// Kept marks a volume whose owner is gone and whose data was kept: it
	// stays, out of reach of what used it, until someone deletes it.
	Kept bool `json:"kept,omitempty" doc:"Whether the volume's owner is gone and its data was kept"`
	// KeptFrom is the resource it was made for.
	KeptFrom store.ID `json:"keptFrom,omitempty" doc:"The resource the kept volume was made for"`
}

// VolumeStatus is what Racksail last saw of a volume.
type VolumeStatus struct {
	store.Status
	Path       string                     `json:"path,omitempty" doc:"Where the volume is on the server"`
	Dataset    string                     `json:"dataset,omitempty" doc:"A ZFS volume's dataset"`
	UsedBytes  int64                      `json:"usedBytes,omitempty" doc:"What its data takes, in bytes, for Btrfs and ZFS volumes"`
	QuotaBytes int64                      `json:"quotaBytes,omitempty" doc:"Its quota in bytes"`
	Snapshots  []agent.VolumeSnapshotInfo `json:"snapshots,omitempty" doc:"Its snapshots, oldest first"`
}

// SnapshotInput names a snapshot to take.
type SnapshotInput struct {
	Name string `json:"name,omitempty" pattern:"^[A-Za-z0-9][A-Za-z0-9_.:-]{0,99}$" doc:"The snapshot's name; the time when empty"`
}

// SnapshotNameInput names a snapshot.
type SnapshotNameInput struct {
	Name string `json:"name" pattern:"^[A-Za-z0-9][A-Za-z0-9_.:-]{0,99}$" doc:"The snapshot's name"`
}

// RestoreInput restores a volume from a snapshot.
type RestoreInput struct {
	Name string `json:"name" pattern:"^[A-Za-z0-9][A-Za-z0-9_.:-]{0,99}$" doc:"The snapshot's name"`
	// Confirm is the volume's name.
	Confirm string `json:"confirm" minLength:"1" doc:"The volume's name, typed to confirm that what it holds now is replaced"`
}

// Volume is storage.volume.
var Volume = store.Define[VolumeSpec, VolumeStatus](store.KindInfo{
	Name: "storage.volume", Prefix: "vol", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeReseller, store.ScopeAccount},
	Title: "Volume", Plural: "volumes",
	Description: "A place on a pool for a share's files, an app's data, a VM's disks or backups: a Btrfs subvolume or ZFS dataset with its own quota and " +
		"snapshots, or a directory on a pool without them. A volume made for a resource belongs where that resource does.",
	Indexes: []store.Index{{Name: "pool", Path: "pool"}, {Name: "purpose", Path: "purpose"}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskHigh},
	Backup: store.Backup{ArchiveExclude: true, ArchiveReason: "The archive carries what a volume holds as the data of the share, app or virtual machine that keeps it there, " +
		"which that module exports; a volume for backups holds backups, which an archive never takes."},
	Actions: []store.Action{
		{
			Name: "snapshot", Title: "Take a snapshot", ChangeTitle: "Take a snapshot of a volume", Summary: "Take a snapshot of the volume",
			Description: "Keeps the volume's data as it is now, read-only, until the snapshot is deleted. Snapshots take space only for what changes after them.",
			Risk:        store.RiskLow, Input: SnapshotInput{}, Past: "snapshotted",
		},
		{
			Name: "restore_snapshot", Title: "Restore a snapshot", ChangeTitle: "Restore a volume's snapshot", Summary: "Put the volume back as a snapshot has it",
			Description: "Replaces what the volume holds with what a snapshot holds. What was written after the snapshot is lost, and on ZFS so are later snapshots. " +
				"Stop what uses the volume first.",
			Risk: store.RiskHigh, Input: RestoreInput{}, Destructive: true, Past: "snapshot_restored",
		},
		{
			Name: "delete_snapshot", Title: "Delete a snapshot", ChangeTitle: "Delete a volume's snapshot", Summary: "Delete one of the volume's snapshots",
			Description: "Deletes a snapshot, freeing the space it kept.",
			Risk:        store.RiskMedium, Input: SnapshotNameInput{}, Destructive: true, Past: "snapshot_deleted",
		},
	},
	UI: store.UIHints{
		Icon: "folder", TitleField: "name", SubtitleField: "purpose",
		Columns: []store.Column{{Field: "spec.pool", Format: "link"}, {Field: "spec.purpose", Format: "badge"}, {Field: "status.usedBytes", Format: "bytes"}, {Field: "spec.quotaBytes", Format: "bytes"}},
		Fields: map[string]store.FieldHint{
			"pool": {Widget: "resource", Kind: "storage.pool", CreateOnly: true}, "name": {CreateOnly: true}, "purpose": {CreateOnly: true},
			"quotaBytes": {Widget: "size"}, "existing": {Advanced: true, CreateOnly: true}, "kept": {Advanced: true}, "keptFrom": {Advanced: true},
			"fileOwner": {Advanced: true}, "mode": {Advanced: true},
		},
	},
})

// The validators of pools and volumes read other pools and volumes, so they
// are attached once the kinds exist.
func init() {
	Pool.WithValidator(validatePool)
	Volume.WithValidator(validateVolume)
}

func validateVolume(ctx context.Context, obj, old *store.Object[VolumeSpec, VolumeStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	bad := func(path, reason string) {
		fields = append(fields, i18n.Field(path, i18n.ErrBadValue, "reason", reason))
	}
	if !volumeNameRe.MatchString(s.Name) {
		bad("spec.name", "use lowercase letters, digits, ., - and _")
	}
	switch s.Purpose {
	case capabilities.VolumeShare, capabilities.VolumeApp, capabilities.VolumeVM, capabilities.VolumeBackup:
	default:
		bad("spec.purpose", "a volume holds a share's files, an app's data, a VM's disks or backups")
	}
	if s.Mode > 0o1777 || s.Mode&0o6000 != 0 {
		bad("spec.mode", "the mode is permission bits, without set-ID bits")
	}
	if old != nil {
		if s.Pool != old.Spec.Pool {
			bad("spec.pool", "a volume can't move to another pool")
		}
		if s.Name != old.Spec.Name || s.Purpose != old.Spec.Purpose || s.Existing != old.Spec.Existing {
			bad("spec.name", "a volume's name, purpose and place can't change")
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	pool, err := Pool.Get(ctx, rd, s.Pool)
	if err != nil || pool.Deleted() {
		return i18n.Invalid(i18n.Field("spec.pool", i18n.ErrBadValue, "reason", "the pool doesn't exist"))
	}
	if s.QuotaBytes > 0 && !supportsQuotas(pool.Spec) {
		return ErrNoQuotas.New("type", pool.Spec.Type, "pool", pool.Spec.Name)
	}
	if s.Compression != "" && pool.Spec.Type != TypeZFS {
		return i18n.Invalid(i18n.Field("spec.compression", i18n.ErrBadValue, "reason", "only a ZFS volume has a compression of its own"))
	}
	if s.Existing != "" && (!strings.HasPrefix(s.Existing, poolMount(pool.Spec.Name)+"/") || strings.Contains(s.Existing, "..")) {
		return i18n.Invalid(i18n.Field("spec.existing", i18n.ErrBadValue, "reason", "it must be a directory of the pool"))
	}
	if old == nil && pool.Spec.ReadOnly && s.Existing == "" {
		return ErrPoolReadOnly.New("pool", pool.Spec.Name)
	}
	// Two volumes never share a place.
	path := volumeLocation(pool.Spec, obj.Labels[capabilities.OwnerLabel], s)
	others, _, err := Volume.List(ctx, rd, store.Query{Index: map[string]string{"pool": string(s.Pool)}, Limit: store.MaxLimit})
	if err != nil {
		return err
	}
	for _, o := range others {
		if o.ID != obj.ID && !o.Deleted() && volumeLocation(pool.Spec, o.Labels[capabilities.OwnerLabel], o.Spec) == path {
			return i18n.Invalid(i18n.Field("spec.name", i18n.ErrBadValue, "reason", "another volume of the pool is there already"))
		}
	}
	return nil
}

// volumeLocation is where a volume is on its pool.
func volumeLocation(pool PoolSpec, owner string, s VolumeSpec) string {
	if s.Existing != "" {
		return s.Existing
	}
	if owner == "" && s.Kept {
		// A kept volume stays where its data is.
		owner = string(s.KeptFrom)
	}
	return volumePath(pool.Name, string(s.Purpose), store.ID(owner), s.Name)
}

// supportsQuotas reports whether a pool's volumes can have quotas.
func supportsQuotas(p PoolSpec) bool {
	return p.Type == TypeBtrfs || p.Type == TypeZFS || (p.Type == TypeMD && p.FileSystem == "btrfs")
}

// supportsSnapshots reports whether a pool's volumes can have snapshots.
func supportsSnapshots(p PoolSpec) bool { return supportsQuotas(p) }

// SettingsSpec is how the storage module watches the disks.
type SettingsSpec struct {
	// Monitoring has smartd watch every disk and run self-tests.
	Monitoring bool `json:"monitoring" doc:"Whether smartd watches every disk and runs self-tests on schedule"`
	// ShortTest and LongTest are how often disks test themselves.
	ShortTest string `json:"shortTest,omitempty" enum:"daily,weekly,off" doc:"How often disks run their short self-test"`
	LongTest  string `json:"longTest,omitempty" enum:"weekly,monthly,off" doc:"How often disks run their long self-test"`
	// TestHour is a pointer because midnight, 0, is an hour to choose.
	TestHour *int `json:"testHour,omitempty" minimum:"0" maximum:"23" doc:"The hour self-tests start at"`
	// TemperatureWarnC and TemperatureCritC are the temperatures of a disk
	// that are a warning and critical, unless the disk says otherwise.
	TemperatureWarnC int `json:"temperatureWarnC,omitempty" minimum:"30" maximum:"80" doc:"The temperature of a disk that is a warning, in °C; for an NVMe drive, which runs warmer, it is 20 °C more"`
	TemperatureCritC int `json:"temperatureCritC,omitempty" minimum:"35" maximum:"90" doc:"The temperature of a disk that is critical, in °C; for an NVMe drive, which runs warmer, it is 20 °C more"`
	// CapacityWarnPercent is how full a pool may get before it needs
	// attention, and ForecastWarnDays how soon it may fill.
	CapacityWarnPercent int `json:"capacityWarnPercent,omitempty" minimum:"50" maximum:"99" doc:"How full a pool gets before it needs attention, in percent"`
	ForecastWarnDays    int `json:"forecastWarnDays,omitempty" minimum:"1" maximum:"365" doc:"How soon a pool may fill, at the pace it grows, before it needs attention, in days"`
}

// SettingsStatus is what Racksail last saw of disk monitoring.
type SettingsStatus struct {
	store.Status
}

// Settings is storage.settings.
var Settings = store.Define[SettingsSpec, SettingsStatus](store.KindInfo{
	Name: "storage.settings", Prefix: "stset", Scope: store.ScopeServer, Singleton: true,
	Title: "Storage settings", Plural: "settings",
	Description: "How Racksail watches the disks: whether smartd runs their self-tests and when, the temperatures that raise alerts, and when a pool " +
		"filling up needs attention.",
	Risks:  store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskLow},
	UI:     store.UIHints{Icon: "settings", Hidden: true},
	Backup: store.Backup{Exclude: true, Reason: "The settings say how this server's hardware is watched; they hold no data."},
}).WithDefaults(defaultSettings).WithValidator(validateSettings)

func defaultSettings(ctx context.Context, obj *store.Object[SettingsSpec, SettingsStatus]) error {
	*obj = store.Object[SettingsSpec, SettingsStatus]{Meta: obj.Meta, Spec: withSettingDefaults(obj.Spec), Status: obj.Status}
	return nil
}

// withSettingDefaults fills in what settings leave out.
func withSettingDefaults(s SettingsSpec) SettingsSpec {
	if s.ShortTest == "" {
		s.ShortTest = "weekly"
	}
	if s.LongTest == "" {
		s.LongTest = "monthly"
	}
	if s.TestHour == nil {
		hour := 2
		s.TestHour = &hour
	}
	if s.TemperatureWarnC == 0 {
		s.TemperatureWarnC = 50
	}
	if s.TemperatureCritC == 0 {
		s.TemperatureCritC = 60
	}
	if s.CapacityWarnPercent == 0 {
		s.CapacityWarnPercent = 85
	}
	if s.ForecastWarnDays == 0 {
		s.ForecastWarnDays = 30
	}
	return s
}

// defaultSettingsSpec is what applies while nobody saved settings.
var defaultSettingsSpec = withSettingDefaults(SettingsSpec{Monitoring: true})

func validateSettings(ctx context.Context, obj, old *store.Object[SettingsSpec, SettingsStatus]) error {
	s := withSettingDefaults(obj.Spec)
	if s.TemperatureWarnC >= s.TemperatureCritC {
		return i18n.Invalid(i18n.Field("spec.temperatureCritC", i18n.ErrBadValue, "reason", "it must be above the warning temperature"))
	}
	return nil
}

// smartd returns how smartd watches the disks.
func (s SettingsSpec) smartd() system.SmartdConfig {
	s = withSettingDefaults(s)
	return system.SmartdConfig{ShortTest: s.ShortTest, LongTest: s.LongTest, Hour: *s.TestHour, WarnC: s.TemperatureWarnC, CritC: s.TemperatureCritC}
}
