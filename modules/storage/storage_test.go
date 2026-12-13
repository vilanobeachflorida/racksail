package storage

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

func init() {
	// The jobs look at what they follow often in tests.
	pollEvery = 20 * time.Millisecond
}

func newEnv(t *testing.T, opts modulestest.Options) *modulestest.Env {
	t.Helper()
	e := modulestest.New(t, opts, New())
	e.TurnOn(t, "storage")
	return e
}

func jsonOf(t testing.TB, v any) json.RawMessage { return modulestest.JSON(t, v) }

// createPool creates a pool as someone who typed its name to confirm it.
func createPool(t testing.TB, spec PoolSpec) changeset.Change {
	return changeset.Change{Op: changeset.OpCreate, Kind: Pool.Name(), ID: store.NewID("pool"), Scope: store.ServerScope(), Spec: jsonOf(t, spec), Confirm: spec.Name}
}

func createDisk(t testing.TB, spec DiskSpec) changeset.Change {
	return changeset.Change{Op: changeset.OpCreate, Kind: Disk.Name(), ID: store.NewID("disk"), Scope: store.ServerScope(), Spec: jsonOf(t, spec)}
}

func createVolume(t testing.TB, spec VolumeSpec) changeset.Change {
	return changeset.Change{Op: changeset.OpCreate, Kind: Volume.Name(), ID: store.NewID("vol"), Scope: store.ServerScope(), Spec: jsonOf(t, spec)}
}

func action(id store.ID, kind, name string, input any) changeset.Change {
	raw, _ := json.Marshal(input)
	if input == nil {
		raw = nil
	}
	return changeset.Change{Op: changeset.OpAction, Kind: kind, ID: id, Action: name, Input: raw}
}

func getPool(t *testing.T, e *modulestest.Env, id store.ID) *store.Object[PoolSpec, PoolStatus] {
	t.Helper()
	obj, err := Pool.Get(context.Background(), e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

func getDisk(t *testing.T, e *modulestest.Env, id store.ID) *store.Object[DiskSpec, DiskStatus] {
	t.Helper()
	obj, err := Disk.Get(context.Background(), e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

func getVolume(t *testing.T, e *modulestest.Env, id store.ID) *store.Object[VolumeSpec, VolumeStatus] {
	t.Helper()
	obj, err := Volume.Get(context.Background(), e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

// mounted reports whether something is mounted at target on the simulated
// server.
func mounted(t *testing.T, m *sim.Machine, target string) (system.Mount, bool) {
	t.Helper()
	list, err := m.Backend().Mounts.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, mt := range list {
		if mt.Target == target {
			return mt, true
		}
	}
	return system.Mount{}, false
}

func installed(t *testing.T, m *sim.Machine, pkg string) bool {
	t.Helper()
	found, err := m.Backend().Packages.Installed(context.Background(), pkg)
	if err != nil {
		t.Fatal(err)
	}
	return len(found) > 0
}

// addDisks puts more disks in the simulated server, as a test needs them.
func addDisks(t *testing.T, m *sim.Machine, disks ...system.Disk) {
	t.Helper()
	for _, d := range disks {
		if err := m.AddDisk(d); err != nil {
			t.Fatal(err)
		}
	}
}

func hdd(name, serial string, tb int64) system.Disk {
	return system.Disk{Name: name, Model: "SIM HDD", Serial: serial, SizeBytes: tb * 1000 * 1000 * 1000 * 1000, Rotational: true, Transport: "sata"}
}

func TestLifecycle(t *testing.T) {
	var poolID store.ID
	modulestest.Lifecycle(t, New(), modulestest.Use{
		Changes: func(e *modulestest.Env) []changeset.Change {
			pool := createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
			poolID = pool.ID
			return []changeset.Change{
				createDisk(t, DiskSpec{Serial: "H0001", SpinDownMinutes: 30}),
				createDisk(t, DiskSpec{Serial: "H0002"}),
				pool,
				createVolume(t, VolumeSpec{Pool: pool.ID, Name: "media", Purpose: "share", QuotaBytes: 1 << 40}),
			}
		},
		Check: func(t *testing.T, e *modulestest.Env) {
			mt, ok := mounted(t, e.Machine, "/mnt/racksail/tank")
			if !ok || mt.FSType != "btrfs" {
				t.Fatalf("the pool isn't mounted: %+v", mt)
			}
			e.RequireUnit(t, "smartmontools.service", "active")
			e.RequireUnit(t, system.SpinDownUnit, "active")
			e.RequireUnit(t, system.ScrubTimerUnit("tank"), "active")
			p := getPool(t, e, poolID)
			if p.Status.Health != HealthHealthy || p.Status.SizeBytes == 0 {
				t.Fatalf("the pool's status: %+v", p.Status)
			}
		},
		Packages: []string{"xfsprogs", "dosfstools", "gdisk"},
	})
}

// A Btrfs pool is mounted by its first disk while its filesystem is new,
// and by the filesystem's UUID once that is known, which the reconcile
// that learns it has carried out at once, so the next resync finds nothing
// to put back.
func TestBtrfsPoolMountsByItsUUID(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, modulestest.Options{})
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
	// The queue works before the pool is made, as in the panel, since what
	// is asked of it before then is dropped.
	for deadline := time.Now().Add(30 * time.Second); e.Runner.Stats().Resyncs == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the queue didn't start")
		}
	}
	pool := createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	e.MustApply(t, changeset.Request{Title: "Create tank", Changes: []changeset.Change{pool}})
	p := getPool(t, e, pool.ID)
	if p.Status.FSUUID == "" {
		t.Fatalf("the pool's filesystem has no UUID: %+v", p.Status)
	}
	unit := system.MountUnit{Where: poolMount("tank")}.Name()
	what := "What=" + system.DiskByUUIDDir + "/" + p.Status.FSUUID + "\n"
	idle := func() bool {
		st := e.Runner.Stats()
		return st.Resyncs > 0 && st.Queued == 0 && st.Running == 0
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		content, err := e.Machine.Backend().Units.ReadUnit(ctx, unit)
		if err == nil && strings.Contains(string(content), what) && idle() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the pool isn't mounted by its filesystem's UUID: %v\n%s", err, content)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if mt, ok := mounted(t, e.Machine, poolMount("tank")); !ok || mt.FSType != "btrfs" {
		t.Fatalf("the pool isn't mounted: %+v", mt)
	}
	if err := e.Runner.Resync(ctx, pool.ID); err != nil {
		t.Fatal(err)
	}
	if n := e.Runner.Stats().Drift; n != 0 {
		t.Errorf("%d reconciles were taken for drift", n)
	}
	if c, ok := getPool(t, e, pool.ID).Status.Condition("Drifted"); ok {
		t.Errorf("the pool is marked as drifted: %+v", c)
	}
}

func TestBtrfsPoolFlow(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	addDisks(t, e.Machine, hdd("sdc", "H0003", 4), hdd("sdd", "H0004", 4))
	pool := createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	volume := createVolume(t, VolumeSpec{Pool: pool.ID, Name: "photos", Purpose: "share", QuotaBytes: 100 << 30})
	preview, err := e.Submit(t, changeset.Request{Title: "Create tank", DryRun: true, Changes: []changeset.Change{pool, volume}})
	if err != nil {
		t.Fatal(err)
	}
	var formats int
	for _, eff := range preview.Effects {
		if eff.Action == "format" && eff.Destructive {
			formats++
		}
	}
	if formats != 1 {
		t.Fatalf("the preview should show the disks are formatted: %+v", preview.Effects)
	}
	e.MustApply(t, changeset.Request{Title: "Create tank", Changes: []changeset.Change{pool, volume}})
	p := getPool(t, e, pool.ID)
	if p.Status.Profiles == nil || p.Status.Profiles.Data != "raid1" || p.Status.Redundancy != 1 || p.Status.FSUUID == "" {
		t.Fatalf("the pool's status: %+v", p.Status)
	}
	for _, d := range p.Status.Devices {
		if d.State != "online" {
			t.Fatalf("disk %s is %s", d.Serial, d.State)
		}
	}
	v := getVolume(t, e, volume.ID)
	if v.Status.Path != "/mnt/racksail/tank/shares/photos" || v.Status.QuotaBytes != 100<<30 {
		t.Fatalf("the volume's status: %+v", v.Status)
	}
	// A snapshot, then what the volume holds changes, and the snapshot
	// puts it back.
	files := e.Machine.Backend().Files
	ctx := context.Background()
	if err := files.WriteFile(ctx, v.Status.Path+"/a.jpg", []byte("first"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Snapshot", Changes: []changeset.Change{action(volume.ID, Volume.Name(), "snapshot", SnapshotInput{Name: "before"})}})
	if err := files.WriteFile(ctx, v.Status.Path+"/a.jpg", []byte("second"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Submit(t, changeset.Request{Title: "Restore", Changes: []changeset.Change{action(volume.ID, Volume.Name(), "restore_snapshot", RestoreInput{Name: "before", Confirm: "wrong"})}}); err == nil || !strings.Contains(err.Error(), "photos") {
		t.Fatalf("a restore without its typed confirmation went through: %v", err)
	}
	e.MustApply(t, changeset.Request{Title: "Restore", Changes: []changeset.Change{action(volume.ID, Volume.Name(), "restore_snapshot", RestoreInput{Name: "before", Confirm: "photos"})}})
	if data, err := files.ReadFile(ctx, v.Status.Path+"/a.jpg", 0); err != nil || string(data) != "first" {
		t.Fatalf("the restore left %q, %v", data, err)
	}
	e.Settle(t)
	if v := getVolume(t, e, volume.ID); len(v.Status.Snapshots) != 1 || v.Status.Snapshots[0].Name != "before" {
		t.Fatalf("the volume's snapshots: %+v", v.Status.Snapshots)
	}
	// Two more disks, and the pool becomes raid10.
	for _, s := range []string{"H0003", "H0004"} {
		e.MustApply(t, changeset.Request{Title: "Add " + s, Changes: []changeset.Change{action(pool.ID, Pool.Name(), "add_disk", AddDiskInput{Serial: s, Confirm: s})}})
	}
	e.MustApply(t, changeset.Request{Title: "Raid10", Changes: []changeset.Change{action(pool.ID, Pool.Name(), "balance", BalanceInput{Layout: "raid10"})}})
	usage, err := e.Machine.Backend().Btrfs.Usage(ctx, "/mnt/racksail/tank")
	if err != nil {
		t.Fatal(err)
	}
	if len(usage.Devices) != 4 || usage.Data != "raid10" {
		t.Fatalf("the filesystem after growing: %+v", usage)
	}
	if p := getPool(t, e, pool.ID); p.Spec.Layout != "raid10" || len(p.Spec.Disks) != 4 {
		t.Fatalf("the pool's settings after growing: %+v", p.Spec)
	}
	// A pool with volumes isn't removed; once its volume goes, it is, and
	// its disks keep their data.
	if _, err := e.Submit(t, changeset.Request{Title: "Remove tank", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Pool.Name(), ID: pool.ID}}}); err == nil || !strings.Contains(err.Error(), "volumes") {
		t.Fatalf("removing a pool with volumes: %v", err)
	}
	e.MustApply(t, changeset.Request{Title: "Remove tank", Changes: []changeset.Change{
		{Op: changeset.OpDelete, Kind: Volume.Name(), ID: volume.ID}, {Op: changeset.OpDelete, Kind: Pool.Name(), ID: pool.ID},
	}})
	if _, ok := mounted(t, e.Machine, "/mnt/racksail/tank"); ok {
		t.Fatal("the pool is still mounted")
	}
	units, _ := e.Machine.Backend().Units.List(ctx, "racksail-scrub-tank*")
	for _, u := range units {
		if u.LoadState != "not-found" {
			t.Fatalf("the pool's unit %s is left", u.Name)
		}
	}
}
