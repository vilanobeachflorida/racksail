package storage

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestParityPoolTakesOutOnlyItsHighestParity(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8), hdd("sdd", "P0002", 8))
	media := createPool(t, PoolSpec{Name: "media", Type: TypeParity, Disks: []PoolDisk{
		{Serial: "H0001"}, {Serial: "H0002"}, {Serial: "P0001", Role: RoleParity}, {Serial: "P0002", Role: RoleParity},
	}})
	e.MustApply(t, changeset.Request{Title: "Media", Changes: []changeset.Change{media}})
	resync(t, e, media.ID)
	if p := getPool(t, e, media.ID); !p.Status.ParityBuilt || p.Status.Redundancy != 2 {
		t.Fatalf("the pool's status: %+v", p.Status)
	}
	takeOut := func(serial, confirm string) error {
		_, err := e.Submit(t, changeset.Request{Title: "Take out " + serial, Changes: []changeset.Change{
			action(media.ID, Pool.Name(), "remove_disk", RemoveDiskInput{Serial: serial, Confirm: confirm}),
		}})
		return err
	}
	if err := takeOut("P0002", "P0002"); err == nil || !strings.Contains(err.Error(), "media") {
		t.Fatalf("taken out without the pool's name typed: %v", err)
	}
	// A data disk holds its own files, which would leave the pool with it.
	if err := takeOut("H0001", "media"); err == nil || !strings.Contains(err.Error(), "replaced") {
		t.Fatalf("taking out a data disk: %v", err)
	}
	// The first parity level stays while there is a second.
	if err := takeOut("P0001", "media"); err == nil || !strings.Contains(err.Error(), "highest parity") {
		t.Fatalf("taking out the first parity disk: %v", err)
	}
	// Nor does a change of the pool's settings drop a data disk.
	spec := getPool(t, e, media.ID).Spec
	spec.Disks = slices.DeleteFunc(slices.Clone(spec.Disks), func(d PoolDisk) bool { return d.Serial == "H0002" })
	if _, err := e.Submit(t, changeset.Request{Title: "Drop", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Pool.Name(), ID: media.ID, Spec: jsonOf(t, spec)}}}); err == nil {
		t.Fatal("a change of the settings dropped a data disk")
	}
	e.MustApply(t, changeset.Request{Title: "Take out P0002", Changes: []changeset.Change{
		action(media.ID, Pool.Name(), "remove_disk", RemoveDiskInput{Serial: "P0002", Confirm: "media"}),
	}})
	resync(t, e, media.ID)
	p := getPool(t, e, media.ID)
	if len(p.Spec.Disks) != 3 || p.Status.Redundancy != 1 || p.Status.Health != HealthHealthy {
		t.Fatalf("after taking out the second parity disk: %+v %+v", p.Spec.Disks, p.Status)
	}
	ctx := context.Background()
	conf, err := e.Machine.Backend().Files.ReadFile(ctx, system.SnapraidConfigPath("media"), 0)
	if err != nil || !strings.Contains(string(conf), "parity /mnt/racksail/media.parity1/snapraid.parity") || strings.Contains(string(conf), "parity2") {
		t.Fatalf("snapraid.conf: %s %v", conf, err)
	}
	if _, ok := mounted(t, e.Machine, "/mnt/racksail/media.parity2"); ok {
		t.Error("the parity disk taken out is still mounted")
	}
	// SnapRAID still runs on what is left.
	e.MustApply(t, changeset.Request{Title: "Sync", Changes: []changeset.Change{action(media.ID, Pool.Name(), "sync", nil)}})
	resync(t, e, media.ID)
	if p := getPool(t, e, media.ID); p.Status.Parity == nil || p.Status.Parity.Sync == "failed" || slices.Contains(p.Status.Problems, "sync_failed") {
		t.Fatalf("the sync after taking out a parity disk: %+v", p.Status)
	}
}

func TestSimulatedSnapraidRefusesADroppedDataDisk(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8))
	media := createPool(t, PoolSpec{Name: "media", Type: TypeParity, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}, {Serial: "P0001", Role: RoleParity}}})
	e.MustApply(t, changeset.Request{Title: "Media", Changes: []changeset.Change{media}})
	resync(t, e, media.ID)
	// SnapRAID refuses every run once the configuration lost a data disk its
	// content files list, which is why the pool never drops one.
	ctx := context.Background()
	files := e.Machine.Backend().Files
	path := system.SnapraidConfigPath("media")
	conf, err := files.ReadFile(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, line := range strings.Split(string(conf), "\n") {
		if !strings.HasPrefix(line, "data disk2 ") {
			kept = append(kept, line)
		}
	}
	if err := files.WriteFile(ctx, path, []byte(strings.Join(kept, "\n")), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	_, err = e.Machine.Backend().Exec.Run(ctx, system.Command{Path: "/usr/bin/snapraid", Args: []string{"--conf", path, "status"}})
	if err == nil || !strings.Contains(err.Error(), "Disk 'disk2'") {
		t.Fatalf("snapraid status without disk2: %v", err)
	}
}

func TestDiskActions(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	used := system.Disk{Name: "sdc", Model: "SIM HDD", Serial: "W0001", SizeBytes: 2e12, Rotational: true, Transport: "sata", FSType: "xfs", Label: "old"}
	addDisks(t, e.Machine, used)
	disk := createDisk(t, DiskSpec{Serial: "W0001", Label: "Spare"})
	member := createDisk(t, DiskSpec{Serial: "H0001", Label: "Bay 1"})
	pool := createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	e.MustApply(t, changeset.Request{Title: "Watch", Changes: []changeset.Change{disk, member, pool}})
	ctx := context.Background()

	// Refresh reads the health now.
	before := getDisk(t, e, disk.ID).Status.CheckedAt
	e.MustApply(t, changeset.Request{Title: "Refresh", Changes: []changeset.Change{action(disk.ID, Disk.Name(), "refresh", nil)}})
	resync(t, e, disk.ID)
	if d := getDisk(t, e, disk.ID); d.Status.CheckedAt.Before(before) || d.Status.Health != HealthHealthy || d.Status.TemperatureC == 0 {
		t.Fatalf("after a refresh: %+v", d.Status)
	}

	// A self-test runs on the disk.
	e.MustApply(t, changeset.Request{Title: "Test", Changes: []changeset.Change{action(disk.ID, Disk.Name(), "self_test", SelfTestInput{Long: true})}})
	resync(t, e, disk.ID)
	if d := getDisk(t, e, disk.ID); d.Status.SelfTest == nil || d.Status.SelfTest.Status != "running" || d.Status.SelfTest.Type != "long" {
		t.Fatalf("after starting a self-test: %+v", d.Status.SelfTest)
	}

	// A burn-in stops when asked, and its job says so.
	cs, err := e.Submit(t, changeset.Request{Title: "Burn in", Changes: []changeset.Change{action(disk.ID, Disk.Name(), "burn_in", BurnInInput{Confirm: "W0001"})}})
	var out BurnInOutput
	if err != nil || cs.State != changeset.StateApplied || json.Unmarshal(cs.Changes[0].Output, &out) != nil || out.Job == "" {
		t.Fatalf("the burn-in: %+v %v", cs, err)
	}
	if cs, err := e.Submit(t, changeset.Request{Title: "Stop", Changes: []changeset.Change{action(disk.ID, Disk.Name(), "stop_burn_in", nil)}}); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("stopping the burn-in: %+v %v", cs, err)
	}
	state, err := e.Machine.Backend().Tasks.BurnIn(ctx, "sdc")
	if err != nil || state.State != "stopped" {
		t.Fatalf("after stopping the burn-in: %+v %v", state, err)
	}
	if job := waitJob(t, e, out.Job); job.State != jobs.StateFailed || job.Error == nil || job.Error.Code != ErrBurnInStopped.Code {
		t.Fatalf("the stopped burn-in's job: %s %+v", job.State, job.Error)
	}

	// Wiping asks for the serial, leaves a pool's disks alone, and clears
	// what a free disk held.
	wipe := func(id store.ID, confirm string) error {
		_, err := e.Submit(t, changeset.Request{Title: "Wipe", Changes: []changeset.Change{action(id, Disk.Name(), "wipe", ConfirmInput{Confirm: confirm})}})
		return err
	}
	if err := wipe(disk.ID, "Spare"); err == nil || !strings.Contains(err.Error(), "W0001") {
		t.Fatalf("wiped without the serial typed: %v", err)
	}
	if err := wipe(member.ID, "H0001"); err == nil || !strings.Contains(err.Error(), "tank") {
		t.Fatalf("wiped a disk of a pool: %v", err)
	}
	preview, err := e.Submit(t, changeset.Request{Title: "Wipe", DryRun: true, Changes: []changeset.Change{action(disk.ID, Disk.Name(), "wipe", ConfirmInput{Confirm: "W0001"})}})
	if err != nil || !slices.ContainsFunc(preview.Effects, func(eff system.Effect) bool { return eff.Destructive }) {
		t.Fatalf("the wipe's preview doesn't say it destroys data: %+v %v", preview.Effects, err)
	}
	e.MustApply(t, changeset.Request{Title: "Wipe", Changes: []changeset.Change{action(disk.ID, Disk.Name(), "wipe", ConfirmInput{Confirm: "W0001"})}})
	list, err := e.Machine.Backend().Disks.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range list {
		if d.Serial == "W0001" && (d.FSType != "" || d.Label != "") {
			t.Fatalf("the wiped disk still holds %s %q", d.FSType, d.Label)
		}
	}
}

func TestVolumeDeletesASnapshot(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	pool := createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	volume := createVolume(t, VolumeSpec{Pool: pool.ID, Name: "photos", Purpose: "share"})
	e.MustApply(t, changeset.Request{Title: "Tank", Changes: []changeset.Change{pool, volume}})
	for _, name := range []string{"monday", "tuesday"} {
		e.MustApply(t, changeset.Request{Title: "Snapshot", Changes: []changeset.Change{action(volume.ID, Volume.Name(), "snapshot", SnapshotInput{Name: name})}})
	}
	resync(t, e, volume.ID)
	if v := getVolume(t, e, volume.ID); len(v.Status.Snapshots) != 2 {
		t.Fatalf("snapshots = %+v", v.Status.Snapshots)
	}
	if _, err := e.Submit(t, changeset.Request{Title: "Delete", Changes: []changeset.Change{action(volume.ID, Volume.Name(), "delete_snapshot", SnapshotNameInput{Name: "../etc"})}}); err == nil {
		t.Fatal("deleted a snapshot by a path")
	}
	e.MustApply(t, changeset.Request{Title: "Delete", Changes: []changeset.Change{action(volume.ID, Volume.Name(), "delete_snapshot", SnapshotNameInput{Name: "monday"})}})
	resync(t, e, volume.ID)
	v := getVolume(t, e, volume.ID)
	if len(v.Status.Snapshots) != 1 || v.Status.Snapshots[0].Name != "tuesday" {
		t.Fatalf("after deleting monday: %+v", v.Status.Snapshots)
	}
}

func TestSettingsWatchTheDisks(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	ctx := context.Background()
	files := e.Machine.Backend().Files
	disk := createDisk(t, DiskSpec{Serial: "H0001"})
	e.MustApply(t, changeset.Request{Title: "Watch", Changes: []changeset.Change{disk}})
	conf := func() string {
		t.Helper()
		raw, err := files.ReadFile(ctx, system.SmartdConfigFile, 0)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	if c := conf(); !strings.Contains(c, "S/../../7/02") || !strings.Contains(c, "-W 4,50,60") {
		t.Fatalf("smartd.conf by default: %s", c)
	}
	e.RequireUnit(t, "smartmontools.service", "active")

	midnight := 0
	settings := changeset.Change{Op: changeset.OpCreate, Kind: Settings.Name(), ID: store.NewID(Settings.Info().Prefix), Scope: store.ServerScope(),
		Spec: jsonOf(t, SettingsSpec{Monitoring: true, ShortTest: "daily", LongTest: "off", TestHour: &midnight, TemperatureWarnC: 45, TemperatureCritC: 55})}
	if _, err := e.Submit(t, changeset.Request{Title: "Too hot", DryRun: true, Changes: []changeset.Change{{
		Op: settings.Op, Kind: settings.Kind, ID: settings.ID, Scope: settings.Scope,
		Spec: jsonOf(t, SettingsSpec{Monitoring: true, TemperatureWarnC: 60, TemperatureCritC: 55}),
	}}}); err == nil {
		t.Fatal("a warning above the critical temperature was taken")
	}
	e.MustApply(t, changeset.Request{Title: "Settings", Changes: []changeset.Change{settings}})
	c := conf()
	if !strings.Contains(c, "S/../.././00") || strings.Contains(c, "L/") || !strings.Contains(c, "-W 4,45,55") {
		t.Fatalf("smartd.conf with midnight tests: %s", c)
	}
	obj, err := Settings.Get(ctx, e.Store, settings.ID)
	if err != nil || obj.Spec.TestHour == nil || *obj.Spec.TestHour != 0 || obj.Status.Phase != store.PhaseReady {
		t.Fatalf("the settings: %+v %v", obj, err)
	}

	// Without monitoring, smartd stops.
	off := obj.Spec
	off.Monitoring = false
	e.MustApply(t, changeset.Request{Title: "Off", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Settings.Name(), ID: settings.ID, Spec: jsonOf(t, off)}}})
	e.RequireUnit(t, "smartmontools.service", "inactive")

	// The thresholds also judge the disks and pools.
	on := off
	on.Monitoring, on.TemperatureWarnC, on.TemperatureCritC = true, 30, 35
	e.MustApply(t, changeset.Request{Title: "On", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Settings.Name(), ID: settings.ID, Spec: jsonOf(t, on)}}})
	e.RequireUnit(t, "smartmontools.service", "active")
	resync(t, e, disk.ID)
	if d := getDisk(t, e, disk.ID); d.Status.Health == HealthHealthy || !slices.Contains(d.Status.Problems, "temperature") {
		t.Fatalf("a disk above the critical temperature: %+v", d.Status)
	}
}

func TestHooksPatchTheGeneratedConfiguration(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	register := func(point string, patch func(doc map[string]any)) {
		t.Helper()
		err := e.Services.Hooks.Registry.Register(hooks.Registration{
			Point: hooks.Point(point), Kind: hooks.System, Owner: "addon:test", Deadline: time.Second,
			OnConfig: func(ctx context.Context, p *hooks.ConfigPatch) error {
				patch(p.Config)
				return nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	register("system.smartd.config", func(doc map[string]any) { doc["hour"] = 23 })
	register("system.hdidle.config", func(doc map[string]any) {
		for _, d := range doc["disks"].([]any) {
			d.(map[string]any)["idleMinutes"] = 45
		}
	})
	register("system.mergerfs.config", func(doc map[string]any) { doc["create"] = "mfs" })
	register("system.mover.config", func(doc map[string]any) { doc["at"] = "05:15" })
	// A patch that breaks the file is thrown away.
	register("system.smartd.config", func(doc map[string]any) { doc["shortTest"] = "hourly" })

	addDisks(t, e.Machine, hdd("sdc", "P0001", 8), system.Disk{Name: "nvme2n1", Model: "SIM SSD", Serial: "N0002", SizeBytes: 1e12, Transport: "nvme"})
	disk := createDisk(t, DiskSpec{Serial: "H0001", SpinDownMinutes: 15})
	cache := createPool(t, PoolSpec{Name: "fast", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "S0002"}, {Serial: "N0002"}}})
	media := createPool(t, PoolSpec{Name: "media", Type: TypeParity, Cache: &PoolCache{Pool: cache.ID},
		Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}, {Serial: "P0001", Role: RoleParity}}})
	e.MustApply(t, changeset.Request{Title: "Disks", Changes: []changeset.Change{disk, cache}})
	e.MustApply(t, changeset.Request{Title: "Media", Changes: []changeset.Change{media}})
	ctx := context.Background()
	b := e.Machine.Backend()
	if conf, err := b.Files.ReadFile(ctx, system.SmartdConfigFile, 0); err != nil || !strings.Contains(string(conf), "S/../../7/23") {
		t.Errorf("smartd.conf: %s %v", conf, err)
	}
	if unit, err := b.Units.ReadUnit(ctx, system.SpinDownUnit); err != nil || !strings.Contains(string(unit), "-i 2700") {
		t.Errorf("hd-idle: %s %v", unit, err)
	}
	if unit, err := b.Units.ReadUnit(ctx, system.UnitNameForPath("/mnt/racksail/media")+".mount"); err != nil || !strings.Contains(string(unit), "category.create=mfs") {
		t.Errorf("the union: %s %v", unit, err)
	}
	if unit, err := b.Units.ReadUnit(ctx, system.MoverUnitName("media", "timer")); err != nil || !strings.Contains(string(unit), "05:15") {
		t.Errorf("the mover's timer: %s %v", unit, err)
	}
}

func TestPoolInboxItemsKeepTheirOwnParams(t *testing.T) {
	e, m := newModule(t)
	pool := createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	e.MustApply(t, changeset.Request{Title: "Tank", Changes: []changeset.Change{pool}})
	// The pool is nearly full and degraded at once.
	ctx := context.Background()
	obj := getPool(t, e, pool.ID)
	obj.Status.Health, obj.Status.Problems = HealthDegraded, []string{"degraded"}
	obj.Status.SizeBytes, obj.Status.UsedBytes = 100, 95
	if err := store.SetStatus(ctx, e.Store, pool.ID, obj.Status); err != nil {
		t.Fatal(err)
	}
	items, err := m.inboxItems(ctx, e.Services)
	if err != nil {
		t.Fatal(err)
	}
	codes := map[string]map[string]string{}
	for _, it := range items {
		codes[it.Code] = it.Params
	}
	if codes["pool_full"]["percent"] != "95" || codes["pool_degraded"] == nil || codes["pool_degraded"]["percent"] != "" {
		t.Fatalf("inbox params = %v", codes)
	}
}

func TestMirrorGivesUpADisk(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "M0003", 4))
	pool := createPool(t, PoolSpec{Name: "mirror", Type: TypeMD, Layout: "raid1", Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}, {Serial: "M0003"}}})
	e.MustApply(t, changeset.Request{Title: "Mirror", Changes: []changeset.Change{pool}})
	resync(t, e, pool.ID)
	if p := getPool(t, e, pool.ID); p.Status.Redundancy != 2 || p.Status.Health != HealthHealthy {
		t.Fatalf("a three-way mirror: %+v", p.Status)
	}
	e.MustApply(t, changeset.Request{Title: "Take out M0003", Changes: []changeset.Change{
		action(pool.ID, Pool.Name(), "remove_disk", RemoveDiskInput{Serial: "M0003", Confirm: "mirror"}),
	}})
	// The mirror closes the place the disk left rather than waiting for
	// another disk to take it.
	resync(t, e, pool.ID)
	p := getPool(t, e, pool.ID)
	if len(p.Spec.Disks) != 2 || p.Status.Health != HealthHealthy || p.Status.Redundancy != 1 || len(p.Status.Problems) != 0 {
		t.Fatalf("after taking a disk out: %+v %+v", p.Spec.Disks, p.Status)
	}
	if len(eventsOf(t, e, EventPoolDegraded)) != 0 {
		t.Error("taking a disk out of the mirror degraded it")
	}
	arrays, err := e.Machine.Backend().RAID.Arrays(context.Background())
	if err != nil || len(arrays) != 1 || arrays[0].RaidDevices != 2 || arrays[0].Degraded {
		t.Fatalf("the array: %+v %v", arrays, err)
	}
	// Two disks are as few as a mirror has.
	_, err = e.Submit(t, changeset.Request{Title: "Take out H0002", Changes: []changeset.Change{
		action(pool.ID, Pool.Name(), "remove_disk", RemoveDiskInput{Serial: "H0002", Confirm: "mirror"}),
	}})
	if err == nil || !strings.Contains(err.Error(), "too few disks") {
		t.Fatalf("taking a two-disk mirror's disk out: %v", err)
	}
}

func TestFailedBtrfsRemovalShows(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	tank := createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Layout: "single", Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	e.MustApply(t, changeset.Request{Title: "Tank", Changes: []changeset.Change{tank}})
	resync(t, e, tank.ID)
	e.MustApply(t, changeset.Request{Title: "Take out H0002", Changes: []changeset.Change{
		action(tank.ID, Pool.Name(), "remove_disk", RemoveDiskInput{Serial: "H0002", Confirm: "tank"}),
	}})
	deadline := time.Now().Add(10 * time.Second)
	for {
		resync(t, e, tank.ID)
		p := getPool(t, e, tank.ID)
		if p.Status.Rebuild == nil {
			// Btrfs keeps two copies of a pool's metadata on two disks, so
			// the removal fails, which the pool says rather than looking
			// healthy with a disk short.
			if !slices.Contains(p.Status.Problems, "remove_failed") || p.Status.Health == HealthHealthy {
				t.Fatalf("after the removal: %+v", p.Status)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the removal didn't finish: %+v", p.Status)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
