package storage

import (
	"context"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

type volumeReconciler struct{ m *Module }

// volumePlace is where a volume is and how its pool keeps it.
type volumePlace struct {
	pool *store.Object[PoolSpec, PoolStatus]
	path string
	// kind is zfs for a dataset, btrfs for a subvolume and dir for a
	// directory.
	kind    string
	dataset string
}

func placeOf(obj *store.Object[VolumeSpec, VolumeStatus], pool *store.Object[PoolSpec, PoolStatus]) volumePlace {
	p := volumePlace{pool: pool, path: volumeLocation(pool.Spec, obj.Labels[capabilities.OwnerLabel], obj.Spec)}
	switch {
	case obj.Spec.Existing != "":
		p.kind = "dir"
	case pool.Spec.Type == TypeZFS:
		p.kind, p.dataset = "zfs", volumeDataset(pool.Spec.Name, p.path)
	case supportsSnapshots(pool.Spec):
		p.kind = "btrfs"
	default:
		p.kind = "dir"
	}
	return p
}

// owner and mode are the volume's top directory's; a kept volume is out of
// reach of whatever used it.
func volumeOwner(s VolumeSpec) (system.Owner, agent.Mode) {
	if s.Kept {
		return system.Owner{}, 0o700
	}
	mode := agent.Mode(s.Mode)
	if mode == 0 {
		mode = 0o755
	}
	return s.FileOwner, mode
}

func (r *volumeReconciler) Plan(ctx context.Context, obj *store.Object[VolumeSpec, VolumeStatus], req reconcile.Request) (reconcile.Plan, error) {
	pool, err := Pool.Get(ctx, req.Read, obj.Spec.Pool)
	if obj.Deleted() {
		if err != nil || pool.Deleted() || pool.Spec.ReadOnly || obj.Spec.Existing != "" {
			// What a volume made from data in place holds stays where it
			// was; a pool that is gone took its volumes along.
			return reconcile.Plan{}, nil
		}
		p := placeOf(obj, pool)
		switch p.kind {
		case "zfs":
			return reconcile.Plan{Steps: []agent.Step{agent.DeleteDataset.Titled("Destroy the volume "+obj.Spec.Name, agent.DatasetNameInput{Name: p.dataset})}}, nil
		case "btrfs":
			return reconcile.Plan{Steps: []agent.Step{agent.RemoveVolume.Titled("Delete the volume "+obj.Spec.Name, agent.RemoveVolumeInput{
				Path: p.path, Subvolume: true, SnapshotDir: snapshotDir(pool.Spec.Name, obj.ID),
			})}}, nil
		}
		return reconcile.Plan{Steps: []agent.Step{agent.RemoveVolume.Titled("Delete the volume "+obj.Spec.Name, agent.RemoveVolumeInput{Path: p.path})}}, nil
	}
	if err != nil || pool.Deleted() {
		return reconcile.Plan{}, ErrPoolMissing.New("pool", string(obj.Spec.Pool))
	}
	p := placeOf(obj, pool)
	owner, mode := volumeOwner(obj.Spec)
	var steps []agent.Step
	if !pool.Spec.ReadOnly && !obj.Spec.KeepOwner {
		switch p.kind {
		case "zfs":
			// The datasets above the volume's are made as they are needed.
			rel := strings.TrimPrefix(p.dataset, pool.Spec.Name+"/")
			parts := strings.Split(rel, "/")
			for i := 1; i < len(parts); i++ {
				steps = append(steps, agent.EnsureDataset.Titled("Make the dataset "+pool.Spec.Name+"/"+strings.Join(parts[:i], "/"),
					agent.DatasetInput{Name: pool.Spec.Name + "/" + strings.Join(parts[:i], "/")}))
			}
			props := map[string]string{"quota": "none"}
			if obj.Spec.QuotaBytes > 0 {
				props["quota"] = strconv.FormatInt(obj.Spec.QuotaBytes, 10)
			}
			if obj.Spec.Compression != "" {
				props["compression"] = zfsCompression(obj.Spec.Compression)
			}
			if obj.Spec.Purpose == capabilities.VolumeVM || obj.Spec.NoCopyOnWrite {
				props["recordsize"] = "64K"
			}
			steps = append(steps,
				agent.EnsureDataset.Titled("Make the volume "+obj.Spec.Name, agent.DatasetInput{Name: p.dataset, Properties: props}),
				agent.EnsureDir.Titled("Set who owns the volume "+obj.Spec.Name, agent.EnsureDirInput{Path: p.path, Mode: mode, Owner: owner}))
		case "btrfs":
			steps = append(steps, agent.EnsureVolume.Titled("Make the volume "+obj.Spec.Name, agent.VolumeInput{
				Path: p.path, Subvolume: true, Mode: mode, Owner: owner, QuotaBytes: obj.Spec.QuotaBytes,
				NoCOW: obj.Spec.NoCopyOnWrite || obj.Spec.Purpose == capabilities.VolumeVM,
			}))
		default:
			steps = append(steps, agent.EnsureVolume.Titled("Make the volume "+obj.Spec.Name, agent.VolumeInput{Path: p.path, Mode: mode, Owner: owner}))
		}
	}
	read := agent.ReadVolumeInput{Type: p.kind, Path: p.path, Dataset: p.dataset}
	if p.kind == "btrfs" {
		read.Mount, read.SnapshotDir = poolMount(pool.Spec.Name), snapshotDir(pool.Spec.Name, obj.ID)
	}
	steps = append(steps, agent.ReadVolume.Titled("Read the volume "+obj.Spec.Name, read))
	return reconcile.Plan{Steps: steps}, nil
}

func (r *volumeReconciler) Apply(ctx context.Context, obj *store.Object[VolumeSpec, VolumeStatus], plan reconcile.Plan, ex reconcile.Executor) (VolumeStatus, error) {
	st := obj.Status
	results, err := ex.Run(ctx, plan.Steps)
	if obj.Deleted() {
		return st, err
	}
	for _, s := range plan.Steps {
		if s.Op == agent.ReadVolume.Name() {
			if in, ok := s.Input.(agent.ReadVolumeInput); ok {
				st.Path, st.Dataset = in.Path, in.Dataset
			}
		}
	}
	if v, ok := output[agent.VolumeState](results, agent.ReadVolume.Name()); ok {
		st.UsedBytes, st.QuotaBytes, st.Snapshots = v.UsedBytes, v.QuotaBytes, v.Snapshots
	}
	outcome(&st.Status, obj.Generation, err, time.Now())
	return st, err
}

// PlanAction implements reconcile.ActionPlanner.
func (r *volumeReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Volume.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	pool, err := Pool.Get(ctx, req.Read, obj.Spec.Pool)
	if err != nil || pool.Deleted() {
		return reconcile.ActionPlan{}, ErrPoolMissing.New("pool", string(obj.Spec.Pool))
	}
	if !supportsSnapshots(pool.Spec) || obj.Spec.Existing != "" {
		return reconcile.ActionPlan{}, ErrNoSnapshots.New("type", pool.Spec.Type, "pool", pool.Spec.Name)
	}
	if pool.Spec.ReadOnly {
		return reconcile.ActionPlan{}, ErrPoolReadOnly.New("pool", pool.Spec.Name)
	}
	p := placeOf(obj, pool)
	var name, action string
	switch req.Action {
	case "snapshot":
		var in SnapshotInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		name, action = in.Name, "take"
	case "restore_snapshot":
		var in RestoreInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		if in.Confirm != obj.Spec.Name {
			return reconcile.ActionPlan{}, ErrConfirm.New("expected", obj.Spec.Name)
		}
		name, action = in.Name, "restore"
	case "delete_snapshot":
		var in SnapshotNameInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		name, action = in.Name, "delete"
	default:
		return reconcile.ActionPlan{}, ErrNotForType.New("type", "volume", "reason", "there is no action "+req.Action)
	}
	if !system.ValidZSnapshot(name) {
		return reconcile.ActionPlan{}, ErrConfirm.New("expected", "a snapshot name")
	}
	var step agent.Step
	if p.kind == "zfs" {
		zfsAction := action
		if action == "restore" {
			zfsAction = "rollback"
		}
		step = agent.DatasetSnapshot.Titled(snapshotTitle(action, obj.Spec.Name, name), agent.DatasetSnapshotInput{Dataset: p.dataset, Snapshot: name, Action: zfsAction})
	} else {
		step = agent.VolumeSnapshot.Titled(snapshotTitle(action, obj.Spec.Name, name), agent.VolumeSnapshotInput{
			Path: p.path, SnapshotDir: snapshotDir(pool.Spec.Name, obj.ID), Name: name, Action: action,
		})
	}
	return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{step}}}, nil
}

func snapshotTitle(action, volume, name string) string {
	switch action {
	case "take":
		return "Take the snapshot " + name + " of " + volume
	case "restore":
		return "Restore " + volume + " from the snapshot " + name
	}
	return "Delete the snapshot " + name + " of " + volume
}

// ApplyAction implements reconcile.ActionApplier: the volume's snapshots
// and quota are read again.
func (r *volumeReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	r.m.enqueue(req.Resource.ID, req.Action)
	return nil, nil
}

// volumeView is a volume as the capability answers with it.
func volumeView(obj *store.Object[VolumeSpec, VolumeStatus], pool *store.Object[PoolSpec, PoolStatus]) capabilities.StorageVolume {
	p := path.Clean(volumeLocation(pool.Spec, obj.Labels[capabilities.OwnerLabel], obj.Spec))
	v := capabilities.StorageVolume{
		ID: obj.ID, Owner: store.ID(obj.Labels[capabilities.OwnerLabel]), Name: obj.Spec.Name, Pool: obj.Spec.Pool,
		Path: p, QuotaBytes: obj.Spec.QuotaBytes, UsedBytes: obj.Status.UsedBytes,
	}
	// A kept volume is out of reach of what used it, snapshots included.
	if obj.Spec.Kept {
		return v
	}
	switch place := placeOf(obj, pool); place.kind {
	case "zfs":
		v.Snapshots, v.Dataset = "zfs", place.dataset
	case "btrfs":
		v.Snapshots = "btrfs"
	}
	return v
}

// volumeSnapshotStep is the step that takes or deletes a snapshot of a
// volume where its pool keeps them: a ZFS dataset's own, or a read-only
// subvolume in the pool's snapshot directory.
func volumeSnapshotStep(p volumePlace, obj *store.Object[VolumeSpec, VolumeStatus], action, name string) agent.Step {
	if p.kind == "zfs" {
		return agent.DatasetSnapshot.Titled(snapshotTitle(action, obj.Spec.Name, name), agent.DatasetSnapshotInput{Dataset: p.dataset, Snapshot: name, Action: action})
	}
	return agent.VolumeSnapshot.Titled(snapshotTitle(action, obj.Spec.Name, name), agent.VolumeSnapshotInput{
		Path: p.path, SnapshotDir: snapshotDir(p.pool.Spec.Name, obj.ID), Name: name, Action: action,
	})
}
