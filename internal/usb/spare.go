package usb

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Why a disk can't become a spare stick.
var (
	ErrNotUSB     = errors.New("the disk isn't a USB stick")
	ErrDiskSmall  = errors.New("the stick is too small")
	ErrDiskInUse  = errors.New("the server uses something on the stick")
	ErrDiskOfPool = errors.New("the stick belongs to a pool, or is encrypted")
	ErrUnraid     = errors.New("it is Unraid's stick, the way back to Unraid")
)

// poolSignatures are what the disks of pools and encrypted disks hold. One
// may belong to a pool that is stopped, or that another server had.
var poolSignatures = []string{"btrfs", "linux_raid_member", "zfs_member", "LVM2_member", "crypto_LUKS", "bcache"}

// Runs reports whether a disk is the stick with the UUID, which a server
// runs from.
func Runs(d system.Disk, uuid string) bool {
	return d.System || slices.ContainsFunc(d.Partitions, func(p system.Partition) bool { return p.UUID == uuid })
}

// CheckSpare says what speaks against making a spare stick of a disk, whose
// contents that takes.
func CheckSpare(d system.Disk) error {
	fsTypes, labels, inUse := []string{d.FSType}, []string{d.Label}, len(d.MountPoints)+len(d.Holders) > 0
	for _, p := range d.Partitions {
		fsTypes, labels = append(fsTypes, p.FSType), append(labels, p.Label)
		inUse = inUse || len(p.MountPoints)+len(p.Holders) > 0
	}
	switch {
	case d.Transport != "usb" || d.ByID == "":
		return ErrNotUSB
	case inUse:
		return ErrDiskInUse
	case slices.ContainsFunc(fsTypes, func(t string) bool { return slices.Contains(poolSignatures, t) }):
		return ErrDiskOfPool
	case slices.Contains(labels, system.UnraidStickLabel):
		return ErrUnraid
	case d.SizeBytes < LeastStick:
		return ErrDiskSmall
	}
	return nil
}

// Spare makes a second stick that starts this server, for the day its own
// one breaks: with the image that one starts, the server's settings and the
// newest copy of the panel's. Nothing ties a server to one stick. Settings
// that change later are on the data pool, where a start from the spare
// finds them, but a panel can't go back to an image with an older Racksail
// than the one that wrote its database.
func Spare(ctx context.Context, sys *system.Backend, disk string) error {
	st, ok, err := ReadState(ctx, sys.Files)
	if err != nil {
		return err
	}
	if !ok || st.Phase != PhaseReady {
		return ErrNoData
	}
	entries, err := Collect(ctx, sys.Files)
	if err != nil {
		return err
	}
	settings, err := Pack(entries)
	if err != nil {
		return err
	}
	own, err := Open(sys, st.Stick)
	if err != nil {
		return err
	}
	return own.locked(ctx, func() error {
		return own.with(ctx, "ro", func() error {
			on, err := own.read(ctx)
			if err != nil {
				return err
			}
			image, ok := on.Image(on.Choice.Image)
			if !ok {
				return fmt.Errorf("the image %s on the server's own stick: %w", on.Choice.Image, errDamaged)
			}
			spare, err := Make(ctx, sys, NewStick{
				Disk: disk, Image: image, From: []string{own.path(layersDir), own.path(imageDir(image.Version))}, Settings: settings,
			})
			if err != nil {
				return err
			}
			copies, err := own.copies(ctx)
			if err != nil || len(copies) == 0 {
				return err
			}
			return spare.PutCopy(ctx, sys.Files, own.path(path.Join(settingsDir, copies[0].Name)), copies[0].Time)
		})
	})
}
