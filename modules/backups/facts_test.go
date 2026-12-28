package backups

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// restoreJobs lists the restore jobs a restore was given.
func (te *testEnv) restoreJobs(t *testing.T, id store.ID) []*jobs.Job {
	t.Helper()
	list, _, err := te.Queue.List(ctx, jobs.Filter{Type: jobRestore, Resource: id, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// A reconcile that read a restore's status before its job ended, as one
// running alongside the job does, writes that status back. The next
// reconcile shows what the job recorded again, and the restore never gets
// a second job, so it never runs twice.
func TestRestoreStatusOutlivesStaleReconciles(t *testing.T) {
	te := newEnv(t)
	scope, slug := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "v1"})
	sched := store.NewID(Schedule.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Snapshot", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Schedule.Name(), ID: sched, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ScheduleSpec{Name: "hourly", Target: Target{Accounts: []store.ID{scope.ID}}}),
	}}})
	te.actionJob(t, Schedule.Name(), "snapshot", sched)
	points := te.points(t, PointFilter{Source: SourceSnapshot, Origin: sched})
	te.write(t, siteDir(slug, "blog"), map[string]string{"index.html": "v2"})
	r := te.restore(t, scope, RestoreSpec{Point: points[0].ID, Paths: []string{siteDir(slug, "blog") + "/index.html"}, Replace: true}, owner(scope))
	if r.Status.State != StateDone || r.Status.Started.IsZero() || r.Status.Files != 1 {
		t.Fatalf("the restore = %+v", r.Status)
	}
	done := r.Status

	// What a reconcile that started before the job did writes.
	stale := done
	stale.State, stale.Started, stale.Finished, stale.Files, stale.Snapshot = StatePending, time.Time{}, time.Time{}, 0, ""
	if err := store.SetStatus(ctx, te.Store, r.ID, stale); err != nil {
		t.Fatal(err)
	}
	te.write(t, siteDir(slug, "blog"), map[string]string{"index.html": "v3, written after the restore"})
	if err := te.Runner.Reconcile(ctx, r.ID, nil); err != nil {
		t.Fatal(err)
	}
	te.Settle(t)
	got, err := Restore.Get(ctx, te.Store, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status.State != StateDone || !got.Status.Started.Equal(done.Started) || got.Status.Files != done.Files || got.Status.Snapshot != done.Snapshot {
		t.Errorf("after a stale write the restore = %+v, not %+v", got.Status, done)
	}
	if n := len(te.restoreJobs(t, r.ID)); n != 1 {
		t.Errorf("the restore was given %d jobs", n)
	}
	if body := te.read(t, siteDir(slug, "blog")+"/index.html"); body != "v3, written after the restore" {
		t.Errorf("the restore ran again: index.html = %q", body)
	}

	// Another job of the same restore finds it claimed and does nothing.
	again, err := te.Queue.Enqueue(ctx, jobRestore, restoreArgs{Restore: r.ID}, jobs.Options{Title: "Restore again", Resource: r.ID, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	if j := te.wait(t, again.ID); j.State != jobs.StateSucceeded {
		t.Errorf("a second job of the restore ended %s: %+v", j.State, j.Error)
	}
	if body := te.read(t, siteDir(slug, "blog")+"/index.html"); body != "v3, written after the restore" {
		t.Errorf("a second job restored again: index.html = %q", body)
	}
	te.Settle(t)
	got, _ = Restore.Get(ctx, te.Store, r.ID)
	if got.Status.Job != done.Job || got.Status.State != StateDone {
		t.Errorf("a second job took the restore over: %+v", got.Status)
	}
}

// waitingRestore makes a restore whose job waits, since something else
// holds the restore's key, and returns it with what lets the job go on.
func (te *testEnv) waitingRestore(t *testing.T) (*store.Object[RestoreSpec, RestoreStatus], func()) {
	t.Helper()
	scope, slug := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "v1"})
	sched := store.NewID(Schedule.Info().Prefix)
	te.MustApply(t, changeset.Request{Title: "Snapshot", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Schedule.Name(), ID: sched, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ScheduleSpec{Name: "hourly", Target: Target{Accounts: []store.ID{scope.ID}}}),
	}}})
	te.actionJob(t, Schedule.Name(), "snapshot", sched)
	points := te.points(t, PointFilter{Source: SourceSnapshot, Origin: sched})
	id := store.NewID(Restore.Info().Prefix)
	held, err := te.m.hold(ctx, nil, alone("restore", id))
	if err != nil {
		t.Fatal(err)
	}
	cs, err := te.Submit(t, changeset.Request{Actor: owner(scope), Title: "Restore", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Restore.Name(), ID: id, Scope: scope,
		Spec: modulestest.JSON(t, RestoreSpec{Point: points[0].ID, Paths: []string{siteDir(slug, "blog") + "/index.html"}, Replace: true}),
	}}})
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("making the restore: %+v, %v", cs, err)
	}
	obj, err := Restore.Get(ctx, te.Store, id)
	if err != nil || obj.Status.State != StatePending || obj.Status.Job == "" {
		t.Fatalf("the restore = %+v, %v", obj.Status, err)
	}
	return obj, held
}

// A restore whose job ended before it started the restore, as one canceled
// while it waited, fails rather than getting another job.
func TestRestoreWhoseJobEndedFails(t *testing.T) {
	te := newEnv(t)
	// The restore's key is busy, so its job waits, and is canceled.
	obj, held := te.waitingRestore(t)
	id := obj.ID
	if _, err := te.Queue.Cancel(ctx, obj.Status.Job); err != nil {
		t.Fatal(err)
	}
	te.wait(t, obj.Status.Job)
	held()
	st := statusOf(t, te, Restore, id, "the restore's failure", func(st RestoreStatus) bool { return st.State == StateFailed })
	if st.Error == "" || st.Job != obj.Status.Job {
		t.Errorf("the failed restore = %+v", st)
	}
	if err := te.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if n := len(te.restoreJobs(t, id)); n != 1 {
		t.Errorf("the failed restore was given %d jobs", n)
	}
}

// lateQueue is a job queue in which something happens right before a job of a
// restore is queued, or one is looked up or waited for. One job is over, which
// the queue itself doesn't know.
type lateQueue struct {
	jobs.Queue
	mu                    sync.Mutex
	queued, asked, waited func()
	over                  *jobs.Job
}

// goBy has the module go by a queue in place of its own, which that asks.
func (te *testEnv) goBy(q *lateQueue) *modules.Services {
	te.m.mu.Lock()
	defer te.m.mu.Unlock()
	svc := *te.m.svc
	q.Queue, svc.Jobs, te.m.svc = svc.Jobs, q, &svc
	return &svc
}

func (q *lateQueue) first(fn *func()) {
	q.mu.Lock()
	do := *fn
	*fn = nil
	q.mu.Unlock()
	if do != nil {
		do()
	}
}

func (q *lateQueue) Enqueue(ctx context.Context, typ string, args any, opts jobs.Options) (*jobs.Job, error) {
	if typ == jobRestore {
		q.first(&q.queued)
	}
	return q.Queue.Enqueue(ctx, typ, args, opts)
}

func (q *lateQueue) Get(ctx context.Context, id store.ID) (*jobs.Job, error) {
	q.first(&q.asked)
	if q.over != nil && q.over.ID == id {
		return q.over, nil
	}
	return q.Queue.Get(ctx, id)
}

func (q *lateQueue) Wait(ctx context.Context, id store.ID) (*jobs.Job, error) {
	q.first(&q.waited)
	if q.over != nil && q.over.ID == id {
		return q.over, nil
	}
	return q.Queue.Wait(ctx, id)
}

// A restore can be tried again while the job that tried it last still ends.
// What is heard of that end afterwards isn't about the new try: neither from
// the job, nor by a reconcile that had seen the restore run.
func TestARestoreTriedAgainGoesByItsNewJob(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	te.write(t, media, map[string]string{"film.mkv": "a film"})
	te.run(t, te.policy(t, PolicySpec{Name: "media", Target: Target{Paths: []string{media}}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}}))
	mended := te.spoil(t, "offsite", "a film")
	r := te.restore(t, store.ServerScope(), RestoreSpec{Point: te.points(t, PointFilter{Source: SourceBackup})[0].ID, Paths: []string{media}, Replace: true}, nil)
	last, err := te.Queue.Get(ctx, r.Status.Job)
	if err != nil || r.Status.State != StateFailed {
		t.Fatalf("the restore = %+v, %v", r.Status, err)
	}
	// A reconcile that sees it without a job, and would start one, comes too.
	came := make(chan struct{})
	q := &lateQueue{queued: func() {
		te.m.restoreEnded(ctx, last)
		go func() {
			defer close(came)
			if err := te.Runner.Reconcile(ctx, r.ID, nil); err != nil {
				t.Error(err)
			}
		}()
		select {
		case <-came:
		case <-time.After(100 * time.Millisecond):
		}
	}}
	svc := te.goBy(q)
	facts := func() restoreFacts { return factsOr(ctx, te.m.records(), r.ID, restoreFacts{}) }

	if st := te.retried(t, r.ID); st.State != StateFailed || facts().Tries != 2 {
		t.Errorf("tried again as its last job ended, the restore = %+v after %d tries", st, facts().Tries)
	}
	<-came
	if had := te.restoreJobs(t, r.ID); len(had) != 2 {
		t.Errorf("tried twice, the restore had %d jobs", len(had))
	}

	mended()
	te.Settle(t)
	held, err := te.m.hold(ctx, nil, alone("restore", r.ID))
	if err != nil {
		t.Fatal(err)
	}
	state := func(state string) {
		if err := updateFacts(ctx, te.m.records(), r.ID, func(f *restoreFacts) { f.State = state }); err != nil {
			t.Error(err)
		}
	}
	var job *jobs.Job
	q.mu.Lock()
	q.asked = func() {
		state(StateFailed)
		if job, err = te.m.restoreAgain(ctx, svc, r); err != nil {
			t.Error(err)
		}
	}
	q.mu.Unlock()
	state(StateRunning)
	if err := te.Runner.Reconcile(ctx, r.ID, nil); err != nil {
		t.Fatal(err)
	}
	if f := facts(); f.State != StatePending || job == nil || f.Job != job.ID {
		t.Errorf("to a reconcile that saw its last try, the restore = %+v", f)
	}
	// One that a reconcile gave its job is tried again by that.
	if its, err := te.m.startRestore(ctx, svc, r); err != nil || its.ID != facts().Job || len(te.restoreJobs(t, r.ID)) != 3 {
		t.Errorf("tried again when it had its job, the restore was given %+v, %v", its, err)
	}
	held()
	st := statusOf(t, te, Restore, r.ID, "the restore's end", func(st RestoreStatus) bool { return st.State == StateDone })
	if st.Error != "" || facts().Tries != 3 || te.read(t, media+"/film.mkv") != "a film" {
		t.Errorf("the restore = %+v after %d tries", st, facts().Tries)
	}
}

// A reconcile can find that a job is over before the queue has said how it
// ended, or after the panel stopped before that. Either way what the job was
// for fails for the reason the job ended, and nothing is left of its work.
func TestWhatAJobLeavesGoesWithIt(t *testing.T) {
	for name, says := range map[string]bool{"before the queue says it": true, "when the queue never did": false} {
		canceled := func(t *testing.T, te *testEnv, id store.ID, ended func(context.Context, *jobs.Job)) *jobs.Job {
			t.Helper()
			job, err := te.Queue.Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			now := te.clock()
			job.State, job.FinishedAt = jobs.StateCanceled, &now
			q := &lateQueue{over: job}
			if says {
				q.waited = func() { ended(ctx, job) }
			}
			te.goBy(q)
			return job
		}
		t.Run("a restore "+name, func(t *testing.T) {
			te := newEnv(t)
			obj, held := te.waitingRestore(t)
			// It had begun before the panel started again, and doesn't go on.
			if err := updateFacts(ctx, te.m.records(), obj.ID, func(f *restoreFacts) { f.State = StateRunning }); err != nil {
				t.Fatal(err)
			}
			te.write(t, restoreStaging(obj.ID), map[string]string{"index.html": "v1"})
			job := canceled(t, te, obj.Status.Job, te.m.restoreEnded)
			if err := te.Runner.Reconcile(ctx, obj.ID, nil); err != nil {
				t.Fatal(err)
			}
			if r, err := Restore.Get(ctx, te.Store, obj.ID); err != nil || r.Status.State != StateFailed || r.Status.Error != "The restore was canceled." {
				t.Errorf("the restore = %+v, %v", r.Status, err)
			}
			te.leftNothing(t, "/srv/racksail")
			if _, err := te.Queue.Cancel(ctx, job.ID); err != nil {
				t.Fatal(err)
			}
			te.wait(t, job.ID)
			held()
		})
		t.Run("an archive "+name, func(t *testing.T) {
			te := newEnv(t)
			scope, _ := te.account(t)
			id := store.NewID(Archive.Info().Prefix)
			held, err := te.m.hold(ctx, nil, alone("archive", id))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := te.Submit(t, changeset.Request{Title: "Archive acme", Changes: []changeset.Change{{
				Op: changeset.OpCreate, Kind: Archive.Name(), ID: id, Scope: scope, Spec: modulestest.JSON(t, ArchiveSpec{Secrets: SecretsOmit}),
			}}}); err != nil {
				t.Fatal(err)
			}
			var its store.ID
			if err := updateFacts(ctx, te.m.records(), id, func(f *archiveFacts) { f.State, its = StateRunning, f.Job }); err != nil {
				t.Fatal(err)
			}
			te.write(t, archiveDir(id)+"/data", map[string]string{"index.html": "v1"})
			job := canceled(t, te, its, te.m.archiveEnded)
			if err := te.Runner.Reconcile(ctx, id, nil); err != nil {
				t.Fatal(err)
			}
			if a, err := Archive.Get(ctx, te.Store, id); err != nil || a.Status.State != StateFailed || a.Status.Error != "Making the archive was canceled." {
				t.Errorf("the archive = %+v, %v", a.Status, err)
			}
			if said := te.told(t, EventArchiveFailed); len(said) != 1 || te.exists(archiveDir(id)) {
				t.Errorf("of its end it was said %q, and what it had made is there: %v", said, te.exists(archiveDir(id)))
			}
			if _, err := te.Queue.Cancel(ctx, job.ID); err != nil {
				t.Fatal(err)
			}
			te.wait(t, job.ID)
			held()
		})
	}
}

// A restore whose job failed before it started the restore, as one that
// couldn't read the restore, fails then, rather than once a resync finds
// its job ended.
func TestRestoreWhoseJobFailedEarlyFails(t *testing.T) {
	te := newEnv(t)
	obj, held := te.waitingRestore(t)
	// Its job fails while it waits, before it claims the restore, and the
	// queue says how it ended.
	job, err := te.Queue.Get(ctx, obj.Status.Job)
	if err != nil {
		t.Fatal(err)
	}
	now := te.clock()
	f := i18n.ErrInternal.New()
	job.State, job.StartedAt, job.FinishedAt = jobs.StateFailed, &now, &now
	job.Error = &jobs.Failure{Code: f.Code, Message: f.Message, Params: f.Params}
	te.m.restoreEnded(ctx, job)
	st := statusOf(t, te, Restore, obj.ID, "the restore's failure", func(st RestoreStatus) bool { return st.State == StateFailed })
	if st.Error != f.Message || st.Job != job.ID {
		t.Errorf("the failed restore = %+v", st)
	}
	if _, err := te.Queue.Cancel(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	te.wait(t, job.ID)
	held()
}

// What checks, prunes and backups found of a destination stays in its
// status when a reconcile that read it before they ended writes it back.
func TestDestinationStatusOutlivesStaleReconciles(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, _ := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	te.run(t, pol)
	te.actionJob(t, Destination.Name(), "check", dest.ID)
	te.actionJob(t, Destination.Name(), "prune", dest.ID)
	st := statusOf(t, te, Destination, dest.ID, "what the jobs found in the destination's status", func(st DestinationStatus) bool {
		return !st.LastBackup.IsZero() && !st.LastPrune.IsZero() && st.Snapshots > 0 && st.Check != nil && st.Test != nil
	})
	stale := st
	stale.LastBackup, stale.LastPrune, stale.Snapshots, stale.SizeBytes, stale.Check, stale.Test = time.Time{}, time.Time{}, 0, 0, nil, nil
	if err := store.SetStatus(ctx, te.Store, dest.ID, stale); err != nil {
		t.Fatal(err)
	}
	if err := te.Runner.Reconcile(ctx, dest.ID, nil); err != nil {
		t.Fatal(err)
	}
	got, err := Destination.Get(ctx, te.Store, dest.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Status.LastBackup.Equal(st.LastBackup) || !got.Status.LastPrune.Equal(st.LastPrune) || got.Status.Snapshots != st.Snapshots ||
		got.Status.Check == nil || got.Status.Test == nil {
		t.Errorf("after a stale write the destination = %+v", got.Status)
	}
	// The scheduler decides from what the jobs found, not from the
	// status: the destination isn't due for its monthly check again.
	f := factsOr(ctx, te.m.records(), dest.ID, destinationFacts{})
	if f.Check == nil || !te.clock().Before(monthlyDue(string(dest.ID), f.Check.At, dest.CreatedAt, te.m.settingsOf(ctx))) {
		t.Errorf("the next check = %+v", f.Check)
	}
}
