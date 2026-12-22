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
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// parityLists are SnapRAID's lists of a pool's files, one on each disk, in
// the order it looks for them.
func parityLists(t *testing.T, e *modulestest.Env, pool string) []string {
	t.Helper()
	cfg, err := readSnapraidConfig(context.Background(), e.Machine.Backend().Files, system.SnapraidConfigPath(pool))
	if err != nil || len(cfg.content) < 2 {
		t.Fatalf("the lists of the pool %s: %q, %v", pool, cfg.content, err)
	}
	return cfg.content
}

// damageLists damages the first n of those lists that are there.
func damageLists(t *testing.T, e *modulestest.Env, pool string, n int) {
	t.Helper()
	ctx, files := context.Background(), e.Machine.Backend().Files
	for _, file := range parityLists(t, e, pool) {
		raw, err := files.ReadFile(ctx, file, 1<<20)
		if err != nil || n == 0 {
			continue
		}
		if err := files.WriteFile(ctx, file, append(raw, simDamage...), 0o600, system.Owner{}); err != nil {
			t.Fatal(err)
		}
		n--
	}
}

// listsWhole reports how many of a pool's lists are there and whole.
func listsWhole(t *testing.T, e *modulestest.Env, pool string) int {
	t.Helper()
	n := 0
	for _, file := range parityLists(t, e, pool) {
		if raw, err := e.Machine.Backend().Files.ReadFile(context.Background(), file, 1<<20); err == nil && !simDamaged(raw) {
			n++
		}
	}
	return n
}

func buildParity(id store.ID, name string) changeset.Request {
	return changeset.Request{Title: "Build", Changes: []changeset.Change{action(id, Pool.Name(), "build_parity", ConfirmInput{Confirm: name})}}
}

// A list of the pool's files that is damaged on one disk costs nothing: the
// next run goes on with another disk's copy and writes the damaged one
// anew.
func TestSyncWithAListDamagedOnOneDisk(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8))
	media := builtParityPool(t, e)
	damageLists(t, e, "media", 2)
	e.MustApply(t, changeset.Request{Title: "Sync", Changes: []changeset.Change{action(media, Pool.Name(), "sync", nil)}})
	resync(t, e, media)
	if p := getPool(t, e, media); p.Status.Health != HealthHealthy || p.Status.Parity.Sync != "idle" || !p.Status.Parity.Synced || !p.Status.ParityBuilt {
		t.Errorf("after the sync: %+v, parity %+v", p.Status, p.Status.Parity)
	}
	if n, lists := listsWhole(t, e, "media"), parityLists(t, e, "media"); n != len(lists) {
		t.Errorf("%d of %d lists are whole", n, len(lists))
	}
}

// A list that is damaged on every disk makes the parity useless, which the
// pool says until its parity is built from scratch, and nothing that needs
// the parity is tried meanwhile.
func TestBuildParityFromScratch(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8), hdd("sdd", "M0004", 4))
	media := builtParityPool(t, e)
	markDamaged(t, e, "media", simMark{disk: "disk1", path: "film.mkv"})
	resync(t, e, media)
	all := len(parityLists(t, e, "media"))
	damageLists(t, e, "media", all)
	e.MustApply(t, changeset.Request{Title: "Sync", Changes: []changeset.Change{action(media, Pool.Name(), "sync", nil)}})
	for range 2 {
		resync(t, e, media)
	}
	p := getPool(t, e, media)
	if !slices.Contains(p.Status.Problems, "parity_unreadable") || slices.Contains(p.Status.Problems, "sync_failed") || p.Status.Health != HealthDegraded ||
		!p.Status.Parity.Unreadable || !strings.Contains(p.Status.Message, "Build parity from scratch") {
		t.Fatalf("with no list SnapRAID can read: %+v, parity %+v", p.Status, p.Status.Parity)
	}
	if n := listsWhole(t, e, "media"); n != 0 {
		t.Errorf("%d lists became whole", n)
	}

	submit := func(name string, input any) error {
		_, err := e.Submit(t, changeset.Request{Title: name, Changes: []changeset.Change{action(media, Pool.Name(), name, input)}})
		return err
	}
	if err := submit("repair", nil); !ErrUnreadable.Is(err) {
		t.Errorf("a repair from the parity: %v", err)
	}
	if err := submit("replace_disk", ReplaceDiskInput{Serial: "H0002", With: "M0004", Confirm: "M0004"}); !ErrBusy.Is(err) || !strings.Contains(err.Error(), "build parity from scratch first") {
		t.Errorf("replacing a disk the parity can't rebuild: %v", err)
	}
	if err := submit("build_parity", ConfirmInput{Confirm: "medium"}); !ErrConfirm.Is(err) {
		t.Errorf("with another name: %v", err)
	}

	req := buildParity(media, "media")
	req.DryRun = true
	preview, err := e.Submit(t, req)
	if err != nil || !slices.ContainsFunc(preview.Effects, func(eff system.Effect) bool { return eff.Action == "reset-parity" && eff.Destructive }) {
		t.Fatalf("the preview doesn't say it gives the parity up: %+v, %v", preview, err)
	}
	e.MustApply(t, buildParity(media, "media"))
	resync(t, e, media)
	p = getPool(t, e, media)
	if p.Status.Health != HealthHealthy || !p.Status.ParityBuilt || !p.Status.Parity.Synced || p.Status.Parity.Building || p.Status.Parity.Unreadable || p.Status.Parity.Errors != 0 {
		t.Fatalf("once it was built: %+v, parity %+v", p.Status, p.Status.Parity)
	}
	if n := listsWhole(t, e, "media"); n != all {
		t.Errorf("%d of %d lists are whole", n, all)
	}
	notes, err := e.Machine.Backend().Files.ReadDir(ctx, system.SnapraidNotesDir("media"))
	if err != nil || len(notes) != 0 {
		t.Errorf("notes left: %+v, %v", notes, err)
	}
	if !exists(t, e, "/mnt/racksail/media.disk1/film.mkv") {
		t.Error("a file is gone")
	}
}

// Parity that is given up counts as not built until a sync has come to its
// end, and one that is told to stop, as the server shuts down, goes on by
// itself.
func TestBuildParityThatIsStoppedGoesOn(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8), hdd("sdd", "M0004", 4))
	var stopping atomic.Bool
	var syncs atomic.Int32
	e.Machine.SetProgram("/usr/bin/racksail", func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		if slices.Contains(cmd.Args, "sync") {
			syncs.Add(1)
			if stopping.Load() {
				return system.Output{ExitCode: system.SnapraidStopped}, &system.ExitError{Program: "racksail", ExitCode: system.SnapraidStopped}
			}
		}
		return simulateParityRun(ctx, m, cmd)
	})
	media := builtParityPool(t, e)
	stopping.Store(true)
	syncs.Store(0)
	e.MustApply(t, buildParity(media, "media"))
	if p := getPool(t, e, media); p.Status.ParityBuilt || !p.Status.Parity.Building || syncs.Load() == 0 {
		t.Fatalf("after a build that stopped: %+v, parity %+v, %d syncs", p.Status, p.Status.Parity, syncs.Load())
	}
	// Its parity gives nothing back meanwhile, so a disk that is there
	// isn't replaced.
	_, err := e.Submit(t, changeset.Request{Title: "Replace", Changes: []changeset.Change{action(media, Pool.Name(), "replace_disk", ReplaceDiskInput{Serial: "H0002", With: "M0004", Confirm: "M0004"})}})
	if !ErrBusy.Is(err) || !strings.Contains(err.Error(), "isn't built yet") {
		t.Errorf("replacing a disk meanwhile: %v", err)
	}
	stopping.Store(false)
	resync(t, e, media)
	resync(t, e, media)
	if p := getPool(t, e, media); !p.Status.ParityBuilt || p.Status.Parity.Building || p.Status.Health != HealthHealthy {
		t.Fatalf("once the build could end: %+v, parity %+v", p.Status, p.Status.Parity)
	}
}

// A disk that failed while SnapRAID can't read its list anywhere has lost
// its files. Its replacement says why, and the pool gets its protection
// back by building the parity from the disks it has now.
func TestBuildParityAfterARebuildThatCant(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8), hdd("sdd", "M0004", 4))
	media := builtParityPool(t, e)
	damageLists(t, e, "media", len(parityLists(t, e, "media")))
	if err := e.Machine.RemoveDisk("sdb"); err != nil {
		t.Fatal(err)
	}
	resync(t, e, media)
	if _, err := e.Submit(t, buildParity(media, "media")); !ErrBusy.Is(err) || !strings.Contains(err.Error(), "H0002") {
		t.Errorf("without one of the disks: %v", err)
	}
	cs := e.MustApply(t, changeset.Request{Title: "Replace", Changes: []changeset.Change{action(media, Pool.Name(), "replace_disk", ReplaceDiskInput{Serial: "H0002", With: "M0004", Confirm: "M0004"})}})
	job := waitJob(t, e, replaceJob(t, cs))
	if job.State != jobs.StateFailed || job.Error == nil || !strings.Contains(job.Error.Message, "can't read its list of the files of the pool media") {
		t.Fatalf("the replacement job: %+v, %+v", job, job.Error)
	}
	resync(t, e, media)
	p := getPool(t, e, media)
	if !slices.Contains(p.Status.Problems, "parity_unreadable") || slices.Contains(p.Status.Problems, "rebuild_waiting") || !slices.Equal(p.Status.Parity.Rebuilding, []string{"disk2"}) {
		t.Fatalf("after the rebuild: %+v, parity %+v", p.Status, p.Status.Parity)
	}
	e.MustApply(t, buildParity(media, "media"))
	resync(t, e, media)
	if p := getPool(t, e, media); p.Status.Health != HealthHealthy || !p.Status.ParityBuilt || p.Status.Rebuild != nil || len(held(t, e, "media")) != 0 {
		t.Fatalf("once it was built: %+v, parity %+v", p.Status, p.Status.Parity)
	}
}

// What the parity still holds isn't given up while it is a disk's only
// copy, or while a run of the pool's works with it.
func TestBuildParityRefused(t *testing.T) {
	disks := []PoolDisk{{Serial: "H0001", Role: RoleData, Slot: "disk1"}, {Serial: "H0002", Role: RoleData, Slot: "disk2"}, {Serial: "P0001", Role: RoleParity, Slot: "parity1"}}
	idle := agent.ParityReport{Sync: "idle", Scrub: "idle", Repair: "idle"}
	with := func(change func(*agent.ParityReport)) *agent.ParityReport {
		r := idle
		change(&r)
		return &r
	}
	for name, c := range map[string]struct {
		spec    PoolSpec
		confirm string
		parity  *agent.ParityReport
		gone    string
		// refused is what refuses it, with a reason that has says in it.
		refused func(error) bool
		says    string
	}{
		"parity that is built":          {parity: &idle},
		"parity no one asked about yet": {},
		"a sync that failed":            {parity: with(func(r *agent.ParityReport) { r.Sync = "failed" })},
		"a list that can't be read":     {parity: with(func(r *agent.ParityReport) { r.Unreadable, r.Rebuilding = true, []string{"disk2"} })},
		"another pool's name":           {confirm: "tank", parity: &idle, refused: ErrConfirm.Is},
		"a read-only pool":              {spec: PoolSpec{ReadOnly: true}, parity: &idle, refused: ErrPoolReadOnly.Is},
		"another type of pool":          {spec: PoolSpec{Type: TypeBtrfs}, refused: ErrNotForType.Is},
		"a pool without a parity disk":  {spec: PoolSpec{Disks: disks[:2]}, refused: ErrNotForType.Is},
		"a disk that is gone":           {parity: &idle, gone: "H0002", refused: ErrBusy.Is, says: "only the parity there is can give back what it held"},
		"a disk gone with the list": {
			parity: with(func(r *agent.ParityReport) { r.Unreadable = true }), gone: "H0002", refused: ErrBusy.Is, says: "parity is built from every disk of the pool",
		},
		"a disk being rebuilt": {parity: with(func(r *agent.ParityReport) { r.Rebuilding = []string{"disk2"} }), refused: ErrBusy.Is, says: "being rebuilt"},
		"a sync":               {parity: with(func(r *agent.ParityReport) { r.Sync = "running" }), refused: ErrBusy.Is, says: "brought up to date"},
		"a scrub":              {parity: with(func(r *agent.ParityReport) { r.Scrub = "running" }), refused: ErrBusy.Is, says: "being checked"},
		"a repair":             {parity: with(func(r *agent.ParityReport) { r.Repair = "running" }), refused: ErrBusy.Is, says: "being repaired"},
	} {
		t.Run(name, func(t *testing.T) {
			s := c.spec
			s.Name = "media"
			if s.Type == "" {
				s.Type = TypeParity
			}
			if s.Disks == nil {
				s.Disks = disks
			}
			if c.confirm == "" {
				c.confirm = s.Name
			}
			var ms []member
			for _, d := range s.Disks {
				m := member{PoolDisk: d, Device: "/dev/disk/by-id/ata-" + d.Serial}
				if d.Serial == c.gone {
					m.Device = ""
				}
				ms = append(ms, m)
			}
			obj := &store.Object[PoolSpec, PoolStatus]{Spec: s, Status: PoolStatus{Parity: c.parity}}
			input, err := json.Marshal(ConfirmInput{Confirm: c.confirm})
			if err != nil {
				t.Fatal(err)
			}
			plan, err := planBuildParity(reconcile.ActionRequest{Action: "build_parity", Input: input}, obj, ms)
			if c.refused != nil {
				if err == nil || !c.refused(err) || !strings.Contains(err.Error(), c.says) {
					t.Errorf("refused with %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var ops []string
			for _, st := range plan.Plan.Steps {
				ops = append(ops, st.Op)
			}
			if !slices.Equal(ops, []string{"ResetParity", "StartPoolRun"}) {
				t.Errorf("planned %q", ops)
			}
		})
	}
}

// Parity that is being built from scratch gives nothing back, whatever was
// built before, also while the sync that builds it runs.
func TestObservePoolWhileParityIsBuilt(t *testing.T) {
	spec := PoolSpec{Name: "media", Type: TypeParity, Disks: []PoolDisk{{Serial: "H0001", Slot: "disk1"}, {Serial: "P0001", Role: RoleParity, Slot: "parity1"}}}
	st := PoolStatus{ParityBuilt: true}
	look := func(r agent.ParityReport) {
		observePool(&st, spec, agent.PoolState{Mounted: true, Parity: &r}, nil, time.Now(), defaultSettingsSpec)
	}
	for _, sync := range []string{"running", "idle", "failed"} {
		look(agent.ParityReport{Sync: sync, Scrub: "idle", Repair: "idle", Building: true})
		if st.ParityBuilt {
			t.Errorf("built while its sync is %s", sync)
		}
	}
	look(agent.ParityReport{Sync: "idle", Scrub: "idle", Repair: "idle", Built: true, Synced: true})
	if !st.ParityBuilt {
		t.Error("not built once its sync came to its end")
	}
}
