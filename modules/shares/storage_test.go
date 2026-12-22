package shares

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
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
		Confirm: "tank",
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
	if err != nil || len(snaps) != 1 || !strings.HasPrefix(path.Base(snaps[0].Path), "GMT-") {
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

// A share's volume goes with the share, never from under it: deleting it
// alone would take the files the share still serves.
func TestShareVolumeGoesWithTheShare(t *testing.T) {
	ctx := context.Background()
	e, _ := withStorage(t)
	docs := store.NewID("share")
	e.MustApply(t, changeset.Request{Title: "Share Docs", Changes: []changeset.Change{
		create(t, Share.Name(), docs, store.ServerScope(), ShareSpec{Name: "Docs", Protocols: Protocols{SMB: true}}, nil),
	}})
	alloc, err := capabilities.Storage.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	vols, err := alloc.Volumes(ctx, e.Store, docs)
	if err != nil || len(vols) != 1 {
		t.Fatalf("the share's volumes: %+v, %v", vols, err)
	}
	volume := changeset.Change{Op: changeset.OpDelete, Kind: storagemod.Volume.Name(), ID: vols[0].ID}
	_, err = e.Submit(t, changeset.Request{Title: "Delete the volume", Changes: []changeset.Change{volume}})
	if !storagemod.ErrVolumeOwned.Is(err) || !strings.Contains(err.Error(), "keeps the data of the share Docs") {
		t.Fatalf("deleting the volume of a share: %v", err)
	}
	files := e.Machine.Backend().Files
	if _, err := files.Stat(ctx, vols[0].Path); err != nil {
		t.Fatalf("the share's files went: %v", err)
	}
	// With the share in the same change, it goes, whichever comes first.
	e.MustApply(t, changeset.Request{Title: "Delete Docs", Changes: []changeset.Change{volume, remove(Share.Name(), docs)}})
	if _, err := files.Stat(ctx, vols[0].Path); err == nil {
		t.Error("the volume of the share deleted is still there")
	}
	if left, err := alloc.Volumes(ctx, e.Store, docs); err != nil || len(left) != 0 {
		t.Errorf("the share's volumes: %+v, %v", left, err)
	}
}

// withZFS is a server with the storage module linked in and a ZFS pool
// called deep, ZFS allowed and its module loaded as an admin would have
// it.
func withZFS(t *testing.T) (*modulestest.Env, *Module) {
	t.Helper()
	ctx := context.Background()
	edge := capabilitiestest.NewEdge()
	edge.Hostname = "nas.example.com"
	m := New()
	e := modulestest.New(t, modulestest.Options{Capabilities: map[string][]capabilities.Provision{
		capabilities.Core: {capabilities.Edge.Provide(edge)},
	}}, newNetwork(), storagemod.New(), m)
	e.TurnOn(t, "storage")
	e.TurnOn(t, "shares")
	id, _ := e.Manager.Resource("storage")
	mod, err := modules.Kind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	spec := mod.Spec
	spec.OptIn = append(spec.OptIn, "zfs")
	e.MustApply(t, changeset.Request{Title: "Allow ZFS", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: modules.Kind.Name(), ID: id, Spec: modulestest.JSON(t, spec)}}})
	// ZFS is installed as the storage module installs it, and its key
	// enrolled, which Secure Boot asks for before the module loads.
	steps := []agent.Step{
		agent.EnsureZFSSource.Step(agent.Empty{}),
		agent.InstallKernelHeaders.Step(agent.Empty{}),
		agent.InstallPackages.Step(agent.InstallPackagesInput{Packages: []system.PackageRequest{{Name: "zfs-dkms"}, {Name: "zfsutils-linux"}}}),
	}
	if _, err := agent.Execute(ctx, e.Agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	b := e.Machine.Backend()
	if err := b.ZFS.EnrollKey(ctx, "one-time password"); err != nil {
		t.Fatal(err)
	}
	e.Machine.Reboot()
	e.MustApply(t, changeset.Request{Title: "Pool", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: storagemod.Pool.Name(), ID: store.NewID("pool"), Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, storagemod.PoolSpec{Name: "deep", Type: storagemod.TypeZFS, Layout: "mirror", Default: true,
			Disks: []storagemod.PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}}),
		Confirm: "deep",
	}}})
	return e, m
}

// A share on a ZFS pool is a dataset of its own: the storage module takes
// and prunes its snapshots, which Samba finds in the dataset's .zfs
// directory for Windows' previous versions, and its NFS clients need no
// subtree check.
func TestZFSWithTheStorageModule(t *testing.T) {
	ctx := context.Background()
	e, m := withZFS(t)
	photos := store.NewID("share")
	spec := ShareSpec{Name: "Photos", QuotaBytes: 10 << 30, Protocols: Protocols{SMB: true, NFS: true}, Guest: GuestRead,
		Snapshots: Snapshots{Enabled: true, Schedule: ScheduleHourly, Keep: 2},
		NFS:       NFSSettings{Clients: []NFSClient{{Network: "192.168.1.0/24"}}}}
	e.MustApply(t, changeset.Request{Title: "Share Photos", Changes: []changeset.Change{create(t, Share.Name(), photos, store.ServerScope(), spec, nil)}})
	reconcile := func() {
		t.Helper()
		if err := e.Runner.Reconcile(ctx, photos, nil); err != nil {
			t.Fatal(err)
		}
		e.Settle(t)
	}
	reconcile()
	s, err := Share.Get(ctx, e.Store, photos)
	if err != nil {
		t.Fatal(err)
	}
	dir, dataset := "/mnt/racksail/deep/shares/"+string(photos)+"/data", "deep/shares/"+string(photos)+"/data"
	if s.Status.Phase != store.PhaseReady || s.Status.Path != dir || s.Status.SnapshotsBy != "zfs" || s.Status.Dataset != dataset || s.Status.Pool == "" {
		t.Fatalf("the share is %+v", s.Status)
	}
	files := e.Machine.Backend().Files
	conf, err := files.ReadFile(ctx, sambaConfFile, 0)
	if err != nil || !strings.Contains(string(conf), "shadow:snapdir = "+dir+"/.zfs/snapshot\n") {
		t.Fatalf("smb.conf doesn't find the dataset's snapshots: %v\n%s", err, conf)
	}
	if exp, _ := files.ReadFile(ctx, exportFile(photos), 0); !strings.Contains(string(exp), ",no_subtree_check,") {
		t.Errorf("a dataset of its own is exported as %s", exp)
	}

	// A snapshot now, then the schedule's, the oldest pruned past two.
	cs := e.MustApply(t, changeset.Request{Title: "Snapshot", Changes: []changeset.Change{action(Share.Name(), photos, actionSnapshot, nil)}})
	e.Settle(t)
	var out SnapshotOutput
	if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil || !strings.HasPrefix(out.Name, "GMT-") {
		t.Fatalf("the snapshot's output: %s (%v)", cs.Changes[0].Output, err)
	}
	now := time.Now().UTC()
	for _, at := range []time.Duration{time.Hour, 2 * time.Hour} {
		if err := m.housekeepOnce(ctx, now.Add(at)); err != nil {
			t.Fatal(err)
		}
	}
	snaps, err := e.Machine.Backend().ZFS.Snapshots(ctx, dataset)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, sn := range snaps {
		names = append(names, sn.Name)
	}
	want := []string{snapshotName(now.Add(time.Hour)), snapshotName(now.Add(2 * time.Hour))}
	if !slices.Equal(names, want) {
		t.Errorf("the dataset's snapshots = %v, want %v", names, want)
	}
	if s, _ = Share.Get(ctx, e.Store, photos); len(s.Status.Snapshots) != 2 || s.Status.Snapshots[0].Name != want[1] || s.Status.SnapshotError != "" {
		t.Errorf("the share's snapshots = %+v, %q", s.Status.Snapshots, s.Status.SnapshotError)
	}

	// Turned off, the snapshots stay until the storage module removes
	// them, as asked.
	spec.Snapshots.Enabled = false
	e.MustApply(t, changeset.Request{Title: "No snapshots", Changes: []changeset.Change{change(t, Share.Name(), photos, spec, nil)}})
	e.Settle(t)
	if snaps, err := e.Machine.Backend().ZFS.Snapshots(ctx, dataset); err != nil || len(snaps) != 2 {
		t.Fatalf("turning snapshots off left %+v, %v", snaps, err)
	}
	e.MustApply(t, changeset.Request{Title: "Remove the snapshots", Changes: []changeset.Change{action(Share.Name(), photos, actionDeleteSnapshots, nil)}})
	e.Settle(t)
	if snaps, err := e.Machine.Backend().ZFS.Snapshots(ctx, dataset); err != nil || len(snaps) != 0 {
		t.Errorf("after removing the snapshots the dataset has %+v, %v", snaps, err)
	}
	if s, _ = Share.Get(ctx, e.Store, photos); len(s.Status.Snapshots) != 0 {
		t.Errorf("the share's snapshots = %+v", s.Status.Snapshots)
	}

	e.MustApply(t, changeset.Request{Title: "Delete Photos", Changes: []changeset.Change{remove(Share.Name(), photos)}})
	e.Settle(t)
	if _, err := e.Machine.Backend().ZFS.Snapshots(ctx, dataset); err == nil {
		t.Error("the share's dataset is still there")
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

// An open share taken in place, as an Unraid server's are, keeps its files
// and its folder as they came, whatever is changed about it later, so the
// apps that came along still reach them.
func TestOpenInPlaceWithTheStorageModule(t *testing.T) {
	ctx := context.Background()
	e, m := withStorage(t)
	dir := "/mnt/racksail/tank/media"
	files := e.Machine.Backend().Files
	theirs := system.Owner{User: "nobody", Group: "users"}
	if err := files.Mkdir(ctx, dir, 0o775, theirs); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, dir+"/film.mkv", []byte("frames"), 0o644, theirs); err != nil {
		t.Fatal(err)
	}
	req := capabilities.ArchiveImport{
		Scope: store.ServerScope(), Source: capabilities.ArchiveSource{Product: "unraid"},
		Items: []capabilities.ArchiveItem{{Type: capabilities.ItemShare, Key: shareKey("media"), Title: "media",
			Share: &capabilities.ShareItem{Name: "media", Protocols: []string{"smb"}, OpenFiles: true},
			Data:  []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}},
		}},
		Data: []capabilities.ImportData{{Item: shareKey("media"), Name: "files", Type: capabilities.ContentFiles,
			Format: capabilities.FormatTar, Path: dir, Unpacked: true, InPlace: true}},
	}
	plan, err := (&archive{m: m}).Import(ctx, e.Store, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 2 || len(plan.Steps) != 0 {
		t.Fatalf("the import = %+v", plan)
	}
	e.MustApply(t, changeset.Request{Title: "Import media", Changes: plan.Changes})
	e.Settle(t)
	id := plan.IDs[shareKey("media")]
	s, err := Share.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if s.Status.Phase != store.PhaseReady || s.Status.Path != dir || !s.Spec.OpenFiles {
		t.Fatalf("the share is %+v %+v", s.Spec, s.Status)
	}
	s.Spec.Description = "Films"
	raw, err := json.Marshal(s.Spec)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Describe media", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Share.Name(), ID: id, Spec: raw}}})
	vols, err := m.storage()
	if err != nil {
		t.Fatal(err)
	}
	list, err := vols.Volumes(ctx, e.Store, id)
	if err != nil || len(list) != 1 {
		t.Fatalf("the share's volumes: %+v, %v", list, err)
	}
	for _, r := range []store.ID{id, list[0].ID} {
		if err := e.Runner.Reconcile(ctx, r, nil); err != nil {
			t.Fatal(err)
		}
	}
	e.Settle(t)
	for p, want := range map[string]string{dir: "-rwxrwxr-x", dir + "/film.mkv": "-rw-r--r--"} {
		info, err := files.Stat(ctx, p)
		if err != nil || info.Owner != theirs.User || info.Group != theirs.Group || info.Perm().String() != want {
			t.Errorf("%s is %s:%s %s, want %s:%s %s: %v", p, info.Owner, info.Group, info.Perm(), theirs.User, theirs.Group, want, err)
		}
	}
	// Copies are given to the same group, for everyone on the server.
	staged := "/var/lib/racksail/migrations/media"
	if err := files.Mkdir(ctx, "/var/lib/racksail/migrations", 0o750, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{staged, staged + "/shows"} {
		if err := files.Mkdir(ctx, d, 0o700, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := files.WriteFile(ctx, staged+"/shows/one.mkv", []byte("one"), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if _, err := ImportShareFiles.Call(ctx, e.Agent, ImportShareInput{Path: dir, From: staged, Unpacked: true, Open: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{dir + "/shows": "-rwxrwxrwx", dir + "/shows/one.mkv": "-rw-rw-rw-"} {
		info, err := files.Stat(ctx, p)
		if err != nil || info.Group != openGroup || info.Perm().String() != want {
			t.Errorf("the copied %s is %s:%s %s, want the group %s and %s: %v", p, info.Owner, info.Group, info.Perm(), openGroup, want, err)
		}
	}
}

// A folder at the top of disks taken in from an old server is shared where
// it is: read-only for as long as its pool is, its files left as they came
// when the pool is made writable, and left where they are when the share
// goes.
func TestFolderInPlaceWithTheStorageModule(t *testing.T) {
	ctx := context.Background()
	e, _ := withStorage(t)
	files := e.Machine.Backend().Files
	// An Unraid array: two data disks formatted with XFS and its parity
	// disk.
	data := func(name, serial string) system.Disk {
		d := system.Disk{Name: name, Model: "SIM HDD", Serial: serial, SizeBytes: 8e12, Rotational: true, Transport: "sata"}
		d.Partitions = []system.Partition{{Number: 1, SizeBytes: d.SizeBytes - 32768, FSType: "xfs", UUID: "uuid-" + serial}}
		return d
	}
	parity := system.Disk{Name: "sdf", Model: "SIM HDD", Serial: "U0003", SizeBytes: 8e12, Rotational: true, Transport: "sata",
		Partitions: []system.Partition{{Number: 1, SizeBytes: 8e12 - 32768}}}
	for _, d := range []system.Disk{data("sdd", "U0001"), data("sde", "U0002"), parity} {
		if err := e.Machine.AddDisk(d); err != nil {
			t.Fatal(err)
		}
	}
	// The simulator keeps files by their path, so the old server's are put
	// where the pool's merged view of its disks shows them.
	dir := "/mnt/racksail/array/Movies"
	theirs := system.Owner{User: "nobody", Group: "users"}
	for _, d := range []string{"/mnt/racksail/array", dir} {
		if err := files.Mkdir(ctx, d, 0o775, theirs); err != nil {
			t.Fatal(err)
		}
	}
	if err := files.WriteFile(ctx, dir+"/film.mkv", []byte("frames"), 0o644, theirs); err != nil {
		t.Fatal(err)
	}
	alloc, err := capabilities.Storage.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := alloc.Adopt(ctx, e.Store, capabilities.AdoptRequest{
		Owner: capabilities.Owner{ID: store.NewID("mig"), Kind: "migration.migration", Scope: store.ServerScope()}, Keep: true,
		Pool: capabilities.PoolItem{Name: "array", Type: "parity", Disks: []capabilities.PoolDisk{
			{Slot: "parity", Role: "parity", Serial: "U0003", SizeBytes: 8e12},
			{Slot: "disk1", Role: "data", Serial: "U0001", SizeBytes: 8e12, FileSystem: "xfs"},
			{Slot: "disk2", Role: "data", Serial: "U0002", SizeBytes: 8e12, FileSystem: "xfs"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Take the array in", Changes: plan.Changes})
	pool := plan.Pool.ID
	reconcile := func(ids ...store.ID) {
		t.Helper()
		for _, id := range ids {
			if err := e.Runner.Reconcile(ctx, id, nil); err != nil {
				t.Fatal(err)
			}
		}
		e.Settle(t)
	}
	reconcile(pool)
	unchanged := func(when string) {
		t.Helper()
		for p, want := range map[string]string{dir: "-rwxrwxr-x", dir + "/film.mkv": "-rw-r--r--"} {
			info, err := files.Stat(ctx, p)
			if err != nil || info.Owner != theirs.User || info.Group != theirs.Group || info.Perm().String() != want {
				t.Errorf("%s, %s is %s:%s %s, want %s:%s %s: %v", when, p, info.Owner, info.Group, info.Perm(), theirs.User, theirs.Group, want, err)
			}
		}
	}

	movies := store.NewID("share")
	spec := ShareSpec{Name: "Movies", Pool: pool, Existing: dir, OpenFiles: true, ReadOnly: true, Protocols: Protocols{SMB: true}, Guest: GuestRead}
	writable := spec
	writable.ReadOnly = false
	if _, err := e.Submit(t, changeset.Request{Title: "Share Movies", Changes: []changeset.Change{
		create(t, Share.Name(), movies, store.ServerScope(), writable, nil),
	}}); !hasField(err, ErrStaysReadOnly) {
		t.Fatalf("a writable share of a read-only pool: %v", err)
	}
	cs := e.MustApply(t, changeset.Request{Title: "Share Movies", Changes: []changeset.Change{create(t, Share.Name(), movies, store.ServerScope(), spec, nil)}})
	// The share's change comes first, and the volume the storage module
	// makes of the folder after it, which the pool takes while read-only.
	share, volume := -1, -1
	for i, c := range cs.Changes {
		switch c.Kind {
		case Share.Name():
			share = i
		case storagemod.Volume.Name():
			volume = i
			var v storagemod.VolumeSpec
			if err := json.Unmarshal(c.After, &v); err != nil || v.Existing != dir || !v.KeepOwner || v.Pool != pool {
				t.Errorf("the volume's change: %s (%v)", c.After, err)
			}
		}
	}
	if share != 0 || volume <= share {
		t.Fatalf("the change set's changes are in the order %+v", cs.Changes)
	}
	vols, err := alloc.Volumes(ctx, e.Store, movies)
	if err != nil || len(vols) != 1 || vols[0].Path != dir || vols[0].Snapshots != "" {
		t.Fatalf("the share's volume: %+v, %v", vols, err)
	}
	reconcile(vols[0].ID, movies)
	s, err := Share.Get(ctx, e.Store, movies)
	if err != nil {
		t.Fatal(err)
	}
	if s.Status.Phase != store.PhaseReady || s.Status.Path != dir {
		t.Fatalf("the share is %+v", s.Status)
	}
	served := func() map[string]string {
		t.Helper()
		conf, err := files.ReadFile(ctx, sambaConfFile, 0)
		if err != nil {
			t.Fatal(err)
		}
		return sambaSettings(string(conf), "Movies")
	}
	if got := served(); got["path"] != dir || got["read only"] != "yes" {
		t.Errorf("smb.conf serves %+v", got)
	}
	unchanged("shared")

	// Made writable, the pool leaves the folder as it is, and the share
	// stays read-only until someone turns that off.
	e.MustApply(t, changeset.Request{Title: "Writable", Changes: []changeset.Change{
		action(storagemod.Pool.Name(), pool, "make_writable", storagemod.ConfirmInput{Confirm: "array"}),
	}})
	reconcile(pool, vols[0].ID, movies)
	if p, err := storagemod.Pool.Get(ctx, e.Store, pool); err != nil || p.Spec.ReadOnly {
		t.Fatalf("the pool made writable: %+v, %v", p, err)
	}
	unchanged("made writable")
	if s, _ = Share.Get(ctx, e.Store, movies); !s.Spec.ReadOnly || served()["read only"] != "yes" {
		t.Errorf("the share of a pool made writable: %+v", s.Spec)
	}
	spec.ReadOnly, spec.Guest = false, GuestWrite
	e.MustApply(t, changeset.Request{Title: "Write to Movies", Changes: []changeset.Change{change(t, Share.Name(), movies, spec, nil)}})
	reconcile(movies)
	if got := served(); got["read only"] != "no" {
		t.Errorf("smb.conf serves the writable share as %+v", got)
	}
	unchanged("writable")

	// Deleted, the share leaves its folder and the files in it.
	e.MustApply(t, changeset.Request{Title: "Delete Movies", Changes: []changeset.Change{remove(Share.Name(), movies)}})
	e.Settle(t)
	unchanged("deleted")
	if left, err := alloc.Volumes(ctx, e.Store, movies); err != nil || len(left) != 0 {
		t.Errorf("the share's volumes: %+v, %v", left, err)
	}
}
