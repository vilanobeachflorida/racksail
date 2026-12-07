package system

import (
	"context"
	"fmt"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Crypt opens and makes the LUKS containers a pool's disks keep their
// filesystems in, as an Unraid server's encrypted array does. A key is
// the bytes of a passphrase or a key file; it reaches cryptsetup on its
// standard input and is never written down or logged.
type Crypt interface {
	// Containers lists the LUKS containers open now.
	Containers(ctx context.Context) ([]CryptContainer, error)
	// Open opens the LUKS container on device as /dev/mapper/<name>,
	// read-only when asked, so nothing in it can change.
	Open(ctx context.Context, device, name string, key []byte, readOnly bool) error
	// Close closes an open container, which nothing may use any more.
	Close(ctx context.Context, name string) error
	// Opens reports whether the key opens the LUKS container on device,
	// without opening it.
	Opens(ctx context.Context, device string, key []byte) (bool, error)
	// Format makes a LUKS2 container on device that the key opens, which
	// destroys what is on the device.
	Format(ctx context.Context, device string, key []byte) error
}

// CryptContainer is an open LUKS container.
type CryptContainer struct {
	// Name is its name under /dev/mapper.
	Name string `json:"name" doc:"Its name under /dev/mapper"`
	// Device is the disk or partition it is on, by its kernel path.
	Device   string `json:"device" doc:"The disk or partition it is on, by its kernel path"`
	ReadOnly bool   `json:"readOnly" doc:"Whether it was opened read-only"`
	// Volume is the opened container as a block device: its kernel name
	// and path, its link under /dev/disk/by-id, its size and the
	// filesystem in it.
	Volume Disk `json:"volume" doc:"The opened container as a block device, with the filesystem in it"`
}

// FSTypeLUKS is what blkid calls a device that holds a LUKS container.
const FSTypeLUKS = "crypto_LUKS"

var cryptNamePattern = lazyregexp.New(`^racksail-[a-z0-9][a-z0-9_.-]{0,100}$`)

// ValidCryptName reports whether a container may be opened under a name:
// the agent's own containers' names start with racksail-, so it never
// touches the system's.
func ValidCryptName(name string) bool { return cryptNamePattern.MatchString(name) }

// CryptByID is the link udev keeps for an open container under
// /dev/disk/by-id, which names it whatever the kernel calls it.
func CryptByID(name string) string { return DiskByIDDir + "/dm-name-" + name }

// CryptName is the name a container's link under /dev/disk/by-id gives it,
// if it is one of the agent's.
func CryptName(link string) (string, bool) {
	name, ok := strings.CutPrefix(link, DiskByIDDir+"/dm-name-")
	return name, ok && ValidCryptName(name)
}

// CheckCryptKey refuses a key cryptsetup can't take: none at all, or one
// larger than a key file may be.
func CheckCryptKey(key []byte) error {
	if len(key) == 0 || len(key) > 8<<20 {
		return fmt.Errorf("a key is between 1 byte and 8 MiB: %w", ErrInvalid)
	}
	return nil
}
