package sim

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// poolClock is a time tests move on.
type poolClock struct{ now time.Time }

func (c *poolClock) Now() time.Time { return c.now }

func newClockMachine() (*Machine, *poolClock) {
	c := &poolClock{now: time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)}
	return New(Options{Clock: c.Now}), c
}

func TestRAIDArrays(t *testing.T) {
	ctx := context.Background()
	m, c := newClockMachine()
	b := m.Backend()
	uuid := "3f2b8c6e:9d1a4b7c:5e6f7a8b:9c0d1e2f"
	spec := system.MDCreate{Name: "tank", UUID: uuid, Level: "raid1", Devices: []string{"/dev/disk/by-id/ata-SIM_HDD_4TB_H0001", "/dev/disk/by-id/ata-SIM_HDD_4TB_H0002"}}
	if err := b.RAID.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := b.RAID.Create(ctx, spec); !errors.Is(err, system.ErrExists) {
		t.Errorf("creating it twice: %v", err)
	}
	disks, _ := b.Disks.List(ctx)
	for _, d := range disks {
		if (d.Name == "sda" || d.Name == "sdb") && (len(d.Holders) != 1 || d.FSType != "linux_raid_member") {
			t.Errorf("%s = %+v", d.Name, d)
		}
	}
	arrays, err := b.RAID.Arrays(ctx)
	if err != nil || len(arrays) != 1 || arrays[0].State != "resyncing" || arrays[0].SizeBytes != 4e12 {
		t.Fatalf("arrays = %+v, %v", arrays, err)
	}
	c.now = c.now.Add(time.Hour)
	arrays, _ = b.RAID.Arrays(ctx)
	if arrays[0].State != "clean" || arrays[0].SyncAction != "idle" {
		t.Fatalf("after the resync: %+v", arrays[0])
	}
	// The array holds a filesystem that a mount unit mounts.
	dev := system.MDByID(uuid)
	if err := b.Disks.Format(ctx, system.FormatSpec{Type: "xfs", Devices: []string{dev}, Label: "rs01"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.Mkdir(ctx, "/mnt/racksail/tank", 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	unit := "[Mount]\nWhat=" + dev + "\nWhere=/mnt/racksail/tank\nType=xfs\nOptions=noatime,nosuid,nodev\n[Install]\nWantedBy=multi-user.target\n"
	if err := b.Units.WriteUnit(ctx, "mnt-racksail-tank.mount", []byte(unit)); err != nil {
		t.Fatal(err)
	}
	if err := b.Units.Start(ctx, "mnt-racksail-tank.mount"); err != nil {
		t.Fatal(err)
	}
	u, err := b.Mounts.Usage(ctx, "/mnt/racksail/tank")
	if err != nil || u.SizeBytes != 4e12 || u.FSType != "xfs" {
		t.Fatalf("usage = %+v, %v", u, err)
	}
	if err := b.RAID.Stop(ctx, "tank"); err == nil {
		t.Error("stopped an array that is mounted")
	}
	// A disk is pulled; the array runs without it and rebuilds onto a new
	// one.
	if err := m.RemoveDisk("sdb"); err != nil {
		t.Fatal(err)
	}
	arrays, _ = b.RAID.Arrays(ctx)
	if !arrays[0].Degraded || arrays[0].State != "degraded" {
		t.Fatalf("without sdb: %+v", arrays[0])
	}
	if err := m.AddDisk(system.Disk{Name: "sdc", Model: "SIM HDD", Serial: "H0009", SizeBytes: 4e12, Rotational: true}); err != nil {
		t.Fatal(err)
	}
	if err := b.RAID.Add(ctx, "tank", "/dev/disk/by-id/ata-SIM_HDD_H0009"); err != nil {
		t.Fatal(err)
	}
	arrays, _ = b.RAID.Arrays(ctx)
	if arrays[0].State != "recovering" {
		t.Fatalf("rebuilding: %+v", arrays[0])
	}
	c.now = c.now.Add(time.Hour)
	arrays, _ = b.RAID.Arrays(ctx)
	if arrays[0].Degraded || arrays[0].State != "clean" {
		t.Fatalf("after rebuilding: %+v", arrays[0])
	}
	// Grown onto a third disk as RAID 5, the array holds twice as much,
	// which its filesystem uses once it is grown too.
	if err := m.AddDisk(system.Disk{Name: "sdd", Model: "SIM HDD", Serial: "H0010", SizeBytes: 4e12, Rotational: true}); err != nil {
		t.Fatal(err)
	}
	if err := b.RAID.Add(ctx, "tank", "/dev/disk/by-id/ata-SIM_HDD_H0010"); err != nil {
		t.Fatal(err)
	}
	if err := b.RAID.Grow(ctx, "tank", 3, "raid5"); err != nil {
		t.Fatal(err)
	}
	if room, err := b.RAID.FilesystemRoom(ctx, "tank", "/mnt/racksail/tank"); err != nil || room != 4e12 {
		t.Fatalf("room after growing the array: %d, %v", room, err)
	}
	if u, _ := b.Mounts.Usage(ctx, "/mnt/racksail/tank"); u.SizeBytes != 4e12 {
		t.Fatalf("the filesystem grew with the array: %+v", u)
	}
	c.now = c.now.Add(time.Hour)
	if err := b.RAID.GrowFilesystem(ctx, "tank", "/mnt/racksail/tank"); err != nil {
		t.Fatal(err)
	}
	if u, err := b.Mounts.Usage(ctx, "/mnt/racksail/tank"); err != nil || u.SizeBytes != 8e12 {
		t.Fatalf("usage after growing the filesystem = %+v, %v", u, err)
	}
	if room, _ := b.RAID.FilesystemRoom(ctx, "tank", "/mnt/racksail/tank"); room != 0 {
		t.Errorf("room once the filesystem fills the array: %d", room)
	}
	if _, err := b.RAID.FilesystemRoom(ctx, "tank", "/mnt/racksail/other"); err == nil {
		t.Error("the room of a filesystem mounted elsewhere")
	}
	// Stopped, the array is foreign until it is assembled again, read-only.
	if err := b.Units.Stop(ctx, "mnt-racksail-tank.mount"); err != nil {
		t.Fatal(err)
	}
	if err := b.RAID.Stop(ctx, "tank"); err != nil {
		t.Fatal(err)
	}
	foreign, _ := b.RAID.Foreign(ctx)
	if len(foreign) != 1 || foreign[0].UUID != uuid {
		t.Fatalf("foreign = %+v", foreign)
	}
	if err := b.RAID.Assemble(ctx, uuid, "back", true); err != nil {
		t.Fatal(err)
	}
	arrays, _ = b.RAID.Arrays(ctx)
	if len(arrays) != 1 || arrays[0].Name != "back" || !arrays[0].ReadOnly || arrays[0].FSType != "xfs" {
		t.Fatalf("assembled = %+v", arrays)
	}
}

func TestZFS(t *testing.T) {
	ctx := context.Background()
	m, c := newClockMachine()
	b := m.Backend()
	for i, serial := range []string{"Z1", "Z2", "Z3"} {
		if err := m.AddDisk(system.Disk{Name: "sd" + string(rune('c'+i)), Model: "SIM", Serial: serial, SizeBytes: 2e12, Rotational: true}); err != nil {
			t.Fatal(err)
		}
	}
	if st, _ := b.ZFS.Status(ctx); st.Installed || st.Loaded || !st.SecureBoot {
		t.Fatalf("before installing: %+v", st)
	}
	setUpZFS(t, m)
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "zfs-dkms"}, system.PackageRequest{Name: "zfsutils-linux"}); err != nil {
		t.Fatal(err)
	}
	spec := system.ZPoolCreate{Name: "deep", Mountpoint: "/mnt/racksail/deep", Vdevs: []system.ZVdevSpec{{Type: "raidz1",
		Devices: []string{"/dev/disk/by-id/ata-SIM_Z1", "/dev/disk/by-id/ata-SIM_Z2", "/dev/disk/by-id/ata-SIM_Z3"}}}}
	if err := b.ZFS.Create(ctx, spec); err == nil {
		t.Fatal("ZFS loaded before its key was enrolled")
	}
	if err := b.ZFS.EnrollKey(ctx, "correct horse"); err != nil {
		t.Fatal(err)
	}
	if st, _ := b.ZFS.Status(ctx); !st.KeyPending || st.Loaded {
		t.Fatalf("before the restart: %+v", st)
	}
	m.Reboot()
	if st, _ := b.ZFS.Status(ctx); !st.Loaded || !st.KeyEnrolled {
		t.Fatalf("after the restart: %+v", st)
	}
	if err := b.ZFS.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	pools, _ := b.ZFS.Pools(ctx)
	if len(pools) != 1 || pools[0].SizeBytes != 4e12 || pools[0].Mountpoint != "/mnt/racksail/deep" {
		t.Fatalf("pools = %+v", pools)
	}
	if err := b.ZFS.CreateDataset(ctx, "deep/shares", nil); err != nil {
		t.Fatal(err)
	}
	if err := b.ZFS.CreateDataset(ctx, "deep/shares/media", map[string]string{"quota": "1000000"}); err != nil {
		t.Fatal(err)
	}
	props, _ := b.ZFS.Properties(ctx, "deep/shares/media")
	if props["quota"] != "1000000" || props["mountpoint"] != "/mnt/racksail/deep/shares/media" || props["compression"] != "lz4" {
		t.Fatalf("properties = %v", props)
	}
	file := "/mnt/racksail/deep/shares/media/a.txt"
	if err := b.Files.WriteFile(ctx, file, []byte("one"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := b.ZFS.Snapshot(ctx, "deep/shares/media", "first"); err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(time.Minute)
	b.Files.WriteFile(ctx, file, []byte("two"), 0o644, system.Owner{})
	if err := b.ZFS.Snapshot(ctx, "deep/shares/media", "second"); err != nil {
		t.Fatal(err)
	}
	if err := b.ZFS.Rollback(ctx, "deep/shares/media", "first"); err != nil {
		t.Fatal(err)
	}
	if data, _ := b.Files.ReadFile(ctx, file, 0); string(data) != "one" {
		t.Errorf("after the rollback the file holds %q", data)
	}
	if snaps, _ := b.ZFS.Snapshots(ctx, "deep/shares/media"); len(snaps) != 1 {
		t.Errorf("a rollback keeps the snapshots before it only: %+v", snaps)
	}
	// Exported and imported read-only, the pool keeps its data and takes
	// no writes.
	if err := b.ZFS.Export(ctx, "deep"); err != nil {
		t.Fatal(err)
	}
	importable, _ := b.ZFS.Importable(ctx)
	if len(importable) != 1 {
		t.Fatalf("importable = %+v", importable)
	}
	if err := b.ZFS.Import(ctx, "deep", "/mnt/racksail/deep", true); err != nil {
		t.Fatal(err)
	}
	// Its datasets mount at the pool's place as they sit below the pool's
	// own mount point, not below it again as an altroot would put them.
	mounts, _ := b.Mounts.List(ctx)
	targets := map[string]string{}
	for _, mt := range mounts {
		if mt.FSType == "zfs" {
			targets[mt.Source] = mt.Target
		}
	}
	if targets["deep"] != "/mnt/racksail/deep" || targets["deep/shares/media"] != "/mnt/racksail/deep/shares/media" {
		t.Errorf("read-only mounts = %v", targets)
	}
	if props, _ := b.ZFS.Properties(ctx, "deep"); props["mountpoint"] != "/mnt/racksail/deep" {
		t.Errorf("the read-only pool's mount point changed: %v", props)
	}
	if err := b.Files.WriteFile(ctx, file, []byte("three"), 0o644, system.Owner{}); err == nil {
		t.Error("wrote to a pool imported read-only")
	}
	if err := b.Disks.Wipe(ctx, "/dev/disk/by-id/ata-SIM_Z1"); err == nil {
		t.Error("wiped a disk of an imported pool")
	}
}

func TestBurnInAndSpinDown(t *testing.T) {
	ctx := context.Background()
	m, c := newClockMachine()
	b := m.Backend()
	if err := b.Tasks.StartBurnIn(ctx, "nvme0n1", system.BurnInSpec{Passes: 1}); err == nil {
		t.Error("burned in the system disk")
	}
	if err := b.Tasks.StartBurnIn(ctx, "sda", system.BurnInSpec{Passes: 1}); err != nil {
		t.Fatal(err)
	}
	st, _ := b.Tasks.BurnIn(ctx, "sda")
	if st.State != "running" || st.Pass != 1 || st.Pattern != 1 {
		t.Fatalf("started: %+v", st)
	}
	c.now = c.now.Add(5 * time.Minute)
	st, _ = b.Tasks.BurnIn(ctx, "sda")
	if st.State != "running" || st.Pattern < 2 {
		t.Fatalf("halfway: %+v", st)
	}
	c.now = c.now.Add(time.Hour)
	if st, _ = b.Tasks.BurnIn(ctx, "sda"); st.State != "passed" || st.BadBlocks != 0 {
		t.Fatalf("done: %+v", st)
	}
	m.DegradeDisk("sdb")
	if err := b.Tasks.StartBurnIn(ctx, "sdb", system.BurnInSpec{Passes: 2}); err != nil {
		t.Fatal(err)
	}
	c.now = c.now.Add(time.Hour)
	if st, _ = b.Tasks.BurnIn(ctx, "sdb"); st.State != "failed" || st.BadBlocks == 0 {
		t.Fatalf("a failing disk: %+v", st)
	}
	if err := b.Tasks.SpinDown(ctx, "sda"); err != nil {
		t.Fatal(err)
	}
	if p, _ := b.Tasks.PowerState(ctx, "sda"); p != system.PowerStandby {
		t.Errorf("after spinning down: %s", p)
	}
	if _, err := b.Disks.SMART(ctx, "sda"); err != nil {
		t.Fatal(err)
	}
	if p, _ := b.Tasks.PowerState(ctx, "sda"); p != system.PowerActive {
		t.Errorf("reading SMART woke it: %s", p)
	}
	if err := b.Tasks.SpinDown(ctx, "nvme1n1"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("an SSD doesn't spin: %v", err)
	}
}

func TestQueueRunsOneshotPrograms(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	b := m.Backend()
	ran := false
	m.SetProgram("/usr/bin/sim-task", func(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
		ran = len(cmd.Args) == 1 && cmd.Args[0] == "go"
		return system.Output{Stdout: []byte("done\n")}, nil
	})
	if err := b.Units.WriteUnit(ctx, "racksail-task.service", []byte("[Service]\nType=oneshot\nExecStart=/usr/bin/sim-task go\n")); err != nil {
		t.Fatal(err)
	}
	if err := b.Tasks.Queue(ctx, "racksail-task.service"); err != nil {
		t.Fatal(err)
	}
	if !ran {
		t.Error("the service's program didn't run")
	}
	if st, _ := b.Units.Status(ctx, "racksail-task.service"); st.Active() {
		t.Errorf("a oneshot service that finished is %s", st.ActiveState)
	}
}

func TestOneshotRunsItsStepsInOrder(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	b := m.Backend()
	var ran []string
	m.SetProgram("/usr/bin/sim-step", func(ctx context.Context, m *Machine, cmd system.Command) (system.Output, error) {
		ran = append(ran, cmd.Args[0])
		if cmd.Args[0] == "fail" {
			return system.Output{ExitCode: 1}, errors.New("exit status 1")
		}
		return system.Output{}, nil
	})
	unit := "[Service]\nType=oneshot\nExecStartPre=/usr/bin/sim-step pre\nExecStart=/usr/bin/sim-step %s\nExecStartPost=/usr/bin/sim-step post\n"
	if err := b.Units.WriteUnit(ctx, "racksail-task.service", fmt.Appendf(nil, unit, "main")); err != nil {
		t.Fatal(err)
	}
	if err := b.Tasks.Queue(ctx, "racksail-task.service"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ran, []string{"pre", "main", "post"}) {
		t.Fatalf("ran %v", ran)
	}
	// A step that fails stops the rest and fails the service.
	ran = nil
	if err := b.Units.WriteUnit(ctx, "racksail-task.service", fmt.Appendf(nil, unit, "fail")); err != nil {
		t.Fatal(err)
	}
	if err := b.Tasks.Queue(ctx, "racksail-task.service"); err != nil {
		t.Fatal(err)
	}
	if st, _ := b.Units.Status(ctx, "racksail-task.service"); !slices.Equal(ran, []string{"pre", "fail"}) || !st.Failed() {
		t.Fatalf("ran %v, the service is %s", ran, st.ActiveState)
	}
}

func TestBtrfsRunsWithoutADevice(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	b := m.Backend()
	if err := m.AddDisk(system.Disk{Name: "sdc", Model: "SIM HDD", Serial: "H0003", SizeBytes: 4e12}); err != nil {
		t.Fatal(err)
	}
	if err := b.Disks.Format(ctx, system.FormatSpec{Type: "btrfs", Devices: []string{"/dev/sda", "/dev/sdb"}, Label: "rs0123456789", Profiles: system.BtrfsProfiles{Data: "raid1", Metadata: "raid1"}}); err != nil {
		t.Fatal(err)
	}
	disks, _ := b.Disks.List(ctx)
	uuid := disks[slices.IndexFunc(disks, func(d system.Disk) bool { return d.Name == "sda" })].UUID
	mount := func(options string) error {
		unit := fmt.Sprintf("[Unit]\nDescription=tank\n\n[Mount]\nWhat=/dev/disk/by-uuid/%s\nWhere=/mnt/racksail/tank\nType=btrfs\nOptions=%s\n", uuid, options)
		if err := b.Units.WriteUnit(ctx, "mnt-racksail-tank.mount", []byte(unit)); err != nil {
			t.Fatal(err)
		}
		_ = b.Units.Stop(ctx, "mnt-racksail-tank.mount")
		return b.Units.Start(ctx, "mnt-racksail-tank.mount")
	}
	if err := mount("noatime"); err != nil {
		t.Fatal(err)
	}
	// The disk it was mounted from goes; it runs on from the other.
	if err := m.RemoveDisk("sda"); err != nil {
		t.Fatal(err)
	}
	u, err := b.Btrfs.Usage(ctx, "/mnt/racksail/tank")
	if err != nil || u.MissingDevices != 1 || u.MissingBytes != 4e12 || !slices.Equal(u.Devices, []string{"/dev/sdb"}) {
		t.Fatalf("usage without a device: %+v %v", u, err)
	}
	// Mounting it again needs udev to let its other device be used, and
	// -o degraded.
	if err := mount("noatime"); err == nil {
		t.Fatal("mounted a filesystem missing a device that udev holds back")
	}
	rule, err := system.DegradedRule("tank", uuid)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Files.WriteFile(ctx, system.DegradedRulePath("tank"), rule, 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := mount("noatime"); err == nil || !strings.Contains(err.Error(), "degraded") {
		t.Fatalf("mounted a filesystem missing a device without -o degraded: %v", err)
	}
	if err := mount("noatime,degraded"); err != nil {
		t.Fatal(err)
	}
	// What it writes with one device keeps one copy.
	if u, _ := b.Btrfs.Usage(ctx, "/mnt/racksail/tank"); !u.MultipleProfiles {
		t.Fatalf("writable with one device of raid1: %+v", u)
	}
	// raid1 keeps two devices: the missing one goes once another came.
	if err := b.Btrfs.RemoveDevice(ctx, "/mnt/racksail/tank", "missing"); err == nil {
		t.Fatal("went below two devices on raid1")
	}
	if err := b.Btrfs.AddDevice(ctx, "/mnt/racksail/tank", "/dev/sdc"); err != nil {
		t.Fatal(err)
	}
	if err := b.Btrfs.RemoveDevice(ctx, "/mnt/racksail/tank", "missing"); err != nil {
		t.Fatal(err)
	}
	if err := b.Btrfs.Balance(ctx, "/mnt/racksail/tank", system.BtrfsProfiles{Data: "raid1", Metadata: "raid1"}); err != nil {
		t.Fatal(err)
	}
	if u, _ := b.Btrfs.Usage(ctx, "/mnt/racksail/tank"); u.MissingDevices != 0 || u.MultipleProfiles || len(u.Devices) != 2 {
		t.Fatalf("after the rebuild: %+v", u)
	}
	// Two devices are as few as raid1 keeps, until a balance converts it.
	if err := b.Btrfs.RemoveDevice(ctx, "/mnt/racksail/tank", "/dev/sdb"); err == nil {
		t.Fatal("went below two devices on raid1")
	}
	if err := b.Btrfs.Balance(ctx, "/mnt/racksail/tank", system.BtrfsProfiles{Data: "single", Metadata: "dup"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Btrfs.RemoveDevice(ctx, "/mnt/racksail/tank", "/dev/sdb"); err != nil {
		t.Fatal(err)
	}
	if u, err := b.Btrfs.Usage(ctx, "/mnt/racksail/tank"); err != nil || !slices.Equal(u.Devices, []string{"/dev/sdc"}) {
		t.Fatalf("after taking out the device it was mounted from: %+v %v", u, err)
	}
}

func TestBtrfsRemovalNeedsRoom(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	b := m.Backend()
	for i, name := range []string{"sdc", "sdd", "sde"} {
		if err := m.AddDisk(system.Disk{Name: name, Model: "SIM SSD", Serial: fmt.Sprintf("T%04d", i), SizeBytes: 540e6}); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Disks.Format(ctx, system.FormatSpec{Type: "btrfs", Devices: []string{"/dev/sdc", "/dev/sdd", "/dev/sde"}, Label: "rs0123456789", Profiles: system.BtrfsProfiles{Data: "single", Metadata: "raid1"}}); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.Mkdir(ctx, "/mnt/racksail/tiny", 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Mounts.Mount(ctx, system.Mount{Source: "/dev/sdc", Target: "/mnt/racksail/tiny", FSType: "btrfs"}); err != nil {
		t.Fatal(err)
	}
	// The filesystem keeps a gigabyte of its own beside its files, which
	// two of the disks don't hold.
	if err := b.Files.WriteFile(ctx, "/mnt/racksail/tiny/big", make([]byte, 10e6), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Btrfs.RemoveDevice(ctx, "/mnt/racksail/tiny", "/dev/sde"); err == nil || !strings.Contains(err.Error(), "no space") {
		t.Fatalf("took out a device whose data the others can't hold: %v", err)
	}
}

func TestEncryptedDisks(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	b := m.Backend()
	disk := system.Disk{Name: "sdc", Model: "SIM HDD", Serial: "E0001", SizeBytes: 8e12,
		Partitions: []system.Partition{{Number: 1, SizeBytes: 8e12 - 32768, FSType: "xfs", UUID: "4c1f0e2a-0000-4000-8000-000000000001"}}}
	if err := m.AddDisk(disk); err != nil {
		t.Fatal(err)
	}
	key := []byte("correct horse battery staple")
	if err := m.EncryptDevice("/dev/sdc1", key); err != nil {
		t.Fatal(err)
	}
	disks, _ := b.Disks.List(ctx)
	part := disks[slices.IndexFunc(disks, func(d system.Disk) bool { return d.Name == "sdc" })].Partitions[0]
	if part.FSType != system.FSTypeLUKS {
		t.Fatalf("the partition holds %q", part.FSType)
	}
	if ok, err := b.Crypt.Opens(ctx, "/dev/sdc1", []byte("wrong")); err != nil || ok {
		t.Fatalf("a wrong key opens it: %v %v", ok, err)
	}
	if err := b.Crypt.Open(ctx, "/dev/sdc1", "racksail-array-disk1", []byte("wrong"), true); err == nil {
		t.Fatal("opened with a wrong key")
	}
	if err := b.Crypt.Open(ctx, "/dev/sdc1", "racksail-array-disk1", key, true); err != nil {
		t.Fatal(err)
	}
	list, err := b.Crypt.Containers(ctx)
	if err != nil || len(list) != 1 || list[0].Device != "/dev/sdc1" || !list[0].ReadOnly || list[0].Volume.FSType != "xfs" {
		t.Fatalf("containers = %+v %v", list, err)
	}
	// What is in it is found by its link, and the partition is in use.
	link := system.CryptByID("racksail-array-disk1")
	if err := b.Disks.Wipe(ctx, "/dev/sdc1"); err == nil {
		t.Fatal("wiped a partition an open container is on")
	}
	unit := func(options string) error {
		content := fmt.Sprintf("[Unit]\nDescription=disk1\n\n[Mount]\nWhat=%s\nWhere=/mnt/racksail/array.disk1\nType=xfs\nOptions=%s\n", link, options)
		if err := b.Units.WriteUnit(ctx, "mnt-racksail-array.disk1.mount", []byte(content)); err != nil {
			t.Fatal(err)
		}
		_ = b.Units.Stop(ctx, "mnt-racksail-array.disk1.mount")
		return b.Units.Start(ctx, "mnt-racksail-array.disk1.mount")
	}
	if err := unit("noatime"); err == nil {
		t.Fatal("mounted a volume opened read-only for writing")
	}
	if err := unit("ro,noatime"); err != nil {
		t.Fatal(err)
	}
	if err := b.Crypt.Close(ctx, "racksail-array-disk1"); err == nil {
		t.Fatal("closed a volume that is mounted")
	}
	// A restart closes it; it opens again, the other way.
	m.Reboot()
	if list, _ := b.Crypt.Containers(ctx); len(list) != 0 {
		t.Fatalf("open after the restart: %+v", list)
	}
	if err := b.Crypt.Open(ctx, "/dev/sdc1", "racksail-array-disk1", key, false); err != nil {
		t.Fatal(err)
	}
	if err := unit("noatime"); err != nil {
		t.Fatal(err)
	}
	if err := b.Units.Stop(ctx, "mnt-racksail-array.disk1.mount"); err != nil {
		t.Fatal(err)
	}
	if err := b.Crypt.Close(ctx, "racksail-array-disk1"); err != nil {
		t.Fatal(err)
	}
	// A new container destroys what was on the device.
	if err := b.Crypt.Format(ctx, "/dev/sdc1", []byte("another key")); err != nil {
		t.Fatal(err)
	}
	if ok, _ := b.Crypt.Opens(ctx, "/dev/sdc1", key); ok {
		t.Fatal("the old key opens the new container")
	}
	if err := b.Crypt.Open(ctx, "/dev/sdc1", "racksail-x", []byte("another key"), false); err != nil {
		t.Fatal(err)
	}
	if list, _ := b.Crypt.Containers(ctx); len(list) != 1 || list[0].Volume.FSType != "" {
		t.Fatalf("a new container holds %+v", list)
	}
}

// setUpZFS turns Debian's contrib on for ZFS alone and installs the
// headers of the kernel that runs, as the storage module does before it
// installs ZFS.
func setUpZFS(t *testing.T, m *Machine) {
	t.Helper()
	ctx := context.Background()
	b := m.Backend()
	entries, err := system.ReadAptSources(ctx, b.Files)
	if err != nil {
		t.Fatal(err)
	}
	sources, prefs, err := system.ZFSSources(system.DebianEntries(entries, "trixie"))
	if err != nil {
		t.Fatal(err)
	}
	facts, _ := b.Facts.Facts(ctx)
	err = errors.Join(b.Files.WriteFile(ctx, system.ZFSPrefsFile, prefs, 0o644, system.Owner{}),
		b.Files.WriteFile(ctx, system.ZFSSourcesFile, sources, 0o644, system.Owner{}),
		b.Packages.Install(ctx, system.PackageRequest{Name: "linux-headers-" + facts.Kernel}, system.PackageRequest{Name: "linux-headers-amd64"}))
	if err != nil {
		t.Fatal(err)
	}
}

// ZFS comes from Debian's contrib, which apt has for ZFS alone, and DKMS
// compiles its module for each kernel whose headers are installed: for the
// one that runs, and for each kernel update, whose headers come with it.
func TestZFSModuleForEachKernel(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	b := m.Backend()
	RegisterPackage("b43-fwcutter", PackageInfo{Version: "1:019-11", Component: "contrib", Source: "b43-fwcutter"})
	zfs := []system.PackageRequest{{Name: "zfs-dkms"}, {Name: "zfsutils-linux"}}
	if err := b.Packages.Install(ctx, zfs...); !errors.Is(err, system.ErrNotFound) || !strings.Contains(err.Error(), "contrib") {
		t.Fatalf("ZFS without contrib: %v", err)
	}
	entries, err := system.ReadAptSources(ctx, b.Files)
	if err != nil {
		t.Fatal(err)
	}
	sources, prefs, err := system.ZFSSources(system.DebianEntries(entries, "trixie"))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(b.Files.WriteFile(ctx, system.ZFSPrefsFile, prefs, 0o644, system.Owner{}),
		b.Files.WriteFile(ctx, system.ZFSSourcesFile, sources, 0o644, system.Owner{})); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Packages.Candidates(ctx, "b43-fwcutter"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the pin lets in what else contrib has: %v", err)
	}
	// Without the headers, installing ZFS compiles nothing.
	if err := b.Packages.Install(ctx, zfs...); err != nil {
		t.Fatal(err)
	}
	facts, _ := b.Facts.Facts(ctx)
	running := facts.Kernel
	st, _ := b.ZFS.Status(ctx)
	if !st.Installed || st.Loaded || st.Kernel != running || st.ModuleFor(running) || st.NextKernel() != running {
		t.Fatalf("without the headers: %+v", st)
	}
	if err := b.ZFS.Build(ctx, running); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("compiling without the headers: %v", err)
	}
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "linux-headers-" + running}, system.PackageRequest{Name: "linux-headers-amd64"}); err != nil {
		t.Fatal(err)
	}
	if st, _ := b.ZFS.Status(ctx); !st.ModuleFor(running) || st.Loaded || !st.SecureBoot {
		t.Fatalf("with the headers, before the key is trusted: %+v", st)
	}
	if err := b.ZFS.Load(ctx); err == nil || !strings.Contains(err.Error(), "Key was rejected") {
		t.Errorf("loading before the key is trusted: %v", err)
	}
	if err := b.ZFS.EnrollKey(ctx, "correct horse"); err != nil {
		t.Fatal(err)
	}
	m.Reboot()
	if st, _ := b.ZFS.Status(ctx); !st.Loaded || b.ZFS.Load(ctx) != nil {
		t.Fatalf("after the key is trusted: %+v", st)
	}

	// A kernel update brings its headers, which DKMS compiles ZFS for.
	m.OfferUpgrade("linux-image-amd64", "6.12.57-1")
	m.OfferUpgrade("linux-headers-amd64", "6.12.57-1")
	if err := b.Packages.Upgrade(ctx, true); err != nil {
		t.Fatal(err)
	}
	st, _ = b.ZFS.Status(ctx)
	if next := st.NextKernel(); next != "6.12.57+deb13-amd64" || !st.ModuleFor(next) || !st.Loaded {
		t.Fatalf("after the kernel update: %+v", st)
	}
	m.Reboot()
	if st, _ := b.ZFS.Status(ctx); st.Kernel != "6.12.57+deb13-amd64" || !st.Loaded {
		t.Fatalf("on the new kernel: %+v", st)
	}

	// Without the headers' package, the next kernel has no module until
	// someone compiles it, and one that ZFS doesn't know fails.
	if err := b.Packages.Remove(ctx, false, "linux-headers-amd64"); err != nil {
		t.Fatal(err)
	}
	m.OfferUpgrade("linux-image-amd64", "6.12.63-1")
	if err := b.Packages.Upgrade(ctx, true); err != nil {
		t.Fatal(err)
	}
	m.Reboot()
	if st, _ := b.ZFS.Status(ctx); st.Kernel != "6.12.63+deb13-amd64" || st.Loaded || st.ModuleFor(st.Kernel) {
		t.Fatalf("a kernel without its headers: %+v", st)
	}
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "linux-headers-6.12.41+deb13-amd64"}); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the headers of a kernel the archive no longer has: %v", err)
	}
	m.FailZFSBuild("6.12.63+deb13-amd64", true)
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "linux-headers-6.12.63+deb13-amd64"}); err == nil || !strings.Contains(err.Error(), "dkms") {
		t.Fatalf("headers whose module fails to compile: %v", err)
	}
	if err := b.ZFS.Build(ctx, "6.12.63+deb13-amd64"); err == nil || !strings.Contains(err.Error(), system.ZFSBuildLog) {
		t.Errorf("a module that fails to compile: %v", err)
	}
	if log, err := b.Files.ReadFile(ctx, system.ZFSBuildLog, 0); err != nil || !strings.Contains(string(log), "newer than ZFS knows") {
		t.Errorf("what the compiler said: %q %v", log, err)
	}
	m.FailZFSBuild("6.12.63+deb13-amd64", false)
	if err := errors.Join(b.Packages.Install(ctx, zfs...), b.ZFS.Build(ctx, "6.12.63+deb13-amd64"), b.ZFS.Load(ctx)); err != nil {
		t.Fatal(err)
	}
	if st, _ := b.ZFS.Status(ctx); !st.Loaded {
		t.Fatalf("compiled again: %+v", st)
	}
}
