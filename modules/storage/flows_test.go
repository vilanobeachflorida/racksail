package storage

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// newModule starts an environment as newEnv does and returns the module
// too, for the tests that ask it what the panel shows.
func newModule(t *testing.T) (*modulestest.Env, *Module) {
	t.Helper()
	m := New()
	e := modulestest.New(t, modulestest.Options{}, m)
	e.TurnOn(t, "storage")
	return e, m
}

// fastMachine is a simulated server whose clock runs two hours a second,
// so the work that takes hours on a server, such as a burn-in or a
// rebuild, ends while a test waits.
func fastMachine() *sim.Machine {
	start := time.Now()
	return sim.New(sim.Options{Clock: func() time.Time { return start.Add(time.Since(start) * 7200) }})
}

func zfsProblems(st ZFSState) []string {
	var out []string
	for _, p := range st.Problems {
		out = append(out, p.Code)
	}
	return out
}

// waitJob waits for a job of the module to end and returns it.
func waitJob(t *testing.T, e *modulestest.Env, id store.ID) *jobs.Job {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	job, err := e.Queue.Wait(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	return job
}

// resync has the module's reconcilers run again, as the periodic resync does.
func resync(t *testing.T, e *modulestest.Env, ids ...store.ID) {
	t.Helper()
	for _, id := range ids {
		if err := e.Runner.Reconcile(context.Background(), id, nil); err != nil {
			t.Fatal(err)
		}
	}
	e.Settle(t)
}

func eventsOf(t *testing.T, e *modulestest.Env, typ string) []events.Event {
	t.Helper()
	list, _, err := e.Events.QueryEvents(context.Background(), events.Query{Types: []string{typ}, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// A file that is being downloaded while the parity is worked out is left to
// the next sync: nothing has failed, the pool's parity counts as built and
// it isn't started again with every look at the pool.
func TestParityWhileAFileIsDownloaded(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, modulestest.Options{})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8))
	media := createPool(t, PoolSpec{Name: "media", Type: TypeParity, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	e.MustApply(t, changeset.Request{Title: "Media pool", Changes: []changeset.Change{media}})
	const film = "/mnt/racksail/media.disk1/film.mkv"
	files := e.Machine.Backend().Files
	if err := files.WriteFile(ctx, film+".part", []byte("the beginning"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Parity", Changes: []changeset.Change{action(media.ID, Pool.Name(), "add_disk", AddDiskInput{Serial: "P0001", Role: RoleParity, Confirm: "P0001"})}})
	syncs := func() (n int) {
		for _, c := range e.Machine.Calls() {
			if c.Area == "units" && c.Op == "queue" && c.Target == system.SnapraidUnitName("media", "sync", "service") {
				n++
			}
		}
		return n
	}
	for range 3 {
		resync(t, e, media.ID)
	}
	p := getPool(t, e, media.ID)
	if p.Status.Parity == nil || p.Status.Parity.Synced || !p.Status.ParityBuilt || p.Status.Health != HealthHealthy || len(p.Status.Problems) > 0 {
		t.Errorf("with a file being downloaded: %+v, parity %+v", p.Status, p.Status.Parity)
	}
	if n := syncs(); n != 1 {
		t.Errorf("the sync was started %d times, want once", n)
	}
	// The next one takes it up.
	if err := files.Rename(ctx, film+".part", film); err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Sync", Changes: []changeset.Change{action(media.ID, Pool.Name(), "sync", nil)}})
	resync(t, e, media.ID)
	if p := getPool(t, e, media.ID); p.Status.Parity == nil || !p.Status.Parity.Synced {
		t.Errorf("after the download: %+v", p.Status.Parity)
	}
	// A first sync takes a day for big disks, so whoever looks at the pool
	// sees it run. The next one to look finds it done: it records that, and
	// neither builds the parity again nor takes it for drift.
	before := syncs()
	p = getPool(t, e, media.ID)
	p.Status.ParityBuilt = false
	p.Status.Parity.Synced, p.Status.Parity.Built, p.Status.Parity.Sync = false, false, "running"
	if err := store.SetStatus(ctx, e.Store, media.ID, p.Status); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := e.Runner.Resync(ctx, media.ID); err != nil {
			t.Fatal(err)
		}
	}
	if p := getPool(t, e, media.ID); !p.Status.ParityBuilt {
		t.Errorf("once the parity was built: %+v, parity %+v", p.Status, p.Status.Parity)
	}
	if n := syncs(); n != before {
		t.Errorf("parity that was built is built again, %d times", n-before)
	}
	if n := e.Runner.Stats().Drift; n != 0 {
		t.Errorf("%d reconciles were taken for drift", n)
	}
}

// SnapRAID ends well when it is told to stop, as when its disks are mounted
// again, having done part of its work: parity that is half built isn't taken
// for parity, and the next look at the pool goes on with it.
func TestParityBuildThatIsStopped(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, modulestest.Options{})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8))
	runs, stopped := 0, true
	e.Machine.SetProgram("/usr/bin/racksail", func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		if len(cmd.Args) == 0 || cmd.Args[0] != "parity-run" {
			return system.Output{ExitCode: 1, Stderr: []byte("only parity-run runs here\n")}, nil
		}
		if runs++; stopped {
			return system.Output{ExitCode: system.SnapraidStopped}, nil
		}
		return simulateParityRun(ctx, m, cmd)
	})
	media := createPool(t, PoolSpec{Name: "media", Type: TypeParity, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}, {Serial: "P0001", Role: RoleParity}}})
	e.MustApply(t, changeset.Request{Title: "Media pool", Changes: []changeset.Change{media}})
	p := getPool(t, e, media.ID)
	if r := p.Status.Parity; runs != 1 || r == nil || r.Sync != "idle" || r.Built || p.Status.ParityBuilt {
		t.Fatalf("after %d runs, the last of them stopped: %+v, parity %+v", runs, p.Status, r)
	}
	stopped = false
	for range 2 {
		if err := e.Runner.Resync(ctx, media.ID); err != nil {
			t.Fatal(err)
		}
	}
	if p := getPool(t, e, media.ID); runs != 2 || !p.Status.ParityBuilt || p.Status.Parity == nil || !p.Status.Parity.Synced {
		t.Errorf("after %d runs: %+v, parity %+v", runs, p.Status, p.Status.Parity)
	}
}

func TestParityPoolWithCache(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8), system.Disk{Name: "nvme2n1", Model: "SIM SSD", Serial: "N0002", SizeBytes: 1e12, Transport: "nvme"})
	cache := createPool(t, PoolSpec{Name: "fast", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "S0002"}, {Serial: "N0002"}}})
	media := createPool(t, PoolSpec{Name: "media", Type: TypeParity, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}, {Serial: "P0001", Role: RoleParity}}})
	e.MustApply(t, changeset.Request{Title: "Cache pool", Changes: []changeset.Change{cache}})
	var spec PoolSpec
	json.Unmarshal(media.Spec, &spec)
	spec.Cache = &PoolCache{Pool: cache.ID, MinFreeGB: 20}
	media.Spec = jsonOf(t, spec)
	e.MustApply(t, changeset.Request{Title: "Media pool", Changes: []changeset.Change{media}})
	resync(t, e, media.ID)
	p := getPool(t, e, media.ID)
	if p.Status.Health != HealthHealthy || !p.Status.ParityBuilt || p.Status.Redundancy != 1 {
		t.Fatalf("the parity pool's status: %+v", p.Status)
	}
	slots := map[string]string{}
	for _, d := range p.Spec.Disks {
		slots[d.Serial] = d.Slot
	}
	if slots["H0001"] != "disk1" || slots["H0002"] != "disk2" || slots["P0001"] != "parity1" {
		t.Fatalf("slots = %v", slots)
	}
	union, ok := mounted(t, e.Machine, "/mnt/racksail/media")
	if !ok || union.FSType != "fuse.mergerfs" || !strings.HasPrefix(union.Source, "/mnt/racksail/fast/.cache/media") {
		t.Fatalf("the union: %+v", union)
	}
	if _, ok := mounted(t, e.Machine, "/mnt/racksail/media.array"); !ok {
		t.Fatal("the mover's target isn't mounted")
	}
	ctx := context.Background()
	b := e.Machine.Backend()
	conf, err := b.Files.ReadFile(ctx, system.SnapraidConfigPath("media"), 0)
	if err != nil || !strings.Contains(string(conf), "parity /mnt/racksail/media.parity1/snapraid.parity") || !strings.Contains(string(conf), "data disk2 /mnt/racksail/media.disk2/") {
		t.Fatalf("snapraid.conf: %s %v", conf, err)
	}
	for _, unit := range []string{system.SnapraidUnitName("media", "sync", "timer"), system.SnapraidUnitName("media", "scrub", "timer"), system.MoverUnitName("media", "timer")} {
		e.RequireUnit(t, unit, "active")
	}
	if _, err := b.Files.Stat(ctx, "/mnt/racksail/media.disk1/.snapraid.content"); err != nil {
		t.Errorf("the first sync didn't run: %v", err)
	}
	// The mover and a sync run when asked.
	e.MustApply(t, changeset.Request{Title: "Move", Changes: []changeset.Change{action(media.ID, Pool.Name(), "run_mover", nil)}})
	e.MustApply(t, changeset.Request{Title: "Sync", Changes: []changeset.Change{action(media.ID, Pool.Name(), "sync", nil)}})
	// A mover that fails leaves files on the cache, which the pool says
	// until it runs again.
	rsync := func(fail bool) {
		e.Machine.SetProgram("/usr/bin/rsync", func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
			if fail {
				return system.Output{Stderr: []byte("rsync: write failed: No space left on device (28)")}, errors.New("exit status 11")
			}
			return system.Output{}, nil
		})
	}
	rsync(true)
	e.MustApply(t, changeset.Request{Title: "Move", Changes: []changeset.Change{action(media.ID, Pool.Name(), "run_mover", nil)}})
	resync(t, e, media.ID)
	if p := getPool(t, e, media.ID); p.Status.Mover != "failed" || !slices.Contains(p.Status.Problems, "mover_failed") || p.Status.Health != HealthDegraded {
		t.Fatalf("after the mover failed: mover %q, problems %v, health %s", p.Status.Mover, p.Status.Problems, p.Status.Health)
	}
	rsync(false)
	e.MustApply(t, changeset.Request{Title: "Move", Changes: []changeset.Change{action(media.ID, Pool.Name(), "run_mover", nil)}})
	resync(t, e, media.ID)
	if p := getPool(t, e, media.ID); p.Status.Mover == "failed" || p.Status.Health != HealthHealthy {
		t.Fatalf("after the mover ran again: mover %q, problems %v, health %s", p.Status.Mover, p.Status.Problems, p.Status.Health)
	}
	// The cache's pool can't go while the parity pool uses it.
	if _, err := e.Submit(t, changeset.Request{Title: "Remove fast", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Pool.Name(), ID: cache.ID}}}); err == nil || !strings.Contains(err.Error(), "cache") {
		t.Fatalf("removing a cache in use: %v", err)
	}
	// Without its cache, the pool joins its disks alone once the cache is
	// found to hold none of its files, which the reconcile that finds it
	// asks for another reconcile to carry out.
	spec = getPool(t, e, media.ID).Spec
	spec.Cache = nil
	e.MustApply(t, changeset.Request{Title: "No cache", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Pool.Name(), ID: media.ID, Spec: jsonOf(t, spec)}}})
	if p := getPool(t, e, media.ID); p.Status.Cache != "" || len(p.Status.Draining) > 0 || slices.Contains(p.Status.Problems, "cache_draining") {
		t.Fatalf("after the empty cache went: cache %q, draining %v, problems %v", p.Status.Cache, p.Status.Draining, p.Status.Problems)
	}
	resync(t, e, media.ID)
	if u, _ := mounted(t, e.Machine, "/mnt/racksail/media"); strings.Contains(u.Source, ".cache") {
		t.Fatalf("the union still has the cache: %+v", u)
	}
	if _, ok := mounted(t, e.Machine, "/mnt/racksail/media.array"); ok {
		t.Fatal("the mover's target is still mounted")
	}
	if units, _ := b.Units.List(ctx, system.MoverUnitName("media", "*")); slices.ContainsFunc(units, func(u system.UnitState) bool { return u.LoadState != "not-found" }) {
		t.Fatalf("the mover is left: %+v", units)
	}
}

// moveFiles is the mover's rsync on the simulated server: every file
// below from moves to the same place below to, and the directories stay,
// as --remove-source-files leaves them. Files named in keep stay too, as
// one that changed while rsync copied it does.
func moveFiles(ctx context.Context, files system.Files, from, to string, keep ...string) error {
	entries, err := files.ReadDir(ctx, from)
	if err != nil {
		return err
	}
	for _, e := range entries {
		dest := to + strings.TrimPrefix(e.Path, from)
		if e.IsDir() {
			if err := files.Mkdir(ctx, dest, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
				return err
			}
			if err := moveFiles(ctx, files, e.Path, dest, keep...); err != nil {
				return err
			}
			continue
		}
		if slices.Contains(keep, path.Base(e.Path)) {
			continue
		}
		data, err := files.ReadFile(ctx, e.Path, 0)
		if err != nil {
			return err
		}
		if err := files.WriteFile(ctx, dest, data, 0o644, system.Owner{}); err != nil {
			return err
		}
		if err := files.Remove(ctx, e.Path); err != nil {
			return err
		}
	}
	return nil
}

// A cache a parity pool no longer uses, switched for another or removed,
// stays in the pool, never given new files, until the mover has moved what
// it holds onto the pool's disks, which starts with the change; its pool
// can't go until then. Every run of the mover goes through the cache the
// pool uses too, so one that keeps a file never keeps the new cache's
// files from the disks, and removes the directories the files it moved
// off an old cache leave, so that one it has emptied counts as empty
// however many it held. Files a cache left behind where the pool doesn't
// show them are found and moved too. None of it is taken for drift.
func TestParityPoolCacheChangeKeepsItsFiles(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, modulestest.Options{})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8),
		system.Disk{Name: "nvme2n1", Model: "SIM SSD", Serial: "N0002", SizeBytes: 1e12, Transport: "nvme"},
		system.Disk{Name: "nvme3n1", Model: "SIM SSD", Serial: "N0003", SizeBytes: 1e12, Transport: "nvme"})
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Runner.Run(runCtx, time.Hour)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	// settled waits until the state a step leads to is there and the
	// queue has nothing left to reconcile, for a few looks in a row, since
	// a reconcile taken off the queue counts as running only once it
	// starts. The checks after it say what is wrong when it never is.
	settled := func(ready func() bool) {
		t.Helper()
		e.Settle(t)
		steady := 0
		for deadline := time.Now().Add(30 * time.Second); steady < 5 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if st := e.Runner.Stats(); st.Resyncs > 0 && st.Queued == 0 && st.Running == 0 && ready() {
				steady++
			} else {
				steady = 0
			}
		}
	}
	// The queue's first pass ends before the pools are made, so it doesn't
	// reconcile them while they are new.
	settled(func() bool { return true })
	b := e.Machine.Backend()
	var moving, busy atomic.Bool
	e.Machine.SetProgram("/usr/bin/rsync", func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		if !moving.Load() {
			return system.Output{Stderr: []byte("rsync: write failed: No space left on device (28)")}, errors.New("exit status 11")
		}
		var keep []string
		if busy.Load() {
			keep = append(keep, "busy.db")
		}
		n := len(cmd.Args)
		return system.Output{}, moveFiles(ctx, m.Backend().Files, strings.TrimSuffix(cmd.Args[n-2], "/"), strings.TrimSuffix(cmd.Args[n-1], "/"), keep...)
	})
	write := func(file string) {
		t.Helper()
		putFiles(t, e, map[string]string{file: path.Base(file)})
	}
	there := func(file string) bool {
		_, err := b.Files.Stat(ctx, file)
		return err == nil
	}
	fast := createPool(t, PoolSpec{Name: "fast", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "S0002"}, {Serial: "N0002"}}})
	quick := createPool(t, PoolSpec{Name: "quick", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "N0003"}}})
	e.MustApply(t, changeset.Request{Title: "Caches", Changes: []changeset.Change{fast, quick}})
	media := createPool(t, PoolSpec{Name: "media", Type: TypeParity, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}, {Serial: "P0001", Role: RoleParity}},
		Cache: &PoolCache{Pool: fast.ID, MinFreeGB: 20}})
	e.MustApply(t, changeset.Request{Title: "Media", Changes: []changeset.Change{media}})
	onFast, onQuick := "/mnt/racksail/fast/.cache/media", "/mnt/racksail/quick/.cache/media"
	settled(func() bool { return getPool(t, e, media.ID).Status.Cache == onFast })
	union := func() string {
		t.Helper()
		u, ok := mounted(t, e.Machine, "/mnt/racksail/media")
		if !ok {
			t.Fatal("the pool isn't mounted")
		}
		return u.Source
	}
	// resync has the queue reconcile the pool as the periodic resync does,
	// and moveNow runs the mover, after which the pool is reconciled
	// again, as after any of its actions.
	resync := func(ready func() bool) {
		t.Helper()
		e.Runner.Enqueue(media.ID, "resync")
		settled(ready)
	}
	moveNow := func(ready func() bool) {
		t.Helper()
		e.MustApply(t, changeset.Request{Title: "Move", Changes: []changeset.Change{action(media.ID, Pool.Name(), "run_mover", nil)}})
		settled(ready)
	}
	setCache := func(c *PoolCache, ready func() bool) {
		t.Helper()
		spec := getPool(t, e, media.ID).Spec
		spec.Cache = c
		e.MustApply(t, changeset.Request{Title: "Cache", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Pool.Name(), ID: media.ID, Spec: jsonOf(t, spec)}}})
		settled(ready)
	}
	without := func(dir string) func() bool { return func() bool { return !strings.Contains(union(), dir) } }
	joins := func(prefix string) func() bool { return func() bool { return strings.HasPrefix(union(), prefix) } }
	// moverFrom lists where the mover moves files from, in order, and
	// whether it removes the directories left there, as "dir+pruned".
	moverFrom := func() []string {
		t.Helper()
		unit, err := b.Units.ReadUnit(ctx, system.MoverUnitName("media", "service"))
		if err != nil {
			return nil
		}
		var from []string
		for _, line := range strings.Split(string(unit), "\n") {
			run, ok := strings.CutPrefix(line, "ExecStart=")
			if !ok {
				continue
			}
			if dir, ok := strings.CutPrefix(run, "/usr/bin/find "); ok {
				dir, _, _ = strings.Cut(dir, " ")
				if len(from) == 0 || from[len(from)-1] != dir {
					t.Fatalf("the mover removes the directories of %s, which it doesn't move from first: %s", dir, unit)
				}
				from[len(from)-1] += "+pruned"
				continue
			}
			_, after, _ := strings.Cut(run, " -- ")
			dir, _, _ := strings.Cut(after, " ")
			from = append(from, strings.TrimSuffix(dir, "/"))
		}
		return from
	}
	removeFast := changeset.Request{Title: "Remove fast", DryRun: true, Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Pool.Name(), ID: fast.ID}}}
	write(onFast + "/films/a.mkv")
	write(onFast + "/b.txt")

	// The cache moves to quick while the disks are full: what fast holds
	// stays in the pool, behind the new cache and before the disks, and
	// the mover tries it first, at once, and then quick.
	setCache(&PoolCache{Pool: quick.ID, MinFreeGB: 20, Move: system.Schedule{Every: "hourly"}}, joins(onQuick+"=RW,20G:"+onFast+"=NC:"))
	p := getPool(t, e, media.ID)
	if p.Status.Cache != onQuick || !slices.Equal(p.Status.Draining, []string{onFast}) || !slices.Contains(p.Status.Problems, "cache_draining") {
		t.Fatalf("after the switch: cache %q, draining %v, problems %v", p.Status.Cache, p.Status.Draining, p.Status.Problems)
	}
	if p.Status.Mover != "failed" {
		t.Errorf("the mover didn't run with the switch: %q", p.Status.Mover)
	}
	if got, want := union(), onQuick+"=RW,20G:"+onFast+"=NC:/mnt/racksail/media.disk1:"; !strings.HasPrefix(got, want) {
		t.Fatalf("the union is %s, not %s...", got, want)
	}
	if from := moverFrom(); !slices.Equal(from, []string{onFast + "+pruned", onQuick}) {
		t.Fatalf("the mover moves from %q", from)
	}
	if !there(onFast+"/films/a.mkv") || !there(onFast+"/b.txt") {
		t.Fatal("the old cache's files went")
	}
	if _, err := e.Submit(t, removeFast); err == nil || !strings.Contains(err.Error(), "still holds files of the pool media") {
		t.Fatalf("removing the old cache's pool while it holds files: %v", err)
	}
	// A file the mover can't move off the old cache yet, as one that
	// changes as it copies it, keeps that cache in the pool, but the files
	// written to the new one meanwhile still reach the disks, and what the
	// old one held besides goes, the directories it left with it.
	write(onFast + "/films/busy.db")
	write(onFast + "/previews/a/b/c.jpg")
	write(onQuick + "/new.txt")
	moving.Store(true)
	busy.Store(true)
	moveNow(func() bool { return !there(onQuick + "/new.txt") })
	p = getPool(t, e, media.ID)
	if !slices.Equal(p.Status.Draining, []string{onFast}) || p.Status.Mover == "failed" || p.Status.Health != HealthHealthy {
		t.Fatalf("with a file the mover can't move yet: draining %v, mover %q, problems %v, health %s", p.Status.Draining, p.Status.Mover, p.Status.Problems, p.Status.Health)
	}
	if !there("/mnt/racksail/media.array/new.txt") || !there("/mnt/racksail/media.array/films/a.mkv") || !there(onFast+"/films/busy.db") {
		t.Fatal("the mover didn't move what it could from both caches")
	}
	if there(onFast+"/previews") || !there(onFast+"/films") {
		t.Fatal("the mover didn't remove just the directories it emptied on the old cache")
	}
	// Once the mover has moved them all, the pool leaves the old cache, and
	// the mover goes back to the new one.
	busy.Store(false)
	moveNow(without(onFast))
	p = getPool(t, e, media.ID)
	if len(p.Status.Draining) > 0 || slices.Contains(p.Status.Problems, "cache_draining") || p.Status.Health != HealthHealthy {
		t.Fatalf("after the mover ran: draining %v, problems %v, health %s", p.Status.Draining, p.Status.Problems, p.Status.Health)
	}
	if got := union(); strings.Contains(got, onFast) || !strings.HasPrefix(got, onQuick+"=RW,20G:/mnt/racksail/media.disk1:") {
		t.Fatalf("the union is %s", got)
	}
	if from := moverFrom(); !slices.Equal(from, []string{onQuick}) {
		t.Fatalf("the mover moves from %q", from)
	}
	if there(onFast+"/films/a.mkv") || !there("/mnt/racksail/media.array/films/a.mkv") || !there("/mnt/racksail/media.array/b.txt") || !there("/mnt/racksail/media.array/films/busy.db") {
		t.Fatal("the old cache's files weren't moved onto the disks")
	}
	if entries, err := b.Files.ReadDir(ctx, onFast); err != nil || len(entries) > 0 {
		t.Fatalf("the emptied old cache holds %v, %v", entries, err)
	}
	if _, err := e.Submit(t, removeFast); err != nil {
		t.Fatalf("removing the emptied old cache's pool: %v", err)
	}

	// Without a cache, what the last one holds stays in the pool, and the
	// mover keeps moving it on its default schedule until it is gone.
	moving.Store(false)
	write(onQuick + "/c.txt")
	setCache(nil, joins(onQuick+"=NC:"))
	p = getPool(t, e, media.ID)
	if p.Status.Cache != "" || !slices.Equal(p.Status.Draining, []string{onQuick}) {
		t.Fatalf("without a cache: cache %q, draining %v", p.Status.Cache, p.Status.Draining)
	}
	if got := union(); !strings.HasPrefix(got, onQuick+"=NC:/mnt/racksail/media.disk1:") {
		t.Fatalf("the union is %s", got)
	}
	timer, err := b.Units.ReadUnit(ctx, system.MoverUnitName("media", "timer"))
	if err != nil || !strings.Contains(string(timer), "OnCalendar="+defaultMove.OnCalendar()+"\n") || !slices.Equal(moverFrom(), []string{onQuick + "+pruned"}) {
		t.Fatalf("the mover moves from %q on %s: %v", moverFrom(), timer, err)
	}
	moving.Store(true)
	moveNow(without(".cache"))
	if got := union(); strings.Contains(got, ".cache") {
		t.Fatalf("the union is %s", got)
	}
	if units, _ := b.Units.List(ctx, system.MoverUnitName("media", "*")); slices.ContainsFunc(units, func(u system.UnitState) bool { return u.LoadState != "not-found" }) {
		t.Fatalf("the mover is left: %+v", units)
	}
	if _, ok := mounted(t, e.Machine, "/mnt/racksail/media.array"); ok {
		t.Fatal("the mover's target is still mounted")
	}
	if !there("/mnt/racksail/media.array/c.txt") {
		t.Fatal("the last cache's files weren't moved onto the disks")
	}

	// Files a cache left where the pool doesn't show them are found, shown
	// and moved too.
	write(onFast + "/left/d.txt")
	resync(joins(onFast + "=NC:"))
	p = getPool(t, e, media.ID)
	if !slices.Equal(p.Status.Draining, []string{onFast}) || !strings.HasPrefix(union(), onFast+"=NC:") || !slices.Equal(moverFrom(), []string{onFast + "+pruned"}) {
		t.Fatalf("files left on fast: draining %v, union %s, mover from %q", p.Status.Draining, union(), moverFrom())
	}
	moveNow(without(".cache"))
	if p := getPool(t, e, media.ID); len(p.Status.Draining) > 0 || strings.Contains(union(), ".cache") || !there("/mnt/racksail/media.array/left/d.txt") {
		t.Fatalf("after the left files moved: draining %v, union %s", p.Status.Draining, union())
	}
	resync(func() bool { return true })
	if n := e.Runner.Stats().Drift; n != 0 {
		t.Errorf("%d reconciles were taken for drift", n)
	}
}

func TestParityDataDiskReplacement(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8), hdd("sdd", "M0004", 4))
	media := createPool(t, PoolSpec{Name: "media", Type: TypeParity, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}, {Serial: "P0001", Role: RoleParity}}})
	e.MustApply(t, changeset.Request{Title: "Media", Changes: []changeset.Change{media}})
	resync(t, e, media.ID)
	if p := getPool(t, e, media.ID); !p.Status.ParityBuilt || p.Status.Health != HealthHealthy {
		t.Fatalf("the pool's status: %+v", p.Status)
	}
	// A data disk goes; its files come back from parity onto the disk that
	// takes its place, which mounts where the old one was.
	if err := e.Machine.RemoveDisk("sdb"); err != nil {
		t.Fatal(err)
	}
	resync(t, e, media.ID)
	if p := getPool(t, e, media.ID); p.Status.Health == HealthHealthy {
		t.Fatalf("without a data disk: %+v", p.Status)
	}
	cs := e.MustApply(t, changeset.Request{Title: "Replace", Changes: []changeset.Change{action(media.ID, Pool.Name(), "replace_disk", ReplaceDiskInput{Serial: "H0002", With: "M0004", Confirm: "M0004"})}})
	var out ReplaceOutput
	if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil || out.Job == "" {
		t.Fatalf("output %s: %v", cs.Changes[0].Output, err)
	}
	if job := waitJob(t, e, out.Job); job.State != jobs.StateSucceeded {
		t.Fatalf("the replacement job: %+v", job)
	}
	if _, ok := mounted(t, e.Machine, "/mnt/racksail/media.disk2"); !ok {
		t.Fatal("the new disk isn't mounted in the old one's place")
	}
	resync(t, e, media.ID)
	p := getPool(t, e, media.ID)
	if p.Status.Health != HealthHealthy || slices.ContainsFunc(p.Spec.Disks, func(d PoolDisk) bool { return d.Serial == "H0002" }) {
		t.Fatalf("after the replacement: %+v %+v", p.Spec.Disks, p.Status)
	}
}

// unraidDisks puts an Unraid server's array disks in the server: two data
// disks with XFS on their first partition, and a parity disk.
// A resync that finds files a cache left behind has the pool join them in
// the reconcile it asks for, which isn't drift; nor is it when another
// resync gets there first.
func TestParityPoolJoinsLeftCacheFilesWithoutDrift(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, modulestest.Options{})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8), system.Disk{Name: "nvme2n1", Model: "SIM SSD", Serial: "N0002", SizeBytes: 1e12, Transport: "nvme"})
	fast := createPool(t, PoolSpec{Name: "fast", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "S0002"}, {Serial: "N0002"}}})
	media := createPool(t, PoolSpec{Name: "media", Type: TypeParity, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}, {Serial: "P0001", Role: RoleParity}}})
	e.MustApply(t, changeset.Request{Title: "Pools", Changes: []changeset.Change{fast, media}})
	resync(t, e, media.ID)
	if p := getPool(t, e, media.ID); p.Status.Phase != store.PhaseReady {
		t.Fatalf("the pool is %s: %s", p.Status.Phase, p.Status.Message)
	}
	onFast := "/mnt/racksail/fast/.cache/media"
	putFiles(t, e, map[string]string{onFast + "/a.txt": "a"})
	union := func() string {
		t.Helper()
		u, ok := mounted(t, e.Machine, "/mnt/racksail/media")
		if !ok {
			t.Fatal("the pool isn't mounted")
		}
		return u.Source
	}
	// Nothing works the queue here, so the reconcile the first resync asks
	// for never comes, and the second resync gets there first.
	if err := e.Runner.Resync(ctx, media.ID); err != nil {
		t.Fatal(err)
	}
	p := getPool(t, e, media.ID)
	if !slices.Equal(p.Status.Draining, []string{onFast}) || p.Status.Phase != store.PhaseApplying || strings.Contains(union(), onFast) {
		t.Fatalf("once the files are found: draining %v, phase %s, union %s", p.Status.Draining, p.Status.Phase, union())
	}
	if err := e.Runner.Resync(ctx, media.ID); err != nil {
		t.Fatal(err)
	}
	p = getPool(t, e, media.ID)
	if !strings.HasPrefix(union(), onFast+"=NC:") || p.Status.Phase != store.PhaseReady {
		t.Fatalf("after the next resync: union %s, phase %s", union(), p.Status.Phase)
	}
	if n := e.Runner.Stats().Drift; n != 0 {
		t.Errorf("%d reconciles were taken for drift", n)
	}
	if c, ok := p.Status.Condition("Drifted"); ok {
		t.Errorf("the pool is marked as drifted: %+v", c)
	}
}

func unraidDisks(t *testing.T, e *modulestest.Env) {
	t.Helper()
	data := func(name, serial string) system.Disk {
		d := hdd(name, serial, 8)
		d.Partitions = []system.Partition{{Number: 1, SizeBytes: d.SizeBytes - 32768, FSType: "xfs", UUID: "uuid-" + serial}}
		return d
	}
	parity := hdd("sdf", "U0003", 8)
	parity.Partitions = []system.Partition{{Number: 1, SizeBytes: parity.SizeBytes - 32768}}
	addDisks(t, e.Machine, data("sdd", "U0001"), data("sde", "U0002"), parity)
}

func unraidPool() capabilities.PoolItem {
	return capabilities.PoolItem{Name: "array", Type: "parity", Disks: []capabilities.PoolDisk{
		{Slot: "parity", Role: "parity", Serial: "U0003", SizeBytes: 8e12},
		{Slot: "disk1", Role: "data", Serial: "U0001", SizeBytes: 8e12, FileSystem: "xfs"},
		{Slot: "disk2", Role: "data", Serial: "U0002", SizeBytes: 8e12, FileSystem: "xfs"},
	}}
}

func TestAdoptUnraidArray(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	unraidDisks(t, e)
	ctx := context.Background()
	b := e.Machine.Backend()
	// The old server's files are on the data disks. The simulator keeps
	// files by their path, so they are put where the disks are mounted.
	for i, dir := range []string{"/mnt/racksail/array.disk1", "/mnt/racksail/array.disk2"} {
		for _, d := range []string{"/mnt", "/mnt/racksail", dir, dir + "/movies"} {
			if err := b.Files.Mkdir(ctx, d, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
				t.Fatal(err)
			}
		}
		if err := b.Files.WriteFile(ctx, dir+"/movies/film"+string(rune('1'+i))+".mkv", []byte("frames"), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	alloc, err := capabilities.Storage.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	owner := capabilities.Owner{ID: store.NewID("mig"), Kind: "migration.migration", Scope: store.ServerScope()}
	plan, err := alloc.Adopt(ctx, e.Store, capabilities.AdoptRequest{Owner: owner, Pool: unraidPool(), Keep: true})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Mounts["array"] != "/mnt/racksail/array" || plan.Mounts["disk1"] != "/mnt/racksail/array.disk1" || !plan.Pool.ReadOnly {
		t.Fatalf("plan = %+v", plan)
	}
	e.MustApply(t, changeset.Request{Title: "Take the array in", Changes: plan.Changes})
	pool := plan.Pool.ID
	p := getPool(t, e, pool)
	if !p.Spec.ReadOnly || p.Spec.Import == nil || p.Spec.Import.Source != "unraid" {
		t.Fatalf("the pool: %+v", p.Spec)
	}
	// Read-only, the files of both disks show in the union and nothing
	// writes to them.
	for _, f := range []string{"/mnt/racksail/array.disk1/movies/film1.mkv", "/mnt/racksail/array.disk2/movies/film2.mkv"} {
		if _, err := b.Files.Stat(ctx, f); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
	if err := b.Files.WriteFile(ctx, "/mnt/racksail/array.disk1/new", nil, 0o644, system.Owner{}); err == nil {
		t.Fatal("wrote to a disk taken in read-only")
	}
	if u, _ := mounted(t, e.Machine, "/mnt/racksail/array"); !slices.Contains(u.Options, "ro") {
		t.Fatalf("the union isn't read-only: %+v", u)
	}
	if installed(t, e.Machine, "snapraid") {
		t.Error("SnapRAID was installed for a read-only pool")
	}
	// Nothing at all was written to its disks, and nothing is with the next
	// start, so the old server's parity still fits them.
	e.Machine.Reboot()
	resync(t, e, pool)
	for _, serial := range []string{"U0001", "U0002", "U0003"} {
		if n := e.Machine.MountWrites("/dev/disk/by-id/ata-SIM_HDD_" + serial + "-part1"); n != 0 {
			t.Errorf("the disk %s was written to %d times", serial, n)
		}
	}
	if p.Status.Health != HealthHealthy || !slices.Contains(p.Status.Problems, "read_only") {
		t.Fatalf("status: %+v", p.Status)
	}
	// Making it writable takes typing its name, formats the parity disk and
	// builds parity anew.
	if _, err := e.Submit(t, changeset.Request{Title: "Writable", Changes: []changeset.Change{action(pool, Pool.Name(), "make_writable", ConfirmInput{Confirm: "nope"})}}); err == nil {
		t.Fatal("made writable without the typed confirmation")
	}
	preview, err := e.Submit(t, changeset.Request{Title: "Writable", DryRun: true, Changes: []changeset.Change{action(pool, Pool.Name(), "make_writable", ConfirmInput{Confirm: "array"})}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(preview.Effects, func(eff system.Effect) bool { return eff.Action == "format" && eff.Destructive }) {
		t.Fatalf("the preview doesn't say the parity disk is formatted: %+v", preview.Effects)
	}
	e.MustApply(t, changeset.Request{Title: "Writable", Changes: []changeset.Change{action(pool, Pool.Name(), "make_writable", ConfirmInput{Confirm: "array"})}})
	resync(t, e, pool)
	p = getPool(t, e, pool)
	if p.Spec.ReadOnly || !p.Status.ParityBuilt || p.Status.Health != HealthHealthy {
		t.Fatalf("after making it writable: %+v %+v", p.Spec, p.Status)
	}
	if _, err := b.Files.Stat(ctx, "/mnt/racksail/array.disk1/movies/film1.mkv"); err != nil {
		t.Fatalf("the data disk lost its files: %v", err)
	}
	if err := b.Files.WriteFile(ctx, "/mnt/racksail/array.disk1/new", nil, 0o644, system.Owner{}); err != nil {
		t.Fatalf("the writable pool refuses writes: %v", err)
	}
	// The parity disk is no larger than the largest data disk, whose parity
	// needs all of it.
	var formats []string
	for _, c := range e.Machine.Calls() {
		if c.Area == "disks" && strings.HasPrefix(c.Op, "format") {
			formats = append(formats, c.Op)
		}
	}
	if !slices.Equal(formats, []string{"format-one-file"}) {
		t.Errorf("formatted %v, want the parity disk alone, for one file", formats)
	}
	if _, err := b.Files.Stat(ctx, "/mnt/racksail/array.parity/snapraid.parity"); err != nil {
		t.Fatalf("no parity was built: %v", err)
	}
	// A share's data stays where it is as a volume of the pool.
	vp, err := alloc.Allocate(ctx, e.Store, capabilities.VolumeRequest{
		Owner: capabilities.Owner{ID: store.NewID("share"), Kind: "shares.share", Scope: store.ServerScope()},
		Name:  "movies", Purpose: capabilities.VolumeShare, Pool: pool, Existing: "/mnt/racksail/array/movies",
	})
	if err != nil {
		t.Fatal(err)
	}
	if vp.Volume.Path != "/mnt/racksail/array/movies" {
		t.Fatalf("volume = %+v", vp.Volume)
	}
	e.MustApply(t, changeset.Request{Title: "Share", Changes: vp.Changes})
}

func TestAdoptWithoutKeeping(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	unraidDisks(t, e)
	ctx := context.Background()
	alloc, _ := capabilities.Storage.Get(e.Capabilities)
	owner := capabilities.Owner{ID: store.NewID("mig"), Kind: "migration.migration", Scope: store.ServerScope()}
	item := unraidPool()
	item.Encrypted = true
	if _, err := alloc.Adopt(ctx, e.Store, capabilities.AdoptRequest{Owner: owner, Pool: item}); err == nil {
		t.Fatal("took in an encrypted pool")
	}
	plan, err := alloc.Adopt(ctx, e.Store, capabilities.AdoptRequest{Owner: owner, Pool: unraidPool(), Name: "copy-from"})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Pool.ID != "" || plan.Mounts["disk2"] != "/mnt/racksail/copy_from.disk2" {
		t.Fatalf("plan = %+v", plan)
	}
	e.MustApply(t, changeset.Request{Title: "Mount to copy from", Changes: plan.Changes})
	if _, ok := mounted(t, e.Machine, "/mnt/racksail/copy_from.disk1"); !ok {
		t.Fatal("the data disk isn't mounted")
	}
	pools, err := alloc.Pools(ctx, e.Store)
	if err != nil || len(pools) != 0 {
		t.Fatalf("disks mounted for a migration became a pool of the server's: %+v %v", pools, err)
	}
	changes, err := alloc.Release(ctx, e.Store, owner.ID, false)
	if err != nil || len(changes) != 1 {
		t.Fatalf("release = %+v, %v", changes, err)
	}
	e.MustApply(t, changeset.Request{Title: "Done copying", Changes: changes})
	if _, ok := mounted(t, e.Machine, "/mnt/racksail/copy_from.disk1"); ok {
		t.Fatal("the data disk is still mounted")
	}
}

func TestAllocation(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	ctx := context.Background()
	alloc, err := capabilities.Storage.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	app := capabilities.Owner{ID: store.NewID("app"), Kind: "containers.app", Scope: e.Account(t)}
	if _, err := alloc.Allocate(ctx, e.Store, capabilities.VolumeRequest{Owner: app, Name: "data", Purpose: capabilities.VolumeApp}); err == nil || !strings.Contains(err.Error(), "pool") {
		t.Fatalf("a volume without a pool: %v", err)
	}
	pool := createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Default: true, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	e.MustApply(t, changeset.Request{Title: "Pool", Changes: []changeset.Change{pool}})
	pools, _ := alloc.Pools(ctx, e.Store)
	if len(pools) != 1 || !pools[0].Default || !pools[0].Quotas || !pools[0].Snapshots || pools[0].SizeBytes == 0 {
		t.Fatalf("pools = %+v", pools)
	}
	vp, err := alloc.Allocate(ctx, e.Store, capabilities.VolumeRequest{Owner: app, Name: "data", Purpose: capabilities.VolumeApp, QuotaBytes: 10 << 30,
		FileOwner: system.Owner{User: "root"}, Mode: 0o750})
	if err != nil {
		t.Fatal(err)
	}
	want := "/mnt/racksail/tank/apps/" + string(app.ID) + "/data"
	if vp.Volume.Path != want || len(vp.Changes) != 1 || vp.Changes[0].Scope != app.Scope {
		t.Fatalf("plan = %+v", vp)
	}
	e.MustApply(t, changeset.Request{Title: "App data", Changes: vp.Changes})
	if _, err := e.Machine.Backend().Files.Stat(ctx, want); err != nil {
		t.Fatalf("the volume isn't there: %v", err)
	}
	// Asking again changes the quota of the same volume.
	again, err := alloc.Allocate(ctx, e.Store, capabilities.VolumeRequest{Owner: app, Name: "data", Purpose: capabilities.VolumeApp, QuotaBytes: 20 << 30})
	if err != nil || again.Changes[0].Op != changeset.OpUpdate || again.Volume.ID != vp.Volume.ID {
		t.Fatalf("again = %+v, %v", again, err)
	}
	e.MustApply(t, changeset.Request{Title: "Bigger", Changes: again.Changes})
	q, _ := e.Machine.Backend().Btrfs.Quota(ctx, want)
	if q.LimitBytes != 20<<30 {
		t.Fatalf("quota = %+v", q)
	}
	vols, _ := alloc.Volumes(ctx, e.Store, app.ID)
	if len(vols) != 1 || vols[0].Path != want {
		t.Fatalf("volumes = %+v", vols)
	}
	// Released with its data kept, the volume stays where it was, out of
	// the app's reach.
	changes, err := alloc.Release(ctx, e.Store, app.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Release", Changes: changes})
	if vols, _ := alloc.Volumes(ctx, e.Store, app.ID); len(vols) != 0 {
		t.Fatalf("the app still has volumes: %+v", vols)
	}
	v := getVolume(t, e, vp.Volume.ID)
	if !v.Spec.Kept || v.Spec.KeptFrom != app.ID || v.Status.Path != want {
		t.Fatalf("kept volume = %+v %+v", v.Spec, v.Status)
	}
	info, err := e.Machine.Backend().Files.Stat(ctx, want)
	if err != nil || info.Perm() != 0o700 || info.Owner != "root" {
		t.Fatalf("the kept volume's directory: %+v %v", info, err)
	}
}

// A volume made for something that still keeps its data there is let go
// by its owner, never deleted from under it; an undo puts back what it
// undoes, and a kept volume goes as any other.
func TestOwnedVolumeStaysWithItsOwner(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	ctx := context.Background()
	alloc, err := capabilities.Storage.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Pool", Changes: []changeset.Change{
		createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Default: true, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}}),
	}})
	// The account stands for what keeps its data in the volume, as a share
	// or an app would.
	scope := e.Account(t)
	owner := capabilities.Owner{ID: scope.ID, Kind: "core.account", Scope: scope}
	vp, err := alloc.Allocate(ctx, e.Store, capabilities.VolumeRequest{Owner: owner, Name: "files", Purpose: capabilities.VolumeApp})
	if err != nil {
		t.Fatal(err)
	}
	made := e.MustApply(t, changeset.Request{Title: "Files", Changes: vp.Changes})
	remove := changeset.Request{Title: "Delete files", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Volume.Name(), ID: vp.Volume.ID}}}
	_, err = e.Submit(t, remove)
	if !ErrVolumeOwned.Is(err) || !strings.Contains(err.Error(), "The volume files keeps the data of the account Test account") {
		t.Fatalf("deleting a volume its owner uses: %v", err)
	}
	if _, err := e.Machine.Backend().Files.Stat(ctx, vp.Volume.Path); err != nil {
		t.Fatalf("the refused delete took the volume's directory: %v", err)
	}
	// Undoing the change that made it takes it back.
	undo, err := e.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: e.Admin, ChangeSet: made.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Queue.Wait(ctx, undo.Job); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if v, err := Volume.Get(ctx, e.Store, vp.Volume.ID); err == nil && !v.Deleted() {
		t.Fatalf("the undo left the volume: %+v", v.Spec)
	}
	// A volume its owner let go with its data kept is the server's, and
	// goes when someone deletes it.
	vp, err = alloc.Allocate(ctx, e.Store, capabilities.VolumeRequest{Owner: owner, Name: "files", Purpose: capabilities.VolumeApp})
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Files again", Changes: vp.Changes})
	released, err := alloc.Release(ctx, e.Store, owner.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Keep files", Changes: released})
	remove.Changes[0].ID = vp.Volume.ID
	e.MustApply(t, remove)
	if _, err := e.Machine.Backend().Files.Stat(ctx, vp.Volume.Path); err == nil {
		t.Fatal("the kept volume's directory is still there")
	}
}

func TestMDArrayAndReplacement(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "M0003", 4), hdd("sdd", "M0004", 4))
	pool := createPool(t, PoolSpec{Name: "mirror", Type: TypeMD, Layout: "raid1", Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}, {Serial: "M0003", Role: RoleSpare}}})
	e.MustApply(t, changeset.Request{Title: "Mirror", Changes: []changeset.Change{pool}})
	if !installed(t, e.Machine, "mdadm") {
		t.Fatal("mdadm wasn't installed")
	}
	if _, ok := mounted(t, e.Machine, "/mnt/racksail/mirror"); !ok {
		t.Fatal("the array isn't mounted")
	}
	p := getPool(t, e, pool.ID)
	if p.Status.ArrayUUID != mdUUID(pool.ID) || p.Status.Redundancy != 1 {
		t.Fatalf("status = %+v", p.Status)
	}
	states := map[string]string{}
	for _, d := range p.Status.Devices {
		states[d.Serial] = d.State
	}
	if states["M0003"] != "spare" {
		t.Fatalf("devices = %+v", p.Status.Devices)
	}
	// A disk goes; the pool is degraded until it is replaced, which a job
	// follows to the end of the rebuild.
	if err := e.Machine.RemoveDisk("sdb"); err != nil {
		t.Fatal(err)
	}
	resync(t, e, pool.ID)
	p = getPool(t, e, pool.ID)
	if p.Status.Health != HealthDegraded {
		t.Fatalf("without a disk: %+v", p.Status)
	}
	if len(eventsOf(t, e, EventPoolDegraded)) != 1 {
		t.Error("no event said the pool is degraded")
	}
	cs := e.MustApply(t, changeset.Request{Title: "Replace", Changes: []changeset.Change{action(pool.ID, Pool.Name(), "replace_disk", ReplaceDiskInput{Serial: "H0002", With: "M0004", Confirm: "M0004"})}})
	var out ReplaceOutput
	if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil || out.Job == "" {
		t.Fatalf("output %s: %v", cs.Changes[0].Output, err)
	}
	job := waitJob(t, e, out.Job)
	if job.State != jobs.StateSucceeded {
		t.Fatalf("the replacement job: %+v", job)
	}
	resync(t, e, pool.ID)
	p = getPool(t, e, pool.ID)
	if p.Status.Health != HealthHealthy || slices.ContainsFunc(p.Spec.Disks, func(d PoolDisk) bool { return d.Serial == "H0002" }) {
		t.Fatalf("after the rebuild: %+v %+v", p.Spec.Disks, p.Status)
	}
	if len(eventsOf(t, e, EventPoolRebuilt)) != 1 {
		t.Error("no event said the pool was rebuilt")
	}
}

func TestMDArrayGrows(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "M0003", 4), hdd("sdd", "M0004", 4))
	pool := createPool(t, PoolSpec{Name: "big", Type: TypeMD, Layout: "raid5", Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}, {Serial: "M0003"}}})
	e.MustApply(t, changeset.Request{Title: "Array", Changes: []changeset.Change{pool}})
	before := getPool(t, e, pool.ID).Status.SizeBytes
	if before < 7e12 || before > 8e12 {
		t.Fatalf("three 4 TB disks in RAID 5 hold %d bytes", before)
	}
	e.MustApply(t, changeset.Request{Title: "Add", Changes: []changeset.Change{action(pool.ID, Pool.Name(), "add_disk", AddDiskInput{Serial: "M0004", Confirm: "M0004"})}})
	// The array reshapes onto the new disk, and its filesystem grows into
	// the space it gained once it has.
	deadline := time.Now().Add(10 * time.Second)
	for {
		resync(t, e, pool.ID)
		p := getPool(t, e, pool.ID)
		if p.Status.SizeBytes > 11e12 {
			if p.Status.Health != HealthHealthy || p.Status.Redundancy != 1 {
				t.Fatalf("after growing: %+v", p.Status)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the filesystem didn't grow: %d bytes, rebuild %+v", p.Status.SizeBytes, p.Status.Rebuild)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Once it fills the array, the filesystem is left as it is.
	grown := func() int {
		n := 0
		for _, c := range e.Machine.Calls() {
			if c.Area == "raid" && c.Op == "grow-filesystem" && c.Target == "big" {
				n++
			}
		}
		return n
	}
	if n := grown(); n != 1 {
		t.Fatalf("the filesystem grew %d times", n)
	}
	resync(t, e, pool.ID)
	if n := grown(); n != 1 {
		t.Errorf("the filesystem grew again: %d times", n)
	}
}

func TestZFSOptIn(t *testing.T) {
	e, m := newModule(t)
	addDisks(t, e.Machine, hdd("sdc", "Z0003", 4))
	pool := createPool(t, PoolSpec{Name: "deep", Type: TypeZFS, Layout: "raidz1", Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}, {Serial: "Z0003"}}})
	if _, err := e.Submit(t, changeset.Request{Title: "Deep", DryRun: true, Changes: []changeset.Change{pool}}); err == nil || !strings.Contains(err.Error(), "ZFS") {
		t.Fatalf("a ZFS pool before ZFS was allowed: %v", err)
	}
	ctx := context.Background()
	if st, err := m.zfsState(ctx); err != nil || st.Allowed || !slices.Contains(zfsProblems(st), "not_allowed") {
		t.Fatalf("before ZFS was allowed: %+v %v", st, err)
	}
	// An admin allows ZFS in the module's settings.
	id, _ := e.Manager.Resource("storage")
	mod, err := modules.Kind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	spec := mod.Spec
	spec.OptIn = append(spec.OptIn, "zfs")
	e.MustApply(t, changeset.Request{Title: "Allow ZFS", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: modules.Kind.Name(), ID: id, Spec: jsonOf(t, spec)}}})
	// The pool can't be made until the module's key is enrolled and the
	// server restarted, as Secure Boot asks.
	cs, err := e.Submit(t, changeset.Request{Title: "Deep", Changes: []changeset.Change{pool}})
	if err != nil {
		t.Fatal(err)
	}
	if cs.State != changeset.StateFailed || !strings.Contains(cs.Error, "key") {
		t.Fatalf("before the key was enrolled: %s %s", cs.State, cs.Error)
	}
	st, err := m.zfsState(ctx)
	if err != nil || !st.Allowed || !st.Installed || st.Loaded || !slices.Contains(zfsProblems(st), "key_not_enrolled") {
		t.Fatalf("before the key was enrolled: %+v %v", st, err)
	}
	steps := map[string]bool{}
	for _, s := range st.Steps {
		steps[s.ID] = s.Done
	}
	if !steps["allow"] || !steps["install"] || steps["enroll"] || steps["reboot"] {
		t.Fatalf("steps = %+v", st.Steps)
	}
	if _, err := m.enrollKey(ctx, "short", false); err == nil {
		t.Fatal("enrolled the key with a short password")
	}
	out, err := m.enrollKey(ctx, "one-time password", false)
	if err != nil || !out.Body.Pending {
		t.Fatalf("enrolling = %+v, %v", out, err)
	}
	if st, _ := m.zfsState(ctx); !slices.Contains(zfsProblems(st), "restart_needed") {
		t.Fatalf("after enrolling: %+v", st)
	}
	e.Machine.Reboot()
	if st, _ := m.zfsState(ctx); !st.Loaded || len(st.Problems) != 0 {
		t.Fatalf("after the restart: %+v", st)
	}
	resync(t, e, pool.ID)
	p := getPool(t, e, pool.ID)
	if p.Status.Health != HealthHealthy || p.Status.Redundancy != 1 || p.Status.SizeBytes == 0 {
		t.Fatalf("status = %+v", p.Status)
	}
	vol := createVolume(t, VolumeSpec{Pool: pool.ID, Name: "vms", Purpose: "vm", QuotaBytes: 50 << 30})
	e.MustApply(t, changeset.Request{Title: "VMs", Changes: []changeset.Change{vol}})
	props, err := e.Machine.Backend().ZFS.Properties(ctx, "deep/vms/vms")
	if err != nil || props["quota"] != "53687091200" || props["recordsize"] != "64K" {
		t.Fatalf("dataset = %v, %v", props, err)
	}
	e.MustApply(t, changeset.Request{Title: "Snapshot", Changes: []changeset.Change{action(vol.ID, Volume.Name(), "snapshot", SnapshotInput{Name: "clean"})}})
	resync(t, e, vol.ID)
	if v := getVolume(t, e, vol.ID); len(v.Status.Snapshots) != 1 || v.Status.Dataset != "deep/vms/vms" {
		t.Fatalf("volume = %+v", v.Status)
	}
	e.MustApply(t, changeset.Request{Title: "Scrub", Changes: []changeset.Change{action(pool.ID, Pool.Name(), "scrub", nil)}})
	resync(t, e, pool.ID)
	if p := getPool(t, e, pool.ID); !p.Status.Scrub.Running {
		t.Fatalf("the scrub didn't start: %+v", p.Status.Scrub)
	}
}

// statusUnread answers as the agent does, except that reading where ZFS
// stands fails.
type statusUnread struct{ agent.Client }

func (c statusUnread) Call(ctx context.Context, op string, input json.RawMessage, opts agent.CallOptions) (json.RawMessage, error) {
	if op == agent.ZFSStatus.Name() {
		return nil, errors.New("the agent didn't answer")
	}
	return c.Client.Call(ctx, op, input, opts)
}

// TestZFSKeyPendingWithoutStatus checks that enrolling the module's key
// says it waits for the next start even when reading where ZFS stands
// afterwards fails, and that a read that fails when nothing was enrolled
// is reported rather than taken for nothing to enroll.
func TestZFSKeyPendingWithoutStatus(t *testing.T) {
	e, m := newModule(t)
	ctx := context.Background()
	setUpZFS(t, e)
	svc := m.services()
	unread := *svc
	unread.Agent = statusUnread{svc.Agent}
	m.svc.Store(&unread)
	out, err := m.enrollKey(ctx, "one-time password", true)
	if err != nil || !out.Body.Pending {
		t.Fatalf("the preview = %+v, %v; want the key to wait for the next start", out, err)
	}
	out, err = m.enrollKey(ctx, "one-time password", false)
	if err != nil || !out.Body.Pending {
		t.Fatalf("enrolling = %+v, %v; want the key to wait for the next start", out, err)
	}
	// The key waits already, so nothing is enrolled, and only a read can say so.
	if out, err := m.enrollKey(ctx, "one-time password", false); err == nil {
		t.Fatalf("enrolling again without a read = %+v; want the read's failure", out)
	}
	m.svc.Store(svc)
	out, err = m.enrollKey(ctx, "one-time password", false)
	if err != nil || !out.Body.Pending {
		t.Fatalf("enrolling again = %+v, %v; want the key to wait still", out, err)
	}
}

func TestBurnInJob(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "B0001", 1))
	disk := createDisk(t, DiskSpec{Serial: "B0001", Label: "New disk"})
	e.MustApply(t, changeset.Request{Title: "Watch", Changes: []changeset.Change{disk}})
	if _, err := e.Submit(t, changeset.Request{Title: "Burn in", Changes: []changeset.Change{action(disk.ID, Disk.Name(), "burn_in", BurnInInput{Confirm: "nope"})}}); err == nil {
		t.Fatal("burned in without the typed confirmation")
	}
	cs := e.MustApply(t, changeset.Request{Title: "Burn in", Changes: []changeset.Change{action(disk.ID, Disk.Name(), "burn_in", BurnInInput{Confirm: "B0001"})}})
	var out BurnInOutput
	if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil || out.Job == "" {
		t.Fatalf("output %s: %v", cs.Changes[0].Output, err)
	}
	job := waitJob(t, e, out.Job)
	if job.State != jobs.StateSucceeded {
		t.Fatalf("job = %+v", job)
	}
	var res BurnInResult
	if err := json.Unmarshal(job.Result, &res); err != nil || !res.Passed || res.SelfTest != "passed" {
		t.Fatalf("result %s: %v", job.Result, err)
	}
	if len(eventsOf(t, e, EventBurnInPassed)) != 1 {
		t.Error("no event said the disk passed")
	}
	resync(t, e, disk.ID)
	if d := getDisk(t, e, disk.ID); d.Status.BurnIn == nil || d.Status.BurnIn.State != "passed" {
		t.Fatalf("status = %+v", d.Status)
	}
}

func TestDiskHealthAlerts(t *testing.T) {
	e, m := newModule(t)
	disk := createDisk(t, DiskSpec{Serial: "H0001", Label: "Bay 1", SpinDownMinutes: 15})
	e.MustApply(t, changeset.Request{Title: "Watch", Changes: []changeset.Change{disk}})
	d := getDisk(t, e, disk.ID)
	if !d.Status.Present || d.Status.Name != "sda" || d.Status.Health != HealthHealthy || d.Status.TemperatureC == 0 {
		t.Fatalf("status = %+v", d.Status)
	}
	unit, err := e.Machine.Backend().Units.ReadUnit(context.Background(), system.SpinDownUnit)
	if err != nil || !strings.Contains(string(unit), "ata-SIM_HDD_4TB_H0001 -i 900") {
		t.Fatalf("hd-idle: %s %v", unit, err)
	}
	if err := healthCheck(t, m, "hd-idle")(context.Background(), e.Services); err != nil {
		t.Fatalf("hd-idle runs, but its check says: %v", err)
	}
	if err := e.Machine.Backend().Units.Stop(context.Background(), system.SpinDownUnit); err != nil {
		t.Fatal(err)
	}
	if err := healthCheck(t, m, "hd-idle")(context.Background(), e.Services); err == nil || !strings.Contains(err.Error(), "hd-idle") {
		t.Fatalf("hd-idle stopped, but its check says: %v", err)
	}
	if err := e.Machine.Backend().Units.Start(context.Background(), system.SpinDownUnit); err != nil {
		t.Fatal(err)
	}
	e.Machine.DegradeDisk("sda")
	resync(t, e, disk.ID)
	d = getDisk(t, e, disk.ID)
	if d.Status.Health != HealthFailing || !slices.Contains(d.Status.Problems, "smart_failed") || d.Status.Phase != store.PhaseDegraded {
		t.Fatalf("a failing disk: %+v", d.Status)
	}
	if len(eventsOf(t, e, EventDiskFailing)) != 1 {
		t.Error("no event said the disk is failing")
	}
	items, err := m.inboxItems(context.Background(), e.Services)
	if err != nil || !slices.ContainsFunc(items, func(it inbox.Item) bool {
		return it.Code == "disk_failing" && it.Params["disk"] == "Bay 1" &&
			len(it.Actions) == 1 && it.Actions[0].Type == inbox.ActionOpenResource && it.Actions[0].Target == string(it.Subject)
	}) {
		t.Fatalf("inbox = %+v, %v", items, err)
	}
	// Sleeping, the disk isn't woken to be read.
	e.MustApply(t, changeset.Request{Title: "Sleep", Changes: []changeset.Change{action(disk.ID, Disk.Name(), "spin_down", nil)}})
	resync(t, e, disk.ID)
	if d := getDisk(t, e, disk.ID); d.Status.Power != system.PowerStandby || d.Status.Health != HealthFailing {
		t.Fatalf("asleep: %+v", d.Status)
	}
	// Removed, the last disk takes smartd's watch and hd-idle with it.
	e.MustApply(t, changeset.Request{Title: "Forget", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Disk.Name(), ID: disk.ID}}})
	if _, err := e.Machine.Backend().Units.ReadUnit(context.Background(), system.SpinDownUnit); err == nil {
		t.Error("hd-idle's unit is left")
	}
	e.RequireUnit(t, "smartmontools.service", "inactive")
}

// A disk that is gone from the server says so, and says so again once it
// is back, which ends what the first said.
func TestADiskThatComesBack(t *testing.T) {
	e, _ := newModule(t)
	spare := hdd("sdc", "M0003", 4)
	addDisks(t, e.Machine, spare)
	disk := createDisk(t, DiskSpec{Serial: "M0003", Label: "Bay 3"})
	e.MustApply(t, changeset.Request{Title: "Watch", Changes: []changeset.Change{disk}})
	if d := getDisk(t, e, disk.ID); !d.Status.Present || d.Status.Health != HealthHealthy {
		t.Fatalf("watched: %+v", d.Status)
	}
	if err := e.Machine.RemoveDisk("sdc"); err != nil {
		t.Fatal(err)
	}
	resync(t, e, disk.ID)
	resync(t, e, disk.ID)
	if d := getDisk(t, e, disk.ID); d.Status.Present || d.Status.Phase != store.PhaseDegraded {
		t.Fatalf("gone: %+v", d.Status)
	}
	if n := len(eventsOf(t, e, EventDiskMissing)); n != 1 {
		t.Errorf("told %d times that the disk is gone", n)
	}
	if n := len(eventsOf(t, e, EventDiskBack)); n != 0 {
		t.Errorf("a disk that is gone is back %d times", n)
	}
	addDisks(t, e.Machine, spare)
	resync(t, e, disk.ID)
	resync(t, e, disk.ID)
	if d := getDisk(t, e, disk.ID); !d.Status.Present || d.Status.Health != HealthHealthy || d.Status.Phase == store.PhaseDegraded {
		t.Fatalf("back: %+v", d.Status)
	}
	back := eventsOf(t, e, EventDiskBack)
	if len(back) != 1 || !strings.Contains(back[0].Message, "Bay 3") {
		t.Fatalf("back: %+v", back)
	}
}

// healthCheck finds one of the module's health checks by name.
func healthCheck(t *testing.T, m *Module, name string) func(context.Context, *modules.Services) error {
	t.Helper()
	for _, c := range m.HealthChecks() {
		if c.Name == name {
			return c.Check
		}
	}
	t.Fatalf("no health check %s", name)
	return nil
}
