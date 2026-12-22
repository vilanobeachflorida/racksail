package storage

import (
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// hasEffect reports whether a change set does something to a target, by
// the start of its name.
func hasEffect(cs *changeset.ChangeSet, action, target string) bool {
	return slices.ContainsFunc(cs.Effects, func(e system.Effect) bool {
		return e.Action == action && strings.HasPrefix(e.Target, target)
	})
}

// On a server installed to a disk, a ZFS pool that another system made,
// such as Unraid or TrueNAS, shows up to be taken in before ZFS is
// installed, by what its disks say. Taking it in sets ZFS up first: Debian's
// contrib for ZFS alone, the kernel's headers, the packages, whose
// installation compiles the module, and the module, which Secure Boot loads
// once its key is enrolled.
func TestTakeInAZFSPoolBeforeZFSIsInstalled(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	ctx := t.Context()
	b := e.Machine.Backend()
	disks, err := b.Disks.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := func(serial string) string {
		return disks[slices.IndexFunc(disks, func(d system.Disk) bool { return d.Serial == serial })].ByID
	}
	mirror := []system.ZVdevSpec{{Type: "mirror", Devices: []string{byID("H0001"), byID("H0002")}}}
	if err := e.Machine.AddForeignZPool(system.ZPoolCreate{Name: "tank", Mountpoint: "/mnt/racksail/tank", Vdevs: mirror}); err != nil {
		t.Fatal(err)
	}
	mod, _ := e.Registry.Get("storage")
	m := mod.(*Module)
	found := func() []ImportCandidate {
		t.Helper()
		inv, err := m.inventory(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(inv.Candidates, func(c ImportCandidate) bool { return c.Source != "zfs" })
	}
	without := found()
	if len(without) != 1 || without[0].Name != "tank" || without[0].UUID == "" || without[0].Level != "" || len(without[0].Members) != 2 {
		t.Fatalf("without ZFS the panel finds %+v", without)
	}
	if st, err := m.zfsState(ctx); err != nil || st.Installed || slices.Contains(zfsProblems(st), "not_compiled") {
		t.Fatalf("before ZFS is installed: %+v %v", st, err)
	}

	id, _ := e.Manager.Resource("storage")
	settings, err := modules.Kind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	settings.Spec.OptIn = append(settings.Spec.OptIn, "zfs")
	e.MustApply(t, changeset.Request{Title: "Allow ZFS", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: modules.Kind.Name(), ID: id, Spec: jsonOf(t, settings.Spec)}}})
	tank := createPool(t, PoolSpec{Name: "tank", Type: TypeZFS, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}, Import: &PoolImport{Source: "zfs", ZPool: "tank"}, ReadOnly: true})
	preview, err := e.Submit(t, changeset.Request{Title: "Take tank in", DryRun: true, Changes: []changeset.Change{tank}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range [][2]string{{"add-source", "Debian contrib"}, {"install", "linux-headers-"}, {"install", "zfs-dkms"}, {"load-module", "zfs"}} {
		if !hasEffect(preview, want[0], want[1]) {
			t.Errorf("the preview doesn't %s %s: %+v", want[0], want[1], preview.Effects)
		}
	}

	// Secure Boot holds the module back until its key is enrolled.
	cs, err := e.Submit(t, changeset.Request{Title: "Take tank in", Changes: []changeset.Change{tank}})
	if err != nil {
		t.Fatal(err)
	}
	if cs.State != changeset.StateFailed || !strings.Contains(cs.Error, "key") {
		t.Fatalf("before the key is enrolled: %s %s", cs.State, cs.Error)
	}
	for _, name := range []string{system.ZFSSourcesFile, system.ZFSPrefsFile} {
		if _, err := b.Files.Stat(ctx, name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if st, _ := m.zfsState(ctx); !st.Installed || st.Loaded || !slices.Contains(zfsProblems(st), "key_not_enrolled") {
		t.Fatalf("before the key is enrolled: %+v", st)
	}
	if _, err := m.enrollKey(ctx, "one-time password", false); err != nil {
		t.Fatal(err)
	}
	e.Machine.Reboot()
	resync(t, e, tank.ID)
	if p := getPool(t, e, tank.ID); !p.Status.Mounted || p.Status.Health != HealthHealthy || p.Status.Redundancy != 1 {
		t.Errorf("the pool taken in is %+v", p.Status)
	}
	if left := found(); len(left) != 0 {
		t.Errorf("a pool that is taken in is still offered: %+v", left)
	}
}

// A kernel update whose headers don't come leaves the next kernel without
// the module, which the panel says, and after the restart, ZFS's pools come
// back once ZFS is set up again, which a resync does.
func TestZFSAcrossAKernelUpdate(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	ctx := t.Context()
	b := e.Machine.Backend()
	allowZFSHere(t, e)
	tank := createPool(t, PoolSpec{Name: "tank", Type: TypeZFS, Layout: "mirror", Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	e.MustApply(t, changeset.Request{Title: "Tank", Changes: []changeset.Change{tank}})
	mod, _ := e.Registry.Get("storage")
	m := mod.(*Module)

	if err := b.Packages.Remove(ctx, false, "linux-headers-amd64"); err != nil {
		t.Fatal(err)
	}
	e.Machine.OfferUpgrade("linux-image-amd64", "6.12.57-1")
	if err := b.Packages.Upgrade(ctx, true); err != nil {
		t.Fatal(err)
	}
	const next = "6.12.57+deb13-amd64"
	st, err := m.zfsState(ctx)
	if err != nil || !st.Loaded || len(st.Problems) != 1 || st.Problems[0].Code != "next_kernel" || st.Problems[0].Kernel != next {
		t.Fatalf("after the kernel update: %+v %v", st, err)
	}
	e.Machine.Reboot()
	st, _ = m.zfsState(ctx)
	if st.Loaded || len(st.Problems) != 1 || st.Problems[0].Code != "not_compiled" || st.Problems[0].Kernel != next {
		t.Fatalf("on the new kernel: %+v", st)
	}
	resync(t, e, tank.ID)
	if st, _ := m.zfsState(ctx); !st.Loaded || len(st.Problems) != 0 {
		t.Fatalf("after the resync: %+v", st)
	}
	if p := getPool(t, e, tank.ID); !p.Status.Mounted || p.Status.Health != HealthHealthy {
		t.Errorf("the pool is %+v", p.Status)
	}
	if pkgs, _ := b.Packages.Installed(ctx, "linux-headers-"+next, "linux-headers-amd64"); len(pkgs) != 2 {
		t.Errorf("the headers installed: %+v", pkgs)
	}
}

// A module that fails to compile fails the step that compiles it with
// where what the compiler said is kept.
func TestZFSModuleThatFailsToCompile(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	ctx := t.Context()
	facts, err := e.Machine.Backend().Facts.Facts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	e.Machine.FailZFSBuild(facts.Kernel, true)
	id, _ := e.Manager.Resource("storage")
	settings, err := modules.Kind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	settings.Spec.OptIn = append(settings.Spec.OptIn, "zfs")
	e.MustApply(t, changeset.Request{Title: "Allow ZFS", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: modules.Kind.Name(), ID: id, Spec: jsonOf(t, settings.Spec)}}})
	tank := createPool(t, PoolSpec{Name: "tank", Type: TypeZFS, Layout: "mirror", Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	cs, err := e.Submit(t, changeset.Request{Title: "Tank", Changes: []changeset.Change{tank}})
	if err != nil {
		t.Fatal(err)
	}
	if cs.State != changeset.StateFailed || !strings.Contains(cs.Error, system.ZFSBuildLog) {
		t.Fatalf("= %s %s", cs.State, cs.Error)
	}
	mod, _ := e.Registry.Get("storage")
	if st, _ := mod.(*Module).zfsState(ctx); !st.Installed || !slices.Contains(zfsProblems(st), "not_compiled") {
		t.Errorf("%+v", st)
	}
}
