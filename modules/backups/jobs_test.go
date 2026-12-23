package backups

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// heldUp has restic wait before it does something at a destination, until go
// is called or what runs it gives up. waits says each time it does.
func heldUp(t *testing.T, action, destination string) (waits <-chan struct{}, goOn func()) {
	t.Helper()
	waiting, free := make(chan struct{}, 100), make(chan struct{})
	insteadOf(t, action, destination, func(ctx context.Context, m *sim.Machine, u sim.TransientUnit) (system.Output, error) {
		waiting <- struct{}{}
		select {
		case <-free:
			return simRestic(ctx, m, u)
		case <-ctx.Done():
			return system.Output{}, ctx.Err()
		}
	})
	return waiting, sync.OnceFunc(func() { close(free) })
}

// insteadOf has fn run in place of the simulated restic when it is to do
// something at a destination.
func insteadOf(t *testing.T, action, destination string, fn sim.Transient) {
	t.Helper()
	prefix := unitPrefix + action + "-" + destination + "-"
	sim.RegisterTransient(prefix, fn)
	t.Cleanup(func() { sim.RegisterTransient(prefix, nil) })
}

// soon waits for something another goroutine says.
func soon(t *testing.T, what string, said <-chan struct{}) {
	t.Helper()
	select {
	case <-said:
	case <-time.After(30 * time.Second):
		t.Fatalf("%s didn't happen", what)
	}
}

// jobsOf are the jobs of a type for a resource, newest first.
func (te *testEnv) jobsOf(t *testing.T, typ string, resource store.ID) []*jobs.Job {
	t.Helper()
	list, _, err := te.Queue.List(ctx, jobs.Filter{Type: typ, Resource: resource})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// nobody is told how a job goes.
type nobody struct{}

func (nobody) Progress(int64, int64, string)  {}
func (nobody) Log(slog.Level, string, ...any) {}

// What shares a destination goes on at once, and a prune has it for itself.
// Work someone waits for goes before a prune that waits too, and learns which
// one to stop. Work that takes long gives its slot up.
func TestWorkAtOnce(t *testing.T) {
	var n inUse
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	const dest, other = store.ID("bkdest_a"), store.ID("bkdest_b")
	backup := func(pol store.ID) []use { return []use{alone("policy", pol), shared("destination", dest)} }
	prune := func(d store.ID) []use { return []use{alone("destination", d).yielding("job_" + d)} }
	restore := []use{alone("restore", "rst_a"), shared("destination", dest)}
	is := func(what string, uses []use, want bool) {
		t.Helper()
		if got := n.free(uses); got != want {
			t.Errorf("%s can start: %v", what, got)
		}
	}

	first := n.take(backup("bkpol_a"), true, now)
	is("a backup beside another", backup("bkpol_b"), true)
	is("a second backup of the same policy", backup("bkpol_a"), false)
	is("a prune beside a backup", prune(dest), false)
	is("a prune elsewhere", prune(other), true)
	second := n.take(backup("bkpol_b"), true, now.Add(time.Hour))
	if got := n.slotsTaken(now.Add(time.Hour)); got != 2 {
		t.Errorf("two backups take %d slots", got)
	}
	if got := n.slotsTaken(now.Add(slotHeld)); got != 1 {
		t.Errorf("after %s, %d slots are taken", slotHeld, got)
	}
	first()
	is("a prune beside the second backup", prune(dest), false)
	second()
	if got := n.slotsTaken(now.Add(time.Hour)); got != 0 {
		t.Errorf("%d slots are taken once all ended", got)
	}

	stop, enough := n.want(restore)
	if len(stop) != 0 {
		t.Errorf("a restore stops %v though nothing goes on", stop)
	}
	is("a prune that a restore goes before", prune(dest), false)
	is("a prune elsewhere", prune(other), true)
	is("a backup beside a restore that waits", backup("bkpol_a"), true)
	enough()
	pruned := n.take(prune(dest), true, now)
	is("a backup beside a prune", backup("bkpol_a"), false)
	is("a restore beside a prune", restore, false)
	if stop, enough = n.want(restore); !slices.Equal(stop, []store.ID{"job_bkdest_a"}) {
		t.Errorf("a restore stops %v", stop)
	}
	pruned()
	is("a restore once the prune stopped", restore, true)
	enough()
	is("a prune once nothing goes on", prune(dest), true)
	if len(n.uses)+len(n.wanted)+len(n.yields)+len(n.slots) != 0 {
		t.Errorf("what ended left %+v", n)
	}
}

// A check only reads, so a backup of the same destination goes on beside it.
// It holds the only slot there is for as long as others may wait. What the
// policy no longer keeps stays until nothing else uses the destination.
func TestBackupsBesideACheck(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, _ := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Keep: Retention{Last: 1}, Destinations: []store.ID{dest.ID}})
	te.run(t, pol)
	waits, goOn := heldUp(t, "check", "offsite")
	check := te.actionStarts(t, Destination.Name(), "check", dest.ID)
	soon(t, "the check", waits)
	backup := te.actionStarts(t, Policy.Name(), "run", pol.ID)
	eventually(t, "the backup waiting for the slot", func() bool {
		lines, err := te.Queue.LogsAfter(ctx, backup, 0, 0)
		return err == nil && slices.ContainsFunc(lines, func(l jobs.LogLine) bool { return strings.HasPrefix(l.Message, "Waiting for other work") })
	})
	te.advance(slotHeld)
	if rec := te.runOf(t, backup); rec.Outcome != OutcomeSucceeded {
		t.Errorf("the backup beside the check = %+v", rec)
	}
	if got := len(te.points(t, PointFilter{Destination: dest.ID})); got != 2 {
		t.Errorf("while the check goes on there are %d backups", got)
	}
	goOn()
	if j := te.wait(t, check); j.State != jobs.StateSucceeded {
		t.Errorf("the check ended %s: %+v", j.State, j.Error)
	}
	te.run(t, pol)
	if got := len(te.points(t, PointFilter{Destination: dest.ID})); got != 1 {
		t.Errorf("the next backup kept %d", got)
	}
}

// A prune has its destination for itself, for hours over a slow line. A
// restore stops it, and it is tried again the next day, as one that failed is.
func TestPrunesMakeWayForRestores(t *testing.T) {
	te := newEnv(t)
	te.advance(time.Since(te.clock()))
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, slug := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "v1"})
	pol := te.policy(t, PolicySpec{Name: "manual", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Paused: true, Destinations: []store.ID{dest.ID}})
	te.run(t, pol)
	point := te.points(t, PointFilter{Destination: dest.ID})[0]
	te.write(t, siteDir(slug, "blog"), map[string]string{"index.html": "v2"})
	// The day a prune is due the destination was checked already.
	due := func(days time.Duration) {
		t.Helper()
		te.advance(days * 24 * time.Hour)
		te.actionJob(t, Destination.Name(), "check", dest.ID)
		te.m.tick(ctx, te.Services, te.clock())
	}

	waits, _ := heldUp(t, "prune", "offsite")
	due(8)
	soon(t, "the prune", waits)
	got := te.restore(t, scope, RestoreSpec{Point: point.ID, Paths: []string{siteDir(slug, "blog") + "/index.html"}, Replace: true}, owner(scope))
	if got.Status.State != StateDone || te.read(t, siteDir(slug, "blog")+"/index.html") != "v1" {
		t.Errorf("the restore = %+v", got.Status)
	}
	prunes := te.jobsOf(t, jobPrune, dest.ID)
	if len(prunes) != 1 || te.wait(t, prunes[0].ID).State != jobs.StateCanceled {
		t.Fatalf("the prunes = %+v", prunes)
	}
	insteadOf(t, "prune", "offsite", func(context.Context, *sim.Machine, sim.TransientUnit) (system.Output, error) {
		return simExitCode(1, "Fatal: the line is down")
	})
	for day := 1; day <= 2; day++ {
		te.advance(time.Minute)
		te.m.tick(ctx, te.Services, te.clock())
		if prunes = te.jobsOf(t, jobPrune, dest.ID); len(prunes) != day {
			t.Fatalf("on day %d there are %d prunes", day, len(prunes))
		}
		due(1)
		if prunes = te.jobsOf(t, jobPrune, dest.ID); len(prunes) != day+1 {
			t.Fatalf("after day %d there are %d prunes", day, len(prunes))
		}
		if j := te.wait(t, prunes[0].ID); j.State != jobs.StateFailed {
			t.Errorf("the prune of day %d ended %s", day+1, j.State)
		}
	}
	if st, err := Destination.Get(ctx, te.Store, dest.ID); err != nil || !st.Status.LastPrune.IsZero() {
		t.Errorf("a prune that failed counts as one: %+v, %v", st.Status, err)
	}
}

// A check that runs out of time found something wrong. One that is stopped
// found nothing, and says nothing.
func TestChecksThatDontEnd(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	waits, _ := heldUp(t, "check", "offsite")
	job := &jobs.Job{ID: store.NewID("job"), Title: "Check offsite"}
	check := func(ctx context.Context) error {
		_, err := te.m.runCheck(ctx, job, modulestest.JSON(t, checkArgs{Destination: dest.ID}), nobody{})
		return err
	}
	tests := func() []TestRecord {
		t.Helper()
		list, _, err := te.m.records().Tests(ctx, dest.ID, 10, "")
		if err != nil {
			t.Fatal(err)
		}
		return list
	}

	canceled, cancel := context.WithCancelCause(ctx)
	go func() { <-waits; cancel(i18n.ErrCanceled.New()) }()
	if err := check(canceled); !i18n.ErrCanceled.Is(err) || len(tests()) != 0 {
		t.Errorf("a check that was canceled answers %v and left %+v", err, tests())
	}
	late, stop := context.WithTimeoutCause(ctx, 20*time.Millisecond, i18n.ErrTimeout.New("what", job.Title))
	defer stop()
	if err := check(late); !i18n.ErrTimeout.Is(err) {
		t.Errorf("a check that ran out of time answers %v", err)
	}
	if got := tests(); len(got) != 1 || got[0].Kind != TestCheck || got[0].Passed || !strings.Contains(got[0].Message, "Check offsite") {
		t.Errorf("a check that ran out of time left %+v", got)
	}
	f, err := currentFacts(ctx, te.m.records(), dest.ID, destinationFacts{})
	if err != nil || !f.CheckTried.Equal(te.clock()) {
		t.Errorf("it was tried at %s, %v", f.CheckTried, err)
	}
}

// A year's checks read all of a destination on the server back, a twelfth a
// month, and less at once of a large one elsewhere.
func TestCheckPart(t *testing.T) {
	const tb = int64(1) << 40
	at := func(year int, month time.Month) time.Time { return time.Date(year, month, 3, 2, 0, 0, 0, time.UTC) }
	for _, tt := range []struct {
		typ  string
		size int64
		at   time.Time
		want string
	}{
		{TypeLocal, 0, at(2026, time.January), "1/12"},
		{TypeLocal, 80 * tb, at(2026, time.December), "12/12"},
		{TypeS3, 0, at(2026, time.March), "3/12"},
		{TypeS3, 2 * tb, at(2026, time.March), "3/12"},
		{TypeSFTP, 4 * tb, at(2026, time.January), "16/21"},
		{TypeREST, 8 * tb, at(2026, time.January), "41/41"},
		{TypeREST, 8 * tb, at(2026, time.February), "1/41"},
		{TypeREST, 1000 * tb, at(2026, time.January), "249/256"},
	} {
		d := &store.Object[DestinationSpec, DestinationStatus]{Spec: DestinationSpec{Type: tt.typ}}
		if got := checkPart(d, tt.size, tt.at); got != tt.want {
			t.Errorf("a check of %d bytes at %s in %s reads part %s, not %s", tt.size, tt.typ, tt.at.Format("January 2006"), got, tt.want)
		}
	}
}

// What a prune repacks goes over the line twice, so it leaves some of it for
// the next one, unless the repository is on the server.
func TestPrunesRepackLessOverALine(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	for name, dest := range map[string]*store.Object[DestinationSpec, DestinationStatus]{"cloud": te.remote(t, "cloud"), "disk": te.destination(t, "disk")} {
		var ran []string
		insteadOf(t, "prune", name, func(ctx context.Context, m *sim.Machine, u sim.TransientUnit) (system.Output, error) {
			ran = u.Command
			return simRestic(ctx, m, u)
		})
		te.actionJob(t, Destination.Name(), "prune", dest.ID)
		limited := slices.ContainsFunc(ran, func(arg string) bool { return strings.HasPrefix(arg, "--max-repack-size=") })
		if len(ran) == 0 || limited != (name == "cloud") {
			t.Errorf("a prune of %s runs %q", name, ran)
		}
	}
}

// While a prune has a repository locked, people still see what it holds.
func TestLooksIntoALockedRepository(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, slug := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	te.run(t, te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}}))
	repo, err := te.m.repoOf(ctx, te.Services, dest.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := te.Machine.Backend().Files.WriteFile(ctx, repo.Location+"/locks/0a1b2c3d", []byte("a prune's"), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	point := te.points(t, PointFilter{Destination: dest.ID})[0]
	list, err := ListFiles.Call(ctx, te.Agent, FilesInput{Repo: repo, Snapshot: point.Snapshot, Dir: siteDir(slug, "blog")}, agent.CallOptions{})
	if err != nil || len(list.Entries) != 1 {
		t.Errorf("its files = %+v, %v", list, err)
	}
	if res, err := ListSnapshots.Call(ctx, te.Agent, SnapshotsInput{Repo: repo}, agent.CallOptions{}); err != nil || len(res.Snapshots) != 1 {
		t.Errorf("its backups = %+v, %v", res, err)
	}
	if res, err := RepositoryStats.Call(ctx, te.Agent, RepoInput{Repo: repo}, agent.CallOptions{}); err != nil || res.Snapshots != 1 {
		t.Errorf("its size = %+v, %v", res, err)
	}
	if err := te.Runner.Reconcile(ctx, dest.ID, nil); err != nil {
		t.Errorf("reconciling its destination: %v", err)
	}
	if _, err := Prune.Call(ctx, te.Agent, RepoInput{Repo: repo}, agent.CallOptions{}); !ErrLocked.Is(err) {
		t.Errorf("another prune answers %v", err)
	}
}

// What a job that goes on may have made stays, however long that takes.
func TestWhatLongJobsNeedStays(t *testing.T) {
	te := newEnv(t)
	te.advance(time.Since(te.clock()))
	obj, held := te.waitingRestore(t)
	brought := StagingDir + "/restore-01jd3v0w3e"
	te.write(t, brought, map[string]string{"srv/racksail/media/film.mkv": "brought back"})
	te.advance(10 * 24 * time.Hour)
	te.m.sweep(ctx, te.Services, te.clock())
	if !te.exists(brought) {
		t.Error("what a restore had brought back is gone while one goes on")
	}
	held()
	if j := te.wait(t, obj.Status.Job); j.State != jobs.StateSucceeded {
		t.Fatalf("the restore ended %s: %+v", j.State, j.Error)
	}
	te.m.sweep(ctx, te.Services, te.clock())
	if te.exists(brought) {
		t.Error("what was left behind stays once no job goes on")
	}
}

// A backup that waited goes where its policy says by then.
func TestPolicyChangedWhileItsBackupWaited(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	old, now := te.destination(t, "old"), te.destination(t, "new")
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{old.ID}})
	spec := pol.Spec
	spec.Destinations = []store.ID{now.ID}
	te.MustApply(t, changeset.Request{Title: "Move the backups", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Policy.Name(), ID: pol.ID, Spec: json.RawMessage(modulestest.JSON(t, spec)),
	}}})
	release, got, err := te.m.acquirePolicy(ctx, te.Services, pol, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Spec.Destinations, spec.Destinations) {
		t.Errorf("the backup goes to %v", got.Spec.Destinations)
	}
	for d, want := range map[store.ID]bool{old.ID: true, now.ID: false} {
		te.m.mu.Lock()
		free := te.m.inUse.free([]use{alone("destination", d)})
		te.m.mu.Unlock()
		if free != want {
			t.Errorf("%s can be pruned: %v", d, free)
		}
	}
	release()
}
