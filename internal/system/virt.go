package system

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Virt runs virtual machines and system containers with Incus. Racksail
// manages the instances whose config names the resource they belong to
// (InstanceOwnerKey) and leaves every other instance alone.
type Virt interface {
	// Status says whether Incus answers, its version, its storage pools
	// and where it listens for migrations.
	Status(ctx context.Context) (VirtStatus, error)
	// EnsurePool makes a storage pool for instances' disks unless one of
	// that name is there, and reports whether it made one.
	EnsurePool(ctx context.Context, pool VirtPool) (bool, error)
	// DeletePool removes a storage pool that nothing uses any more. A pool
	// that isn't there is no error; one that still holds disks is refused.
	DeletePool(ctx context.Context, name string) (bool, error)
	// Instances lists the instances Racksail manages.
	Instances(ctx context.Context) ([]Instance, error)
	// Instance returns one instance with its state, or ErrNotFound.
	Instance(ctx context.Context, name string) (Instance, error)
	// Image says what making an instance from an image server's image
	// downloads: the image's size, and whether Incus keeps it already, as it
	// does once an instance was made from it.
	Image(ctx context.Context, src InstanceSource, t InstanceType) (ImageInfo, error)
	// CreateInstance makes an instance as spec says, from its source, and
	// leaves it stopped. A copy has exactly spec's config and devices, none
	// of the instance it copies that spec doesn't name. An instance made
	// from a backup is ImportInstance's to make.
	CreateInstance(ctx context.Context, spec InstanceSpec) error
	// UpdateInstance gives an instance spec's config, devices and volumes,
	// and drops every config key besides them that Incus doesn't keep for
	// itself. A running instance whose change can't be applied while it
	// runs is restarted, which UpdateNeedsRestart predicts.
	UpdateInstance(ctx context.Context, spec InstanceSpec) error
	// DeleteInstance removes an instance, stopping it first, with its
	// snapshots and the volumes made for it.
	DeleteInstance(ctx context.Context, name string) error
	// SetInstanceState starts, stops, restarts, freezes or unfreezes an
	// instance.
	SetInstanceState(ctx context.Context, name string, change StateChange) error
	// CreateSnapshot takes a snapshot of an instance and, under the same
	// name, of each volume made for it, so the snapshot keeps every disk.
	CreateSnapshot(ctx context.Context, name string, snap SnapshotRequest) error
	// RestoreSnapshot puts an instance back as one of its snapshots has it,
	// and its volumes as their snapshots of that name have them, refusing a
	// snapshot whose config or devices Racksail wouldn't give the instance,
	// since restoring it would bring them back.
	RestoreSnapshot(ctx context.Context, name, snapshot string) error
	// DeleteSnapshot removes one of an instance's snapshots, with its
	// volumes' of that name.
	DeleteSnapshot(ctx context.Context, name, snapshot string) error
	// ExportInstance writes a backup of an instance, without its
	// snapshots, as a compressed tarball at req.Path, and one of each
	// volume req.Volumes names at the path it gives.
	ExportInstance(ctx context.Context, req ExportRequest) error
	// ImportInstance makes a stopped instance for req.Owner from a backup,
	// one ExportInstance wrote or another Incus server's, with its disks in
	// req.Pool. Only what InstanceSpec allows comes with it: before
	// anything can start it, every config key Racksail doesn't set and
	// Incus doesn't keep for itself is dropped, as is every device Racksail
	// wouldn't attach, its profiles and its snapshots. A backup whose
	// instance has no root disk left, or would still map the server's root
	// user, is refused, and what it made removed. It answers what it
	// dropped.
	ImportInstance(ctx context.Context, req ImportRequest) (ImportResult, error)
	// WriteDisk converts a disk image into one of a stopped instance's
	// disks, replacing what the disk held.
	WriteDisk(ctx context.Context, req DiskWrite) error
	// ReadDisk writes one of an instance's disks to a file, as raw or
	// qcow2: as it is while the instance is stopped, or as one of its
	// snapshots has it while it runs.
	ReadDisk(ctx context.Context, req DiskRead) error
	// DiskImage says what a disk image file is: its format and the size
	// of the disk it holds.
	DiskImage(ctx context.Context, path string) (DiskImageInfo, error)
	// Console connects to an instance's text console, or to its screen,
	// which speaks the SPICE protocol.
	Console(ctx context.Context, name string, kind ConsoleKind) (Console, error)
	// SendInstance gets an instance ready to move to another server, which
	// pulls it with what this answers. Incus listens on req.Listen for it
	// until the move is done.
	SendInstance(ctx context.Context, name string, req MigrationSend) (MigrationSource, error)
	// ReceiveInstance pulls an instance from the server src describes and
	// makes it here as spec says.
	ReceiveInstance(ctx context.Context, spec InstanceSpec, src MigrationSource) error
	// CompleteSend finishes moving an instance away once the receiving
	// server has it, deleting the copy here, even when this server no
	// longer knows of the move, as after its agent restarted. Once no move
	// is left, Incus stops answering other servers.
	CompleteSend(ctx context.Context, name string) error
	// AbortSend gives up moving an instance away, keeping it here; once no
	// move is left, Incus stops answering other servers.
	AbortSend(ctx context.Context, name string) error
}

// MigrationPort is where Incus answers the server a machine moves to, on
// the sending server's address in the cluster, while the move lasts. It is
// the VMs module's own, apart from the panel's 8443 and the agents' hub's
// 8444, and the cluster's servers reach each other on it.
const MigrationPort = 8446

// ExportRequest asks for an instance's backup.
type ExportRequest struct {
	// Name is the instance.
	Name string `json:"name" doc:"The instance"`
	// Path is where its backup goes.
	Path string `json:"path" doc:"Where the instance's backup goes"`
	// Volumes are the volumes made for it to back up beside it, each to a
	// file of its own.
	Volumes []VolumeFile `json:"volumes,omitempty" doc:"The volumes made for it to back up too, each to a file of its own"`
}

// VolumeFile is a backup of one of an instance's volumes.
type VolumeFile struct {
	// Volume is the volume's name in the pool, which starts with the
	// instance's name.
	Volume string `json:"volume" doc:"The volume's name in the pool"`
	Path   string `json:"path" doc:"Its backup's file"`
}

// ImportRequest asks for an instance to be made from a backup.
type ImportRequest struct {
	// Name is the instance's name, whatever the backup calls it.
	Name string `json:"name" doc:"The instance's name"`
	// Pool is the storage pool its disks go in.
	Pool string `json:"pool" doc:"The storage pool its disks go in"`
	// Path is the backup's file.
	Path string `json:"path" doc:"The backup's file"`
	// Owner is the resource the instance belongs to.
	Owner string `json:"owner" doc:"The resource the instance belongs to"`
	// Volumes are its volumes' backups, made into its volumes first.
	Volumes []VolumeFile `json:"volumes,omitempty" doc:"Backups of its volumes, made into its volumes before it"`
	// HostDevices are the addresses of the PCI devices the server needs, as
	// MachineFacts.HostDevices lists them. A virtual machine's devices that
	// would pass one through are left out, as LeftOut finds them.
	HostDevices []string `json:"hostDevices,omitempty" doc:"The PCI devices the server needs, whose passthrough is left out"`
}

// ValidVolumeFiles checks that volume backups name volumes of an instance,
// each once.
func ValidVolumeFiles(instance string, files []VolumeFile) error {
	seen := map[string]bool{}
	for _, f := range files {
		if !ValidInstanceName(f.Volume) || !strings.HasPrefix(f.Volume, instance+"-") || seen[f.Volume] {
			return fmt.Errorf("%q isn't a volume of %s named once", f.Volume, instance)
		}
		seen[f.Volume] = true
		if !path.IsAbs(f.Path) || path.Clean(f.Path) != f.Path {
			return fmt.Errorf("%q isn't an absolute path", f.Path)
		}
	}
	return nil
}

// ImportResult says what of a backup didn't come with the instance made
// from it.
type ImportResult struct {
	// Dropped names what was left out: config keys, such as
	// config raw.lxc, devices, profiles and snapshots.
	Dropped []string `json:"dropped,omitempty" doc:"What of the backup was left out, such as config raw.lxc or device hostfs"`
}

// IncusConfig reports whether Incus keeps a config key of an instance for
// itself, such as volatile.eth0.hwaddr or image.os, which updates leave as
// Incus has them.
func IncusConfig(k string) bool {
	return strings.HasPrefix(k, "volatile.") || strings.HasPrefix(k, "image.")
}

// PassedThrough is the address of the PCI device a device of a virtual
// machine passes through to it, as a PCI device or a graphics card does.
func PassedThrough(d Device) (string, bool) {
	switch d["type"] {
	case "pci":
		return d["address"], true
	case "gpu":
		return d["pci"], true
	}
	return "", false
}

// LeftOut lists what an instance made from a backup has that importing it
// leaves out: what Unmanaged finds, and the devices that would pass through
// to a virtual machine a PCI device at one of hostDevices, which the server
// needs. Only a virtual machine has its devices to itself: a system
// container shares its graphics cards with the server.
func LeftOut(in Instance, hostDevices []string) (keys, devices []string) {
	keys, devices = Unmanaged(in)
	if in.Type != InstanceVM {
		return keys, devices
	}
	for name, d := range in.Devices {
		if a, ok := PassedThrough(d); ok && slices.Contains(hostDevices, a) && !slices.Contains(devices, name) {
			devices = append(devices, name)
		}
	}
	slices.Sort(devices)
	return keys, devices
}

// Unmanaged lists what an instance, or one of its snapshots, has beyond what
// Racksail allows: config keys it doesn't set and Incus doesn't keep for
// itself, such as security.privileged or raw.lxc, keys with values it
// wouldn't set, and devices it wouldn't attach, such as a directory of the
// server, a volume of another instance or a network card of another kind.
// Whatever an instance is made from, Racksail runs it only once Unmanaged
// finds nothing.
func Unmanaged(in Instance) (keys, devices []string) {
	for k, v := range in.Config {
		switch {
		case k == InstanceOwnerKey:
			if !userValuePattern.MatchString(v) || len(v) > 100 {
				keys = append(keys, k)
			}
		case IncusConfig(k):
		case userConfigPattern.MatchString(k):
			if len(v) > 1000 {
				keys = append(keys, k)
			}
		default:
			if check, ok := instanceConfig[k]; !ok || check(in.Type, v) != nil {
				keys = append(keys, k)
			}
		}
	}
	s := InstanceSpec{Name: in.Name, Type: in.Type, Pool: in.Pool}
	// A disk device may only attach the volumes made for the instance.
	volumes := map[string]VolumeSpec{}
	for _, v := range in.Volumes {
		if strings.HasPrefix(v.Name, in.Name+"-") && ValidInstanceName(v.Name) {
			volumes[v.Name] = v
		}
	}
	used := map[string]bool{}
	for name, d := range in.Devices {
		if !devicePattern.MatchString(name) || s.checkDevice(name, d, volumes, used) != nil {
			devices = append(devices, name)
		}
	}
	slices.Sort(keys)
	slices.Sort(devices)
	return keys, devices
}

// RootDisk reports whether an instance's devices give it the one root disk
// it boots from, in its pool.
func RootDisk(devices map[string]Device, pool string) bool {
	roots := 0
	for _, d := range devices {
		if d["type"] == "disk" && d["path"] == "/" && d["source"] == "" && d["pool"] == pool && pool != "" {
			roots++
		}
	}
	return roots == 1
}

// RootMapped reports whether an Incus ID map, as volatile.idmap.next and
// volatile.idmap.current hold it, maps the server's root user or group
// into a container, which would make the container's root the server's.
// A map that can't be read counts as one that does.
func RootMapped(idmap string) bool {
	if idmap == "" {
		return false
	}
	var entries []struct {
		HostID   int64 `json:"Hostid"`
		MapRange int64 `json:"Maprange"`
	}
	if err := json.Unmarshal([]byte(idmap), &entries); err != nil {
		return true
	}
	for _, e := range entries {
		if e.HostID <= 0 && e.HostID+e.MapRange > 0 {
			return true
		}
	}
	return false
}

// Racksail's names in Incus.
const (
	// InstanceOwnerKey holds the ID of the resource an instance belongs
	// to. Racksail manages only the instances that have it.
	InstanceOwnerKey = "user.racksail.owner"
	// DefaultVirtPool is the storage pool of instances whose disks aren't
	// in a pool of their own, on the system disk.
	DefaultVirtPool = "racksail"
	// VirtDir is where the VMs module keeps what isn't inside Incus: the
	// ISO library, uploads, imports and its default storage pool.
	VirtDir = "/srv/racksail/vms"
	// DefaultVirtPoolSource is where the default storage pool keeps
	// instances' disks.
	DefaultVirtPoolSource = "/srv/racksail/vms/pool"
	// VirtPoolsDir is where Incus mounts the folder of each storage pool
	// for itself.
	VirtPoolsDir = "/var/lib/incus/storage-pools"
)

// ErrNoBridge is what starting an instance answers when the bridge one of
// its network cards is on isn't there yet, as while the network module is
// still making it.
var ErrNoBridge = errors.New("the network card's bridge isn't there")

// ImageServers are the image servers instances may be made from. Incus
// checks what it downloads against the SHA-256 sums the server's index
// lists.
var ImageServers = []string{"https://images.linuxcontainers.org"}

// VirtStatus is what Incus says about itself.
type VirtStatus struct {
	Version string     `json:"version" doc:"The version of Incus"`
	Pools   []VirtPool `json:"pools,omitempty" doc:"The storage pools"`
	// Listen is where Incus answers other servers, empty while it only
	// answers on its local socket.
	Listen      string `json:"listen,omitempty" doc:"Where Incus answers other servers, such as 10.0.0.2:8443"`
	Certificate string `json:"certificate,omitempty" doc:"The certificate Incus answers other servers with, in PEM"`
}

// VirtPool is a storage pool for instances' disks.
type VirtPool struct {
	Name string `json:"name" doc:"The pool's name in Incus" example:"racksail"`
	// Driver is btrfs or dir. Empty lets the adapter pick: btrfs when the
	// source is on a Btrfs filesystem, dir otherwise.
	Driver string `json:"driver,omitempty" enum:"btrfs,dir," doc:"How the pool keeps disks: btrfs, or dir for any other filesystem; picked from the source when empty"`
	// Source is the directory the pool keeps its disks in.
	Source string `json:"source" doc:"The directory the pool keeps disks in" example:"/srv/racksail/vms/pool"`
	// UsedBy counts the instances and volumes in it.
	UsedBy int `json:"usedBy,omitempty" doc:"How many instances and volumes it holds"`
}

var (
	virtNamePattern   = lazyregexp.New(`^[a-z][a-z0-9-]{0,61}[a-z0-9]$|^[a-z]$`)
	snapshotPattern   = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
	devicePattern     = lazyregexp.New(`^[a-z][a-z0-9_-]{0,31}$`)
	pciAddressPattern = lazyregexp.New(`^[0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]$`)
	usbIDPattern      = lazyregexp.New(`^[0-9a-f]{4}$`)
	imageAliasPattern = lazyregexp.New(`^[a-z0-9][a-z0-9._-]*(/[a-z0-9][a-z0-9._-]*){0,3}$`)
	virtCPUSetPattern = lazyregexp.New(`^[0-9]{1,4}(-[0-9]{1,4})?(,[0-9]{1,4}(-[0-9]{1,4})?)*$`)
	sizePattern       = lazyregexp.New(`^[1-9][0-9]{0,8}(MiB|GiB|TiB)$`)
	scheduleField     = lazyregexp.New(`^(\*|[0-9]{1,2}(-[0-9]{1,2})?(,[0-9]{1,2}(-[0-9]{1,2})?)*)(/[0-9]{1,2})?$`)
	expiryPattern     = lazyregexp.New(`^[1-9][0-9]{0,3}[HdwmMy]$`)
	snapPatternValue  = lazyregexp.New(`^[A-Za-z0-9._%{}-]{1,63}$`)
	serialPattern     = lazyregexp.New(`^[A-Za-z0-9._:-]{1,64}$`)
)

// ValidInstanceName reports whether name can name an instance: what Incus
// takes and a host name allows.
func ValidInstanceName(name string) bool { return virtNamePattern.MatchString(name) }

// ValidSnapshotName reports whether name can name a snapshot.
func ValidSnapshotName(name string) bool { return snapshotPattern.MatchString(name) }

// ValidPCIAddress reports whether a is a PCI address such as 0000:01:00.0.
func ValidPCIAddress(a string) bool { return pciAddressPattern.MatchString(a) }

// InstanceType is what an instance is.
type InstanceType string

// Instance types, as Incus names them.
const (
	InstanceVM        InstanceType = "virtual-machine"
	InstanceContainer InstanceType = "container"
)

// Device is one of an instance's devices, as Incus writes them: its type
// and its settings.
type Device map[string]string

// InstanceSpec is an instance as Racksail wants it. Only the config keys
// and devices below are allowed, so nothing can make an instance
// privileged, give it raw QEMU or LXC settings, or put a host directory in
// it beyond the media Racksail keeps.
type InstanceSpec struct {
	Name        string       `json:"name" doc:"The instance's name"`
	Type        InstanceType `json:"type" enum:"virtual-machine,container" doc:"A virtual machine or a system container"`
	Description string       `json:"description,omitempty" doc:"What the instance is for"`
	// Owner is the resource the instance belongs to, kept in its config.
	Owner string `json:"owner" doc:"The resource the instance belongs to"`
	// Pool is the storage pool of its root disk and its volumes.
	Pool    string            `json:"pool" doc:"The storage pool its disks are in"`
	Config  map[string]string `json:"config,omitempty" doc:"Incus config keys"`
	Devices map[string]Device `json:"devices,omitempty" doc:"Incus devices, by name"`
	// Volumes are the disks beside the root disk, made in Pool for this
	// instance and attached by the disk devices whose source names them.
	Volumes []VolumeSpec   `json:"volumes,omitempty" doc:"Disks beside the root disk, made for the instance"`
	Source  InstanceSource `json:"source" doc:"What the instance is made from"`
}

// VolumeSpec is a disk made for an instance beside its root disk.
type VolumeSpec struct {
	// Name is the volume's name in the pool, which starts with the
	// instance's name.
	Name string `json:"name" doc:"The volume's name in the pool"`
	// Size is its size, such as 100GiB.
	Size string `json:"size" doc:"The volume's size, such as 100GiB"`
	// Block volumes are disks for virtual machines; filesystem volumes are
	// directories for containers.
	Block bool `json:"block,omitempty" doc:"Whether it is a disk for a virtual machine rather than a directory for a container"`
}

// InstanceSource is what an instance is made from.
type InstanceSource struct {
	// Type is image, empty, copy, or backup for an instance ImportInstance
	// makes, which CreateInstance never does.
	Type string `json:"type" enum:"image,empty,copy,backup" doc:"image, empty, copy, or backup for one made from a backup, which only importing it makes"`
	// Server and Image are an image server and an alias on it, such as
	// debian/13/cloud.
	Server string `json:"server,omitempty" doc:"The image server"`
	Image  string `json:"image,omitempty" doc:"The image's alias on the server" example:"debian/13/cloud"`
	// Instance and Snapshot are what a copy is made from.
	Instance string `json:"instance,omitempty" doc:"The instance a copy is made from"`
	Snapshot string `json:"snapshot,omitempty" doc:"The snapshot a copy is made from"`
}

// ImageInfo is an image of an image server, as Incus would download it.
type ImageInfo struct {
	Fingerprint string `json:"fingerprint,omitempty" doc:"The image's fingerprint"`
	// SizeBytes is what downloading it takes; 0 when the image server
	// couldn't be asked.
	SizeBytes int64 `json:"sizeBytes,omitempty" doc:"What downloading the image takes, in bytes"`
	Cached    bool  `json:"cached,omitempty" doc:"Whether Incus keeps the image already, so nothing is downloaded"`
}

// Config keys an instance may have. Values are checked by each key's rule.
var instanceConfig = map[string]func(t InstanceType, v string) error{
	"limits.cpu":                 func(_ InstanceType, v string) error { return checkCPUs(v) },
	"limits.memory":              func(_ InstanceType, v string) error { return checkPattern(v, sizePattern, "a size such as 4096MiB") },
	"limits.memory.hugepages":    vmBool,
	"limits.memory.swap":         containerBool,
	"boot.autostart":             anyBool,
	"boot.autostart.priority":    intRange(0, 1000),
	"boot.autostart.delay":       intRange(0, 3600),
	"boot.stop.priority":         intRange(0, 1000),
	"boot.host_shutdown_timeout": intRange(1, 3600),
	"security.secureboot":        vmBool,
	"security.csm":               vmBool,
	"security.nesting":           containerBool,
	"migration.stateful":         vmBool,
	"snapshots.schedule":         func(_ InstanceType, v string) error { return checkSchedule(v) },
	"snapshots.schedule.stopped": anyBool,
	"snapshots.expiry":           func(_ InstanceType, v string) error { return checkPattern(v, expiryPattern, "a time such as 7d or 2w") },
	"snapshots.pattern": func(_ InstanceType, v string) error {
		return checkPattern(v, snapPatternValue, "a pattern such as auto-%d")
	},
	"cloud-init.user-data":      cloudInit,
	"cloud-init.network-config": cloudInit,
	"cloud-init.vendor-data":    cloudInit,
	"agent.nic_config":          vmBool,
	"security.agent.metrics":    vmBool,
}

// userConfigPattern is the config Racksail keeps about an instance for
// itself, such as InstanceOwnerKey.
var userConfigPattern = lazyregexp.New(`^user\.racksail\.[a-z][a-z0-9_.-]{0,62}$`)

// ManagedInstanceConfig reports whether Racksail manages a config key of an
// instance: one of the keys it sets, or its own user.racksail.* keys. An
// update replaces those and keeps the keys Incus keeps for itself.
func ManagedInstanceConfig(k string) bool {
	_, ok := instanceConfig[k]
	return ok || userConfigPattern.MatchString(k)
}

// MaxCloudInitBytes bounds each cloud-init document.
const MaxCloudInitBytes = 256 << 10

func anyBool(_ InstanceType, v string) error {
	if v != "true" && v != "false" {
		return errors.New("use true or false")
	}
	return nil
}

func vmBool(t InstanceType, v string) error {
	if t != InstanceVM {
		return errors.New("only virtual machines have it")
	}
	return anyBool(t, v)
}

func containerBool(t InstanceType, v string) error {
	if t != InstanceContainer {
		return errors.New("only system containers have it")
	}
	return anyBool(t, v)
}

func intRange(lo, hi int) func(InstanceType, string) error {
	return func(_ InstanceType, v string) error {
		n, err := strconv.Atoi(v)
		if err != nil || n < lo || n > hi {
			return fmt.Errorf("use a whole number from %d to %d", lo, hi)
		}
		return nil
	}
}

func cloudInit(_ InstanceType, v string) error {
	if len(v) > MaxCloudInitBytes {
		return fmt.Errorf("it is longer than %d bytes", MaxCloudInitBytes)
	}
	return nil
}

func checkPattern(v string, p *lazyregexp.Regexp, want string) error {
	if !p.MatchString(v) {
		return fmt.Errorf("use %s", want)
	}
	return nil
}

// checkCPUs takes a count of CPUs or a set of the server's CPUs, such as
// 4 or 0-3,8.
func checkCPUs(v string) error {
	if n, err := strconv.Atoi(v); err == nil {
		if n < 1 || n > 1024 {
			return errors.New("use from 1 to 1024 CPUs")
		}
		return nil
	}
	if _, err := ParseCPUSet(v); err != nil {
		return err
	}
	return nil
}

// ParseCPUSet reads a set of CPU numbers such as 0-3,8 into its numbers in
// order.
func ParseCPUSet(v string) ([]int, error) {
	if !virtCPUSetPattern.MatchString(v) {
		return nil, errors.New("use a count such as 4 or CPU numbers such as 0-3,8")
	}
	var out []int
	for _, part := range strings.Split(v, ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		a, _ := strconv.Atoi(lo)
		b := a
		if isRange {
			b, _ = strconv.Atoi(hi)
		}
		if b < a || b-a > 1024 {
			return nil, fmt.Errorf("%s isn't a range of CPUs", part)
		}
		for i := a; i <= b; i++ {
			if !slices.Contains(out, i) {
				out = append(out, i)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

// FormatCPUSet writes CPU numbers as Incus takes them, with runs as ranges.
func FormatCPUSet(cpus []int) string {
	sorted := slices.Clone(cpus)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	var parts []string
	for i := 0; i < len(sorted); {
		j := i
		for j+1 < len(sorted) && sorted[j+1] == sorted[j]+1 {
			j++
		}
		if j > i {
			parts = append(parts, fmt.Sprintf("%d-%d", sorted[i], sorted[j]))
		} else {
			parts = append(parts, strconv.Itoa(sorted[i]))
		}
		i = j + 1
	}
	return strings.Join(parts, ",")
}

// checkSchedule takes the schedules Incus takes for snapshots: @hourly,
// @daily, @weekly, @monthly, @yearly or five cron fields.
func checkSchedule(v string) error {
	switch v {
	case "@hourly", "@daily", "@midnight", "@weekly", "@monthly", "@annually", "@yearly", "@startup":
		return nil
	}
	fields := strings.Fields(v)
	if len(fields) != 5 {
		return errors.New("use @hourly, @daily, @weekly, @monthly or five cron fields")
	}
	for _, f := range fields {
		if !scheduleField.MatchString(f) {
			return fmt.Errorf("%q isn't a cron field", f)
		}
	}
	return nil
}

// Media are the directories host files attached to instances come from:
// the ISO library and media Racksail prepared, under VirtDir, and data
// disks.
var mediaRoots = []string{VirtDir + "/isos", VirtDir + "/media", DataDisksDir}

// MediaPath reports whether p is a file an instance may have attached as a
// disk: an ISO image in the ISO library, media Racksail prepared, or one on
// a data disk.
func MediaPath(p string) bool {
	if !path.IsAbs(p) || path.Clean(p) != p || strings.ContainsRune(p, 0) {
		return false
	}
	for _, r := range mediaRoots {
		if strings.HasPrefix(p, r+"/") {
			return strings.HasSuffix(strings.ToLower(p), ".iso")
		}
	}
	return false
}

// Validate checks an instance against what Racksail allows.
func (s InstanceSpec) Validate() error {
	var errs []error
	if !ValidInstanceName(s.Name) {
		errs = append(errs, fmt.Errorf("%q isn't an instance name: lowercase letters, digits and dashes, starting with a letter", s.Name))
	}
	if s.Type != InstanceVM && s.Type != InstanceContainer {
		errs = append(errs, fmt.Errorf("instance type %q", s.Type))
	}
	if len(s.Description) > 1000 {
		errs = append(errs, errors.New("the description is too long"))
	}
	if s.Owner == "" || len(s.Owner) > 100 || !userValuePattern.MatchString(s.Owner) {
		errs = append(errs, fmt.Errorf("owner %q", s.Owner))
	}
	if !ValidInstanceName(s.Pool) {
		errs = append(errs, fmt.Errorf("%q isn't a storage pool's name", s.Pool))
	}
	for k, v := range s.Config {
		if k == InstanceOwnerKey {
			errs = append(errs, fmt.Errorf("%s is set from the instance's owner", k))
			continue
		}
		if userConfigPattern.MatchString(k) {
			if len(v) > 1000 {
				errs = append(errs, fmt.Errorf("%s is too long", k))
			}
			continue
		}
		check, ok := instanceConfig[k]
		if !ok {
			errs = append(errs, fmt.Errorf("config key %s isn't one Racksail sets", k))
			continue
		}
		if err := check(s.Type, v); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", k, err))
		}
	}
	volumes := map[string]VolumeSpec{}
	for _, v := range s.Volumes {
		if !ValidInstanceName(v.Name) || !strings.HasPrefix(v.Name, s.Name+"-") {
			errs = append(errs, fmt.Errorf("volume %q must be named after the instance, such as %s-data", v.Name, s.Name))
		}
		if !sizePattern.MatchString(v.Size) {
			errs = append(errs, fmt.Errorf("volume %s: use a size such as 100GiB", v.Name))
		}
		if v.Block != (s.Type == InstanceVM) {
			errs = append(errs, fmt.Errorf("volume %s: virtual machines take block volumes and containers filesystem volumes", v.Name))
		}
		if _, dup := volumes[v.Name]; dup {
			errs = append(errs, fmt.Errorf("volume %s is listed twice", v.Name))
		}
		volumes[v.Name] = v
	}
	roots := 0
	used := map[string]bool{}
	for name, d := range s.Devices {
		if !devicePattern.MatchString(name) {
			errs = append(errs, fmt.Errorf("device name %q", name))
			continue
		}
		if err := s.checkDevice(name, d, volumes, used); err != nil {
			errs = append(errs, fmt.Errorf("device %s: %w", name, err))
		}
		if d["type"] == "disk" && d["path"] == "/" {
			roots++
		}
	}
	if roots != 1 {
		errs = append(errs, errors.New("an instance needs exactly one root disk"))
	}
	for name := range volumes {
		if !used[name] {
			errs = append(errs, fmt.Errorf("volume %s isn't attached", name))
		}
	}
	if err := s.Source.validate(s.Type); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

var userValuePattern = lazyregexp.New(`^[A-Za-z0-9_.-]+$`)

// deviceKeys are the settings each device type may have, beyond its type.
var deviceKeys = map[string][]string{
	"disk": {"path", "pool", "size", "source", "boot.priority", "io.bus", "readonly"},
	"nic":  {"nictype", "parent", "hwaddr", "name", "vlan", "boot.priority", "ipv4.address", "ipv6.address", "security.mac_filtering", "security.ipv4_filtering", "security.ipv6_filtering", "security.port_isolation"},
	"tpm":  {"path"},
	"pci":  {"address"},
	"gpu":  {"gputype", "pci"},
	"usb":  {"vendorid", "productid", "serial", "required"},
}

func (s InstanceSpec) checkDevice(name string, d Device, volumes map[string]VolumeSpec, used map[string]bool) error {
	t := d["type"]
	allowed, ok := deviceKeys[t]
	if !ok {
		return fmt.Errorf("type %q isn't one Racksail attaches", t)
	}
	for k, v := range d {
		if k == "type" {
			continue
		}
		if !slices.Contains(allowed, k) {
			return fmt.Errorf("%s devices don't take %s", t, k)
		}
		if len(v) > 4096 {
			return fmt.Errorf("%s is too long", k)
		}
	}
	vm := s.Type == InstanceVM
	if p, ok := d["boot.priority"]; ok {
		if err := intRange(0, 100)(s.Type, p); err != nil {
			return fmt.Errorf("boot.priority: %w", err)
		}
	}
	switch t {
	case "disk":
		return s.checkDisk(d, volumes, used)
	case "nic":
		if d["nictype"] != "bridged" {
			return errors.New("network cards are bridged")
		}
		if !ifaceNamePattern.MatchString(d["parent"]) {
			return fmt.Errorf("%q isn't a bridge's name", d["parent"])
		}
		if mac, ok := d["hwaddr"]; ok && (!macPattern.MatchString(mac) || !unicastMAC(mac)) {
			return fmt.Errorf("%q isn't a unicast MAC address in lowercase", mac)
		}
		if n, ok := d["name"]; ok && !ifaceNamePattern.MatchString(n) {
			return fmt.Errorf("%q isn't an interface name", n)
		}
		if v, ok := d["vlan"]; ok {
			if err := intRange(1, 4094)(s.Type, v); err != nil {
				return fmt.Errorf("vlan: %w", err)
			}
		}
		// none, with security.ipv4_filtering or ipv6_filtering, lets the
		// card send nothing of that family.
		if v, ok := d["ipv4.address"]; ok && v != "none" {
			if a, err := netip.ParseAddr(v); err != nil || !a.Is4() {
				return fmt.Errorf("ipv4.address: %q is neither none nor an IPv4 address", v)
			}
		}
		if v, ok := d["ipv6.address"]; ok && v != "none" {
			if a, err := netip.ParseAddr(v); err != nil || !a.Is6() || a.Is4In6() {
				return fmt.Errorf("ipv6.address: %q is neither none nor an IPv6 address", v)
			}
		}
		for _, k := range []string{"security.mac_filtering", "security.ipv4_filtering", "security.ipv6_filtering", "security.port_isolation"} {
			if v, ok := d[k]; ok && v != "true" && v != "false" {
				return fmt.Errorf("%s is true or false", k)
			}
		}
	case "tpm":
		if !vm {
			return errors.New("only virtual machines have a TPM")
		}
		if d["path"] != "/dev/tpm0" {
			return errors.New("the TPM is at /dev/tpm0")
		}
	case "pci":
		if !vm {
			return errors.New("only virtual machines take PCI devices")
		}
		if !ValidPCIAddress(d["address"]) {
			return fmt.Errorf("%q isn't a PCI address such as 0000:01:00.0", d["address"])
		}
	case "gpu":
		if d["gputype"] != "physical" {
			return errors.New("GPUs are passed through whole, as physical")
		}
		if !ValidPCIAddress(d["pci"]) {
			return fmt.Errorf("%q isn't a PCI address such as 0000:01:00.0", d["pci"])
		}
	case "usb":
		if !usbIDPattern.MatchString(d["vendorid"]) || !usbIDPattern.MatchString(d["productid"]) {
			return errors.New("USB devices need their vendor and product IDs, four hexadecimal digits each")
		}
		if serial, ok := d["serial"]; ok && !serialPattern.MatchString(serial) {
			return fmt.Errorf("%q isn't a serial number", serial)
		}
		if r, ok := d["required"]; ok {
			if err := anyBool(s.Type, r); err != nil {
				return fmt.Errorf("required: %w", err)
			}
		}
	}
	return nil
}

func (s InstanceSpec) checkDisk(d Device, volumes map[string]VolumeSpec, used map[string]bool) error {
	if bus, ok := d["io.bus"]; ok {
		if s.Type != InstanceVM || !slices.Contains([]string{"virtio-scsi", "virtio-blk", "nvme"}, bus) {
			return fmt.Errorf("io.bus %q", bus)
		}
	}
	if r, ok := d["readonly"]; ok {
		if err := anyBool(s.Type, r); err != nil {
			return fmt.Errorf("readonly: %w", err)
		}
	}
	src := d["source"]
	switch {
	case d["path"] == "/":
		if src != "" {
			return errors.New("the root disk has no source")
		}
		if d["pool"] != s.Pool {
			return errors.New("the root disk is in the instance's pool")
		}
		if size, ok := d["size"]; ok && !sizePattern.MatchString(size) {
			return errors.New("use a size such as 20GiB")
		}
		return nil
	case src == "cloud-init:config":
		if s.Type != InstanceVM || len(d) != 2 {
			return errors.New("the cloud-init drive is a virtual machine's and takes no settings")
		}
		return nil
	case d["pool"] != "":
		v, ok := volumes[src]
		if !ok || d["pool"] != s.Pool {
			return fmt.Errorf("%q isn't one of the instance's volumes", src)
		}
		if _, sized := d["size"]; sized {
			return errors.New("a volume's size is the volume's")
		}
		used[v.Name] = true
		if s.Type == InstanceContainer {
			p := d["path"]
			if !path.IsAbs(p) || path.Clean(p) != p || p == "/" {
				return fmt.Errorf("a container's volume needs where it is mounted, not %q", p)
			}
		} else if _, ok := d["path"]; ok {
			return errors.New("a virtual machine's disk has no path")
		}
		return nil
	default:
		if s.Type != InstanceVM {
			return errors.New("only virtual machines take ISO images")
		}
		if !MediaPath(src) {
			return fmt.Errorf("%q isn't an ISO image in the ISO library or on a data disk", src)
		}
		if _, ok := d["path"]; ok {
			return errors.New("an ISO image has no path")
		}
		if _, ok := d["size"]; ok {
			return errors.New("an ISO image has no size")
		}
		return nil
	}
}

// unicastMAC reports whether a MAC address is a unicast one, as network
// cards must have.
func unicastMAC(mac string) bool {
	b, err := strconv.ParseUint(mac[:2], 16, 8)
	return err == nil && b&1 == 0
}

func (src InstanceSource) validate(t InstanceType) error {
	switch src.Type {
	case "image":
		if !slices.Contains(ImageServers, src.Server) {
			return fmt.Errorf("%q isn't an image server Racksail uses", src.Server)
		}
		if !imageAliasPattern.MatchString(src.Image) || len(src.Image) > 100 {
			return fmt.Errorf("%q isn't an image's alias", src.Image)
		}
	case "empty":
		if t != InstanceVM {
			return errors.New("only virtual machines start empty")
		}
	case "copy":
		if !ValidInstanceName(src.Instance) {
			return fmt.Errorf("%q isn't an instance", src.Instance)
		}
		if src.Snapshot != "" && !ValidSnapshotName(src.Snapshot) {
			return fmt.Errorf("%q isn't a snapshot", src.Snapshot)
		}
	case "backup":
		if src.Server != "" || src.Image != "" || src.Instance != "" || src.Snapshot != "" {
			return errors.New("an instance made from a backup names nothing else it is made from")
		}
	default:
		return fmt.Errorf("source type %q", src.Type)
	}
	return nil
}

// restartKeys are config keys a running virtual machine only takes when it
// starts again.
var restartKeys = []string{"limits.memory.hugepages", "security.secureboot", "security.csm", "migration.stateful", "limits.cpu"}

// UpdateNeedsRestart reports whether giving a running instance next in
// place of current needs it to start again: a virtual machine's firmware,
// memory backing, CPU pinning, TPM, PCI devices and GPUs change only when
// it boots.
func UpdateNeedsRestart(current Instance, next InstanceSpec) bool {
	if current.Type != InstanceVM || current.State != StateRunning {
		return false
	}
	for _, k := range restartKeys {
		if current.Config[k] != next.Config[k] {
			// A count of CPUs changes live; pinning them doesn't.
			if k == "limits.cpu" {
				_, errA := strconv.Atoi(current.Config[k])
				_, errB := strconv.Atoi(next.Config[k])
				if errA == nil && errB == nil {
					continue
				}
			}
			return true
		}
	}
	if a, b := current.Config["limits.memory"], next.Config["limits.memory"]; a != b && memoryMiB(b) < memoryMiB(a) {
		return true
	}
	for name, d := range current.Devices {
		if d["type"] == "tpm" || d["type"] == "pci" || d["type"] == "gpu" {
			if !maps2Equal(d, next.Devices[name]) {
				return true
			}
		}
	}
	for name, d := range next.Devices {
		if d["type"] == "tpm" || d["type"] == "pci" || d["type"] == "gpu" {
			if !maps2Equal(d, current.Devices[name]) {
				return true
			}
		}
	}
	return false
}

func maps2Equal(a, b Device) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// memoryMiB reads a size such as 4096MiB or 8GiB in MiB.
func memoryMiB(v string) int64 {
	for suffix, factor := range map[string]int64{"MiB": 1, "GiB": 1 << 10, "TiB": 1 << 20} {
		if n, ok := strings.CutSuffix(v, suffix); ok {
			x, err := strconv.ParseInt(n, 10, 64)
			if err == nil {
				return x * factor
			}
		}
	}
	return 0
}

// SizeBytes reads a size such as 20GiB in bytes, or 0 when it isn't one.
func SizeBytes(v string) int64 { return memoryMiB(v) << 20 }

// Instance states, as Incus reports them.
const (
	StateRunning = "Running"
	StateStopped = "Stopped"
	StateFrozen  = "Frozen"
	StateError   = "Error"
)

// Instance is an instance as Incus has it now.
type Instance struct {
	Name        string            `json:"name" doc:"The instance's name"`
	Type        InstanceType      `json:"type" enum:"virtual-machine,container" doc:"A virtual machine or a system container"`
	Description string            `json:"description,omitempty" doc:"What the instance is for"`
	Owner       string            `json:"owner,omitempty" doc:"The resource the instance belongs to"`
	Pool        string            `json:"pool,omitempty" doc:"The storage pool of its root disk"`
	Config      map[string]string `json:"config,omitempty" doc:"Its config keys, Racksail's own and those Incus keeps"`
	Devices     map[string]Device `json:"devices,omitempty" doc:"Its devices"`
	Volumes     []VolumeSpec      `json:"volumes,omitempty" doc:"The volumes made for it"`
	// Profiles are the Incus profiles it takes config and devices from,
	// which Racksail's instances have none of.
	Profiles []string `json:"profiles,omitempty" doc:"The Incus profiles it takes config and devices from"`
	// State is Running, Stopped, Frozen or Error.
	State     string              `json:"state" doc:"Running, Stopped, Frozen or Error"`
	CreatedAt time.Time           `json:"createdAt,omitzero" doc:"When it was made"`
	StartedAt time.Time           `json:"startedAt,omitzero" doc:"When it last started"`
	Usage     InstanceUsage       `json:"usage,omitzero" doc:"What it uses now, while it runs"`
	Addresses []InstanceAddress   `json:"addresses,omitempty" doc:"Its network addresses, as the guest reports them"`
	Snapshots []InstanceSnapshot  `json:"snapshots,omitempty" doc:"Its snapshots, oldest first"`
	Consoles  []ConsoleKind       `json:"consoles,omitempty" doc:"The consoles it has"`
	Guest     *InstanceGuestAgent `json:"guest,omitempty" doc:"What the guest's agent reports, when it runs one"`
}

// InstanceUsage is what an instance uses.
type InstanceUsage struct {
	CPUSeconds  float64 `json:"cpuSeconds,omitempty" doc:"CPU time used since it started, in seconds"`
	MemoryBytes int64   `json:"memoryBytes,omitempty" doc:"Memory in use, in bytes"`
	DiskBytes   int64   `json:"diskBytes,omitempty" doc:"What its root disk takes in the pool, in bytes"`
	Processes   int     `json:"processes,omitempty" doc:"How many processes run in it"`
	// RxBytes and TxBytes are what its network cards received and sent.
	RxBytes int64 `json:"rxBytes,omitempty" doc:"Bytes its network cards received"`
	TxBytes int64 `json:"txBytes,omitempty" doc:"Bytes its network cards sent"`
}

// InstanceGuestAgent is what the agent inside a virtual machine reports.
type InstanceGuestAgent struct {
	OS       string `json:"os,omitempty" doc:"The guest's operating system"`
	Version  string `json:"version,omitempty" doc:"Its version"`
	Hostname string `json:"hostname,omitempty" doc:"Its host name"`
}

// InstanceAddress is one of an instance's addresses.
type InstanceAddress struct {
	NIC     string     `json:"nic" doc:"The network card, as the guest names it"`
	Address netip.Addr `json:"address" doc:"The address"`
	Prefix  int        `json:"prefix,omitempty" doc:"The length of its network's prefix"`
	// Scope is global or link.
	Scope string `json:"scope,omitempty" doc:"global, or link for link-local addresses"`
}

// InstanceSnapshot is a snapshot of an instance.
type InstanceSnapshot struct {
	Name      string    `json:"name" doc:"The snapshot's name"`
	CreatedAt time.Time `json:"createdAt" doc:"When it was taken"`
	ExpiresAt time.Time `json:"expiresAt,omitzero" doc:"When it is deleted by itself"`
	Stateful  bool      `json:"stateful,omitempty" doc:"Whether it holds the running state, memory included"`
	// SizeBytes is what keeping it takes.
	SizeBytes int64 `json:"sizeBytes,omitempty" doc:"What keeping it takes, in bytes"`
}

// StateChange asks for an instance's state to change.
type StateChange struct {
	// Action is start, stop, restart, freeze or unfreeze.
	Action string `json:"action" enum:"start,stop,restart,freeze,unfreeze" doc:"start, stop, restart, freeze or unfreeze"`
	// Force stops or restarts without asking the guest to shut down.
	Force bool `json:"force,omitempty" doc:"Whether to stop without asking the guest to shut down first"`
	// Timeout is how long a clean stop waits for the guest before it is
	// stopped by force.
	Timeout time.Duration `json:"timeout,omitempty" doc:"How long a clean stop waits for the guest, in nanoseconds"`
}

// Validate checks the action.
func (c StateChange) Validate() error {
	if !slices.Contains([]string{"start", "stop", "restart", "freeze", "unfreeze"}, c.Action) {
		return fmt.Errorf("state action %q", c.Action)
	}
	if c.Timeout < 0 || c.Timeout > time.Hour {
		return errors.New("a stop waits an hour at most")
	}
	return nil
}

// SnapshotRequest asks for a snapshot.
type SnapshotRequest struct {
	Name string `json:"name" doc:"The snapshot's name"`
	// Stateful keeps a running virtual machine's memory too, so restoring
	// it resumes where it was.
	Stateful bool `json:"stateful,omitempty" doc:"Whether to keep a running virtual machine's memory too"`
	// Expiry deletes the snapshot after it, such as 7d.
	Expiry string `json:"expiry,omitempty" doc:"When to delete the snapshot by itself, such as 7d"`
}

// Validate checks the snapshot's name and expiry.
func (r SnapshotRequest) Validate() error {
	if !ValidSnapshotName(r.Name) {
		return fmt.Errorf("%q isn't a snapshot name", r.Name)
	}
	if r.Expiry != "" && !expiryPattern.MatchString(r.Expiry) {
		return fmt.Errorf("expiry %q: use a time such as 7d", r.Expiry)
	}
	return nil
}

// DiskFormats are the disk image formats Racksail converts from: raw,
// qcow2, vmdk, vdi and vhdx.
var DiskFormats = []string{"raw", "qcow2", "vmdk", "vdi", "vhdx"}

// DiskWrite asks for a disk image to be written into an instance's disk.
type DiskWrite struct {
	Instance string `json:"instance" doc:"The instance"`
	// Disk is root, or the name of one of its volumes.
	Disk string `json:"disk" doc:"root, or one of its volumes"`
	// Image is the file to convert, and Format its format.
	Image  string `json:"image" doc:"The disk image to write"`
	Format string `json:"format" enum:"raw,qcow2,vmdk,vdi,vhdx" doc:"The image's format"`
}

// DiskRead asks for an instance's disk to be written to a file.
type DiskRead struct {
	Instance string `json:"instance" doc:"The instance"`
	Disk     string `json:"disk" doc:"root, or one of its volumes"`
	// Snapshot reads the disk as one of the instance's snapshots has it,
	// which works while the instance runs.
	Snapshot string `json:"snapshot,omitempty" doc:"The snapshot to read the disk as it has it; the disk as it is, while the instance is stopped, when left out"`
	// Path is the file to write, and Format raw or qcow2.
	Path   string `json:"path" doc:"Where to write the disk"`
	Format string `json:"format" enum:"raw,qcow2" doc:"raw or qcow2"`
}

// DiskImageInfo is what a disk image file holds.
type DiskImageInfo struct {
	Format string `json:"format" doc:"raw, qcow2, vmdk, vdi or vhdx"`
	// VirtualBytes is the size of the disk it holds, and FileBytes what
	// the file takes.
	VirtualBytes int64 `json:"virtualBytes" doc:"The size of the disk it holds, in bytes"`
	FileBytes    int64 `json:"fileBytes" doc:"What the file takes, in bytes"`
}

// ConsoleKind is a console of an instance.
type ConsoleKind string

// Consoles.
const (
	// ConsoleSerial is the serial console of a virtual machine, or a
	// container's console: text, read and typed in a terminal.
	ConsoleSerial ConsoleKind = "serial"
	// ConsoleVGA is a virtual machine's screen, keyboard and mouse, spoken
	// as the SPICE protocol.
	ConsoleVGA ConsoleKind = "vga"
)

// Console is a connection to an instance's console. What is read is the
// console's output; what is written is typed into it.
type Console interface {
	io.ReadWriteCloser
	// Resize tells a text console its terminal's size. The screen ignores
	// it.
	Resize(cols, rows int) error
}

// MigrationSend asks an instance to get ready to move.
type MigrationSend struct {
	// Listen is the address Incus answers the receiving server on: the
	// server's address in the cluster, with MigrationPort.
	Listen string `json:"listen" doc:"Where Incus answers the receiving server: the server's address in the cluster with port 8446, such as 10.0.0.2:8446"`
	// Live moves a running virtual machine without stopping it.
	Live bool `json:"live,omitempty" doc:"Whether to move a running virtual machine without stopping it"`
}

// Validate checks the address: one other servers reach, on MigrationPort.
func (m MigrationSend) Validate() error {
	ap, err := netip.ParseAddrPort(m.Listen)
	if err != nil || !ap.Addr().IsValid() || ap.Addr().IsUnspecified() || ap.Addr().IsLoopback() || ap.Addr().IsMulticast() {
		return fmt.Errorf("%q isn't an address and port other servers reach", m.Listen)
	}
	if ap.Port() != MigrationPort {
		return fmt.Errorf("other servers reach Incus on port %d, not %d", MigrationPort, ap.Port())
	}
	return nil
}

// MigrationSource is what the receiving server pulls an instance with:
// the sending Incus's operation, its certificate and the secrets of the
// migration's connections.
type MigrationSource struct {
	Operation   string            `json:"operation" doc:"The sending server's migration, as a URL"`
	Certificate string            `json:"certificate" doc:"The sending Incus's certificate, in PEM"`
	Secrets     map[string]string `json:"secrets" doc:"The secrets of the migration's connections"`
	Live        bool              `json:"live,omitempty" doc:"Whether the instance moves while it runs"`
}

// Validate checks the migration's URL and secrets.
func (m MigrationSource) Validate() error {
	if !strings.HasPrefix(m.Operation, "https://") || len(m.Operation) > 300 || strings.ContainsAny(m.Operation, " \n") {
		return fmt.Errorf("%q isn't a migration's URL", m.Operation)
	}
	if !strings.Contains(m.Certificate, "BEGIN CERTIFICATE") || len(m.Certificate) > 16<<10 {
		return errors.New("the sending server's certificate is missing")
	}
	if len(m.Secrets) == 0 || len(m.Secrets) > 8 {
		return errors.New("the migration's secrets are missing")
	}
	for k, v := range m.Secrets {
		if !devicePattern.MatchString(k) || !userValuePattern.MatchString(v) || len(v) > 200 {
			return fmt.Errorf("migration secret %q", k)
		}
	}
	return nil
}

// ChecksumOf finds the checksum of name in a list of checksums in the GNU
// (sha256sum, sha512sum) or BSD format, for SHA-256 or SHA-512. Names are
// compared by their last element.
func ChecksumOf(list []byte, name, algorithm string) (string, error) {
	length := 64
	tag := "SHA256"
	if algorithm == "sha512" {
		length, tag = 128, "SHA512"
	}
	gnu := regexp.MustCompile(`^([0-9a-fA-F]{` + strconv.Itoa(length) + `})\s+\*?(.+)$`)
	bsd := regexp.MustCompile(`^` + tag + ` \((.+)\) = ([0-9a-fA-F]{` + strconv.Itoa(length) + `})$`)
	found := ""
	for _, line := range strings.Split(string(list), "\n") {
		line = strings.TrimSpace(line)
		var sum, file string
		if m := gnu.FindStringSubmatch(line); m != nil {
			sum, file = m[1], m[2]
		} else if m := bsd.FindStringSubmatch(line); m != nil {
			file, sum = m[1], m[2]
		} else {
			continue
		}
		file = strings.TrimPrefix(strings.TrimSpace(file), "./")
		if file != name && !strings.HasSuffix(file, "/"+name) {
			continue
		}
		sum = strings.ToLower(sum)
		if found != "" && found != sum {
			return "", fmt.Errorf("the checksums list gives %s two different checksums: %w", name, ErrInvalid)
		}
		found = sum
	}
	if found == "" {
		return "", fmt.Errorf("the checksums list doesn't include %s: %w", name, ErrNotFound)
	}
	return found, nil
}
