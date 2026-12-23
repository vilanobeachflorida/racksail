package linux

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

const mdstat = `Personalities : [raid1] [raid6] [raid5] [raid4]
md126 : active (auto-read-only) raid5 sdf[2] sde[1] sdd[0]
      7813772288 blocks super 1.2 level 5, 512k chunk, algorithm 2 [3/3] [UUU]
      bitmap: 0/30 pages [0KB], 65536KB chunk

md127 : active raid1 sdc[2] sdb[0] sdg[3](S) sdh[1](F)
      3906886464 blocks super 1.2 [2/1] [U_]
      [===>.................]  recovery = 17.3% (676342784/3906886464) finish=331.0min speed=196608K/sec
      bitmap: 30/30 pages [120KB], 65536KB chunk

unused devices: <none>
`

func TestParseMdstat(t *testing.T) {
	got := parseMdstat(mdstat)
	if len(got) != 2 {
		t.Fatalf("arrays = %+v", got)
	}
	ro, mirror := got[0], got[1]
	if ro.Device != "/dev/md126" || !ro.ReadOnly || ro.Level != "raid5" || ro.Want != 3 || ro.Have != 3 || len(ro.Members) != 3 {
		t.Errorf("md126 = %+v", ro)
	}
	if mirror.Action != "recover" || mirror.Percent != 17.3 || mirror.Want != 2 || mirror.Have != 1 {
		t.Errorf("md127 = %+v", mirror)
	}
	states := map[string]string{}
	for _, m := range mirror.Members {
		states[m.Device] = m.State
	}
	if states["/dev/sdg"] != "spare" || states["/dev/sdh"] != "faulty" || states["/dev/sdb"] != "active" {
		t.Errorf("members = %+v", mirror.Members)
	}
}

func TestParseExamineScan(t *testing.T) {
	out := "ARRAY /dev/md/media level=raid6 metadata=1.2 num-devices=4 UUID=3f2b8c6e:9d1a4b7c:5e6f7a8b:9c0d1e2f name=oldbox:media\n" +
		"   devices=/dev/sdb,/dev/sdc,/dev/sdd\n"
	got := parseExamineScan(out)
	if len(got) != 1 {
		t.Fatalf("arrays = %+v", got)
	}
	a := got[0]
	if a.Name != "media" || a.HomeHost != "oldbox" || a.Level != "raid6" || a.RaidDevices != 4 || len(a.Members) != 3 || !a.Degraded || a.UUID != "3f2b8c6e:9d1a4b7c:5e6f7a8b:9c0d1e2f" {
		t.Errorf("array = %+v", a)
	}
}

func TestRAIDCommands(t *testing.T) {
	ctx := context.Background()
	b, runner, _, root := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		switch {
		case cmd.Path == progMdadm && slices.Contains(cmd.Args, "--"):
			return system.Output{ExitCode: 2, Stderr: []byte("mdadm: No devices given.\n")}, errors.New("mdadm exited with status 2")
		case cmd.Path == progMdadm && slices.Contains(cmd.Args, "--detail"):
			return system.Output{Stdout: []byte("MD_LEVEL=raid1\nMD_DEVICES=2\nMD_UUID=3f2b8c6e:9d1a4b7c:5e6f7a8b:9c0d1e2f\nMD_DEVNAME=tank\nMD_NAME=box:tank\n")}, nil
		case cmd.Path == progLsblk:
			return system.Output{Stdout: []byte("xfs 2e8f5c1a-3b7d-4e6f-9a0b-1c2d3e4f5a6b rs0123456789\n")}, nil
		}
		return system.Output{}, nil
	})
	write(t, root, "/proc/mdstat", mdstat)
	write(t, root, "/sys/block/md127/md/mismatch_cnt", "8\n")
	write(t, root, "/sys/block/md127/size", "7813772928\n")
	arrays, err := b.RAID.Arrays(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(arrays) != 2 || arrays[1].Name != "tank" || arrays[1].State != "recovering" || arrays[1].FSType != "xfs" || arrays[1].FSLabel != "rs0123456789" ||
		arrays[1].FSUUID != "2e8f5c1a-3b7d-4e6f-9a0b-1c2d3e4f5a6b" {
		t.Fatalf("arrays = %+v", arrays)
	}
	if err := b.RAID.Create(ctx, system.MDCreate{Name: "tank", UUID: "3f2b8c6e:9d1a4b7c:5e6f7a8b:9c0d1e2f", Level: "raid1",
		Devices: []string{"/dev/disk/by-id/ata-A", "/dev/disk/by-id/ata-B"}}); err != nil {
		t.Fatal(err)
	}
	if err := b.RAID.Replace(ctx, "tank", "/dev/disk/by-id/ata-A", "/dev/disk/by-id/ata-C"); err != nil {
		t.Fatal(err)
	}
	if err := b.RAID.Grow(ctx, "tank", 3, "raid5"); err != nil {
		t.Fatal(err)
	}
	if err := b.RAID.Action(ctx, "tank", "check"); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, c := range runner.calls {
		if c.Path == progMdadm && !slices.Contains(c.Args, "--detail") {
			lines = append(lines, strings.Join(c.Args, " "))
		}
	}
	want := []string{
		"--create /dev/md/tank --run --metadata=1.2 --level=raid1 --raid-devices=2 --name=tank --uuid=3f2b8c6e:9d1a4b7c:5e6f7a8b:9c0d1e2f --bitmap=internal /dev/disk/by-id/ata-A /dev/disk/by-id/ata-B",
		"--manage /dev/md/tank --add-spare /dev/disk/by-id/ata-C",
		"--manage /dev/md/tank --replace /dev/disk/by-id/ata-A --with /dev/disk/by-id/ata-C",
		"--grow /dev/md/tank --raid-devices=3 --level=raid5",
		"--action=check /dev/md/tank",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("mdadm ran:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if err := b.RAID.Remove(ctx, "../etc", "/dev/sda"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("an array named outside /dev/md: %v", err)
	}
}

func TestArrayFilesystemGrowth(t *testing.T) {
	ctx := context.Background()
	fsType := "xfs"
	b, runner, _, _ := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		switch cmd.Path {
		case progLsblk:
			// Four 4 TB disks in RAID 5 since the array grew.
			return system.Output{Stdout: []byte("12000138625024 " + fsType + "\n")}, nil
		case progXfsInfo:
			return system.Output{Stdout: []byte("meta-data=/dev/md127              isize=512    agcount=8, agsize=244190208 blks\n" +
				"data     =                       bsize=4096   blocks=1953506646, imaxpct=5\n" +
				"naming   =version 2              bsize=4096   ascii-ci=0, ftype=1\n")}, nil
		case progDumpe2fs:
			return system.Output{Stdout: []byte("Filesystem volume name:   <none>\nBlock count:              2929721344\nBlock size:               4096\n")}, nil
		}
		return system.Output{}, nil
	})
	room, err := b.RAID.FilesystemRoom(ctx, "tank", "/mnt/racksail/tank")
	if err != nil || room != 12000138625024-1953506646*4096 {
		t.Fatalf("an XFS filesystem from before the array grew: %d, %v", room, err)
	}
	if err := b.RAID.GrowFilesystem(ctx, "tank", "/mnt/racksail/tank"); err != nil {
		t.Fatal(err)
	}
	fsType = "ext4"
	if room, err := b.RAID.FilesystemRoom(ctx, "tank", "/mnt/racksail/tank"); err != nil || room != 0 {
		t.Fatalf("an ext4 filesystem that fills the array: %d, %v", room, err)
	}
	if err := b.RAID.GrowFilesystem(ctx, "tank", "/mnt/racksail/tank"); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, c := range runner.calls {
		if c.Path != progLsblk {
			lines = append(lines, c.Path+" "+strings.Join(c.Args, " "))
		}
	}
	want := []string{
		progXfsInfo + " /mnt/racksail/tank",
		progXfsGrowfs + " -d /mnt/racksail/tank",
		progDumpe2fs + " -h -- /dev/md/tank",
		progResize2fs + " /dev/md/tank",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("ran:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	fsType = "btrfs"
	if room, err := b.RAID.FilesystemRoom(ctx, "tank", "/mnt/racksail/tank"); err != nil || room != 0 {
		t.Errorf("a filesystem Racksail doesn't grow on an array: %d, %v", room, err)
	}
	if err := b.RAID.GrowFilesystem(ctx, "tank", "/etc"); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a filesystem mounted outside the data disks: %v", err)
	}
}

// How a filesystem was unmounted, as mkfs, a mount and a copy of the disk
// taken while it was mounted leave it.
// A union's options are extended attributes of a file at its top.
func TestUnionOptions(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	const union = "/mnt/racksail/media"
	file := filepath.Join(root, union, ".mergerfs")
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), os.WriteFile(file, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setxattr(file, "user.mergerfs.func.mkdir", []byte("epmfs"), 0); errors.Is(err, unix.ENOTSUP) {
		t.Skip("the filesystem here keeps no extended attributes")
	} else if err != nil {
		t.Fatal(err)
	}
	if v, err := b.Mounts.UnionOption(ctx, union, "func.mkdir"); err != nil || v != "epmfs" {
		t.Errorf("func.mkdir = %q, %v", v, err)
	}
	if err := b.Mounts.SetUnionOption(ctx, union, "func.mkdir", "mfs"); err != nil {
		t.Error(err)
	}
	if v, err := b.Mounts.UnionOption(ctx, union, "func.mkdir"); err != nil || v != "mfs" {
		t.Errorf("func.mkdir = %q, %v, after it was set", v, err)
	}
	for what, call := range map[string]func() error{
		"an option it doesn't have": func() error { _, err := b.Mounts.UnionOption(ctx, union, "func.create"); return err },
		"what isn't a union":        func() error { _, err := b.Mounts.UnionOption(ctx, "/mnt/racksail/other", "func.mkdir"); return err },
		"what isn't an option":      func() error { _, err := b.Mounts.UnionOption(ctx, union, "../func"); return err },
		"setting what isn't one":    func() error { return b.Mounts.SetUnionOption(ctx, union, "Func=", "mfs") },
		"what isn't a path":         func() error { return b.Mounts.SetUnionOption(ctx, "media", "func.mkdir", "mfs") },
	} {
		if err := call(); err == nil {
			t.Errorf("%s passed", what)
		}
	}
}

func TestUnclean(t *testing.T) {
	ctx := context.Background()
	var logprint system.Output
	var logprintErr error
	b, runner, _, root := newTestBackend(t, func(system.Command) (system.Output, error) { return logprint, logprintErr })
	if err := os.MkdirAll(filepath.Join(root, "dev/disk/by-id"), 0o755); err != nil {
		t.Fatal(err)
	}
	const disk = "/dev/disk/by-id/ata-A-part1"
	// superblock writes a disk with one field of its superblock set.
	superblock := func(at int, value ...byte) {
		t.Helper()
		data := make([]byte, 70<<10)
		copy(data[at:], value)
		if err := os.WriteFile(filepath.Join(root, disk), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const head = "xfs_logprint:\n    data device: 0x702\n    log device: 0x702 daddr: 409656 length: 131072\n\n"
	for _, tc := range []struct {
		name, fstype string
		disk         func()
		want         bool
	}{
		{"xfs, clean", "xfs", func() {
			logprint, logprintErr = system.Output{Stdout: []byte(head + "    log tail: 34 head: 34 state: <CLEAN>\n\n\n")}, nil
		}, false},
		{"xfs, not", "xfs", func() {
			logprint = system.Output{Stdout: []byte(head + "    log tail: 2 head: 28 state: <DIRTY>\n\n\nLOG REC AT LSN cycle 1 block 2 (0x1, 0x2)\n")}
			logprintErr = nil
		}, true},
		// It goes on to the log's changes and gives up on one.
		{"xfs, not, with a change the tool doesn't know", "xfs", func() { logprintErr = &system.ExitError{Program: progXfsLogprint, ExitCode: 1} }, true},
		{"ext4, clean", "ext4", func() { superblock(1<<10+0x60, 0xc2, 0x02) }, false},
		{"ext4, not", "ext4", func() { superblock(1<<10+0x60, 0xc6, 0x02) }, true},
		{"btrfs, clean", "btrfs", func() { superblock(64<<10+0x58, 0, 0, 0x40, 0x01) }, false},
		{"btrfs, not", "btrfs", func() { superblock(64<<10+0x60, 0, 0x80, 0xd5, 0x01) }, true},
		{"one without a journal", "vfat", func() {}, false},
	} {
		tc.disk()
		if got, err := b.Mounts.Unclean(ctx, disk, tc.fstype); err != nil || got != tc.want {
			t.Errorf("%s: unclean = %v, %v", tc.name, got, err)
		}
	}
	for _, c := range runner.calls {
		if got := c.Path + " " + strings.Join(c.Args, " "); got != progXfsLogprint+" -t "+disk {
			t.Errorf("ran %s", got)
		}
	}
	logprint = system.Output{}
	if _, err := b.Mounts.Unclean(ctx, disk, "xfs"); err == nil {
		t.Error("a log that can't be read passed for a clean one")
	}
	if _, err := b.Mounts.Unclean(ctx, "/dev/disk/by-id/ata-B", "btrfs"); err == nil {
		t.Error("a disk that isn't there passed for a clean one")
	}
}

const zpoolStatusSample = `{
  "output_version": {"command": "zpool status", "vers_major": 0, "vers_minor": 1},
  "pools": {
    "tank": {
      "name": "tank", "state": "DEGRADED", "error_count": 0,
      "vdevs": {
        "tank": {
          "name": "tank", "vdev_type": "root", "state": "DEGRADED",
          "vdevs": {
            "raidz2-0": {
              "name": "raidz2-0", "vdev_type": "raidz", "state": "DEGRADED",
              "vdevs": {
                "ata-A-part1": {"name": "ata-A-part1", "vdev_type": "disk", "path": "/dev/disk/by-id/ata-A-part1", "state": "ONLINE", "read_errors": 0, "write_errors": 0, "checksum_errors": 0},
                "ata-B-part1": {"name": "ata-B-part1", "vdev_type": "disk", "path": "/dev/disk/by-id/ata-B-part1", "state": "UNAVAIL", "read_errors": 3, "write_errors": 0, "checksum_errors": 1},
                "ata-C-part1": {"name": "ata-C-part1", "vdev_type": "disk", "path": "/dev/disk/by-id/ata-C-part1", "state": "ONLINE", "read_errors": 0, "write_errors": 0, "checksum_errors": 0}
              }
            }
          }
        }
      },
      "scan_stats": {"function": "RESILVER", "state": "SCANNING", "to_examine": 1000, "examined": 250, "errors": 0, "processed": 100}
    }
  }
}`

func TestParseZFS(t *testing.T) {
	pools := parseZpoolList("tank\t12000000000000\t3000000000000\t9000000000000\tDEGRADED\t1234567890\toff\n")
	if len(pools) != 1 || pools[0].SizeBytes != 12e12 || pools[0].State != "DEGRADED" || pools[0].ReadOnly {
		t.Fatalf("pools = %+v", pools)
	}
	if err := parseZpoolStatus([]byte(zpoolStatusSample), pools); err != nil {
		t.Fatal(err)
	}
	p := pools[0]
	if len(p.Vdevs) != 1 || p.Vdevs[0].Type != "raidz2" || len(p.Vdevs[0].Devices) != 3 || p.Vdevs[0].Devices[1].State != "UNAVAIL" || p.Vdevs[0].Devices[1].Errors != 4 {
		t.Errorf("vdevs = %+v", p.Vdevs)
	}
	if p.Scan.Function != "resilver" || p.Scan.State != "scanning" || p.Scan.Percent != 25 {
		t.Errorf("scan = %+v", p.Scan)
	}
	imports := parseZpoolImport(`   pool: media
     id: 9876543210
  state: ONLINE
 action: The pool can be imported using its name or numeric identifier.
 config:

	media                      ONLINE
	  mirror-0                 ONLINE
	    ata-WDC_A              ONLINE
	    ata-WDC_B              ONLINE
	  ata-WDC_C                ONLINE
`)
	if len(imports) != 1 || imports[0].Name != "media" || imports[0].GUID != "9876543210" || len(imports[0].Vdevs) != 2 {
		t.Fatalf("imports = %+v", imports)
	}
	if v := imports[0].Vdevs; v[0].Type != "mirror" || len(v[0].Devices) != 2 || v[0].Devices[0].Path != "/dev/disk/by-id/ata-WDC_A" || v[1].Type != "disk" {
		t.Errorf("import vdevs = %+v", v)
	}
	ds := parseZfsList("tank\t/mnt/racksail/tank\t100\t900\t0\tlz4\ntank/shares/media\t/mnt/racksail/tank/shares/media\t50\t450\t500\tzstd\n")
	if len(ds) != 2 || ds[1].QuotaBytes != 500 || ds[1].Compression != "zstd" {
		t.Errorf("datasets = %+v", ds)
	}
	snaps := parseZfsSnapshots("tank/shares/media@before\t1760000000\t4096\n")
	if len(snaps) != 1 || snaps[0].Name != "before" || snaps[0].UsedBytes != 4096 || snaps[0].Created.Unix() != 1760000000 {
		t.Errorf("snapshots = %+v", snaps)
	}
	props := parseZfsGet("quota\tnone\ncompression\tzstd\nmountpoint\t/mnt/racksail/tank/shares/media\n")
	if props["quota"] != "0" || props["compression"] != "zstd" {
		t.Errorf("properties = %v", props)
	}
}

func TestZFSCommands(t *testing.T) {
	ctx := context.Background()
	b, runner, _, _ := newTestBackend(t, nil)
	err := b.ZFS.Create(ctx, system.ZPoolCreate{Name: "tank", Mountpoint: "/mnt/racksail/tank", Compression: "zstd",
		Vdevs: []system.ZVdevSpec{{Type: "raidz1", Devices: []string{"/dev/disk/by-id/ata-A", "/dev/disk/by-id/ata-B", "/dev/disk/by-id/ata-C"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.ZFS.Import(ctx, "media", "/mnt/racksail/media", true); err != nil {
		t.Fatal(err)
	}
	if err := b.ZFS.Attach(ctx, "tank", "raidz1-0", "/dev/disk/by-id/ata-D"); err != nil {
		t.Fatal(err)
	}
	if err := b.ZFS.CreateDataset(ctx, "tank/shares/media", map[string]string{"quota": "1000", "compression": "zstd"}); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, c := range runner.calls {
		lines = append(lines, c.Path+" "+strings.Join(c.Args, " "))
	}
	want := []string{
		progZpool + " create -f -o ashift=12 -O compression=zstd -O atime=off -O xattr=sa -O acltype=posixacl -m /mnt/racksail/tank tank raidz1 /dev/disk/by-id/ata-A /dev/disk/by-id/ata-B /dev/disk/by-id/ata-C",
		progZpool + " import -f -N -d /dev/disk/by-id -o readonly=on -o cachefile=none -- media",
		progZfs + " list -H -o name,mountpoint,canmount -t filesystem -r -- media",
		progZpool + " attach -f tank raidz1-0 /dev/disk/by-id/ata-D",
		progZfs + " create -o compression=zstd -o quota=1000 -- tank/shares/media",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("ran:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if err := b.ZFS.Import(ctx, "media", "/etc", false); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a pool mounted outside the data disks: %v", err)
	}
	if err := b.ZFS.SetProperties(ctx, "tank", map[string]string{"sharesmb": "on"}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a property Racksail doesn't set: %v", err)
	}
}

func TestBurnIn(t *testing.T) {
	journal := "Checking for bad blocks in read-write mode\nFrom block 0 to 976754645\n" +
		"Testing with pattern 0xaa: done\nReading and comparing: done\nTesting with pattern 0x55: done\nReading and comparing: done\n" +
		"Testing with pattern 0xff: done\nReading and comparing: done\nTesting with pattern 0x00: done\nReading and comparing: done\n" +
		"Pass completed, 3 bad blocks found. (3/0/0 errors)\n"
	done, bad, finished := parseBurnIn(journal, 8)
	if done != 8 || bad != 3 || !finished {
		t.Errorf("done %d, bad %d, finished %v", done, bad, finished)
	}
	done, _, finished = parseBurnIn("Checking for bad blocks in read-write mode\nTesting with pattern 0xaa: done\n", 8)
	if done != 1 || finished {
		t.Errorf("a running test: done %d, finished %v", done, finished)
	}
	if bs := burnInBlockSize(20e12); bs != 8192 {
		t.Errorf("a 20 TB disk's block size is %d", bs)
	}
	if bs := burnInBlockSize(4e12); bs != 4096 {
		t.Errorf("a 4 TB disk's block size is %d", bs)
	}
}

func TestReadOnlyZFSImport(t *testing.T) {
	ctx := context.Background()
	b, runner, _, root := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		if cmd.Path == progZfs && cmd.Args[0] == "list" {
			// An Unraid pool keeps its data at /mnt/cache on its server.
			return system.Output{Stdout: []byte("cache\t/mnt/cache\ton\ncache/appdata\t/mnt/cache/appdata\ton\ncache/old\t/mnt/cache/old\tnoauto\ncache/vm\tlegacy\ton\n")}, nil
		}
		return system.Output{}, nil
	})
	if err := b.ZFS.Import(ctx, "cache", "/mnt/racksail/cache", true); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, c := range runner.calls {
		lines = append(lines, c.Path+" "+strings.Join(c.Args, " "))
	}
	want := []string{
		progZpool + " import -f -N -d /dev/disk/by-id -o readonly=on -o cachefile=none -- cache",
		progZfs + " list -H -o name,mountpoint,canmount -t filesystem -r -- cache",
		progMount + " -t zfs -o ro,zfsutil -- cache /mnt/racksail/cache",
		progMount + " -t zfs -o ro,zfsutil -- cache/appdata /mnt/racksail/cache/appdata",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("ran:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if _, err := os.Stat(filepath.Join(root, "mnt/racksail/cache/appdata")); err != nil {
		t.Errorf("the dataset's directory: %v", err)
	}
}

func TestReadOnlyZFSImportThatDoesntMount(t *testing.T) {
	ctx := context.Background()
	b, runner, _, _ := newTestBackend(t, func(cmd system.Command) (system.Output, error) {
		switch {
		case cmd.Path == progZfs:
			return system.Output{Stdout: []byte("tank\t/tank\ton\n")}, nil
		case cmd.Path == progMount:
			return system.Output{ExitCode: 32}, errors.New("mount failed")
		}
		return system.Output{}, nil
	})
	if err := b.ZFS.Import(ctx, "tank", "/mnt/racksail/tank", true); err == nil {
		t.Fatal("a pool that didn't mount was taken in")
	}
	last := runner.calls[len(runner.calls)-1]
	if last.Path != progZpool || strings.Join(last.Args, " ") != "export -- tank" {
		t.Errorf("the pool wasn't exported again: %s %v", last.Path, last.Args)
	}
}

func TestReadOnlyZFSMounts(t *testing.T) {
	cases := []struct {
		name, list string
		want       []string
	}{
		{"a pool where zpool create puts it", "tank\t/tank\ton\ntank/media\t/tank/media\ton\n", []string{"tank /mnt/racksail/tank", "tank/media /mnt/racksail/tank/media"}},
		{"datasets elsewhere", "tank\tnone\ton\ntank/data\t/srv/data\ton\ntank/home\t/home\toff\n", []string{"tank/data /mnt/racksail/tank/srv/data"}},
		{"a pool mounted at the root", "tank\t/\ton\ntank/var\t/var\ton\n", []string{"tank /mnt/racksail/tank", "tank/var /mnt/racksail/tank/var"}},
		{"another pool's lines", "other\t/other\ton\n", nil},
	}
	for _, c := range cases {
		var got []string
		for _, mt := range readOnlyZFSMounts("tank", "/mnt/racksail/tank", c.list) {
			got = append(got, mt.Source+" "+mt.Target)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestEnrollKeyKeepsThePasswordOffTheCommandLine(t *testing.T) {
	ctx := context.Background()
	b, runner, _, _ := newTestBackend(t, nil)
	if err := b.ZFS.EnrollKey(ctx, "correct horse"); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("calls = %+v", runner.calls)
	}
	c := runner.calls[0]
	if c.Path != progMokutil || strings.Contains(strings.Join(c.Args, " "), "correct horse") || string(c.Stdin) != "correct horse\ncorrect horse\n" {
		t.Errorf("ran %s %v with %q on its input", c.Path, c.Args, c.Stdin)
	}
}
