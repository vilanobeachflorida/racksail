package shares

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// snapshotLayout names a share's snapshots the way shadow_copy2's format
// in smb.conf reads them, in UTC, so Windows lists them as previous
// versions with the right times. It leaves out the @ of Windows' own
// names, which ZFS keeps for separating a snapshot from its dataset.
const snapshotLayout = "GMT-2006.01.02-15.04.05"

// shadowFormat is snapshotLayout as shadow_copy2 reads it.
const shadowFormat = "GMT-%Y.%m.%d-%H.%M.%S"

// snapshotName is the name of a snapshot taken at t.
func snapshotName(t time.Time) string { return t.UTC().Format(snapshotLayout) }

// snapshotTime reads a snapshot's name back; false for names the module
// didn't give.
func snapshotTime(name string) (time.Time, bool) {
	t, err := time.ParseInLocation(snapshotLayout, name, time.UTC)
	return t, err == nil
}

// snapshotEvery is how far apart a schedule takes snapshots.
func snapshotEvery(schedule string) time.Duration {
	switch schedule {
	case ScheduleHourly:
		return time.Hour
	case ScheduleWeekly:
		return 7 * 24 * time.Hour
	}
	return 24 * time.Hour
}

// snapshotDue reports whether a share's next snapshot is due, given the
// names of those it has; a share without snapshots is due at once.
func snapshotDue(s Snapshots, names []string, now time.Time) bool {
	if !s.Enabled {
		return false
	}
	var newest time.Time
	for _, n := range names {
		if t, ok := snapshotTime(n); ok && t.After(newest) {
			newest = t
		}
	}
	// A minute's slack keeps a timer that fires a little early from
	// skipping a whole period.
	return newest.IsZero() || now.Sub(newest) >= snapshotEvery(s.schedule())-time.Minute
}

// snapshotsToPrune returns the snapshots past how many a share keeps,
// oldest first. Names the module didn't give are never pruned.
func snapshotsToPrune(keep int, names []string) []string {
	var ours []string
	for _, n := range names {
		if _, ok := snapshotTime(n); ok {
			ours = append(ours, n)
		}
	}
	// The layout sorts by time.
	slices.Sort(ours)
	if keep < 0 {
		keep = 0
	}
	if len(ours) <= keep {
		return nil
	}
	return ours[:len(ours)-keep]
}

// snapshotPlan names the snapshot a share's steps take and those they
// prune, when the panel names them: a ZFS share's. A Btrfs share's are
// named by the agent as its step runs.
type snapshotPlan struct {
	Name   string
	Pruned []string
}

// snapshotSteps returns the steps that take a share's snapshot now and
// prune those past how many it keeps. A Btrfs share's are the module's own
// operation, which names the snapshot by the server's clock as it runs and
// keeps it beside the share; a ZFS share's come from the storage module,
// which keeps its datasets' snapshots, and are named by now.
func snapshotSteps(ctx context.Context, rd store.Reader, storage capabilities.StorageAllocation, obj *store.Object[ShareSpec, ShareStatus], now time.Time) ([]agent.Step, snapshotPlan, error) {
	vol, err := snapshotting(ctx, rd, storage, obj)
	if err != nil {
		return nil, snapshotPlan{}, err
	}
	keep := obj.Spec.Snapshots.keep()
	if vol.Snapshots != "zfs" {
		return []agent.Step{TakeSnapshot.Titled("Snapshot "+obj.Spec.Name, SnapshotInput{Source: vol.Path, Keep: keep})}, snapshotPlan{}, nil
	}
	snapshotter, ok := storage.(capabilities.VolumeSnapshotter)
	if !ok {
		return nil, snapshotPlan{}, ErrNoSnapshots.New("share", obj.Spec.Name)
	}
	names := make([]string, 0, len(obj.Status.Snapshots)+1)
	for _, sn := range obj.Status.Snapshots {
		names = append(names, sn.Name)
	}
	plan := snapshotPlan{Name: snapshotName(now)}
	if !slices.Contains(names, plan.Name) {
		names = append(names, plan.Name)
	}
	plan.Pruned = snapshotsToPrune(keep, names)
	steps, err := snapshotter.SnapshotSteps(ctx, rd, capabilities.VolumeSnapshotRequest{
		Owner: obj.ID, Name: volumeName, Take: plan.Name, Delete: plan.Pruned,
	})
	return steps, plan, err
}

// deleteSnapshotSteps returns the steps that remove snapshots of a share
// for good: those named, or every one it has. Turning a share's snapshots
// off keeps those it took, so this is how their space is freed. A Btrfs
// share's go by the module's own operation, a ZFS share's by the storage
// module's.
func deleteSnapshotSteps(ctx context.Context, rd store.Reader, storage capabilities.StorageAllocation, obj *store.Object[ShareSpec, ShareStatus], names []string) ([]agent.Step, error) {
	vol, err := snapshotting(ctx, rd, storage, obj)
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		if _, ok := snapshotTime(n); !ok {
			return nil, ErrNotASnapshot.New("name", n)
		}
	}
	if len(names) == 0 {
		for _, sn := range obj.Status.Snapshots {
			names = append(names, sn.Name)
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	if len(names) == 0 {
		return nil, ErrNoSnapshotsLeft.New("share", obj.Spec.Name)
	}
	if vol.Snapshots != "zfs" {
		return []agent.Step{DeleteSnapshots.Titled("Remove snapshots of "+obj.Spec.Name, SnapshotNamesInput{Path: vol.Path, Names: names})}, nil
	}
	snapshotter, ok := storage.(capabilities.VolumeSnapshotter)
	if !ok {
		return nil, ErrNoSnapshots.New("share", obj.Spec.Name)
	}
	return snapshotter.SnapshotSteps(ctx, rd, capabilities.VolumeSnapshotRequest{Owner: obj.ID, Name: volumeName, Delete: names})
}

// SnapshotNamesInput names snapshots of a share's Btrfs volume.
type SnapshotNamesInput struct {
	Path  string   `json:"path" doc:"The share's directory on the data disks, a Btrfs subvolume"`
	Names []string `json:"names" maxItems:"1000" doc:"The snapshots, as the module names them by when they were taken"`
}

// Validate implements agent.Input.
func (in SnapshotNamesInput) Validate() error {
	if err := checkSharePath(in.Path); err != nil {
		return err
	}
	if len(in.Names) == 0 || len(in.Names) > 1000 {
		return fmt.Errorf("name 1 to 1000 snapshots: %w", system.ErrInvalid)
	}
	for _, n := range in.Names {
		if _, ok := snapshotTime(n); !ok {
			return fmt.Errorf("%q isn't a snapshot the shares module takes: %w", n, system.ErrInvalid)
		}
	}
	return nil
}

// DeleteSnapshots removes some of the snapshots the module took of a
// Btrfs share, from the directory beside it.
var DeleteSnapshots = agent.Register(agent.Def[SnapshotNamesInput, agent.Result]{
	Name:    "shares.DeleteSnapshots",
	Summary: "Remove some of a share's snapshots",
	Description: "Removes the named read-only snapshots the shares module took of a share's Btrfs volume, from the directory " +
		"beside the share. Snapshots that are gone already are left out, and nothing happens when all of them are.",
	Effects: func(in SnapshotNamesInput) []system.Effect {
		var out []system.Effect
		for _, n := range in.Names {
			out = append(out, system.Effect{Type: system.EffectStorage, Action: "delete-subvolume", Target: path.Join(snapshotDir(in.Path), n), Destructive: true})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in SnapshotNamesInput) (agent.Result, error) {
		dir := snapshotDir(in.Path)
		if err := noLinks(ctx, env, dir); err != nil {
			return agent.Result{}, err
		}
		there, err := snapshotNames(ctx, env, dir)
		if err != nil {
			return agent.Result{}, err
		}
		var gone []string
		var effects []system.Effect
		for _, n := range in.Names {
			if slices.Contains(there, n) {
				gone = append(gone, n)
				effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "delete-subvolume", Target: path.Join(dir, n), Destructive: true})
			}
		}
		if len(gone) == 0 {
			return agent.Unchanged(), nil
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		for _, n := range gone {
			if err := env.System.Btrfs.DeleteSubvolume(ctx, path.Join(dir, n)); err != nil {
				return agent.Result{}, fmt.Errorf("removing the snapshot %s: %w", n, err)
			}
		}
		return agent.Changed(effects...), nil
	},
})

// SnapshotInput is a share's data and how many snapshots it keeps. A
// share on ZFS is snapshotted through the storage module instead, which
// keeps its datasets' snapshots.
type SnapshotInput struct {
	// Source is the share's volume, which is snapshotted whole.
	Source string `json:"source" doc:"The share's directory on the data disks, a Btrfs subvolume"`
	// Keep is how many snapshots stay; the oldest beyond it go.
	Keep int `json:"keep" minimum:"1" maximum:"1000" doc:"How many snapshots the share keeps"`
}

// Validate implements agent.Input.
func (in SnapshotInput) Validate() error {
	if err := checkSharePath(in.Source); err != nil {
		return err
	}
	if in.Keep < 1 || in.Keep > 1000 {
		return fmt.Errorf("keep 1 to 1000 snapshots: %w", system.ErrInvalid)
	}
	return nil
}

// SnapshotResult says what a snapshot took and pruned.
type SnapshotResult struct {
	agent.Result
	Name   string   `json:"name,omitempty" doc:"The snapshot taken"`
	Pruned []string `json:"pruned,omitempty" doc:"The snapshots removed for being past how many the share keeps"`
}

// TakeSnapshot takes a read-only snapshot of a share named by the time it
// is taken, beside the share where shadow_copy2 finds it, and removes the
// oldest past how many the share keeps. The time is the agent's, so the
// step a preview plans is the one that runs.
var TakeSnapshot = agent.Register(agent.Def[SnapshotInput, SnapshotResult]{
	Name:    "shares.TakeSnapshot",
	Summary: "Snapshot a share",
	Description: "Takes a read-only Btrfs snapshot of a share's volume, named by the time in UTC as Windows' previous versions read it, " +
		"in the directory beside the share, and removes the oldest of the share's snapshots past how many it keeps.",
	Effects: func(in SnapshotInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "snapshot", Target: snapshotDir(in.Source), Detail: in.Source}}
	},
	Run: func(ctx context.Context, env *agent.Env, in SnapshotInput) (SnapshotResult, error) {
		dir := snapshotDir(in.Source)
		for _, p := range []string{in.Source, dir} {
			if err := noLinks(ctx, env, p); err != nil {
				return SnapshotResult{}, err
			}
		}
		files := env.System.Files.Beneath(system.DataDisksDir)
		if info, err := files.Stat(ctx, in.Source); err != nil {
			return SnapshotResult{}, fmt.Errorf("the share's volume: %w", err)
		} else if !info.IsDir() {
			return SnapshotResult{}, fmt.Errorf("%s isn't a directory: %w", in.Source, system.ErrInvalid)
		}
		names, err := snapshotNames(ctx, env, dir)
		if err != nil {
			return SnapshotResult{}, err
		}
		name := snapshotName(machineNow(ctx, env))
		res := SnapshotResult{Name: name}
		effects := []system.Effect{{Type: system.EffectStorage, Action: "snapshot", Target: path.Join(dir, name), Detail: in.Source}}
		taken := !slices.Contains(names, name)
		if taken {
			names = append(names, name)
		} else {
			effects = nil
		}
		res.Pruned = snapshotsToPrune(in.Keep, names)
		for _, p := range res.Pruned {
			effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "delete-subvolume", Target: path.Join(dir, p), Destructive: true})
		}
		if len(effects) == 0 {
			res.Result = agent.Unchanged()
			return res, nil
		}
		res.Result = agent.Changed(effects...)
		if env.Check {
			return res, nil
		}
		if taken {
			if err := files.Mkdir(ctx, dir, 0o750, system.Owner{User: "root", Group: sharesGroup}); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
				return SnapshotResult{}, err
			}
			if err := env.System.Btrfs.Snapshot(ctx, in.Source, path.Join(dir, name), true); err != nil {
				return SnapshotResult{}, fmt.Errorf("snapshotting %s: %w", in.Source, err)
			}
		}
		for _, p := range res.Pruned {
			if err := env.System.Btrfs.DeleteSubvolume(ctx, path.Join(dir, p)); err != nil {
				return SnapshotResult{}, fmt.Errorf("removing the snapshot %s: %w", p, err)
			}
		}
		return res, nil
	},
})

// snapshotNames lists the module's snapshots in a directory; none when it
// isn't there.
func snapshotNames(ctx context.Context, env *agent.Env, dir string) ([]string, error) {
	entries, err := env.System.Files.Beneath(system.DataDisksDir).ReadDir(ctx, dir)
	if errors.Is(err, system.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		name := path.Base(e.Path)
		if _, ok := snapshotTime(name); ok && e.Mode.IsDir() {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// SharePathInput names a share's directory.
type SharePathInput struct {
	Path string `json:"path" doc:"The share's directory on the data disks"`
}

// Validate implements agent.Input.
func (in SharePathInput) Validate() error { return checkSharePath(in.Path) }

// RemoveSnapshots removes every snapshot of a share and the directory that
// held them, before the share's volume goes.
var RemoveSnapshots = agent.Register(agent.Def[SharePathInput, agent.Result]{
	Name:    "shares.RemoveSnapshots",
	Summary: "Remove a share's snapshots",
	Description: "Removes the read-only snapshots the shares module took of a share, and the directory beside the share they were " +
		"in once it is empty. Nothing happens when there are none.",
	Effects: func(in SharePathInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "delete-subvolume", Target: snapshotDir(in.Path), Destructive: true}}
	},
	Run: func(ctx context.Context, env *agent.Env, in SharePathInput) (agent.Result, error) {
		dir := snapshotDir(in.Path)
		if err := noLinks(ctx, env, dir); err != nil {
			return agent.Result{}, err
		}
		there, err := exists(ctx, env, dir)
		if err != nil || !there {
			return agent.Unchanged(), err
		}
		names, err := snapshotNames(ctx, env, dir)
		if err != nil {
			return agent.Result{}, err
		}
		var effects []system.Effect
		for _, n := range names {
			effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "delete-subvolume", Target: path.Join(dir, n), Destructive: true})
		}
		effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: dir})
		if env.Check {
			return agent.Changed(effects...), nil
		}
		for _, n := range names {
			if err := env.System.Btrfs.DeleteSubvolume(ctx, path.Join(dir, n)); err != nil {
				return agent.Result{}, fmt.Errorf("removing the snapshot %s: %w", n, err)
			}
		}
		files := env.System.Files.Beneath(system.DataDisksDir)
		if err := files.Remove(ctx, dir); err != nil && !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, fmt.Errorf("removing %s: %w", dir, err)
		}
		return agent.Changed(effects...), nil
	},
})

// InspectInput names a share's directory and, on ZFS, the dataset its
// snapshots are of.
type InspectInput struct {
	Path string `json:"path" doc:"The share's directory on the data disks"`
	// Dataset is set for a share whose volume is a ZFS dataset.
	Dataset string `json:"dataset,omitempty" doc:"The ZFS dataset mounted at the share's directory, whose snapshots are the share's"`
}

// Validate implements agent.Input.
func (in InspectInput) Validate() error {
	if err := checkSharePath(in.Path); err != nil {
		return err
	}
	if in.Dataset != "" && !system.ValidZDataset(in.Dataset) {
		return fmt.Errorf("%q isn't a ZFS dataset: %w", in.Dataset, system.ErrInvalid)
	}
	return nil
}

// ShareInfo is what the server has of a share.
type ShareInfo struct {
	// Hostname is the server's, which clients reach the share at.
	Hostname string `json:"hostname,omitempty" doc:"The server's host name"`
	// Exists is false until the share's volume is made.
	Exists    bool     `json:"exists" doc:"Whether the share's directory is there"`
	Snapshots []string `json:"snapshots,omitempty" doc:"The share's snapshots, oldest first"`
	// RecycleFiles and RecycleBytes are what the recycle bin holds.
	RecycleFiles int   `json:"recycleFiles,omitempty" doc:"How many files the recycle bin holds"`
	RecycleBytes int64 `json:"recycleBytes,omitempty" doc:"What the recycle bin holds, in bytes"`
}

// InspectShare describes a share as the server has it: whether its volume
// is there, its snapshots and what its recycle bin holds.
var InspectShare = agent.Register(agent.Def[InspectInput, ShareInfo]{
	Name:     "shares.InspectShare",
	Summary:  "Describe a share on the server",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, in InspectInput) (ShareInfo, error) {
		var info ShareInfo
		if facts, err := env.System.Facts.Facts(ctx); err == nil {
			info.Hostname = facts.Hostname
		}
		there, err := exists(ctx, env, in.Path)
		if err != nil || !there {
			return info, err
		}
		info.Exists = true
		if in.Dataset != "" {
			info.Snapshots, err = datasetSnapshots(ctx, env, in.Dataset)
		} else {
			info.Snapshots, err = snapshotNames(ctx, env, snapshotDir(in.Path))
		}
		if err != nil {
			return info, err
		}
		files := env.System.Files.Beneath(in.Path)
		var walk func(dir string) error
		walk = func(dir string) error {
			entries, err := files.ReadDir(ctx, dir)
			if err != nil {
				return err
			}
			for _, e := range entries {
				p := e.Path
				if !strings.HasPrefix(p, "/") {
					p = path.Join(dir, path.Base(e.Path))
				}
				switch {
				case e.Mode.IsDir():
					if err := walk(p); err != nil {
						return err
					}
				case e.Mode.IsRegular():
					info.RecycleFiles++
					info.RecycleBytes += e.Size
				}
			}
			return nil
		}
		if err := walk(path.Join(in.Path, recycleDir)); err != nil && !errors.Is(err, system.ErrNotFound) && !errors.Is(err, fs.ErrNotExist) {
			return info, err
		}
		return info, nil
	},
})

// datasetSnapshots lists the module's snapshots of a ZFS dataset, oldest
// first; none while ZFS can't say, as before its module is loaded.
func datasetSnapshots(ctx context.Context, env *agent.Env, dataset string) ([]string, error) {
	st, err := env.System.ZFS.Status(ctx)
	if err != nil || !st.Installed || !st.Loaded {
		return nil, err
	}
	snaps, err := env.System.ZFS.Snapshots(ctx, dataset)
	if errors.Is(err, system.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("the snapshots of %s: %w", dataset, err)
	}
	var out []string
	for _, sn := range snaps {
		if _, ok := snapshotTime(sn.Name); ok {
			out = append(out, sn.Name)
		}
	}
	slices.Sort(out)
	return out, nil
}
