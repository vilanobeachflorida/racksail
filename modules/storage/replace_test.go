package storage

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// replaceDisk puts a new disk in the place of one of a pool's and waits for
// the job that follows the rebuild.
func replaceDisk(t *testing.T, e *modulestest.Env, pool store.ID, serial, with string) *jobs.Job {
	t.Helper()
	cs := e.MustApply(t, changeset.Request{Title: "Replace " + serial, Changes: []changeset.Change{
		action(pool, Pool.Name(), "replace_disk", ReplaceDiskInput{Serial: serial, With: with, Confirm: with}),
	}})
	var out ReplaceOutput
	if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil || out.Job == "" {
		t.Fatalf("output %s: %v", cs.Changes[0].Output, err)
	}
	return waitJob(t, e, out.Job)
}

func deviceStates(p *store.Object[PoolSpec, PoolStatus]) map[string]string {
	out := map[string]string{}
	for _, d := range p.Status.Devices {
		out[d.Serial] = d.State
	}
	return out
}

func TestBtrfsReplacesAMissingDisk(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdd", "M0004", 4))
	tank := createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Layout: "raid1", Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	e.MustApply(t, changeset.Request{Title: "Tank", Changes: []changeset.Change{tank}})
	ctx := context.Background()
	b := e.Machine.Backend()
	if err := b.Files.WriteFile(ctx, "/mnt/racksail/tank/photo.jpg", []byte("kept twice"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	resync(t, e, tank.ID)
	uuid := getPool(t, e, tank.ID).Status.FSUUID
	// A disk dies. The pool runs on without it, and from now on mounts
	// without it too: udev would hold its other disk back and the kernel
	// refuses a pool that lost a disk unless it is mounted degraded.
	if err := e.Machine.RemoveDisk("sdb"); err != nil {
		t.Fatal(err)
	}
	resync(t, e, tank.ID)
	p := getPool(t, e, tank.ID)
	if p.Status.Health != HealthDegraded || deviceStates(p)["H0002"] != "missing" {
		t.Fatalf("without a disk: %+v", p.Status)
	}
	if unit := readUnit(t, e, system.UnitNameForPath("/mnt/racksail/tank")+".mount"); !strings.Contains(unit, "degraded") {
		t.Fatalf("the mount doesn't mount the pool degraded:\n%s", unit)
	}
	rule, err := b.Files.ReadFile(ctx, system.DegradedRulePath("tank"), 0)
	if err != nil || !strings.Contains(string(rule), uuid) {
		t.Fatalf("the udev rule: %s %v", rule, err)
	}
	e.Machine.Reboot()
	if _, ok := mounted(t, e.Machine, "/mnt/racksail/tank"); !ok {
		t.Fatal("the pool didn't mount after the restart")
	}
	if data, err := b.Files.ReadFile(ctx, "/mnt/racksail/tank/photo.jpg", 0); err != nil || string(data) != "kept twice" {
		t.Fatalf("the pool's file after the restart: %q %v", data, err)
	}
	resync(t, e, tank.ID)
	// What it wrote meanwhile keeps one copy, which the pool says.
	if p := getPool(t, e, tank.ID); !slices.Contains(p.Status.Problems, "mixed_profiles") || p.Status.Health != HealthDegraded {
		t.Fatalf("mounted degraded: %+v", p.Status)
	}
	if job := replaceDisk(t, e, tank.ID, "H0002", "M0004"); job.State != jobs.StateSucceeded {
		t.Fatalf("the replacement job: %+v", job)
	}
	resync(t, e, tank.ID)
	p = getPool(t, e, tank.ID)
	if !slices.Equal(serials(p), []string{"H0001", "M0004"}) {
		t.Fatalf("the pool's disks after the rebuild: %v", serials(p))
	}
	if p.Status.Health != HealthHealthy || len(p.Status.Problems) != 0 || p.Status.Redundancy != 1 {
		t.Fatalf("after the rebuild: %+v", p.Status)
	}
	usage, err := b.Btrfs.Usage(ctx, "/mnt/racksail/tank")
	if err != nil || len(usage.Devices) != 2 || usage.MissingDevices != 0 || usage.MultipleProfiles || usage.Data != "raid1" {
		t.Fatalf("the filesystem after the rebuild: %+v %v", usage, err)
	}
	// With all its disks again, it mounts as it did before.
	if unit := readUnit(t, e, system.UnitNameForPath("/mnt/racksail/tank")+".mount"); strings.Contains(unit, "degraded") {
		t.Fatalf("the pool still mounts degraded:\n%s", unit)
	}
	if _, err := b.Files.Stat(ctx, system.DegradedRulePath("tank")); !errors.Is(err, system.ErrNotFound) {
		t.Fatalf("the udev rule is left: %v", err)
	}
	if len(eventsOf(t, e, EventPoolRebuilt)) != 1 {
		t.Error("no event said the pool was rebuilt")
	}
	e.Machine.Reboot()
	if _, ok := mounted(t, e.Machine, "/mnt/racksail/tank"); !ok {
		t.Fatal("the pool didn't mount after the next restart")
	}
}

// Unraid's cache pool, Btrfs in RAID 1 on the first partitions of two
// SSDs, taken in and made writable, loses the disk it was first mounted
// from as the server's own pools do: it runs and mounts without it, at the
// next boot too, and a new disk takes its place.
func TestTakenInCachePoolReplacesAMissingDisk(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	ctx := context.Background()
	b := e.Machine.Backend()
	addDisks(t, e.Machine, partitioned("sdd", "C0001"), partitioned("sde", "C0002"), ssd("sdf", "C0003"))
	if err := b.Disks.Format(ctx, system.FormatSpec{Type: "btrfs", Devices: []string{"/dev/sdd1", "/dev/sde1"}, Label: "cache", Profiles: system.BtrfsProfiles{Data: "raid1", Metadata: "raid1"}}); err != nil {
		t.Fatal(err)
	}
	plan, err := adopt(t, e, capabilities.PoolItem{Name: "cache", Type: "btrfs", Disks: []capabilities.PoolDisk{
		{Slot: "cache", Role: "data", Serial: "C0001", SizeBytes: 1e12},
		{Slot: "cache2", Role: "data", Serial: "C0002", SizeBytes: 1e12},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Take the cache in", Changes: plan.Changes})
	pool := plan.Pool.ID
	e.MustApply(t, changeset.Request{Title: "Writable", Changes: []changeset.Change{action(pool, Pool.Name(), "make_writable", ConfirmInput{Confirm: "cache"})}})
	resync(t, e, pool)
	if err := b.Files.WriteFile(ctx, "/mnt/racksail/cache/appdata.db", []byte("kept twice"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	uuid := getPool(t, e, pool).Status.FSUUID
	if uuid == "" {
		t.Fatalf("the pool: %+v", getPool(t, e, pool).Status)
	}

	if err := e.Machine.RemoveDisk("sdd"); err != nil {
		t.Fatal(err)
	}
	resync(t, e, pool)
	p := getPool(t, e, pool)
	if p.Status.Health != HealthDegraded || deviceStates(p)["C0001"] != "missing" {
		t.Fatalf("without a disk: %+v", p.Status)
	}
	if unit := readUnit(t, e, system.UnitNameForPath("/mnt/racksail/cache")+".mount"); !strings.Contains(unit, "degraded") || !strings.Contains(unit, uuid) {
		t.Fatalf("the mount doesn't mount the pool degraded by its filesystem:\n%s", unit)
	}
	if rule, err := b.Files.ReadFile(ctx, system.DegradedRulePath("cache"), 0); err != nil || !strings.Contains(string(rule), uuid) {
		t.Fatalf("the udev rule: %s %v", rule, err)
	}
	e.Machine.Reboot()
	if mt, ok := mounted(t, e.Machine, "/mnt/racksail/cache"); !ok || slices.Contains(mt.Options, "ro") {
		t.Fatalf("the pool after the restart: %+v", mt)
	}
	if data, err := b.Files.ReadFile(ctx, "/mnt/racksail/cache/appdata.db", 0); err != nil || string(data) != "kept twice" {
		t.Fatalf("the pool's file after the restart: %q %v", data, err)
	}

	if job := replaceDisk(t, e, pool, "C0001", "C0003"); job.State != jobs.StateSucceeded {
		t.Fatalf("the replacement job: %+v", job)
	}
	resync(t, e, pool)
	p = getPool(t, e, pool)
	if !slices.Equal(serials(p), []string{"C0002", "C0003"}) || p.Status.Health != HealthHealthy || len(p.Status.Problems) != 0 || p.Status.Redundancy != 1 {
		t.Fatalf("after the rebuild: %v %+v", serials(p), p.Status)
	}
	if unit := readUnit(t, e, system.UnitNameForPath("/mnt/racksail/cache")+".mount"); strings.Contains(unit, "degraded") {
		t.Fatalf("the pool still mounts degraded:\n%s", unit)
	}
	if _, err := b.Files.Stat(ctx, system.DegradedRulePath("cache")); !errors.Is(err, system.ErrNotFound) {
		t.Fatalf("the udev rule is left: %v", err)
	}
	e.Machine.Reboot()
	resync(t, e, pool)
	if _, ok := mounted(t, e.Machine, "/mnt/racksail/cache"); !ok {
		t.Fatal("the pool didn't mount after the next restart")
	}
	if data, err := b.Files.ReadFile(ctx, "/mnt/racksail/cache/appdata.db", 0); err != nil || string(data) != "kept twice" {
		t.Fatalf("the pool's file after the rebuild: %q %v", data, err)
	}
}

func TestBtrfsReplacesADiskThatIsThere(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdd", "M0004", 8))
	tank := createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Layout: "raid1", Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	e.MustApply(t, changeset.Request{Title: "Tank", Changes: []changeset.Change{tank}})
	resync(t, e, tank.ID)
	// The disk the pool was made on, and mounted from, gives way to a
	// larger one.
	if job := replaceDisk(t, e, tank.ID, "H0001", "M0004"); job.State != jobs.StateSucceeded {
		t.Fatalf("the replacement job: %+v", job)
	}
	resync(t, e, tank.ID)
	p := getPool(t, e, tank.ID)
	if !slices.Equal(serials(p), []string{"H0002", "M0004"}) || p.Status.Health != HealthHealthy || len(p.Status.Problems) != 0 {
		t.Fatalf("after the rebuild: %v %+v", serials(p), p.Status)
	}
	if _, ok := mounted(t, e.Machine, "/mnt/racksail/tank"); !ok {
		t.Fatal("the pool isn't mounted")
	}
	// The old disk is free again, for another pool or a burn-in.
	disks, err := e.Machine.Backend().Disks.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range disks {
		if d.Serial == "H0001" && d.FSType != "" {
			t.Fatalf("the old disk still holds %s", d.FSType)
		}
	}
}

func TestBtrfsWontRebuildWhatHadOneCopy(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdd", "M0004", 4))
	tank := createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Layout: "single", Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	e.MustApply(t, changeset.Request{Title: "Tank", Changes: []changeset.Change{tank}})
	resync(t, e, tank.ID)
	if err := e.Machine.RemoveDisk("sdb"); err != nil {
		t.Fatal(err)
	}
	resync(t, e, tank.ID)
	if p := getPool(t, e, tank.ID); p.Status.Health != HealthFailing {
		t.Fatalf("a single pool without a disk: %+v", p.Status)
	}
	_, err := e.Submit(t, changeset.Request{Title: "Replace", Changes: []changeset.Change{
		action(tank.ID, Pool.Name(), "replace_disk", ReplaceDiskInput{Serial: "H0002", With: "M0004", Confirm: "M0004"}),
	}})
	if err == nil || !strings.Contains(err.Error(), "kept a copy") {
		t.Fatalf("rebuilding what had one copy: %v", err)
	}
}

// allowZFS has an admin allow ZFS, makes a pool, which installs it, and
// enrolls its key and restarts the server as Secure Boot asks.
func allowZFS(t *testing.T, e *modulestest.Env, m *Module, pool changeset.Change) {
	t.Helper()
	ctx := context.Background()
	id, _ := e.Manager.Resource("storage")
	mod, err := modules.Kind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	spec := mod.Spec
	spec.OptIn = append(spec.OptIn, "zfs")
	e.MustApply(t, changeset.Request{Title: "Allow ZFS", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: modules.Kind.Name(), ID: id, Spec: jsonOf(t, spec)}}})
	if _, err := e.Submit(t, changeset.Request{Title: "Pool", Changes: []changeset.Change{pool}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.enrollKey(ctx, "one-time password", false); err != nil {
		t.Fatal(err)
	}
	e.Machine.Reboot()
	resync(t, e, pool.ID)
}

func TestZFSReplacesAMissingDisk(t *testing.T) {
	m := New()
	e := modulestest.New(t, modulestest.Options{Machine: fastMachine()}, m)
	e.TurnOn(t, "storage")
	addDisks(t, e.Machine, hdd("sdd", "M0004", 4))
	deep := createPool(t, PoolSpec{Name: "deep", Type: TypeZFS, Layout: "mirror", Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	allowZFS(t, e, m, deep)
	p := getPool(t, e, deep.ID)
	if p.Status.Health != HealthHealthy || p.Status.Redundancy != 1 {
		t.Fatalf("the mirror: %+v", p.Status)
	}
	if err := e.Machine.RemoveDisk("sdb"); err != nil {
		t.Fatal(err)
	}
	resync(t, e, deep.ID)
	p = getPool(t, e, deep.ID)
	// The pool still names the disk that is gone, which is how it is
	// replaced.
	var gone PoolDeviceStatus
	for _, d := range p.Status.Devices {
		if d.Serial == "H0002" {
			gone = d
		}
	}
	if p.Status.Health != HealthDegraded || gone.State != "missing" || !strings.HasSuffix(gone.PoolPath, "_H0002") {
		t.Fatalf("without a disk: %+v", p.Status)
	}
	if job := replaceDisk(t, e, deep.ID, "H0002", "M0004"); job.State != jobs.StateSucceeded {
		t.Fatalf("the replacement job: %+v", job)
	}
	resync(t, e, deep.ID)
	p = getPool(t, e, deep.ID)
	if !slices.Equal(serials(p), []string{"H0001", "M0004"}) || p.Status.Health != HealthHealthy || len(p.Status.Problems) != 0 {
		t.Fatalf("after the resilver: %v %+v", serials(p), p.Status)
	}
	pools, err := e.Machine.Backend().ZFS.Pools(context.Background())
	if err != nil || len(pools) != 1 || pools[0].State != "ONLINE" {
		t.Fatalf("the ZFS pool: %+v %v", pools, err)
	}
	if len(eventsOf(t, e, EventPoolRebuilt)) != 1 {
		t.Error("no event said the pool was rebuilt")
	}
}
