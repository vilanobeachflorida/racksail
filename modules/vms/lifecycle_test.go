package vms

import (
	"runtime"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The module turns on without touching the server; a virtual machine, a
// system container and an image of the library install Incus and QEMU and
// run; turned off, the machines stop and stay; turned on, they run again;
// and removing the module takes everything away.
func TestLifecycle(t *testing.T) {
	bridges, firewall, storage := capabilitiestest.NewBridges(), capabilitiestest.NewFirewall(), capabilitiestest.NewStorage()
	running := func(t *testing.T, e *modulestest.Env) {
		t.Helper()
		for _, name := range []string{"life", "box"} {
			in, err := e.Machine.Backend().Virt.Instance(ctx, name)
			if err != nil || in.State != system.StateRunning {
				t.Errorf("%s = %+v, %v", name, in, err)
			}
		}
	}
	modulestest.Lifecycle(t, New(), modulestest.Use{
		Changes: func(e *modulestest.Env) []changeset.Change {
			if err := e.Machine.Backend().Files.WriteFile(ctx, system.NetworkdDir+"/50-racksail-rsbr0.netdev", []byte("[NetDev]\nName=rsbr0\nKind=bridge\n"), 0o644, system.Owner{}); err != nil {
				t.Fatal(err)
			}
			vm := debian("life")
			vm.Networks = []NIC{{Name: "eth0", Mode: "nat"}}
			box := MachineSpec{Name: "box", Type: TypeContainer, OS: "linux", Source: Source{Type: "image", Image: "debian/13"}, CPUs: 1, MemoryMB: 512, Disks: []Disk{{Name: "root", SizeGB: 4}}, State: StateRunning}
			return []changeset.Change{
				{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: store.ServerScope(), Spec: modulestest.JSON(t, vm)},
				{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: store.ServerScope(), Spec: modulestest.JSON(t, box)},
				{Op: changeset.OpCreate, Kind: ISO.Name(), Scope: store.ServerScope(), Spec: modulestest.JSON(t, debianISO())},
			}
		},
		Check:    running,
		Packages: []string{"incus", "qemu-system-x86", "qemu-system-modules-spice", "qemu-utils", "ovmf"},
	}, standIns(bridges, firewall, storage)...)
}

// Turning the module on says what the first machine installs on this
// server: QEMU and the UEFI firmware of its architecture, not the other's.
func TestTurnOnPreviewIsTheServersArchitecture(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	te.TurnOff(t, "vms")
	req, err := te.Manager.TurnOnRequest(ctx, "vms")
	if err != nil {
		t.Fatal(err)
	}
	req.DryRun = true
	preview, err := te.Submit(t, req)
	if err != nil {
		t.Fatal(err)
	}
	packages := map[string]bool{}
	for _, e := range preview.Effects {
		if e.Type == system.EffectPackage {
			packages[e.Target] = true
		}
	}
	for _, want := range []string{"incus", "qemu-system-x86", "qemu-system-modules-spice", "qemu-utils", "ovmf"} {
		if !packages[want] {
			t.Errorf("the preview doesn't list %s: %v", want, packages)
		}
	}
	for _, other := range []string{"qemu-system-arm", "qemu-efi-aarch64"} {
		if packages[other] {
			t.Errorf("the preview lists %s, for another architecture", other)
		}
	}
}

// Turned on with no machine, the module idles within what its manifest
// says: Incus isn't installed until the first machine, so nothing runs on
// the server for it, and the panel holds for it the goroutine that removes
// uploads nobody finished, and next to no memory.
func TestIdleMemory(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	budget := int64(te.mod.Manifest().Cost.IdleMemoryMB) << 20
	for range 3 {
		te.TurnOff(t, "vms")
		runtime.GC()
		var before runtime.MemStats
		runtime.ReadMemStats(&before)
		goroutines := runtime.NumGoroutine()
		te.TurnOn(t, "vms")
		runtime.GC()
		var after runtime.MemStats
		runtime.ReadMemStats(&after)
		if grew := int64(after.HeapInuse) - int64(before.HeapInuse); grew > budget {
			t.Errorf("turned on, the panel holds %d bytes more, over the manifest's %d", grew, budget)
		}
		if more := runtime.NumGoroutine() - goroutines; more > 1 {
			t.Errorf("turned on, the panel runs %d more goroutines", more)
		}
	}
	for _, u := range incusUnits {
		if st, err := te.Machine.Backend().Units.Status(ctx, u); err != nil || st.Active() || st.LoadState != "not-found" {
			t.Errorf("%s = %+v, %v", u, st, err)
		}
	}
}
