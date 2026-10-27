package all

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/network"
	"github.com/vilanobeachflorida/racksail/modules/vms"
)

// running starts the reconcile queue, as the panel does, so what modules
// ask to have reconciled again is.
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
