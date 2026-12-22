package agent

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// FilesystemInput is a filesystem a pool makes on its devices.
type FilesystemInput struct {
	// Devices are disks, partitions or arrays by their links under
	// /dev/disk; only Btrfs takes more than one.
	Devices []string `json:"devices" doc:"The devices, by their links under /dev/disk"`
	Type    string   `json:"type" enum:"btrfs,xfs,ext4" doc:"The filesystem"`
	// Label tells the filesystem the pool made from any other, so making
	// it again finds it there.
	Label    string               `json:"label" doc:"The filesystem's label, which finds it again"`
	Profiles system.BtrfsProfiles `json:"profiles,omitzero" doc:"Btrfs's data and metadata profiles"`
	// OneFile is for a parity disk, which can be no larger than the disks it
	// protects and has to take the parity of a full one.
	OneFile bool `json:"oneFile,omitempty" doc:"Whether it only keeps one large file, such as parity, which then gets nearly all of the device"`
}

var fsLabelPattern = lazyregexp.New(`^[A-Za-z0-9_.-]{1,12}$`)

// Validate implements Input.
func (in FilesystemInput) Validate() error {
	switch in.Type {
	case "btrfs":
	case "xfs", "ext4":
		if len(in.Devices) != 1 {
			return fmt.Errorf("%s takes exactly one device", in.Type)
		}
	default:
		return fmt.Errorf("filesystem type %q", in.Type)
	}
	if len(in.Devices) == 0 || len(in.Devices) > 64 {
		return fmt.Errorf("give between 1 and 64 devices")
	}
	for _, d := range in.Devices {
		if err := checkStable(d); err != nil {
			return err
		}
	}
	if !fsLabelPattern.MatchString(in.Label) {
		return fmt.Errorf("filesystem label %q", in.Label)
	}
	return checkBtrfsProfiles(in.Profiles)
}

// checkBtrfsProfiles accepts the data and metadata profiles a Btrfs pool
// may have, or none to keep what it has.
func checkBtrfsProfiles(p system.BtrfsProfiles) error {
	for _, profile := range []string{p.Data, p.Metadata} {
		switch profile {
		case "", "single", "dup", "raid1", "raid1c3", "raid1c4", "raid10":
		default:
			return fmt.Errorf("btrfs profile %q", profile)
		}
	}
	return nil
}

// blockState is what a device holds, found among the disks or the arrays.
type blockState struct {
	fsType, label, uuid string
	found               bool
}

func readBlock(ctx context.Context, env *Env, disks []system.Disk, dev string) (blockState, error) {
	if d, ok := system.FindDevice(disks, dev); ok {
		return blockState{fsType: d.FSType(), uuid: d.UUID(), label: labelOf(d), found: true}, nil
	}
	if volumes, err := findCrypt(ctx, env.System, dev); err != nil {
		return blockState{}, err
	} else if len(volumes) == 1 {
		v := volumes[0].Volume
		return blockState{fsType: v.FSType, uuid: v.UUID, label: v.Label, found: true}, nil
	}
	a, ok, err := findArray(ctx, env.System, dev)
	if err != nil || !ok {
		return blockState{}, err
	}
	return blockState{fsType: a.FSType, label: a.FSLabel, found: true}, nil
}

func labelOf(d system.BlockDevice) string {
	if d.Partition != nil {
		return d.Partition.Label
	}
	return d.Disk.Label
}

// EnsureFilesystem makes a pool's filesystem on its devices, unless they
// hold it already, as the label says.
var EnsureFilesystem = Register(Def[FilesystemInput, Result]{
	Name:    "EnsureFilesystem",
	Summary: "Make a pool's filesystem on its devices",
	Description: "Wipes devices nothing uses and makes a filesystem with the given label on them, one Btrfs filesystem across several or XFS or ext4 on one. " +
		"Devices that already hold the filesystem with that label are left as they are, so a pool's disks are only ever formatted once, and a device " +
		"that holds a filesystem with that label of another type is refused rather than formatted again.",
	Effects: func(in FilesystemInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "format", Target: strings.Join(in.Devices, ","), Detail: in.Type, Destructive: true}}
	},
	Run: func(ctx context.Context, env *Env, in FilesystemInput) (Result, error) {
		disks, err := env.System.Disks.List(ctx)
		if err != nil {
			return Result{}, err
		}
		ours, uuids := 0, map[string]bool{}
		for _, d := range in.Devices {
			st, err := readBlock(ctx, env, disks, d)
			if err != nil {
				return Result{}, err
			}
			switch {
			case st.found && st.fsType == in.Type && st.label == in.Label:
				ours++
				uuids[strings.ToLower(st.uuid)] = true
			case st.found && st.fsType != "" && st.label == in.Label:
				// The label is the pool's own name for the device, so the
				// device was formatted for this very place already: another
				// type asked for it means the settings changed, and
				// formatting it again would erase what it holds.
				return Result{}, ErrConflict.New("op", "EnsureFilesystem", "reason",
					d+" holds the filesystem "+in.Label+" as "+st.fsType+", which formatting it as "+in.Type+" would erase")
			}
		}
		if ours == len(in.Devices) && (in.Type != "btrfs" || len(uuids) == 1) {
			return Unchanged(), nil
		}
		if ours > 0 {
			return Result{}, ErrConflict.New("op", "EnsureFilesystem", "reason", "some of the devices already hold the filesystem "+in.Label+" and others don't")
		}
		if err := devicesUnused(ctx, env, in.Devices); err != nil {
			return Result{}, err
		}
		var effects []system.Effect
		if pkgName, ok := formatPackages[in.Type]; ok {
			pkg, err := ensurePackage(ctx, env, pkgName)
			if err != nil {
				return Result{}, err
			}
			effects = append(effects, pkg...)
		}
		effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "format", Target: strings.Join(in.Devices, ","), Detail: in.Type, Destructive: true})
		if env.Check {
			return Changed(effects...), nil
		}
		for _, d := range in.Devices {
			if err := env.System.Disks.Wipe(ctx, d); err != nil {
				return Result{}, err
			}
		}
		return Changed(effects...), env.System.Disks.Format(ctx, system.FormatSpec{
			Type: in.Type, Devices: in.Devices, Label: in.Label, Profiles: in.Profiles, OneFile: in.OneFile,
		})
	},
})

// BtrfsReplaceInput puts a new disk in a Btrfs pool in the place of an old
// one, or adds it.
type BtrfsReplaceInput struct {
	Mount string `json:"mount" doc:"Where the pool is mounted"`
	// Device is the new disk.
	Device string `json:"device" doc:"The new disk, by its link under /dev/disk"`
	// Old is the disk it replaces, by its link under /dev/disk, or
	// missing for one that is gone; none when the disk is only added.
	Old string `json:"old,omitempty" doc:"The disk it replaces, or missing for one that is gone"`
}

// Validate implements Input.
func (in BtrfsReplaceInput) Validate() error {
	if err := checkMountPoint(in.Mount); err != nil {
		return err
	}
	if err := checkStable(in.Device); err != nil {
		return err
	}
	if in.Old != "" && in.Old != "missing" {
		return checkStable(in.Old)
	}
	return nil
}

// ReplaceBtrfsDevice adds a disk to a Btrfs pool and, when it takes
// another's place, moves the data off that one and removes it.
var ReplaceBtrfsDevice = Register(Def[BtrfsReplaceInput, Result]{
	Name:    "ReplaceBtrfsDevice",
	Summary: "Add or replace a disk of a Btrfs pool",
	Description: "Wipes a disk nothing uses and adds it to a Btrfs pool; when it replaces a disk, Btrfs then moves the data off the old one, or rebuilds " +
		"what a disk that is gone held, and removes it. A disk that is in the pool already isn't wiped again.",
	Effects: func(in BtrfsReplaceInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "add-device", Target: in.Mount, Detail: in.Device, Destructive: true}}
	},
	Run: func(ctx context.Context, env *Env, in BtrfsReplaceInput) (Result, error) {
		usage, err := env.System.Btrfs.Usage(ctx, in.Mount)
		if err != nil {
			if env.Check {
				return Changed(system.Effect{Type: system.EffectStorage, Action: "add-device", Target: in.Mount, Detail: in.Device, Destructive: true}), nil
			}
			return Result{}, err
		}
		var effects []system.Effect
		member := slices.Contains(usage.Devices, kernelDevice(ctx, env.System, in.Device))
		if !member {
			if err := deviceUnused(ctx, env.System, in.Device); err != nil {
				return Result{}, err
			}
			effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "add-device", Target: in.Mount, Detail: in.Device, Destructive: true})
			if !env.Check {
				if err := env.System.Disks.Wipe(ctx, in.Device); err != nil {
					return Result{}, err
				}
				if err := env.System.Btrfs.AddDevice(ctx, in.Mount, in.Device); err != nil {
					return Result{}, err
				}
			}
		}
		if in.Old != "" {
			gone := in.Old == "missing"
			if !gone {
				gone = !slices.Contains(usage.Devices, kernelDevice(ctx, env.System, in.Old))
			}
			disks, err := env.System.Disks.List(ctx)
			if err != nil {
				return Result{}, err
			}
			missing := 0
			for _, d := range usage.Devices {
				if _, ok := system.FindDevice(disks, d); !ok {
					missing++
				}
			}
			switch {
			case in.Old != "missing" && !gone:
				effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "remove-device", Target: in.Mount, Detail: in.Old})
				if !env.Check {
					if err := env.System.Btrfs.RemoveDevice(ctx, in.Mount, in.Old); err != nil {
						return Result{}, err
					}
				}
			case missing > 0:
				effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "remove-device", Target: in.Mount, Detail: "missing"})
				if !env.Check {
					if err := env.System.Btrfs.RemoveDevice(ctx, in.Mount, "missing"); err != nil {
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

// PoolScrubInput schedules a pool's scrub.
type PoolScrubInput struct {
	Pool string `json:"pool" doc:"The pool's name"`
	// Type is btrfs, mdadm or zfs; a parity pool's scrub is SnapRAID's.
	Type     string          `json:"type" enum:"btrfs,mdadm,zfs" doc:"The pool's type"`
	Schedule system.Schedule `json:"schedule" doc:"When the pool is scrubbed"`
	// Off keeps the timer off, as for a pool imported read-only.
	Off bool `json:"off,omitempty" doc:"Keep the schedule off"`
}

func (in PoolScrubInput) units() (map[string][]byte, error) {
	name, svc, err := system.PoolTask{Pool: in.Pool, Kind: "scrub", Type: in.Type}.Unit()
	if err != nil {
		return nil, err
	}
	timer, err := system.ScrubTimer(in.Pool, in.Schedule)
	if err != nil {
		return nil, err
	}
	return map[string][]byte{name: svc, system.ScrubTimerUnit(in.Pool): timer}, nil
}

// Validate implements Input.
func (in PoolScrubInput) Validate() error {
	_, err := in.units()
	return err
}

// EnsurePoolScrub writes the service that scrubs a Btrfs, mdadm or ZFS pool
// and the timer that runs it on schedule.
var EnsurePoolScrub = Register(Def[PoolScrubInput, Result]{
	Name:        "EnsurePoolScrub",
	Summary:     "Schedule a pool's scrub",
	Description: "Writes the service that scrubs a Btrfs or ZFS pool, or checks an mdadm array's redundancy, and the timer that runs it on schedule, and starts the timer.",
	Effects: func(in PoolScrubInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "schedule", Target: system.ScrubTimerUnit(in.Pool)}}
	},
	Run: func(ctx context.Context, env *Env, in PoolScrubInput) (Result, error) {
		files, err := in.units()
		if err != nil {
			return Result{}, err
		}
		effects, err := writeAgentUnits(ctx, env, files)
		if err != nil {
			return Result{}, err
		}
		timers, err := setTimers(ctx, env, []string{system.ScrubTimerUnit(in.Pool)}, !in.Off)
		if err != nil {
			return Result{}, err
		}
		effects = append(effects, timers...)
		if len(effects) == 0 {
			return Unchanged(), nil
		}
		return Changed(effects...), nil
	},
})

// PoolTaskInput starts one of a pool's long tasks.
type PoolTaskInput struct {
	Pool string `json:"pool" doc:"The pool's name"`
	// Task is balance or remove, for a Btrfs pool, or fix or repair, for a
	// parity pool.
	Task string `json:"task" enum:"balance,remove,fix,repair" doc:"balance converts a Btrfs pool's profiles, remove moves the data off one of its disks and takes it out, fix rebuilds a parity pool's disk from its parity, repair rewrites the blocks of a parity pool's files that a sync or a scrub found damaged from its parity"`
	// Profiles are what a balance converts the pool to, and what a removal
	// converts back what the pool wrote with fewer copies while it ran
	// without a disk.
	Profiles system.BtrfsProfiles `json:"profiles,omitzero" doc:"What a balance converts the pool to, and the profiles a removal leaves the pool with"`
	// Before are what a removal converts the pool to before it takes the
	// disk out, as one disk's metadata needs dup.
	Before system.BtrfsProfiles `json:"before,omitzero" doc:"What a removal converts the pool to before it takes the disk out, such as dup metadata for a pool going down to one disk"`
	Disk   string               `json:"disk,omitempty" doc:"What a fix rebuilds, by its SnapRAID name: a data disk's name in the pool, or a parity level such as 2-parity, whose parity it builds anew"`
	Device string               `json:"device,omitempty" doc:"The disk a removal takes out, by its link under /dev/disk, or missing for those that are gone"`
}

func (in PoolTaskInput) task() system.PoolTask {
	t := system.PoolTask{Pool: in.Pool, Kind: in.Task, Profiles: in.Profiles, Before: in.Before, Disk: in.Disk, Device: in.Device, Type: system.PoolBtrfs}
	if in.Task == "fix" || in.Task == "repair" {
		t.Type = system.PoolParity
	}
	return t
}

// Validate implements Input.
func (in PoolTaskInput) Validate() error {
	return in.task().Validate()
}

// fixTask gives a fix the disks it binds to and those it can't reach, from
// the pool's configuration and what is mounted now. The disk it rebuilds
// must be there.
func fixTask(ctx context.Context, env *Env, t system.PoolTask) (system.PoolTask, error) {
	cfg, mounted, missing, err := parityMounts(ctx, env, t.Pool)
	if errors.Is(err, system.ErrNotFound) {
		return t, ErrNotFound.New("op", "StartPoolTask", "reason", "the pool "+t.Pool+" has no parity")
	}
	if err != nil {
		return t, err
	}
	dir, ok := cfg.DataDir(t.Disk)
	if !ok {
		dir, ok = cfg.ParityDir(t.Disk)
	}
	if !ok {
		return t, ErrNotFound.New("op", "StartPoolTask", "reason", "the pool "+t.Pool+" has no disk "+t.Disk)
	}
	if !slices.Contains(mounted, dir) {
		return t, ErrConflict.New("op", "StartPoolTask", "reason", "the disk "+t.Disk+" of the pool "+t.Pool+" isn't mounted at "+dir)
	}
	t.Mounts, t.Missing = mounted, missing
	return t, nil
}

// repairTask gives a repair the disks it binds to, from the pool's
// configuration. Every one of them must be mounted: SnapRAID would take
// the files of one that isn't for lost, and write what it repairs of them
// where nothing keeps it.
func repairTask(ctx context.Context, env *Env, t system.PoolTask) (system.PoolTask, error) {
	_, mounted, missing, err := parityMounts(ctx, env, t.Pool)
	if errors.Is(err, system.ErrNotFound) {
		return t, ErrNotFound.New("op", "StartPoolTask", "reason", "the pool "+t.Pool+" has no parity")
	}
	if err != nil {
		return t, err
	}
	if len(missing) > 0 {
		return t, ErrConflict.New("op", "StartPoolTask", "reason", "a repair needs every disk of the pool "+t.Pool+", and "+strings.Join(missing, ", ")+" isn't mounted")
	}
	t.Mounts = mounted
	return t, nil
}

// StartPoolTask starts a Btrfs pool's balance or the removal of one of its
// disks, or the rebuild of a parity pool's disk or the repair of its
// damaged blocks, in the background.
var StartPoolTask = Register(Def[PoolTaskInput, Result]{
	Name:    "StartPoolTask",
	Summary: "Start a pool's balance, disk removal, rebuild or repair",
	Description: "Writes the service of a long task, converting a Btrfs pool to other profiles, moving the data off one of its disks and taking it out, " +
		"rebuilding a parity pool's disk from its parity, or repairing the blocks of a parity pool's files that a sync or a scrub found damaged, " +
		"and starts it in the background. A task that runs already is left to finish. " +
		"The change that puts the disk in the pool holds the pool's syncs and scrubs with HoldForRebuild first, until the sync after the rebuild lifts that. " +
		"A repair needs every disk of the pool mounted; what the last one noted of how it went goes as the next starts, which notes that anew when it ends.",
	Effects: func(in PoolTaskInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "start", Target: system.PoolTaskUnit(in.Pool, in.Task, in.Disk)}}
	},
	Run: func(ctx context.Context, env *Env, in PoolTaskInput) (Result, error) {
		t := in.task()
		name := system.PoolTaskUnit(t.Pool, t.Kind, t.Disk)
		if st, err := env.System.Units.Status(ctx, name); err != nil {
			return Result{}, err
		} else if st.Active() || st.ActiveState == "activating" {
			return Unchanged(), nil
		}
		var effects []system.Effect
		switch t.Kind {
		case "fix":
			fix, err := fixTask(ctx, env, t)
			switch {
			case err != nil && env.Check && (errors.Is(err, ErrNotFound) || errors.Is(err, ErrConflict)):
				// An earlier step of a plan may set the parity up or
				// mount the disk; the fix itself checks again.
				return Changed(system.Effect{Type: system.EffectFile, Action: "write", Target: system.UnitDir + "/" + name},
					system.Effect{Type: system.EffectService, Action: "start", Target: name}), nil
			case err != nil:
				return Result{}, err
			}
			t = fix
			t.Program = system.FindRacksail(ctx, env.System.Files)
		case "repair":
			repair, err := repairTask(ctx, env, t)
			if err != nil {
				return Result{}, err
			}
			t = repair
			t.Program = system.FindRacksail(ctx, env.System.Files)
			// The note of the last repair goes, so whoever follows this
			// one knows it ended once the note is back.
			note := system.SnapraidNotesDir(t.Pool) + "/" + system.SnapraidRepairNote
			files := env.System.Files.Beneath(system.ParityStateDir)
			if _, err := files.Stat(ctx, note); err == nil {
				effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: note})
			}
			if !env.Check {
				if err := makeParityNotes(ctx, env, t.Pool); err != nil {
					return Result{}, err
				}
				if err := files.Remove(ctx, note); err != nil && !errors.Is(err, system.ErrNotFound) {
					return Result{}, err
				}
			}
		}
		_, content, err := t.Unit()
		if err != nil {
			return Result{}, err
		}
		written, err := writeAgentUnits(ctx, env, map[string][]byte{name: content})
		if err != nil {
			return Result{}, err
		}
		effects = append(append(effects, written...), system.Effect{Type: system.EffectService, Action: "start", Target: name})
		if env.Check {
			return Changed(effects...), nil
		}
		return Changed(effects...), env.System.Tasks.Queue(ctx, name)
	},
})

// poolUnits are every unit the agent renders for a pool, with the fix
// services of its data disks.
func poolUnits(ctx context.Context, env *Env, pool string) ([]string, error) {
	names := []string{
		system.ScrubTimerUnit(pool), system.PoolTaskUnit(pool, "scrub", ""), system.PoolTaskUnit(pool, "balance", ""), system.PoolTaskUnit(pool, "remove", ""),
		system.PoolTaskUnit(pool, "repair", ""), system.MoverUnitName(pool, "timer"), system.MoverUnitName(pool, "service"),
	}
	names = append(names, parityTimers(pool)...)
	names = append(names, system.SnapraidUnitName(pool, "sync", "service"), system.SnapraidUnitName(pool, "scrub", "service"))
	fixes, err := env.System.Units.List(ctx, "racksail-snapraid-"+pool+"-fix-*.service")
	if err != nil {
		return nil, err
	}
	for _, f := range fixes {
		if f.LoadState != "not-found" && !slices.Contains(names, f.Name) {
			names = append(names, f.Name)
		}
	}
	return names, nil
}

// RemovePoolServices removes every service, timer and configuration the
// agent rendered for a pool: its scrub, balance, parity, rebuilds, repairs
// and mover.
var RemovePoolServices = Register(Def[PoolNameInput, Result]{
	Name:    "RemovePoolServices",
	Summary: "Remove a pool's services",
	Description: "Stops and removes the services and timers that scrub, balance, sync, rebuild and repair a pool and move its cache, its SnapRAID configuration " +
		"and what its runs noted. What is on its disks stays.",
	Effects: func(in PoolNameInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "remove", Target: "racksail-*-" + in.Pool + "*"}}
	},
	Run: func(ctx context.Context, env *Env, in PoolNameInput) (Result, error) {
		names, err := poolUnits(ctx, env, in.Pool)
		if err != nil {
			return Result{}, err
		}
		effects, err := removeAgentUnits(ctx, env, names)
		if err != nil {
			return Result{}, err
		}
		removed, err := removeSnapraidConfig(ctx, env, in.Pool)
		if err != nil {
			return Result{}, err
		}
		effects = append(effects, removed...)
		dropped, err := forgetRebuilds(ctx, env, in.Pool)
		if err != nil {
			return Result{}, err
		}
		effects = append(effects, dropped...)
		notes, err := forgetParityNotes(ctx, env, in.Pool)
		if err != nil {
			return Result{}, err
		}
		effects = append(effects, notes...)
		if len(effects) == 0 {
			return Unchanged(), nil
		}
		return Changed(effects...), nil
	},
})

// ReadPoolInput says what to read of a pool.
type ReadPoolInput struct {
	Name string `json:"name" doc:"The pool's name, which is also where it is mounted"`
	Type string `json:"type" enum:"btrfs,mdadm,zfs,parity" doc:"The pool's type"`
	// Members are its disks or partitions, by their links under /dev/disk.
	Members []string `json:"members,omitempty" doc:"The pool's devices, by their links under /dev/disk"`
	// MemberMounts are where a parity pool's disks are mounted.
	MemberMounts []string `json:"memberMounts,omitempty" doc:"Where a parity pool's disks are mounted"`
	// Parity says a parity pool has parity disks, whose state is read.
	Parity bool `json:"parity,omitempty" doc:"Whether the pool has parity"`
	// Caches are directories on other pools where caches a parity pool no
	// longer uses may have left its files, of which ReadPool says which
	// still hold any.
	Caches []string `json:"caches,omitempty" doc:"Directories on other pools, /mnt/racksail/<pool>/.cache/<name>, where caches the parity pool no longer uses may have left its files, to say which still hold any"`
}

// Validate implements Input.
func (in ReadPoolInput) Validate() error {
	if !renderedPoolPattern.MatchString(in.Name) {
		return fmt.Errorf("pool name %q", in.Name)
	}
	switch in.Type {
	case system.PoolBtrfs, system.PoolMD, system.PoolZFS, system.PoolParity:
	default:
		return fmt.Errorf("pool type %q", in.Type)
	}
	if len(in.Members) > 128 || len(in.MemberMounts) > 128 {
		return fmt.Errorf("too many members")
	}
	for _, m := range in.Members {
		if err := checkStable(m); err != nil {
			return err
		}
	}
	for _, m := range in.MemberMounts {
		if err := checkMountPoint(m); err != nil {
			return err
		}
	}
	if len(in.Caches) > 64 {
		return fmt.Errorf("too many caches")
	}
	for _, dir := range in.Caches {
		if err := checkCacheDir(dir, in.Name); err != nil {
			return err
		}
	}
	return nil
}

// checkCacheDir validates the directory a cache in front of the parity
// pool named keeps its files in: /mnt/racksail/<pool>/.cache/<name> on
// another pool.
func checkCacheDir(dir, name string) error {
	if err := cleanAbs(dir); err != nil {
		return err
	}
	pool := path.Dir(path.Dir(dir))
	if path.Base(dir) != name || path.Base(path.Dir(dir)) != ".cache" || path.Dir(pool) != system.DataDisksDir ||
		!renderedPoolPattern.MatchString(path.Base(pool)) || path.Base(pool) == name {
		return fmt.Errorf("a cache of the pool %s keeps its files in %s/<pool>/.cache/%s on another pool, not in %s", name, system.DataDisksDir, name, dir)
	}
	return checkRead(dir)
}

// MemberState is what a pool's device is now.
type MemberState struct {
	Device  string `json:"device" doc:"The device, by its link under /dev/disk"`
	Present bool   `json:"present" doc:"Whether the device is in the server"`
	Kernel  string `json:"kernel,omitempty" doc:"Its kernel path"`
	FSType  string `json:"fsType,omitempty" doc:"What it holds"`
	Label   string `json:"label,omitempty" doc:"Its filesystem's label"`
	UUID    string `json:"uuid,omitempty" doc:"Its filesystem's UUID"`
}

// PoolState is what ReadPool answers.
type PoolState struct {
	Mounted bool            `json:"mounted" doc:"Whether the pool is mounted"`
	Usage   *system.FSUsage `json:"usage,omitempty" doc:"The pool's space"`
	// Members are its devices, and MemberUsage the space of a parity
	// pool's disks.
	Members     []MemberState    `json:"members" doc:"The pool's devices"`
	MemberUsage []system.FSUsage `json:"memberUsage,omitempty" doc:"The space of each of a parity pool's disks"`
	// Btrfs, Array and Zpool are what each type keeps.
	Btrfs *BtrfsState     `json:"btrfs,omitempty" doc:"The Btrfs filesystem's devices, profiles and latest scrub"`
	Array *system.MDArray `json:"array,omitempty" doc:"The software RAID array"`
	Zpool *system.ZPool   `json:"zpool,omitempty" doc:"The ZFS pool"`
	// Importable says a ZFS pool's disks are here but it isn't imported.
	Importable bool          `json:"importable,omitempty" doc:"Whether the ZFS pool is on the disks but not imported"`
	Parity     *ParityReport `json:"parity,omitempty" doc:"The parity's state"`
	// Units are the states of the pool's services and timers.
	Units []system.UnitState `json:"units" doc:"The pool's services and timers"`
	// Removing is the device the service that takes a disk out of a Btrfs
	// pool was last written for.
	Removing string `json:"removing,omitempty" doc:"The device the last removal from a Btrfs pool takes out, by its link under /dev/disk, or missing"`
	// Cached are those of the caches' directories asked about that hold
	// files, and Unread those of them that couldn't be looked through, as
	// when reading a directory in them failed, which count as holding
	// files since what they hold isn't known.
	Cached []string `json:"cached,omitempty" doc:"Which of the caches' directories asked about still hold files"`
	Unread []string `json:"unread,omitempty" doc:"Which of the caches' directories asked about couldn't be looked through, as when reading a directory in them failed: they are among those that hold files, since what they hold isn't known"`
}

// BtrfsState is a Btrfs pool's devices, profiles and latest scrub.
type BtrfsState struct {
	Devices  []string             `json:"devices" doc:"Its devices' kernel paths"`
	Profiles system.BtrfsProfiles `json:"profiles" doc:"Its data and metadata profiles"`
	Scrub    system.ScrubStatus   `json:"scrub" doc:"The latest scrub"`
	// MissingDevices and MissingBytes are its devices that are gone.
	MissingDevices int   `json:"missingDevices,omitempty" doc:"How many of its devices are gone, which it runs without"`
	MissingBytes   int64 `json:"missingBytes,omitempty" doc:"The size of its devices that are gone"`
	// MultipleProfiles says part of it keeps fewer copies than the rest.
	MultipleProfiles bool `json:"multipleProfiles,omitempty" doc:"Whether part of its data or metadata keeps another profile, as what it wrote while it ran without a disk does"`
}

// parityReport reads a parity pool's sync and scrub.
func parityReport(ctx context.Context, env *Env, pool string) (ParityReport, error) {
	return ParityStatus.def.Run(ctx, env, PoolNameInput{Pool: pool})
}

// ReadPool reads what a pool is now: whether it is mounted, its space, its
// devices, what its type keeps of it and its services, and for a parity
// pool which caches it no longer uses still hold its files.
var ReadPool = Register(Def[ReadPoolInput, PoolState]{
	Name:    "ReadPool",
	Summary: "Read a pool's state",
	Description: "Reads whether a pool is mounted, its space, which of its devices are here, its Btrfs filesystem, array or ZFS pool, its parity and its services, " +
		"and which of the directories caches a parity pool no longer uses kept its files in still hold any, and which of those couldn't be looked through.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, in ReadPoolInput) (PoolState, error) {
		out := PoolState{Members: []MemberState{}, Units: []system.UnitState{}}
		mount := system.DataDisksDir + "/" + in.Name
		mounts, err := env.System.Mounts.List(ctx)
		if err != nil {
			return out, err
		}
		for _, m := range mounts {
			if m.Target == mount {
				out.Mounted = true
			}
		}
		if out.Mounted {
			u, err := env.System.Mounts.Usage(ctx, mount)
			if err != nil {
				return out, err
			}
			out.Usage = &u
		}
		disks, err := env.System.Disks.List(ctx)
		if err != nil {
			return out, err
		}
		for _, m := range in.Members {
			st := MemberState{Device: m}
			if d, ok := system.FindDevice(disks, m); ok {
				st.Present, st.Kernel, st.FSType, st.Label, st.UUID = true, d.Path(), d.FSType(), labelOf(d), d.UUID()
			} else if volumes, err := findCrypt(ctx, env.System, m); err != nil {
				return out, err
			} else if len(volumes) == 1 {
				v := volumes[0].Volume
				st.Present, st.Kernel, st.FSType, st.Label, st.UUID = true, v.Path, v.FSType, v.Label, v.UUID
			}
			out.Members = append(out.Members, st)
		}
		for _, mp := range in.MemberMounts {
			if u, err := env.System.Mounts.Usage(ctx, mp); err == nil {
				out.MemberUsage = append(out.MemberUsage, u)
			} else if !errors.Is(err, system.ErrNotFound) {
				return out, err
			}
		}
		switch in.Type {
		case system.PoolBtrfs:
			if out.Mounted {
				usage, err := env.System.Btrfs.Usage(ctx, mount)
				if err != nil {
					return out, err
				}
				scrub, err := env.System.Btrfs.ScrubStatus(ctx, mount)
				if err != nil {
					return out, err
				}
				out.Btrfs = &BtrfsState{Devices: usage.Devices, Profiles: usage.BtrfsProfiles, Scrub: scrub, MissingDevices: usage.MissingDevices, MissingBytes: usage.MissingBytes, MultipleProfiles: usage.MultipleProfiles}
			}
		case system.PoolMD:
			arrays, err := runningArrays(ctx, env)
			if err != nil {
				return out, err
			}
			if i := slices.IndexFunc(arrays, func(a system.MDArray) bool { return a.Name == in.Name }); i >= 0 {
				out.Array = &arrays[i]
			}
		case system.PoolZFS:
			st, err := env.System.ZFS.Status(ctx)
			if err != nil {
				return out, err
			}
			if st.Installed && st.Loaded {
				pools, err := env.System.ZFS.Pools(ctx)
				if err != nil {
					return out, err
				}
				if i := slices.IndexFunc(pools, func(p system.ZPool) bool { return p.Name == in.Name }); i >= 0 {
					out.Zpool = &pools[i]
				} else if importable, err := env.System.ZFS.Importable(ctx); err == nil {
					out.Importable = slices.ContainsFunc(importable, func(p system.ZPool) bool { return p.Name == in.Name })
				}
			}
		case system.PoolParity:
			if in.Parity {
				r, err := parityReport(ctx, env, in.Name)
				if err != nil {
					return out, err
				}
				out.Parity = &r
			}
		}
		names, err := poolUnits(ctx, env, in.Name)
		if err != nil {
			return out, err
		}
		for _, n := range names {
			st, err := env.System.Units.Status(ctx, n)
			if err != nil {
				return out, err
			}
			if st.LoadState != "not-found" {
				out.Units = append(out.Units, st)
			}
		}
		if in.Type == system.PoolBtrfs {
			unit, err := env.System.Units.ReadUnit(ctx, system.PoolTaskUnit(in.Name, "remove", ""))
			switch {
			case err == nil:
				out.Removing = system.RemovalDevice(unit)
			case !errors.Is(err, system.ErrNotFound):
				return out, err
			}
		}
		for _, dir := range in.Caches {
			files, err := beneath(env, dir, true)
			if err != nil {
				return out, err
			}
			held, err := holdsFiles(ctx, files, dir)
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			if held {
				out.Cached = append(out.Cached, dir)
			}
			if err != nil {
				out.Unread = append(out.Unread, dir)
			}
		}
		return out, nil
	},
})

// maxCacheDirs bounds how many directories holdsFiles looks through.
const maxCacheDirs = 200000

// holdsFiles reports whether a cache's directory holds anything but
// directories, which are all the mover's rsync leaves of what it moved. A
// directory that isn't there holds nothing. One that can't be looked
// through in full counts as holding files, so what it holds is never left
// behind: with an error when reading a directory in it failed, and without
// one when more than maxCacheDirs directories are below it, which only a
// cache the mover hasn't been through yet has, since it removes those it
// empties in a cache the pool no longer uses.
func holdsFiles(ctx context.Context, files system.Files, dir string) (bool, error) {
	info, err := files.Stat(ctx, dir)
	switch {
	case errors.Is(err, system.ErrNotFound) || err == nil && !info.IsDir():
		return false, nil
	case err != nil:
		return true, err
	}
	pending, seen := []string{dir}, 0
	for len(pending) > 0 {
		if err := ctx.Err(); err != nil {
			return true, err
		}
		d := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		entries, err := files.ReadDir(ctx, d)
		if errors.Is(err, system.ErrNotFound) && d != dir {
			// The mover removed it since its parent was read.
			continue
		}
		if err != nil {
			return true, err
		}
		for _, e := range entries {
			if !e.Mode.IsDir() {
				return true, nil
			}
			if seen++; seen > maxCacheDirs {
				return true, nil
			}
			pending = append(pending, e.Path)
		}
	}
	return false, nil
}

// ReadVolumeInput says what to read of a volume.
type ReadVolumeInput struct {
	// Type is the pool's: btrfs, zfs, or dir for a plain directory.
	Type string `json:"type" enum:"btrfs,zfs,dir" doc:"How the volume is kept: a Btrfs subvolume, a ZFS dataset or a directory"`
	Path string `json:"path" doc:"Where the volume is"`
	// Dataset is a ZFS volume's.
	Dataset string `json:"dataset,omitempty" doc:"A ZFS volume's dataset"`
	// Mount and SnapshotDir are a Btrfs volume's pool's mount point and
	// where its snapshots go.
	Mount       string `json:"mount,omitempty" doc:"Where a Btrfs volume's pool is mounted"`
	SnapshotDir string `json:"snapshotDir,omitempty" doc:"Where a Btrfs volume's snapshots go"`
}

// Validate implements Input.
func (in ReadVolumeInput) Validate() error {
	if err := checkRead(in.Path); err != nil {
		return err
	}
	switch in.Type {
	case "btrfs":
		if err := checkMountPoint(in.Mount); err != nil {
			return err
		}
		return checkRead(in.SnapshotDir)
	case "zfs":
		if !system.ValidZDataset(in.Dataset) {
			return fmt.Errorf("dataset %q", in.Dataset)
		}
	case "dir":
	default:
		return fmt.Errorf("volume type %q", in.Type)
	}
	return nil
}

// VolumeSnapshotInfo is a snapshot of a volume.
type VolumeSnapshotInfo struct {
	Name      string    `json:"name" doc:"The snapshot's name"`
	Created   time.Time `json:"created,omitzero" doc:"When it was taken"`
	SizeBytes int64     `json:"sizeBytes,omitempty" doc:"What keeping it takes, in bytes"`
}

// VolumeState is what ReadVolume answers.
type VolumeState struct {
	Exists     bool                 `json:"exists" doc:"Whether the volume is there"`
	UsedBytes  int64                `json:"usedBytes" doc:"What its data takes, in bytes"`
	QuotaBytes int64                `json:"quotaBytes,omitempty" doc:"Its quota in bytes"`
	Snapshots  []VolumeSnapshotInfo `json:"snapshots" doc:"Its snapshots, oldest first"`
}

// ReadVolume reads a volume's space, quota and snapshots.
var ReadVolume = Register(Def[ReadVolumeInput, VolumeState]{
	Name:        "ReadVolume",
	Summary:     "Read a volume's state",
	Description: "Reads whether a volume, a Btrfs subvolume, a ZFS dataset or a directory on a pool, is there, what it takes, its quota and its snapshots.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *Env, in ReadVolumeInput) (VolumeState, error) {
		out := VolumeState{Snapshots: []VolumeSnapshotInfo{}}
		switch in.Type {
		case "zfs":
			usable, err := zfsUsable(ctx, env, "ReadVolume")
			if err != nil || !usable {
				return out, nil
			}
			pool, _, _ := strings.Cut(in.Dataset, "/")
			all, err := env.System.ZFS.Datasets(ctx, pool)
			if err != nil {
				return out, nil
			}
			i := slices.IndexFunc(all, func(d system.ZDataset) bool { return d.Name == in.Dataset })
			if i < 0 {
				return out, nil
			}
			out.Exists, out.UsedBytes, out.QuotaBytes = true, all[i].UsedBytes, all[i].QuotaBytes
			snaps, err := env.System.ZFS.Snapshots(ctx, in.Dataset)
			if err != nil {
				return out, err
			}
			for _, s := range snaps {
				out.Snapshots = append(out.Snapshots, VolumeSnapshotInfo{Name: s.Name, Created: s.Created, SizeBytes: s.UsedBytes})
			}
			return out, nil
		}
		files, err := beneath(env, in.Path, true)
		if err != nil {
			return out, err
		}
		info, err := files.Stat(ctx, in.Path)
		if errors.Is(err, system.ErrNotFound) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out.Exists = info.IsDir()
		if in.Type != "btrfs" || !out.Exists {
			return out, nil
		}
		if q, err := env.System.Btrfs.Quota(ctx, in.Path); err == nil {
			out.UsedBytes, out.QuotaBytes = q.ReferencedBytes, q.LimitBytes
		}
		svs, err := env.System.Btrfs.Subvolumes(ctx, in.Mount)
		if err != nil {
			return out, nil
		}
		for _, sv := range svs {
			if path.Dir(sv.Path) == in.SnapshotDir {
				out.Snapshots = append(out.Snapshots, VolumeSnapshotInfo{Name: path.Base(sv.Path), Created: sv.CreatedAt})
			}
		}
		slices.SortFunc(out.Snapshots, func(a, b VolumeSnapshotInfo) int { return a.Created.Compare(b.Created) })
		return out, nil
	},
})
