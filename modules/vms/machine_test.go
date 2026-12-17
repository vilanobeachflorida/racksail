package vms

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// A virtual machine is made with everything it asks for: Incus and QEMU
// installed, its pool, its instance with its config, devices and volumes,
// its bridge and its forwards, and it runs; its power, snapshots and
// settings change, and deleting it takes everything away.
func TestVirtualMachine(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	te.bridge(t, "rsbr0")
	s := debian("web1")
	s.Disks = append(s.Disks, Disk{Name: "data", SizeGB: 10})
	s.Networks = []NIC{{Name: "eth0", Mode: "nat", Address: "10.64.0.20/24", Forwards: []Forward{{Protocol: "tcp", Port: 2222, ToPort: 22}}}}
	s.CloudInit = &CloudInit{User: "ana", SSHKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGFw7LvwMxHf0FpGF5oxM8D5Gd+wMx3sVQyBO9g0R4e7 ana@laptop"}}
	s.Autostart = Autostart{Enabled: true, Order: 1}
	s.Snapshots = SnapshotSchedule{Schedule: "daily", KeepDays: 7}
	obj := te.create(t, s)

	if obj.Status.Phase != store.PhaseReady || obj.Status.State != "running" {
		t.Fatalf("status = %+v", obj.Status)
	}
	installed, _ := te.Machine.Backend().Packages.Installed(ctx, "incus", "qemu-system-x86", "qemu-system-modules-spice", "qemu-utils", "ovmf")
	if len(installed) != 5 {
		t.Errorf("installed = %v", installed)
	}
	in := instance(t, te.Machine, "web1")
	if in.Owner != string(obj.ID) || in.Config["limits.cpu"] != "2" || in.Config["limits.memory"] != "2048MiB" || in.Config["boot.autostart.priority"] != "100" {
		t.Errorf("config = %v", in.Config)
	}
	if in.Config["snapshots.schedule"] != "@daily" || in.Config["snapshots.expiry"] != "7d" || !strings.Contains(in.Config["cloud-init.user-data"], "name: ana") {
		t.Errorf("config = %v", in.Config)
	}
	if in.Devices["nic-eth0"]["parent"] != "rsbr0" || in.Devices["disk-data"]["source"] != "web1-data" || in.Devices["cloudinit"]["source"] != "cloud-init:config" {
		t.Errorf("devices = %v", in.Devices)
	}
	if len(in.Volumes) != 1 || in.Volumes[0].Size != "10GiB" {
		t.Errorf("volumes = %v", in.Volumes)
	}
	if obj.Status.Bridges["eth0"] != "rsbr0" || obj.Status.Pool != system.DefaultVirtPool || len(obj.Status.Addresses) == 0 {
		t.Errorf("status = %+v", obj.Status)
	}
	openings, _ := te.firewall.Openings(ctx, nil, obj.ID)
	if len(openings) != 1 || openings[0].Port != 2222 || openings[0].Forward == nil || openings[0].Forward.Port != 22 || openings[0].Forward.Address.String() != "10.64.0.20" {
		t.Errorf("openings = %+v", openings)
	}
	bridges, _ := te.bridges.Bridges(ctx, nil)
	if len(bridges) != 1 || bridges[0].Mode != capabilities.BridgeNAT || !slices.Contains(bridges[0].Users, obj.ID) {
		t.Errorf("bridges = %+v", bridges)
	}

	// Power.
	te.action(t, obj.ID, "stop", StopInput{})
	if got := te.machine(t, obj.ID); got.Spec.State != StateStopped || got.Status.State != "stopped" {
		t.Errorf("after stop = %s, %s", got.Spec.State, got.Status.State)
	}
	te.action(t, obj.ID, "start", nil)
	te.action(t, obj.ID, "pause", nil)
	if got := te.machine(t, obj.ID); got.Status.State != "paused" {
		t.Errorf("after pause = %s", got.Status.State)
	}
	te.action(t, obj.ID, "resume", nil)
	te.action(t, obj.ID, "restart", StopInput{Force: true})
	if got := te.machine(t, obj.ID); got.Status.State != "running" {
		t.Errorf("after resume and restart = %s", got.Status.State)
	}

	// Snapshots.
	te.action(t, obj.ID, "snapshot", SnapshotInput{Name: "before-upgrade"})
	taken := te.action(t, obj.ID, "snapshot", SnapshotInput{})
	if out := string(taken.Changes[0].Output); out != `{"snapshot":"snap1"}` {
		t.Errorf("the snapshot action said %s", out)
	}
	got := te.machine(t, obj.ID)
	names := []string{}
	for _, sn := range got.Status.Snapshots {
		names = append(names, sn.Name)
	}
	if !slices.Equal(names, []string{"before-upgrade", "snap1"}) {
		t.Errorf("snapshots = %v", names)
	}
	te.action(t, obj.ID, "restore", SnapshotNameInput{Snapshot: "before-upgrade"})
	te.action(t, obj.ID, "delete_snapshot", SnapshotNameInput{Snapshot: "snap1"})
	if got := te.machine(t, obj.ID); len(got.Status.Snapshots) != 1 {
		t.Errorf("after deleting one = %+v", got.Status.Snapshots)
	}
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Machine.Name(), ID: obj.ID, Action: "restore", Input: spec(t, SnapshotNameInput{Snapshot: "gone"})}}}); !ErrSnapshotMissing.Is(err) {
		t.Errorf("restoring a snapshot that isn't there: %v", err)
	}

	// Settings change, a disk grows and the hardware that needs a restart
	// gets it.
	got = te.machine(t, obj.ID)
	next := got.Spec
	next.MemoryMB, next.Disks[1].SizeGB, next.Firmware.TPM = 4096, 20, true
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Machine.Name(), ID: obj.ID, Spec: spec(t, next)}}})
	in = instance(t, te.Machine, "web1")
	if in.Config["limits.memory"] != "4096MiB" || in.Volumes[0].Size != "20GiB" || in.Devices["tpm"]["path"] != "/dev/tpm0" {
		t.Errorf("after the update = %v %v %v", in.Config, in.Volumes, in.Devices)
	}
	if _, ok := firstInstalled(te, "swtpm"); !ok {
		t.Error("swtpm wasn't installed for the TPM")
	}
	shrink := next
	shrink.Disks[1].SizeGB = 5
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Machine.Name(), ID: obj.ID, Spec: spec(t, shrink)}}}); !hasField(err, "spec.disks[1].sizeGB") {
		t.Errorf("a disk shrinking: %v", err)
	}

	// Deleting it takes away its instance, forwards and bridge.
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Machine.Name(), ID: obj.ID}}})
	if _, err := te.Machine.Backend().Virt.Instance(ctx, "web1"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the instance is still there: %v", err)
	}
	if openings, _ := te.firewall.Openings(ctx, nil, obj.ID); len(openings) != 0 {
		t.Errorf("openings after delete = %+v", openings)
	}
	if bridges, _ := te.bridges.Bridges(ctx, nil); len(bridges) != 0 {
		t.Errorf("bridges after delete = %+v", bridges)
	}
}

// hasField reports whether err refuses a field.
func hasField(err error, path string) bool {
	if err == nil {
		return false
	}
	for _, f := range i18n.From(err).Fields {
		if strings.HasSuffix(f.Path, path) {
			return true
		}
	}
	return false
}

func firstInstalled(te *testEnv, name string) (string, bool) {
	pkgs, err := te.Machine.Backend().Packages.Installed(ctx, name)
	if err != nil || len(pkgs) == 0 {
		return "", false
	}
	return pkgs[0].Version, true
}

// A system container runs from an image without QEMU, with its disks
// mounted where it asks.
func TestSystemContainer(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	s := MachineSpec{
		Name: "box", Type: TypeContainer, OS: "linux", Source: Source{Type: "image", Image: "debian/13/cloud"},
		CPUs: 1, MemoryMB: 512, Disks: []Disk{{Name: "root", SizeGB: 8}, {Name: "data", SizeGB: 4, Path: "/data"}}, State: StateRunning, Nesting: true,
	}
	obj := te.create(t, s)
	if obj.Status.State != "running" || slices.Contains(obj.Status.Consoles, "vga") {
		t.Errorf("status = %+v", obj.Status)
	}
	if _, ok := firstInstalled(te, "qemu-system-x86"); ok {
		t.Error("a system container installed QEMU")
	}
	in := instance(t, te.Machine, "box")
	if in.Type != system.InstanceContainer || in.Config["security.nesting"] != "true" || in.Devices["disk-data"]["path"] != "/data" || in.Volumes[0].Block {
		t.Errorf("instance = %+v", in)
	}
}

// On a server that runs from a USB stick Incus is installed from the start,
// but off: the first machine starts it, and has it start with the server.
func TestStartsIncusThatIsInstalledAndOff(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	b := te.Machine.Backend()
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "incus"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Units.Disable(ctx, incusUnits...); err != nil {
		t.Fatal(err)
	}
	for _, u := range incusUnits {
		if err := b.Units.Stop(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	obj := te.create(t, MachineSpec{
		Name: "box", Type: TypeContainer, OS: "linux", Source: Source{Type: "image", Image: "debian/13/cloud"},
		CPUs: 1, MemoryMB: 512, Disks: []Disk{{Name: "root", SizeGB: 8}}, State: StateRunning,
	})
	if obj.Status.State != "running" {
		t.Errorf("status = %+v", obj.Status)
	}
	for _, u := range startUnits {
		if st, err := b.Units.Status(ctx, u); err != nil || !st.Active() || st.UnitFileState != "enabled" {
			t.Errorf("%s = %+v, %v", u, st, err)
		}
	}
}

// A machine whose bridge the network module hasn't made yet waits for it
// rather than fail, and starts once a change set made it.
func TestWaitingForTheBridge(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	s := debian("late")
	s.Networks = []NIC{{Name: "eth0", Mode: "lan"}}
	obj := te.create(t, s)
	if obj.Status.Phase != store.PhasePending || !waiting(obj.Status.Status) || obj.Status.State != "stopped" {
		t.Fatalf("status = %+v", obj.Status)
	}
	te.bridge(t, "rsbr0")
	// Any change set that isn't only machines' starts it.
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Template.Name(), Scope: store.ServerScope(), Spec: spec(t, TemplateSpec{
		Name: "Small", Type: TypeVM, Image: "debian/13/cloud", CPUs: 1, MemoryMB: 512, DiskGB: 8,
	})}}})
	eventually(t, "the machine starting", func() bool {
		te.Settle(t)
		return te.machine(t, obj.ID).Status.State == "running"
	})
}

// Devices of the server pass through only as the IOMMU allows: a graphics
// card with its audio function, never the console's card or one another
// machine has.
func TestPassthrough(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	s := debian("gamer")
	s.PCI = []PCIDevice{{Address: "0000:01:00.0", GPU: true}}
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: store.ServerScope(), Spec: spec(t, s)}}}); !ErrDeviceShared.Is(err) {
		t.Fatalf("a graphics card without its audio: %v", err)
	}
	s.PCI = append(s.PCI, PCIDevice{Address: "0000:01:00.1"})
	s.USB = []USBDevice{{VendorID: "10c4", ProductID: "ea60", Name: "Zigbee"}}
	obj := te.create(t, s)
	in := instance(t, te.Machine, "gamer")
	if in.Devices["gpu0"]["pci"] != "0000:01:00.0" || in.Devices["pci1"]["address"] != "0000:01:00.1" || in.Devices["usb0"]["vendorid"] != "10c4" {
		t.Errorf("devices = %v", in.Devices)
	}
	other := debian("thief")
	other.PCI = s.PCI
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: store.ServerScope(), Spec: spec(t, other)}}}); !ErrDeviceTaken.Is(err) {
		t.Errorf("a device another machine has: %v", err)
	}
	// gamer has the stick without a serial, which is any of its kind.
	stick := debian("stick")
	stick.USB = []USBDevice{{VendorID: "10c4", ProductID: "ea60", Serial: "a2d1f4c63e10ed11b4a5d1d6c1b2c3d4"}}
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: store.ServerScope(), Spec: spec(t, stick)}}}); !ErrDeviceTaken.Is(err) {
		t.Errorf("a USB stick another machine has without its serial: %v", err)
	}
	console := debian("console")
	console.PCI = []PCIDevice{{Address: "0000:00:02.0", GPU: true}}
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: store.ServerScope(), Spec: spec(t, console)}}}); !ErrDeviceHost.Is(err) {
		t.Errorf("the console's graphics card: %v", err)
	}
	// Nor the controller of the server's root disk or the network card it
	// is reached through, while a free network card can go.
	for _, addr := range []string{"0000:02:00.0", "0000:03:00.0"} {
		own := debian("own")
		own.PCI = []PCIDevice{{Address: addr}}
		_, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: store.ServerScope(), Spec: spec(t, own)}}})
		if !ErrDeviceHost.Is(err) || !strings.Contains(err.Error(), "in use by the server") {
			t.Errorf("the server's own %s: %v", addr, err)
		}
	}
	router := debian("router")
	router.PCI = []PCIDevice{{Address: "0000:04:00.0"}}
	te.create(t, router)
	// System containers share the server's own graphics card, as for
	// transcoding, but not one a virtual machine has.
	for _, name := range []string{"media1", "media2"} {
		c := MachineSpec{Name: name, Type: TypeContainer, OS: "linux", Source: Source{Type: "image", Image: "debian/13"}, CPUs: 2, MemoryMB: 1024,
			Disks: []Disk{{Name: "root", SizeGB: 8}}, PCI: []PCIDevice{{Address: "0000:00:02.0", GPU: true}}, State: StateRunning}
		te.create(t, c)
		if in := instance(t, te.Machine, name); in.Devices["gpu0"]["pci"] != "0000:00:02.0" {
			t.Errorf("%s = %v", name, in.Devices)
		}
	}
	box := MachineSpec{Name: "box", Type: TypeContainer, OS: "linux", Source: Source{Type: "image", Image: "debian/13"}, CPUs: 1, MemoryMB: 512,
		Disks: []Disk{{Name: "root", SizeGB: 4}}, PCI: []PCIDevice{{Address: "0000:01:00.0", GPU: true}}, State: StateRunning}
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: store.ServerScope(), Spec: spec(t, box)}}}); !ErrDeviceTaken.Is(err) {
		t.Errorf("a container with a virtual machine's graphics card: %v", err)
	}
	_ = obj
}

// An account's machine runs like the server's, but what the server has to
// itself, its devices, CPUs, huge pages and storage pools, is refused, and
// it imports only from the account's own directory.
func TestAccountMachine(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	acct := te.Account(t)
	s := debian("customer")
	s.PCI = []PCIDevice{{Address: "0000:01:00.0", GPU: true}, {Address: "0000:01:00.1"}}
	s.USB = []USBDevice{{VendorID: "10c4", ProductID: "ea60"}}
	s.CPUSet = []int{0, 1}
	s.Hugepages = true
	s.StoragePool = store.NewID("pool")
	_, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: acct, Spec: spec(t, s)}}})
	for _, path := range []string{"spec.pci", "spec.usb", "spec.cpuSet", "spec.hugepages", "spec.storagePool"} {
		if !hasField(err, path) {
			t.Errorf("%s of an account's machine: %v", path, err)
		}
	}

	imp := debian("imported")
	imp.Source = Source{Type: "import", Disks: []ImportDisk{{Path: "/mnt/racksail/disk1/domains/vm/vdisk1.img", Format: "raw"}}}
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: acct, Spec: spec(t, imp)}}}); !hasField(err, "spec.source.disks[0].path") {
		t.Errorf("an account importing from a data disk: %v", err)
	}

	id := store.NewID("vm")
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), ID: id, Scope: acct, Spec: spec(t, debian("customer"))}}})
	if got := te.machine(t, id); got.Status.State != "running" || got.Scope != acct {
		t.Errorf("the account's machine = %+v in %v", got.Status, got.Scope)
	}
}

// Huge pages are kept for the machines that use them, as many as they need.
func TestHugepages(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	s := debian("fast")
	s.Hugepages, s.MemoryMB = true, 1024
	obj := te.create(t, s)
	if v, _ := te.Machine.Backend().Sysctl.Get(ctx, "vm.nr_hugepages"); v != "512" {
		t.Errorf("vm.nr_hugepages = %q", v)
	}
	if !obj.Status.Hugepages || obj.Status.State != "running" {
		t.Errorf("status = %+v", obj.Status)
	}
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Machine.Name(), ID: obj.ID}}})
	if v, _ := te.Machine.Backend().Sysctl.Get(ctx, "vm.nr_hugepages"); v != "0" {
		t.Errorf("vm.nr_hugepages after the machine went = %q", v)
	}
}

// A clone copies another machine's disks, from one of its snapshots.
func TestClone(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	src := te.create(t, debian("origin"))
	te.action(t, src.ID, "snapshot", SnapshotInput{Name: "golden"})
	c := debian("copy")
	c.Source = Source{Type: "clone", Machine: src.ID, Snapshot: "golden"}
	obj := te.create(t, c)
	if obj.Status.State != "running" {
		t.Errorf("clone = %+v", obj.Status)
	}
	bad := debian("copy2")
	bad.Source = Source{Type: "clone", Machine: src.ID, Snapshot: "nope"}
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: store.ServerScope(), Spec: spec(t, bad)}}}); err == nil {
		t.Error("a clone of a snapshot that isn't there was made")
	}
}

// A machine on a pool of the storage module gets a volume there, and an
// Incus pool of its own on it.
func TestStoragePool(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	s0 := debian("early")
	s0.StoragePool = store.NewID("pool")
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: store.ServerScope(), Spec: spec(t, s0)}}}); !ErrStorageNeeded.Is(err) {
		t.Errorf("a storage pool while the storage module is off: %v", err)
	}
	te.TurnOn(t, "storage")
	pools, _ := te.storage.Pools(ctx, nil)
	s := debian("tanked")
	s.StoragePool = pools[0].ID
	id := store.NewID("vm")
	dir := "/mnt/racksail/tank/vms/" + string(id) + "/disks"
	if _, err := agent.EnsureDir.Call(ctx, te.Agent, agent.EnsureDirInput{Path: dir, Mode: 0o711, Parents: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), ID: id, Scope: store.ServerScope(), Spec: spec(t, s)}}})
	obj := te.machine(t, id)
	if obj.Status.Pool != "rs-tanked" || obj.Status.Volume != dir {
		t.Errorf("status = %+v", obj.Status)
	}
	st, _ := te.Machine.Backend().Virt.Status(ctx)
	if !slices.ContainsFunc(st.Pools, func(p system.VirtPool) bool { return p.Name == "rs-tanked" && p.Source == dir }) {
		t.Errorf("pools = %+v", st.Pools)
	}
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Machine.Name(), ID: id}}})
	st, _ = te.Machine.Backend().Virt.Status(ctx)
	if slices.ContainsFunc(st.Pools, func(p system.VirtPool) bool { return p.Name == "rs-tanked" }) {
		t.Errorf("the machine's pool stayed: %+v", st.Pools)
	}
}

// A system container is made from a backup too, a crafted one included,
// with only what Racksail gives a machine itself.
func TestContainerFromBackup(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	te.run(t, []agent.Step{agent.EnsureDir.Step(agent.EnsureDirInput{Path: importsDir, Mode: 0o700, Parents: true})})
	crafted := system.InstanceSpec{
		Name: "old", Type: system.InstanceContainer, Owner: "elsewhere", Pool: "default",
		Config: map[string]string{"security.privileged": "true", "raw.lxc": "lxc.apparmor.profile=unconfined", "limits.cpu": "4"},
		Devices: map[string]system.Device{
			"root":   {"type": "disk", "path": "/", "pool": "default"},
			"hostfs": {"type": "disk", "source": "/", "path": "/mnt/host"},
		},
	}
	backup := importsDir + "/old.tar.gz"
	if err := te.Machine.Backend().Files.WriteFile(ctx, backup, sim.SimBackup(crafted, []string{"default"}, nil, 2<<30), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	s := MachineSpec{
		Name: "restored", Type: TypeContainer, OS: "linux", Source: Source{Type: "backup", Backup: backup},
		CPUs: 1, MemoryMB: 512, Disks: []Disk{{Name: "root", SizeGB: 8}}, State: StateRunning,
	}
	obj := te.create(t, s)
	if obj.Status.Phase != store.PhaseReady || obj.Status.State != "running" || !obj.Status.Imported {
		t.Fatalf("status = %+v", obj.Status)
	}
	in := instance(t, te.Machine, "restored")
	if in.Type != system.InstanceContainer || in.Owner != string(obj.ID) || in.Config["limits.cpu"] != "1" {
		t.Errorf("instance = %+v", in)
	}
	if in.Config["security.privileged"] != "" || in.Config["raw.lxc"] != "" || in.Devices["hostfs"] != nil {
		t.Errorf("the backup's own settings came with it: %v %v", in.Config, in.Devices)
	}
}

// A machine that no longer has network cards no longer keeps their
// bridges; one that keeps some cards keeps every bridge until it goes.
func TestDroppedBridge(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	te.bridge(t, "rsbr0")
	te.bridge(t, "rsbr1")
	s := debian("two")
	s.Networks = []NIC{{Name: "eth0", Mode: "nat"}, {Name: "eth1", Mode: "isolated"}}
	obj := te.create(t, s)
	users := func(mode string) []store.ID {
		list, err := te.bridges.Bridges(ctx, te.Store)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range list {
			if string(b.Mode) == mode {
				return b.Users
			}
		}
		return nil
	}
	if !slices.Contains(users("isolated"), obj.ID) {
		t.Fatalf("the isolated bridge's users = %v", users("isolated"))
	}
	s.Networks = s.Networks[:1]
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Machine.Name(), ID: obj.ID, Spec: spec(t, s)}}})
	if !slices.Contains(users("nat"), obj.ID) {
		t.Errorf("after dropping a card: nat %v", users("nat"))
	}
	if in := instance(t, te.Machine, "two"); in.Devices["nic-eth0"]["parent"] != "rsbr0" {
		t.Errorf("the kept card moved to %v", in.Devices["nic-eth0"])
	}
	s.Networks = nil
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Machine.Name(), ID: obj.ID, Spec: spec(t, s)}}})
	if slices.Contains(users("isolated"), obj.ID) || slices.Contains(users("nat"), obj.ID) {
		t.Errorf("after dropping every card: nat %v, isolated %v", users("nat"), users("isolated"))
	}
}

// Machine names are each owner's own: two accounts and the server each
// have a machine called web, which are three instances in Incus, and an
// account learns nothing of the others' names.
func TestNamesPerAccount(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	a, b := te.Account(t), te.Account(t)
	te.create(t, debian("web"))
	for _, scope := range []store.Scope{a, b} {
		te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: scope, Spec: spec(t, debian("web"))}}})
		in := instance(t, te.Machine, instanceName(scope, "web"))
		if in.State != system.StateRunning || !strings.HasPrefix(in.Name, "web--") {
			t.Errorf("the machine of %s = %+v", scope.ID, in)
		}
	}
	if instanceName(a, "web") == instanceName(b, "web") || instanceName(store.ServerScope(), "web") != "web" {
		t.Error("two owners' machines meet in Incus")
	}
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: a, Spec: spec(t, debian("web"))}}}); !ErrNameTaken.Is(err) {
		t.Errorf("an account's second web: %v", err)
	}
	for _, name := range []string{"web--1", strings.Repeat("a", maxAccountName+1)} {
		if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: a, Spec: spec(t, debian(name))}}}); !hasField(err, "spec.name") {
			t.Errorf("the name %s: %v", name, err)
		}
	}
	if len(instanceName(a, strings.Repeat("a", maxAccountName))) > 63 {
		t.Error("an account's longest name is too long for Incus")
	}
	// A disk's volume is named after the machine and the disk.
	long := debian(strings.Repeat("a", maxAccountName-2))
	long.Disks = append(long.Disks, Disk{Name: "data", SizeGB: 10})
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: a, Spec: spec(t, long)}}}); !hasField(err, "spec.disks[1].name") {
		t.Errorf("a disk whose volume's name is too long: %v", err)
	}
}

// A machine forwards only ports nothing else has: not the server's own,
// such as SSH's, nor one another machine forwards, and an account's
// machine only on an address dedicated to its account.
func TestForwards(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	te.bridge(t, "rsbr0")
	host := 20
	forward := func(name string, port int) MachineSpec {
		s := debian(name)
		host++
		s.Networks = []NIC{{Name: "eth0", Mode: "nat", Address: fmt.Sprintf("10.64.0.%d/24", host), Forwards: []Forward{{Protocol: "tcp", Port: port, ToPort: 22}}}}
		return s
	}
	web := te.create(t, forward("web1", 2222))
	submit := func(scope store.Scope, s MachineSpec) error {
		_, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: scope, Spec: spec(t, s)}}})
		return err
	}
	// Nor an address another machine's card has.
	same := forward("web2", 2300)
	same.Networks[0].Address = web.Spec.Networks[0].Address
	if err := submit(store.ServerScope(), same); !ErrAddressTaken.Is(err) {
		t.Errorf("web1's address: %v", err)
	} else {
		wordedByTheMessage(t, err)
	}
	if err := submit(store.ServerScope(), forward("web2", 2222)); !ErrPortTaken.Is(err) || !strings.Contains(err.Error(), "web1") {
		t.Errorf("a port web1 forwards: %v", err)
	}
	for _, port := range []int{22, 443, 8443} {
		if err := submit(store.ServerScope(), forward("web2", port)); !ErrPortTaken.Is(err) {
			t.Errorf("the server's port %d: %v", port, err)
		}
	}
	acct := te.Account(t)
	// An account's card gets an address of the account's own network.
	tenant := func(name string, port int) MachineSpec {
		s := forward(name, port)
		s.Networks[0].Address = ""
		return s
	}
	if err := submit(acct, tenant("shop", 2223)); !ErrPortTaken.Is(err) || !strings.Contains(err.Error(), "dedicated") {
		t.Errorf("an account without an address of its own: %v", err)
	}
	if _, err := te.addresses.Assign(ctx, nil, capabilities.AddressRequest{Owner: capabilities.Owner{ID: acct.ID, Kind: "core.account", Scope: acct}, Address: dedicatedAddress}); err != nil {
		t.Fatal(err)
	}
	// web1 forwards 2222 on every address, the account's too.
	if err := submit(acct, tenant("shop", 2222)); !ErrPortTaken.Is(err) {
		t.Errorf("a port web1 forwards on the account's address: %v", err)
	}
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: acct, Spec: spec(t, tenant("shop", 2223))}}})
	te.bridge(t, "rsbr1")
	shop := accountMachine(t, te, acct, "shop")
	if got := shop.Spec.Networks[0].Address; got != "10.64.1.2/24" {
		t.Errorf("the account's card has %q, not the first address of its own network", got)
	}
	openings, _ := te.firewall.Openings(ctx, nil, shop.ID)
	if len(openings) != 1 || !slices.Equal(openings[0].To, []netip.Addr{dedicatedAddress}) || openings[0].Forward.Address != netip.MustParseAddr("10.64.1.2") {
		t.Errorf("the account's openings = %+v", openings)
	}
	// Its card is on the account's own bridge, sends only from its own
	// MAC and address, sends no IPv6 and reaches no other machine.
	nic := instance(t, te.Machine, instanceName(acct, "shop")).Devices["nic-eth0"]
	if nic["parent"] != "rsbr1" || nic["security.mac_filtering"] != "true" || nic["security.ipv4_filtering"] != "true" ||
		nic["security.port_isolation"] != "true" || nic["ipv4.address"] != "10.64.1.2" || nic["security.ipv6_filtering"] != "true" || nic["ipv6.address"] != "none" {
		t.Errorf("the account's card = %v", nic)
	}
	if nic := instance(t, te.Machine, "web1").Devices["nic-eth0"]; nic["parent"] != "rsbr0" || nic["security.port_isolation"] != "" || nic["ipv6.address"] != "" {
		t.Errorf("the server's machine's card = %v", nic)
	}
	// Another of its machines gets the next address, and keeps it.
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: acct, Spec: spec(t, tenant("db", 2224))}}})
	db := accountMachine(t, te, acct, "db")
	if got := db.Spec.Networks[0].Address; got != "10.64.1.3/24" {
		t.Errorf("the account's second card has %q", got)
	}
	edited := db.Spec
	edited.Networks = slices.Clone(edited.Networks)
	edited.Networks[0].Address = ""
	edited.MemoryMB = 1024
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Machine.Name(), ID: db.ID, Spec: spec(t, edited)}}})
	if got := accountMachine(t, te, acct, "db").Spec.Networks[0].Address; got != "10.64.1.3/24" {
		t.Errorf("after an edit, the card has %q", got)
	}
	// An address it gives is one of its own network's, and no other card's.
	outside := tenant("cache", 2225)
	outside.Networks[0].Address = "10.64.0.40/24"
	if err := submit(acct, outside); !ErrAddressTaken.Is(err) || !strings.Contains(err.Error(), "10.64.1.0/24") {
		t.Errorf("an address outside the account's network: %v", err)
	} else {
		wordedByTheMessage(t, err)
	}
	outside.Networks[0].Address = "10.64.1.2/24"
	if err := submit(acct, outside); !ErrAddressTaken.Is(err) {
		t.Errorf("the address of another of the account's cards: %v", err)
	}
	lan := debian("lan")
	lan.Networks = []NIC{{Name: "eth0", Mode: "lan"}}
	if err := submit(acct, lan); !hasField(err, "spec.networks[0].mode") {
		t.Errorf("an account's lan card: %v", err)
	}
	if openings, _ := te.firewall.Openings(ctx, nil, web.ID); len(openings) != 1 || len(openings[0].To) != 0 {
		t.Errorf("the server's machine's openings = %+v", openings)
	}
}

// A card's fixed address is never one its bridge's DHCP server hands out,
// as network.bridges says, which a machine that leased it or is yet to
// would share: neither one an account's machine is given or gets on its
// account's own network, nor one of the server's machines.
func TestFixedAddressesStayOutOfTheLeases(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	te.bridge(t, "rsbr0")
	te.bridge(t, "rsbr1")
	acct := te.Account(t)
	card := func(name, address string) MachineSpec {
		s := debian(name)
		s.Networks = []NIC{{Name: "eth0", Mode: "nat", Address: address}}
		return s
	}
	submit := func(scope store.Scope, s MachineSpec) error {
		_, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: scope, Spec: spec(t, s)}}})
		return err
	}
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: acct, Spec: spec(t, card("shop", ""))}}})
	shop := accountMachine(t, te, acct, "shop")
	if got := shop.Spec.Networks[0].Address; got != "10.64.0.2/24" {
		t.Fatalf("the account's card has %q", got)
	}
	list, err := te.bridges.Bridges(ctx, te.Store)
	if err != nil || len(list) != 1 || !list[0].Leased(netip.MustParseAddr("10.64.0.128")) {
		t.Fatalf("the account's bridge = %+v, %v", list, err)
	}
	for _, addr := range []string{"10.64.0.128/24", "10.64.0.200/24", "10.64.0.254/24"} {
		err := submit(acct, card("db", addr))
		if !ErrAddressTaken.Is(err) || !strings.Contains(err.Error(), "DHCP server of rsbr0 hands out 10.64.0.128 to 10.64.0.254") {
			t.Errorf("an account's card at %s, which the DHCP server hands out: %v", addr, err)
		} else {
			wordedByTheMessage(t, err)
		}
	}
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: acct, Spec: spec(t, card("db", "10.64.0.127/24"))}}})
	if got := accountMachine(t, te, acct, "db").Spec.Networks[0].Address; got != "10.64.0.127/24" {
		t.Errorf("the last address for fixed ones: %q", got)
	}
	// The server's machines are on a bridge of their own, with leases of
	// its own.
	if err := submit(store.ServerScope(), card("web", "10.64.1.130/24")); !ErrAddressTaken.Is(err) || !strings.Contains(err.Error(), "DHCP server of rsbr1") {
		t.Errorf("a server machine's card at an address the DHCP server hands out: %v", err)
	}
	web := te.create(t, card("web", "10.64.1.20/24"))
	if got := web.Spec.Networks[0].Address; got != "10.64.1.20/24" {
		t.Errorf("the server's machine's card has %q", got)
	}
}

// An account's machine forwards only on the addresses its account still
// has: once the account loses its dedicated address, which may then be
// another's, the forwards on it go.
func TestForwardsFollowTheAccountsAddress(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	acct := te.Account(t)
	if _, err := te.addresses.Assign(ctx, nil, capabilities.AddressRequest{Owner: capabilities.Owner{ID: acct.ID, Kind: "core.account", Scope: acct}, Address: dedicatedAddress}); err != nil {
		t.Fatal(err)
	}
	s := debian("shop")
	s.Networks = []NIC{{Name: "eth0", Mode: "nat", Forwards: []Forward{{Protocol: "tcp", Port: 2222, ToPort: 22}}}}
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: acct, Spec: spec(t, s)}}})
	shop := accountMachine(t, te, acct, "shop")
	if openings, _ := te.firewall.Openings(ctx, nil, shop.ID); len(openings) != 1 {
		t.Fatalf("openings = %+v", openings)
	}
	if _, err := te.addresses.Release(ctx, nil, acct.ID); err != nil {
		t.Fatal(err)
	}
	obj, err := account.Kind.Get(ctx, te.Store, acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	noted := obj.Spec
	noted.Note = "Gave its address back"
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: account.Kind.Name(), ID: acct.ID, Spec: spec(t, noted)}}})
	eventually(t, "the forwards on the address the account lost going", func() bool {
		openings, _ := te.firewall.Openings(ctx, nil, shop.ID)
		return len(openings) == 0
	})
}

// accountMachine is an account's machine of that name, as it is stored.
func accountMachine(t *testing.T, te *testEnv, acct store.Scope, name string) *store.Object[MachineSpec, MachineStatus] {
	t.Helper()
	all, err := listMachines(ctx, te.Store, nil)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(all, func(o *store.Object[MachineSpec, MachineStatus]) bool {
		return o.Scope == acct && o.Spec.Name == name
	})
	if i < 0 {
		t.Fatalf("the account's machine %s wasn't made", name)
	}
	return all[i]
}

// sharedBridges is a network module that doesn't keep bridges apart for
// accounts.
type sharedBridges struct{ fake *capabilitiestest.Bridges }

func (b sharedBridges) Bridges(ctx context.Context, rd store.Reader) ([]capabilities.NetworkBridge, error) {
	return b.fake.Bridges(ctx, rd)
}

func (b sharedBridges) Ensure(ctx context.Context, rd store.Reader, req capabilities.BridgeRequest) (capabilities.BridgePlan, error) {
	req.Separate = false
	return b.fake.Ensure(ctx, rd, req)
}

func (b sharedBridges) Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	return b.fake.Release(ctx, rd, owner)
}

// A machine is never put on a nat bridge another owner's machines are on,
// whatever the network module answers: with one that doesn't keep bridges
// apart, the first owner's machines have the bridge, and other owners'
// cards are refused.
func TestBridgesAreNeverShared(t *testing.T) {
	bridges := capabilitiestest.NewBridges()
	te := modulestest.New(t, modulestest.Options{},
		modulestest.StandIn("network", capabilities.Bridges.Provide(sharedBridges{bridges}), capabilities.Firewall.Provide(capabilitiestest.NewFirewall())),
		modulestest.StandIn("storage", capabilities.Storage.Provide(capabilitiestest.NewStorage())),
		modulestest.StandIn("cluster"), New())
	te.TurnOn(t, "vms")
	nat := func(name string) MachineSpec {
		s := debian(name)
		s.Networks = []NIC{{Name: "eth0", Mode: "nat"}}
		return s
	}
	submit := func(scope store.Scope, s MachineSpec) error {
		_, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: scope, Spec: spec(t, s)}}})
		return err
	}
	acct := te.Account(t)
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: acct, Spec: spec(t, nat("shop"))}}})
	if err := submit(acct, nat("db")); err != nil {
		t.Errorf("another of the account's machines: %v", err)
	}
	if err := submit(store.ServerScope(), nat("web1")); !ErrNoBridges.Is(err) {
		t.Errorf("the server's machine on the account's bridge: %v", err)
	}
	if err := submit(te.Account(t), nat("other")); !ErrNoBridges.Is(err) {
		t.Errorf("another account's machine on its bridge: %v", err)
	}
}

// An account's machines, which run outside its slice, stay within the
// memory and CPUs its limits give it.
func TestAccountLimits(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	acct := te.Account(t)
	obj, err := account.Kind.Get(ctx, te.Store, acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	limited := obj.Spec
	limited.Limits = account.AccountLimits{MemoryMax: 6 << 30, CPU: 300}
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: account.Kind.Name(), ID: acct.ID, Spec: spec(t, limited)}}})
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: acct, Spec: spec(t, debian("one"))}}})
	submit := func(s MachineSpec) error {
		_, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Machine.Name(), Scope: acct, Spec: spec(t, s)}}})
		return err
	}
	big := debian("two")
	big.MemoryMB = 8192
	if err := submit(big); !ErrAccountLimit.Is(err) || !strings.Contains(err.Error(), "memory") {
		t.Errorf("more memory than the account has: %v", err)
	}
	wide := debian("two")
	wide.CPUs = 2
	if err := submit(wide); !ErrAccountLimit.Is(err) || !strings.Contains(err.Error(), "CPUs") {
		t.Errorf("more CPUs than the account has: %v", err)
	}
	small := debian("two")
	small.CPUs, small.MemoryMB = 1, 2048
	if err := submit(small); err != nil {
		t.Errorf("what fits: %v", err)
	}
	// The server's own machines aren't the account's.
	te.create(t, big)
}

// A machine that drops one of its network cards leaves that card's bridge
// and stays on the others; one that drops them all leaves every bridge.
func TestDroppedCardsLeaveTheirBridges(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	s := debian("two")
	s.Networks = []NIC{{Name: "eth0", Mode: "nat"}, {Name: "eth1", Mode: "isolated"}}
	obj := te.create(t, s)
	on := func() map[string]bool {
		list, err := te.bridges.Bridges(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, b := range list {
			if slices.Contains(b.Users, obj.ID) {
				out[string(b.Mode)] = true
			}
		}
		return out
	}
	if got := on(); !got["nat"] || !got["isolated"] {
		t.Fatalf("bridges = %v", got)
	}
	s.Networks = s.Networks[:1]
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Machine.Name(), ID: obj.ID, Spec: spec(t, s)}}})
	if got := on(); !got["nat"] || got["isolated"] {
		t.Errorf("after dropping eth1, bridges = %v", got)
	}
	s.Networks = nil
	te.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Machine.Name(), ID: obj.ID, Spec: spec(t, s)}}})
	if got := on(); len(got) != 0 {
		t.Errorf("without cards, bridges = %v", got)
	}
}
