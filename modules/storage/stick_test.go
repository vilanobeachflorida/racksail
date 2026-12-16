package storage

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// keepDataOn has a server that runs from a stick say that its own data is
// on a pool.
func keepDataOn(t *testing.T, e *modulestest.Env, pool usb.Pool) {
	t.Helper()
	state, err := json.Marshal(usb.State{Phase: usb.PhaseReady, Stick: "4A1B-22C3", Image: "1.0.0+20261215", Pool: &pool})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Machine.Backend().Files.WriteFile(t.Context(), system.StickStateFile, state, 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
}

// The server's own data goes on one file system that is there before the
// panel is, so each pool says whether it has one, and why not.
func TestServerDataPools(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: sim.New(sim.Options{Stick: true})})
	disks := []system.DiskFact{{Serial: "S1"}, {Serial: "H1", Rotational: true}, {Serial: "H2", Rotational: true}}
	a := &allocation{}
	for _, c := range []struct {
		name    string
		spec    PoolSpec
		status  PoolStatus
		place   string
		spins   bool
		refused *i18n.Def
	}{
		{"a mirror", PoolSpec{Name: "fast", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "S1"}, {Serial: "S2"}}}, PoolStatus{Mounted: true, Health: HealthHealthy}, "fast", false, nil},
		{"hard disks", PoolSpec{Name: "slow", Type: TypeMD, Disks: []PoolDisk{{Serial: "H1"}, {Serial: "S3"}}}, PoolStatus{Mounted: true, Health: HealthHealthy}, "slow", true, nil},
		{"a disk of its own", PoolSpec{Name: "one", Type: TypeParity, Disks: []PoolDisk{{Serial: "S4", Role: RoleData, Slot: "d1"}}}, PoolStatus{Mounted: true, Health: HealthHealthy}, "one.d1", false, nil},
		{"disks side by side", PoolSpec{Name: "array", Type: TypeParity, Disks: []PoolDisk{{Serial: "S5", Role: RoleData, Slot: "d1"}, {Serial: "H2", Role: RoleParity, Slot: "parity"}}}, PoolStatus{Mounted: true, Health: HealthHealthy}, "", true, ErrDataJoined},
		{"locked disks", PoolSpec{Name: "safe", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "S6", Encrypted: true}}}, PoolStatus{Mounted: true, Health: HealthHealthy}, "", false, ErrDataEncrypted},
		{"a disk short", PoolSpec{Name: "short", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "S7"}, {Serial: "S8"}}}, PoolStatus{Mounted: true, Health: HealthDegraded}, "", false, ErrDataUnhealthy},
		{"not there", PoolSpec{Name: "away", Type: TypeZFS, Disks: []PoolDisk{{Serial: "S9"}}}, PoolStatus{}, "", false, ErrDataUnhealthy},
	} {
		t.Run(c.name, func(t *testing.T) {
			obj := &store.Object[PoolSpec, PoolStatus]{Meta: store.Meta{ID: store.NewID("pool"), Kind: Pool.Name(), Scope: store.ServerScope()}, Spec: c.spec, Status: c.status}
			if err := e.Store.Write(t.Context(), store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
				res, err := Pool.Encode(obj)
				if err != nil {
					return err
				}
				return tx.Create(t.Context(), res)
			}); err != nil {
				t.Fatal(err)
			}
			list, err := a.ServerDataPools(t.Context(), e.Store, disks)
			if err != nil {
				t.Fatal(err)
			}
			var got *capabilities.ServerDataPool
			for i := range list {
				if list[i].Name == c.spec.Name {
					got = &list[i]
				}
			}
			if got == nil {
				t.Fatalf("the pool isn't among %+v", list)
			}
			if c.refused != nil {
				if !c.refused.Is(got.Refused) {
					t.Errorf("it is refused with %v", got.Refused)
				}
			} else if got.Refused != nil || got.Place != c.place {
				t.Errorf("the data goes to %q (%v), want %q", got.Place, got.Refused, c.place)
			}
			if got.Rotational != c.spins {
				t.Errorf("rotational = %v", got.Rotational)
			}
		})
	}
}

// The pool with the server's own data can't go, and neither can the disk
// the data is on.
func TestThePoolWithTheServersDataStays(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: sim.New(sim.Options{Stick: true})})
	tank := createPool(t, PoolSpec{Name: "tank", Type: TypeParity, Disks: []PoolDisk{{Serial: "H0001", Role: RoleData, Slot: "d1"}}})
	e.MustApply(t, changeset.Request{Title: "Tank", Changes: []changeset.Change{tank}})
	remove := changeset.Request{DryRun: true, Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Pool.Name(), ID: tank.ID, Confirm: "tank"}}}
	if _, err := e.Submit(t, remove); err != nil {
		t.Fatalf("an ordinary pool can't go: %v", err)
	}
	replace := changeset.Request{DryRun: true, Changes: []changeset.Change{action(tank.ID, Pool.Name(), "replace_disk", ReplaceDiskInput{Serial: "H0001", With: "H0002", Confirm: "H0002"})}}

	keepDataOn(t, e, usb.Pool{Name: "tank", Mount: "tank.d1", Type: usb.PoolSingle, UUID: "0c1d2e3f-0000-4000-8000-000000000001", FSType: "xfs"})
	if _, err := e.Submit(t, remove); !ErrServerData.Is(err) {
		t.Errorf("deleting the pool: %v", err)
	}
	if _, err := e.Submit(t, replace); !ErrServerData.Is(err) {
		t.Errorf("replacing the disk the data is on: %v", err)
	}
	keepDataOn(t, e, usb.Pool{Name: "tank", Mount: "tank.d2", Type: usb.PoolSingle, UUID: "0c1d2e3f-0000-4000-8000-000000000001", FSType: "xfs"})
	if _, err := e.Submit(t, replace); ErrServerData.Is(err) {
		t.Errorf("replacing another disk of that pool: %v", err)
	}
	keepDataOn(t, e, usb.Pool{Name: "elsewhere", Type: usb.PoolBtrfs, UUID: "0c1d2e3f-0000-4000-8000-000000000001", FSType: "btrfs"})
	if _, err := e.Submit(t, remove); err != nil {
		t.Errorf("deleting a pool the data isn't on: %v", err)
	}
}

// SnapRAID leaves the server's own data out: it changes while parity is
// worked out, and a server with a system disk has none on a pool.
func TestParityLeavesTheServersDataOut(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: sim.New(sim.Options{Stick: true})})
	tank := createPool(t, PoolSpec{Name: "tank", Type: TypeParity, Disks: []PoolDisk{{Serial: "H0001", Role: RoleData, Slot: "d1"}}})
	e.MustApply(t, changeset.Request{Title: "Tank", Changes: []changeset.Change{tank}})
	conf := func() string {
		data, err := e.Machine.Backend().Files.ReadFile(t.Context(), "/etc/snapraid/racksail-tank.conf", 1<<20)
		if err != nil {
			return ""
		}
		return string(data)
	}
	if strings.Contains(conf(), usb.DataFolder) {
		t.Fatalf("a pool without the server's data leaves it out:\n%s", conf())
	}
	// The move restarts the server, whose pools the panel puts back.
	if _, err := agent.MoveServerData.Call(t.Context(), e.Agent, agent.MoveServerDataInput{ServerDataInput: agent.ServerDataInput{Pool: "tank", Mount: "tank.d1"}}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	resync(t, e, tank.ID)
	e.MustApply(t, changeset.Request{Title: "Add parity", Changes: []changeset.Change{
		action(tank.ID, Pool.Name(), "add_disk", AddDiskInput{Serial: "H0002", Role: RoleParity, Confirm: "H0002"}),
	}})
	resync(t, e, tank.ID)
	if !strings.Contains(conf(), "exclude /"+usb.DataFolder+"/") {
		t.Errorf("parity covers the server's own data:\n%s", conf())
	}
}

// Nobody makes a pool of the stick the server starts from, nor of Unraid's,
// which is the way back.
func TestSticksAreNoDisksForPools(t *testing.T) {
	disks := []InventoryDisk{
		{Serial: "A", Available: true, Partitions: []InventoryPartition{{Label: system.StickLabel}}},
		{Serial: "B", Available: true, Partitions: []InventoryPartition{{Label: system.UnraidStickLabel}}},
		{Serial: "C", Available: true, Label: system.UnraidStickLabel},
		{Serial: "D", Available: true, Partitions: []InventoryPartition{{Label: "photos"}}},
		{Serial: "E", Available: true},
	}
	leaveSticks(disks)
	var left []string
	for _, d := range disks {
		if d.Available {
			left = append(left, d.Serial)
		}
	}
	if got := strings.Join(left, " "); got != "D E" {
		t.Errorf("a pool could be made of %s, want D E", got)
	}

	e := newEnv(t, modulestest.Options{Machine: sim.New(sim.Options{Stick: true})})
	mod, ok := e.Registry.Get("storage")
	if !ok {
		t.Fatal("no storage module")
	}
	inv, err := mod.(*Module).inventory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range inv.Disks {
		if d.Serial == "U0001" && d.Available {
			t.Error("the server offers the stick it runs from")
		}
	}
}

// A server on a new stick gets ZFS with the first pool that needs it. When
// that is the pool its data is on, it has to be found without ZFS.
func TestTakeInAPoolBeforeZFSIsThere(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: sim.New(sim.Options{Stick: true})})
	ctx := t.Context()
	b := e.Machine.Backend()
	zfs := []system.PackageRequest{{Name: system.ZFSModulePackage}, {Name: "zfsutils-linux"}}
	// Secure Boot trusts the key from the next start on, which brings the
	// image back as it was, without ZFS.
	if err := errors.Join(b.Packages.Install(ctx, zfs...), b.ZFS.EnrollKey(ctx, "one-time password")); err != nil {
		t.Fatal(err)
	}
	e.Machine.Reboot()
	if err := b.Packages.Install(ctx, zfs...); err != nil {
		t.Fatal(err)
	}
	disks, err := b.Disks.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := func(serial string) string {
		return disks[slices.IndexFunc(disks, func(d system.Disk) bool { return d.Serial == serial })].ByID
	}
	mirror := []system.ZVdevSpec{{Type: "mirror", Devices: []string{byID("H0001"), byID("H0002")}}}
	if err := b.ZFS.Create(ctx, system.ZPoolCreate{Name: "tank", Mountpoint: "/mnt/racksail/tank", Vdevs: mirror}); err != nil {
		t.Fatal(err)
	}
	if err := b.ZFS.Export(ctx, "tank"); err != nil {
		t.Fatal(err)
	}
	found := func() []ImportCandidate {
		t.Helper()
		mod, _ := e.Registry.Get("storage")
		inv, err := mod.(*Module).inventory(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(inv.Candidates, func(c ImportCandidate) bool { return c.Source != "zfs" })
	}
	if with := found(); len(with) != 1 || with[0].Level != "mirror" || with[0].State != "complete" {
		t.Fatalf("with ZFS the panel finds %+v", with)
	}
	if err := b.Packages.Remove(ctx, false, system.ZFSModulePackage, "zfsutils-linux"); err != nil {
		t.Fatal(err)
	}
	without := found()
	if len(without) != 1 || without[0].Name != "tank" || without[0].UUID == "" || without[0].Level != "" || without[0].State != "" || len(without[0].Members) != 2 {
		t.Fatalf("without ZFS the panel finds %+v", without)
	}

	id, _ := e.Manager.Resource("storage")
	mod, err := modules.Kind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	mod.Spec.OptIn = append(mod.Spec.OptIn, "zfs")
	e.MustApply(t, changeset.Request{Title: "Allow ZFS", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: modules.Kind.Name(), ID: id, Spec: jsonOf(t, mod.Spec)}}})
	tank := createPool(t, PoolSpec{Name: "tank", Type: TypeZFS, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}, Import: &PoolImport{Source: "zfs", ZPool: "tank"}, ReadOnly: true})
	tank.Confirm = "tank"
	e.MustApply(t, changeset.Request{Title: "Take tank in", Changes: []changeset.Change{tank}})
	resync(t, e, tank.ID)
	if p := getPool(t, e, tank.ID); !p.Status.Mounted || p.Status.Health != HealthHealthy || p.Status.Redundancy != 1 {
		t.Errorf("the pool taken in is %+v", p.Status)
	}
	if left := found(); len(left) != 0 {
		t.Errorf("a pool that is taken in is still offered: %+v", left)
	}
}

// Settings that came back on a new stick may have a ZFS pool whose disks
// are gone. ZFS isn't compiled for that.
func TestNoZFSForAPoolThatIsGone(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: sim.New(sim.Options{Stick: true})})
	ctx := t.Context()
	b := e.Machine.Backend()
	allowZFSHere(t, e)
	// Secure Boot trusts the key since that start, which had no ZFS.
	tank := createPool(t, PoolSpec{Name: "tank", Type: TypeZFS, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	e.MustApply(t, changeset.Request{Title: "Tank", Changes: []changeset.Change{tank}})
	disks, err := b.Disks.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	e.Machine.Reboot()
	for _, d := range disks {
		if d.Serial == "H0001" || d.Serial == "H0002" {
			if err := e.Machine.RemoveDisk(d.Name); err != nil {
				t.Fatal(err)
			}
		}
	}
	e.Machine.ResetCalls()
	if err := e.Runner.Reconcile(ctx, tank.ID, nil); !ErrDiskMissing.Is(err) {
		t.Errorf("setting up a pool without its disks: %v", err)
	}
	for _, c := range e.Machine.Calls() {
		if c.Area == "packages" && c.Op == "install" {
			t.Errorf("it installed %s", c.Target)
		}
	}
}
