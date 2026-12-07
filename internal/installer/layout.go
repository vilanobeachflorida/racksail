package installer

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Partition sizes of a system disk.
const (
	biosBootBytes = 1 << 20
	espBytes      = 1 << 30
	// MinDiskBytes is the smallest system disk Racksail installs on, the
	// minimum server of decision R5.
	MinDiskBytes = 20 * 1000 * 1000 * 1000
)

// DiskLayout is what the installer does with one disk.
type DiskLayout struct {
	// Device is the disk as the answers name it, Name its kernel name.
	Device string `json:"device"`
	Name   string `json:"name"`
	// Partitions are written to the disk, unless the install keeps data.
	Partitions []system.PartitionSpec `json:"partitions,omitempty"`
	ESP        string                 `json:"esp,omitempty"`
	Root       string                 `json:"root"`
	BIOS       bool                   `json:"bios,omitempty"`
}

// Layout is how an install lays out its disks.
type Layout struct {
	Arch  string       `json:"arch"`
	Disks []DiskLayout `json:"disks"`
	// Root is the system's Btrfs filesystem, over every disk's root
	// partition.
	Root       system.FormatSpec        `json:"root"`
	Subvolumes []system.SystemSubvolume `json:"subvolumes"`
	// KeepData reinstalls over an existing Racksail system, keeping its
	// data subvolumes.
	KeepData bool `json:"keepData,omitempty"`
}

// ESPs are the layout's EFI system partitions, the one mounted at /boot/efi
// first.
func (l *Layout) ESPs() []string {
	var out []string
	for _, d := range l.Disks {
		if d.ESP != "" {
			out = append(out, d.ESP)
		}
	}
	return out
}

// BIOSDisks are the disks that get GRUB for BIOS firmware.
func (l *Layout) BIOSDisks() []string {
	var out []string
	for _, d := range l.Disks {
		if d.BIOS {
			out = append(out, "/dev/"+d.Name)
		}
	}
	return out
}

// partitionPath names a disk's partition as the kernel does: nvme0n1p1,
// but sda1.
func partitionPath(disk string, n int) string {
	if disk != "" && disk[len(disk)-1] >= '0' && disk[len(disk)-1] <= '9' {
		return fmt.Sprintf("/dev/%sp%d", disk, n)
	}
	return fmt.Sprintf("/dev/%s%d", disk, n)
}

// Errors the disk plan explains.
var (
	ErrDiskNotFound  = errors.New("the disk isn't on this machine")
	ErrDiskTooSmall  = errors.New("the disk is smaller than the 20 GB Racksail needs")
	ErrDiskInUse     = errors.New("the disk is in use")
	ErrNothingToKeep = errors.New("the disks hold no Racksail system whose data could be kept")
)

// profilesFor returns the Btrfs profiles of a layout over n devices.
func profilesFor(layout, profile string, n int) (system.BtrfsProfiles, error) {
	switch layout {
	case "single":
		return system.BtrfsProfiles{Data: "single", Metadata: "dup"}, nil
	case "mirror":
		return system.BtrfsProfiles{Data: "raid1", Metadata: "raid1"}, nil
	case "custom":
		min := map[string]int{"single": 1, "raid1": 2, "raid1c3": 3, "raid10": 4}[profile]
		if min == 0 {
			return system.BtrfsProfiles{}, fmt.Errorf("the data profile %q isn't one of single, raid1, raid1c3 or raid10", profile)
		}
		if n < min {
			return system.BtrfsProfiles{}, fmt.Errorf("the %s profile needs at least %d disks, and %d were chosen", profile, min, n)
		}
		meta := map[string]string{"single": "raid1", "raid1": "raid1", "raid1c3": "raid1c3", "raid10": "raid1"}[profile]
		if n == 1 {
			meta = "dup"
		}
		return system.BtrfsProfiles{Data: profile, Metadata: meta}, nil
	}
	return system.BtrfsProfiles{}, fmt.Errorf("the disk layout %q isn't single, mirror or custom", layout)
}

// PlanLayout works out how to lay out the disks the answers chose on a
// machine whose disks are inv, for arch. amd64 disks get a BIOS boot
// partition as well as an EFI system partition, so the system boots either
// way; arm64 boots with UEFI only.
func PlanLayout(d Disks, inv []system.Disk, arch string) (*Layout, error) {
	if arch != "amd64" && arch != "arm64" {
		return nil, fmt.Errorf("the installer supports amd64 and arm64, not %s", arch)
	}
	if len(d.Devices) == 0 {
		return nil, errors.New("choose at least one disk")
	}
	profiles, err := profilesFor(d.Layout, d.Profile, len(d.Devices))
	if err != nil {
		return nil, err
	}
	l := &Layout{Arch: arch, KeepData: d.KeepData, Subvolumes: slices.Clone(system.SystemSubvolumes)}
	l.Root = system.FormatSpec{Type: "btrfs", Label: system.SystemLabel, Profiles: profiles}
	seen := map[string]bool{}
	for _, dev := range d.Devices {
		found, ok := system.FindDevice(inv, dev)
		if !ok || found.Partition != nil {
			return nil, fmt.Errorf("%s: %w", dev, ErrDiskNotFound)
		}
		disk := found.Disk
		if seen[disk.Name] {
			return nil, fmt.Errorf("%s is chosen twice", dev)
		}
		seen[disk.Name] = true
		if disk.System || len(disk.MountPoints) > 0 || len(disk.Holders) > 0 {
			return nil, fmt.Errorf("%s: %w", dev, ErrDiskInUse)
		}
		for _, p := range disk.Partitions {
			if len(p.MountPoints) > 0 || len(p.Holders) > 0 {
				return nil, fmt.Errorf("%s (%s is mounted or in use): %w", dev, p.Path, ErrDiskInUse)
			}
		}
		if disk.SizeBytes < MinDiskBytes {
			return nil, fmt.Errorf("%s: %w", dev, ErrDiskTooSmall)
		}
		dl := DiskLayout{Device: dev, Name: disk.Name}
		if d.KeepData {
			if err := keptPartitions(&dl, disk); err != nil {
				return nil, err
			}
		} else {
			n := 1
			if arch == "amd64" {
				dl.Partitions = append(dl.Partitions, system.PartitionSpec{Number: n, SizeBytes: biosBootBytes, Type: "bios", Name: "BIOS"})
				dl.BIOS = true
				n++
			}
			dl.Partitions = append(dl.Partitions,
				system.PartitionSpec{Number: n, SizeBytes: espBytes, Type: "efi", Name: system.ESPLabel},
				system.PartitionSpec{Number: n + 1, Type: "linux", Name: system.SystemLabel})
			dl.ESP = partitionPath(disk.Name, n)
			dl.Root = partitionPath(disk.Name, n+1)
		}
		l.Disks = append(l.Disks, dl)
		l.Root.Devices = append(l.Root.Devices, dl.Root)
	}
	if d.KeepData {
		if err := sameFilesystem(l, inv); err != nil {
			return nil, err
		}
	}
	return l, nil
}

// keptPartitions finds the partitions of an existing Racksail system on a
// disk a reinstall keeps the data of.
func keptPartitions(dl *DiskLayout, disk system.Disk) error {
	for _, p := range disk.Partitions {
		switch {
		case p.FSType == "btrfs" && p.Label == system.SystemLabel:
			dl.Root = p.Path
		case p.FSType == "vfat" && dl.ESP == "":
			dl.ESP = p.Path
		case p.FSType == "" && p.SizeBytes <= 8*biosBootBytes && p.Number == 1:
			dl.BIOS = true
		}
	}
	if dl.Root == "" {
		return fmt.Errorf("%s: %w", dl.Device, ErrNothingToKeep)
	}
	return nil
}

// sameFilesystem checks that a reinstall's disks are all of one existing
// system's filesystem, and all of it.
func sameFilesystem(l *Layout, inv []system.Disk) error {
	var uuid string
	for _, dev := range l.Root.Devices {
		found, _ := system.FindDevice(inv, dev)
		switch {
		case uuid == "":
			uuid = found.UUID()
		case !strings.EqualFold(uuid, found.UUID()):
			return fmt.Errorf("%s belongs to another filesystem than %s: %w", dev, l.Root.Devices[0], ErrNothingToKeep)
		}
	}
	members := 0
	for _, x := range Existing(inv) {
		if x.Racksail && strings.EqualFold(x.UUID, uuid) {
			members = len(x.Devices)
		}
	}
	if members != len(l.Root.Devices) {
		return fmt.Errorf("the system's filesystem spans %d disks, so choose all of them: %w", members, ErrNothingToKeep)
	}
	return nil
}

// Found is data the installer found on the machine's disks.
type Found struct {
	// Racksail says it is the system filesystem of a Racksail server,
	// which a reinstall can keep the data of.
	Racksail bool   `json:"racksail"`
	FSType   string `json:"fsType"`
	Label    string `json:"label,omitempty"`
	UUID     string `json:"uuid,omitempty"`
	// Devices are the partitions or disks it is on, and Disks their disks.
	Devices []string `json:"devices"`
	Disks   []string `json:"disks"`
}

// foundKinds are the messages naming what a filesystem type holds, by the
// name blkid gives the type.
var foundKinds = map[string]string{
	"linux_raid_member": "installer.found.raid", "LVM2_member": "installer.found.lvm", "crypto_LUKS": "installer.found.luks",
	"zfs_member": "installer.found.zfs", "ntfs": "installer.found.ntfs", "vfat": "installer.found.vfat",
}

// Describe says what was found in a sentence, in English.
func (f Found) Describe() string { return f.DescribeIn(English()) }

// DescribeIn says what was found in a sentence, in the language of w.
func (f Found) DescribeIn(w i18n.Words) string {
	var what string
	switch key, ok := foundKinds[f.FSType]; {
	case f.Racksail:
		what = w.Say("installer.found.racksail")
	case ok:
		what = w.Say(key)
	default:
		what = w.Say("installer.found.filesystem", "type", f.FSType)
	}
	devices := strings.Join(f.Devices, ", ")
	if f.Label != "" && !f.Racksail {
		return w.Say("installer.found.labelled", "what", what, "label", f.Label, "devices", devices)
	}
	return w.Say("installer.found.on", "what", what, "devices", devices)
}

// Existing lists the data on the machine's disks other than the running
// system, grouping the devices of a multi-device filesystem, so the
// installer can say what installing erases and offer to keep a Racksail
// system's data.
func Existing(inv []system.Disk) []Found {
	var out []Found
	index := map[string]int{}
	add := func(disk system.Disk, dev, fstype, label, uuid string) {
		if fstype == "" || (fstype == "vfat" && label == system.ESPLabel) {
			return
		}
		key := fstype + "\x00" + strings.ToLower(uuid)
		if i, ok := index[key]; ok && uuid != "" {
			out[i].Devices = append(out[i].Devices, dev)
			if !slices.Contains(out[i].Disks, disk.Path) {
				out[i].Disks = append(out[i].Disks, disk.Path)
			}
			return
		}
		index[key] = len(out)
		out = append(out, Found{
			Racksail: fstype == "btrfs" && label == system.SystemLabel,
			FSType:   fstype, Label: label, UUID: uuid, Devices: []string{dev}, Disks: []string{disk.Path},
		})
	}
	for _, d := range inv {
		if d.System {
			continue
		}
		add(d, d.Path, d.FSType, d.Label, d.UUID)
		for _, p := range d.Partitions {
			add(d, p.Path, p.FSType, p.Label, p.UUID)
		}
	}
	return out
}
