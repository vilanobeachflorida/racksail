package backups

import (
	"path"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// btrfsPool adds a disk with a Btrfs filesystem, as a pool on it is mounted,
// with folders that lie directly on it.
func (te *testEnv) btrfsPool(t *testing.T, name, at string, folders map[string]map[string]string) {
	t.Helper()
	if err := te.Machine.AddDisk(system.Disk{Name: name, Model: "SIM DISK", Serial: "S-" + name, SizeBytes: 1 << 40}); err != nil {
		t.Fatal(err)
	}
	b := te.Machine.Backend()
	if err := b.Disks.Format(ctx, system.FormatSpec{Type: "btrfs", Devices: []string{"/dev/" + name}, Profiles: system.BtrfsProfiles{Data: "single", Metadata: "dup"}}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{system.DataDisksDir, at} {
		if !te.exists(dir) {
			if err := b.Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := b.Mounts.Mount(ctx, system.Mount{Source: "/dev/" + name, Target: at, FSType: "btrfs"}); err != nil {
		t.Fatal(err)
	}
	for folder, files := range folders {
		te.write(t, at+"/"+folder, files)
	}
}

// snapshotsOn are the snapshots a pool has.
func (te *testEnv) snapshotsOn(t *testing.T, pool string) []string {
	t.Helper()
	svs, err := te.Machine.Backend().Btrfs.Subvolumes(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, sv := range svs {
		if strings.HasPrefix(sv.Path, pool+"/.snapshots/") {
			out = append(out, sv.Path)
		}
	}
	return out
}

// The folders of a pool taken over from another server lie directly on its
// disk, in no subvolume of their own. They are backed up from a snapshot like
// all others, to a destination on the same disk too, a schedule's snapshots
// hold them, and what a restore replaces can be put back.
func TestFoldersThatLieDirectlyOnAPool(t *testing.T) {
	const pool, photos, music = "/mnt/racksail/tank", "/mnt/racksail/tank/photos", "/mnt/racksail/tank/music"
	te := newEnv(t)
	te.key(t)
	te.btrfsPool(t, "sdx", pool, map[string]map[string]string{"photos": {"beach.jpg": "sand", "2019/snow.jpg": "snow"}, "music": {"song.flac": "la"}})
	te.subvolumes(t, map[string]string{pool + "/vol_01/disk.img": "a disk"})
	dest := te.destinationAt(t, "tank", pool+"/backups")
	pol := te.policy(t, PolicySpec{Name: "photos", Target: Target{Paths: []string{photos, pool + "/vol_01"}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	rec := te.run(t, pol)
	if rec.Outcome != OutcomeSucceeded || rec.Destinations[0].Files != 3 {
		t.Fatalf("the backup = %+v", rec)
	}
	lines, err := te.Services.Jobs.LogsAfter(ctx, rec.Job, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		if l.Message == "Reading files as they are, not from a snapshot" {
			t.Errorf("the backup read %v as it is", l.Attrs["in"])
		}
	}
	if left := te.snapshotsOn(t, pool); len(left) > 0 {
		t.Errorf("the backup left the snapshots %v", left)
	}

	id := store.NewID(Schedule.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Snapshot hourly", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Schedule.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ScheduleSpec{Name: "hourly", Target: Target{Paths: []string{photos}}, Keep: Retention{Last: 2}}),
	}}})
	te.actionJob(t, Schedule.Name(), "snapshot", id)
	points := te.points(t, PointFilter{Source: SourceSnapshot, Origin: id})
	if len(points) != 1 || len(points[0].Mounts) != 1 || points[0].Mounts[0].Source != pool {
		t.Fatalf("the schedule's snapshots = %+v", points)
	}
	statusOf(t, te, Schedule, id, "the schedule's snapshot in its status", func(st ScheduleStatus) bool {
		return st.Snapshots == 1 && len(st.Unprotected) == 0
	})

	backup := te.points(t, PointFilter{Source: SourceBackup})[0]
	for what, point := range map[string]string{"the snapshot": points[0].ID, "the backup": backup.ID} {
		te.write(t, photos, map[string]string{"beach.jpg": "a lake", "new.jpg": "new"})
		te.write(t, music, map[string]string{"song.flac": "la la"})
		r := te.restore(t, store.ServerScope(), RestoreSpec{Point: point, Paths: []string{photos}, Replace: true}, nil)
		if r.Status.State != StateDone || te.read(t, photos+"/beach.jpg") != "sand" || te.read(t, photos+"/new.jpg") != "new" {
			t.Fatalf("restoring from %s = %+v, the beach is %q", what, r.Status, te.read(t, photos+"/beach.jpg"))
		}
		if got := te.read(t, music+"/song.flac"); got != "la la" {
			t.Errorf("restoring one folder from %s made another's song %q", what, got)
		}
		// What it replaced is in a snapshot of its own, which gives it back.
		before, err := te.m.pointOf(ctx, te.Services, te.Store, r.Status.Snapshot)
		if err != nil || len(before.Mounts) != 1 || before.Mounts[0].Source != pool {
			t.Fatalf("the snapshot before restoring from %s = %+v, %v", what, before, err)
		}
		r = te.restore(t, store.ServerScope(), RestoreSpec{Point: before.ID, Paths: []string{photos}, Replace: true}, nil)
		if r.Status.State != StateDone || te.read(t, photos+"/beach.jpg") != "a lake" {
			t.Errorf("putting back what %s replaced = %+v, the beach is %q", what, r.Status, te.read(t, photos+"/beach.jpg"))
		}
	}
	// All of the disk comes back too, and leaves the snapshots there alone.
	had := te.snapshotsOn(t, pool)
	id = store.NewID(Schedule.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Snapshot everything", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Schedule.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ScheduleSpec{Name: "everything", Target: Target{Paths: []string{pool}}, Keep: Retention{Last: 2}}),
	}}})
	te.actionJob(t, Schedule.Name(), "snapshot", id)
	points = te.points(t, PointFilter{Source: SourceSnapshot, Origin: id})
	if len(points) != 1 || len(points[0].Mounts) != 2 {
		t.Fatalf("the snapshots of all of the disk = %+v", points)
	}
	te.write(t, photos, map[string]string{"beach.jpg": "a pond"})
	te.write(t, pool+"/vol_01", map[string]string{"disk.img": "broken"})
	r := te.restore(t, store.ServerScope(), RestoreSpec{Point: points[0].ID, Paths: []string{pool}, Replace: true, NoSnapshot: true}, nil)
	if r.Status.State != StateDone || te.read(t, photos+"/beach.jpg") != "a lake" || te.read(t, pool+"/vol_01/disk.img") != "a disk" {
		t.Errorf("restoring all of the disk = %+v", r.Status)
	}
	for _, p := range had {
		if !te.exists(p) || len(te.names(t, p)) == 0 {
			t.Errorf("restoring all of the disk took the snapshot %s", path.Base(path.Dir(p)))
		}
	}
}
