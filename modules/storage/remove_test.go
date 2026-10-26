package storage

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// removeDisk takes a disk out of a pool and returns the job that follows
// it out, none for the pools that let it go at once.
func removeDisk(t *testing.T, e *modulestest.Env, pool store.ID, name, serial string) (*changeset.ChangeSet, store.ID) {
	t.Helper()
	cs := e.MustApply(t, changeset.Request{Title: "Take out " + serial, Changes: []changeset.Change{
		action(pool, Pool.Name(), "remove_disk", RemoveDiskInput{Serial: serial, Confirm: name}),
	}})
	var out RemoveOutput
	if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil {
		t.Fatalf("output %s: %v", cs.Changes[0].Output, err)
	}
	return cs, out.Job
}

func serials(p *store.Object[PoolSpec, PoolStatus]) []string {
	var out []string
	for _, d := range p.Spec.Disks {
		out = append(out, d.Serial)
	}
	return out
}

func readUnit(t *testing.T, e *modulestest.Env, name string) string {
	t.Helper()
	content, err := e.Machine.Backend().Units.ReadUnit(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func TestBtrfsPoolGoesDownToOneDisk(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	tank := createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Layout: "single", Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	e.MustApply(t, changeset.Request{Title: "Tank", Changes: []changeset.Change{tank}})
	resync(t, e, tank.ID)
	if p := getPool(t, e, tank.ID); p.Status.Profiles == nil || p.Status.Profiles.Metadata != "raid1" {
		t.Fatalf("two disks keep their metadata twice: %+v", p.Status.Profiles)
	}
	// One disk can't keep raid1 metadata, which btrfs refuses to go below
	// two devices on, so the preview shows it is converted first.
	req := changeset.Request{Title: "Take out H0002", DryRun: true, Changes: []changeset.Change{
		action(tank.ID, Pool.Name(), "remove_disk", RemoveDiskInput{Serial: "H0002", Confirm: "tank"}),
	}}
	preview, err := e.Submit(t, req)
	if err != nil {
		t.Fatal(err)
	}
	if steps := preview.Changes[0].Steps; len(steps) != 1 || !strings.Contains(steps[0].Title, "metadata of tank to dup") {
		t.Fatalf("the preview's steps: %+v", steps)
	}
	cs, job := removeDisk(t, e, tank.ID, "tank", "H0002")
	if job == "" {
		t.Fatal("no job follows the disk out")
	}
	// Until Btrfs let the disk go, the pool's settings keep it.
	var after PoolSpec
	if err := json.Unmarshal(cs.Changes[0].After, &after); err == nil && len(after.Disks) != 2 {
		t.Fatalf("the action took the disk out of the settings: %+v", after.Disks)
	}
	if j := waitJob(t, e, job); j.State != jobs.StateSucceeded {
		t.Fatalf("the removal job: %+v", j)
	}
	unit := readUnit(t, e, system.PoolTaskUnit("tank", "remove", ""))
	if !strings.Contains(unit, "ExecStartPre=/usr/bin/btrfs balance start -mconvert=dup,soft -- /mnt/racksail/tank") {
		t.Fatalf("the removal doesn't convert the metadata first:\n%s", unit)
	}
	resync(t, e, tank.ID)
	p := getPool(t, e, tank.ID)
	if !slices.Equal(serials(p), []string{"H0001"}) {
		t.Fatalf("the pool's disks: %v", serials(p))
	}
	if p.Status.Health != HealthHealthy || len(p.Status.Problems) != 0 || len(p.Status.Devices) != 1 || p.Status.Devices[0].State != "online" {
		t.Fatalf("after the removal: %+v", p.Status)
	}
	if pr := p.Status.Profiles; pr == nil || pr.Data != "single" || pr.Metadata != "dup" {
		t.Fatalf("one disk's profiles: %+v", pr)
	}
	usage, err := e.Machine.Backend().Btrfs.Usage(context.Background(), "/mnt/racksail/tank")
	if err != nil || len(usage.Devices) != 1 {
		t.Fatalf("the filesystem after the removal: %+v %v", usage, err)
	}
	if len(eventsOf(t, e, "storage.pool.disk_removal_started")) != 1 {
		t.Error("the action's event is missing")
	}
	removed := eventsOf(t, e, EventDiskRemoved)
	if len(removed) != 1 {
		t.Fatalf("the disk's removal was published %d times", len(removed))
	}
	var ev RemovalEvent
	if err := json.Unmarshal(removed[0].Data, &ev); err != nil || ev.Serial != "H0002" || ev.Pool != "tank" || ev.Job != job {
		t.Fatalf("the event: %+v %v", ev, err)
	}
}

func TestFailedBtrfsRemovalKeepsTheDisk(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "H0003", 4))
	tank := createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Layout: "raid1", Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}, {Serial: "H0003"}}})
	e.MustApply(t, changeset.Request{Title: "Tank", Changes: []changeset.Change{tank}})
	resync(t, e, tank.ID)
	// Btrfs fails to move the disk's data, as on a read error.
	e.Machine.FailNext("btrfs.remove_device", "/mnt/racksail/tank /dev/disk/by-id/ata-SIM_HDD_H0003", errors.New("error removing device: Input/output error"))
	_, job := removeDisk(t, e, tank.ID, "tank", "H0003")
	if j := waitJob(t, e, job); j.State != jobs.StateFailed {
		t.Fatalf("the removal job: %+v", j)
	}
	resync(t, e, tank.ID)
	p := getPool(t, e, tank.ID)
	if len(p.Spec.Disks) != 3 {
		t.Fatalf("a failed removal took the disk out of the settings: %v", serials(p))
	}
	// The disk is still in the pool with its data, which the pool says
	// without calling itself degraded.
	if !slices.Contains(p.Status.Problems, "remove_failed") || p.Status.Health != HealthHealthy {
		t.Fatalf("after the failed removal: %+v", p.Status)
	}
	if len(eventsOf(t, e, EventDiskRemovalFailed)) != 1 || len(eventsOf(t, e, EventDiskRemoved)) != 0 {
		t.Error("the failure wasn't published as one")
	}
	// Taking it out again works, and the pool keeps two copies on the two
	// disks left.
	_, job = removeDisk(t, e, tank.ID, "tank", "H0003")
	if j := waitJob(t, e, job); j.State != jobs.StateSucceeded {
		t.Fatalf("the second removal: %+v", j)
	}
	resync(t, e, tank.ID)
	p = getPool(t, e, tank.ID)
	if !slices.Equal(serials(p), []string{"H0001", "H0002"}) || p.Status.Health != HealthHealthy || len(p.Status.Problems) != 0 || p.Status.Redundancy != 1 {
		t.Fatalf("after taking the disk out: %v %+v", serials(p), p.Status)
	}
	// Two disks are as few as raid1 keeps.
	if _, err := e.Submit(t, changeset.Request{Title: "Take out H0002", Changes: []changeset.Change{
		action(tank.ID, Pool.Name(), "remove_disk", RemoveDiskInput{Serial: "H0002", Confirm: "tank"}),
	}}); err == nil || !strings.Contains(err.Error(), "too few disks") {
		t.Fatalf("taking a two-disk raid1 pool's disk out: %v", err)
	}
}

func TestBtrfsRemovalNeedsRoom(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	small := func(name, serial string) system.Disk {
		return system.Disk{Name: name, Model: "SIM SSD", Serial: serial, SizeBytes: 3e9, Transport: "sata"}
	}
	addDisks(t, e.Machine, small("sdc", "T0001"), small("sdd", "T0002"), small("sde", "T0003"))
	tank := createPool(t, PoolSpec{Name: "tiny", Type: TypeBtrfs, Layout: "raid1", Disks: []PoolDisk{{Serial: "T0001"}, {Serial: "T0002"}, {Serial: "T0003"}}})
	e.MustApply(t, changeset.Request{Title: "Tiny", Changes: []changeset.Change{tank}})
	resync(t, e, tank.ID)
	// Two of the disks keep 3 GB in raid1, too little for what the pool
	// holds with the room Btrfs needs to move it.
	_, err := e.Submit(t, changeset.Request{Title: "Take out T0003", Changes: []changeset.Change{
		action(tank.ID, Pool.Name(), "remove_disk", RemoveDiskInput{Serial: "T0003", Confirm: "tiny"}),
	}})
	if err == nil || !strings.Contains(err.Error(), "less than") {
		t.Fatalf("taking a disk out of a pool its other disks can't hold: %v", err)
	}
	if p := getPool(t, e, tank.ID); len(p.Spec.Disks) != 3 {
		t.Fatalf("the refused removal changed the pool: %v", serials(p))
	}
}

func TestBtrfsDiskIsOutOnceBtrfsLetItGo(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "H0003", 4))
	tank := createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Layout: "raid1", Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}, {Serial: "H0003"}}})
	e.MustApply(t, changeset.Request{Title: "Tank", Changes: []changeset.Change{tank}})
	resync(t, e, tank.ID)
	// The disk comes out, and only converting what the pool wrote without
	// it afterwards fails: the disk is out all the same.
	e.Machine.FailNext("btrfs.balance", "/mnt/racksail/tank", errors.New("error during balancing: No space left on device"))
	_, job := removeDisk(t, e, tank.ID, "tank", "H0003")
	if j := waitJob(t, e, job); j.State != jobs.StateSucceeded {
		t.Fatalf("the removal job: %+v", j)
	}
	if st, _ := e.Machine.Backend().Units.Status(context.Background(), system.PoolTaskUnit("tank", "remove", "")); !st.Failed() {
		t.Fatalf("the removal's service is %s", st.ActiveState)
	}
	resync(t, e, tank.ID)
	p := getPool(t, e, tank.ID)
	if !slices.Equal(serials(p), []string{"H0001", "H0002"}) || p.Status.Health != HealthHealthy || slices.Contains(p.Status.Problems, "remove_failed") {
		t.Fatalf("after the removal: %v %+v", serials(p), p.Status)
	}
}
