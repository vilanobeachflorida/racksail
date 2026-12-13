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

// checker stands in for an importer that says which items it would leave
// out, and why.
type checker struct {
	importer
	left map[string]string
}

func (c *checker) CheckItems(items []capabilities.ArchiveItem) []capabilities.SkippedItem {
	var out []capabilities.SkippedItem
	for _, it := range items {
		if reason, ok := c.left[it.Key]; ok {
			out = append(out, capabilities.SkippedItem{Key: it.Key, Reason: reason})
		}
	}
	return out
}

// The plan says which of the chosen items the importers would leave out,
// with why, before the import says it once it is done, and says nothing
// of those the selection leaves behind anyway.
func TestPlanSaysWhatTheImportersLeaveOut(t *testing.T) {
	ctx := context.Background()
	web := &checker{importer: importer{types: []capabilities.ItemType{capabilities.ItemSite, capabilities.ItemCronJob}},
		left: map[string]string{"cron_job:demo-2": "scheduled jobs run without a shell", "cron_job:other-1": "its site doesn't come over"}}
	e := modulestest.New(t, modulestest.Options{}, modulestest.StandIn("web", capabilities.Archive.Provide(web)))
	e.TurnOn(t, "web")
	job := func(key, command string) capabilities.ArchiveItem {
		return capabilities.ArchiveItem{Key: key, Type: capabilities.ItemCronJob, Title: "*/5 * * * * " + command,
			CronJob: &capabilities.CronJobItem{Schedule: "*/5 * * * *", Command: command, Site: "site:example.com"}}
	}
	mig := &store.Object[MigrationSpec, MigrationStatus]{Status: MigrationStatus{Inventory: &hooks.ImportInventory{
		Source: capabilities.ArchiveSource{Product: "cwp"},
		Accounts: []hooks.ImportAccount{{
			Account: capabilities.ArchivedAccount{Slug: "demo"},
			Items: []capabilities.ArchiveItem{
				{Key: "site:example.com", Type: capabilities.ItemSite, Title: "example.com", Site: &capabilities.SiteItem{Domain: "example.com", Runtime: "static"}},
				job("cron_job:demo-1", "php cron.php"), job("cron_job:demo-2", "php report.php | mail jo@example.com"),
			},
		}},
	}}}
	leftOut := func() []Warning {
		t.Helper()
		plan, err := computePlan(ctx, e.Store, e.Capabilities, mig)
		if err != nil {
			t.Fatal(err)
		}
		var out []Warning
		for _, w := range plan.Warnings {
			if w.Code == "item_left_out" {
				out = append(out, w)
			}
		}
		return out
	}
	got := leftOut()
	if len(got) != 1 || got[0].Item != "cron_job:demo-2" || got[0].Account != "demo" || got[0].Severity != SeverityWarning ||
		got[0].Params["item"] != "*/5 * * * * php report.php | mail jo@example.com" || got[0].Params["reason"] != "scheduled jobs run without a shell" ||
		got[0].Message != "*/5 * * * * php report.php | mail jo@example.com doesn't come over: scheduled jobs run without a shell" {
		t.Errorf("the plan's warnings of what stays behind = %+v", got)
	}
	mig.Spec.Selection.Skip = []string{"cron_job:demo-2"}
	if got := leftOut(); len(got) != 0 {
		t.Errorf("a job the selection leaves behind = %+v", got)
	}
}
