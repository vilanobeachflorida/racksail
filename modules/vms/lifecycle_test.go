package vms

import (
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
		Packages: []string{"incus", "qemu-system-x86", "qemu-utils", "ovmf"},
	}, standIns(bridges, firewall, storage)...)
}
