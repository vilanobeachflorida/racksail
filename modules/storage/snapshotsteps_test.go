package storage

import (
	"context"
	"errors"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The storage module takes the snapshots a volume's owner asks for, as the
// volume's own action takes them, and says which volumes take none.
func TestSnapshotSteps(t *testing.T) {
	ctx := context.Background()
	e, _ := newModule(t)
	pool := createPool(t, PoolSpec{Name: "tank", Type: TypeBtrfs, Default: true, Disks: []PoolDisk{{Serial: "H0001"}, {Serial: "H0002"}}})
	e.MustApply(t, changeset.Request{Title: "Tank", Changes: []changeset.Change{pool}})
	alloc, err := capabilities.Storage.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	snapshotter, ok := alloc.(capabilities.VolumeSnapshotter)
	if !ok {
		t.Fatal("the storage module takes no snapshots for volumes' owners")
	}
	owner := capabilities.Owner{ID: store.NewID("share"), Kind: "shares.share", Scope: store.ServerScope()}
	made, err := alloc.Allocate(ctx, e.Store, capabilities.VolumeRequest{Owner: owner, Name: "data", Purpose: capabilities.VolumeShare})
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Volume", Changes: made.Changes})
	vols, err := alloc.Volumes(ctx, e.Store, owner.ID)
	if err != nil || len(vols) != 1 || vols[0].Snapshots != "btrfs" || vols[0].Dataset != "" {
		t.Fatalf("the volume = %+v, %v", vols, err)
	}

	steps, err := snapshotter.SnapshotSteps(ctx, e.Store, capabilities.VolumeSnapshotRequest{Owner: owner.ID, Name: "data", Take: "first"})
	if err != nil || len(steps) != 1 || steps[0].Op != agent.VolumeSnapshot.Name() {
		t.Fatalf("taking = %+v, %v", steps, err)
	}
	if _, err := agent.Execute(ctx, e.Agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	snap := snapshotDir("tank", vols[0].ID) + "/first"
	if _, err := e.Machine.Backend().Files.Stat(ctx, snap); err != nil {
		t.Fatalf("the snapshot: %v", err)
	}
	steps, err = snapshotter.SnapshotSteps(ctx, e.Store, capabilities.VolumeSnapshotRequest{Owner: owner.ID, Name: "data", Delete: []string{"first", "gone"}})
	if err != nil || len(steps) != 2 {
		t.Fatalf("deleting = %+v, %v", steps, err)
	}
	if _, err := agent.Execute(ctx, e.Agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Machine.Backend().Files.Stat(ctx, snap); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("the deleted snapshot: %v", err)
	}

	// A volume made from a directory in place takes none, nor does a
	// volume asked for by a name it doesn't have.
	dir := "/mnt/racksail/tank/Photos"
	if err := e.Machine.Backend().Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	other := capabilities.Owner{ID: store.NewID("share"), Kind: "shares.share", Scope: store.ServerScope()}
	inPlace, err := alloc.Allocate(ctx, e.Store, capabilities.VolumeRequest{Owner: other, Name: "data", Purpose: capabilities.VolumeShare, Existing: dir})
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "In place", Changes: inPlace.Changes})
	if vols, _ := alloc.Volumes(ctx, e.Store, other.ID); len(vols) != 1 || vols[0].Snapshots != "" {
		t.Errorf("a volume in place = %+v", vols)
	}
	if _, err := snapshotter.SnapshotSteps(ctx, e.Store, capabilities.VolumeSnapshotRequest{Owner: other.ID, Name: "data", Take: "first"}); !ErrNoSnapshots.Is(err) {
		t.Errorf("a snapshot of a volume in place: %v", err)
	}
	for _, req := range []capabilities.VolumeSnapshotRequest{
		{Owner: owner.ID, Name: "config", Take: "first"},
		{Owner: owner.ID, Name: "data", Take: "../first"},
		{Owner: owner.ID, Name: "data"},
	} {
		if _, err := snapshotter.SnapshotSteps(ctx, e.Store, req); err == nil {
			t.Errorf("%+v was taken", req)
		}
	}
}
