package system

import (
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// A server can run from a USB stick instead of a system disk (decision R6):
// it copies the system's image from the stick into memory when it starts,
// and keeps its data on one of its pools.

// The labels of sticks a server starts from, which are never offered as
// disks for anything else.
const (
	StickLabel       = "RACKSAILUSB"
	UnraidStickLabel = "UNRAID"
)

// StickImageDir is where the boot script puts the image in memory. Only
// what is mounted from its files still sees them later. StickMemoryFile says
// how many KB they take.
const (
	StickImageDir   = "/run/racksail-usb/image"
	StickMemoryFile = "/run/racksail-usb/memory"
)

// StickStateFile says what the start from a stick found, as internal/usb
// writes it.
const StickStateFile = "/run/racksail-usb/state.json"

// The phases a server that runs from a stick can be in.
const (
	// StickNew says nobody has chosen yet where its data goes, so all of it
	// is in memory.
	StickNew = "new"
	// StickReady says its data pool is in place.
	StickReady = "ready"
	// StickWaiting says its data pool isn't there, so it runs without its
	// data and the panel only says what is missing.
	StickWaiting = "waiting"
)

// Kernel command line settings GRUB starts a stick's image with.
const (
	stickParam = "racksail.stick="
	imageParam = "racksail.image="
)

var (
	// stickUUIDPattern is a FAT file system's serial number, as
	// /dev/disk/by-uuid names it.
	stickUUIDPattern    = lazyregexp.New(`^[0-9A-F]{4}-[0-9A-F]{4}$`)
	stickVersionPattern = lazyregexp.New(`^[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}(-[0-9A-Za-z.-]{1,40})?(\+[0-9]{8})?$`)
)

// StickFact says the server runs from a USB stick.
type StickFact struct {
	// UUID is the stick's file system.
	UUID string `json:"uuid" doc:"The stick's file system, as /dev/disk/by-uuid names it" example:"4A1B-22C3"`
	// Image is the version of the image that runs: Racksail's version and
	// the day its Debian system was built.
	Image string `json:"image" doc:"The image that runs: Racksail's version and the day its Debian system was built" example:"1.2.3+20261215"`
	// MemoryBytes is the memory the image takes, which nothing else can use.
	MemoryBytes int64 `json:"memoryBytes,omitempty" doc:"The memory the image takes for as long as the server runs"`
	// Phase is new until the server's data has a place, ready with its data
	// pool, and waiting while that pool isn't there.
	Phase string `json:"phase,omitempty" enum:"new,ready,waiting" doc:"new until the server's data has a place, ready with its data pool, waiting while that pool isn't there"`
	// Pool is the name of the pool with the server's data.
	Pool string `json:"pool,omitempty" doc:"The pool with the server's data"`
	// Place is the name in DataDisksDir of the pool's file system that the
	// data is on: the pool's own, or that of the one disk of a pool of
	// separate disks.
	Place string `json:"place,omitempty" doc:"The folder in /mnt/racksail of the pool's file system with the data: the pool's own, or that of one of its disks in a pool of separate disks" example:"tank"`
	// Degraded says that pool runs without one of its disks.
	Degraded bool `json:"degraded,omitempty" doc:"Whether the pool with the server's data runs without one of its disks"`
	// Restored says that the panel has the settings of another server, which
	// this one can't set up in its memory: only once its data has a place.
	Restored bool `json:"restored,omitempty" doc:"Whether the panel of a new server has the settings of another one, brought back, which are set up once the server's data has a place"`
}

// DataPool is the name of the pool a server that runs from a USB stick
// keeps its data on; empty on every other server.
func (f MachineFacts) DataPool() string {
	if f.Stick == nil || f.Stick.Phase != StickReady {
		return ""
	}
	return f.Stick.Pool
}

// DataPlace is the name in DataDisksDir of the file system that data is
// on; empty on every other server.
func (f MachineFacts) DataPlace() string {
	if f.DataPool() == "" {
		return ""
	}
	return f.Stick.Place
}

// ValidStickUUID reports whether s names a stick's file system.
func ValidStickUUID(s string) bool { return stickUUIDPattern.MatchString(s) }

// ValidImageVersion reports whether s is the version of an image, such as
// 1.2.3+20261215, which is also its folder's name on the stick.
func ValidImageVersion(s string) bool { return stickVersionPattern.MatchString(s) }

// StickFromCmdline reads the stick and the image a server was started from
// off the kernel's command line; false for a server that runs from a disk.
func StickFromCmdline(cmdline string) (StickFact, bool) {
	var s StickFact
	for _, field := range strings.Fields(cmdline) {
		if v, ok := strings.CutPrefix(field, stickParam); ok {
			s.UUID = v
		}
		if v, ok := strings.CutPrefix(field, imageParam); ok {
			s.Image = v
		}
	}
	if !ValidStickUUID(s.UUID) || !ValidImageVersion(s.Image) {
		return StickFact{}, false
	}
	return s, true
}

// MarkStick marks the stick a server was started from as a disk of its
// system, since the next start needs it, though nothing has it mounted.
func MarkStick(disks []Disk, uuid string) {
	for i := range disks {
		if slices.ContainsFunc(disks[i].Partitions, func(p Partition) bool { return p.UUID == uuid }) || disks[i].UUID == uuid {
			disks[i].System = true
		}
	}
}

// StickPackagesFile lists the packages that come with the image a server
// runs from its stick, one to a line. They are updated with the image, not
// in the memory of a running server. Other servers don't have the file.
const StickPackagesFile = "/usr/share/racksail/image-packages"

// StickZFSFile is there when the image a server runs from its stick has
// ZFS, and holds the version of ZFSModulePackage that its module was
// compiled from. The package itself isn't in the image.
const StickZFSFile = "/usr/share/racksail/zfs-dkms"

// ZFSModulePackage is Debian's package with the source code of the ZFS
// module, which compiles it for the server's kernel.
const ZFSModulePackage = "zfs-dkms"
