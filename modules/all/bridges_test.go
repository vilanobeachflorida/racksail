package all

import (
	"context"
	"encoding/binary"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/network"
	"github.com/vilanobeachflorida/racksail/modules/vms"
)

// running starts the reconcile queue, as the panel does, so what modules
// ask to have reconciled again is. It returns once the queue has begun its
// first pass, which the next change then waits for: a pass that began later
// could reconcile, and change, what the test does after that change.
func running(t *testing.T, e *modulestest.Env) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Runner.Run(ctx, time.Hour)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	for deadline := time.Now().Add(30 * time.Second); e.Runner.Stats().Resyncs == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the reconcile queue didn't start")
		}
	}
}

// recorded returns once the network module has recorded the server's names and
// addresses, which it does in the background after it is turned on. Its
// configuration goes on the server with them, in the place of what a test
// put there itself before.
func recorded(t *testing.T, e *modulestest.Env) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
		list, _, err := network.Settings.List(context.Background(), e.Store, store.Query{Limit: 1})
		if err == nil && len(list) == 1 && list[0].Status.Phase == store.PhaseReady {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the network module didn't record the server's addresses")
		}
	}
	e.Settle(t)
}

// A machine on the network module's own bridges leaves the bridge of a
// card it drops at once, which goes with it when nothing else is on it,
// and stays on the bridges of the cards it keeps. Without cards it leaves
// them all.
func TestMachinesLeaveTheBridgesOfTheCardsTheyDrop(t *testing.T) {
	ctx := context.Background()
	e := modulestest.New(t, modulestest.Options{},
		modulestest.StandIn("dns", capabilities.DNS.Provide(capabilitiestest.NewDNS("example.com"))),
		modulestest.StandIn("storage", capabilities.Storage.Provide(capabilitiestest.NewStorage())),
		modulestest.StandIn("cluster"),
		network.New(), vms.New())
	running(t, e)
	e.TurnOn(t, "vms")
	alloc, err := capabilities.Bridges.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := alloc.(capabilities.BridgeLeaver); !ok {
		t.Fatal("the network module doesn't take a machine off one bridge")
	}
	machine := func(name string, cards ...vms.NIC) vms.MachineSpec {
		return vms.MachineSpec{
			Name: name, Type: vms.TypeVM, OS: "linux", Source: vms.Source{Type: "image", Image: "debian/13/cloud"},
			CPUs: 1, MemoryMB: 1024, Disks: []vms.Disk{{Name: "root", SizeGB: 10}}, State: vms.StateStopped,
			Firmware: vms.Firmware{Type: "uefi"}, Networks: cards,
		}
	}
	apply := func(title string, op changeset.Op, id store.ID, s vms.MachineSpec) {
		t.Helper()
		cs, err := e.Submit(t, changeset.Request{Title: title, Changes: []changeset.Change{
			{Op: op, Kind: vms.Machine.Name(), ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, s)},
		}})
		if err != nil {
			t.Fatalf("%s: %v %+v", title, err, i18n.From(err).Fields)
		}
		if cs.State != changeset.StateApplied {
			t.Fatalf("%s: the change set ended %s: %s", title, cs.State, cs.Error)
		}
		e.Settle(t)
	}
	// on lists the bridges a machine is on by their mode, and every
	// bridge with its users.
	on := func(id store.ID) (map[capabilities.BridgeMode]store.ID, map[store.ID][]store.ID) {
		t.Helper()
		list, err := alloc.Bridges(ctx, e.Store)
		if err != nil {
			t.Fatal(err)
		}
		mine, all := map[capabilities.BridgeMode]store.ID{}, map[store.ID][]store.ID{}
		for _, b := range list {
			all[b.ID] = b.Users
			if slices.Contains(b.Users, id) {
				mine[b.Mode] = b.ID
			}
		}
		return mine, all
	}

	web, db := store.NewID("vm"), store.NewID("vm")
	webSpec := machine("web", vms.NIC{Name: "eth0", Mode: "nat"}, vms.NIC{Name: "eth1", Mode: "isolated"})
	apply("Create web", changeset.OpCreate, web, webSpec)
	apply("Create db", changeset.OpCreate, db, machine("db", vms.NIC{Name: "eth0", Mode: "nat"}))
	webOn, _ := on(web)
	dbOn, _ := on(db)
	nat, isolated := webOn[capabilities.BridgeNAT], webOn[capabilities.BridgeIsolated]
	if nat == "" || isolated == "" || dbOn[capabilities.BridgeNAT] != nat {
		t.Fatalf("bridges: web %v, db %v", webOn, dbOn)
	}

	// web drops its isolated card: it leaves that bridge, which goes, and
	// stays on the NAT bridge it shares with db.
	webSpec.Networks = webSpec.Networks[:1]
	apply("Drop eth1", changeset.OpUpdate, web, webSpec)
	webOn, all := on(web)
	if webOn[capabilities.BridgeNAT] != nat || webOn[capabilities.BridgeIsolated] != "" {
		t.Errorf("after dropping eth1, web is on %v", webOn)
	}
	if _, ok := all[isolated]; ok {
		t.Errorf("the isolated bridge nothing is on stayed: %v", all)
	}
	if !slices.Contains(all[nat], db) || len(all[nat]) != 2 {
		t.Errorf("the NAT bridge's users = %v", all[nat])
	}

	// A new card of another mode joins a bridge again; dropping the NAT
	// card leaves the NAT bridge to db.
	webSpec.Networks = []vms.NIC{{Name: "eth1", Mode: "isolated"}}
	apply("Swap cards", changeset.OpUpdate, web, webSpec)
	webOn, all = on(web)
	if webOn[capabilities.BridgeNAT] != "" || webOn[capabilities.BridgeIsolated] == "" {
		t.Errorf("after swapping its cards, web is on %v", webOn)
	}
	if !slices.Equal(all[nat], []store.ID{db}) {
		t.Errorf("the NAT bridge's users once web left = %v", all[nat])
	}

	// Without cards it leaves every bridge.
	webSpec.Networks = nil
	apply("Drop every card", changeset.OpUpdate, web, webSpec)
	if webOn, _ := on(web); len(webOn) != 0 {
		t.Errorf("without cards, web is on %v", webOn)
	}
	if dbOn, _ := on(db); dbOn[capabilities.BridgeNAT] != nat {
		t.Errorf("db left its bridge: %v", dbOn)
	}
}

// Machines made together get their bridges together: two new bridges in
// one change set never take one name or network, and machines that share
// a bridge share the one the change set makes.
func TestMachinesMadeTogetherGetTheirBridges(t *testing.T) {
	ctx := context.Background()
	e := modulestest.New(t, modulestest.Options{},
		modulestest.StandIn("dns", capabilities.DNS.Provide(capabilitiestest.NewDNS("example.com"))),
		modulestest.StandIn("storage", capabilities.Storage.Provide(capabilitiestest.NewStorage())),
		modulestest.StandIn("cluster"),
		network.New(), vms.New())
	running(t, e)
	e.TurnOn(t, "vms")
	alloc, err := capabilities.Bridges.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	machine := func(name string, cards ...vms.NIC) vms.MachineSpec {
		return vms.MachineSpec{
			Name: name, Type: vms.TypeVM, OS: "linux", Source: vms.Source{Type: "image", Image: "debian/13/cloud"},
			CPUs: 1, MemoryMB: 1024, Disks: []vms.Disk{{Name: "root", SizeGB: 10}}, State: vms.StateStopped,
			Firmware: vms.Firmware{Type: "uefi"}, Networks: cards,
		}
	}
	apply := func(title string, specs map[store.ID]vms.MachineSpec) {
		t.Helper()
		var changes []changeset.Change
		for _, id := range slices.Sorted(maps.Keys(specs)) {
			changes = append(changes, changeset.Change{Op: changeset.OpCreate, Kind: vms.Machine.Name(), ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, specs[id])})
		}
		cs, err := e.Submit(t, changeset.Request{Title: title, Changes: changes})
		if err != nil {
			t.Fatalf("%s: %v %+v", title, err, i18n.From(err).Fields)
		}
		if cs.State != changeset.StateApplied {
			t.Fatalf("%s: the change set ended %s: %s", title, cs.State, cs.Error)
		}
		e.Settle(t)
	}
	bridges := func() []capabilities.NetworkBridge {
		t.Helper()
		list, err := alloc.Bridges(ctx, e.Store)
		if err != nil {
			t.Fatal(err)
		}
		return list
	}

	// One machine on an isolated bridge and one behind NAT: two bridges,
	// each with a name and a network of its own.
	isolated, nat := store.NewID("vm"), store.NewID("vm")
	apply("Create two machines", map[store.ID]vms.MachineSpec{
		isolated: machine("lab", vms.NIC{Name: "eth0", Mode: "isolated"}),
		nat:      machine("proxy", vms.NIC{Name: "eth0", Mode: "nat"}),
	})
	list := bridges()
	if len(list) != 2 || list[0].Name == list[1].Name || slices.Equal(list[0].Subnets, list[1].Subnets) {
		t.Fatalf("the bridges made together: %+v", list)
	}
	for _, b := range list {
		want := map[capabilities.BridgeMode]store.ID{capabilities.BridgeIsolated: isolated, capabilities.BridgeNAT: nat}[b.Mode]
		if !slices.Equal(b.Users, []store.ID{want}) {
			t.Errorf("the %s bridge's users = %v", b.Mode, b.Users)
		}
	}

	// Two more machines behind NAT share the server's NAT bridge with the
	// first.
	web, db := store.NewID("vm"), store.NewID("vm")
	apply("Create two more", map[store.ID]vms.MachineSpec{
		web: machine("web", vms.NIC{Name: "eth0", Mode: "nat"}),
		db:  machine("db", vms.NIC{Name: "eth0", Mode: "nat"}),
	})
	list = bridges()
	if len(list) != 2 {
		t.Fatalf("after two more machines behind NAT: %+v", list)
	}
	for _, b := range list {
		if b.Mode == capabilities.BridgeNAT {
			users := slices.Clone(b.Users)
			slices.Sort(users)
			want := []store.ID{nat, web, db}
			slices.Sort(want)
			if !slices.Equal(users, want) {
				t.Errorf("the NAT bridge's users = %v, want %v", b.Users, want)
			}
		}
	}

	// Three new machines that need a new NAT bridge between them, in an
	// account of their own, share it, each at an address of its own on it.
	acme := e.Account(t)
	one, two, three := store.NewID("vm"), store.NewID("vm"), store.NewID("vm")
	var changes []changeset.Change
	for name, id := range map[string]store.ID{"one": one, "two": two, "three": three} {
		changes = append(changes, changeset.Change{Op: changeset.OpCreate, Kind: vms.Machine.Name(), ID: id, Scope: acme,
			Spec: modulestest.JSON(t, machine(name, vms.NIC{Name: "eth0", Mode: "nat"}))})
	}
	cs, err := e.Submit(t, changeset.Request{Title: "Create acme's machines", Changes: changes})
	if err != nil {
		t.Fatalf("acme's machines: %v %+v", err, i18n.From(err).Fields)
	}
	if cs.State != changeset.StateApplied {
		t.Fatalf("acme's machines: the change set ended %s: %s", cs.State, cs.Error)
	}
	e.Settle(t)
	var shared []capabilities.NetworkBridge
	for _, b := range bridges() {
		if slices.Contains(b.Users, one) || slices.Contains(b.Users, two) || slices.Contains(b.Users, three) {
			shared = append(shared, b)
		}
	}
	if len(shared) != 1 || len(shared[0].Users) != 3 {
		t.Fatalf("acme's machines are on %+v", shared)
	}
	addresses := map[netip.Addr]store.ID{}
	for _, id := range []store.ID{one, two, three} {
		m, err := vms.Machine.Get(ctx, e.Store, id)
		if err != nil {
			t.Fatal(err)
		}
		if len(m.Spec.Networks) != 1 {
			t.Fatalf("%s has the cards %+v", m.Spec.Name, m.Spec.Networks)
		}
		prefix, err := netip.ParsePrefix(m.Spec.Networks[0].Address)
		if err != nil {
			t.Errorf("%s has the address %q: %v", m.Spec.Name, m.Spec.Networks[0].Address, err)
			continue
		}
		if !slices.ContainsFunc(shared[0].Subnets, func(subnet netip.Prefix) bool {
			return subnet.Contains(prefix.Addr()) && subnet.Bits() == prefix.Bits()
		}) {
			t.Errorf("%s's address %s isn't on acme's bridge %v", m.Spec.Name, prefix, shared[0].Subnets)
		}
		if other, taken := addresses[prefix.Addr()]; taken {
			t.Errorf("%s and %s were both given %s", other, id, prefix.Addr())
		}
		addresses[prefix.Addr()] = id
	}

	// Machines that go together leave their bridges together: acme's
	// bridge goes with the last of them, and the server's NAT bridge keeps
	// the machine that stays.
	cs, err = e.Submit(t, changeset.Request{Title: "Delete machines", Changes: []changeset.Change{
		{Op: changeset.OpDelete, Kind: vms.Machine.Name(), ID: one},
		{Op: changeset.OpDelete, Kind: vms.Machine.Name(), ID: two},
		{Op: changeset.OpDelete, Kind: vms.Machine.Name(), ID: three},
		{Op: changeset.OpDelete, Kind: vms.Machine.Name(), ID: web},
		{Op: changeset.OpDelete, Kind: vms.Machine.Name(), ID: db},
	}})
	if err != nil {
		t.Fatalf("deleting machines together: %v %+v", err, i18n.From(err).Fields)
	}
	if cs.State != changeset.StateApplied {
		t.Fatalf("deleting machines together: the change set ended %s: %s", cs.State, cs.Error)
	}
	e.Settle(t)
	list = bridges()
	if slices.ContainsFunc(list, func(b capabilities.NetworkBridge) bool { return b.ID == shared[0].ID }) {
		t.Errorf("acme's bridge stayed without users: %+v", list)
	}
	for _, b := range list {
		if b.Mode == capabilities.BridgeNAT && !slices.Equal(b.Users, []store.ID{nat}) {
			t.Errorf("the server's NAT bridge's users = %v, want %v", b.Users, []store.ID{nat})
		}
	}
}

// Undoing the change set that made machines takes the bridge made for them
// along, whether one machine or several were on it, and whether the change
// set was carried out or failed on the way.
func TestUndoingMachinesMadeTogether(t *testing.T) {
	for _, names := range [][]string{{"web"}, {"web", "db"}, {"web", "db", "mail"}} {
		t.Run(strings.Join(names, " "), func(t *testing.T) {
			ctx := context.Background()
			e := modulestest.New(t, modulestest.Options{},
				modulestest.StandIn("dns", capabilities.DNS.Provide(capabilitiestest.NewDNS("example.com"))),
				modulestest.StandIn("storage", capabilities.Storage.Provide(capabilitiestest.NewStorage())),
				modulestest.StandIn("cluster"),
				network.New(), vms.New())
			running(t, e)
			e.TurnOn(t, "vms")
			alloc, err := capabilities.Bridges.Get(e.Capabilities)
			if err != nil {
				t.Fatal(err)
			}
			var changes []changeset.Change
			for _, name := range names {
				changes = append(changes, changeset.Change{Op: changeset.OpCreate, Kind: vms.Machine.Name(), Scope: store.ServerScope(), Spec: modulestest.JSON(t, vms.MachineSpec{
					Name: name, Type: vms.TypeVM, OS: "linux", Source: vms.Source{Type: "image", Image: "debian/13/cloud"},
					CPUs: 1, MemoryMB: 1024, Disks: []vms.Disk{{Name: "root", SizeGB: 10}}, State: vms.StateStopped,
					Firmware: vms.Firmware{Type: "uefi"}, Networks: []vms.NIC{{Name: "eth0", Mode: "nat"}},
				})})
			}
			made, err := e.Submit(t, changeset.Request{Title: "Create machines", Changes: changes})
			if err != nil {
				t.Fatal(err)
			}
			e.Settle(t)
			if list, err := alloc.Bridges(ctx, e.Store); err != nil || len(list) != 1 || len(list[0].Users) != len(names) {
				t.Fatalf("the machines' bridges = %+v, %v", list, err)
			}
			cs, err := e.Pipeline.Undo(ctx, changeset.UndoRequest{Actor: e.Admin, ChangeSet: made.ID})
			if err != nil {
				t.Fatalf("undoing: %v", err)
			}
			if cs.Job != "" {
				if _, err := e.Queue.Wait(ctx, cs.Job); err != nil {
					t.Fatal(err)
				}
			}
			e.Settle(t)
			if list, err := alloc.Bridges(ctx, e.Store); err != nil || len(list) != 0 {
				t.Errorf("the bridges left = %+v, %v", list, err)
			}
			if left, _, err := vms.Machine.List(ctx, e.Store, store.Query{}); err != nil || len(left) != 0 {
				t.Errorf("the machines left = %d, %v", len(left), err)
			}
		})
	}
}

// A machine on the local network gets a bridge that takes the server's
// network card, and the server keeps the address its router gave the card:
// the router knows the bridge by what it knew the card by.
func TestAMachineOnTheLocalNetworkLeavesTheServerItsAddress(t *testing.T) {
	ctx := context.Background()
	e := modulestest.New(t, modulestest.Options{},
		modulestest.StandIn("dns", capabilities.DNS.Provide(capabilitiestest.NewDNS("example.com"))),
		modulestest.StandIn("storage", capabilities.Storage.Provide(capabilitiestest.NewStorage())),
		modulestest.StandIn("cluster"),
		network.New(), vms.New())
	running(t, e)
	e.TurnOn(t, "vms")
	recorded(t, e)
	files, err := system.NetworkConfig{Networks: []system.NetworkFile{{Name: "installed", MatchName: "enp1s0", DHCP: "yes"}}}.Render()
	if err != nil {
		t.Fatal(err)
	}
	net := e.Machine.Backend().Network
	if err := net.ApplyConfig(ctx, files); err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Configure enp1s0", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: network.Interface.Name(), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, network.InterfaceSpec{Name: "enp1s0", Type: network.TypeEthernet, DHCP: network.DHCPBoth}),
	}}})
	// One network change is tried at a time, so this one is kept first.
	change, err := agent.GetNetworkChange.Call(ctx, e.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil || change.Pending == nil {
		t.Fatalf("the change waiting to be kept = %+v, %v", change, err)
	}
	if _, err := agent.ConfirmNetworkConfig.Call(ctx, e.Agent, agent.ConfirmNetworkInput{Token: change.Pending.Token}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	// addresses are those the server has from DHCP, with the interface each
	// is on.
	addresses := func() map[string]string {
		t.Helper()
		list, err := net.Interfaces(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, ifc := range list {
			for _, a := range ifc.Addresses {
				if a.Dynamic && a.Scope == "global" {
					out[a.CIDR] = ifc.Name
				}
			}
		}
		return out
	}
	before := addresses()
	if len(before) == 0 {
		t.Fatal("the router gave the server no address")
	}
	e.MustApply(t, changeset.Request{Title: "Create machines", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: vms.Machine.Name(), Scope: store.ServerScope(), Spec: modulestest.JSON(t, vms.MachineSpec{
			Name: "web", Type: vms.TypeVM, OS: "linux", Source: vms.Source{Type: "image", Image: "debian/13/cloud"},
			CPUs: 1, MemoryMB: 1024, Disks: []vms.Disk{{Name: "root", SizeGB: 10}}, State: vms.StateStopped,
			Firmware: vms.Firmware{Type: "uefi"}, Networks: []vms.NIC{{Name: "eth0", Mode: "lan"}},
		})},
	}})
	after := addresses()
	if !slices.Equal(slices.Sorted(maps.Keys(after)), slices.Sorted(maps.Keys(before))) {
		t.Errorf("the server was at %v and is at %v", before, after)
	}
	for address, on := range after {
		if on != "rsbr0" {
			t.Errorf("%s is on %s, not on the bridge", address, on)
		}
	}
}

// An account's machine gets its fixed address on its account's own network
// where the network module's DHCP server never hands one out, as
// network.bridges says and the bridge's file has it, and one given where
// the DHCP server hands it out is refused.
func TestAccountsMachinesStayOutOfTheLeases(t *testing.T) {
	ctx := context.Background()
	e := modulestest.New(t, modulestest.Options{},
		modulestest.StandIn("dns", capabilities.DNS.Provide(capabilitiestest.NewDNS("example.com"))),
		modulestest.StandIn("storage", capabilities.Storage.Provide(capabilitiestest.NewStorage())),
		modulestest.StandIn("cluster"),
		network.New(), vms.New())
	running(t, e)
	e.TurnOn(t, "vms")
	alloc, err := capabilities.Bridges.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	acme := e.Account(t)
	submit := func(name, address string) (store.ID, error) {
		t.Helper()
		id := store.NewID("vm")
		s := vms.MachineSpec{
			Name: name, Type: vms.TypeVM, OS: "linux", Source: vms.Source{Type: "image", Image: "debian/13/cloud"},
			CPUs: 1, MemoryMB: 1024, Disks: []vms.Disk{{Name: "root", SizeGB: 10}}, State: vms.StateStopped,
			Firmware: vms.Firmware{Type: "uefi"}, Networks: []vms.NIC{{Name: "eth0", Mode: "nat", Address: address}},
		}
		cs, err := e.Submit(t, changeset.Request{Title: "Create " + name, Changes: []changeset.Change{
			{Op: changeset.OpCreate, Kind: vms.Machine.Name(), ID: id, Scope: acme, Spec: modulestest.JSON(t, s)},
		}})
		if err == nil && cs.State != changeset.StateApplied {
			t.Fatalf("%s: the change set ended %s: %s", name, cs.State, cs.Error)
		}
		e.Settle(t)
		return id, err
	}
	shop, err := submit("shop", "")
	if err != nil {
		t.Fatalf("shop: %v %+v", err, i18n.From(err).Fields)
	}
	list, err := alloc.Bridges(ctx, e.Store)
	if err != nil || len(list) != 1 || len(list[0].Subnets) != 1 || len(list[0].Leases) != 1 {
		t.Fatalf("the account's bridges = %+v, %v", list, err)
	}
	b := list[0]
	sub := b.Subnets[0].Masked()
	// The bridge's file hands out what network.bridges says it does.
	at := func(a netip.Addr) int {
		v := a.As4()
		return int(binary.BigEndian.Uint32(v[:]))
	}
	files, _ := e.Machine.Backend().Network.Config(ctx)
	pool := fmt.Sprintf("PoolOffset=%d\nPoolSize=%d\n", at(b.Leases[0].First)-at(sub.Addr()), at(b.Leases[0].Last)-at(b.Leases[0].First)+1)
	if file := string(files["50-racksail-"+b.Name+".network"]); !strings.Contains(file, "DHCPServer=yes") || !strings.Contains(file, pool) {
		t.Errorf("the leases are %v, and the bridge's file:\n%s", b.Leases, file)
	}
	obj, err := vms.Machine.Get(ctx, e.Store, shop)
	if err != nil {
		t.Fatal(err)
	}
	addr, err := netip.ParsePrefix(obj.Spec.Networks[0].Address)
	if err != nil || addr.Masked() != sub || b.Leased(addr.Addr()) || addr.Addr() != sub.Addr().Next().Next() {
		t.Errorf("the account's card has %q on %s, leasing %v", obj.Spec.Networks[0].Address, sub, b.Leases)
	}
	for _, a := range []netip.Addr{b.Leases[0].First, b.Leases[0].Last} {
		if _, err := submit("db", netip.PrefixFrom(a, sub.Bits()).String()); !vms.ErrAddressTaken.Is(err) || !strings.Contains(err.Error(), "DHCP") {
			t.Errorf("an account's card at %s, which the DHCP server hands out: %v", a, err)
		}
	}
	last := b.Leases[0].First.Prev()
	if _, err := submit("db", netip.PrefixFrom(last, sub.Bits()).String()); err != nil {
		t.Errorf("an account's card at %s, short of the leases: %v %+v", last, err, i18n.From(err).Fields)
	}
}
