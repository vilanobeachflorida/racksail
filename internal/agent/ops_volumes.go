package agent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Volumes are where shares, apps, VMs and backups keep their data on a
// pool: a Btrfs subvolume, or a directory on a pool whose filesystem has
// none. ZFS volumes are datasets, which EnsureDataset makes.

// checkVolumePath holds a volume's path to a pool's place below
// /mnt/racksail, never a pool's or the location's own directory.
func checkVolumePath(p string) error {
	if err := checkWrite(p); err != nil {
		return err
	}
	rel, ok := strings.CutPrefix(p, system.DataDisksDir+"/")
	if !ok || !strings.Contains(rel, "/") {
		return fmt.Errorf("a volume is a directory of a pool below %s, not %s", system.DataDisksDir, p)
	}
	return nil
}

// VolumeInput is a volume to have.
type VolumeInput struct {
	Path string `json:"path" doc:"Where the volume is"`
	// Subvolume makes it a Btrfs subvolume, which can have a quota and
	// snapshots; otherwise it is a directory.
	Subvolume bool         `json:"subvolume,omitempty" doc:"Whether the volume is a Btrfs subvolume rather than a directory"`
	Mode      Mode         `json:"mode" doc:"Permission bits of its top directory, in octal"`
	Owner     system.Owner `json:"owner,omitzero" doc:"Owner of its top directory; root when empty"`
	// NoCOW turns copy-on-write off for what is written in a new
	// subvolume, as disk images and databases need.
	NoCOW      bool  `json:"noCow,omitempty" doc:"Turn copy-on-write off for a new subvolume's files"`
	QuotaBytes int64 `json:"quotaBytes,omitempty" doc:"A subvolume's quota in bytes; none when zero"`
}

// Validate implements Input.
func (in VolumeInput) Validate() error {
	if err := checkVolumePath(in.Path); err != nil {
		return err
	}
	if err := checkFileMode(in.Mode, true); err != nil {
		return err
	}
	if in.QuotaBytes < 0 || (in.QuotaBytes > 0 && !in.Subvolume) {
		return fmt.Errorf("only a subvolume has a quota")
	}
	return checkOwner(in.Owner)
}

// EnsureVolume makes a volume on a pool, or brings an existing one's owner,
// mode and quota in line.
var EnsureVolume = Register(Def[VolumeInput, Result]{
	Name:    "EnsureVolume",
	Summary: "Make a volume on a pool",
	Description: "Makes a Btrfs subvolume, or a directory on a pool without subvolumes, below /mnt/racksail with its owner and mode, copy-on-write off when asked, " +
		"and its quota; or brings an existing one's owner, mode and quota in line. None is made on a pool that isn't mounted, whose folder is on the system disk then.",
	Effects: func(in VolumeInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "volume", Target: in.Path, DiskBytes: in.QuotaBytes}}
	},
	Run: func(ctx context.Context, env *Env, in VolumeInput) (Result, error) {
		files, err := beneath(env, in.Path, false)
		if err != nil {
			return Result{}, err
		}
		var effects []system.Effect
		info, err := files.Stat(ctx, in.Path)
		switch {
		case errors.Is(err, system.ErrNotFound):
			action := "mkdir"
			if in.Subvolume {
				action = "create-subvolume"
			}
			effects = append(effects, system.Effect{Type: system.EffectStorage, Action: action, Target: in.Path})
			if !env.Check {
				if err := onMountedPool(ctx, env, in.Path); err != nil {
					return Result{}, err
				}
				if err := makeDirs(ctx, files, system.DataDisksDir, path.Dir(in.Path)); err != nil {
					return Result{}, err
				}
				if in.Subvolume {
					err = env.System.Btrfs.CreateSubvolume(ctx, in.Path)
				} else {
					err = files.Mkdir(ctx, in.Path, in.Mode.FileMode(), in.Owner)
				}
				if err != nil {
					return Result{}, err
				}
				if in.NoCOW && in.Subvolume {
					if err := env.System.Btrfs.SetNoCOW(ctx, in.Path); err != nil {
						return Result{}, err
					}
				}
				if err := files.Chown(ctx, in.Path, in.Owner); err != nil {
					return Result{}, err
				}
				if err := files.Chmod(ctx, in.Path, in.Mode.FileMode()); err != nil {
					return Result{}, err
				}
			}
		case err != nil:
			return Result{}, err
		case !info.IsDir():
			return Result{}, fmt.Errorf("%s exists and isn't a directory: %w", in.Path, system.ErrExists)
		default:
			if in.Subvolume {
				ok, err := isSubvolume(ctx, env.System.Btrfs, in.Path)
				if err != nil {
					return Result{}, err
				}
				if !ok {
					return Result{}, fmt.Errorf("%s exists and isn't a subvolume: %w", in.Path, system.ErrExists)
				}
			}
			want := in.Mode.FileMode()
			if info.Perm() != want.Perm() || info.Mode&fs.ModeSticky != want&fs.ModeSticky || !ownedBy(info, in.Owner) {
				effects = append(effects, system.Effect{Type: system.EffectFile, Action: "chmod", Target: in.Path})
				if !env.Check {
					if err := files.Chown(ctx, in.Path, in.Owner); err != nil {
						return Result{}, err
					}
					if err := files.Chmod(ctx, in.Path, want); err != nil {
						return Result{}, err
					}
				}
			}
		}
		if in.Subvolume {
			current := int64(0)
			if q, err := env.System.Btrfs.Quota(ctx, in.Path); err == nil {
				current = q.LimitBytes
			}
			if current != in.QuotaBytes || (len(effects) > 0 && effects[0].Action == "create-subvolume" && in.QuotaBytes > 0) {
				effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "quota", Target: in.Path, DiskBytes: in.QuotaBytes})
				if !env.Check {
					if err := env.System.Btrfs.SetQuota(ctx, in.Path, in.QuotaBytes); err != nil {
						return Result{}, err
					}
				}
			}
		}
		if len(effects) == 0 {
			return Unchanged(), nil
		}
		return Changed(effects...), nil
	},
})

// onMountedPool fails unless the pool that a path below /mnt/racksail is on is
// mounted.
func onMountedPool(ctx context.Context, env *Env, p string) error {
	mounts, err := env.System.Mounts.List(ctx)
	if err != nil {
		return err
	}
	if m, ok := mountOf(mounts, p); ok && strings.HasPrefix(m.Target, system.DataDisksDir+"/") {
		return nil
	}
	name, _, _ := strings.Cut(strings.TrimPrefix(p, system.DataDisksDir+"/"), "/")
	return ErrConflict.New("op", "EnsureVolume", "reason", "the pool "+name+" isn't mounted")
}

// RemoveVolumeInput is a volume to remove with its snapshots.
type RemoveVolumeInput struct {
	Path        string `json:"path" doc:"Where the volume is"`
	Subvolume   bool   `json:"subvolume,omitempty" doc:"Whether the volume is a Btrfs subvolume"`
	SnapshotDir string `json:"snapshotDir,omitempty" doc:"Where its snapshots are"`
}

// Validate implements Input.
func (in RemoveVolumeInput) Validate() error {
	if err := checkVolumePath(in.Path); err != nil {
		return err
	}
	if in.SnapshotDir != "" {
		return checkVolumePath(in.SnapshotDir)
	}
	return nil
}

// RemoveVolume deletes a volume, everything in it and its snapshots.
var RemoveVolume = Register(Def[RemoveVolumeInput, Result]{
	Name:        "RemoveVolume",
	Summary:     "Delete a volume",
	Description: "Deletes a volume on a pool, a Btrfs subvolume or a directory, with everything in it and its snapshots.",
	Effects: func(in RemoveVolumeInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "delete-volume", Target: in.Path, Destructive: true}}
	},
	Run: func(ctx context.Context, env *Env, in RemoveVolumeInput) (Result, error) {
		files, err := beneath(env, in.Path, false)
		if err != nil {
			return Result{}, err
		}
		var effects []system.Effect
		if in.SnapshotDir != "" {
			snaps, err := files.ReadDir(ctx, in.SnapshotDir)
			if err != nil && !errors.Is(err, system.ErrNotFound) {
				return Result{}, err
			}
			for _, s := range snaps {
				effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "delete-subvolume", Target: s.Path, Destructive: true})
				if !env.Check {
					if err := env.System.Btrfs.DeleteSubvolume(ctx, s.Path); err != nil && !errors.Is(err, system.ErrNotFound) {
						return Result{}, err
					}
				}
			}
			if len(snaps) > 0 || err == nil {
				if !env.Check {
					if err := files.RemoveAll(ctx, in.SnapshotDir); err != nil && !errors.Is(err, system.ErrNotFound) {
						return Result{}, err
					}
				}
			}
		}
		info, err := files.Stat(ctx, in.Path)
		switch {
		case errors.Is(err, system.ErrNotFound):
		case err != nil:
			return Result{}, err
		case !info.IsDir():
			return Result{}, fmt.Errorf("%s isn't a volume: %w", in.Path, system.ErrInvalid)
		default:
			effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "delete-volume", Target: in.Path, Destructive: true})
			if !env.Check {
				if in.Subvolume {
					err = env.System.Btrfs.DeleteSubvolume(ctx, in.Path)
				} else {
					err = files.RemoveAll(ctx, in.Path)
				}
				if err != nil {
					return Result{}, err
				}
			}
		}
		if len(effects) == 0 {
			return Unchanged(), nil
		}
		return Changed(effects...), nil
	},
})

// VolumeSnapshotInput takes, deletes or restores a Btrfs volume's snapshot.
type VolumeSnapshotInput struct {
	Path        string `json:"path" doc:"Where the volume is"`
	SnapshotDir string `json:"snapshotDir" doc:"Where its snapshots go"`
	Name        string `json:"name" doc:"The snapshot's name"`
	// Action is take, delete or restore.
	Action string `json:"action" enum:"take,delete,restore" doc:"take, delete or restore"`
}

// Validate implements Input.
func (in VolumeSnapshotInput) Validate() error {
	if err := checkVolumePath(in.Path); err != nil {
		return err
	}
	if err := checkVolumePath(in.SnapshotDir); err != nil {
		return err
	}
	if !system.ValidZSnapshot(in.Name) {
		return fmt.Errorf("snapshot name %q", in.Name)
	}
	switch in.Action {
	case "take", "delete", "restore":
		return nil
	}
	return fmt.Errorf("snapshot action %q", in.Action)
}

// VolumeSnapshot takes a read-only snapshot of a Btrfs volume, deletes one,
// or puts the volume back as one has it.
var VolumeSnapshot = Register(Def[VolumeSnapshotInput, Result]{
	Name:    "VolumeSnapshot",
	Summary: "Take, delete or restore a volume's snapshot",
	Description: "Takes a read-only snapshot of a Btrfs volume, deletes one, or restores one, which replaces what is in the volume with what the snapshot holds. " +
		"Taking one that exists, or deleting one that doesn't, does nothing.",
	Effects: func(in VolumeSnapshotInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "snapshot-" + in.Action, Target: in.SnapshotDir + "/" + in.Name, Destructive: in.Action != "take"}}
	},
	Run: func(ctx context.Context, env *Env, in VolumeSnapshotInput) (Result, error) {
		files, err := beneath(env, in.Path, false)
		if err != nil {
			return Result{}, err
		}
		snap := in.SnapshotDir + "/" + in.Name
		_, statErr := files.Stat(ctx, snap)
		exists := statErr == nil
		if statErr != nil && !errors.Is(statErr, system.ErrNotFound) {
			return Result{}, statErr
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "snapshot-" + in.Action, Target: snap, Destructive: in.Action != "take"}
		switch {
		case in.Action == "take" && exists, in.Action == "delete" && !exists:
			return Unchanged(), nil
		case in.Action == "restore" && !exists:
			return Result{}, ErrNotFound.New("op", "VolumeSnapshot", "reason", "there is no snapshot "+in.Name)
		}
		if env.Check {
			return Changed(effect), nil
		}
		switch in.Action {
		case "take":
			if err := makeDirs(ctx, files, system.DataDisksDir, in.SnapshotDir); err != nil {
				return Result{}, err
			}
			if err := files.Chmod(ctx, in.SnapshotDir, 0o700); err != nil {
				return Result{}, err
			}
			err = env.System.Btrfs.Snapshot(ctx, in.Path, snap, true)
		case "delete":
			err = env.System.Btrfs.DeleteSubvolume(ctx, snap)
		default:
			if err := env.System.Btrfs.DeleteSubvolume(ctx, in.Path); err != nil && !errors.Is(err, system.ErrNotFound) {
				return Result{}, err
			}
			err = env.System.Btrfs.Snapshot(ctx, snap, in.Path, false)
		}
		return Changed(effect), err
	},
})
