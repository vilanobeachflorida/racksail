package vms

import (
	"context"
	"encoding/json"
	"net/netip"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

var ctx = context.Background()

// testEnv is a panel with the module on, and fakes of what other modules
// provide it.
type testEnv struct {
	*modulestest.Env
	mod       *Module
	bridges   *capabilitiestest.Bridges
	firewall  *capabilitiestest.Firewall
	storage   *capabilitiestest.Storage
	addresses *capabilitiestest.Addresses
}

// The server's addresses in tests: a shared one, and one free to dedicate.
var (
	sharedAddress    = netip.MustParseAddr("203.0.113.10")
	dedicatedAddress = netip.MustParseAddr("203.0.113.20")
)

// stand-ins of the modules the module requires and uses.
func standIns(bridges *capabilitiestest.Bridges, firewall *capabilitiestest.Firewall, storage *capabilitiestest.Storage, cluster ...capabilities.Provision) []modules.Module {
	return standInsWith(bridges, firewall, storage, nil, cluster...)
}

func standInsWith(bridges *capabilitiestest.Bridges, firewall *capabilitiestest.Firewall, storage *capabilitiestest.Storage, addresses *capabilitiestest.Addresses, cluster ...capabilities.Provision) []modules.Module {
	network := []capabilities.Provision{capabilities.Bridges.Provide(bridges), capabilities.Firewall.Provide(firewall)}
	if addresses != nil {
		network = append(network, capabilities.Addresses.Provide(addresses))
	}
	return []modules.Module{
		modulestest.StandIn("network", network...),
		modulestest.StandIn("storage", capabilities.Storage.Provide(storage)),
		modulestest.StandIn("cluster", cluster...),
	}
}

func newEnv(t *testing.T, opts modulestest.Options, cluster ...capabilities.Provision) *testEnv {
	t.Helper()
	te := &testEnv{mod: New(), bridges: capabilitiestest.NewBridges(), firewall: capabilitiestest.NewFirewall(), storage: capabilitiestest.NewStorage(),
		addresses: capabilitiestest.NewAddresses(
			capabilities.NetworkAddress{ID: "addr_shared", IP: sharedAddress, Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared},
			capabilities.NetworkAddress{ID: "addr_dedicated", IP: dedicatedAddress, Prefix: 24, Interface: "eth0", Role: capabilities.AddressDedicated},
		)}
	mods := append(standInsWith(te.bridges, te.firewall, te.storage, te.addresses, cluster...), te.mod)
	te.Env = modulestest.New(t, opts, mods...)
	te.TurnOn(t, "vms")
	return te
}

// bridge makes a bridge the network module would, as systemd-networkd
// makes it from its file.
func (te *testEnv) bridge(t *testing.T, name string) {
	t.Helper()
	data := []byte("[NetDev]\nName=" + name + "\nKind=bridge\n")
	if err := te.Machine.Backend().Files.WriteFile(ctx, system.NetworkdDir+"/50-racksail-"+name+".netdev", data, 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
}

func spec(t *testing.T, v any) json.RawMessage {
	t.Helper()
	return modulestest.JSON(t, v)
}

// debian is a small virtual machine made from Debian's cloud image.
func debian(name string) MachineSpec {
	return MachineSpec{
		Name: name, Type: TypeVM, OS: "linux", Source: Source{Type: "image", Image: "debian/13/cloud"},
		CPUs: 2, MemoryMB: 2048, Disks: []Disk{{Name: "root", SizeGB: 20}}, State: StateRunning,
		Firmware: Firmware{Type: "uefi", SecureBoot: true},
	}
}

// create makes a machine at the server and returns it as it ended.
func (te *testEnv) create(t *testing.T, s MachineSpec) *store.Object[MachineSpec, MachineStatus] {
	t.Helper()
	id := store.NewID("vm")
	te.MustApply(t, changeset.Request{Title: "Create " + s.Name, Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: Machine.Name(), ID: id, Scope: store.ServerScope(), Spec: spec(t, s)},
	}})
	return te.machine(t, id)
}

func (te *testEnv) machine(t *testing.T, id store.ID) *store.Object[MachineSpec, MachineStatus] {
	t.Helper()
	obj, err := Machine.Get(ctx, te.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

// action runs an action on a machine and fails the test unless it worked.
func (te *testEnv) action(t *testing.T, id store.ID, action string, input any) *changeset.ChangeSet {
	t.Helper()
	var raw json.RawMessage
	if input != nil {
		raw = spec(t, input)
	}
	return te.MustApply(t, changeset.Request{Title: action, Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Machine.Name(), ID: id, Action: action, Input: raw}}})
}

// instance is the instance the simulated Incus has.
func instance(t *testing.T, m *sim.Machine, name string) system.Instance {
	t.Helper()
	in, err := m.Backend().Virt.Instance(ctx, name)
	if err != nil {
		t.Fatalf("instance %s: %v", name, err)
	}
	return in
}

// eventually waits for cond, failing the test after a few seconds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s didn't happen", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
