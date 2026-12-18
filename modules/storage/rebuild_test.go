package storage

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// parityRuns stands in for racksail parity-run, as the simulator runs it,
// noting what it was asked to do and ending a rebuild as told.
type parityRuns struct {
	mu  sync.Mutex
	ran []string
	// fix is what each rebuild ends with, in turn; one that isn't told
	// runs as the simulator does.
	fix []int
}

func (p *parityRuns) install(m *sim.Machine) {
	m.SetProgram("/usr/bin/racksail", func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		if len(cmd.Args) == 0 || cmd.Args[0] != "parity-run" {
			return system.Output{ExitCode: 1, Stderr: []byte("only parity-run runs here\n")}, nil
		}
		p.mu.Lock()
		p.ran = append(p.ran, strings.Join(cmd.Args[1:], " "))
		code := -1
		if slices.Contains(cmd.Args, "fix") && len(p.fix) > 0 {
			code, p.fix = p.fix[0], p.fix[1:]
		}
		p.mu.Unlock()
		if code >= 0 {
			out := system.Output{ExitCode: code}
			if code == 0 {
				return out, nil
			}
			return out, &system.ExitError{Program: "racksail", ExitCode: code}
		}
		return simulateParityRun(ctx, m, cmd)
	})
}

// runs are the runs asked for that begin with what is given.
func (p *parityRuns) runs(prefix string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, r := range p.ran {
		if strings.HasPrefix(r, prefix) {
			out = append(out, r)
		}
	}
	return out
}

// held reads the disks the agent holds a pool's syncs for.
func held(t *testing.T, e *modulestest.Env, pool string) []string {
	t.Helper()
	data, err := e.Machine.Backend().Files.ReadFile(context.Background(), system.SnapraidRebuildPath(pool), 4096)
	if errors.Is(err, system.ErrNotFound) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return system.SnapraidHeld(system.ParseSnapraidRebuild(data))
}

// builtParityPool makes a parity pool of two data disks and a parity disk
// and builds its parity.
func builtParityPool(t *testing.T, e *modulestest.Env) store.ID {
	t.Helper()
	media := createPool(t, PoolSpec{Name: "media", Type: TypeParity, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}, {Serial: "P0001", Role: RoleParity}}})
	e.MustApply(t, changeset.Request{Title: "Media", Changes: []changeset.Change{media}})
	resync(t, e, media.ID)
	if p := getPool(t, e, media.ID); !p.Status.ParityBuilt || p.Status.Health != HealthHealthy {
		t.Fatalf("the pool's status: %+v", p.Status)
	}
	return media.ID
}

func replaceJob(t *testing.T, cs *changeset.ChangeSet) store.ID {
	t.Helper()
	var out ReplaceOutput
	if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil || out.Job == "" {
		t.Fatalf("output %s: %v", cs.Changes[0].Output, err)
	}
	return out.Job
}

// The first build of a pool's parity covers the parity disks it had as it
// began, and SnapRAID won't sync a level it didn't build, so a parity disk
// joins once that build is done, and is built as a new level.
func TestParityDiskJoinsOnceTheFirstBuildIsDone(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8), hdd("sdd", "P0002", 8))
	var stopping atomic.Bool
	stopping.Store(true)
	var mu sync.Mutex
	var fixes []string
	e.Machine.SetProgram("/usr/bin/racksail", func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		if slices.Contains(cmd.Args, "fix") {
			mu.Lock()
			fixes = append(fixes, strings.Join(cmd.Args[1:], " "))
			mu.Unlock()
		}
		if stopping.Load() && slices.Contains(cmd.Args, "sync") {
			// Told to stop, as the server shuts down.
			return system.Output{ExitCode: system.SnapraidStopped}, &system.ExitError{Program: "racksail", ExitCode: system.SnapraidStopped}
		}
		return simulateParityRun(ctx, m, cmd)
	})
	media := createPool(t, PoolSpec{Name: "media", Type: TypeParity, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	e.MustApply(t, changeset.Request{Title: "Media", Changes: []changeset.Change{media}})
	second := changeset.Request{Title: "Second parity", Changes: []changeset.Change{action(media.ID, Pool.Name(), "add_disk", AddDiskInput{Serial: "P0002", Role: RoleParity, Confirm: "P0002"})}}
	e.MustApply(t, changeset.Request{Title: "Parity", Changes: []changeset.Change{action(media.ID, Pool.Name(), "add_disk", AddDiskInput{Serial: "P0001", Role: RoleParity, Confirm: "P0001"})}})
	resync(t, e, media.ID)
	if p := getPool(t, e, media.ID); p.Status.ParityBuilt {
		t.Fatalf("built by a sync that stopped: %+v", p.Status.Parity)
	}
	if _, err := e.Submit(t, second); !errors.Is(err, ErrBusy) {
		t.Fatalf("a second parity disk while the first is built: %v", err)
	}
	stopping.Store(false)
	resync(t, e, media.ID)
	if p := getPool(t, e, media.ID); !p.Status.ParityBuilt {
		t.Fatalf("not built once the sync could end: %+v", p.Status.Parity)
	}
	e.MustApply(t, second)
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(fixes, []string{"--lock media -- fix -d 2-parity"}) {
		t.Errorf("the second level was built by %q", fixes)
	}
	if h := held(t, e, "media"); len(h) != 0 {
		t.Errorf("still holding %q once it was built", h)
	}
}

// A first build that fails because the parity disk has no room for the
// parity of all the files says why, and isn't started again with every
// look at the pool.
func TestParityBuildWithoutRoom(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8))
	var mu sync.Mutex
	syncs := 0
	e.Machine.SetProgram("/usr/bin/racksail", func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		if slices.Contains(cmd.Args, "sync") {
			mu.Lock()
			syncs++
			mu.Unlock()
			return system.Output{ExitCode: system.SnapraidNoRoom}, &system.ExitError{Program: "racksail", ExitCode: system.SnapraidNoRoom}
		}
		return simulateParityRun(ctx, m, cmd)
	})
	media := createPool(t, PoolSpec{Name: "media", Type: TypeParity, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	e.MustApply(t, changeset.Request{Title: "Media", Changes: []changeset.Change{media}})
	e.MustApply(t, changeset.Request{Title: "Parity", Changes: []changeset.Change{action(media.ID, Pool.Name(), "add_disk", AddDiskInput{Serial: "P0001", Role: RoleParity, Confirm: "P0001"})}})
	for range 3 {
		resync(t, e, media.ID)
	}
	p := getPool(t, e, media.ID)
	if !slices.Equal(p.Status.Problems, []string{"parity_full"}) || p.Status.Health != HealthDegraded || p.Status.ParityBuilt {
		t.Errorf("after a build without room: %+v, parity %+v", p.Status, p.Status.Parity)
	}
	if !strings.Contains(p.Status.Message, "no room for the parity of all the files") {
		t.Errorf("says %q", p.Status.Message)
	}
	mu.Lock()
	defer mu.Unlock()
	if syncs != 1 {
		t.Errorf("the build ran %d times, want once", syncs)
	}
}

// A rebuild told to stop, as the server shuts down, ends as if it had
// rebuilt all, and a sync after it would give up the parity of the files
// not rebuilt yet. So the pool's syncs wait, and the rebuild goes on a
// minute later until it came to its end.
func TestParityRebuildThatIsStoppedGoesOn(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8), hdd("sdd", "M0004", 4))
	runs := &parityRuns{fix: []int{system.SnapraidStopped}}
	runs.install(e.Machine)
	media := builtParityPool(t, e)
	if err := e.Machine.RemoveDisk("sdb"); err != nil {
		t.Fatal(err)
	}
	resync(t, e, media)
	syncs := len(runs.runs("--lock media -- sync"))
	cs := e.MustApply(t, changeset.Request{Title: "Replace", Changes: []changeset.Change{action(media, Pool.Name(), "replace_disk", ReplaceDiskInput{Serial: "H0002", With: "M0004", Confirm: "M0004"})}})
	if job := waitJob(t, e, replaceJob(t, cs)); job.State != jobs.StateSucceeded {
		t.Fatalf("the replacement job: %+v", job)
	}
	if fixes := runs.runs("--lock media -- fix"); len(fixes) != 2 || fixes[0] != "--lock media -- fix -d disk2" {
		t.Fatalf("rebuilt with %q", fixes)
	}
	// Each sync the pool's units ran while the disk was held ended at once;
	// the one after the rebuild came last.
	all := runs.runs("--lock media -- ")
	if all[len(all)-1] != "--lock media -- sync" || len(runs.runs("--lock media -- sync")) <= syncs {
		t.Fatalf("ran %q", all)
	}
	if h := held(t, e, "media"); len(h) != 0 {
		t.Errorf("the pool's syncs are held for %q", h)
	}
	resync(t, e, media)
	if p := getPool(t, e, media); p.Status.Health != HealthHealthy || p.Status.Rebuild != nil {
		t.Fatalf("after the replacement: %+v", p.Status)
	}
}

// A parity disk that is replaced has its parity built anew from the data,
// as does a parity level a disk added to a pool whose parity was built
// brings: syncs only bring the levels SnapRAID has up to date.
func TestParityDiskReplacementAndNewLevel(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8), hdd("sdd", "P0002", 8), hdd("sde", "P0003", 8))
	runs := &parityRuns{}
	runs.install(e.Machine)
	media := builtParityPool(t, e)

	cs := e.MustApply(t, changeset.Request{Title: "Second parity", Changes: []changeset.Change{action(media, Pool.Name(), "add_disk", AddDiskInput{Serial: "P0002", Role: RoleParity, Confirm: "P0002"})}})
	list, _, err := e.Queue.List(context.Background(), jobs.Filter{Type: JobReplace, Resource: media, Limit: 10})
	if err != nil || len(list) != 1 || list[0].Title != "Build the parity of the pool media on P0002" {
		t.Fatalf("jobs %+v, %v after %s", list, err, cs.Changes[0].Output)
	}
	if job := waitJob(t, e, list[0].ID); job.State != jobs.StateSucceeded {
		t.Fatalf("the job that builds the new level: %+v %+v", job, job.Error)
	}
	if fixes := runs.runs("--lock media -- fix"); !slices.Equal(fixes, []string{"--lock media -- fix -d 2-parity"}) {
		t.Fatalf("built with %q", fixes)
	}
	if ev := eventsOf(t, e, EventPoolRebuilt); len(ev) != 1 || ev[0].Message != "The parity of the pool media on P0002 is built." {
		t.Errorf("events %+v", ev)
	}

	if err := e.Machine.RemoveDisk("sdc"); err != nil {
		t.Fatal(err)
	}
	resync(t, e, media)
	cs = e.MustApply(t, changeset.Request{Title: "Replace", Changes: []changeset.Change{action(media, Pool.Name(), "replace_disk", ReplaceDiskInput{Serial: "P0001", With: "P0003", Confirm: "P0003"})}})
	if job := waitJob(t, e, replaceJob(t, cs)); job.State != jobs.StateSucceeded || job.Title != "Build the parity of the pool media on P0003" {
		t.Fatalf("the replacement job: %+v", job)
	}
	if fixes := runs.runs("--lock media -- fix"); len(fixes) != 2 || fixes[1] != "--lock media -- fix -d parity" {
		t.Fatalf("rebuilt with %q", fixes)
	}
	resync(t, e, media)
	if p := getPool(t, e, media); p.Status.Health != HealthHealthy || p.Status.Redundancy != 2 || len(held(t, e, "media")) != 0 {
		t.Fatalf("after the replacement: %+v, holding %q", p.Status, held(t, e, "media"))
	}
}

// A rebuild that came to its end without giving back all lets the pool's
// parity be brought up to date: SnapRAID renamed the files it couldn't
// give back, and waiting longer saves none of them. The job says so.
func TestParityRebuildThatCouldntGiveBackAll(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8), hdd("sdd", "M0004", 4))
	runs := &parityRuns{fix: []int{system.SnapraidPartial}}
	runs.install(e.Machine)
	media := builtParityPool(t, e)
	if err := e.Machine.RemoveDisk("sdb"); err != nil {
		t.Fatal(err)
	}
	resync(t, e, media)
	cs := e.MustApply(t, changeset.Request{Title: "Replace", Changes: []changeset.Change{action(media, Pool.Name(), "replace_disk", ReplaceDiskInput{Serial: "H0002", With: "M0004", Confirm: "M0004"})}})
	job := waitJob(t, e, replaceJob(t, cs))
	if job.State != jobs.StateSucceeded || !strings.Contains(job.Progress.Message, ".unrecoverable") {
		t.Fatalf("the replacement job: %+v", job)
	}
	var out RebuildEvent
	if err := json.Unmarshal(job.Result, &out); err != nil || !out.Unrecovered {
		t.Errorf("result %s: %v", job.Result, err)
	}
	ev := eventsOf(t, e, EventPoolRebuilt)
	if len(ev) != 1 || ev[0].Severity != events.SeverityWarning || !strings.Contains(ev[0].Message, ".unrecoverable") {
		t.Errorf("events %+v", ev)
	}
	if h := held(t, e, "media"); len(h) != 0 {
		t.Errorf("the pool's syncs are held for %q", h)
	}
	if fixes := runs.runs("--lock media -- fix"); len(fixes) != 1 {
		t.Errorf("rebuilt with %q", fixes)
	}
}

// A disk whose rebuild holds the pool's syncs and that no job follows, as
// when the panel's database came back from a backup without it, shows on
// the pool, which won't sync or scrub, and gets a job.
func TestParityHoldThatNoJobFollows(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8))
	runs := &parityRuns{fix: []int{1}}
	runs.install(e.Machine)
	media := builtParityPool(t, e)
	if _, err := agent.HoldForRebuild.Call(ctx, e.Agent, agent.RebuildInput{Pool: "media", Disk: "disk2"}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	// The reconcile that first sees the hold leaves it to the change that
	// made it.
	if err := e.Runner.Resync(ctx, media); err != nil {
		t.Fatal(err)
	}
	p := getPool(t, e, media)
	if p.Status.Health != HealthDegraded || !slices.Contains(p.Status.Problems, "rebuild_waiting") || p.Status.Rebuild == nil || p.Status.Rebuild.Action != "fix" {
		t.Fatalf("with a rebuild that isn't running: %+v", p.Status)
	}
	if list, _, _ := e.Queue.List(ctx, jobs.Filter{Type: JobReplace, Resource: media, Limit: 10}); len(list) != 0 {
		t.Fatalf("jobs %+v", list)
	}
	for _, name := range []string{"sync", "scrub"} {
		if _, err := e.Submit(t, changeset.Request{Title: name, Changes: []changeset.Change{action(media, Pool.Name(), name, nil)}}); err == nil || !strings.Contains(err.Error(), "being rebuilt from parity") {
			t.Errorf("%s while a disk is being rebuilt: %v", name, err)
		}
	}
	// The next one starts a job, whose rebuild fails the first time; a
	// failed job is retried by someone, not started again by itself.
	if err := e.Runner.Resync(ctx, media); err != nil {
		t.Fatal(err)
	}
	list, _, err := e.Queue.List(ctx, jobs.Filter{Type: JobReplace, Resource: media, Limit: 10})
	if err != nil || len(list) != 1 || list[0].Title != "Rebuild the pool media onto H0002" {
		t.Fatalf("jobs %+v, %v", list, err)
	}
	if job := waitJob(t, e, list[0].ID); job.State != jobs.StateFailed {
		t.Fatalf("the job whose rebuild failed: %+v", job)
	}
	resync(t, e, media)
	if list, _, _ := e.Queue.List(ctx, jobs.Filter{Type: JobReplace, Resource: media, Limit: 10}); len(list) != 1 || !slices.Equal(held(t, e, "media"), []string{"disk2"}) {
		t.Fatalf("after the job failed: jobs %+v, holding %q", list, held(t, e, "media"))
	}
	retry, err := e.Queue.Retry(ctx, list[0].ID, jobs.RetryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if job := waitJob(t, e, retry.ID); job.State != jobs.StateSucceeded {
		t.Fatalf("the job retried: %+v", job)
	}
	resync(t, e, media)
	if p := getPool(t, e, media); p.Status.Health != HealthHealthy || len(p.Status.Problems) != 0 || len(held(t, e, "media")) != 0 {
		t.Fatalf("after the rebuild: %+v, holding %q", p.Status, held(t, e, "media"))
	}
}

// A parity level the pool gives up while it is being built isn't built any
// more, and the pool's syncs don't wait for it.
func TestParityLevelGivenUpWhileItIsBuilt(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8), hdd("sdd", "P0002", 8))
	// Each rebuild is told to stop, so the build never comes to its end.
	runs := &parityRuns{fix: slices.Repeat([]int{system.SnapraidStopped}, 1000)}
	runs.install(e.Machine)
	media := builtParityPool(t, e)
	// The job that builds the level doesn't end, so nothing waits for it.
	apply := func(req changeset.Request) {
		t.Helper()
		if cs, err := e.Submit(t, req); err != nil || cs.State != changeset.StateApplied {
			t.Fatalf("%s: %+v, %v", req.Title, cs, err)
		}
	}
	apply(changeset.Request{Title: "Second parity", Changes: []changeset.Change{action(media, Pool.Name(), "add_disk", AddDiskInput{Serial: "P0002", Role: RoleParity, Confirm: "P0002"})}})
	if h := held(t, e, "media"); !slices.Equal(h, []string{"2-parity"}) {
		t.Fatalf("holding %q", h)
	}
	for len(runs.runs("--lock media -- fix")) < 2 {
		time.Sleep(10 * time.Millisecond)
	}
	apply(changeset.Request{Title: "Without it", Changes: []changeset.Change{action(media, Pool.Name(), "remove_disk", RemoveDiskInput{Serial: "P0002", Confirm: "media"})}})
	if h := held(t, e, "media"); len(h) != 0 {
		t.Fatalf("holding %q once the level is given up", h)
	}
	list, _, err := e.Queue.List(context.Background(), jobs.Filter{Type: JobReplace, Resource: media, Limit: 10})
	if err != nil || len(list) != 1 {
		t.Fatalf("jobs %+v, %v", list, err)
	}
	if job := waitJob(t, e, list[0].ID); job.State != jobs.StateFailed {
		t.Errorf("the job that built the level given up: %+v", job)
	}
	e.MustApply(t, changeset.Request{Title: "Sync", Changes: []changeset.Change{action(media, Pool.Name(), "sync", nil)}})
}
