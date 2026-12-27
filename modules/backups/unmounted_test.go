package backups

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

const (
	tank   = "/mnt/racksail/tank"
	photos = tank + "/photos"
	media  = "/srv/racksail/media"
)

// withTank is a server with a pool on a disk of its own, which holds photos,
// and media on the system disk.
func withTank(t *testing.T) *testEnv {
	t.Helper()
	te := newEnvWith(t, capabilitiestest.NewStorage())
	te.key(t)
	te.btrfsPool(t, "sdx", tank, map[string]map[string]string{"photos": {"beach.jpg": "sand"}})
	te.write(t, media, map[string]string{"list.txt": "all of it"})
	return te
}

// takeOut unmounts the disk at a directory, which leaves the directory empty,
// until back is called.
func (te *testEnv) takeOut(t *testing.T, at string) (back func()) {
	t.Helper()
	const aside = "/srv/aside"
	b := te.Machine.Backend()
	do := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	mounts, err := b.Mounts.List(ctx)
	do(err)
	i := slices.IndexFunc(mounts, func(m system.Mount) bool { return m.Target == at })
	if i < 0 {
		t.Fatalf("nothing is mounted at %s", at)
	}
	do(b.Mounts.Unmount(ctx, at))
	do(b.Files.Rename(ctx, at, aside))
	do(b.Files.Mkdir(ctx, at, 0o755, system.Owner{}))
	return func() {
		t.Helper()
		if left := te.names(t, at); len(left) > 0 {
			t.Errorf("without its disk, %s got %v", at, left)
		}
		do(b.Files.RemoveAll(ctx, at))
		do(b.Files.Rename(ctx, aside, at))
		do(b.Mounts.Mount(ctx, mounts[i]))
	}
}

// What is on a pool is away while the pool isn't mounted, and so is what is on
// a parity pool's disk while that disk isn't. The pool then still has the
// rest.
func TestWhatIsAway(t *testing.T) {
	p := pools{list: []capabilities.StoragePool{
		{Name: "tank", Mount: tank},
		{Name: "old", Mount: "/mnt/racksail/old", DiskMounts: []string{"/mnt/racksail/old.disk1"}},
		{Name: "array", Mount: "/mnt/racksail/array", DiskMounts: []string{"/mnt/racksail/array.disk1", "/mnt/racksail/array.disk2"}},
	}, mounted: map[string]bool{tank: true, "/mnt/racksail/array": true, "/mnt/racksail/array.disk1": true}}
	const (
		oldAway   = "The storage pool old isn't mounted, so what is on it can't be reached."
		disk2Away = "The disk disk2 of the storage pool array isn't mounted, so what is on it can't be reached."
	)
	for dir, want := range map[string]struct {
		all bool
		why string
	}{
		media:                             {},
		tank:                              {},
		photos:                            {},
		"/mnt/racksail/elsewhere":         {},
		"/mnt/racksail/old":               {true, oldAway},
		"/mnt/racksail/old/films":         {true, oldAway},
		"/mnt/racksail/older":             {},
		"/mnt/racksail/array":             {false, disk2Away},
		"/mnt/racksail/array/films":       {false, disk2Away},
		"/mnt/racksail/array.disk1/films": {},
		"/mnt/racksail/array.disk2":       {true, disk2Away},
		"/mnt/racksail/array.disk2/films": {true, disk2Away},
	} {
		all, err := p.away(dir)
		why := ""
		if err != nil {
			why = i18n.From(err).Message
		}
		if all != want.all || why != want.why {
			t.Errorf("%s: %v, %q, want %v, %q", dir, all, why, want.all, want.why)
		}
	}
	if all, err := p.away("/mnt/racksail"); all || err == nil {
		t.Errorf("everything: %v, %v", all, err)
	}
	if err := p.missing(media, "/mnt/racksail/array/films"); err != nil {
		t.Errorf("a pool that only lacks a disk: %v", err)
	}
	if err := p.missing(media, "/mnt/racksail/old"); !ErrPoolAway.Is(err) {
		t.Errorf("a pool that isn't mounted: %v", err)
	}
}

// Work goes without what isn't mounted, says so, and has the rest: of a
// resource its other folders and its dump.
func TestWorkGoesWithoutWhatIsntMounted(t *testing.T) {
	te := newEnv(t)
	scope, _ := te.account(t)
	res := func(name string, dump bool, paths ...string) workResource {
		r, err := te.Store.Get(ctx, te.site(t, scope, name, nil))
		if err != nil {
			t.Fatal(err)
		}
		w := workResource{Resource: r, Title: name, Paths: paths}
		if dump {
			w.Backup.Dump = func(context.Context, *store.Resource, string) ([]agent.Step, error) { return nil, nil }
		}
		return w
	}
	te.write(t, media, map[string]string{"list.txt": "all of it"})
	p := pools{list: []capabilities.StoragePool{{Name: "tank", Mount: tank}}, mounted: map[string]bool{}}
	w := scopeWork{Resources: []workResource{
		res("here", false, media), res("both", false, media, photos), res("away", false, photos), res("dumped", true, photos),
	}, Paths: []string{media, photos, "/srv/racksail/gone"}}
	if err := w.onlyMounted(ctx, te.Services, te.Agent, p); err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, r := range w.Resources {
		left = append(left, r.Title+" "+strings.Join(r.Paths, " "))
	}
	if want := []string{"here " + media, "both " + media, "dumped "}; !slices.Equal(left, want) {
		t.Errorf("the resources left are %q, want %q", left, want)
	}
	if want := []string{media}; !slices.Equal(w.Paths, want) {
		t.Errorf("the folders left are %q, want %q", w.Paths, want)
	}
	var lacks []string
	for _, l := range w.Lacks {
		lacks = append(lacks, l.What+": "+te.m.said(l.Err))
	}
	const away = "The storage pool tank isn't mounted, so what is on it can't be reached."
	if want := []string{"Site both: " + away, "Site away: " + away, "Site dumped: " + away, photos + ": " + away, "/srv/racksail/gone: There's nothing at /srv/racksail/gone any more."}; !slices.Equal(lacks, want) {
		t.Errorf("it lacks %q, want %q", lacks, want)
	}
}

// A backup made while a pool isn't mounted holds the rest, says what it
// lacks, and doesn't have a backup that holds everything forgotten. The next
// one with the pool holds everything again.
func TestBackupsWithoutAPool(t *testing.T) {
	te := withTank(t)
	dest := te.destination(t, "offsite")
	pol := te.policy(t, PolicySpec{Name: "files", Target: Target{Paths: []string{photos, media}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}, Keep: Retention{Last: 1}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("with the pool the backup = %+v", rec)
	}
	whole := te.points(t, PointFilter{Source: SourceBackup})[0]

	back := te.takeOut(t, tank)
	te.advance(time.Hour)
	rec := te.run(t, pol)
	if d := rec.Destinations[0]; rec.Outcome != OutcomePartial || d.Files != 1 || len(d.Problems) != 1 || !strings.Contains(d.Problems[0], "The storage pool tank isn't mounted") {
		t.Fatalf("without the pool the backup = %+v", rec)
	}
	points := te.points(t, PointFilter{Source: SourceBackup})
	if len(points) != 2 || points[1].ID != whole.ID {
		t.Fatalf("after a backup without the pool there are %+v", points)
	}
	if p := points[0]; !slices.Equal(p.Paths, []string{media}) || !slices.Equal(p.Lacks, []Lack{{Path: photos, What: photos}}) {
		t.Errorf("the backup without the pool has %v and lacks %+v", p.Paths, p.Lacks)
	}

	back()
	te.advance(time.Hour)
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded || rec.Destinations[0].Files != 2 {
		t.Fatalf("with the pool again the backup = %+v", rec)
	}
	if points := te.points(t, PointFilter{Source: SourceBackup}); len(points) != 1 || points[0].ID == whole.ID || len(points[0].Lacks) > 0 {
		t.Errorf("with the pool again there are %+v", points)
	}
}

// Right after the server started, its pools may still be on their way, so
// what needs one waits for it.
func TestBackupsWaitForPoolsAfterAStart(t *testing.T) {
	te := withTank(t)
	dest := te.destinationAt(t, "tank", tank+"/backups")
	pol := te.policy(t, PolicySpec{Name: "files", Target: Target{Paths: []string{photos, media}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	te.m.mu.Lock()
	te.m.poolsWithin = time.Hour
	te.m.mu.Unlock()
	back := te.takeOut(t, tank)
	job := te.actionStarts(t, Policy.Name(), "run", pol.ID)
	eventually(t, "the wait for the pool", func() bool {
		lines, err := te.Services.Jobs.LogsAfter(ctx, job, 0, 0)
		return err == nil && slices.ContainsFunc(lines, func(l jobs.LogLine) bool { return strings.HasPrefix(l.Message, "Waiting for a storage pool") })
	})
	back()
	if rec := te.runOf(t, job); rec.Outcome != OutcomeSucceeded || rec.Destinations[0].Files != 2 {
		t.Errorf("the backup that waited = %+v", rec)
	}
}

// A schedule snapshots the rest while a pool isn't mounted, and says so.
func TestSnapshotsWithoutAPool(t *testing.T) {
	te := withTank(t)
	id := store.NewID(Schedule.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Snapshot", Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Schedule.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ScheduleSpec{Name: "hourly", Target: Target{Paths: []string{photos, media}}, Every: 60})}}})
	back := te.takeOut(t, tank)
	te.actionJob(t, Schedule.Name(), "snapshot", id)
	points := te.points(t, PointFilter{Source: SourceSnapshot})
	if len(points) != 1 || !slices.Equal(points[0].Paths, []string{media}) || !slices.Equal(points[0].Lacks, []Lack{{Path: photos, What: photos}}) {
		t.Errorf("without the pool the snapshots are %+v", points)
	}
	statusOf(t, te, Schedule, id, "the pool that isn't there in the schedule's status", func(st ScheduleStatus) bool {
		return strings.Contains(st.Error, "The storage pool tank isn't mounted")
	})
	back()
	te.advance(time.Hour)
	te.actionJob(t, Schedule.Name(), "snapshot", id)
	if points := te.points(t, PointFilter{Source: SourceSnapshot}); len(points) != 2 || !slices.Equal(points[0].Paths, []string{photos, media}) || len(points[0].Lacks) > 0 {
		t.Errorf("with the pool again the snapshots are %+v", points)
	}
}

// A copy to another server isn't made while a pool isn't mounted: the copies
// that hold what is on the pool would go in time.
func TestReplicationWithoutAPool(t *testing.T) {
	te := withTank(t)
	te.TurnOn(t, "cluster")
	te.subvolumes(t, map[string]string{tank + "/vol_01/disk.img": "a disk"})
	srv, _ := te.standby(t, "web2")
	id := store.NewID(Replication.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Replicate", Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Replication.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ReplicationSpec{Name: "standby", To: srv, Target: Target{Paths: []string{tank + "/vol_01"}}})}}})
	te.actionJob(t, Replication.Name(), "replicate", id)
	back := te.takeOut(t, tank)
	te.advance(time.Hour)
	if j := te.wait(t, te.actionStarts(t, Replication.Name(), "replicate", id)); j.Error == nil || j.Error.Code != ErrPoolAway.Code {
		t.Errorf("a copy without the pool = %+v", j)
	}
	back()
	te.actionJob(t, Replication.Name(), "replicate", id)
}

// Nothing is restored to a pool that isn't mounted, where it would fill the
// system disk.
func TestRestoresToAPoolThatIsntMounted(t *testing.T) {
	te := withTank(t)
	dest := te.destination(t, "offsite")
	pol := te.policy(t, PolicySpec{Name: "files", Target: Target{Paths: []string{photos, media}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	te.run(t, pol)
	point := te.points(t, PointFilter{Source: SourceBackup})[0]
	back := te.takeOut(t, tank)
	r := te.restore(t, store.ServerScope(), RestoreSpec{Point: point.ID, Paths: []string{photos}, Replace: true}, nil)
	if r.Status.State != StateFailed || !strings.Contains(r.Status.Error, "The storage pool tank isn't mounted") {
		t.Errorf("a restore without the pool = %+v", r.Status)
	}
	// What goes elsewhere comes back all the same, and the rest once the pool
	// is there.
	te.write(t, media, map[string]string{"list.txt": "nothing"})
	both := te.restore(t, store.ServerScope(), RestoreSpec{Point: point.ID, Paths: []string{photos, media}, Replace: true}, nil)
	if want := "Not everything is back. " + photos + " couldn't be restored: The storage pool tank isn't mounted"; both.Status.State != StateFailed || !strings.HasPrefix(both.Status.Error, want) {
		t.Errorf("a restore of more without the pool = %+v", both.Status)
	}
	if got := te.read(t, media+"/list.txt"); got != "all of it" {
		t.Errorf("what isn't on the pool has %q", got)
	}
	back()
	te.write(t, photos, map[string]string{"beach.jpg": "a lake"})
	if st := te.retried(t, both.ID); st.State != StateDone || te.read(t, photos+"/beach.jpg") != "sand" {
		t.Errorf("that restore with the pool again = %+v", st)
	}
	te.write(t, photos, map[string]string{"beach.jpg": "a lake"})
	r = te.restore(t, store.ServerScope(), RestoreSpec{Point: point.ID, Paths: []string{photos}, Replace: true}, nil)
	if r.Status.State != StateDone || te.read(t, photos+"/beach.jpg") != "sand" {
		t.Errorf("a restore with the pool again = %+v", r.Status)
	}
}

// While the pool of a destination isn't mounted, no repository is made in the
// place of its own, and whatever needs the destination says why it can't be
// reached. With the pool, everything goes on where it was.
func TestDestinationWithoutItsPool(t *testing.T) {
	te := withTank(t)
	dest := te.destinationAt(t, "tank", tank+"/backups")
	pol := te.policy(t, PolicySpec{Name: "files", Target: Target{Paths: []string{media}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}, Keep: Retention{Last: 5}})
	te.run(t, pol)
	point := te.points(t, PointFilter{Source: SourceBackup})[0]
	const away = "The storage pool tank isn't mounted"

	back := te.takeOut(t, tank)
	te.m.refresh(dest.ID, "its disk is out")
	statusOf(t, te, Destination, dest.ID, "the pool that isn't there in the destination's status", func(st DestinationStatus) bool {
		return st.Phase == store.PhaseFailed && strings.Contains(st.Message, away) && st.Repository == dest.Status.Repository
	})
	if rec := te.run(t, pol); rec.Outcome != OutcomeFailed || !strings.Contains(rec.Destinations[0].Message, away) {
		t.Errorf("a backup to it = %+v", rec)
	}
	check, err := te.m.enqueueCheck(ctx, te.Services, dest, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	prune, err := te.m.enqueuePrune(ctx, te.Services, dest, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []store.ID{check.ID, prune.ID} {
		if j := te.wait(t, id); j.Error == nil || j.Error.Code != ErrPoolAway.Code {
			t.Errorf("%s = %+v", j.Title, j)
		}
	}
	if tests, _, err := te.m.records().Tests(ctx, dest.ID, 10, ""); err != nil || len(tests) > 0 {
		t.Errorf("a check that couldn't look recorded %+v, %v", tests, err)
	}
	if _, _, err := te.m.pointFiles(ctx, te.Services, point, media, 10); !ErrPoolAway.Is(err) {
		t.Errorf("looking into its backup: %v", err)
	}
	if r := te.restore(t, store.ServerScope(), RestoreSpec{Point: point.ID, Paths: []string{media}, Replace: true}, nil); r.Status.State != StateFailed || !strings.Contains(r.Status.Error, away) {
		t.Errorf("a restore from it = %+v", r.Status)
	}

	back()
	te.m.refresh(dest.ID, "its disk is back")
	statusOf(t, te, Destination, dest.ID, "the destination with its disk again", func(st DestinationStatus) bool {
		return st.Phase == store.PhaseReady && st.Repository == dest.Status.Repository
	})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Errorf("a backup to it with its disk again = %+v", rec)
	}
	if r := te.restore(t, store.ServerScope(), RestoreSpec{Point: point.ID, Paths: []string{media}, Replace: true}, nil); r.Status.State != StateDone {
		t.Errorf("a restore from it with its disk again = %+v", r.Status)
	}
}

// No repository is made on the system disk in the place of one whose disk
// isn't mounted. The disk's own is there again with the disk, and another disk
// that is mounted there gets a new one.
func TestDestinationWithoutItsDisk(t *testing.T) {
	const usb = "/mnt/racksail/usb1"
	te := newEnv(t)
	te.key(t)
	te.write(t, media, map[string]string{"list.txt": "all of it"})
	te.addDisk(t, "sdu", "ext4", usb, 1<<40)
	dest := te.destinationAt(t, "usb", usb+"/backups")
	pol := te.policy(t, PolicySpec{Name: "files", Target: Target{Paths: []string{media}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	gone := func(st DestinationStatus) bool {
		return st.Phase == store.PhaseFailed && st.Code == ErrDiskGone.Code && st.Repository == dest.Status.Repository
	}

	back := te.takeOut(t, usb)
	te.m.refresh(dest.ID, "its disk is out")
	statusOf(t, te, Destination, dest.ID, "the disk that is out in the destination's status", gone)
	if rec := te.run(t, pol); rec.Outcome != OutcomeFailed || rec.Destinations[0].Message != "There's no repository at usb." {
		t.Errorf("a backup without the disk = %+v", rec)
	}
	back()
	te.m.refresh(dest.ID, "its disk is back")
	statusOf(t, te, Destination, dest.ID, "the destination with its disk again", func(st DestinationStatus) bool {
		return st.Phase == store.PhaseReady && st.Repository == dest.Status.Repository
	})

	// The folder of a disk that is out may still be there, empty.
	back = te.takeOut(t, usb)
	te.write(t, usb+"/backups", nil)
	te.m.refresh(dest.ID, "its disk is out")
	statusOf(t, te, Destination, dest.ID, "the disk that is out again in the destination's status", gone)
	back()

	te.takeOut(t, usb)
	te.addDisk(t, "sdv", "ext4", usb, 1<<40)
	te.m.refresh(dest.ID, "another disk is there")
	statusOf(t, te, Destination, dest.ID, "a repository on the new disk", func(st DestinationStatus) bool {
		return st.Phase == store.PhaseReady && st.Repository != "" && st.Repository != dest.Status.Repository
	})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Errorf("a backup to the new disk = %+v", rec)
	}
}

// A repository that is gone from another server isn't quietly made again
// either. Somewhere else there, the destination gets a new one.
func TestRepositoriesThatAreGone(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.remote(t, "offsite")
	if err := simNetworkOf(te.Machine).Backend().Files.RemoveAll(ctx, simRoot(dest.Status.Location)); err != nil {
		t.Fatal(err)
	}
	te.m.refresh(dest.ID, "its repository is gone")
	statusOf(t, te, Destination, dest.ID, "the repository that is gone in the destination's status", func(st DestinationStatus) bool {
		return st.Phase == store.PhaseFailed && st.Code == ErrRepoGone.Code && st.Repository == dest.Status.Repository
	})
	te.MustApply(t, changeset.Request{Title: "Start anew", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Destination.Name(), ID: dest.ID,
		Spec: modulestest.JSON(t, DestinationSpec{Name: "offsite", Type: TypeREST, REST: &RESTTarget{URL: "https://backup.example.com:8000/offsite2"}})}}})
	statusOf(t, te, Destination, dest.ID, "a new repository somewhere else", func(st DestinationStatus) bool {
		return st.Phase == store.PhaseReady && st.Repository != "" && st.Repository != dest.Status.Repository
	})
}

// The agent says that a repository is gone rather than make a new one in its
// place, and makes nothing there.
func TestInitRepositoryKnowsWhatWasThere(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destinationAt(t, "usb", "/mnt/racksail/usb1/backups")
	repo, err := te.m.repoOf(ctx, te.Services, dest.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	in := InitInput{Repo: repo, Made: dest.Status.Repository}
	if res, err := InitRepository.Call(ctx, te.Agent, in, agent.CallOptions{}); err != nil || res.Changed || res.ID != dest.Status.Repository {
		t.Errorf("while it is there = %+v, %v", res, err)
	}
	if err := te.Machine.Backend().Files.RemoveAll(ctx, repo.Location); err != nil {
		t.Fatal(err)
	}
	for _, check := range []bool{true, false} {
		if _, err := InitRepository.Call(ctx, te.Agent, in, agent.CallOptions{Check: check}); !ErrDiskGone.Is(err) {
			t.Errorf("once it is gone, checking %v: %v", check, err)
		}
	}
	if te.exists(repo.Location) {
		t.Error("it made a folder for a repository it didn't make")
	}
	if res, err := InitRepository.Call(ctx, te.Agent, InitInput{Repo: repo}, agent.CallOptions{}); err != nil || !res.Changed || res.ID == dest.Status.Repository {
		t.Errorf("one that was never there = %+v, %v", res, err)
	}
	if err := (InitInput{Repo: repo, Made: "../x"}).Validate(); err == nil {
		t.Error("a repository ID that is none passed")
	}
}
