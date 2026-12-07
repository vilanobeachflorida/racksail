package migration

import (
	"context"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The plan says which VMs come over behind NAT, as the VMs module imports
// them: one of the server's with a card on the local network while this
// server has no interface to bridge, and an account's with any card but a
// NAT one, which is all an account's machine may have.
func TestPlanSaysWhichVMsComeOverBehindNAT(t *testing.T) {
	ctx := context.Background()
	bridges := capabilitiestest.NewBridges()
	bridges.NoUplink = true
	e := modulestest.New(t, modulestest.Options{}, modulestest.StandIn("network", capabilities.Bridges.Provide(bridges)))
	e.TurnOn(t, "network")
	vm := func(name string, networks ...string) capabilities.ArchiveItem {
		return capabilities.ArchiveItem{Key: "vm:" + name, Type: capabilities.ItemVM, Title: name,
			VM: &capabilities.VMItem{Name: name, CPUs: 1, MemoryMB: 512, Firmware: "uefi", Networks: networks}}
	}
	mig := &store.Object[MigrationSpec, MigrationStatus]{Status: MigrationStatus{Inventory: &hooks.ImportInventory{
		Source: capabilities.ArchiveSource{Product: "unraid"},
		Items:  []capabilities.ArchiveItem{vm("tower", "lan", "nat"), vm("router", "isolated"), vm("plain", "nat")},
		Accounts: []hooks.ImportAccount{{
			Account: capabilities.ArchivedAccount{Slug: "demo"},
			Items:   []capabilities.ArchiveItem{vm("desk", "lan"), vm("web", "nat")},
		}},
	}}}
	natted := func() map[string]string {
		t.Helper()
		plan, err := computePlan(ctx, e.Store, e.Capabilities, mig)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, w := range plan.Warnings {
			if w.Code == "vm_lan_nat" || w.Code == "vm_account_nat" {
				if w.Params["vm"] == "" || w.Message == "" {
					t.Errorf("a warning without what it names: %+v", w)
				}
				out[w.Item] = w.Code
			}
		}
		return out
	}
	if got := natted(); len(got) != 2 || got["vm:tower"] != "vm_lan_nat" || got["vm:desk"] != "vm_account_nat" {
		t.Errorf("without an interface to bridge = %v", got)
	}
	bridges.NoUplink = false
	if got := natted(); len(got) != 1 || got["vm:desk"] != "vm_account_nat" {
		t.Errorf("with an interface to bridge = %v", got)
	}
	// Left out, a VM isn't said to come over at all.
	bridges.NoUplink = true
	mig.Spec.Selection.Skip = []string{"vm:tower", "vm:desk"}
	if got := natted(); len(got) != 0 {
		t.Errorf("left out = %v", got)
	}
}
