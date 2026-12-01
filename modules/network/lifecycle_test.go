package network

import (
	"context"
	"reflect"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The module stops cleanly however soon after it started, even before its
// background work has begun, as the panel stopping at once does.
func TestStopRightAfterStart(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	if err := m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	for range 300 {
		if err := m.Start(ctx, e.Services); err != nil {
			t.Fatal(err)
		}
		if err := m.Stop(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// The network module is required, so it is never turned off or removed:
// its lifecycle is being on from the start, being used, and every
// resource that used it going again with nothing left behind but the
// firewall and the settings it keeps from its first start.
func TestLifecycle(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	e.RequireState(t, "network", modules.StateActive)
	before := e.Footprint(t, "nftables", "systemd")
	settingsBefore := settingsOf(t, e).Spec

	// Use it: configure the card, add an address, routes, a NAT bridge and
	// an opening, and keep the change.
	takeOver(t, e)
	keep(t, e, m)
	bridges, _ := capabilities.Bridges.Get(e.Capabilities)
	vm := capabilities.Owner{ID: store.NewID("vm"), Kind: "vms.machine", Scope: store.ServerScope()}
	plan, err := bridges.Ensure(ctx, e.Store, capabilities.BridgeRequest{Owner: vm, Mode: capabilities.BridgeNAT})
	if err != nil {
		t.Fatal(err)
	}
	firewall, _ := capabilities.Firewall.Get(e.Capabilities)
	openings, err := firewall.Open(ctx, e.Store, capabilities.OpeningsRequest{Owner: vm, Openings: []capabilities.FirewallOpening{
		{Name: "rdp", Protocol: "tcp", Port: 3389, Forward: &capabilities.PortForward{Address: mustAddr("10.64.0.10")}, Description: "Remote desktop"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "A VM's network", Changes: append(plan.Changes, openings...)})
	if p := pending(t, e); p != nil {
		t.Errorf("a VM's NAT bridge waits to be kept: %+v", p)
	}
	if files, _ := e.Machine.Backend().Network.Config(ctx); len(files) < 3 {
		t.Fatalf("networkd files = %v", files)
	}

	// Stop using it: everything made goes, the addresses found at the start
	// are configured elsewhere again.
	var changes []changeset.Change
	release, _ := bridges.Release(ctx, e.Store, vm.ID)
	closing, _ := firewall.Close(ctx, e.Store, vm.ID)
	changes = append(changes, release...)
	changes = append(changes, closing...)
	for _, kind := range []string{Route.Name(), Interface.Name()} {
		page, _ := e.Store.List(ctx, store.Query{Kind: kind, Limit: store.MaxLimit})
		for _, r := range page.Items {
			changes = append(changes, changeset.Change{Op: changeset.OpDelete, Kind: kind, ID: r.ID})
		}
	}
	changes = append(changes, changeset.Change{Op: changeset.OpDelete, Kind: Address.Name(), ID: addressOf(t, e, "203.0.113.20").ID})
	for _, ip := range []string{"203.0.113.10", "2001:db8::10"} {
		a := addressOf(t, e, ip)
		s := a.Spec
		s.External = true
		changes = append(changes, changeset.Change{Op: changeset.OpUpdate, Kind: Address.Name(), ID: a.ID, Spec: spec(t, s)})
	}
	e.MustApply(t, changeset.Request{Title: "Stop using the network", Changes: changes})
	keep(t, e, m)
	e.Settle(t)
	if left := modulestest.Leftovers(before, e.Footprint(t, "nftables", "systemd")); len(left) > 0 {
		t.Errorf("using the network module left things behind: %v", left)
	}
	if files, _ := e.Machine.Backend().Network.Config(ctx); len(files) != 0 {
		t.Errorf("networkd files left: %v", files)
	}
	if !reflect.DeepEqual(settingsOf(t, e).Spec, settingsBefore) {
		t.Error("the settings changed")
	}
	// Turning the module off or removing it is refused, whatever it keeps.
	if _, err := e.Manager.RemoveRequest(ctx, "network", "network", false); err == nil {
		req, _ := e.Manager.RemoveRequest(ctx, "network", "network", false)
		if _, err := e.Submit(t, req); err == nil {
			t.Error("removing the network module was allowed")
		}
	}
}
