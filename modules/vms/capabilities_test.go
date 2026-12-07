package vms

import (
	"encoding/json"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

func (te *testEnv) resource(t *testing.T, id store.ID) *store.Resource {
	t.Helper()
	r, err := te.Store.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (te *testEnv) run(t *testing.T, steps []agent.Step) {
	t.Helper()
	if _, err := agent.Execute(ctx, te.Agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
}

// A virtual machine goes into a portable archive as a vm item with its
// disks as raw images, read from a snapshot while it keeps running, and an
// archive's vm item becomes a stopped machine with them, under a name
// that isn't taken.
func TestArchive(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	s := debian("archived")
	s.Disks = append(s.Disks, Disk{Name: "data", SizeGB: 5, Bus: "virtio-blk"})
	obj := te.create(t, s)
	r := te.resource(t, obj.ID)
	dir := system.VirtDir + "/archives/test"
	arch := accountArchive{m: te.mod}
	exp, err := arch.Export(ctx, te.Store, r, dir)
	if err != nil {
		t.Fatal(err)
	}
	te.run(t, exp.Steps)
	if len(exp.Items) != 1 || exp.Items[0].VM == nil || len(exp.Items[0].VM.Disks) != 2 || exp.Items[0].VM.Disks[1].Bus != "virtio" || !exp.Items[0].VM.SecureBoot {
		t.Fatalf("items = %+v", exp.Items)
	}
	for _, c := range exp.Contents {
		if _, err := te.Machine.Backend().Files.Stat(ctx, path.Join(dir, c.Path)); err != nil {
			t.Errorf("content %s: %v", c.Path, err)
		}
	}
	if in := instance(t, te.Machine, "archived"); in.State != system.StateRunning {
		t.Errorf("after the export the machine is %s", in.State)
	}

	req := capabilities.ArchiveImport{
		Scope: store.ServerScope(), Source: capabilities.ArchiveSource{Product: capabilities.ProductRacksail}, Items: exp.Items,
		Resources: map[store.ID]capabilities.ArchivedResource{obj.ID: {Kind: Machine.Name(), ID: obj.ID, Spec: r.Spec}},
	}
	for _, c := range exp.Contents {
		req.Data = append(req.Data, capabilities.ImportData{Item: c.Item, Name: c.Name, Resource: c.Resource, Type: c.Type, Format: c.Format, Path: path.Join(dir, c.Path)})
	}
	plan, err := arch.Import(ctx, te.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 1 || len(plan.Steps) != 2 || len(plan.Skipped) != 0 {
		t.Fatalf("plan = %+v", plan)
	}
	te.MustApply(t, changeset.Request{Changes: plan.Changes})
	te.run(t, plan.Steps)
	got := te.machine(t, plan.IDs[exp.Items[0].Key])
	if got.Spec.Name != "archived-2" || got.Spec.State != StateStopped || got.Spec.Source.Type != "empty" || len(got.Spec.Disks) != 2 || got.Spec.CPUs != s.CPUs {
		t.Errorf("imported = %+v", got.Spec)
	}

	// An item whose disk the archive doesn't hold is skipped.
	req.Data = req.Data[:1]
	plan, err = arch.Import(ctx, te.Store, req)
	if err != nil || len(plan.Changes) != 0 || len(plan.Skipped) != 1 {
		t.Errorf("an item without its disk: %+v %v", plan, err)
	}
}

// A system container goes into an archive as its backup, with its
// resource, and an archive's container becomes a stopped container made
// from that backup once the import has put it in place.
func TestArchiveContainer(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	obj := te.create(t, MachineSpec{
		Name: "box", Type: TypeContainer, OS: "linux", Source: Source{Type: "image", Image: "debian/13/cloud"},
		CPUs: 1, MemoryMB: 512, Disks: []Disk{{Name: "root", SizeGB: 8}}, State: StateRunning, Nesting: true,
	})
	r := te.resource(t, obj.ID)
	dir := system.VirtDir + "/archives/box"
	arch := accountArchive{m: te.mod}
	exp, err := arch.Export(ctx, te.Store, r, dir)
	if err != nil {
		t.Fatal(err)
	}
	te.run(t, exp.Steps)
	// It is an item of its own, with its backup as its data.
	if len(exp.Items) != 1 || exp.Items[0].Key != machineKey("box") || exp.Items[0].VM == nil || !exp.Items[0].VM.Container ||
		len(exp.Contents) != 1 || exp.Contents[0].Item != machineKey("box") || exp.Contents[0].Name != capabilities.VMContainerBackup {
		t.Fatalf("export = %+v", exp)
	}
	if err := exp.Items[0].Validate(); err != nil {
		t.Errorf("the item: %v", err)
	}
	c := exp.Contents[0]
	acct := te.Account(t)
	data := []capabilities.ImportData{{Item: c.Item, Name: c.Name, Resource: c.Resource, Type: c.Type, Format: c.Format, Path: path.Join(dir, c.Path)}}
	// From another source, which doesn't say what its disks are, it is
	// skipped.
	foreign, err := arch.Import(ctx, te.Store, capabilities.ArchiveImport{Scope: acct, Items: exp.Items, Data: data})
	if err != nil || len(foreign.Changes) != 0 || len(foreign.Skipped) != 1 || foreign.Skipped[0].Key != machineKey("box") {
		t.Fatalf("from elsewhere = %+v, %v", foreign, err)
	}
	plan, err := arch.Import(ctx, te.Store, capabilities.ArchiveImport{
		Scope: acct, Source: capabilities.ArchiveSource{Product: capabilities.ProductRacksail}, Items: exp.Items,
		Resources: map[store.ID]capabilities.ArchivedResource{obj.ID: {Kind: Machine.Name(), ID: obj.ID, Spec: r.Spec}},
		Data:      data,
	})
	if err != nil || len(plan.Changes) != 1 || len(plan.Skipped) != 0 {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	te.MustApply(t, changeset.Request{Changes: plan.Changes})
	// The name is the account's own, beside the server's box.
	id := plan.IDs[machineKey("box")]
	if got := te.machine(t, id); got.Status.Phase != store.PhasePending || got.Status.Imported {
		t.Errorf("before its backup is in place = %+v", got.Status)
	}
	te.run(t, plan.Steps)
	te.resync(t, id)
	got := te.machine(t, id)
	if got.Status.Phase != store.PhaseReady || !got.Status.Imported || got.Spec.State != StateStopped || got.Scope != acct || !importAllowed(got.Spec.Source.Backup, acct) {
		t.Errorf("imported = %+v %+v", got.Spec, got.Status)
	}
	in := instance(t, te.Machine, instanceName(acct, "box"))
	if in.Type != system.InstanceContainer || in.Owner != string(id) || in.Config["security.nesting"] != "true" || in.State != system.StateStopped {
		t.Errorf("instance = %+v", in)
	}
}

// A machine another server had on the local network comes over behind NAT,
// with a note, while this server has no interface to bridge, rather than
// keep the import from being made, and stays on the local network once
// one can be bridged; an account's machine comes with NAT cards alone,
// which is all it may have.
func TestImportBehindNAT(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	te.bridges.NoUplink = true
	arch := accountArchive{m: te.mod}
	items := []capabilities.ArchiveItem{{Key: "vm:tower", Type: capabilities.ItemVM, Title: "Tower", VM: &capabilities.VMItem{
		Name: "tower", CPUs: 1, MemoryMB: 1024, Firmware: "uefi", Networks: []string{"lan", "isolated", "nat"},
	}}}
	modes := func(raw json.RawMessage) []string {
		t.Helper()
		var s MachineSpec
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, n := range s.Networks {
			out = append(out, n.Name+" "+n.Mode)
		}
		return out
	}

	plan, err := arch.Import(ctx, te.Store, capabilities.ArchiveImport{Scope: store.ServerScope(), Items: items})
	if err != nil || len(plan.Changes) != 1 || len(plan.Skipped) != 0 {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	if got := modes(plan.Changes[0].Spec); !slices.Equal(got, []string{"eth0 nat", "eth1 isolated", "eth2 nat"}) {
		t.Errorf("the cards = %v", got)
	}
	if len(plan.Notes) != 1 || plan.Notes[0].Key != "vm:tower" || plan.Notes[0].Code != "vm_lan_nat" ||
		!maps.Equal(plan.Notes[0].Params, map[string]string{"machine": "tower", "cards": "eth0"}) || !strings.Contains(plan.Notes[0].Message, "network settings") {
		t.Errorf("notes = %+v", plan.Notes)
	}
	te.MustApply(t, changeset.Request{Changes: plan.Changes})
	if got := te.machine(t, plan.IDs["vm:tower"]); got.Spec.Networks[0].Mode != "nat" {
		t.Errorf("imported = %+v", got.Spec)
	}

	te.bridges.NoUplink = false
	plan, err = arch.Import(ctx, te.Store, capabilities.ArchiveImport{Scope: store.ServerScope(), Items: items})
	if err != nil || len(plan.Changes) != 1 || len(plan.Notes) != 0 || !slices.Equal(modes(plan.Changes[0].Spec), []string{"eth0 lan", "eth1 isolated", "eth2 nat"}) {
		t.Errorf("with an interface to bridge = %+v, %v", plan, err)
	}

	acct := te.Account(t)
	plan, err = arch.Import(ctx, te.Store, capabilities.ArchiveImport{Scope: acct, Items: items})
	if err != nil || len(plan.Changes) != 1 || !slices.Equal(modes(plan.Changes[0].Spec), []string{"eth0 nat", "eth1 nat", "eth2 nat"}) {
		t.Fatalf("an account's = %+v, %v", plan, err)
	}
	if len(plan.Notes) != 1 || plan.Notes[0].Code != "vm_account_nat" || plan.Notes[0].Params["cards"] != "eth0, eth1" {
		t.Errorf("an account's notes = %+v", plan.Notes)
	}
	te.MustApply(t, changeset.Request{Changes: plan.Changes})
}

// A machine is backed up as Incus writes it, while it runs, and restored
// over what it became; an ISO image is backed up as its file.
func TestBackups(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	obj := te.create(t, debian("kept"))
	r := te.resource(t, obj.ID)
	var machine, iso bool
	for _, b := range te.mod.Backups() {
		switch b.Kind {
		case Machine.Name():
			machine = true
			dir := "/srv/racksail/backups/test"
			dump, err := b.Dump(ctx, r, dir)
			if err != nil {
				t.Fatal(err)
			}
			te.run(t, append([]agent.Step{agent.EnsureDir.Step(agent.EnsureDirInput{Path: dir, Mode: 0o700, Parents: true})}, dump...))
			if _, err := te.Machine.Backend().Files.Stat(ctx, dir+"/kept.tar.gz"); err != nil {
				t.Fatalf("the backup: %v", err)
			}
			if in := instance(t, te.Machine, "kept"); in.State != system.StateRunning {
				t.Errorf("backing up stopped the machine: %s", in.State)
			}
			te.action(t, obj.ID, "stop", StopInput{Force: true})
			restore, err := b.Restore(ctx, r, dir)
			if err != nil {
				t.Fatal(err)
			}
			te.run(t, restore)
			if in := instance(t, te.Machine, "kept"); in.State != system.StateRunning || in.Owner != string(obj.ID) {
				t.Errorf("after the restore = %+v", in)
			}
		case ISO.Name():
			iso = true
			paths, err := b.Paths(ctx, &store.Resource{Meta: store.Meta{ID: "iso_1"}})
			if err != nil || !slices.Equal(paths, []string{isoPath("iso_1")}) {
				t.Errorf("an image's backup = %v %v", paths, err)
			}
		}
	}
	if !machine || !iso {
		t.Error("the module doesn't back up machines and images")
	}
}

// Monitoring watches Incus and every machine, and gets what each uses.
func TestMonitoring(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	mon := monitoringTargets{m: te.mod}
	if targets, err := mon.Targets(ctx, te.Store); err != nil || len(targets) != 0 {
		t.Errorf("targets without machines = %v %v", targets, err)
	}
	obj := te.create(t, debian("watched"))
	targets, err := mon.Targets(ctx, te.Store)
	if err != nil || len(targets) != 2 || targets[0].Units[0] != "incus.service" || targets[1].Resource != obj.ID {
		t.Errorf("targets = %+v %v", targets, err)
	}
	samples, err := mon.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	running := false
	for _, s := range samples {
		if s.Name == "racksail_vms_machine_running" && s.Resource == obj.ID && s.Value == 1 {
			running = true
		}
	}
	if !running {
		t.Errorf("samples = %+v", samples)
	}
}
