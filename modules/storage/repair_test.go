package storage

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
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

// markDamaged writes files on a parity pool's data disks and marks blocks
// of them damaged in the pool's content files, as a scrub that found them
// so would have.
func markDamaged(t *testing.T, e *modulestest.Env, pool string, marks ...simMark) {
	t.Helper()
	ctx := context.Background()
	files := e.Machine.Backend().Files
	cfg, err := readSnapraidConfig(ctx, files, system.SnapraidConfigPath(pool))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range marks {
		i := slices.Index(cfg.names, k.disk)
		if i < 0 {
			t.Fatalf("the pool %s has no disk %s", pool, k.disk)
		}
		if err := files.WriteFile(ctx, cfg.data[i]+"/"+k.path, []byte("frames"), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeSimMarks(ctx, files, cfg, marks); err != nil {
		t.Fatal(err)
	}
}

func repairJob(t *testing.T, cs *changeset.ChangeSet) store.ID {
	t.Helper()
	var out RepairOutput
	if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil || out.Job == "" {
		t.Fatalf("output %s: %v", cs.Changes[0].Output, err)
	}
	return out.Job
}

// fileNames are files as disk:path.
func fileNames(f system.SnapraidFiles) []string {
	var out []string
	for _, file := range f.Files {
		out = append(out, file.Disk+":"+file.Path)
	}
	return out
}

// exists reports whether a file is on the simulated server.
func exists(t *testing.T, e *modulestest.Env, path string) bool {
	t.Helper()
	_, err := e.Machine.Backend().Files.Stat(context.Background(), path)
	return err == nil
}

// A scrub that finds damaged blocks names the files they are blocks of on
// the pool's page, and the repair rewrites them from parity: a file the
// parity can give back is whole again, and one it can't is renamed with
// .unrecoverable added to its name, which the job and its event name. The
// scrub in the repair takes the marks off what it set right; those of the
// renamed file go once a sync takes it for deleted.
func TestRepairDamagedFiles(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8))
	media := builtParityPool(t, e)
	markDamaged(t, e, "media", simMark{disk: "disk1", path: "film.mkv"}, simMark{disk: "disk2", path: "show.mkv", lost: true})
	resync(t, e, media)
	p := getPool(t, e, media)
	if p.Status.Parity == nil || p.Status.Parity.Errors != 2 || !slices.Contains(p.Status.Problems, "parity_errors") || p.Status.Parity.Damaged != nil {
		t.Fatalf("with damaged blocks no scrub found yet: %+v", p.Status)
	}

	e.MustApply(t, changeset.Request{Title: "Scrub", Changes: []changeset.Change{action(media, Pool.Name(), "scrub", nil)}})
	resync(t, e, media)
	d := getPool(t, e, media).Status.Parity.Damaged
	if d == nil || d.Blocks != 2 || d.Files.Count != 2 || !slices.Equal(fileNames(d.Files), []string{"disk1:film.mkv", "disk2:show.mkv"}) {
		t.Fatalf("the damaged files after the scrub: %+v", d)
	}

	cs := e.MustApply(t, changeset.Request{Title: "Repair", Changes: []changeset.Change{action(media, Pool.Name(), "repair", nil)}})
	job := waitJob(t, e, repairJob(t, cs))
	if job.State != jobs.StateSucceeded || job.Title != "Repair the damaged files of the pool media" ||
		job.Progress.Message != "Repaired 1 file, rewriting 1 block from parity; 1 file couldn't be repaired and now ends in .unrecoverable" {
		t.Fatalf("the repair job: %+v %+v", job, job.Error)
	}
	lines, err := e.Queue.Logs(context.Background(), job.ID)
	if err != nil || len(lines) != 2 || lines[0].Message != "repaired 1 file, rewriting 1 block from parity" ||
		lines[1].Level != "WARN" || lines[1].Message != "show.mkv on disk2 couldn't be repaired, so it was renamed show.mkv.unrecoverable; restore it from a backup" ||
		lines[1].Attrs["file"] != "show.mkv.unrecoverable" || lines[1].Attrs["disk"] != "disk2" {
		t.Errorf("the repair job's log: %+v, %v", lines, err)
	}
	var out RepairEvent
	if err := json.Unmarshal(job.Result, &out); err != nil || out.Pool != "media" || out.Fixed != 1 || out.Left != 0 ||
		!slices.Equal(fileNames(out.Recovered), []string{"disk1:film.mkv"}) || !slices.Equal(fileNames(out.Unrecoverable), []string{"disk2:show.mkv"}) {
		t.Errorf("result %s: %v", job.Result, err)
	}
	ev := eventsOf(t, e, EventPoolRepaired)
	if len(ev) != 1 || ev[0].Severity != events.SeverityWarning || ev[0].Message != "The repair of the pool media repaired 1 file, but the parity couldn't give back 1: show.mkv.unrecoverable on disk2. Restore it from a backup." {
		t.Errorf("events %+v", ev)
	}
	if !exists(t, e, "/mnt/racksail/media.disk1/film.mkv") || exists(t, e, "/mnt/racksail/media.disk2/show.mkv") || !exists(t, e, "/mnt/racksail/media.disk2/show.mkv.unrecoverable") {
		t.Error("the repair didn't rename only the file it couldn't repair")
	}
	resync(t, e, media)
	par := getPool(t, e, media).Status.Parity
	if par.Repair != "idle" || par.Repaired == nil || par.Repaired.Recovered.Count != 1 || par.Repaired.Unrecoverable.Count != 1 || par.Damaged == nil || par.Damaged.Files.Count != 0 {
		t.Fatalf("after the repair: %+v", par)
	}
	if par.Errors != 1 {
		t.Errorf("the renamed file's block isn't marked any more before a sync: %d errors", par.Errors)
	}
	// Repairing again would only make the renamed file from parity again,
	// under its own name.
	if _, err := e.Submit(t, changeset.Request{Title: "Repair", Changes: []changeset.Change{action(media, Pool.Name(), "repair", nil)}}); !ErrSyncFirst.Is(err) {
		t.Errorf("a repair before a sync took the renamed file for deleted: %v", err)
	}

	e.MustApply(t, changeset.Request{Title: "Sync", Changes: []changeset.Change{action(media, Pool.Name(), "sync", nil)}})
	resync(t, e, media)
	if p := getPool(t, e, media); p.Status.Parity.Errors != 0 || p.Status.Health != HealthHealthy {
		t.Fatalf("after the sync: %+v", p.Status)
	}
	if _, err := e.Submit(t, changeset.Request{Title: "Repair", Changes: []changeset.Change{action(media, Pool.Name(), "repair", nil)}}); !ErrNoDamage.Is(err) {
		t.Errorf("a repair with nothing damaged: %v", err)
	}
}

// A repair needs a parity pool whose parity was built and every disk of
// it, and SnapRAID knowing of damaged blocks.
func TestRepairRefused(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8), hdd("sdd", "B0001", 4))
	tank := createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "B0001"}}})
	e.MustApply(t, changeset.Request{Title: "Tank", Changes: []changeset.Change{tank}})
	repair := func(id store.ID) error {
		_, err := e.Submit(t, changeset.Request{Title: "Repair", Changes: []changeset.Change{action(id, Pool.Name(), "repair", nil)}})
		return err
	}
	if err := repair(tank.ID); !ErrNotForType.Is(err) {
		t.Errorf("repairing a Btrfs pool: %v", err)
	}
	media := builtParityPool(t, e)
	if err := repair(media); !ErrNoDamage.Is(err) {
		t.Errorf("repairing a pool with nothing damaged: %v", err)
	}
	markDamaged(t, e, "media", simMark{disk: "disk1", path: "film.mkv"})
	if err := e.Machine.RemoveDisk("sdb"); err != nil {
		t.Fatal(err)
	}
	resync(t, e, media)
	if err := repair(media); !ErrBusy.Is(err) || !strings.Contains(err.Error(), "H0002") {
		t.Errorf("repairing without a disk: %v", err)
	}
}

// A repair told to stop, as the server shuts down, goes on a minute later
// until it came to its end, and the job reports the repair that did.
func TestRepairThatIsStoppedGoesOn(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8))
	var repairs atomic.Int32
	e.Machine.SetProgram("/usr/bin/racksail", func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		if slices.Contains(cmd.Args, "repair") && repairs.Add(1) == 1 {
			noteSim(ctx, m, "media", system.SnapraidRepairNote, system.SnapraidRepair{Finished: time.Now(), Stopped: true})
			return system.Output{ExitCode: system.SnapraidStopped}, &system.ExitError{Program: "racksail", ExitCode: system.SnapraidStopped}
		}
		return simulateParityRun(ctx, m, cmd)
	})
	media := builtParityPool(t, e)
	markDamaged(t, e, "media", simMark{disk: "disk2", path: "film.mkv"})
	resync(t, e, media)
	cs := e.MustApply(t, changeset.Request{Title: "Repair", Changes: []changeset.Change{action(media, Pool.Name(), "repair", nil)}})
	job := waitJob(t, e, repairJob(t, cs))
	if job.State != jobs.StateSucceeded || repairs.Load() != 2 {
		t.Fatalf("the repair job after %d repairs: %+v %+v", repairs.Load(), job, job.Error)
	}
	lines, err := e.Queue.Logs(context.Background(), job.ID)
	if err != nil || len(lines) != 1 || lines[0].Message != "repaired 1 file, rewriting 1 block from parity" {
		t.Errorf("the repair job's log: %+v, %v", lines, err)
	}
	var out RepairEvent
	if err := json.Unmarshal(job.Result, &out); err != nil || !slices.Equal(fileNames(out.Recovered), []string{"disk2:film.mkv"}) || out.Unrecoverable.Count != 0 {
		t.Errorf("result %s: %v", job.Result, err)
	}
	if ev := eventsOf(t, e, EventPoolRepaired); len(ev) != 1 || ev[0].Severity != events.SeverityInfo {
		t.Errorf("events %+v", ev)
	}
	resync(t, e, media)
	if p := getPool(t, e, media); p.Status.Parity.Errors != 0 || p.Status.Health != HealthHealthy {
		t.Errorf("after the repair: %+v", p.Status)
	}
}

// While one of the pool's runs holds SnapRAID's lock, SnapRAID isn't
// asked, so the damaged blocks it counted last stay counted, and the pool
// stays degraded rather than healthy until the run ends.
func TestObservePoolKeepsDamageWhileARunHoldsTheLock(t *testing.T) {
	spec := PoolSpec{Name: "media", Type: TypeParity, Disks: []PoolDisk{{Serial: "H0001", Slot: "disk1"}, {Serial: "P0001", Role: RoleParity, Slot: "parity1"}}}
	st := PoolStatus{Parity: &agent.ParityReport{Sync: "idle", Scrub: "idle", Repair: "idle", Errors: 3}}
	for _, running := range []agent.ParityReport{{Sync: "running"}, {Scrub: "running"}, {Repair: "running"}} {
		observePool(&st, spec, agent.PoolState{Mounted: true, Parity: &running}, nil, time.Now(), defaultSettingsSpec)
		if st.Parity.Errors != 3 || !slices.Contains(st.Problems, "parity_errors") || st.Health == HealthHealthy {
			t.Fatalf("while %+v: %+v", running, st)
		}
	}
	observePool(&st, spec, agent.PoolState{Mounted: true, Parity: &agent.ParityReport{Sync: "idle", Scrub: "idle", Repair: "idle"}}, nil, time.Now(), defaultSettingsSpec)
	if st.Parity.Errors != 0 || slices.Contains(st.Problems, "parity_errors") {
		t.Fatalf("once SnapRAID found nothing: %+v", st)
	}
}

// A repair after one that renamed files waits for a sync, unless a sync or
// a scrub found damage since, or the last repair didn't come to its end.
func TestRenamedSinceSync(t *testing.T) {
	at := time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC)
	renamed := system.SnapraidFiles{Files: []system.SnapraidFile{{Disk: "disk2", Path: "show.mkv"}}, Count: 1}
	repaired := func(r system.SnapraidRepair) *system.SnapraidRepair {
		r.Finished = at
		return &r
	}
	for name, c := range map[string]struct {
		p    agent.ParityReport
		want bool
	}{
		"no repair yet":               {agent.ParityReport{Errors: 1}, false},
		"renamed, nothing since":      {agent.ParityReport{Errors: 1, Repaired: repaired(system.SnapraidRepair{Unrecoverable: renamed}), Damaged: &system.SnapraidDamage{Checked: at}}, true},
		"renamed, no note of damage":  {agent.ParityReport{Errors: 1, Repaired: repaired(system.SnapraidRepair{Unrecoverable: renamed})}, true},
		"renamed, damage found since": {agent.ParityReport{Errors: 2, Repaired: repaired(system.SnapraidRepair{Unrecoverable: renamed}), Damaged: &system.SnapraidDamage{Checked: at.Add(time.Hour), Blocks: 1}}, false},
		"nothing renamed":             {agent.ParityReport{Errors: 1, Repaired: repaired(system.SnapraidRepair{Left: 1}), Damaged: &system.SnapraidDamage{Checked: at}}, false},
		"stopped":                     {agent.ParityReport{Errors: 1, Repaired: repaired(system.SnapraidRepair{Stopped: true, Unrecoverable: renamed})}, false},
		"failed":                      {agent.ParityReport{Errors: 1, Repaired: repaired(system.SnapraidRepair{Failed: "SnapRAID's check of the repaired blocks didn't come to its end", Unrecoverable: renamed})}, false},
	} {
		if got := renamedSinceSync(&c.p); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
