package vms

import (
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Removing the module with its data clears what it kept on another server
// of the cluster a machine ran on, as on the panel's own: the module's
// directory with the machines' disks goes there with Incus, and the
// preview says so.
func TestRemovingClearsAnotherServer(t *testing.T) {
	te, _, other, web2 := twoServers(t)
	te.MustApply(t, changeset.Request{Title: "Create far", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Machine.Name(), ID: store.NewID("vm"), Scope: store.ServerScope(), Server: web2.ID, Spec: spec(t, debian("far")),
	}}})
	if in := instance(t, other, "far"); in.State != system.StateRunning {
		t.Fatalf("the machine on web2 is %+v", in)
	}
	if _, err := other.Backend().Files.Stat(ctx, system.DefaultVirtPoolSource); err != nil {
		t.Fatalf("web2 keeps no machines' disks: %v", err)
	}

	req, err := te.Manager.RemoveRequest(ctx, "vms", "vms", false)
	if err != nil {
		t.Fatal(err)
	}
	req.DryRun = true
	preview, err := te.Submit(t, req)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(preview.Effects, func(eff system.Effect) bool {
		return eff.Server == string(web2.ID) && eff.Type == system.EffectFile && eff.Action == "delete" && eff.Target == system.VirtDir
	}) {
		t.Errorf("the preview doesn't clear %s on web2: %+v", system.VirtDir, preview.Effects)
	}

	te.Remove(t, "vms", false)
	if _, err := other.Backend().Files.Stat(ctx, system.VirtDir); err == nil {
		t.Errorf("%s is still on web2", system.VirtDir)
	}
	if installed, _ := other.Backend().Packages.Installed(ctx, "incus"); len(installed) != 0 {
		t.Error("Incus is still installed on web2")
	}
}
