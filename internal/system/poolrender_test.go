package system

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestPoolRenderGolden(t *testing.T) {
	files := map[string][]byte{}
	add := func(name string, content []byte, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		files[name] = content
	}
	mount := MountUnit{Description: "Racksail pool tank", What: "/dev/disk/by-uuid/0a1b2c3d-1111-2222-3333-444455556666", Where: "/mnt/racksail/tank", Type: "btrfs", Options: []string{"noatime", "compress=zstd:1"}}
	content, err := mount.Render()
	add(mount.Name(), content, err)
	ro := MountUnit{Description: "Disk disk1 of the Racksail pool media", What: "/dev/disk/by-id/ata-WDC_WD80_A1-part1", Where: "/mnt/racksail/media.disk1", Type: "xfs", Options: []string{"ro", "noatime"}}
	content, err = ro.Render()
	add(ro.Name(), content, err)
	union := UnionMount{
		Description: "Racksail pool media", Where: "/mnt/racksail/media", Create: "ff",
		Branches: []UnionBranch{{Path: "/mnt/racksail/fast/.cache/media", MinFreeGB: 50}, {Path: "/mnt/racksail/media.disk1"}, {Path: "/mnt/racksail/media.disk2", Mode: "NC"}},
	}
	content, err = union.Render()
	add(union.Name(), content, err)
	readOnly := UnionMount{Description: "Racksail pool array", Where: "/mnt/racksail/array", Create: "epmfs", ReadOnly: true,
		Branches: []UnionBranch{{Path: "/mnt/racksail/array.disk1"}, {Path: "/mnt/racksail/array.disk2"}}}
	content, err = readOnly.Render()
	add(readOnly.Name(), content, err)
	conf := SnapraidConfig{
		Pool:    "media",
		Parity:  []string{"/mnt/racksail/media.parity1/snapraid.parity", "/mnt/racksail/media.parity2/snapraid.parity"},
		Content: []string{"/mnt/racksail/media.disk1/.snapraid.content", "/mnt/racksail/media.disk2/.snapraid.content"},
		Data:    []SnapraidData{{Name: "disk1", Dir: "/mnt/racksail/media.disk1"}, {Name: "disk2", Dir: "/mnt/racksail/media.disk2"}},
		Exclude: []string{"*.part", "/downloads/incomplete/"},
	}
	content, err = conf.Render()
	add(SnapraidConfigPath("media"), content, err)
	units, err := ParitySchedule{
		Pool: "media", Mounts: conf.Mounts(), Program: InstalledRacksail,
		Sync: Schedule{Every: "daily", At: "02:30"}, Scrub: Schedule{Every: "weekly", At: "04:00", Weekday: "sat"},
		ScrubPercent: 8, ScrubOlderThanDays: 10,
	}.Units()
	if err != nil {
		t.Fatal(err)
	}
	for n, c := range units {
		files[n] = c
	}
	content, err = SpinDownUnitFile([]SpinDownDisk{{Device: "/dev/disk/by-id/ata-WDC_WD80_A1", IdleMinutes: 20}, {Device: "/dev/disk/by-id/ata-WDC_WD80_A2", IdleMinutes: 60}})
	add(SpinDownUnit, content, err)
	movers, err := Mover{Pool: "media", From: "/mnt/racksail/fast/.cache/media", To: "/mnt/racksail/media.array", Schedule: Schedule{Every: "daily", At: "03:40"}}.Units()
	if err != nil {
		t.Fatal(err)
	}
	for n, c := range movers {
		files[n] = c
	}
	// Caches the pool no longer uses are emptied first, and lose the
	// directories their files leave, before the one it uses.
	movers, err = Mover{
		Pool: "photos", From: "/mnt/racksail/quick/.cache/photos", Retired: []string{"/mnt/racksail/fast/.cache/photos", "/mnt/racksail/old/.cache/photos"},
		To: "/mnt/racksail/photos.array", Schedule: Schedule{Every: "hourly"},
	}.Units()
	if err != nil {
		t.Fatal(err)
	}
	for n, c := range movers {
		files[n] = c
	}
	content, err = SmartdConfig{ShortTest: "weekly", LongTest: "monthly", Hour: 2, WarnC: 50, CritC: 60}.Render()
	add(SmartdConfigFile, content, err)
	content, err = MDConfig("tank", "3f2b8c6e:9d1a4b7c:5e6f7a8b:9c0d1e2f")
	add(MDConfigPath("tank"), content, err)
	for _, task := range []PoolTask{
		{Pool: "tank", Kind: "scrub", Type: PoolBtrfs},
		{Pool: "deep", Kind: "scrub", Type: PoolZFS},
		{Pool: "mirror", Kind: "scrub", Type: PoolMD},
		{Pool: "tank", Kind: "balance", Type: PoolBtrfs, Profiles: BtrfsProfiles{Data: "raid10", Metadata: "raid1"}},
		{Pool: "tank", Kind: "remove", Type: PoolBtrfs, Device: "/dev/disk/by-id/ata-WDC_WD80_A1"},
		// Down to one disk, metadata goes to dup first; a disk that is gone
		// is written anew from its copies, and what was written while it was
		// gone is converted back afterwards.
		{Pool: "solo", Kind: "remove", Type: PoolBtrfs, Device: "/dev/disk/by-id/ata-WDC_WD80_A2", Before: BtrfsProfiles{Metadata: "dup"}, Profiles: BtrfsProfiles{Data: "single", Metadata: "dup"}},
		{Pool: "mirror", Kind: "remove", Type: PoolBtrfs, Device: "missing", Profiles: BtrfsProfiles{Data: "raid1", Metadata: "raid1"}},
		// A fix while another disk is gone binds to the disks that are
		// there and finds where the other one was empty.
		{Pool: "media", Kind: "fix", Type: PoolParity, Disk: "disk2", Mounts: []string{"/mnt/racksail/media.disk2", "/mnt/racksail/media.parity1", "/mnt/racksail/media.parity2"},
			Missing: []string{"/mnt/racksail/media.disk1"}},
		// A repair through parity-run reads what the agent notes of
		// rebuilds and writes its own notes; SnapRAID's own fixes, then
		// checks again.
		{Pool: "media", Kind: "repair", Type: PoolParity, Program: InstalledRacksail, Mounts: []string{"/mnt/racksail/media.disk1", "/mnt/racksail/media.disk2", "/mnt/racksail/media.parity1"}},
		{Pool: "books", Kind: "repair", Type: PoolParity, Mounts: []string{"/mnt/racksail/books.disk1", "/mnt/racksail/books.parity1"}},
	} {
		name, content, err := task.Unit()
		add(name, content, err)
	}
	status, err := SnapraidStatus("media", "racksail-snapraid-media-status-0f3c", conf.Mounts()[1:], conf.Mounts()[:1])
	if err != nil {
		t.Fatal(err)
	}
	files["systemd-run (snapraid status)"] = []byte(status.Path + " " + strings.Join(status.Args, " ") + "\n")
	content, err = ScrubTimer("tank", Schedule{Every: "monthly", At: "03:00", Day: 1})
	add(ScrubTimerUnit("tank"), content, err)
	content, err = DegradedRule("tank", "0a1b2c3d-1111-2222-3333-444455556666")
	add(DegradedRulePath("tank"), content, err)
	degraded := MountUnit{Description: "Racksail pool tank", What: "/dev/disk/by-uuid/0a1b2c3d-1111-2222-3333-444455556666", Where: "/mnt/racksail/tank", Type: "btrfs", Options: []string{"noatime", "degraded"}}
	content, err = degraded.Render()
	add(degraded.Name()+" (degraded)", content, err)
	untouched := MountUnit{Description: "Disk disk1 of the Racksail pool array", What: "/dev/disk/by-id/ata-A-part1", Where: "/mnt/racksail/array.disk1", Type: "xfs", Options: []string{"ro", UntouchedOption("xfs"), "noatime"}}
	content, err = untouched.Render()
	add(untouched.Name()+" (untouched)", content, err)
	golden(t, "pools.golden", joined(files))
}

func TestPoolRenderRefuses(t *testing.T) {
	cases := map[string]func() error{
		"a mount outside the data disks": func() error {
			_, err := MountUnit{Description: "x", What: "/dev/disk/by-id/ata-A", Where: "/etc", Type: "xfs"}.Render()
			return err
		},
		"a mount by kernel name": func() error {
			_, err := MountUnit{Description: "x", What: "/dev/sdb", Where: "/mnt/racksail/x", Type: "xfs"}.Render()
			return err
		},
		"what Btrfs does without on a disk that isn't Btrfs": func() error {
			_, err := MountUnit{Description: "x", What: "/dev/disk/by-id/ata-A", Where: "/mnt/racksail/x", Type: "xfs", Options: []string{"ro", UntouchedOption("btrfs")}}.Render()
			return err
		},
		"a union below its own mount point": func() error {
			_, err := UnionMount{Description: "x", Where: "/mnt/racksail/x", Create: "ff", Branches: []UnionBranch{{Path: "/mnt/racksail/x/inner"}}}.Render()
			return err
		},
		"a union branch with a colon": func() error {
			_, err := UnionMount{Description: "x", Where: "/mnt/racksail/x", Create: "ff", Branches: []UnionBranch{{Path: "/mnt/racksail/a:b"}}}.Render()
			return err
		},
		"a union branch outside the data disks": func() error {
			_, err := UnionMount{Description: "x", Where: "/mnt/racksail/x", Create: "ff", Branches: []UnionBranch{{Path: "/etc"}}}.Render()
			return err
		},
		"an unknown create policy": func() error {
			_, err := UnionMount{Description: "x", Where: "/mnt/racksail/x", Create: "rand", Branches: []UnionBranch{{Path: "/mnt/racksail/a"}}}.Render()
			return err
		},
		"a description that spans lines": func() error {
			_, err := UnionMount{Description: "x\nExecStart=/bin/sh", Where: "/mnt/racksail/x", Create: "ff", Branches: []UnionBranch{{Path: "/mnt/racksail/a"}}}.Render()
			return err
		},
		"seven parity disks": func() error {
			c := SnapraidConfig{Pool: "p", Content: []string{"/mnt/racksail/p.disk1/c"}, Data: []SnapraidData{{Name: "disk1", Dir: "/mnt/racksail/p.disk1"}}}
			for i := 0; i < 7; i++ {
				c.Parity = append(c.Parity, "/mnt/racksail/p.parity/x")
			}
			_, err := c.Render()
			return err
		},
		"an exclude pattern that spans lines": func() error {
			_, err := SnapraidConfig{Pool: "p", Parity: []string{"/mnt/racksail/p.parity1/p"}, Content: []string{"/mnt/racksail/p.disk1/c"},
				Data: []SnapraidData{{Name: "disk1", Dir: "/mnt/racksail/p.disk1"}}, Exclude: []string{"a\nparity /etc/shadow"}}.Render()
			return err
		},
		"a data disk outside the data disks": func() error {
			_, err := SnapraidConfig{Pool: "p", Parity: []string{"/mnt/racksail/p.parity1/p"}, Content: []string{"/mnt/racksail/p.disk1/c"},
				Data: []SnapraidData{{Name: "disk1", Dir: "/root"}}}.Render()
			return err
		},
		"a schedule of every minute": func() error {
			_, err := ParitySchedule{Pool: "p", Mounts: []string{"/mnt/racksail/p.disk1"}, Sync: Schedule{Every: "minutely"}, Scrub: Schedule{Every: "daily"}, ScrubPercent: 8}.Units()
			return err
		},
		"parity below a disk's mount point": func() error {
			_, err := SnapraidConfig{Pool: "p", Parity: []string{"/mnt/racksail/x/g/restic"}, Content: []string{"/mnt/racksail/p.disk1/c"},
				Data: []SnapraidData{{Name: "disk1", Dir: "/mnt/racksail/p.disk1"}}}.Render()
			return err
		},
		"a content file below a disk's mount point": func() error {
			_, err := SnapraidConfig{Pool: "p", Parity: []string{"/mnt/racksail/p.parity1/p"}, Content: []string{"/mnt/racksail/x/t/c2"},
				Data: []SnapraidData{{Name: "disk1", Dir: "/mnt/racksail/p.disk1"}}}.Render()
			return err
		},
		"a content file in /mnt/racksail itself": func() error {
			_, err := SnapraidConfig{Pool: "p", Parity: []string{"/mnt/racksail/p.parity1/p"}, Content: []string{"/mnt/racksail/c"},
				Data: []SnapraidData{{Name: "disk1", Dir: "/mnt/racksail/p.disk1"}}}.Render()
			return err
		},
		"a data disk that isn't a mount point": func() error {
			_, err := SnapraidConfig{Pool: "p", Parity: []string{"/mnt/racksail/p.parity1/p"}, Content: []string{"/mnt/racksail/p.disk1/c"},
				Data: []SnapraidData{{Name: "disk1", Dir: "/mnt/racksail/x/t/data"}}}.Render()
			return err
		},
		"runs of another program than racksail": func() error {
			_, err := ParitySchedule{Pool: "p", Mounts: []string{"/mnt/racksail/p.disk1"}, Program: "/mnt/racksail/p.disk1/racksail", Sync: Schedule{Every: "daily"}, Scrub: Schedule{Every: "weekly"}, ScrubPercent: 8}.Units()
			return err
		},
		"runs bound to no disk": func() error {
			_, err := ParitySchedule{Pool: "p", Sync: Schedule{Every: "daily"}, Scrub: Schedule{Every: "weekly"}, ScrubPercent: 8}.Units()
			return err
		},
		"runs bound to a directory on a disk": func() error {
			_, err := ParitySchedule{Pool: "p", Mounts: []string{"/mnt/racksail/x/g"}, Sync: Schedule{Every: "daily"}, Scrub: Schedule{Every: "weekly"}, ScrubPercent: 8}.Units()
			return err
		},
		"a fix bound to no disk": func() error {
			_, _, err := PoolTask{Pool: "media", Kind: "fix", Type: PoolParity, Disk: "disk1"}.Unit()
			return err
		},
		"a fix that both has and misses a disk": func() error {
			_, _, err := PoolTask{Pool: "media", Kind: "fix", Type: PoolParity, Disk: "disk1", Mounts: []string{"/mnt/racksail/media.disk1"}, Missing: []string{"/mnt/racksail/media.disk1"}}.Unit()
			return err
		},
		"a status bound to no disk": func() error {
			_, err := SnapraidStatus("media", "racksail-snapraid-media-status-1", nil, nil)
			return err
		},
		"a status of another pool's unit": func() error {
			_, err := SnapraidStatus("media", "racksail-backup-1", []string{"/mnt/racksail/media.disk1"}, nil)
			return err
		},
		"spin-down by kernel name": func() error {
			_, err := SpinDownUnitFile([]SpinDownDisk{{Device: "/dev/sda", IdleMinutes: 10}})
			return err
		},
		"a mover onto itself": func() error {
			_, err := Mover{Pool: "p", From: "/mnt/racksail/a", To: "/mnt/racksail/a/b", Schedule: Schedule{Every: "daily"}}.Units()
			return err
		},
		"a mover onto the disk its cache is on": func() error {
			_, err := Mover{Pool: "p", From: "/mnt/racksail/a/.cache/p", To: "/mnt/racksail/a", Schedule: Schedule{Every: "daily"}}.Units()
			return err
		},
		"a mover onto a directory": func() error {
			_, err := Mover{Pool: "p", From: "/mnt/racksail/fast/.cache/p", To: "/mnt/racksail/p.array/x", Schedule: Schedule{Every: "daily"}}.Units()
			return err
		},
		"a mover from nowhere": func() error {
			_, err := Mover{Pool: "p", To: "/mnt/racksail/p.array", Schedule: Schedule{Every: "daily"}}.Units()
			return err
		},
		"a mover from one cache twice": func() error {
			_, err := Mover{Pool: "p", From: "/mnt/racksail/fast/.cache/p", Retired: []string{"/mnt/racksail/fast/.cache/p"}, To: "/mnt/racksail/p.array", Schedule: Schedule{Every: "daily"}}.Units()
			return err
		},
		"a retired cache that is a whole pool": func() error {
			_, err := Mover{Pool: "p", Retired: []string{"/mnt/racksail/fast"}, To: "/mnt/racksail/p.array", Schedule: Schedule{Every: "daily"}}.Units()
			return err
		},
		"a retired cache of another pool": func() error {
			_, err := Mover{Pool: "p", Retired: []string{"/mnt/racksail/fast/.cache/q"}, To: "/mnt/racksail/p.array", Schedule: Schedule{Every: "daily"}}.Units()
			return err
		},
		"a retired cache deeper in its pool": func() error {
			_, err := Mover{Pool: "p", Retired: []string{"/mnt/racksail/fast/media/.cache/p"}, To: "/mnt/racksail/p.array", Schedule: Schedule{Every: "daily"}}.Units()
			return err
		},
		"a retired cache on the pool's disks": func() error {
			_, err := Mover{Pool: "p", Retired: []string{"/mnt/racksail/p.array/.cache/p"}, To: "/mnt/racksail/p.array", Schedule: Schedule{Every: "daily"}}.Units()
			return err
		},
		"a warning hotter than critical": func() error {
			_, err := SmartdConfig{ShortTest: "daily", LongTest: "off", WarnC: 60, CritC: 50}.Render()
			return err
		},
		"an array UUID written another way": func() error {
			_, err := MDConfig("tank", "3f2b8c6e-9d1a-4b7c-5e6f-7a8b9c0d1e2f")
			return err
		},
		"a balance to an unknown profile": func() error {
			_, _, err := PoolTask{Pool: "tank", Kind: "balance", Type: PoolBtrfs, Profiles: BtrfsProfiles{Data: "raid5", Metadata: "raid1"}}.Unit()
			return err
		},
		"a fix of a Btrfs pool": func() error {
			_, _, err := PoolTask{Pool: "tank", Kind: "fix", Type: PoolBtrfs, Disk: "disk1"}.Unit()
			return err
		},
		"removing a device by kernel name": func() error {
			_, _, err := PoolTask{Pool: "tank", Kind: "remove", Type: PoolBtrfs, Device: "/dev/sdb"}.Unit()
			return err
		},
		"a removal converting to an unknown profile first": func() error {
			_, _, err := PoolTask{Pool: "tank", Kind: "remove", Type: PoolBtrfs, Device: "missing", Before: BtrfsProfiles{Metadata: "raid7"}}.Unit()
			return err
		},
		"a removal converting to a profile with filters of its own": func() error {
			_, _, err := PoolTask{Pool: "tank", Kind: "remove", Type: PoolBtrfs, Device: "missing", Profiles: BtrfsProfiles{Data: "raid1,limit=1"}}.Unit()
			return err
		},
		"a degraded rule for a UUID written another way": func() error {
			_, err := DegradedRule("tank", "0A1B2C3D11112222333344445555666")
			return err
		},
		"a degraded rule that breaks out of its line": func() error {
			_, err := DegradedRule("tank", "0a1b2c3d-1111-2222-3333-444455556666\"\nRUN+=\"/bin/sh")
			return err
		},
	}
	for name, render := range cases {
		if err := render(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestScheduleOnCalendar(t *testing.T) {
	for s, want := range map[Schedule]string{
		{Every: "hourly"}:                              "hourly",
		{Every: "daily", At: "02:30"}:                  "*-*-* 02:30:00",
		{Every: "daily"}:                               "*-*-* 03:00:00",
		{Every: "weekly", At: "04:00", Weekday: "sat"}: "Sat *-*-* 04:00:00",
		{Every: "weekly"}:                              "Sun *-*-* 03:00:00",
		{Every: "monthly", At: "01:15", Day: 15}:       "*-*-15 01:15:00",
		{Every: "monthly"}:                             "*-*-01 03:00:00",
	} {
		if err := s.Validate(); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
		if got := s.OnCalendar(); got != want {
			t.Errorf("%+v: %q, want %q", s, got, want)
		}
	}
}

func TestPoolNames(t *testing.T) {
	for _, ok := range []string{"tank", "media_2", "p-1", "cache", "c_drive", "logs", "spa"} {
		if !ValidZPoolName(ok) || !ValidMDName(ok) {
			t.Errorf("%s should be a valid name", ok)
		}
	}
	for _, bad := range []string{"mirror", "mirror2", "raidz2", "raidz_old", "draid1", "spare", "spares", "log", "c0", "c1t0d0", "c9", "1tank", "Tank", "a/b", "", strings.Repeat("a", 60)} {
		if ValidZPoolName(bad) {
			t.Errorf("%s shouldn't be a valid pool name", bad)
		}
	}
	for _, ok := range []string{"tank/shares/media", "tank/apps/app_01j9x3k4m5n6p7q8r9s0t1u2v3/data"} {
		if !ValidZDataset(ok) {
			t.Errorf("%s should be a valid dataset", ok)
		}
	}
	for _, bad := range []string{"tank/../etc", "tank//x", "/tank", "tank/ x"} {
		if ValidZDataset(bad) {
			t.Errorf("%s shouldn't be a valid dataset", bad)
		}
	}
	if err := CheckZFSProperties(map[string]string{"sharenfs": "on"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a property Racksail doesn't set: %v", err)
	}
	if err := CheckZFSProperties(map[string]string{"quota": "1099511627776", "compression": "zstd"}); err != nil {
		t.Error(err)
	}
	label := FilesystemLabel("pool_01j9/disk1")
	if len(label) != 12 || label != FilesystemLabel("pool_01j9/disk1") || label == FilesystemLabel("pool_01j9/disk2") {
		t.Errorf("label %q", label)
	}
}

func TestRemovalDevice(t *testing.T) {
	for _, device := range []string{"/dev/disk/by-id/ata-WDC_WD80_A1", "missing"} {
		_, unit, err := PoolTask{Pool: "tank", Kind: "remove", Type: PoolBtrfs, Device: device, Before: BtrfsProfiles{Metadata: "dup"}}.Unit()
		if err != nil {
			t.Fatal(err)
		}
		if got := RemovalDevice(unit); got != device {
			t.Errorf("RemovalDevice = %q, want %q", got, device)
		}
	}
	if got := RemovalDevice([]byte("[Service]\nExecStart=/usr/bin/btrfs scrub start -B -- /mnt/racksail/tank\n")); got != "" {
		t.Errorf("a scrub removes %q", got)
	}
}

func TestBtrfsUsable(t *testing.T) {
	const tb = int64(1e12)
	for _, c := range []struct {
		sizes   []int64
		profile string
		want    int64
	}{
		{[]int64{4 * tb, 4 * tb}, "single", 8 * tb},
		{[]int64{4 * tb}, "dup", 2 * tb},
		{[]int64{4 * tb, 4 * tb}, "raid1", 4 * tb},
		// A large disk can only pair its blocks with what the others hold.
		{[]int64{8 * tb, 1 * tb, 1 * tb}, "raid1", 2 * tb},
		{[]int64{4 * tb, 4 * tb, 4 * tb}, "raid1", 6 * tb},
		{[]int64{4 * tb, 2 * tb, 1 * tb}, "raid1c3", 1 * tb},
		{[]int64{4 * tb, 4 * tb}, "raid1c3", 0},
		{[]int64{4 * tb, 4 * tb, 4 * tb, 4 * tb}, "raid10", 8 * tb},
		{[]int64{4 * tb, 4 * tb, 4 * tb}, "raid5", 8 * tb},
	} {
		if got := BtrfsUsable(c.sizes, c.profile); got != c.want {
			t.Errorf("BtrfsUsable(%v, %s) = %d, want %d", c.sizes, c.profile, got, c.want)
		}
	}
}

// unitValues are the values a unit gives a directive in a section.
func unitValues(t *testing.T, unit []byte, section, key string) []string {
	t.Helper()
	u, err := ParseUnitFile(unit)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range u.Sections {
		if s.Name != section {
			continue
		}
		for _, e := range s.Entries {
			if e.Key == key {
				out = append(out, e.Value)
			}
		}
	}
	return out
}

// SnapRAID, its rebuilds and the mover run as root on paths below
// /mnt/racksail, where the file operations make links. A link planted
// after the paths were checked once led root's sync into restic's binary,
// and one at the mover's cache could have led it to read root's files, so
// every run binds to exactly the mounts of its pool's disks, which can't
// be links while mounted, in a root directory of its own that holds
// nothing else of the machine but the programs and, for SnapRAID, the
// pool's configuration, read-only. Only the mounts and its lock are
// writable, and the root doesn't show again where systemd binds the
// runtime directory it is in. That a link then leads nowhere is the
// agent's tests' to show, which follow links through what a run sees.
func TestRootsDiskRunsAreKeptToThePoolsDisks(t *testing.T) {
	conf := SnapraidConfig{
		Pool:    "my-media",
		Parity:  []string{"/mnt/racksail/my-media.parity1/snapraid.parity"},
		Content: []string{"/mnt/racksail/my-media.disk1/.snapraid.content", "/mnt/racksail/my-media.parity1/.snapraid.content"},
		Data:    []SnapraidData{{Name: "disk1", Dir: "/mnt/racksail/my-media.disk1"}, {Name: "disk2", Dir: "/mnt/racksail/my-media.disk2"}},
	}
	mounts := conf.Mounts()
	if want := []string{"/mnt/racksail/my-media.disk1", "/mnt/racksail/my-media.disk2", "/mnt/racksail/my-media.parity1"}; !slices.Equal(mounts, want) {
		t.Fatalf("mounts %q, want %q", mounts, want)
	}
	units, err := ParitySchedule{Pool: conf.Pool, Mounts: mounts, Sync: Schedule{Every: "daily"}, Scrub: Schedule{Every: "weekly"}, ScrubPercent: 8}.Units()
	if err != nil {
		t.Fatal(err)
	}
	_, fix, err := PoolTask{Pool: conf.Pool, Kind: "fix", Type: PoolParity, Disk: "disk2", Mounts: mounts[1:], Missing: mounts[:1]}.Unit()
	if err != nil {
		t.Fatal(err)
	}
	movers, err := Mover{Pool: conf.Pool, From: "/mnt/racksail/fast/.cache/my-media", To: "/mnt/racksail/my-media.array", Schedule: Schedule{Every: "daily"}}.Units()
	if err != nil {
		t.Fatal(err)
	}
	programs := []string{"/usr", "-/bin", "-/lib", "-/lib64"}
	for name, c := range map[string]struct {
		unit                 []byte
		mounts, hidden, read []string
	}{
		"sync":  {units[SnapraidUnitName(conf.Pool, "sync", "service")], mounts, nil, append(slices.Clone(programs), SnapraidConfigPath(conf.Pool))},
		"scrub": {units[SnapraidUnitName(conf.Pool, "scrub", "service")], mounts, nil, append(slices.Clone(programs), SnapraidConfigPath(conf.Pool))},
		"fix":   {fix, mounts[1:], mounts[:1], append(slices.Clone(programs), SnapraidConfigPath(conf.Pool))},
		"mover": {movers[MoverUnitName(conf.Pool, "service")], []string{"/mnt/racksail/fast", "/mnt/racksail/my-media.array"}, nil, programs},
	} {
		var mountUnits []string
		for _, m := range c.mounts {
			mountUnits = append(mountUnits, UnitNameForPath(m)+".mount")
		}
		for _, key := range []string{"BindsTo", "After"} {
			if got := unitValues(t, c.unit, "Unit", key); len(got) != 1 || !slices.Equal(strings.Fields(got[0]), mountUnits) {
				t.Errorf("%s: %s=%q, want %q", name, key, got, mountUnits)
			}
		}
		if got := unitValues(t, c.unit, "Service", "BindPaths"); len(got) != 1 || !slices.Equal(strings.Fields(got[0]), c.mounts) {
			t.Errorf("%s binds %q, want only %q", name, got, c.mounts)
		}
		if got := unitValues(t, c.unit, "Service", "BindReadOnlyPaths"); len(got) != 1 || !slices.Equal(strings.Fields(got[0]), c.read) {
			t.Errorf("%s reads %q, want only %q", name, got, c.read)
		}
		if got := unitValues(t, c.unit, "Service", "TemporaryFileSystem"); !slices.Equal(strings.Fields(strings.Join(got, " ")), c.hidden) {
			t.Errorf("%s hides %q, want %q", name, got, c.hidden)
		}
		// With a root of its own, these name the machine's paths, outside
		// the run's view, so nothing else may be opened to it this way.
		for _, key := range []string{"ReadWritePaths", "ExecPaths"} {
			if got := unitValues(t, c.unit, "Service", key); len(got) > 0 {
				t.Errorf("%s: %s=%q", name, key, got)
			}
		}
		if got := unitValues(t, c.unit, "Service", "ReadOnlyPaths"); !slices.Equal(got, []string{"+/dev"}) {
			t.Errorf("%s: ReadOnlyPaths=%q, want only its own /dev", name, got)
		}
		// The runtime directory systemd binds in holds the root as systemd
		// was making it, writable.
		got := unitValues(t, c.unit, "Service", "InaccessiblePaths")
		if len(got) != 1 || !slices.Contains(strings.Fields(got[0]), "+"+ConfinedRoot) {
			t.Errorf("%s sees its root again in the runtime directory: InaccessiblePaths=%q", name, got)
		}
		if len(got) != 1 || !slices.Contains(strings.Fields(got[0]), "-+/dev/shm") {
			t.Errorf("%s sees the machine's shared memory: InaccessiblePaths=%q", name, got)
		}
		if got := unitValues(t, c.unit, "Service", "DeviceAllow"); !slices.Equal(got, []string{"/dev/null rw", "/dev/zero rw", "/dev/full rw", "/dev/random r", "/dev/urandom r"}) {
			t.Errorf("%s opens the devices %q", name, got)
		}
		for key, want := range map[string]string{
			"RootDirectory": ConfinedRoot, "MountAPIVFS": "yes", "ProtectSystem": "strict", "PrivatePIDs": "yes", "ProtectProc": "invisible",
			"ProcSubset": "pid", "PrivateNetwork": "yes", "DevicePolicy": "strict", "ProtectKernelTunables": "yes", "ProtectHome": "yes",
			"NoNewPrivileges": "yes", "RuntimeDirectory": "racksail-snapraid racksail-snapraid/root", "RuntimeDirectoryPreserve": "yes",
		} {
			if got := unitValues(t, c.unit, "Service", key); !slices.Equal(got, []string{want}) {
				t.Errorf("%s: %s=%q, want %s", name, key, got, want)
			}
		}
		exec := unitValues(t, c.unit, "Service", "ExecStart")
		if len(exec) != 1 || !strings.HasPrefix(exec[0], "/usr/bin/flock "+SnapraidLockDir+"/my-media.lock ") {
			t.Errorf("%s runs %q, without the pool's lock in %s", name, exec, SnapraidLockDir)
		}
		if strings.Contains(string(c.unit), "RequiresMountsFor") {
			t.Errorf("%s needs mounts by path, which binds to none that isn't there:\n%s", name, c.unit)
		}
	}
	// A Btrfs pool's jobs act on the filesystem at its mount point.
	_, balance, err := PoolTask{Pool: "my-tank", Kind: "balance", Type: PoolBtrfs, Profiles: BtrfsProfiles{Data: "raid1", Metadata: "raid1"}}.Unit()
	if err != nil {
		t.Fatal(err)
	}
	if got := unitValues(t, balance, "Unit", "BindsTo"); !slices.Equal(got, []string{`mnt-racksail-my\x2dtank.mount`}) {
		t.Errorf("a balance binds to %q", got)
	}
}

// Behind a program that reads a pool's disks for hours, a run of the idle
// class stands still. Only what can wait is one: a scrub, and the mover.
func TestWhatProtectsFilesGetsAShareOfTheDisks(t *testing.T) {
	mounts := []string{"/mnt/racksail/media.disk1", "/mnt/racksail/media.disk2", "/mnt/racksail/media.parity1"}
	units, err := ParitySchedule{Pool: "media", Mounts: mounts, Program: InstalledRacksail, Sync: Schedule{Every: "daily"}, Scrub: Schedule{Every: "weekly"}, ScrubPercent: 8}.Units()
	if err != nil {
		t.Fatal(err)
	}
	movers, err := Mover{Pool: "media", From: "/mnt/racksail/fast/.cache/media", To: "/mnt/racksail/media.array", Schedule: Schedule{Every: "daily"}}.Units()
	if err != nil {
		t.Fatal(err)
	}
	class := func(name string, unit []byte, want ...string) {
		t.Helper()
		if got := append(unitValues(t, unit, "Service", "IOSchedulingClass"), unitValues(t, unit, "Service", "IOSchedulingPriority")...); !slices.Equal(got, want) {
			t.Errorf("%s runs with the disk priority %q, want %q", name, got, want)
		}
	}
	class("a sync", units[SnapraidUnitName("media", "sync", "service")], "best-effort", "7")
	class("a parity scrub", units[SnapraidUnitName("media", "scrub", "service")], "idle")
	class("the mover", movers[MoverUnitName("media", "service")], "idle")
	for _, task := range []PoolTask{
		{Pool: "media", Kind: "fix", Type: PoolParity, Disk: "disk2", Mounts: mounts},
		{Pool: "media", Kind: "repair", Type: PoolParity, Program: InstalledRacksail, Mounts: mounts},
		{Pool: "tank", Kind: "remove", Type: PoolBtrfs, Device: "missing"},
		{Pool: "tank", Kind: "balance", Type: PoolBtrfs, Profiles: BtrfsProfiles{Data: "raid1", Metadata: "raid1"}},
	} {
		name, unit, err := task.Unit()
		if err != nil {
			t.Fatal(err)
		}
		class(name, unit, "best-effort", "7")
	}
	_, scrub, err := PoolTask{Pool: "tank", Kind: "scrub", Type: PoolBtrfs}.Unit()
	if err != nil {
		t.Fatal(err)
	}
	class("a Btrfs scrub", scrub, "idle")
}

func TestParseSnapraidConfig(t *testing.T) {
	conf := SnapraidConfig{
		Pool:    "media",
		Parity:  []string{"/mnt/racksail/media.parity1/snapraid.parity", "/mnt/racksail/media.parity2/snapraid.parity"},
		Content: []string{"/mnt/racksail/media.disk1/.snapraid.content", "/mnt/racksail/media.parity1/.snapraid.content"},
		Data:    []SnapraidData{{Name: "disk1", Dir: "/mnt/racksail/media.disk1"}, {Name: "disk2", Dir: "/mnt/racksail/media.disk2"}},
		Exclude: []string{"*.part", "/downloads/incomplete/"},
	}
	rendered, err := conf.Render()
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseSnapraidConfig("media", rendered)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Parity, conf.Parity) || !slices.Equal(got.Content, conf.Content) || !slices.Equal(got.Data, conf.Data) || !slices.Equal(got.Mounts(), conf.Mounts()) {
		t.Errorf("read back %+v from:\n%s", got, rendered)
	}
	if dir, ok := got.DataDir("disk2"); !ok || dir != "/mnt/racksail/media.disk2" {
		t.Errorf("disk2 is at %q, %v", dir, ok)
	}
	if _, ok := got.DataDir("disk3"); ok {
		t.Error("a disk the pool doesn't have has a mount point")
	}
	// A configuration that names a file elsewhere is refused as Render
	// refuses it.
	if _, err := ParseSnapraidConfig("media", []byte("parity /etc/shadow\ncontent /mnt/racksail/media.disk1/c\ndata disk1 /mnt/racksail/media.disk1/\n")); !errors.Is(err, ErrInvalid) {
		t.Errorf("parity in /etc: %v", err)
	}
}
