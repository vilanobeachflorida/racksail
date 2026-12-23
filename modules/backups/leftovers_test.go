package backups

import (
	"path"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// What work that was cut off left behind goes: a backup's snapshots once it
// ended, what else is only there while work goes on once no work can be at it
// any more, and the snapshots of restore points that nothing lists after a
// month. What is listed stays, and so does what isn't the module's or came
// with a disk from another server.
func TestWhatCutOffWorkLeftIsDeleted(t *testing.T) {
	te := newEnv(t)
	te.TurnOn(t, "cluster")
	te.advance(time.Since(te.clock()))
	const media = "/srv/racksail/media"
	te.write(t, media, map[string]string{"list.txt": "all of it"})
	other, there := te.standby(t, "second")
	writeOn(t, there, media, map[string]string{"list.txt": "there too"})

	snapshotOn := func(client agent.Client, label, p string) string {
		t.Helper()
		res, err := agent.SnapshotPaths.Call(ctx, client, agent.SnapshotPathsInput{Paths: []string{p}, Label: label}, agent.CallOptions{})
		if err != nil || len(res.Snapshots) == 0 {
			t.Fatalf("the snapshot %s = %+v, %v", label, res, err)
		}
		return res.Snapshots[0].Path
	}
	snapshot := func(label, p string) string { t.Helper(); return snapshotOn(te.Agent, label, p) }
	run := func(outcome string) string {
		t.Helper()
		id := store.NewID(prefixRun)
		if err := te.m.records().PutRun(ctx, RunRecord{ID: id, Policy: store.NewID(Policy.Info().Prefix), Frequency: FrequencyDaily, Started: te.clock(), Outcome: outcome}); err != nil {
			t.Fatal(err)
		}
		return labelRun + idPart(id) + "_server"
	}
	sch, rp := store.NewID(Schedule.Info().Prefix), store.NewID(Replication.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Snapshot hourly", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Schedule.Name(), ID: sch, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ScheduleSpec{Name: "hourly", Target: Target{Paths: []string{media}}, Keep: Retention{Last: 2}}),
	}}})
	te.actionJob(t, Schedule.Name(), "snapshot", sch)
	points := te.points(t, PointFilter{Source: SourceSnapshot, Origin: sch})
	if len(points) != 1 || len(points[0].Mounts) != 1 {
		t.Fatalf("the schedule's snapshots = %+v", points)
	}
	base := snapshot(labelReplica+idPart(rp)+"_20261001t040000", media)
	if err := updateFacts(ctx, te.m.records(), rp, func(f *replicationFacts) {
		f.Subvolumes = []ReplicaState{{Source: "/srv/racksail", Copy: base}}
	}); err != nil {
		t.Fatal(err)
	}
	const asked, cut = labelRequest + "0123456789abcdef01234567", labelRequest + "76543210fedcba9876543210"
	described, err := TakeSnapshot.Call(ctx, te.Agent, TakeSnapshotInput{Label: asked, Point: PointFile{Reason: "Before the move", Paths: []string{media}}}, agent.CallOptions{})
	if err != nil || len(described.Point.Mounts) != 1 {
		t.Fatalf("the snapshot on request = %+v, %v", described, err)
	}
	ended := run(OutcomeFailed)
	restored := StagingDir + "/restore-01jd3v0w3e"
	te.write(t, restored, map[string]string{"srv/racksail/media/list.txt": "brought back"})
	te.write(t, StagingDir+"/01jd3v0w3f", map[string]string{"dumps/shop.sql": "of an account"})
	te.write(t, pointDir(cut), map[string]string{"dumps/shop.sql": "half of it"})
	const disk = "/mnt/racksail/films"
	te.addDisk(t, "sdx", "xfs", disk, 1<<40)
	beside := disk + "/" + system.RestoreDir
	for _, dir := range []string{beside, beside + "/" + path.Base(restored)} {
		if err := te.Machine.Backend().Files.Mkdir(ctx, dir, 0o700, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	te.write(t, beside+"/"+path.Base(restored), map[string]string{"mnt/racksail/films/media/film.mkv": "brought back"})
	aside := keptAside(restored)
	if err := ensureDir(ctx, te.Machine.Backend().Files.Beneath("/"), aside, 0o700); err != nil {
		t.Fatal(err)
	}

	const always = 1000 * 24 * time.Hour
	things := []struct {
		what, path string
		// kept is how long it is there.
		kept time.Duration
	}{
		{"a snapshot of a backup that ended", snapshot(ended, media), 0},
		{"the system's snapshot of a backup that ended", snapshot(ended, "/etc"), 0},
		{"a snapshot of a backup that goes on", snapshot(run(OutcomeRunning), media), leftAfter},
		{"a snapshot of a backup nothing recorded", snapshot(labelRun+"01jd3v0w3g_server", media), leftAfter},
		{"the snapshot the next copy goes from", base, always},
		{"a snapshot of a copy that was cut off", snapshot(labelReplica+idPart(rp)+"_20261002t040000", media), leftAfter},
		{"a schedule's snapshot", points[0].Mounts[0].Path, always},
		{"a schedule's snapshot nothing lists", snapshot(labelSchedule+idPart(sch)+"_202610020400", media), unlistedAfter},
		{"the snapshot of another server's schedule", snapshot(labelSchedule+"01jd3v0w3h_202610020400", media), always},
		{"a snapshot on request", described.Point.Mounts[0].Path, always},
		{"a snapshot on request nothing lists", snapshot(cut, media), unlistedAfter},
		{"a change set's snapshot", snapshot("chg_01jd3v0w3k", media), always},
		{"an update's snapshot", snapshot("packages_20261002_0400", "/etc"), always},
		{"what a restore brought back", restored, leftAfter},
		{"what a restore brought back to another disk", beside + "/" + path.Base(restored), leftAfter},
		{"where restores bring data back on that disk", beside, leftAfter},
		{"what a restore kept aside", aside, leftAfter},
		{"what was put together for a backup", StagingDir + "/01jd3v0w3f", leftAfter},
		{"the dumps of a snapshot that never came to be", pointDir(cut), leftAfter},
		{"what describes a snapshot on request", pointDir(asked), always},
	}
	elsewhere := snapshotOn(there, ended, media)
	start := te.clock()
	for _, at := range []time.Duration{0, leftAfter - time.Hour, leftAfter + time.Hour, unlistedAfter - time.Hour, unlistedAfter + time.Hour, 400 * 24 * time.Hour} {
		te.advance(start.Add(at).Sub(te.clock()))
		te.m.sweep(ctx, te.Services, te.clock())
		for _, th := range things {
			if got := te.exists(th.path); got != (at < th.kept) {
				t.Errorf("after %s, %s is there: %v (%s)", at, th.what, got, th.path)
			}
		}
	}
	if te.exists(path.Dir(things[0].path)) || te.exists(path.Dir(things[1].path)) {
		t.Error("the directories of a backup's snapshots stayed")
	}
	if _, err := te.machineOf(t, there).Backend().Files.Stat(ctx, elsewhere); err == nil {
		t.Errorf("the snapshot of a backup that ended stayed on %s", other)
	}
}
