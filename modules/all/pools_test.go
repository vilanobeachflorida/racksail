package all

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/containers"
	"github.com/vilanobeachflorida/racksail/modules/network"
	"github.com/vilanobeachflorida/racksail/modules/shares"
	"github.com/vilanobeachflorida/racksail/modules/storage"
)

// A pool taken in from another server is read-only until a person makes it
// writable, which they do with its shares open on a computer and its apps
// running. Those are interrupted for a moment, and write to it after.
func TestAPoolBecomesWritableWhileItIsUsed(t *testing.T) {
	ctx := context.Background()
	e := modulestest.New(t, modulestest.Options{Capabilities: map[string][]capabilities.Provision{
		capabilities.Core: {capabilities.Edge.Provide(capabilitiestest.NewEdge())},
	}},
		modulestest.StandIn("dns", capabilities.DNS.Provide(capabilitiestest.NewDNS("example.com"))),
		modulestest.StandIn("backups"), modulestest.StandIn("databases"),
		network.New(), storage.New(), shares.New(), containers.New())
	for _, id := range []string{"storage", "shares", "containers"} {
		e.TurnOn(t, id)
	}
	b := e.Machine.Backend()

	// The old server's array, with a folder of files on each disk.
	item := capabilities.PoolItem{Name: "array", Type: "parity"}
	for i := 1; i <= 2; i++ {
		serial := fmt.Sprintf("U000%d", i)
		d := system.Disk{Name: "sd" + string(rune('p'+i)), Model: "SIM HDD", Serial: serial, SizeBytes: 8e12, Rotational: true, Transport: "sata"}
		d.Partitions = []system.Partition{{Number: 1, SizeBytes: d.SizeBytes - 32768, FSType: "xfs", UUID: "uuid-" + serial}}
		if err := e.Machine.AddDisk(d); err != nil {
			t.Fatal(err)
		}
		item.Disks = append(item.Disks, capabilities.PoolDisk{Slot: fmt.Sprintf("disk%d", i), Role: "data", Serial: serial, SizeBytes: 8e12, FileSystem: "xfs"})
	}
	theirs := system.Owner{User: "nobody", Group: "users"}
	for _, dir := range []string{"/mnt", "/mnt/racksail", "/mnt/racksail/array", "/mnt/racksail/array/media"} {
		if err := b.Files.Mkdir(ctx, dir, 0o777, theirs); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	alloc, err := capabilities.Storage.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	owner := capabilities.Owner{ID: store.NewID("mig"), Kind: "migration.migration", Scope: store.ServerScope()}
	adopted, err := alloc.Adopt(ctx, e.Store, capabilities.AdoptRequest{Owner: owner, Pool: item, Keep: true})
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Take the array in", Changes: adopted.Changes})

	// Its media share, and an app that mounts it.
	var media store.ID
	for _, p := range capabilities.Archive.All(e.Capabilities) {
		if p.Module != "shares" {
			continue
		}
		plan, err := p.Impl.Import(ctx, e.Store, capabilities.ArchiveImport{
			Scope: store.ServerScope(), Source: capabilities.ArchiveSource{Product: "unraid"},
			Items: []capabilities.ArchiveItem{{Type: capabilities.ItemShare, Key: "share:media", Title: "media",
				Share: &capabilities.ShareItem{Name: "media", Protocols: []string{"smb"}, OpenFiles: true},
				Data:  []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}}}},
			Data: []capabilities.ImportData{{Item: "share:media", Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar,
				Path: "/mnt/racksail/array/media", Unpacked: true, InPlace: true}},
		})
		if err != nil {
			t.Fatal(err)
		}
		e.MustApply(t, changeset.Request{Title: "Import media", Changes: plan.Changes})
		media = plan.IDs["share:media"]
	}
	e.Settle(t)
	app := store.NewID("app")
	e.MustApply(t, changeset.Request{Title: "Plex", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: containers.AppKind.Name(), ID: app, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, containers.AppSpec{Name: "plex", Image: "plexinc/pms-docker:latest", Volumes: []containers.AppVolume{{Type: containers.VolumeShare, Share: media, Path: "/media"}}}),
	}}})
	e.Settle(t)
	docker := system.EngineRef{Runtime: system.RuntimeDocker}
	started := func() string {
		t.Helper()
		info, err := b.Containers.InspectContainer(ctx, docker, "plex")
		if err != nil || !info.Running() {
			t.Fatalf("the app is %+v, %v", info, err)
		}
		return info.StartedAt.String()
	}
	serving := func() bool {
		t.Helper()
		st, err := b.Units.Status(ctx, "smbd.service")
		if err != nil {
			t.Fatal(err)
		}
		return st.Active()
	}
	// writes says whether the app's directory and each of the pool's mounts
	// can be written to.
	writes := func() map[string]bool {
		t.Helper()
		out := map[string]bool{}
		mounts, err := b.Mounts.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range mounts {
			if name, ok := strings.CutPrefix(m.Target, system.DataDisksDir+"/"); ok {
				out[name] = !slices.Contains(m.Options, "ro")
			}
		}
		for pin, src := range e.Machine.Pins() {
			if src != "/mnt/racksail/array/media" {
				t.Fatalf("%s is pinned", src)
			}
			ro, err := b.Pins.Pinned(ctx, system.DataDisksDir, "array/media", pin, true)
			if err != nil {
				t.Fatal(err)
			}
			out["plex"] = !ro
		}
		return out
	}
	all := func(w bool) map[string]bool {
		return map[string]bool{"array": w, "array.disk1": w, "array.disk2": w, "plex": w}
	}
	since := started()
	if got := writes(); !maps.Equal(got, all(false)) || !serving() {
		t.Fatalf("taken in read-only, what can be written to is %v", got)
	}

	makeWritable := func() *changeset.ChangeSet {
		t.Helper()
		cs, err := e.Submit(t, changeset.Request{Title: "Make the array writable", Changes: []changeset.Change{{
			Op: changeset.OpAction, Kind: storage.Pool.Name(), ID: adopted.Pool.ID, Action: "make_writable",
			Input: modulestest.JSON(t, storage.ConfirmInput{Confirm: "array"}), Confirm: "array",
		}}})
		if err != nil {
			t.Fatal(err)
		}
		return cs
	}
	e.Machine.Open("smbd", "smbd.service", "/mnt/racksail/array/media")
	leave := e.Machine.Open("bash", "", "/mnt/racksail/array/media")
	if cs := makeWritable(); cs.State != changeset.StateFailed || !strings.Contains(cs.Error, "bash (") {
		t.Fatalf("with a shell in it, it ended %s: %s", cs.State, cs.Error)
	}
	if got := writes(); !maps.Equal(got, all(false)) || !serving() || started() != since {
		t.Errorf("a shell in the pool had the app restarted, or the pool changed: %v", got)
	}
	// The panel tries again by itself, once the shell is gone.
	leave()
	if err := e.Runner.Reconcile(ctx, adopted.Pool.ID, nil); err != nil {
		t.Fatal(err)
	}
	e.Settle(t)
	if got := writes(); !maps.Equal(got, all(true)) || !serving() || started() == since {
		t.Errorf("after it became writable: %v, the file server runs: %v", got, serving())
	}
	pool, err := storage.Pool.Get(ctx, e.Store, adopted.Pool.ID)
	if err != nil || pool.Spec.ReadOnly || pool.Status.Phase != store.PhaseReady {
		t.Errorf("the pool is %+v %+v, %v", pool.Spec, pool.Status, err)
	}
	// From then on nothing interrupts them.
	since = started()
	if err := e.Runner.Reconcile(ctx, adopted.Pool.ID, nil); err != nil {
		t.Fatal(err)
	}
	if started() != since {
		t.Error("the app restarts each time the pool is looked at")
	}
}
