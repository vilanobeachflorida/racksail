package backups

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// written counts how often a file was written on the server.
func (te *testEnv) written(p string) int {
	n := 0
	for _, c := range te.Machine.Calls() {
		if c.Area+"."+c.Op == "files.write" && c.Target == p {
			n++
		}
	}
	return n
}

// quietly fails the test when something said that it failed.
func (te *testEnv) quietly(t *testing.T) {
	t.Helper()
	for _, typ := range []string{EventRunFailed, EventRunPartial, EventRestoreFailed, EventCheckFailed, EventTestFailed, EventSnapshotFailed, EventReplicaFailed} {
		if said := te.told(t, typ); len(said) > 0 {
			t.Errorf("%s says %q", typ, said)
		}
	}
}

// A restore goes on where it was when the panel stopped under it, as when
// Racksail is updated. What is back by then stays as it is since, what the
// restore stopped waits, and nobody hears of a restore that failed. Databases
// come back before any file is put in place, but for those that have files of
// their own, which are loaded once these are back.
func TestARestoreGoesOnAfterTheServerRestarts(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	te.runs.turnOn(nil)
	blog := te.site(t, scope, "blog", map[string]string{"index.html": "v1"})
	shop, crm := te.database(t, scope, "shop"), te.database(t, scope, "crm")
	mail := te.databaseOf(t, scope, dbSpec{Name: "mail", Files: true})
	te.write(t, filesOf(slug, "mail"), map[string]string{"inbox": "one letter"})
	point := te.nightly(t, scope, te.destination(t, "offsite").ID)
	page, inbox := siteDir(slug, "blog")+"/index.html", filesOf(slug, "mail")+"/inbox"
	te.write(t, filesOf(slug, "mail"), map[string]string{"inbox": "two letters"})
	te.write(t, siteDir(slug, "blog"), map[string]string{"index.html": "v2"})

	waits, goOn := heldUp(t, "restore", "offsite")
	id := store.NewID(Restore.Info().Prefix)
	if _, err := te.Submit(t, changeset.Request{Title: "Restore", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Restore.Name(), ID: id, Scope: scope,
		Spec: modulestest.JSON(t, RestoreSpec{Point: point.ID, Resources: []RestoreResource{{ID: mail}, {ID: blog}, {ID: shop}, {ID: crm}}, Replace: true}),
	}}}); err != nil {
		t.Fatal(err)
	}
	soon(t, "the restore", waits)
	begun := statusOf(t, te, Restore, id, "the restore's start", func(st RestoreStatus) bool { return st.State == StateRunning })
	te.advance(time.Hour)
	te.Restart(t, func() {
		f, _, err := factsOf[restoreFacts](ctx, te.m.records(), id)
		if err != nil || f.State != StateRunning || f.Error != "" {
			t.Errorf("once the panel stopped, the restore = %+v, %v", f, err)
		}
		if got := te.read(t, page); got != "v2" || !te.running(slug, "blog") {
			t.Errorf("before anything came back the page is %q, and its site runs: %v", got, te.running(slug, "blog"))
		}
	})

	// It stops again while it loads the second database, and once more while it
	// loads what has files of its own.
	at := func(database string) <-chan struct{} {
		loading := make(chan struct{})
		te.loads.turnOn(func(ctx context.Context, name string) {
			if name == database {
				close(loading)
				<-ctx.Done()
			}
		})
		return loading
	}
	loading := at("crm")
	goOn()
	soon(t, "loading a database", loading)
	if got, mails := te.read(t, page), te.read(t, inbox); got != "v2" || mails != "two letters" || te.running(slug, "blog") {
		t.Errorf("while the databases are loaded the page is %q, the mailbox holds %q, and the site runs: %v", got, mails, te.running(slug, "blog"))
	}
	te.Restart(t, func() { loading = at("mail") })
	soon(t, "loading what has files of its own", loading)
	if got, mails := te.read(t, page), te.read(t, inbox); got != "v1" || mails != "one letter" || te.running(slug, "blog") {
		t.Errorf("once the files are back the page is %q, the mailbox holds %q, and the site runs: %v", got, mails, te.running(slug, "blog"))
	}
	te.Restart(t, func() {
		te.loads.turnOn(nil)
		if te.running(slug, "blog") {
			t.Error("the site runs before its restore is over")
		}
		// Someone works on what is back.
		te.write(t, siteDir(slug, "blog"), map[string]string{"index.html": "mine"})
	})

	st := statusOf(t, te, Restore, id, "the restore's end", func(st RestoreStatus) bool { return ended(st.State) })
	if st.State != StateDone || st.Job != begun.Job || !st.Started.Equal(begun.Started) || st.Snapshot == "" {
		t.Errorf("the restore = %+v, which began as %+v", st, begun)
	}
	if got := te.read(t, page); got != "mine" {
		t.Errorf("what was back was put back again: the page is %q", got)
	}
	for _, name := range []string{"shop", "crm", "mail"} {
		if n := te.written(loadedFrom(slug, name)); n != 1 {
			t.Errorf("the database %s was loaded %d times", name, n)
		}
	}
	eventually(t, "the site running again", func() bool { return te.running(slug, "blog") })
	taken, err := agent.TakenSnapshots(ctx, te.Agent)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range taken {
		if SourceRequest+":"+s.Label != st.Snapshot {
			t.Errorf("beside what the restore replaced, %s was kept too", s.Path)
		}
	}
	if said := te.told(t, EventRestoreCompleted); len(said) != 1 {
		t.Errorf("of the restore's end it was said %q", said)
	}
	te.quietly(t)
	te.leftNothing(t, "/srv/racksail")
}

// A restore that is canceled before it goes on after a restart leaves nothing
// of what it had brought back, and what it had stopped runs again.
func TestARestoreIsCanceledAfterARestart(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	te.runs.turnOn(nil)
	blog, crm := te.site(t, scope, "blog", map[string]string{"index.html": "v1"}), te.database(t, scope, "crm")
	point := te.nightly(t, scope, te.destination(t, "offsite").ID)

	loading := make(chan struct{})
	te.loads.turnOn(func(ctx context.Context, _ string) {
		close(loading)
		<-ctx.Done()
	})
	id := store.NewID(Restore.Info().Prefix)
	if _, err := te.Submit(t, changeset.Request{Title: "Restore", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Restore.Name(), ID: id, Scope: scope,
		Spec: modulestest.JSON(t, RestoreSpec{Point: point.ID, Resources: []RestoreResource{{ID: blog}, {ID: crm}}, Replace: true}),
	}}}); err != nil {
		t.Fatal(err)
	}
	soon(t, "loading the database", loading)
	var release func()
	te.Restart(t, func() {
		if te.running(slug, "blog") || !te.exists(restoreStaging(id)) {
			t.Error("the site runs, or what was brought back is gone, though the restore isn't over")
		}
		var err error
		if release, err = te.m.hold(ctx, nil, alone("restore", id)); err != nil {
			t.Fatal(err)
		}
	})
	job := te.jobsOf(t, jobRestore, id)[0]
	if ok, err := te.Queue.Cancel(ctx, job.ID); err != nil || !ok {
		t.Fatalf("canceling the restore = %v, %v", ok, err)
	}
	st := statusOf(t, te, Restore, id, "the restore's end", func(st RestoreStatus) bool { return ended(st.State) })
	if st.State != StateFailed || st.Job != job.ID {
		t.Errorf("the restore = %+v", st)
	}
	release()
	eventually(t, "the site running again", func() bool { return te.running(slug, "blog") })
	te.leftNothing(t, "/srv/racksail")
}

// A backup goes on with what isn't backed up yet when the panel stops under
// it. It is the same backup then, and says how all of it went.
func TestABackupGoesOnAfterTheServerRestarts(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	disk, offsite := te.destination(t, "disk"), te.destination(t, "offsite")
	for _, name := range []string{"blog", "shop"} {
		scope, _ := te.account(t)
		te.site(t, scope, name, map[string]string{"index.html": name})
	}
	te.write(t, media, map[string]string{"film.mkv": "film"})
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{Server: true, AllAccounts: true, Paths: []string{media}}, Frequency: FrequencyDaily,
		Destinations: []store.ID{disk.ID, offsite.ID}})

	var here, away atomic.Int32
	insteadOf(t, "backup", "disk", func(ctx context.Context, m *sim.Machine, u sim.TransientUnit) (system.Output, error) {
		here.Add(1)
		return simRestic(ctx, m, u)
	})
	cut := make(chan struct{})
	insteadOf(t, "backup", "offsite", func(ctx context.Context, m *sim.Machine, u sim.TransientUnit) (system.Output, error) {
		if away.Add(1) == 2 {
			close(cut)
			<-ctx.Done()
			// The programs of a server that shuts down end before the panel
			// does.
			return simExitCode(exitInterrupted, "")
		}
		return simRestic(ctx, m, u)
	})
	job := te.actionStarts(t, Policy.Name(), "run", pol.ID)
	soon(t, "the second account's backup", cut)
	te.Restart(t, func() {
		runs, _, err := te.m.records().Runs(ctx, pol.ID, 10, "")
		if err != nil || len(runs) != 1 || runs[0].Outcome != OutcomeRunning || runs[0].Message != "" {
			t.Errorf("once the panel stopped, the backups are %+v, %v", runs, err)
		}
	})
	rec := te.runOf(t, job)
	if rec.Outcome != OutcomeSucceeded || rec.Message != "" || len(rec.Destinations) != 2 || len(rec.Scopes) != 3 {
		t.Fatalf("the backup = %+v", rec)
	}
	for _, d := range rec.Destinations {
		if d.Outcome != OutcomeSucceeded || d.Snapshots != 3 || len(d.Problems) > 0 {
			t.Errorf("at %s it went %+v", d.Name, d)
		}
	}
	held := map[store.ID][]store.Scope{}
	for _, p := range te.points(t, PointFilter{Source: SourceBackup}) {
		if p.Run != rec.ID {
			t.Errorf("%s is of another run: %+v", p.ID, p)
		}
		held[p.Destination] = append(held[p.Destination], p.Scope)
	}
	for _, d := range []store.ID{disk.ID, offsite.ID} {
		if len(held[d]) != 3 || len(inOrder(held[d])) != 3 {
			t.Errorf("%s holds %v", d, held[d])
		}
	}
	if a, b := here.Load(), away.Load(); a != 3 || b != 4 {
		t.Errorf("restic backed up %d times to the disk and %d times away", a, b)
	}
	if runs, _, err := te.m.records().Runs(ctx, pol.ID, 10, ""); err != nil || len(runs) != 1 {
		t.Errorf("the backups are %+v, %v", runs, err)
	}
	if said := te.told(t, EventRunFinished); len(said) != 1 {
		t.Errorf("of the backup's end it was said %q", said)
	}
	te.quietly(t)
	te.leftNothing(t, "/srv/racksail")
}

// A backup that is canceled says so, and nothing it hadn't come to yet counts
// as having gone wrong. What it had saved by then stays.
func TestACanceledBackupSaysSo(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	for _, name := range []string{"blog", "shop"} {
		scope, _ := te.account(t)
		te.site(t, scope, name, map[string]string{"index.html": name})
	}
	disk, offsite := te.destination(t, "disk"), te.destination(t, "offsite")
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{disk.ID, offsite.ID}})
	waits, _ := heldUp(t, "backup", "offsite")
	job := te.actionStarts(t, Policy.Name(), "run", pol.ID)
	soon(t, "the backup", waits)
	if _, err := te.Queue.Cancel(ctx, job); err != nil {
		t.Fatal(err)
	}
	rec := te.runOf(t, job)
	if rec.Outcome != OutcomeFailed || rec.Message != i18n.From(i18n.ErrCanceled.New()).Message || len(rec.Destinations) != 2 {
		t.Fatalf("the backup = %+v", rec)
	}
	for i, saved := range []int{1, 0} {
		if d := rec.Destinations[i]; d.Snapshots != saved || len(d.Problems) > 0 {
			t.Errorf("at %s it went %+v", d.Name, d)
		}
	}
	if held := te.points(t, PointFilter{Source: SourceBackup}); len(held) != 1 || held[0].Destination != disk.ID {
		t.Errorf("it saved %+v", held)
	}
	te.leftNothing(t, "/srv/racksail")
}

// A backup that was done when the panel stopped isn't made again when its job
// runs again, as one that couldn't say anymore that it had ended does.
func TestABackupThatWasDoneIsntMadeAgain(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, _ := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
	dest := te.destination(t, "offsite")
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	id := te.actionStarts(t, Policy.Name(), "run", pol.ID)
	rec := te.runOf(t, id)
	job, err := te.Queue.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	te.advance(time.Hour)
	out, err := te.m.runBackup(ctx, job, job.Args, quietReporter{})
	if out != (RunOutcome{Run: rec.ID, Outcome: OutcomeSucceeded}) || err != nil {
		t.Errorf("run again, the job answers %+v, %v", out, err)
	}
	if held := te.points(t, PointFilter{Source: SourceBackup}); len(held) != 1 {
		t.Errorf("it saved %+v", held)
	}
	if said := te.told(t, EventRunFinished); len(said) != 1 {
		t.Errorf("of the backup's end it was said %q", said)
	}
	if again := te.runOf(t, id); !again.Finished.Equal(rec.Finished) {
		t.Errorf("it finished at %s, not %s", again.Finished, rec.Finished)
	}
}

// A server that lost its power still has the snapshots of the backup it was in
// the middle of. What is backed up once it is on again is what is there then.
func TestABackupGoesOnAfterThePowerWasGone(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	te.site(t, scope, "blog", map[string]string{"index.html": "before"})
	dest := te.destination(t, "offsite")
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	waits, goOn := heldUp(t, "backup", "offsite")
	job := te.actionStarts(t, Policy.Name(), "run", pol.ID)
	soon(t, "the backup", waits)
	te.Restart(t, func() {
		runs, _, err := te.m.records().Runs(ctx, pol.ID, 1, "")
		if err != nil || len(runs) != 1 {
			t.Fatalf("the backups are %+v, %v", runs, err)
		}
		label := runLabel(runs[0].ID) + strings.ReplaceAll(slug, "-", "_")
		res, err := agent.SnapshotPaths.Call(ctx, te.Agent, agent.SnapshotPathsInput{Paths: []string{siteDir(slug, "blog")}, Label: label}, agent.CallOptions{})
		if err != nil || len(res.Snapshots) == 0 {
			t.Fatalf("the snapshots of the cut-off backup = %+v, %v", res, err)
		}
		te.write(t, siteDir(slug, "blog"), map[string]string{"index.html": "after"})
		goOn()
	})
	if rec := te.runOf(t, job); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	data := "/srv/racksail/backups/offsite/data/"
	if !te.exists(data+simContent([]byte("after"))) || te.exists(data+simContent([]byte("before"))) {
		t.Error("the backup holds what was there before the power was gone")
	}
	left, err := agent.TakenSnapshots(ctx, te.Agent)
	if err != nil || slices.ContainsFunc(left, func(s agent.TakenSnapshot) bool { return strings.HasPrefix(s.Label, labelRun) }) {
		t.Errorf("the backup left %+v, %v", left, err)
	}
}

// hanging is a server whose agent doesn't answer one operation before whoever
// asks gives up.
type hanging struct {
	*agent.Local
	op    string
	asked func()
}

// hangs joins a server to the cluster whose agent doesn't answer an operation
// until answers is called.
func (te *testEnv) hangs(t *testing.T, op string) (srv store.ID, client *agent.Local, asked <-chan struct{}, answers func()) {
	t.Helper()
	te.TurnOn(t, "cluster")
	m, addr := newMachine(), te.nextAddress()
	client = agent.NewLocal(m.Backend(), quiet)
	te.answers(client, m)
	waits := make(chan struct{})
	srv = te.join("web2", addr, hanging{client, op, sync.OnceFunc(func() { close(waits) })})
	return srv, client, waits, func() {
		te.cluster.Join(capabilities.ClusterServer{ID: srv, Name: "web2", Address: addr, Online: true}, client)
	}
}

func (h hanging) Call(ctx context.Context, op string, input json.RawMessage, opts agent.CallOptions) (json.RawMessage, error) {
	if op != h.op {
		return h.Local.Call(ctx, op, input, opts)
	}
	h.asked()
	<-ctx.Done()
	return nil, ctx.Err()
}

// Checks, snapshots and copies that the panel stopped under are done once it is
// back, and none of them is said to have failed.
func TestWhatThePanelStoppedUnderIsDoneAfterIt(t *testing.T) {
	for name, starts := range map[string]func(t *testing.T, te *testEnv) (kind, action string, id store.ID, waits <-chan struct{}, goOn func()){
		"check": func(t *testing.T, te *testEnv) (string, string, store.ID, <-chan struct{}, func()) {
			te.key(t)
			scope, _ := te.account(t)
			te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
			dest := te.destination(t, "offsite")
			te.nightly(t, scope, dest.ID)
			waits, goOn := heldUp(t, "check", "offsite")
			return Destination.Name(), "check", dest.ID, waits, goOn
		},
		"prune": func(t *testing.T, te *testEnv) (string, string, store.ID, <-chan struct{}, func()) {
			te.key(t)
			scope, _ := te.account(t)
			te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
			dest := te.destination(t, "offsite")
			te.nightly(t, scope, dest.ID)
			waits, goOn := heldUp(t, "prune", "offsite")
			return Destination.Name(), "prune", dest.ID, waits, goOn
		},
		"snapshot": func(t *testing.T, te *testEnv) (string, string, store.ID, <-chan struct{}, func()) {
			srv, client, waits, answers := te.hangs(t, agent.SnapshotPaths.Name())
			scope, _ := te.accountOn(t, srv, client)
			te.siteOn(t, scope, srv, client, "blog", map[string]string{"index.html": "hello"})
			id := store.NewID(Schedule.Info().Prefix)
			te.MustApply(t, changeset.Request{Title: "Snapshot hourly", Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Schedule.Name(), ID: id, Scope: store.ServerScope(),
				Spec: modulestest.JSON(t, ScheduleSpec{Name: "hourly", Target: Target{Accounts: []store.ID{scope.ID}}, Keep: Retention{Last: 2}})}}})
			return Schedule.Name(), "snapshot", id, waits, answers
		},
		"copy": func(t *testing.T, te *testEnv) (string, string, store.ID, <-chan struct{}, func()) {
			srv, _, waits, answers := te.hangs(t, agent.EnsureDir.Name())
			scope, _ := te.account(t)
			te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
			id := store.NewID(Replication.Info().Prefix)
			te.MustApply(t, changeset.Request{Title: "Copy", Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Replication.Name(), ID: id, Scope: store.ServerScope(),
				Spec: modulestest.JSON(t, ReplicationSpec{Name: "spare", Target: Target{Accounts: []store.ID{scope.ID}}, To: srv})}}})
			return Replication.Name(), "replicate", id, waits, answers
		},
	} {
		t.Run(name, func(t *testing.T) {
			te := newEnv(t)
			kind, action, id, waits, goOn := starts(t, te)
			job := te.actionStarts(t, kind, action, id)
			soon(t, "the "+name, waits)
			te.Restart(t, goOn)
			if j := te.wait(t, job); j.State != jobs.StateSucceeded {
				t.Errorf("after the restart its job = %s, %+v", j.State, j.Error)
			}
			te.quietly(t)
		})
	}
}

// Work that waits when the panel stops is done once it is back. Turning
// Backups off ends it.
func TestWhatWaitedIsDoneAfterARestart(t *testing.T) {
	for name, off := range map[string]bool{"the panel restarts": false, "backups are turned off": true} {
		t.Run(name, func(t *testing.T) {
			te := newEnv(t)
			te.key(t)
			scope, _ := te.account(t)
			te.site(t, scope, "blog", map[string]string{"index.html": "hello"})
			dest := te.destination(t, "offsite")
			pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
			release, err := te.m.hold(ctx, nil, alone("policy", pol.ID))
			if err != nil {
				t.Fatal(err)
			}
			job := te.actionStarts(t, Policy.Name(), "run", pol.ID)
			if off {
				te.TurnOff(t, "backups")
				if j := te.wait(t, job); j.State != jobs.StateCanceled {
					t.Errorf("once backups were off the job = %s, %+v", j.State, j.Error)
				}
				release()
				return
			}
			te.Restart(t, release)
			if rec := te.runOf(t, job); rec.Outcome != OutcomeSucceeded || rec.Destinations[0].Snapshots != 1 {
				t.Errorf("the backup = %+v", rec)
			}
			te.quietly(t)
		})
	}
}
