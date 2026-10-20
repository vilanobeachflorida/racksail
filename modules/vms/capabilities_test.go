package vms

import (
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
// resource, and an import says how it comes back rather than leave it out
// unsaid.
func TestArchiveContainer(t *testing.T) {
	te := newEnv(t, modulestest.Options{})
	obj := te.create(t, MachineSpec{
		Name: "box", Type: TypeContainer, OS: "linux", Source: Source{Type: "image", Image: "debian/13/cloud"},
		CPUs: 1, MemoryMB: 512, Disks: []Disk{{Name: "root", SizeGB: 8}}, State: StateRunning,
	})
	r := te.resource(t, obj.ID)
	dir := system.VirtDir + "/archives/box"
	arch := accountArchive{m: te.mod}
	exp, err := arch.Export(ctx, te.Store, r, dir)
	if err != nil {
		t.Fatal(err)
	}
	te.run(t, exp.Steps)
	if len(exp.Items) != 0 || len(exp.Contents) != 1 || exp.Contents[0].Resource != obj.ID {
		t.Fatalf("export = %+v", exp)
	}
	if _, err := te.Machine.Backend().Files.Stat(ctx, path.Join(dir, exp.Contents[0].Path)); err != nil {
		t.Fatalf("the backup: %v", err)
	}
	c := exp.Contents[0]
	plan, err := arch.Import(ctx, te.Store, capabilities.ArchiveImport{
		Scope: store.ServerScope(), Source: capabilities.ArchiveSource{Product: capabilities.ProductRacksail},
		Resources: map[store.ID]capabilities.ArchivedResource{obj.ID: {Kind: Machine.Name(), ID: obj.ID, Spec: r.Spec}},
		Data:      []capabilities.ImportData{{Resource: c.Resource, Type: c.Type, Format: c.Format, Path: path.Join(dir, c.Path)}},
	})
	if err != nil || len(plan.Changes) != 0 || len(plan.Skipped) != 1 || plan.Skipped[0].Key != machineKey("box") || !strings.Contains(plan.Skipped[0].Reason, "box.tar.gz") {
		t.Errorf("plan = %+v, %v", plan, err)
	}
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
