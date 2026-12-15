package storage

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// docked is a disk in a USB dock that gives every disk in it the same
// serial, as some do, so only their links tell them apart. It holds
// someone's photos.
func docked(name string, bay int) system.Disk {
	return system.Disk{
		Name: name, Model: "SIM DOCK", Serial: "DOCK0001", SizeBytes: 4e12, Rotational: true, Transport: "usb",
		ByID: fmt.Sprintf("%s/usb-SIM_DOCK_DOCK0001-0:%d", system.DiskByIDDir, bay), FSType: "xfs", Label: "photos",
	}
}

// holds is what a disk of the simulated server holds, by its kernel name.
func holds(t *testing.T, e *modulestest.Env, name string) string {
	t.Helper()
	list, err := e.Machine.Backend().Disks.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list, func(d system.Disk) bool { return d.Name == name })
	if i < 0 {
		t.Fatalf("no disk %s", name)
	}
	return strings.TrimSpace(list[i].FSType + " " + list[i].Label)
}

// Nothing is done to a disk whose serial another one in the server has too:
// it could be done to the other one. It works once the other is unplugged,
// which is what the error asks for.
func TestDisksThatShareASerialAreLeftAlone(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, docked("sdc", 1), docked("sdd", 0), hdd("sde", "P0001", 8))
	tank := createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Layout: "raid1", Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	e.MustApply(t, changeset.Request{Title: "Tank", Changes: []changeset.Change{tank}})
	resync(t, e, tank.ID)

	// Watching it works, so all of a server's disks can be watched at once,
	// but which of the two is healthy isn't known, and neither spins down.
	watch := createDisk(t, DiskSpec{Serial: "DOCK0001", SpinDownMinutes: 20})
	other := createDisk(t, DiskSpec{Serial: "H0001", SpinDownMinutes: 15})
	e.MustApply(t, changeset.Request{Title: "Watch", Changes: []changeset.Change{watch, other}})
	if d := getDisk(t, e, watch.ID); !d.Status.Present || d.Status.Health != HealthUnknown || !d.Status.CheckedAt.IsZero() {
		t.Errorf("watching a disk whose serial another has: %+v", d.Status)
	}
	if unit := readUnit(t, e, system.SpinDownUnit); strings.Contains(unit, "DOCK0001") || !strings.Contains(unit, "H0001") {
		t.Errorf("the disks that spin down:\n%s", unit)
	}

	media := createPool(t, PoolSpec{Name: "media", Type: TypeBtrfs, Layout: "single", Disks: []PoolDisk{{Serial: "DOCK0001"}}})
	array := createPool(t, PoolSpec{Name: "array", Type: TypeParity, Disks: []PoolDisk{{Serial: "DOCK0001"}, {Serial: "P0001", Role: RoleParity}}})
	for what, c := range map[string]changeset.Change{
		"a new pool":         media,
		"a new parity pool":  array,
		"adding it":          action(tank.ID, Pool.Name(), "add_disk", AddDiskInput{Serial: "DOCK0001", Confirm: "DOCK0001"}),
		"replacing with it":  action(tank.ID, Pool.Name(), "replace_disk", ReplaceDiskInput{Serial: "H0002", With: "DOCK0001", Confirm: "DOCK0001"}),
		"wiping it":          action(watch.ID, Disk.Name(), "wipe", ConfirmInput{Confirm: "DOCK0001"}),
		"a burn-in":          action(watch.ID, Disk.Name(), "burn_in", BurnInInput{Confirm: "DOCK0001"}),
		"spinning it down":   action(watch.ID, Disk.Name(), "spin_down", nil),
		"reading its health": action(watch.ID, Disk.Name(), "refresh", nil),
	} {
		if _, err := e.Submit(t, changeset.Request{Title: what, Changes: []changeset.Change{c}}); !ErrSameSerial.Is(err) || !strings.Contains(err.Error(), "DOCK0001") {
			t.Errorf("%s: %v", what, err)
		}
	}
	e.Settle(t)
	for _, name := range []string{"sdc", "sdd"} {
		if got := holds(t, e, name); got != "xfs photos" {
			t.Errorf("%s now holds %q", name, got)
		}
	}

	if err := e.Machine.RemoveDisk("sdc"); err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Media", Changes: []changeset.Change{media}})
	if got := holds(t, e, "sdd"); !strings.HasPrefix(got, "btrfs ") {
		t.Errorf("the pool's disk holds %q", got)
	}
	resync(t, e, watch.ID)
	if d := getDisk(t, e, watch.ID); d.Status.Health != HealthHealthy {
		t.Errorf("the disk's health once it is the only one: %+v", d.Status)
	}
	if unit := readUnit(t, e, system.SpinDownUnit); !strings.Contains(unit, "DOCK0001-0:0") {
		t.Errorf("the disks that spin down once it is the only one:\n%s", unit)
	}
}

// A disk plugged in next to a running pool's, with the same serial, isn't
// taken for the pool's, which would format it. The pool stays mounted as it
// is, says why, and carries on once the disk is out again.
func TestRunningPoolLeavesADiskWithItsSerialAlone(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	addDisks(t, e.Machine, docked("sdd", 0), hdd("sde", "P0001", 8))
	media := createPool(t, PoolSpec{Name: "media", Type: TypeParity, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "DOCK0001"}, {Serial: "P0001", Role: RoleParity}}})
	e.MustApply(t, changeset.Request{Title: "Media", Changes: []changeset.Change{media}})
	resync(t, e, media.ID)
	if p := getPool(t, e, media.ID); p.Status.Health != HealthHealthy {
		t.Fatalf("the pool: %+v", p.Status)
	}
	was := holds(t, e, "sdd")

	addDisks(t, e.Machine, docked("sdc", 1))
	ctx := context.Background()
	if err := e.Runner.Reconcile(ctx, media.ID, nil); !ErrSameSerial.Is(err) {
		t.Errorf("reconciled with another disk of the same serial: %v", err)
	}
	e.Settle(t)
	if got := holds(t, e, "sdc"); got != "xfs photos" {
		t.Errorf("the disk that isn't the pool's now holds %q", got)
	}
	if got := holds(t, e, "sdd"); got != was {
		t.Errorf("the pool's disk holds %q, and held %q", got, was)
	}
	for _, target := range []string{"/mnt/racksail/media", "/mnt/racksail/media.disk1", "/mnt/racksail/media.disk2"} {
		if _, ok := mounted(t, e.Machine, target); !ok {
			t.Errorf("%s isn't mounted any more", target)
		}
	}
	if st := getPool(t, e, media.ID).Status; st.Phase != store.PhaseFailed || st.Code != ErrSameSerial.Code {
		t.Errorf("the pool doesn't say why it waits: %+v", st.Status)
	}

	if err := e.Machine.RemoveDisk("sdc"); err != nil {
		t.Fatal(err)
	}
	resync(t, e, media.ID)
	if st := getPool(t, e, media.ID).Status; st.Phase != store.PhaseReady || st.Health != HealthHealthy {
		t.Errorf("once the other disk is out: %+v", st)
	}
}

// A server that couldn't list its disks has them all the same: no pool is
// told that its disks are gone, and a new one isn't told its disk isn't
// there.
func TestPoolsStayAsTheyAreWhenDisksCannotBeListed(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	addDisks(t, e.Machine, hdd("sdc", "D0001", 4), hdd("sdd", "P0001", 8), hdd("sde", "M0004", 4))
	tank := createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Layout: "raid1", Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	media := createPool(t, PoolSpec{Name: "media", Type: TypeParity, Disks: []PoolDisk{{Serial: "D0001"}, {Serial: "P0001", Role: RoleParity}}})
	watch := createDisk(t, DiskSpec{Serial: "H0001", SpinDownMinutes: 15})
	e.MustApply(t, changeset.Request{Title: "Pools", Changes: []changeset.Change{tank, media, watch}})
	resync(t, e, tank.ID, media.ID, watch.ID)

	ctx := context.Background()
	mount, spin := readUnit(t, e, system.UnitNameForPath("/mnt/racksail/tank")+".mount"), readUnit(t, e, system.SpinDownUnit)
	read := e.Runner.Facts
	e.Runner.Facts = func(ctx context.Context, server store.ID) (system.MachineFacts, error) {
		facts, err := read(ctx, server)
		facts.Disks = nil
		return facts, err
	}
	for what, id := range map[string]store.ID{"the Btrfs pool": tank.ID, "the parity pool": media.ID, "the disk that spins down": watch.ID} {
		if err := e.Runner.Reconcile(ctx, id, nil); !ErrDisksUnread.Is(err) {
			t.Errorf("reconciling %s: %v", what, err)
		}
	}
	spare := createPool(t, PoolSpec{Name: "spare", Type: TypeBtrfs, Layout: "single", Disks: []PoolDisk{{Serial: "M0004"}}})
	if _, err := e.Submit(t, changeset.Request{Title: "Spare", Changes: []changeset.Change{spare}}); !ErrDisksUnread.Is(err) {
		t.Errorf("a new pool: %v", err)
	}
	e.Settle(t)
	if now := readUnit(t, e, system.UnitNameForPath("/mnt/racksail/tank")+".mount"); now != mount {
		t.Errorf("the Btrfs pool's mount changed:\n%s", now)
	}
	if now := readUnit(t, e, system.SpinDownUnit); now != spin {
		t.Errorf("the disks that spin down changed:\n%s", now)
	}
	for _, target := range []string{"/mnt/racksail/tank", "/mnt/racksail/media", "/mnt/racksail/media.disk1"} {
		if _, ok := mounted(t, e.Machine, target); !ok {
			t.Errorf("%s isn't mounted any more", target)
		}
	}

	e.Runner.Facts = read
	resync(t, e, tank.ID, media.ID, watch.ID)
	for _, id := range []store.ID{tank.ID, media.ID} {
		if st := getPool(t, e, id).Status; st.Phase != store.PhaseReady || st.Health != HealthHealthy {
			t.Errorf("once the disks can be listed again: %+v", st)
		}
	}
}
