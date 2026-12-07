package system

import (
	"bytes"
	"fmt"
	"path"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// InstallTarget is where the installer mounts the system it installs, as
// Debian's own installer does. Only the installer's local operations reach
// below it.
const InstallTarget = "/target"

// SystemLabel labels the Btrfs filesystem that holds a Racksail server's
// system, and ESPLabel its EFI system partitions.
const (
	SystemLabel = "racksail"
	ESPLabel    = "EFI"
)

// SystemSubvolume is one subvolume of the system's Btrfs filesystem and where
// it is mounted.
type SystemSubvolume struct {
	Name  string `json:"name" doc:"The subvolume's name at the top of the filesystem, such as @log"`
	Mount string `json:"mount" doc:"Where the installed system mounts it"`
	// NoCOW turns copy-on-write off for what is written there, as database
	// files need, and leaves out compression, which needs copy-on-write.
	NoCOW bool `json:"noCow,omitempty" doc:"Whether copy-on-write is off for its files, as for databases"`
	// Data marks subvolumes that hold what a reinstall keeps.
	Data bool `json:"data,omitempty" doc:"Whether a reinstall that keeps data keeps it"`
}

// SystemSubvolumes is the layout of every Racksail server's system disk, in
// the order they are mounted: the root first, then what sits below it.
var SystemSubvolumes = []SystemSubvolume{
	{Name: "@", Mount: "/"},
	{Name: "@log", Mount: "/var/log", Data: true},
	{Name: "@state", Mount: StateDir, Data: true},
	{Name: "@srv", Mount: "/srv/racksail", Data: true},
	{Name: "@db", Mount: "/var/lib/racksail-db", NoCOW: true, Data: true},
	{Name: "@snapshots", Mount: "/.snapshots", Data: true},
}

// SubvolumeMountOptions are the options the system mounts a subvolume with.
func SubvolumeMountOptions(sv SystemSubvolume) []string {
	opts := []string{"noatime"}
	if !sv.NoCOW {
		opts = append(opts, "compress=zstd:1")
	}
	return append(opts, "subvol=/"+sv.Name)
}

var (
	rootUUIDPattern = lazyregexp.New(`^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$`)
	// FAT filesystems have a 32-bit serial number; the simulated server's
	// and some tools' are written like other UUIDs.
	fatUUIDPattern = lazyregexp.New(`^([0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}|[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12})$`)
)

// Fstab is the file systems table of an installed server.
type Fstab struct {
	// RootUUID is the UUID of the system's Btrfs filesystem, shared by every
	// device of a mirrored one.
	RootUUID string
	// ESPUUID is the EFI system partition mounted at /boot/efi; empty when
	// the server boots with BIOS only.
	ESPUUID    string
	Subvolumes []SystemSubvolume
}

// Validate checks the UUIDs and the subvolumes.
func (f Fstab) Validate() error {
	if !rootUUIDPattern.MatchString(f.RootUUID) {
		return fmt.Errorf("root filesystem UUID %q: %w", f.RootUUID, ErrInvalid)
	}
	if f.ESPUUID != "" && !fatUUIDPattern.MatchString(f.ESPUUID) {
		return fmt.Errorf("EFI system partition UUID %q: %w", f.ESPUUID, ErrInvalid)
	}
	if len(f.Subvolumes) == 0 || f.Subvolumes[0].Mount != "/" {
		return fmt.Errorf("the first subvolume must be mounted at /: %w", ErrInvalid)
	}
	for _, sv := range f.Subvolumes {
		if !strings.HasPrefix(sv.Name, "@") || strings.ContainsAny(sv.Name, "/ \t\n") || path.Clean(sv.Mount) != sv.Mount || !path.IsAbs(sv.Mount) {
			return fmt.Errorf("subvolume %q at %q: %w", sv.Name, sv.Mount, ErrInvalid)
		}
	}
	return nil
}

// Render writes /etc/fstab. Every subvolume is mounted by the filesystem's
// UUID, which every device of a mirrored filesystem shares, so it mounts
// whichever disk the kernel finds first. The ESP is nofail: the system still
// boots, and the panel says so, when the disk holding it has gone.
func (f Fstab) Render() ([]byte, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	b.WriteString("# Written by the Racksail installer. The system's Btrfs subvolumes and\n# its EFI system partition.\n")
	b.WriteString("# <file system>\t<mount point>\t<type>\t<options>\t<dump>\t<pass>\n")
	for _, sv := range f.Subvolumes {
		fmt.Fprintf(&b, "UUID=%s\t%s\tbtrfs\t%s\t0\t0\n", f.RootUUID, sv.Mount, strings.Join(SubvolumeMountOptions(sv), ","))
	}
	if f.ESPUUID != "" {
		fmt.Fprintf(&b, "UUID=%s\t/boot/efi\tvfat\tumask=0077,nofail\t0\t1\n", strings.ToUpper(f.ESPUUID))
	}
	return b.Bytes(), nil
}

// Hosts renders /etc/hosts for an installed server named fqdn.
func Hosts(fqdn string) []byte {
	short, _, _ := strings.Cut(fqdn, ".")
	names := short
	if fqdn != short {
		names = fqdn + " " + short
	}
	return []byte("127.0.0.1\tlocalhost\n127.0.1.1\t" + names + "\n\n" +
		"# IPv6\n::1\tlocalhost ip6-localhost ip6-loopback\nff02::1\tip6-allnodes\nff02::2\tip6-allrouters\n")
}
