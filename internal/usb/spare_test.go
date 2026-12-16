package usb

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestSpare(t *testing.T) {
	ctx := t.Context()
	m := newServer(t, &Config{Admin: "admin", Pool: btrfsPool()})
	m.withStick()
	m.plug("")
	begin(t, m, "1.2.3+20261215", time.Second)
	m.write("/etc/hostname", "nas\n")
	for _, f := range efiFiles {
		m.write(f.from, "Debian's "+filepath.Base(f.from))
	}
	m.write(testDevice+"/"+settingsDir+"/panel-20261214T100000.age", ageHeader+"older")
	m.write(testDevice+"/"+settingsDir+"/panel-20261215T100000.age", ageHeader+"newer")
	m.reply = func(line string) (string, error) {
		if strings.HasPrefix(line, "/usr/sbin/mkfs.vfat ") {
			return "", os.MkdirAll(m.path("/dev/sdb2"), 0o755)
		}
		return "", nil
	}
	before := m.list(testDevice)
	if err := Spare(ctx, m.sys, "/dev/sdb"); err != nil {
		t.Fatal(err)
	}
	if after := m.list(testDevice); strings.Join(after, " ") != strings.Join(before, " ") {
		t.Errorf("the server's own stick holds %v, not %v as before", after, before)
	}
	spare := &Stick{sys: m.sys, device: "/dev/sdb2", dir: RunDir + "/test"}
	on, err := spare.Read(ctx)
	if err != nil || on.Choice != (Choice{Image: "1.2.3+20261215"}) || on.Trial != (Trial{}) || len(on.Images) != 1 || len(on.layers) != 2 {
		t.Errorf("the spare stick holds %+v (%v)", on, err)
	}
	_, packed, err := spare.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	entries, cfg, err := Unpack(packed)
	if err != nil || cfg.Admin != "admin" || cfg.Pool == nil || cfg.Pool.Name != "tank" {
		t.Errorf("a server starts from the spare with %+v (%v)", cfg, err)
	}
	name := ""
	for _, e := range entries {
		if e.Path == "/etc/hostname" {
			name = string(e.Data)
		}
	}
	if name != "nas\n" {
		t.Errorf("a server that starts from the spare is called %q", name)
	}
	if copies, err := spare.Copies(ctx); err != nil || len(copies) != 1 || copies[0].Time.Day() != 15 {
		t.Errorf("the spare has the copies %+v (%v)", copies, err)
	}
	if got := m.read("/dev/sdb2/EFI/BOOT/BOOTX64.EFI"); got != "Debian's shimx64.efi.signed" {
		t.Errorf("UEFI starts %q", got)
	}

	if err := os.RemoveAll(m.path(testDevice)); err != nil {
		t.Fatal(err)
	}
	if err := Spare(ctx, m.sys, "/dev/sdb"); !errors.Is(err, ErrNoStick) {
		t.Errorf("made a spare without the server's stick: %v", err)
	}
	// A server that keeps nothing has nothing to come back to.
	blank := newServer(t, nil)
	blank.withStick()
	begin(t, blank, "1.2.3+20261215", 0)
	if err := Spare(ctx, blank.sys, "/dev/sdb"); !errors.Is(err, ErrNoData) {
		t.Errorf("made a spare of a server without data: %v", err)
	}
}

func TestCheckSpare(t *testing.T) {
	stick := system.Disk{Name: "sdb", ByID: "/dev/disk/by-id/usb-SIM_1-0:0", Transport: "usb", SizeBytes: 16e9}
	with := func(change func(d *system.Disk)) system.Disk {
		d := stick
		change(&d)
		return d
	}
	part := func(p system.Partition) system.Disk {
		return with(func(d *system.Disk) { d.Partitions = []system.Partition{{Number: 1}, p} })
	}
	for _, tt := range []struct {
		what string
		disk system.Disk
		want error
	}{
		{"an empty stick", stick, nil},
		{"a stick with files", part(system.Partition{Number: 2, FSType: "exfat", Label: "PHOTOS"}), nil},
		{"an older spare", part(system.Partition{Number: 2, FSType: "vfat", Label: system.StickLabel, UUID: "0000-0001"}), nil},
		{"a disk inside", with(func(d *system.Disk) { d.Transport = "sata" }), ErrNotUSB},
		{"a reader without a name", with(func(d *system.Disk) { d.ByID = "" }), ErrNotUSB},
		{"a small stick", with(func(d *system.Disk) { d.SizeBytes = 2e9 }), ErrDiskSmall},
		{"a stick that is mounted", part(system.Partition{Number: 2, FSType: "vfat", MountPoints: []string{"/mnt"}}), ErrDiskInUse},
		{"a disk something is built on", with(func(d *system.Disk) { d.Holders = []string{"md0"} }), ErrDiskInUse},
		{"a pool that is stopped", with(func(d *system.Disk) { d.FSType = "btrfs" }), ErrDiskOfPool},
		{"a part of an array", part(system.Partition{Number: 2, FSType: "linux_raid_member"}), ErrDiskOfPool},
		{"Unraid's stick", part(system.Partition{Number: 2, FSType: "vfat", Label: system.UnraidStickLabel}), ErrUnraid},
	} {
		if err := CheckSpare(tt.disk); !errors.Is(err, tt.want) {
			t.Errorf("%s: %v, not %v", tt.what, err, tt.want)
		}
	}
	own := part(system.Partition{Number: 2, FSType: "vfat", Label: system.StickLabel, UUID: testUUID})
	if !Runs(own, testUUID) || Runs(stick, testUUID) || !Runs(with(func(d *system.Disk) { d.System = true }), testUUID) {
		t.Error("the stick a server runs from isn't told from others")
	}
}
