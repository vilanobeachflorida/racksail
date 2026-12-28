package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

const (
	diskA = "/dev/disk/by-id/ata-SIM_HDD_4TB_H0001"
	diskB = "/dev/disk/by-id/ata-SIM_HDD_4TB_H0002"
)

func install(t *testing.T, c *Local, pkgs ...string) {
	t.Helper()
	var reqs []system.PackageRequest
	for _, p := range pkgs {
		reqs = append(reqs, system.PackageRequest{Name: p})
	}
	if _, err := InstallPackages.Call(context.Background(), c, InstallPackagesInput{Packages: reqs}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestArrayOperations(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	uuid := "3f2b8c6e:9d1a4b7c:5e6f7a8b:9c0d1e2f"
	in := CreateArrayInput{Array: system.MDCreate{Name: "tank", UUID: uuid, Level: "raid1", Devices: []string{diskA, diskB}}}
	// The preview works before mdadm is installed, which an earlier step
	// of the plan does.
	res, err := CreateArray.Call(ctx, c, in, CallOptions{Check: true})
	if err != nil || !res.Changed || !res.Effects[0].Destructive {
		t.Fatalf("preview = %+v, %v", res, err)
	}
	if _, err := CreateArray.Call(ctx, c, in, CallOptions{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("without mdadm: %v", err)
	}
	install(t, c, "mdadm")
	if res, err := CreateArray.Call(ctx, c, in, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("create = %+v, %v", res, err)
	}
	if res, err := CreateArray.Call(ctx, c, in, CallOptions{}); err != nil || res.Changed {
		t.Fatalf("again = %+v, %v", res, err)
	}
	conf, err := m.Backend().Files.ReadFile(ctx, system.MDConfigPath("tank"), 0)
	if err != nil || !strings.Contains(string(conf), "UUID="+uuid) {
		t.Fatalf("mdadm.conf.d: %q, %v", conf, err)
	}
	// The array's members are in use, so nothing else formats them.
	if _, err := FormatDevice.Call(ctx, c, FormatInput{Spec: system.FormatSpec{Type: "xfs", Devices: []string{diskA}}}, CallOptions{}); err == nil {
		t.Error("formatted a member of a running array")
	}
	fs := FilesystemInput{Devices: []string{system.MDByID(uuid)}, Type: "xfs", Label: "rs0123456789"}
	if res, err := EnsureFilesystem.Call(ctx, c, fs, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("filesystem = %+v, %v", res, err)
	}
	if res, err := EnsureFilesystem.Call(ctx, c, fs, CallOptions{}); err != nil || res.Changed {
		t.Fatalf("filesystem again = %+v, %v", res, err)
	}
	mount := PoolMountInput{Name: "tank", Description: "Racksail pool tank", Source: system.MDByID(uuid), FSType: "xfs", Options: []string{"noatime"}}
	if res, err := EnsurePoolMount.Call(ctx, c, mount, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("mount = %+v, %v", res, err)
	}
	if res, err := EnsurePoolMount.Call(ctx, c, mount, CallOptions{}); err != nil || res.Changed {
		t.Fatalf("mount again = %+v, %v", res, err)
	}
	// Its filesystem fills the array until the array grows.
	grow := ArrayFilesystemInput{Name: "tank", Mount: "/mnt/racksail/tank"}
	if res, err := GrowArrayFilesystem.Call(ctx, c, grow, CallOptions{}); err != nil || res.Changed {
		t.Fatalf("growing a filesystem that fills its array = %+v, %v", res, err)
	}
	if _, err := GrowArrayFilesystem.Call(ctx, c, ArrayFilesystemInput{Name: "tank", Mount: "/etc"}, CallOptions{}); err == nil {
		t.Error("grew a filesystem mounted outside the data disks")
	}
	if _, err := StopArray.Call(ctx, c, ArrayNameInput{Name: "tank"}, CallOptions{}); !errors.Is(err, ErrConflict) {
		t.Errorf("stopped a mounted array: %v", err)
	}
	mount.ReadOnly = true
	if res, err := EnsurePoolMount.Call(ctx, c, mount, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("remount read-only = %+v, %v", res, err)
	}
	if err := m.Backend().Files.WriteFile(ctx, "/mnt/racksail/tank/x", nil, 0o644, system.Owner{}); err == nil {
		t.Error("wrote to a pool mounted read-only")
	}
	if _, err := RemovePoolMount.Call(ctx, c, MountNameInput{Name: "tank"}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if res, err := StopArray.Call(ctx, c, ArrayNameInput{Name: "tank"}, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("stop = %+v, %v", res, err)
	}
	list, _ := ListArrays.Call(ctx, c, Empty{}, CallOptions{})
	if len(list.Running) != 0 || len(list.Foreign) != 1 {
		t.Fatalf("arrays = %+v", list)
	}
	if _, err := ClearArrayMember.Call(ctx, c, DeviceInput{Device: diskA}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if res, err := ClearArrayMember.Call(ctx, c, DeviceInput{Device: diskA}, CallOptions{}); err != nil || res.Changed {
		t.Fatalf("clearing again = %+v, %v", res, err)
	}
}

func TestParityOperations(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	files := m.Backend().Files
	for _, d := range []struct{ dev, name string }{{diskA, "media.disk1"}, {diskB, "media.parity1"}} {
		if _, err := EnsureFilesystem.Call(ctx, c, FilesystemInput{Devices: []string{d.dev}, Type: "xfs", Label: "rs" + strings.ReplaceAll(d.name[6:], ".", "")}, CallOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := EnsurePoolMount.Call(ctx, c, PoolMountInput{Name: d.name, Description: "disk", Source: d.dev, FSType: "xfs"}, CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	union := UnionMountInput{Name: "media", Description: "Racksail pool media", Create: "epmfs", Branches: []system.UnionBranch{{Path: "/mnt/racksail/media.disk1"}}}
	if _, err := EnsureUnionMount.Call(ctx, c, union, CallOptions{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a union without mergerfs: %v", err)
	}
	install(t, c, "mergerfs", "snapraid")
	m.SetProgram("/usr/bin/snapraid", func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		return system.Output{Stdout: []byte("The oldest block was scrubbed 12 days ago, the median 5, the newest 0.\n40% of the array is not scrubbed.\nNo error detected.\n")}, nil
	})
	if res, err := EnsureUnionMount.Call(ctx, c, union, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("union = %+v, %v", res, err)
	}
	if err := files.WriteFile(ctx, "/mnt/racksail/media/movie.mkv", []byte("frames"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	parity := ParityInput{
		Pool: "media", Parity: []string{"/mnt/racksail/media.parity1/snapraid.parity"},
		Content: []string{"/mnt/racksail/media.disk1/.snapraid.content"}, Data: []system.SnapraidData{{Name: "disk1", Dir: "/mnt/racksail/media.disk1"}},
		Sync: system.Schedule{Every: "daily", At: "02:30"}, Scrub: system.Schedule{Every: "weekly"}, ScrubPct: 8, ScrubAge: 10, Timers: true,
	}
	if res, err := EnsureParity.Call(ctx, c, parity, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("parity = %+v, %v", res, err)
	}
	if res, err := EnsureParity.Call(ctx, c, parity, CallOptions{}); err != nil || res.Changed {
		t.Fatalf("parity again = %+v, %v", res, err)
	}
	for _, timer := range parityTimers("media") {
		st, _ := m.Backend().Units.Status(ctx, timer)
		if !st.Active() || st.UnitFileState != "enabled" {
			t.Errorf("%s is %s and %s", timer, st.ActiveState, st.UnitFileState)
		}
	}
	report, err := ParityStatus.Call(ctx, c, PoolNameInput{Pool: "media"}, CallOptions{})
	if err != nil || report.Sync != "idle" || !report.Synced || report.ScrubbedPercent != 60 || report.OldestScrubDays != 12 {
		t.Fatalf("status = %+v, %v", report, err)
	}
	if _, err := StartPoolRun.Call(ctx, c, PoolRunInput{Pool: "media", Run: "sync", Parity: true}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	parity.Timers = false
	if res, err := EnsureParity.Call(ctx, c, parity, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("timers off = %+v, %v", res, err)
	}
	if res, err := RemovePoolServices.Call(ctx, c, PoolNameInput{Pool: "media"}, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("remove = %+v, %v", res, err)
	}
	if _, err := files.Stat(ctx, system.SnapraidConfigPath("media")); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the configuration is left: %v", err)
	}
}

// statusBeforeFirstSync is what snapraid status printed, on a pool with
// files on its disks, before its first sync.
const statusBeforeFirstSync = `Self test...
Loading state from /mnt/racksail/media.parity1/snapraid.content...
WARNING! Content file '/mnt/racksail/media.parity1/snapraid.content' not found, attempting with another copy...
Loading state from /mnt/racksail/media.disk1/.snapraid.content...
No content file found. Assuming empty.
Using 0 MiB of memory for the file-system.
SnapRAID status report:

   Files Fragmented Excess  Wasted  Used    Free  Use Name
            Files  Fragments  GB      GB      GB
       0       0       0     0.0       0       -   -  disk1
 --------------------------------------------------------------------------
       0       0       0     0.0       0       0   0%

WARNING! Free space info will be valid after the first sync.
The array is empty.
`

// Before its first sync a pool's parity covers none of its files, though
// SnapRAID, finding no content file, takes the array for empty and says
// nothing of it being out of sync.
func TestParityNeverSyncedIsNotSynced(t *testing.T) {
	if r := parseSnapraidStatus(statusBeforeFirstSync); r.Synced || r.ScrubbedPercent != 0 {
		t.Errorf("before the first sync the parity is %+v", r)
	}
	// An empty array that was synced has its content files.
	synced := "Loading state from /mnt/racksail/media.disk1/.snapraid.content...\nSnapRAID status report:\nThe array is empty.\n"
	if r := parseSnapraidStatus(synced); !r.Synced {
		t.Errorf("an empty array synced is %+v", r)
	}
	if r := parseSnapraidStatus("WARNING! The array is NOT fully synced.\n"); r.Synced {
		t.Errorf("an array not fully synced is %+v", r)
	}
}

// A first build that fails because the parity disks have no room for the
// parity of all the files says so, and isn't started again with every look
// at the pool, each of which would read all its disks.
func TestParityBuildWithoutRoom(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	install(t, c, "snapraid")
	runs := 0
	m.SetProgram("/usr/bin/racksail", func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		runs++
		return system.Output{ExitCode: system.SnapraidNoRoom}, &system.ExitError{Program: "racksail", ExitCode: system.SnapraidNoRoom}
	})
	m.SetProgram("/usr/bin/snapraid", func(context.Context, *sim.Machine, system.Command) (system.Output, error) {
		return system.Output{Stdout: []byte(statusBeforeFirstSync)}, nil
	})
	for _, dir := range []string{"/mnt/racksail", "/mnt/racksail/media.disk1", "/mnt/racksail/media.parity1"} {
		if err := m.Backend().Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	for i, dir := range []string{"media.disk1", "media.parity1"} {
		dev := []string{diskA, diskB}[i]
		if _, err := EnsureFilesystem.Call(ctx, c, FilesystemInput{Devices: []string{dev}, Type: "xfs", Label: "p" + strconv.Itoa(i)}, CallOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := EnsurePoolMount.Call(ctx, c, PoolMountInput{Name: dir, Description: dir, Source: dev, FSType: "xfs"}, CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := EnsureParity.Call(ctx, c, ParityInput{
		Pool: "media", Parity: []string{"/mnt/racksail/media.parity1/snapraid.parity"}, Content: []string{"/mnt/racksail/media.disk1/.snapraid.content"},
		Data: []system.SnapraidData{{Name: "disk1", Dir: "/mnt/racksail/media.disk1"}},
		Sync: system.Schedule{Every: "daily", At: "02:30"}, Scrub: system.Schedule{Every: "weekly"}, ScrubPct: 8, ScrubAge: 10,
	}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	build := PoolRunInput{Pool: "media", Run: "sync", Parity: true, First: true}
	for range 3 {
		if _, err := StartPoolRun.Call(ctx, c, build, CallOptions{}); err != nil {
			t.Fatal(err)
		}
		r, err := ParityStatus.Call(ctx, c, PoolNameInput{Pool: "media"}, CallOptions{})
		if err != nil || r.Sync != "failed" || !r.Full || r.Synced || r.Built {
			t.Fatalf("after a build without room the parity is %+v, %v", r, err)
		}
	}
	if runs != 1 {
		t.Errorf("the build ran %d times, want once", runs)
	}
	// One asked for tries again.
	build.First = false
	if res, err := StartPoolRun.Call(ctx, c, build, CallOptions{}); err != nil || !res.Changed || runs != 2 {
		t.Errorf("a sync asked for = %+v, %v after %d runs", res, err, runs)
	}
}

// SnapRAID reads all it knows of a pool to say how its parity is, which for
// a big array is more than a gigabyte, so it is only asked when a run
// changed that. And a pool's parity is built only once.
func TestParityIsAskedForOnce(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "agent-test"})
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	c := NewLocalRuntime(NewRuntime(m.Backend(), RuntimeOptions{Clock: func() time.Time { return now }}))
	install(t, c, "snapraid")
	const content = "/mnt/racksail/media.disk1/.snapraid.content"
	asked, runs := 0, 0
	m.SetProgram("/usr/bin/racksail", func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		if len(cmd.Args) == 0 || cmd.Args[0] != "parity-run" {
			return system.Output{ExitCode: 1}, nil
		}
		runs++
		return system.Output{}, m.Backend().Files.WriteFile(ctx, content, []byte(strings.Repeat("c", runs)), 0o600, system.Owner{})
	})
	m.SetProgram("/usr/bin/snapraid", func(context.Context, *sim.Machine, system.Command) (system.Output, error) {
		asked++
		if runs == 0 {
			// What SnapRAID 12 says before the first sync, and ends well.
			return system.Output{Stdout: []byte(statusBeforeFirstSync)}, nil
		}
		return system.Output{Stdout: []byte("The oldest block was scrubbed 3 days ago, the median 1, the newest 0.\n0% of the array is not scrubbed.\nNo error detected.\n")}, nil
	})
	for _, dir := range []string{"/mnt/racksail", "/mnt/racksail/media.disk1", "/mnt/racksail/media.parity1"} {
		if err := m.Backend().Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	for i, dir := range []string{"media.disk1", "media.parity1"} {
		dev := []string{diskA, diskB}[i]
		if _, err := EnsureFilesystem.Call(ctx, c, FilesystemInput{Devices: []string{dev}, Type: "xfs", Label: "p" + strconv.Itoa(i)}, CallOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := EnsurePoolMount.Call(ctx, c, PoolMountInput{Name: dir, Description: dir, Source: dev, FSType: "xfs"}, CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := EnsureParity.Call(ctx, c, ParityInput{
		Pool: "media", Parity: []string{"/mnt/racksail/media.parity1/snapraid.parity"}, Content: []string{content},
		Data: []system.SnapraidData{{Name: "disk1", Dir: "/mnt/racksail/media.disk1"}},
		Sync: system.Schedule{Every: "daily", At: "02:30"}, Scrub: system.Schedule{Every: "weekly"}, ScrubPct: 8, ScrubAge: 10,
	}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	build := PoolRunInput{Pool: "media", Run: "sync", Parity: true, First: true}
	if res, err := StartPoolRun.Call(ctx, c, build, CallOptions{}); err != nil || !res.Changed || runs != 1 {
		t.Fatalf("building parity = %+v, %v after %d runs", res, err, runs)
	}
	asked = 0
	status := func() ParityReport {
		t.Helper()
		r, err := ParityStatus.Call(ctx, c, PoolNameInput{Pool: "media"}, CallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for range 3 {
		if res, err := StartPoolRun.Call(ctx, c, build, CallOptions{}); err != nil || res.Changed {
			t.Fatalf("building it again = %+v, %v", res, err)
		}
		if r := status(); !r.Synced || !r.Built || r.OldestScrubDays != 3 || r.ScrubbedPercent != 100 {
			t.Errorf("the parity is %+v", r)
		}
	}
	if runs != 1 || asked != 1 {
		t.Errorf("%d runs, and SnapRAID was asked %d times, want once each", runs, asked)
	}
	now = now.Add(50 * time.Hour)
	if r := status(); r.OldestScrubDays != 5 || asked != 1 {
		t.Errorf("two days later the oldest check was %d days ago, asked %d times", r.OldestScrubDays, asked)
	}
	// Any run, the schedule's or one asked for, makes it a new question.
	build.First = false
	if res, err := StartPoolRun.Call(ctx, c, build, CallOptions{}); err != nil || !res.Changed || runs != 2 {
		t.Fatalf("a sync = %+v, %v after %d runs", res, err, runs)
	}
	if r := status(); r.OldestScrubDays != 3 || asked != 2 {
		t.Errorf("after another sync the oldest check was %d days ago, asked %d times", r.OldestScrubDays, asked)
	}
	if err := (PoolRunInput{Pool: "media", Run: "scrub", First: true}).Validate(); err == nil {
		t.Error("a scrub is taken as what builds parity")
	}
}

// SnapRAID runs as root and writes whatever parity and content files its
// configuration names, so the configuration is out of reach of the
// general file operations, which a compromised panel could otherwise use
// to point root's syncs at any file on the server.
func TestParityConfigurationIsTheAgentsAlone(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	files := m.Backend().Files
	install(t, c, "snapraid")
	legacy := legacySnapraidConfig("media")
	if err := files.Mkdir(ctx, system.GeneratedDir+"/storage", 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, legacy, []byte("parity /root/.ssh/authorized_keys\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	parity := ParityInput{
		Pool: "media", Parity: []string{"/mnt/racksail/media.parity1/snapraid.parity"},
		Content: []string{"/mnt/racksail/media.disk1/.snapraid.content"}, Data: []system.SnapraidData{{Name: "disk1", Dir: "/mnt/racksail/media.disk1"}},
		Sync: system.Schedule{Every: "daily", At: "02:30"}, Scrub: system.Schedule{Every: "weekly"}, ScrubPct: 8, ScrubAge: 10,
	}
	res, err := EnsureParity.Call(ctx, c, parity, CallOptions{})
	if err != nil || !res.Changed {
		t.Fatalf("parity = %+v, %v", res, err)
	}
	if !slices.ContainsFunc(res.Effects, func(e system.Effect) bool { return e.Action == "delete" && e.Target == legacy }) {
		t.Errorf("the configuration an earlier release left in a write root stays: %+v", res.Effects)
	}
	if _, err := files.Stat(ctx, legacy); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the old configuration is still there: %v", err)
	}
	conf := system.SnapraidConfigPath("media")
	if !strings.HasPrefix(conf, system.SnapraidConfigDir+"/") {
		t.Fatalf("the configuration is at %s", conf)
	}
	if _, err := files.Stat(ctx, conf); err != nil {
		t.Fatal(err)
	}
	unit, err := m.Backend().Units.ReadUnit(ctx, system.SnapraidUnitName("media", "sync", "service"))
	if err != nil || !strings.Contains(string(unit), "racksail parity-run --lock media -- sync\n") || !strings.Contains(string(unit), " "+conf+" "+system.ParityStateDir+"\n") {
		t.Fatalf("the sync service reads %q, %v", unit, err)
	}
	if err := CheckWrite(conf); err == nil {
		t.Errorf("the general file operations may write %s", conf)
	}
	payload := WriteFileInput{Path: conf, Content: []byte("parity /root/.ssh/authorized_keys\n"), Mode: 0o644}
	if _, err := WriteFile.Call(ctx, c, payload, CallOptions{}); err == nil {
		t.Error("WriteFile replaced the configuration root's syncs read")
	}
	for _, in := range []any{
		EnsureDirInput{Path: system.SnapraidConfigDir, Mode: 0o755, Owner: system.Owner{User: "racksail"}},
		EnsureSymlinkInput{Path: conf, Target: "/var/lib/racksail/x.conf"},
		RemovePathInput{Path: conf},
	} {
		if err := in.(Input).Validate(); err == nil {
			t.Errorf("%T reaches the configuration: %+v", in, in)
		}
	}
	if res, err := RemoveParity.Call(ctx, c, PoolNameInput{Pool: "media"}, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("remove = %+v, %v", res, err)
	}
	if _, err := files.Stat(ctx, conf); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the configuration is left: %v", err)
	}
}

// mountParityDisks formats and mounts the disks of a parity pool media:
// diskA as its data disk disk1 and diskB as its parity disk.
func mountParityDisks(t *testing.T, c *Local) {
	t.Helper()
	ctx := context.Background()
	for _, d := range []struct{ dev, name string }{{diskA, "media.disk1"}, {diskB, "media.parity1"}} {
		if _, err := EnsureFilesystem.Call(ctx, c, FilesystemInput{Devices: []string{d.dev}, Type: "xfs", Label: "rs" + strings.ReplaceAll(d.name[6:], ".", "")}, CallOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := EnsurePoolMount.Call(ctx, c, PoolMountInput{Name: d.name, Description: "disk", Source: d.dev, FSType: "xfs"}, CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

// unitDirective is the value a unit gives a directive, or "".
func unitDirective(unit []byte, key string) string {
	for _, line := range strings.Split(string(unit), "\n") {
		if v, ok := strings.CutPrefix(line, key+"="); ok {
			return v
		}
	}
	return ""
}

// Root's SnapRAID writes the parity and content files its configuration
// names, and /mnt/racksail is a write root, where a panel that was broken
// into could plant links: one at a disk's parity file, or a directory of
// links standing in for disks, once led root's sync into restic's binary,
// which root runs for every backup. Such a configuration is refused, and
// the runs of one that is set up can reach nothing but the pool's disks,
// whatever is planted after the check, to write or to read.
func TestParityFollowsNoPlantedLink(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	files := m.Backend().Files
	mountParityDisks(t, c)
	install(t, c, "snapraid")
	programIn(t, files, "snapraid")
	restic := system.RuntimesDir + "/restic/0.19.1"

	// Disks made of directories and links below /mnt/racksail.
	if _, err := EnsureDir.Call(ctx, c, EnsureDirInput{Path: "/mnt/racksail/x", Mode: 0o755}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, link := range []EnsureSymlinkInput{{Path: "/mnt/racksail/x/g", Target: restic}, {Path: "/mnt/racksail/x/t", Target: "/run/racksail/x"}} {
		if _, err := EnsureSymlink.Call(ctx, c, link, CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	schedule := func(in ParityInput) ParityInput {
		in.Sync, in.Scrub, in.ScrubPct, in.ScrubAge, in.Timers = system.Schedule{Every: "daily", At: "02:30"}, system.Schedule{Every: "weekly"}, 8, 10, true
		return in
	}
	through := schedule(ParityInput{
		Pool: "p", Parity: []string{"/mnt/racksail/x/g/restic"},
		Content: []string{"/mnt/racksail/x/c1", "/mnt/racksail/x/t/c2"}, Data: []system.SnapraidData{{Name: "d1", Dir: "/mnt/racksail/x/t/data"}},
	})
	if _, err := EnsureParity.Call(ctx, c, through, CallOptions{}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("parity on restic through a link: %v", err)
	}

	// Links at the files themselves, on the disks.
	parity := schedule(ParityInput{
		Pool: "media", Parity: []string{"/mnt/racksail/media.parity1/snapraid.parity"},
		Content: []string{"/mnt/racksail/media.disk1/.snapraid.content", "/mnt/racksail/media.parity1/.snapraid.content"},
		Data:    []system.SnapraidData{{Name: "disk1", Dir: "/mnt/racksail/media.disk1"}},
	})
	for _, link := range []EnsureSymlinkInput{
		{Path: "/mnt/racksail/media.parity1/snapraid.parity", Target: restic + "/restic"},
		{Path: "/mnt/racksail/media.disk1/.snapraid.content", Target: system.RuntimesDir + "/uv/0.13.1/uv"},
	} {
		if _, err := EnsureSymlink.Call(ctx, c, link, CallOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := EnsureParity.Call(ctx, c, parity, CallOptions{}); !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), link.Path) {
			t.Errorf("with a link at %s: %v", link.Path, err)
		}
		if _, err := RemovePath.Call(ctx, c, RemovePathInput{Path: link.Path}, CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	// A disk's mount point that is a link instead, which the file
	// operations never make but a restored backup might.
	if err := files.Symlink(ctx, "/run/racksail", "/mnt/racksail/media.disk2"); err != nil {
		t.Fatal(err)
	}
	withLink := parity
	withLink.Data = append(slices.Clone(parity.Data), system.SnapraidData{Name: "disk2", Dir: "/mnt/racksail/media.disk2"})
	if _, err := EnsureParity.Call(ctx, c, withLink, CallOptions{}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("a data disk mounted at a link: %v", err)
	}
	for _, pool := range []string{"p", "media"} {
		if _, err := files.Stat(ctx, system.SnapraidConfigPath(pool)); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("the refused configuration of %s was written: %v", pool, err)
		}
		if _, err := StartPoolRun.Call(ctx, c, PoolRunInput{Pool: pool, Run: "sync", Parity: true}, CallOptions{}); err == nil {
			t.Errorf("a sync of %s started", pool)
		}
	}

	// Set up as it should be, the runs bind to the disks' mounts and see
	// nothing else of the machine but their programs and configuration, so
	// a link planted later, here at the parity file through an account's
	// own link, leads nowhere.
	if _, err := EnsureParity.Call(ctx, c, parity, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	account := system.AccountsDir + "/bob"
	if err := files.Mkdir(ctx, account, 0o750, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, "/etc/shadow", []byte("root:$y$secret:20000:0:99999:7:::\n"), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := files.Symlink(ctx, "/etc/shadow", account+"/p"); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureSymlink.Call(ctx, c, EnsureSymlinkInput{Path: parity.Parity[0], Target: account + "/p"}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	film := "/mnt/racksail/media.disk1/film.mkv"
	if _, err := WriteFile.Call(ctx, c, WriteFileInput{Path: film, Content: []byte("frames"), Mode: 0o644}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	mounts := "/mnt/racksail/media.disk1 /mnt/racksail/media.parity1"
	units := `mnt-racksail-media.disk1.mount mnt-racksail-media.parity1.mount`
	for _, run := range []string{"sync", "scrub"} {
		unit, err := m.Backend().Units.ReadUnit(ctx, system.SnapraidUnitName("media", run, "service"))
		if err != nil {
			t.Fatal(err)
		}
		for key, want := range map[string]string{
			"BindsTo": units, "After": units, "BindPaths": mounts, "RootDirectory": system.ConfinedRoot,
			"BindReadOnlyPaths": "/usr -/bin -/lib -/lib64 " + system.SnapraidConfigPath("media") + " " + system.ParityStateDir, "ProtectSystem": "strict", "PrivatePIDs": "yes",
		} {
			if got := unitDirective(unit, key); got != want {
				t.Errorf("the %s service has %s=%q, want %q", run, key, got, want)
			}
		}
		view := readConfinedView(t, files, unit)
		if where, err := view.resolve(ctx, parity.Parity[0]); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("the %s reaches %q, %v, through the link at the parity file", run, where, err)
		}
		for _, p := range []string{system.SnapraidConfigPath("media"), film} {
			if where, err := view.resolve(ctx, p); err != nil || where != p {
				t.Errorf("the %s finds %s at %q, %v", run, p, where, err)
			}
		}
	}

	// Nor does one into the run's root where its runtime directory holds
	// it, writable as systemd was making it, through a link on the disk,
	// which whoever writes to the pool can make: in sight there, the sync
	// would write the parity into the machine's own programs.
	if err := files.Symlink(ctx, system.ConfinedRoot+"/bin/snapraid", "/mnt/racksail/media.parity1/q"); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureSymlink.Call(ctx, c, EnsureSymlinkInput{Path: parity.Parity[0], Target: "q"}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	unit, err := m.Backend().Units.ReadUnit(ctx, system.SnapraidUnitName("media", "sync", "service"))
	if err != nil {
		t.Fatal(err)
	}
	exposed := readConfinedView(t, files, withoutHidingTheRoot(t, unit))
	if where, err := exposed.resolve(ctx, parity.Parity[0]); err != nil || where != "/usr/bin/snapraid" {
		t.Fatalf("with the root in sight in the runtime directory, the sync reaches %q, %v", where, err)
	}
	if where, err := readConfinedView(t, files, unit).resolve(ctx, parity.Parity[0]); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the sync reaches %q, %v, through its root in the runtime directory", where, err)
	}
}

// A rebuild runs while a disk is gone, often more than one with two parity
// disks, so it binds to the pool's disks that are mounted, which its
// configuration names, and finds where the others were empty, whatever
// was planted there. Status runs as root too, so it runs as a unit
// confined the same way.
func TestParityRebuildAndStatusAreKeptToThePoolsDisks(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	mountParityDisks(t, c)
	install(t, c, "snapraid")
	parity := ParityInput{
		Pool: "media", Parity: []string{"/mnt/racksail/media.parity1/snapraid.parity"},
		Content: []string{"/mnt/racksail/media.disk1/.snapraid.content", "/mnt/racksail/media.parity1/.snapraid.content"},
		Data:    []system.SnapraidData{{Name: "disk1", Dir: "/mnt/racksail/media.disk1"}, {Name: "disk2", Dir: "/mnt/racksail/media.disk2"}},
		Sync:    system.Schedule{Every: "daily"}, Scrub: system.Schedule{Every: "weekly"}, ScrubPct: 8, ScrubAge: 10,
	}
	fix := func(disk string) error {
		_, err := StartPoolTask.Call(ctx, c, PoolTaskInput{Pool: "media", Task: "fix", Disk: disk}, CallOptions{})
		return err
	}
	if err := fix("disk1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a fix of a pool with no parity: %v", err)
	}
	// A preview may come before the step that sets the parity up.
	if res, err := StartPoolTask.Call(ctx, c, PoolTaskInput{Pool: "media", Task: "fix", Disk: "disk1"}, CallOptions{Check: true}); err != nil || !res.Changed {
		t.Errorf("a preview of a fix before its parity = %+v, %v", res, err)
	}
	if _, err := EnsureParity.Call(ctx, c, parity, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := fix("disk3"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a fix of a disk the pool doesn't have: %v", err)
	}
	if err := fix("disk2"); !errors.Is(err, ErrConflict) {
		t.Errorf("a fix of a disk that isn't mounted: %v", err)
	}
	if err := fix("disk1"); err != nil {
		t.Fatal(err)
	}
	unit, err := m.Backend().Units.ReadUnit(ctx, system.PoolTaskUnit("media", "fix", "disk1"))
	if err != nil {
		t.Fatal(err)
	}
	units := "mnt-racksail-media.disk1.mount mnt-racksail-media.parity1.mount"
	for key, want := range map[string]string{
		"BindsTo": units, "BindPaths": "/mnt/racksail/media.disk1 /mnt/racksail/media.parity1", "RootDirectory": system.ConfinedRoot,
		"TemporaryFileSystem": "/mnt/racksail/media.disk2", "ProtectSystem": "strict",
	} {
		if got := unitDirective(unit, key); got != want {
			t.Errorf("the fix has %s=%q, want %q", key, got, want)
		}
	}
	if where, err := readConfinedView(t, m.Backend().Files, unit).resolve(ctx, "/mnt/racksail/media.disk2/film.mkv"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the fix finds %q, %v, where the missing disk was", where, err)
	}

	var seen sim.TransientUnit
	sim.RegisterTransient("racksail-snapraid-media-status-", func(ctx context.Context, m *sim.Machine, u sim.TransientUnit) (system.Output, error) {
		seen = u
		return system.Output{Stdout: []byte("The oldest block was scrubbed 3 days ago, the median 2, the newest 0.\nNo sync is in progress.\nNo error detected.\n")}, nil
	})
	t.Cleanup(func() { sim.RegisterTransient("racksail-snapraid-media-status-", nil) })
	report, err := ParityStatus.Call(ctx, c, PoolNameInput{Pool: "media"}, CallOptions{})
	if err != nil || !report.Synced || report.OldestScrubDays != 3 {
		t.Fatalf("status = %+v, %v", report, err)
	}
	if !seen.Wait || !seen.Pipe || strings.Join(seen.Command, " ") != "/usr/bin/snapraid --conf "+system.SnapraidConfigPath("media")+" status" {
		t.Fatalf("status ran as %+v", seen)
	}
	for key, want := range map[string]string{
		"RequiresMountsFor": "/mnt/racksail/media.disk1 /mnt/racksail/media.parity1", "BindPaths": "/mnt/racksail/media.disk1 /mnt/racksail/media.parity1",
		"RootDirectory": system.ConfinedRoot, "RuntimeDirectory": "racksail-snapraid racksail-snapraid/root", "RuntimeDirectoryPreserve": "yes",
		"BindReadOnlyPaths":   "/usr -/bin -/lib -/lib64 " + system.SnapraidConfigPath("media"),
		"TemporaryFileSystem": "/mnt/racksail/media.disk2", "ProtectSystem": "strict", "PrivatePIDs": "yes", "DevicePolicy": "strict",
	} {
		if got := seen.Property(key); got != want {
			t.Errorf("status ran with %s=%q, want %q", key, got, want)
		}
	}
	var props []string
	for key, values := range seen.Properties {
		for _, v := range values {
			props = append(props, key+"="+v)
		}
	}
	view := readConfinedView(t, m.Backend().Files, []byte(strings.Join(props, "\n")))
	if where, err := view.resolve(ctx, system.SnapraidConfigPath("media")); err != nil || where != system.SnapraidConfigPath("media") {
		t.Errorf("status finds its configuration at %q, %v", where, err)
	}
	if where, err := view.resolve(ctx, system.SnapraidConfigDir+"/racksail-other.conf"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("status finds %q, %v, of another pool's configuration", where, err)
	}
}

func TestSpinDownAndMonitoring(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	in := SpinDownInput{Disks: []system.SpinDownDisk{{Device: diskA, IdleMinutes: 20}}}
	if _, err := ConfigureSpinDown.Call(ctx, c, in, CallOptions{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("spin-down without hd-idle: %v", err)
	}
	install(t, c, "hd-idle", "smartmontools")
	if res, err := ConfigureSpinDown.Call(ctx, c, in, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("spin-down = %+v, %v", res, err)
	}
	if st, _ := m.Backend().Units.Status(ctx, "hd-idle.service"); st.Active() {
		t.Error("the package's own hd-idle service still runs")
	}
	if res, err := ConfigureSpinDown.Call(ctx, c, in, CallOptions{}); err != nil || res.Changed {
		t.Fatalf("spin-down again = %+v, %v", res, err)
	}
	if res, err := ConfigureSpinDown.Call(ctx, c, SpinDownInput{}, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("no disks = %+v, %v", res, err)
	}
	if _, err := m.Backend().Units.ReadUnit(ctx, system.SpinDownUnit); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the unit is left: %v", err)
	}
	mon := DiskMonitoringInput{Config: system.SmartdConfig{ShortTest: "daily", LongTest: "monthly", Hour: 1, WarnC: 45, CritC: 55}}
	if res, err := ConfigureDiskMonitoring.Call(ctx, c, mon, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("monitoring = %+v, %v", res, err)
	}
	if st, _ := m.Backend().Units.Status(ctx, "smartmontools.service"); !st.Active() {
		t.Error("smartd doesn't run")
	}
	// Debian's service wouldn't start in a virtual machine, nor stay where
	// no disk has SMART.
	const dropIn = system.UnitDir + "/smartmontools.service.d/racksail.conf"
	added, err := m.Backend().Files.ReadFile(ctx, dropIn, 0)
	if err != nil || !strings.Contains(string(added), "\nConditionVirtualization=\n") || !strings.Contains(string(added), "smartd_opts=-q never") {
		t.Errorf("the service runs with %q, %v", added, err)
	}
	if res, err := ConfigureDiskMonitoring.Call(ctx, c, mon, CallOptions{}); err != nil || res.Changed {
		t.Errorf("monitoring again = %+v, %v", res, err)
	}
	if res, err := ConfigureDiskMonitoring.Call(ctx, c, DiskMonitoringInput{Off: true}, CallOptions{}); err != nil || !res.Changed {
		t.Errorf("no monitoring = %+v, %v", res, err)
	}
	if _, err := m.Backend().Files.Stat(ctx, dropIn); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("what was added to the service is left: %v", err)
	}
	if res, err := ConfigureDiskMonitoring.Call(ctx, c, DiskMonitoringInput{Off: true}, CallOptions{}); err != nil || res.Changed {
		t.Errorf("no monitoring again = %+v, %v", res, err)
	}
	state, err := ReadDiskState.Call(ctx, c, DiskInput{Name: "sda"}, CallOptions{})
	if err != nil || state.Power != system.PowerActive || state.SMART == nil {
		t.Fatalf("state = %+v, %v", state, err)
	}
	if _, err := SpinDownDisk.Call(ctx, c, DiskInput{Name: "sda"}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if state, _ = ReadDiskState.Call(ctx, c, DiskInput{Name: "sda"}, CallOptions{}); state.Power != system.PowerStandby || state.SMART != nil {
		t.Errorf("reading a sleeping disk woke it: %+v", state)
	}
	if _, err := StartBurnIn.Call(ctx, c, BurnInInput{Name: "nvme0n1", Passes: 1}, CallOptions{}); err == nil {
		t.Error("burned in the system disk")
	}
}

func TestVolumeOperations(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	if _, err := EnsureFilesystem.Call(ctx, c, FilesystemInput{Devices: []string{diskA, diskB}, Type: "btrfs", Label: "rstank", Profiles: system.BtrfsProfiles{Data: "raid1", Metadata: "raid1"}}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsurePoolMount.Call(ctx, c, PoolMountInput{Name: "tank", Description: "pool", Source: diskA, FSType: "btrfs"}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	vol := VolumeInput{Path: "/mnt/racksail/tank/shares/media", Subvolume: true, Mode: 0o750, QuotaBytes: 1 << 30}
	if res, err := EnsureVolume.Call(ctx, c, vol, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("volume = %+v, %v", res, err)
	}
	if res, err := EnsureVolume.Call(ctx, c, vol, CallOptions{}); err != nil || res.Changed {
		t.Fatalf("volume again = %+v, %v", res, err)
	}
	if _, err := EnsureVolume.Call(ctx, c, VolumeInput{Path: "/mnt/racksail/tank", Mode: 0o755}, CallOptions{}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("a pool's own directory as a volume: %v", err)
	}
	snap := VolumeSnapshotInput{Path: vol.Path, SnapshotDir: "/mnt/racksail/tank/.snapshots/vol_1", Name: "first", Action: "take"}
	if res, err := VolumeSnapshot.Call(ctx, c, snap, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("snapshot = %+v, %v", res, err)
	}
	state, err := ReadVolume.Call(ctx, c, ReadVolumeInput{Type: "btrfs", Path: vol.Path, Mount: "/mnt/racksail/tank", SnapshotDir: snap.SnapshotDir}, CallOptions{})
	if err != nil || !state.Exists || state.QuotaBytes != 1<<30 || len(state.Snapshots) != 1 {
		t.Fatalf("read = %+v, %v", state, err)
	}
	if res, err := RemoveVolume.Call(ctx, c, RemoveVolumeInput{Path: vol.Path, Subvolume: true, SnapshotDir: snap.SnapshotDir}, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("remove = %+v, %v", res, err)
	}
	if _, err := m.Backend().Files.Stat(ctx, vol.Path); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the volume is left: %v", err)
	}
}

// No volume is made while its pool isn't mounted, on the system disk where
// the pool would hide it later, and one is made once the pool is there.
func TestEnsureVolumeNeedsItsPool(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	if _, err := EnsureFilesystem.Call(ctx, c, FilesystemInput{Devices: []string{diskA}, Type: "ext4", Label: "rstank"}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	vol := VolumeInput{Path: "/mnt/racksail/tank/shares/media", Mode: 0o750}
	if _, err := EnsureVolume.Call(ctx, c, vol, CallOptions{}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "the pool tank isn't mounted") {
		t.Errorf("a volume without its pool: %v", err)
	}
	if _, err := m.Backend().Files.Stat(ctx, "/mnt/racksail/tank/shares"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("without the pool something was made: %v", err)
	}
	if _, err := EnsurePoolMount.Call(ctx, c, PoolMountInput{Name: "tank", Description: "pool", Source: diskA, FSType: "ext4"}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if res, err := EnsureVolume.Call(ctx, c, vol, CallOptions{}); err != nil || !res.Changed {
		t.Errorf("the volume with its pool = %+v, %v", res, err)
	}
}

// A device that holds a pool's filesystem keeps it: asked for another
// type under the same label, as settings that changed would ask, the
// operation refuses rather than wipe what the device holds, in a preview
// too.
func TestEnsureFilesystemFormatsADeviceOnlyOnce(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	ext4 := FilesystemInput{Devices: []string{diskA}, Type: "ext4", Label: "rs0123456789"}
	if res, err := EnsureFilesystem.Call(ctx, c, ext4, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("format = %+v, %v", res, err)
	}
	uuidOf := func() string {
		disks, err := m.Backend().Disks.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range disks {
			if d.ByID == diskA {
				return d.FSType + " " + d.UUID
			}
		}
		t.Fatal("no disk A")
		return ""
	}
	before := uuidOf()
	xfs := ext4
	xfs.Type = "xfs"
	for _, check := range []bool{true, false} {
		if _, err := EnsureFilesystem.Call(ctx, c, xfs, CallOptions{Check: check}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "would erase") {
			t.Errorf("formatting it again as xfs (check %v): %v", check, err)
		}
	}
	if after := uuidOf(); after != before {
		t.Errorf("the device went from %s to %s", before, after)
	}
	// Under another label it is a device nothing claims, which a new pool
	// formats.
	xfs.Label = "rs9876543210"
	if res, err := EnsureFilesystem.Call(ctx, c, xfs, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("format under another label = %+v, %v", res, err)
	}
}

func TestDegradedBtrfsMount(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	fs := FilesystemInput{Devices: []string{diskA, diskB}, Type: "btrfs", Label: "rs0123456789", Profiles: system.BtrfsProfiles{Data: "raid1", Metadata: "raid1"}}
	if _, err := EnsureFilesystem.Call(ctx, c, fs, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	disks, err := m.Backend().Disks.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	uuid := ""
	for _, d := range disks {
		if d.ByID == diskA {
			uuid = d.UUID
		}
	}
	mount := PoolMountInput{Name: "tank", Description: "Racksail pool tank", Source: system.DiskByUUIDDir + "/" + uuid, FSType: "btrfs", Options: []string{"noatime"}}
	if _, err := EnsurePoolMount.Call(ctx, c, mount, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := m.RemoveDisk("sdb"); err != nil {
		t.Fatal(err)
	}
	m.Reboot()
	if _, err := EnsurePoolMount.Call(ctx, c, mount, CallOptions{}); err == nil {
		t.Fatal("mounted a pool that lost a disk without mounting it degraded")
	}
	// Mounted degraded, with the rule that has udev let its other disk be
	// used; the preview says so first.
	mount.Degraded = true
	res, err := EnsurePoolMount.Call(ctx, c, mount, CallOptions{Check: true})
	if err != nil || !res.Changed || res.Effects[0].Target != system.DegradedRulePath("tank") {
		t.Fatalf("preview = %+v, %v", res, err)
	}
	m.ResetCalls()
	if res, err := EnsurePoolMount.Call(ctx, c, mount, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("degraded = %+v, %v", res, err)
	}
	triggered := false
	for _, call := range m.Calls() {
		triggered = triggered || call.Area == "exec" && call.Target == "/usr/bin/udevadm"
	}
	if !triggered {
		t.Error("udev wasn't asked to look at the pool's disks again")
	}
	if mounts, _ := m.Backend().Mounts.List(ctx); !slices.ContainsFunc(mounts, func(mt system.Mount) bool {
		return mt.Target == "/mnt/racksail/tank" && slices.Contains(mt.Options, "degraded")
	}) {
		t.Fatalf("the pool isn't mounted degraded: %+v", mounts)
	}
	if res, err := EnsurePoolMount.Call(ctx, c, mount, CallOptions{}); err != nil || res.Changed {
		t.Fatalf("degraded again = %+v, %v", res, err)
	}
	// Once the pool has its disks again, the rule goes, while the pool
	// stays mounted.
	mount.Degraded = false
	if res, err := EnsurePoolMount.Call(ctx, c, mount, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("whole again = %+v, %v", res, err)
	}
	if _, err := m.Backend().Files.Stat(ctx, system.DegradedRulePath("tank")); !errors.Is(err, system.ErrNotFound) {
		t.Fatalf("the rule is left: %v", err)
	}
	for _, bad := range []PoolMountInput{
		{Name: "tank", Description: "d", Source: diskA, FSType: "btrfs", Degraded: true},
		{Name: "tank", Description: "d", Source: system.DiskByUUIDDir + "/" + uuid, FSType: "xfs", Degraded: true},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%+v is valid", bad)
		}
	}
}

// The disks of an old server go back to it as they came only when nothing
// was written to them, and a read-only mount writes: XFS does with every one,
// and the changes left in a journal are made whatever the filesystem.
func TestReadOnlyPoolLeavesItsDiskUntouched(t *testing.T) {
	ctx := context.Background()
	for _, fstype := range []string{"xfs", "ext4", "btrfs"} {
		t.Run(fstype, func(t *testing.T) {
			m, c := newLocal(t)
			b := m.Backend()
			if err := m.AddDisk(system.Disk{Name: "sdc", Model: "SIM HDD", Serial: "E0001", SizeBytes: 8e12,
				Partitions: []system.Partition{{Number: 1, SizeBytes: 8e12 - 32768, FSType: fstype, UUID: "4c1f0e2a-0000-4000-8000-000000000001"}}}); err != nil {
				t.Fatal(err)
			}
			const part = "/dev/disk/by-id/ata-SIM_HDD_E0001-part1"
			in := PoolMountInput{Name: "array.disk1", Description: "Disk disk1 of the Racksail pool array", Source: part, FSType: fstype, Options: []string{"noatime"}, ReadOnly: true}
			// XFS's tools say how it was unmounted, and come with the first.
			if res, err := EnsurePoolMount.Call(ctx, c, in, CallOptions{Check: true}); err != nil || installs(res.Effects, "xfsprogs") != (fstype == "xfs") {
				t.Fatalf("preview = %+v, %v", res, err)
			}
			if res, err := EnsurePoolMount.Call(ctx, c, in, CallOptions{}); err != nil || !res.Changed {
				t.Fatalf("mount = %+v, %v", res, err)
			}
			if n := m.MountWrites(part); n != 0 {
				t.Errorf("mounting it read-only wrote to the disk %d times", n)
			}
			if res, err := EnsurePoolMount.Call(ctx, c, in, CallOptions{}); err != nil || res.Changed {
				t.Fatalf("mount again = %+v, %v", res, err)
			}
			m.Reboot()
			if res, err := EnsurePoolMount.Call(ctx, c, in, CallOptions{}); err != nil || m.MountWrites(part) != 0 {
				t.Fatalf("after a restart = %+v, %v, %d writes", res, err, m.MountWrites(part))
			}
			// One that lost its power has changes in its journal, which are
			// made once, before the mount that leaves it alone.
			if _, err := RemovePoolMount.Call(ctx, c, MountNameInput{Name: in.Name}, CallOptions{}); err != nil {
				t.Fatal(err)
			}
			if err := m.SetUnclean(part); err != nil {
				t.Fatal(err)
			}
			replays := func(res Result) bool {
				return slices.ContainsFunc(res.Effects, func(e system.Effect) bool { return e.Action == "replay_journal" && e.Target == part })
			}
			if res, err := EnsurePoolMount.Call(ctx, c, in, CallOptions{Check: true}); err != nil || !replays(res) || m.MountWrites(part) != 0 {
				t.Fatalf("preview of an unclean one = %+v, %v", res, err)
			}
			if res, err := EnsurePoolMount.Call(ctx, c, in, CallOptions{}); err != nil || !replays(res) {
				t.Fatalf("mount of an unclean one = %+v, %v", res, err)
			}
			if n := m.MountWrites(part); n != 1 {
				t.Errorf("its journal was replayed %d times", n)
			}
			if unclean, err := b.Mounts.Unclean(ctx, part, fstype); err != nil || unclean {
				t.Errorf("after its journal was replayed: unclean = %v, %v", unclean, err)
			}
			mounts, err := b.Mounts.List(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var at []string
			for _, mt := range mounts {
				if mt.Source == "/dev/sdc1" {
					at = append(at, mt.Target)
				}
			}
			if !slices.Equal(at, []string{"/mnt/racksail/array.disk1"}) {
				t.Errorf("it is mounted at %v", at)
			}
			// Writable, it mounts the usual way, and back again cleanly.
			in.ReadOnly = false
			if res, err := EnsurePoolMount.Call(ctx, c, in, CallOptions{}); err != nil || !res.Changed || m.MountWrites(part) != 2 {
				t.Fatalf("writable = %+v, %v, %d writes", res, err, m.MountWrites(part))
			}
			in.ReadOnly = true
			if res, err := EnsurePoolMount.Call(ctx, c, in, CallOptions{}); err != nil || !res.Changed || m.MountWrites(part) != 2 {
				t.Fatalf("read-only again = %+v, %v, %d writes", res, err, m.MountWrites(part))
			}
		})
	}
}

// The changes left in the journal of a disk that may not be written to can't
// be made, and without them files are missing: it isn't mounted as if all
// were well.
func TestUncleanDiskThatMayNotBeWrittenTo(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	if err := m.AddDisk(system.Disk{Name: "sdc", Model: "SIM HDD", Serial: "E0001", SizeBytes: 8e12,
		Partitions: []system.Partition{{Number: 1, SizeBytes: 8e12 - 32768, FSType: "xfs", UUID: "4c1f0e2a-0000-4000-8000-000000000001"}}}); err != nil {
		t.Fatal(err)
	}
	key := []byte("correct horse battery staple")
	if err := m.EncryptDevice("/dev/sdc1", key); err != nil {
		t.Fatal(err)
	}
	install(t, c, "cryptsetup-bin", "xfsprogs")
	if _, err := OpenEncryptedDisk.Call(ctx, c, EncryptedDiskInput{
		Device: "/dev/disk/by-id/ata-SIM_HDD_E0001-part1", Name: "racksail-array-disk1", Key: key, ReadOnly: true, Mount: "/mnt/racksail/array.disk1",
	}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	volume := system.CryptByID("racksail-array-disk1")
	if err := m.SetUnclean(volume); err != nil {
		t.Fatal(err)
	}
	in := PoolMountInput{Name: "array.disk1", Description: "Disk disk1 of the Racksail pool array", Source: volume, FSType: "xfs", ReadOnly: true}
	if _, err := EnsurePoolMount.Call(ctx, c, in, CallOptions{}); !ErrUncleanDisk.Is(err) {
		t.Fatalf("mounting it = %v", err)
	}
	if mounts, _ := m.Backend().Mounts.List(ctx); slices.ContainsFunc(mounts, func(mt system.Mount) bool { return strings.HasPrefix(mt.Target, "/mnt/racksail/") }) {
		t.Errorf("it is mounted all the same: %+v", mounts)
	}
}

func TestEncryptedDiskOperations(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	disk := system.Disk{Name: "sdc", Model: "SIM HDD", Serial: "E0001", SizeBytes: 8e12,
		Partitions: []system.Partition{{Number: 1, SizeBytes: 8e12 - 32768, FSType: "xfs", UUID: "4c1f0e2a-0000-4000-8000-000000000001"}}}
	if err := m.AddDisk(disk); err != nil {
		t.Fatal(err)
	}
	key := []byte("correct horse battery staple")
	if err := m.EncryptDevice("/dev/sdc1", key); err != nil {
		t.Fatal(err)
	}
	part := "/dev/disk/by-id/ata-SIM_HDD_E0001-part1"
	open := EncryptedDiskInput{Device: part, Name: "racksail-array-disk1", Key: key, ReadOnly: true, Mount: "/mnt/racksail/array.disk1"}
	// The preview works before cryptsetup is installed; opening doesn't.
	if res, err := OpenEncryptedDisk.Call(ctx, c, open, CallOptions{Check: true}); err != nil || !res.Changed {
		t.Fatalf("preview = %+v, %v", res, err)
	}
	if _, err := OpenEncryptedDisk.Call(ctx, c, open, CallOptions{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("without cryptsetup: %v", err)
	}
	install(t, c, "cryptsetup-bin", "xfsprogs")
	wrong := open
	wrong.Key = []byte("wrong")
	if _, err := OpenEncryptedDisk.Call(ctx, c, wrong, CallOptions{Check: true}); !errors.Is(err, ErrConflict) {
		t.Fatalf("a wrong key in the preview: %v", err)
	}
	if res, err := OpenEncryptedDisk.Call(ctx, c, open, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("open = %+v, %v", res, err)
	}
	if res, err := OpenEncryptedDisk.Call(ctx, c, open, CallOptions{}); err != nil || res.Changed {
		t.Fatalf("open again = %+v, %v", res, err)
	}
	mount := PoolMountInput{Name: "array.disk1", Description: "Disk disk1 of the Racksail pool array", Source: system.CryptByID("racksail-array-disk1"), FSType: "xfs", ReadOnly: true}
	if _, err := EnsurePoolMount.Call(ctx, c, mount, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	// Opened read-write, it is unmounted first and mounted again after.
	open.ReadOnly, mount.ReadOnly = false, false
	if _, err := OpenEncryptedDisk.Call(ctx, c, open, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsurePoolMount.Call(ctx, c, mount, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	list, _ := m.Backend().Crypt.Containers(ctx)
	if len(list) != 1 || list[0].ReadOnly {
		t.Fatalf("containers = %+v", list)
	}
	if err := m.Backend().Files.WriteFile(ctx, "/mnt/racksail/array.disk1/new", []byte("x"), 0o644, system.Owner{}); err != nil {
		t.Fatalf("the volume isn't writable: %v", err)
	}
	// The partition is in use, and the volume is closed only once nothing
	// uses it.
	if _, err := EnsureEncrypted.Call(ctx, c, EncryptDiskInput{Device: part, Key: []byte("another key")}, CallOptions{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("encrypted a container another key opens: %v", err)
	}
	if _, err := CloseEncryptedDisk.Call(ctx, c, CryptNameInput{Name: "racksail-array-disk1"}, CallOptions{}); err == nil {
		t.Fatal("closed a mounted volume")
	}
	if _, err := RemovePoolMount.Call(ctx, c, MountNameInput{Name: "array.disk1"}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if res, err := CloseEncryptedDisk.Call(ctx, c, CryptNameInput{Name: "racksail-array-disk1"}, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("close = %+v, %v", res, err)
	}
	// A disk joining an encrypted pool is encrypted with its key, once.
	enc := EncryptDiskInput{Device: diskB, Key: key}
	if res, err := EnsureEncrypted.Call(ctx, c, enc, CallOptions{}); err != nil || !res.Changed || !res.Effects[len(res.Effects)-1].Destructive {
		t.Fatalf("encrypt = %+v, %v", res, err)
	}
	if res, err := EnsureEncrypted.Call(ctx, c, enc, CallOptions{}); err != nil || res.Changed {
		t.Fatalf("encrypt again = %+v, %v", res, err)
	}
	for _, bad := range []EncryptedDiskInput{
		{Device: part, Name: "cryptdata", Key: key},
		{Device: "/dev/sdc1", Name: "racksail-a", Key: key},
		{Device: part, Name: "racksail-a"},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%+v is valid", bad.Name)
		}
	}
}

// Apps, SFTP logins and VMs have the folders of a pool they use mounted again
// for themselves, from its disks. The pool is where it belongs all the same,
// and gets back there when it was unmounted meanwhile. Its disks aren't free
// for anything else until nothing has them mounted.
func TestAPoolInUseStaysWhereItIs(t *testing.T) {
	ctx := t.Context()
	const tank, uuid, opened = system.DataDisksDir + "/tank", "3f2b8c6e:9d1a4b7c:5e6f7a8b:9c0d1e2f", "racksail-tank-disk1"
	unit := system.UnitNameForPath(tank) + ".mount"
	key := []byte("correct horse battery staple")
	for kind, tc := range map[string]struct {
		source, fsType string
		lay            func(t *testing.T, c *Local)
		// free does something that only works with a disk nothing uses.
		free func(c Client) error
	}{
		"disks": {diskA, "btrfs", func(t *testing.T, c *Local) {
			must(t, EnsureFilesystem, c, FilesystemInput{Devices: []string{diskA, diskB}, Type: "btrfs", Label: "rstank", Profiles: system.BtrfsProfiles{Data: "raid1", Metadata: "raid1"}})
		}, func(c Client) error {
			_, err := WipeDevice.Call(ctx, c, DeviceInput{Device: diskA}, CallOptions{})
			return err
		}},
		"array": {system.MDByID(uuid), "xfs", func(t *testing.T, c *Local) {
			install(t, c, "mdadm")
			must(t, CreateArray, c, CreateArrayInput{Array: system.MDCreate{Name: "tank", UUID: uuid, Level: "raid1", Devices: []string{diskA, diskB}}})
			must(t, EnsureFilesystem, c, FilesystemInput{Devices: []string{system.MDByID(uuid)}, Type: "xfs", Label: "rstank"})
		}, func(c Client) error {
			_, err := StopArray.Call(ctx, c, ArrayNameInput{Name: "tank"}, CallOptions{})
			return err
		}},
		"encrypted": {system.CryptByID(opened), "xfs", func(t *testing.T, c *Local) {
			install(t, c, "cryptsetup-bin")
			must(t, EnsureEncrypted, c, EncryptDiskInput{Device: diskA, Key: key})
			must(t, OpenEncryptedDisk, c, EncryptedDiskInput{Device: diskA, Name: opened, Key: key})
			must(t, EnsureFilesystem, c, FilesystemInput{Devices: []string{system.CryptByID(opened)}, Type: "xfs", Label: "rstank"})
		}, func(c Client) error {
			_, err := CloseEncryptedDisk.Call(ctx, c, CryptNameInput{Name: opened}, CallOptions{})
			return err
		}},
	} {
		t.Run(kind, func(t *testing.T) {
			m, c := newLocal(t)
			b := m.Backend()
			tc.lay(t, c)
			mount := PoolMountInput{Name: "tank", Description: "Racksail pool tank", Source: tc.source, FSType: tc.fsType}
			must(t, EnsurePoolMount, c, mount)
			mkdirs(t, b.Files, tank+"/films")
			if err := b.Pins.Pin(ctx, tank, "films", system.PinsDir+"/docker/plex/0", true); err != nil {
				t.Fatal(err)
			}
			if res, err := EnsurePoolMount.Call(ctx, c, mount, CallOptions{}); err != nil || res.Changed {
				t.Errorf("mounting it again while an app uses it = %+v, %v", res, err)
			}
			other := mount
			other.Name = "other"
			if _, err := EnsurePoolMount.Call(ctx, c, other, CallOptions{}); err == nil || !strings.Contains(err.Error(), "mounted at "+tank) {
				t.Errorf("mounting it at a second place: %v", err)
			}
			if err := b.Units.Stop(ctx, unit); err != nil {
				t.Fatal(err)
			}
			if err := tc.free(c); err == nil {
				t.Error("a disk an app still uses was free for something else")
			}
			if res, err := EnsurePoolMount.Call(ctx, c, mount, CallOptions{}); err != nil || !res.Changed {
				t.Errorf("mounting it where it was = %+v, %v", res, err)
			}
			if err := errors.Join(b.Pins.Unpin(ctx, system.PinsDir+"/docker/plex/0"), b.Units.Stop(ctx, unit)); err != nil {
				t.Fatal(err)
			}
			if err := tc.free(c); err != nil {
				t.Errorf("nothing uses it any more: %v", err)
			}
		})
	}
}

// Whoever shows folders of a pool elsewhere, as with a bind mount, takes
// nothing from it. One that isn't where it belongs and is somewhere else is
// someone else's.
func TestMountedElsewhere(t *testing.T) {
	const tank, pin, login, vms, films = "/mnt/racksail/tank", "/run/racksail-pins/docker/plex/0", "/run/racksail-sftp/acme-anna/acme", "/var/lib/incus/storage-pools/tank", "/srv/films"
	for _, tc := range []struct {
		at           []string
		target, want string
	}{
		{nil, tank, ""},
		{nil, "", ""},
		{[]string{tank}, tank, ""},
		{[]string{tank}, "", tank},
		{[]string{films}, tank, films},
		{[]string{films, pin, tank}, tank, ""},
		{[]string{pin, login, vms}, tank, ""},
		{[]string{pin, login, films}, tank, films},
		{[]string{pin}, "", pin},
		{[]string{system.PinsDir}, tank, system.PinsDir},
	} {
		if got := mountedElsewhere(tc.at, tc.target); got != tc.want {
			t.Errorf("mounted at %q and wanted at %q, it is in the way at %q, not %q", tc.at, tc.target, got, tc.want)
		}
	}
}

// A server that was set up anew finds its Btrfs pool on the disks it was
// given, but not the tools for it, which came with whoever formatted them.
func TestABtrfsPoolBringsItsTools(t *testing.T) {
	ctx := t.Context()
	m := sim.New(sim.Options{Hostname: "agent-test", Ext4: true})
	b := m.Backend()
	c := NewLocal(b, nil)
	must(t, EnsureFilesystem, c, FilesystemInput{Devices: []string{diskA}, Type: "btrfs", Label: "rstank"})
	if err := b.Packages.Remove(ctx, false, "btrfs-progs"); err != nil {
		t.Fatal(err)
	}
	mount := PoolMountInput{Name: "tank", Description: "Racksail pool tank", Source: diskA, FSType: "btrfs"}
	preview, err := EnsurePoolMount.Call(ctx, c, mount, CallOptions{Check: true})
	if err != nil || !slices.ContainsFunc(preview.Effects, func(e system.Effect) bool { return e.Type == system.EffectPackage && e.Target == "btrfs-progs" }) {
		t.Errorf("the preview = %+v, %v", preview, err)
	}
	if _, err := b.Btrfs.Usage(ctx, "/"); err == nil {
		t.Error("the preview installed the tools")
	}
	must(t, EnsurePoolMount, c, mount)
	if _, err := b.Btrfs.Usage(ctx, system.DataDisksDir+"/tank"); err != nil {
		t.Errorf("the pool can't be looked at: %v", err)
	}
	if res, err := EnsurePoolMount.Call(ctx, c, mount, CallOptions{}); err != nil || res.Changed {
		t.Errorf("mounting it again = %+v, %v", res, err)
	}
}

// ReadPool says which of the directories caches a parity pool no longer
// uses kept its files in still hold any: a file or a link anywhere below
// counts, the directories the mover leaves don't, and one that isn't there
// holds nothing.
// unreadableDir is a filesystem where reading one directory fails, as on
// a failing disk.
type unreadableDir struct {
	system.Files
	dir string
}

func (u unreadableDir) ReadDir(ctx context.Context, p string) ([]system.FileInfo, error) {
	if p == u.dir {
		return nil, fmt.Errorf("reading %s: input/output error", p)
	}
	return u.Files.ReadDir(ctx, p)
}

// A cache that holds only the directories its moved files left holds
// nothing, while one with a directory that can't be read counts as
// holding files and says why, so the pool keeps it and its owner is told
// rather than it draining unseen forever.
func TestHoldsFilesTellsWhatItCouldntRead(t *testing.T) {
	ctx := context.Background()
	m, _ := newLocal(t)
	files := m.Backend().Files
	cache := "/mnt/racksail/fast/.cache/media"
	for _, d := range []string{"/mnt/racksail/fast", "/mnt/racksail/fast/.cache", cache, cache + "/a", cache + "/a/b", cache + "/c"} {
		if err := files.Mkdir(ctx, d, 0o755, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	if held, err := holdsFiles(ctx, files, cache); held || err != nil {
		t.Errorf("a cache of empty directories: held %v, %v", held, err)
	}
	if held, err := holdsFiles(ctx, unreadableDir{files, cache + "/a"}, cache); !held || err == nil {
		t.Errorf("a cache with a directory that can't be read: held %v, %v", held, err)
	}
	if held, err := holdsFiles(ctx, unreadableDir{files, cache}, cache); !held || err == nil {
		t.Errorf("a cache that can't be read: held %v, %v", held, err)
	}
	if held, err := holdsFiles(ctx, files, "/mnt/racksail/quick/.cache/media"); held || err != nil {
		t.Errorf("a cache that isn't there: held %v, %v", held, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if held, err := holdsFiles(cancelled, files, cache); !held || err == nil {
		t.Errorf("a look that was cancelled: held %v, %v", held, err)
	}
}

// The mover goes through the caches a pool no longer uses before the one
// it uses, and removes the directories their moved files leave, but only
// in where a cache keeps that pool's files.
func TestTheMoverEmptiesRetiredCachesFirst(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	install(t, c, "rsync")
	in := MoverInput{
		Pool: "media", From: "/mnt/racksail/quick/.cache/media", Retired: []string{"/mnt/racksail/fast/.cache/media"},
		To: "/mnt/racksail/media.array", Schedule: system.Schedule{Every: "daily"},
	}
	if _, err := EnsureMover.Call(ctx, c, in, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	unit, err := m.Backend().Units.ReadUnit(ctx, system.MoverUnitName("media", "service"))
	if err != nil {
		t.Fatal(err)
	}
	var runs []string
	for _, line := range strings.Split(string(unit), "\n") {
		if run, ok := strings.CutPrefix(line, "ExecStart="); ok {
			runs = append(runs, run)
		}
	}
	if len(runs) != 3 || !strings.HasSuffix(runs[0], " -- /mnt/racksail/fast/.cache/media/ /mnt/racksail/media.array/") ||
		runs[1] != "/usr/bin/find /mnt/racksail/fast/.cache/media -xdev -mindepth 1 -type d -empty -delete" ||
		!strings.HasSuffix(runs[2], " -- /mnt/racksail/quick/.cache/media/ /mnt/racksail/media.array/") {
		t.Fatalf("the mover runs %q", runs)
	}
	without := in
	without.From = ""
	if err := without.Validate(); err != nil {
		t.Errorf("a mover of a pool that uses no cache: %v", err)
	}
	for name, dir := range map[string]string{
		"another pool's cache": "/mnt/racksail/fast/.cache/photos",
		"a whole pool":         "/mnt/racksail/fast",
		"a folder of a pool":   "/mnt/racksail/fast/films",
		"the pool's own disks": "/mnt/racksail/media/.cache/media",
		"the cache it uses":    in.From,
	} {
		bad := in
		bad.Retired = []string{dir}
		if err := bad.Validate(); err == nil {
			t.Errorf("a mover took %s, %s, as a cache the pool no longer uses", name, dir)
		}
	}
}

func TestReadPoolFindsWhatCachesHold(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	files := m.Backend().Files
	mkdirs := func(dirs ...string) {
		t.Helper()
		for _, d := range dirs {
			if err := files.Mkdir(ctx, d, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
				t.Fatal(err)
			}
		}
	}
	for _, pool := range []string{"fast", "quick", "linked", "slow"} {
		mkdirs("/mnt/racksail/"+pool, "/mnt/racksail/"+pool+"/.cache")
	}
	mkdirs("/mnt/racksail/fast/.cache/media", "/mnt/racksail/fast/.cache/media/films", "/mnt/racksail/fast/.cache/media/films/old")
	mkdirs("/mnt/racksail/quick/.cache/media", "/mnt/racksail/quick/.cache/media/films", "/mnt/racksail/quick/.cache/media/films/new")
	if err := files.WriteFile(ctx, "/mnt/racksail/quick/.cache/media/films/new/a.mkv", []byte("frames"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	mkdirs("/mnt/racksail/linked/.cache/media")
	if err := files.Symlink(ctx, "/etc/hostname", "/mnt/racksail/linked/.cache/media/name"); err != nil {
		t.Fatal(err)
	}
	caches := []string{"/mnt/racksail/fast/.cache/media", "/mnt/racksail/linked/.cache/media", "/mnt/racksail/quick/.cache/media", "/mnt/racksail/slow/.cache/media"}
	st, err := ReadPool.Call(ctx, c, ReadPoolInput{Name: "media", Type: system.PoolParity, Caches: caches}, CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"/mnt/racksail/linked/.cache/media", "/mnt/racksail/quick/.cache/media"}; !slices.Equal(st.Cached, want) || len(st.Unread) > 0 {
		t.Fatalf("cached = %v, not %v; unread %v", st.Cached, want, st.Unread)
	}
	for _, dir := range []string{
		"/mnt/racksail/fast/.cache/other", "/mnt/racksail/media/.cache/media", "/mnt/racksail/fast/cache/media",
		"/mnt/racksail/fast/.cache/media/films", "/mnt/racksail/fast/.cache/../.cache/media", "/etc/.cache/media", "mnt/racksail/fast/.cache/media",
		"/mnt/racksail/Fast/.cache/media",
	} {
		if _, err := ReadPool.Call(ctx, c, ReadPoolInput{Name: "media", Type: system.PoolParity, Caches: []string{dir}}, CallOptions{}); err == nil {
			t.Errorf("ReadPool looked through %s", dir)
		}
	}
}

// A disk being rebuilt from parity holds the pool's syncs until its rebuild
// came to its end: a sync before would give up the parity of the files not
// rebuilt yet. A rebuild told to stop, as the server shuts down, ends as if
// it had rebuilt all, so only how its service ended tells it apart.
func TestParityRebuildHoldsSyncs(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	files := m.Backend().Files
	mountParityDisks(t, c)
	install(t, c, "snapraid")
	parity := ParityInput{
		Pool: "media", Parity: []string{"/mnt/racksail/media.parity1/snapraid.parity"},
		Content: []string{"/mnt/racksail/media.disk1/.snapraid.content", "/mnt/racksail/media.parity1/.snapraid.content"},
		Data:    []system.SnapraidData{{Name: "disk1", Dir: "/mnt/racksail/media.disk1"}},
		Sync:    system.Schedule{Every: "daily"}, Scrub: system.Schedule{Every: "weekly"}, ScrubPct: 8, ScrubAge: 10,
	}
	if _, err := EnsureParity.Call(ctx, c, parity, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	fixEnds := system.SnapraidStopped
	var ran []string
	m.SetProgram("/usr/bin/racksail", func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		ran = append(ran, strings.Join(cmd.Args, " "))
		if slices.Contains(cmd.Args, "fix") {
			return system.Output{ExitCode: fixEnds}, nil
		}
		return system.Output{}, nil
	})
	sim.RegisterTransient("racksail-snapraid-media-status-", func(context.Context, *sim.Machine, sim.TransientUnit) (system.Output, error) {
		return system.Output{Stdout: []byte("No sync is in progress.\nNo error detected.\n")}, nil
	})
	t.Cleanup(func() { sim.RegisterTransient("racksail-snapraid-media-status-", nil) })
	held := func() string {
		t.Helper()
		data, err := files.ReadFile(ctx, system.SnapraidRebuildPath("media"), 4096)
		if errors.Is(err, system.ErrNotFound) {
			return ""
		}
		if err != nil {
			t.Fatal(err)
		}
		var names string
		for _, name := range system.SnapraidHeld(system.ParseSnapraidRebuild(data)) {
			names += name + "\n"
		}
		return names
	}
	rebuilt := PoolRunInput{Pool: "media", Run: "sync", Parity: true, Rebuilt: "disk1"}

	// A preview holds nothing.
	if res, err := HoldForRebuild.Call(ctx, c, RebuildInput{Pool: "media", Disk: "disk1"}, CallOptions{Check: true}); err != nil || !res.Changed || held() != "" {
		t.Fatalf("a preview of the hold = %+v, %v, holding %q", res, err, held())
	}
	if _, err := HoldForRebuild.Call(ctx, c, RebuildInput{Pool: "media", Disk: "disk1"}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := StartPoolTask.Call(ctx, c, PoolTaskInput{Pool: "media", Task: "fix", Disk: "disk1"}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if held() != "disk1\n" || len(ran) != 1 || ran[0] != "parity-run --lock media -- fix -d disk1" {
		t.Fatalf("the rebuild ran %q, holding %q", ran, held())
	}
	if st, _ := m.Backend().Units.Status(ctx, system.PoolTaskUnit("media", "fix", "disk1")); st.Failed() || st.ExitStatus != system.SnapraidStopped {
		t.Fatalf("the rebuild told to stop is %s, ending with %d", st.ActiveState, st.ExitStatus)
	}
	if r, err := ParityStatus.Call(ctx, c, PoolNameInput{Pool: "media"}, CallOptions{}); err != nil || !slices.Equal(r.Rebuilding, []string{"disk1"}) {
		t.Fatalf("status = %+v, %v", r, err)
	}
	if _, err := StartPoolRun.Call(ctx, c, rebuilt, CallOptions{}); !errors.Is(err, ErrConflict) || held() != "disk1\n" {
		t.Errorf("the sync after a rebuild told to stop: %v, holding %q", err, held())
	}

	// One that came to its end lifts the hold, though SnapRAID couldn't give
	// back all, and the sync after it starts.
	fixEnds = system.SnapraidPartial
	if _, err := StartPoolTask.Call(ctx, c, PoolTaskInput{Pool: "media", Task: "fix", Disk: "disk1"}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if res, err := StartPoolRun.Call(ctx, c, rebuilt, CallOptions{}); err != nil || !res.Changed || held() != "" {
		t.Fatalf("the sync after the rebuild = %+v, %v, holding %q", res, err, held())
	}
	if ran[len(ran)-1] != "parity-run --lock media -- sync" {
		t.Errorf("ran %q", ran)
	}
	if _, err := StartPoolRun.Call(ctx, c, rebuilt, CallOptions{}); err != nil {
		t.Errorf("a sync after a rebuild whose hold is lifted already: %v", err)
	}

	// The rebuild of the disk before it doesn't lift the hold of one put
	// in its place since.
	if _, err := HoldForRebuild.Call(ctx, c, RebuildInput{Pool: "media", Disk: "disk1"}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := StartPoolRun.Call(ctx, c, rebuilt, CallOptions{}); !errors.Is(err, ErrConflict) || held() != "disk1\n" {
		t.Errorf("the sync after a hold no rebuild followed: %v, holding %q", err, held())
	}

	// One that failed holds the syncs still.
	fixEnds = 1
	if _, err := StartPoolTask.Call(ctx, c, PoolTaskInput{Pool: "media", Task: "fix", Disk: "disk1"}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if held() != "disk1\n" {
		t.Fatalf("holding %q", held())
	}
	if _, err := StartPoolRun.Call(ctx, c, rebuilt, CallOptions{}); !errors.Is(err, ErrConflict) {
		t.Errorf("the sync after a rebuild that failed: %v", err)
	}
	// A parity level the pool gives up isn't built any more.
	if res, err := HoldForRebuild.Call(ctx, c, RebuildInput{Pool: "media", Disk: "2-parity"}, CallOptions{}); err != nil || !res.Changed || held() != "2-parity\ndisk1\n" {
		t.Fatalf("hold = %+v, %v, holding %q", res, err, held())
	}
	if res, err := HoldForRebuild.Call(ctx, c, RebuildInput{Pool: "media", Disk: "2-parity"}, CallOptions{}); err != nil || res.Changed {
		t.Errorf("holding again = %+v, %v", res, err)
	}
	if res, err := ForgetRebuild.Call(ctx, c, RebuildInput{Pool: "media", Disk: "2-parity"}, CallOptions{}); err != nil || !res.Changed || held() != "disk1\n" {
		t.Errorf("letting go = %+v, %v, holding %q", res, err, held())
	}
	for _, in := range []RebuildInput{{Pool: "media", Disk: "../x"}, {Pool: "media", Disk: "7-parity"}, {Pool: "Media", Disk: "disk1"}} {
		if _, err := HoldForRebuild.Call(ctx, c, in, CallOptions{}); err == nil {
			t.Errorf("held %+v", in)
		}
	}
	// Without parity, no disk is rebuilt from it.
	if res, err := RemoveParity.Call(ctx, c, PoolNameInput{Pool: "media"}, CallOptions{}); err != nil || !res.Changed || held() != "" {
		t.Errorf("removing the parity = %+v, %v, holding %q", res, err, held())
	}
}
