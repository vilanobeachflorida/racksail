package system

import (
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

// StickImageDir is where the boot script puts the image in memory.
const StickImageDir = "/run/racksail-usb/image"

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
