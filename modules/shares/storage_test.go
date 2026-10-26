package shares

import (
	"context"
	"path"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	storagemod "github.com/vilanobeachflorida/racksail/modules/storage"
)

// withStorage is a server with the storage module linked in, as it is in
// the product, and a Btrfs pool called tank.
func withStorage(t *testing.T) (*modulestest.Env, *Module) {
	t.Helper()
	edge := capabilitiestest.NewEdge()
	edge.Hostname = "nas.example.com"
	m := New()
	e := modulestest.New(t, modulestest.Options{Capabilities: map[string][]capabilities.Provision{
		capabilities.Core: {capabilities.Edge.Provide(edge)},
	}}, newNetwork(), storagemod.New(), m)
	e.TurnOn(t, "storage")
	e.TurnOn(t, "shares")
	e.MustApply(t, changeset.Request{Title: "Pool", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: storagemod.Pool.Name(), ID: store.NewID("pool"), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, storagemod.PoolSpec{Name: "tank", Type: storagemod.TypeBtrfs, Default: true,
			Disks: []storagemod.PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}}),
	}}})
	return e, m
}

// With the storage module linked in, as it is in the product, a share's
// volume is a Btrfs subvolume of a real pool on the simulated server: made
// for the share's group, served, snapshotted and gone with the share.
func TestWithTheStorageModule(t *testing.T) {
	ctx := context.Background()
	e, _ := withStorage(t)

	docs := store.NewID("share")
	e.MustApply(t, changeset.Request{Title: "Share Docs", Changes: []changeset.Change{
		create(t, Share.Name(), docs, store.ServerScope(), ShareSpec{Name: "Docs", QuotaBytes: 10 << 30, Protocols: Protocols{SMB: true},
			Guest: GuestRead, Snapshots: Snapshots{Enabled: true, Schedule: ScheduleDaily, Keep: 3}}, nil),
	}})
	// The panel's reconcile queue serves the share again once its change
	// set made the volume; tests run no queue, so it is reconciled here.
	if err := e.Runner.Reconcile(ctx, docs, nil); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	s, err := Share.Get(ctx, e.Store, docs)
	if err != nil {
		t.Fatal(err)
	}
	dir := "/mnt/racksail/tank/shares/" + string(docs) + "/data"
	if s.Status.Phase != store.PhaseReady || s.Status.Path != dir || s.Spec.Pool != "" {
		t.Fatalf("the share is %+v", s.Status)
	}
	files := e.Machine.Backend().Files
	info, err := files.Stat(ctx, dir)
	if err != nil || info.Group != sharesGroup || info.Perm() != 0o770 {
		t.Fatalf("the volume's directory: %+v, %v", info, err)
	}
	if q, err := e.Machine.Backend().Btrfs.Quota(ctx, dir); err != nil || q.LimitBytes != 10<<30 {
		t.Errorf("the volume's quota: %+v, %v", q, err)
	}
	conf, err := files.ReadFile(ctx, sambaConfFile, 0)
	if err != nil || !strings.Contains(string(conf), "path = "+dir+"\n") {
		t.Fatalf("smb.conf doesn't serve the volume: %v\n%s", err, conf)
	}

	e.MustApply(t, changeset.Request{Title: "Snapshot", Changes: []changeset.Change{action(Share.Name(), docs, actionSnapshot, nil)}})
	e.Settle(t)
	snaps, err := files.ReadDir(ctx, snapshotDir(dir))
	if err != nil || len(snaps) != 1 || !strings.HasPrefix(path.Base(snaps[0].Path), "@GMT-") {
		t.Fatalf("the snapshots: %+v, %v", snaps, err)
	}

	e.MustApply(t, changeset.Request{Title: "Delete Docs", Changes: []changeset.Change{remove(Share.Name(), docs)}})
	e.Settle(t)
	for _, p := range []string{dir, path.Join(snapshotDir(dir), path.Base(snaps[0].Path))} {
		if _, err := files.Stat(ctx, p); err == nil {
			t.Errorf("%s is still there", p)
		}
	}
	alloc, err := capabilities.Storage.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	if vols, err := alloc.Volumes(ctx, e.Store, docs); err != nil || len(vols) != 0 {
		t.Errorf("the share's volumes: %+v, %v", vols, err)
	}
}

// A share a migration takes in place on a writable pool becomes a volume
// of the folder as it is, made after the share's own reconcile made the
// group its files are given to.
func TestInPlaceWithTheStorageModule(t *testing.T) {
	ctx := context.Background()
	e, m := withStorage(t)
	dir := "/mnt/racksail/tank/Photos"
	files := e.Machine.Backend().Files
	if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, dir+"/cat.jpg", []byte("cat"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	req := capabilities.ArchiveImport{
		Scope: store.ServerScope(), Source: capabilities.ArchiveSource{Product: "unraid"},
		Items: []capabilities.ArchiveItem{{Type: capabilities.ItemShare, Key: shareKey("Photos"), Title: "Photos",
			Share: &capabilities.ShareItem{Name: "Photos", Protocols: []string{"smb"}},
			Data:  []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}},
		}},
		Data: []capabilities.ImportData{{Item: shareKey("Photos"), Name: "files", Type: capabilities.ContentFiles,
			Format: capabilities.FormatTar, Path: dir, Unpacked: true, InPlace: true}},
	}
	plan, err := (&archive{m: m}).Import(ctx, e.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 2 || plan.Changes[0].Kind != Share.Name() || plan.Changes[1].Kind != storagemod.Volume.Name() || len(plan.Steps) != 1 {
		t.Fatalf("the import = %+v", plan)
	}
	e.MustApply(t, changeset.Request{Title: "Import Photos", Changes: plan.Changes})
	if _, err := agent.Execute(ctx, e.Agent, plan.Steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	id := plan.IDs[shareKey("Photos")]
	if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	s, err := Share.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if s.Status.Phase != store.PhaseReady || s.Status.Path != dir || s.Spec.ReadOnly {
		t.Fatalf("the share is %+v %+v", s.Spec, s.Status)
	}
	info, err := files.Stat(ctx, dir+"/cat.jpg")
	if err != nil || info.Group != sharesGroup || info.Perm() != 0o660 {
		t.Errorf("the share's file: %+v, %v", info, err)
	}
}
