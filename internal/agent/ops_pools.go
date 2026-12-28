package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// Operations for the pools the storage module manages: software RAID
// arrays, ZFS pools, the mounts that put pools under /mnt/racksail, parity
// pools with SnapRAID and mergerfs, spin-down, cache movers, disk
// monitoring and burn-in tests. Every one renders what it writes itself,
// from typed input, since what it runs runs as root.

// Packages the operations need, which the storage module installs the
// first time something needs them.
const (
	mdadmPackage    = "mdadm"
	zfsPackage      = "zfsutils-linux"
	snapraidPackage = "snapraid"
	mergerfsPackage = "mergerfs"
	hdIdlePackage   = "hd-idle"
	rsyncPackage    = "rsync"
)

// packageInstalled reports whether a package is installed.
func packageInstalled(ctx context.Context, env *Env, name string) (bool, error) {
	found, err := env.System.Packages.Installed(ctx, name)
	return len(found) > 0, err
}

// needPackage refuses an operation whose program isn't installed. In check
// mode an earlier step of the same plan may still install it, so it
// passes.
func needPackage(ctx context.Context, env *Env, op, name string) error {
	if env.Check {
		return nil
	}
	ok, err := packageInstalled(ctx, env, name)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound.New("op", op, "reason", name+" isn't installed")
	}
	return nil
}

// runningArrays lists the arrays the kernel runs, none while mdadm isn't
// installed.
func runningArrays(ctx context.Context, env *Env) ([]system.MDArray, error) {
	if ok, err := packageInstalled(ctx, env, mdadmPackage); err != nil || !ok {
		return []system.MDArray{}, err
	}
	return env.System.RAID.Arrays(ctx)
}

// writeManagedFile writes a file the agent renders under a root it owns,
// such as mdadm's or SnapRAID's configuration, reached without following
// links, and records it for drift. It reports whether the file changed.
func writeManagedFile(ctx context.Context, env *Env, root, file string, content []byte, mode fs.FileMode) (bool, error) {
	files := env.System.Files.Beneath(root)
	if current, err := files.ReadFile(ctx, file, int64(len(content))+1); err == nil && bytes.Equal(current, content) {
		env.remember(ctx, ledgerFile, file, content)
		return false, nil
	} else if err != nil && !errors.Is(err, system.ErrNotFound) && !errors.Is(err, system.ErrTooLarge) {
		return false, err
	}
	if env.Check {
		return true, nil
	}
	for dir := path.Dir(file); dir != root && strings.HasPrefix(dir, root+"/"); dir = path.Dir(dir) {
		if _, err := files.Stat(ctx, dir); errors.Is(err, system.ErrNotFound) {
			if err := makeDirs(ctx, files, root, dir); err != nil {
				return false, err
			}
			break
		}
	}
	if err := files.WriteFile(ctx, file, content, mode, system.Owner{}); err != nil {
		return false, err
	}
	env.remember(ctx, ledgerFile, file, content)
	return true, nil
}

// makeDirs creates dir and what is missing above it, below root.
func makeDirs(ctx context.Context, files system.Files, root, dir string) error {
	var missing []string
	for d := dir; d != root && strings.HasPrefix(d, root+"/"); d = path.Dir(d) {
		if _, err := files.Stat(ctx, d); err == nil {
			break
		}
		missing = append([]string{d}, missing...)
	}
	for _, d := range missing {
		if err := files.Mkdir(ctx, d, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			return err
		}
	}
	return nil
}

// removeManagedFile removes a file the agent rendered, reporting whether
// it was there.
func removeManagedFile(ctx context.Context, env *Env, root, file string) (bool, error) {
	files := env.System.Files.Beneath(root)
	if _, err := files.Stat(ctx, file); errors.Is(err, system.ErrNotFound) {
		env.forget(ctx, file)
		return false, nil
	} else if err != nil {
		return false, err
	}
	if env.Check {
		return true, nil
	}
	if err := files.Remove(ctx, file); err != nil && !errors.Is(err, system.ErrNotFound) {
		return false, err
	}
	env.forget(ctx, file)
	return true, nil
}

// devicesUnused checks every device a new array or pool takes.
func devicesUnused(ctx context.Context, env *Env, devices []string) error {
	for _, d := range devices {
		if err := deviceUnused(ctx, env.System, d); err != nil {
			if env.Check && errors.Is(err, system.ErrNotFound) {
				// An earlier step may still create the device, such as a
				// partition of a disk it partitions.
				continue
			}
			return err
		}
	}
	return nil
}

// ArrayList is what ListArrays answers.
type ArrayList struct {
	Running []system.MDArray `json:"running" doc:"The arrays the kernel runs"`
	Foreign []system.MDArray `json:"foreign" doc:"Arrays whose members are here but which aren't running, such as one moved in from another server"`
}

// ListArrays lists software RAID arrays.
var ListArrays = Register(Def[Empty, ArrayList]{
	Name:        "ListArrays",
	Summary:     "List software RAID arrays",
	Description: "Lists the arrays the kernel runs, and those whose disks carry their superblocks but don't run, such as an array moved in from another server. Nothing is listed until mdadm is installed.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *Env, _ Empty) (ArrayList, error) {
		out := ArrayList{Running: []system.MDArray{}, Foreign: []system.MDArray{}}
		ok, err := packageInstalled(ctx, env, mdadmPackage)
		if err != nil || !ok {
			return out, err
		}
		if out.Running, err = env.System.RAID.Arrays(ctx); err != nil {
			return out, err
		}
		out.Foreign, err = env.System.RAID.Foreign(ctx)
		return out, err
	},
})

// CreateArrayInput is an array to create.
type CreateArrayInput struct {
	Array system.MDCreate `json:"array"`
}

// Validate implements Input.
func (in CreateArrayInput) Validate() error { return in.Array.Validate() }

// ensureMDConfig writes the line that names an array at every boot.
func ensureMDConfig(ctx context.Context, env *Env, name, uuid string) (bool, error) {
	content, err := system.MDConfig(name, uuid)
	if err != nil {
		return false, err
	}
	return writeManagedFile(ctx, env, "/etc", system.MDConfigPath(name), content, 0o644)
}

// CreateArray creates a software RAID array from unused disks.
var CreateArray = Register(Def[CreateArrayInput, Result]{
	Name:    "CreateArray",
	Summary: "Create a software RAID array",
	Description: "Creates an mdadm array of RAID 1, 5, 6 or 10 from disks nothing uses, which destroys what is on them, and names it at every boot. " +
		"The array's UUID is given, so its link under /dev/disk is known before it exists. Creating an array that runs already does nothing.",
	Effects: func(in CreateArrayInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "create-array", Target: "/dev/md/" + in.Array.Name, Detail: in.Array.Level + " of " + strings.Join(in.Array.Devices, ", "), Destructive: true}}
	},
	Run: func(ctx context.Context, env *Env, in CreateArrayInput) (Result, error) {
		arrays, err := runningArrays(ctx, env)
		if err != nil {
			return Result{}, err
		}
		for _, a := range arrays {
			switch {
			case a.UUID == in.Array.UUID:
				changed, err := ensureMDConfig(ctx, env, in.Array.Name, in.Array.UUID)
				if err != nil || !changed {
					return Unchanged(), err
				}
				return Changed(system.Effect{Type: system.EffectFile, Action: "write", Target: system.MDConfigPath(in.Array.Name)}), nil
			case a.Name == in.Array.Name:
				return Result{}, ErrConflict.New("op", "CreateArray", "reason", "another array is called "+a.Name)
			}
		}
		if err := devicesUnused(ctx, env, in.Array.Devices); err != nil {
			return Result{}, err
		}
		if err := needPackage(ctx, env, "CreateArray", mdadmPackage); err != nil {
			return Result{}, err
		}
		effects := []system.Effect{
			{Type: system.EffectStorage, Action: "create-array", Target: "/dev/md/" + in.Array.Name, Detail: in.Array.Level + " of " + strings.Join(in.Array.Devices, ", "), Destructive: true},
			{Type: system.EffectFile, Action: "write", Target: system.MDConfigPath(in.Array.Name)},
		}
		if env.Check {
			return Changed(effects...), nil
		}
		if err := env.System.RAID.Create(ctx, in.Array); err != nil {
			return Result{}, err
		}
		if _, err := ensureMDConfig(ctx, env, in.Array.Name, in.Array.UUID); err != nil {
			return Result{}, err
		}
		return Changed(effects...), nil
	},
})

// AssembleArrayInput starts an array that isn't running.
type AssembleArrayInput struct {
	UUID string `json:"uuid" doc:"The array's UUID, as mdadm writes it"`
	// Name is what to call it here; the name it carries when empty.
	Name     string `json:"name,omitempty" doc:"What to call the array here"`
	ReadOnly bool   `json:"readOnly,omitempty" doc:"Run it read-only, so nothing on it changes"`
}

// Validate implements Input.
func (in AssembleArrayInput) Validate() error {
	if !system.ValidMDUUID(in.UUID) {
		return fmt.Errorf("array UUID %q", in.UUID)
	}
	if in.Name != "" && !system.ValidMDName(in.Name) {
		return fmt.Errorf("array name %q", in.Name)
	}
	return nil
}

// AssembleArray starts an array from the disks that carry it, such as one
// moved in from another server, read-only when asked, or switches a
// running one between read-only and read-write.
var AssembleArray = Register(Def[AssembleArrayInput, Result]{
	Name:    "AssembleArray",
	Summary: "Start a software RAID array from its disks",
	Description: "Assembles an mdadm array that isn't running from the disks that carry its UUID, read-only when asked, and names it at every boot. " +
		"For an array that runs already, it only switches it between read-only and read-write.",
	Effects: func(in AssembleArrayInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "assemble-array", Target: in.UUID, Detail: in.Name}}
	},
	Run: func(ctx context.Context, env *Env, in AssembleArrayInput) (Result, error) {
		arrays, err := runningArrays(ctx, env)
		if err != nil {
			return Result{}, err
		}
		if p, err := dataPool(ctx, env.System); err != nil {
			return Result{}, err
		} else if p != nil && p.Array == in.UUID {
			// The server's own data is on it, which it writes to even when
			// the rest of the pool is read-only.
			in.ReadOnly = false
		}
		var effects []system.Effect
		if i := slices.IndexFunc(arrays, func(a system.MDArray) bool { return a.UUID == in.UUID }); i >= 0 {
			a := arrays[i]
			name := a.Name
			if a.ReadOnly != in.ReadOnly {
				effects = append(effects, system.Effect{Type: system.EffectStorage, Action: map[bool]string{true: "read-only", false: "read-write"}[in.ReadOnly], Target: "/dev/md/" + name})
				if !env.Check {
					if err := env.System.RAID.SetReadOnly(ctx, name, in.ReadOnly); err != nil {
						return Result{}, err
					}
				}
			}
			changed, err := ensureMDConfig(ctx, env, name, in.UUID)
			if err != nil {
				return Result{}, err
			}
			if changed {
				effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: system.MDConfigPath(name)})
			}
			if len(effects) == 0 {
				return Unchanged(), nil
			}
			return Changed(effects...), nil
		}
		if err := needPackage(ctx, env, "AssembleArray", mdadmPackage); err != nil {
			return Result{}, err
		}
		name := in.Name
		if ok, _ := packageInstalled(ctx, env, mdadmPackage); ok {
			foreign, err := env.System.RAID.Foreign(ctx)
			if err != nil {
				return Result{}, err
			}
			i := slices.IndexFunc(foreign, func(a system.MDArray) bool { return a.UUID == in.UUID })
			if i < 0 {
				return Result{}, ErrNotFound.New("op", "AssembleArray", "reason", "no disks here carry the array "+in.UUID)
			}
			if name == "" {
				name = foreign[i].Name
			}
		}
		if name == "" {
			name = "imported"
		}
		effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "assemble-array", Target: "/dev/md/" + name, Detail: in.UUID},
			system.Effect{Type: system.EffectFile, Action: "write", Target: system.MDConfigPath(name)})
		if env.Check {
			return Changed(effects...), nil
		}
		if err := env.System.RAID.Assemble(ctx, in.UUID, name, in.ReadOnly); err != nil {
			return Result{}, err
		}
		if _, err := ensureMDConfig(ctx, env, name, in.UUID); err != nil {
			return Result{}, err
		}
		return Changed(effects...), nil
	},
})

// ArrayNameInput names an array.
type ArrayNameInput struct {
	Name string `json:"name" doc:"The array's name"`
}

// Validate implements Input.
func (in ArrayNameInput) Validate() error {
	if !system.ValidMDName(in.Name) {
		return fmt.Errorf("array name %q", in.Name)
	}
	return nil
}

// StopArray stops an array that nothing has mounted and stops naming it at
// boot. Its disks keep their data, so it can be assembled again.
var StopArray = Register(Def[ArrayNameInput, Result]{
	Name:        "StopArray",
	Summary:     "Stop a software RAID array",
	Description: "Stops an mdadm array that isn't mounted and removes the line that named it at boot. The data stays on its disks, which can be assembled again.",
	Effects: func(in ArrayNameInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "stop-array", Target: "/dev/md/" + in.Name}}
	},
	Run: func(ctx context.Context, env *Env, in ArrayNameInput) (Result, error) {
		arrays, err := runningArrays(ctx, env)
		if err != nil {
			return Result{}, err
		}
		var effects []system.Effect
		if i := slices.IndexFunc(arrays, func(a system.MDArray) bool { return a.Name == in.Name }); i >= 0 {
			mounts, err := env.System.Mounts.List(ctx)
			if err != nil {
				return Result{}, err
			}
			for _, m := range mounts {
				if m.Source == arrays[i].Device {
					return Result{}, ErrConflict.New("op", "StopArray", "reason", "the array is mounted at "+m.Target)
				}
			}
			effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "stop-array", Target: "/dev/md/" + in.Name})
			if !env.Check {
				if err := env.System.RAID.Stop(ctx, in.Name); err != nil {
					return Result{}, err
				}
			}
		}
		removed, err := removeManagedFile(ctx, env, "/etc", system.MDConfigPath(in.Name))
		if err != nil {
			return Result{}, err
		}
		if removed {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: system.MDConfigPath(in.Name)})
		}
		if len(effects) == 0 {
			return Unchanged(), nil
		}
		return Changed(effects...), nil
	},
})

// ChangeArrayInput changes a running array.
type ChangeArrayInput struct {
	Name string `json:"name" doc:"The array's name"`
	// Action is add, remove, replace, grow, check, repair or idle.
	Action string `json:"action" enum:"add,remove,replace,grow,check,repair,idle" doc:"What to do: add, remove or replace a member, grow the array, check or repair its redundancy, or stop a check"`
	// Device is the member to add, remove or replace.
	Device string `json:"device,omitempty" doc:"The member to add, remove or replace, by its link under /dev/disk"`
	// With is the disk that replaces Device.
	With string `json:"with,omitempty" doc:"The disk that replaces the member"`
	// Devices and Level are what grow makes of the array.
	Devices int    `json:"devices,omitempty" doc:"How many active members the array grows to"`
	Level   string `json:"level,omitempty" doc:"The RAID level the array grows to"`
}

// Validate implements Input.
func (in ChangeArrayInput) Validate() error {
	if !system.ValidMDName(in.Name) {
		return fmt.Errorf("array name %q", in.Name)
	}
	switch in.Action {
	case "add", "remove":
		return checkStable(in.Device)
	case "replace":
		if err := checkStable(in.Device); err != nil {
			return err
		}
		return checkStable(in.With)
	case "grow":
		if in.Devices < 2 || in.Devices > 64 || (in.Level != "" && system.MDMinDevices(in.Level) == 0) {
			return fmt.Errorf("an array grows to between 2 and 64 members of a RAID level")
		}
		return nil
	case "check", "repair", "idle":
		return nil
	}
	return fmt.Errorf("array action %q", in.Action)
}

func checkStable(dev string) error {
	if !system.StableDevicePath(dev) {
		return fmt.Errorf("device %q must be named by its link under /dev/disk", dev)
	}
	return nil
}

// memberOf reports whether a device is a member of an array.
func memberOf(ctx context.Context, env *Env, a system.MDArray, dev string) bool {
	kernel := kernelDevice(ctx, env.System, dev)
	return slices.ContainsFunc(a.Members, func(m system.MDMember) bool { return m.Device == kernel && m.State != "faulty" })
}

// membersInUse counts the members that hold a place in an array.
func membersInUse(a system.MDArray) int {
	n := 0
	for _, m := range a.Members {
		if m.Slot >= 0 && m.State != "faulty" && m.State != "spare" {
			n++
		}
	}
	return n
}

// ChangeArray adds, removes or replaces a member of a running array, grows
// it, or checks its redundancy.
var ChangeArray = Register(Def[ChangeArrayInput, Result]{
	Name:    "ChangeArray",
	Summary: "Change a software RAID array",
	Description: "Adds a disk to a running mdadm array, as a spare or in the place of a missing member, takes a member out, replaces one onto a new disk " +
		"without losing redundancy, grows the array to more members or another level, closes the empty place a mirror's member left, " +
		"or starts or stops a check of its redundancy. " +
		"Disks that join are destroyed first; a member is only taken out while the array keeps its data without it.",
	Effects: func(in ChangeArrayInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "array-" + in.Action, Target: "/dev/md/" + in.Name, Detail: strings.TrimSpace(in.Device + " " + in.With), Destructive: in.Action == "add" || in.Action == "replace"}}
	},
	Run: func(ctx context.Context, env *Env, in ChangeArrayInput) (Result, error) {
		arrays, err := runningArrays(ctx, env)
		if err != nil {
			return Result{}, err
		}
		i := slices.IndexFunc(arrays, func(a system.MDArray) bool { return a.Name == in.Name })
		if i < 0 {
			if env.Check {
				return Changed(system.Effect{Type: system.EffectStorage, Action: "array-" + in.Action, Target: "/dev/md/" + in.Name}), nil
			}
			return Result{}, ErrNotFound.New("op", "ChangeArray", "reason", "no array called "+in.Name+" runs")
		}
		a := arrays[i]
		effect := system.Effect{Type: system.EffectStorage, Action: "array-" + in.Action, Target: "/dev/md/" + in.Name, Detail: strings.TrimSpace(in.Device + " " + in.With)}
		var do func() error
		switch in.Action {
		case "add":
			if memberOf(ctx, env, a, in.Device) {
				return Unchanged(), nil
			}
			if err := deviceUnused(ctx, env.System, in.Device); err != nil {
				return Result{}, err
			}
			effect.Destructive = true
			do = func() error { return env.System.RAID.Add(ctx, in.Name, in.Device) }
		case "remove":
			if !memberOf(ctx, env, a, in.Device) {
				return Unchanged(), nil
			}
			if a.Degraded && system.MDRedundancy(a.Level, a.RaidDevices) <= 1 {
				return Result{}, ErrConflict.New("op", "ChangeArray", "reason", "the array is degraded already, and would lose its data without "+in.Device)
			}
			do = func() error { return env.System.RAID.Remove(ctx, in.Name, in.Device) }
		case "replace":
			if memberOf(ctx, env, a, in.With) && !memberOf(ctx, env, a, in.Device) {
				return Unchanged(), nil
			}
			if !memberOf(ctx, env, a, in.Device) {
				return Result{}, ErrNotFound.New("op", "ChangeArray", "reason", in.Device+" isn't a member of "+in.Name)
			}
			if err := deviceUnused(ctx, env.System, in.With); err != nil {
				return Result{}, err
			}
			effect.Destructive = true
			do = func() error { return env.System.RAID.Replace(ctx, in.Name, in.Device, in.With) }
		case "grow":
			if a.RaidDevices == in.Devices && (in.Level == "" || in.Level == a.Level) {
				return Unchanged(), nil
			}
			if in.Devices < a.RaidDevices {
				// A mirror can close the slot a member left; any other
				// level would have to fit its data onto fewer disks.
				if a.Level != "raid1" || (in.Level != "" && in.Level != a.Level) {
					return Result{}, ErrConflict.New("op", "ChangeArray", "reason", "only a mirror gives up members; other arrays only grow")
				}
				// A step before this one in the same change may take the
				// member out, so a preview doesn't count them yet.
				if n := membersInUse(a); n > in.Devices && !env.Check {
					return Result{}, ErrConflict.New("op", "ChangeArray", "reason", fmt.Sprintf("the mirror still has %d disks in use; take one out first", n))
				}
			}
			do = func() error { return env.System.RAID.Grow(ctx, in.Name, in.Devices, in.Level) }
		case "check", "repair":
			if a.SyncAction == in.Action {
				return Unchanged(), nil
			}
			if a.SyncAction != "" && a.SyncAction != "idle" {
				return Result{}, ErrConflict.New("op", "ChangeArray", "reason", "the array is busy with a "+a.SyncAction)
			}
			do = func() error { return env.System.RAID.Action(ctx, in.Name, in.Action) }
		case "idle":
			if a.SyncAction != "check" && a.SyncAction != "repair" {
				return Unchanged(), nil
			}
			do = func() error { return env.System.RAID.Action(ctx, in.Name, "idle") }
		}
		if env.Check {
			return Changed(effect), nil
		}
		return Changed(effect), do()
	},
})

// ArrayFilesystemInput names an array and where the filesystem on it is
// mounted.
type ArrayFilesystemInput struct {
	Name  string `json:"name" doc:"The array's name, as under /dev/md"`
	Mount string `json:"mount" doc:"Where the filesystem on the array is mounted, /mnt/racksail/<name>"`
}

// Validate implements Input.
func (in ArrayFilesystemInput) Validate() error {
	if !system.ValidMDName(in.Name) {
		return fmt.Errorf("array name %q", in.Name)
	}
	return checkMountPoint(in.Mount)
}

// filesystemSlack is room a filesystem leaves at the end of its array by
// rounding to its own blocks and groups, which isn't worth growing into.
const filesystemSlack = 64 << 20

// GrowArrayFilesystem grows the filesystem on an array once the array grew
// onto another member, so the space it gained can be used.
var GrowArrayFilesystem = Register(Def[ArrayFilesystemInput, Result]{
	Name:    "GrowArrayFilesystem",
	Summary: "Grow the filesystem on an array",
	Description: "Grows the XFS or ext4 filesystem on an array to fill it, once the array grew onto another member and finished reshaping. " +
		"Does nothing while the array reshapes, when it is read-only, or when the filesystem fills it already.",
	Effects: func(in ArrayFilesystemInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "grow-filesystem", Target: in.Name, Detail: in.Mount}}
	},
	Run: func(ctx context.Context, env *Env, in ArrayFilesystemInput) (Result, error) {
		arrays, err := env.System.RAID.Arrays(ctx)
		if err != nil {
			return Result{}, err
		}
		i := slices.IndexFunc(arrays, func(a system.MDArray) bool { return a.Name == in.Name })
		if i < 0 {
			return Result{}, ErrNotFound.New("op", "GrowArrayFilesystem", "reason", "there is no running array "+in.Name)
		}
		if a := arrays[i]; a.ReadOnly || a.SyncAction == "reshape" {
			return Unchanged(), nil
		}
		room, err := env.System.RAID.FilesystemRoom(ctx, in.Name, in.Mount)
		if err != nil {
			return Result{}, err
		}
		if room < filesystemSlack {
			return Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "grow-filesystem", Target: in.Name, Detail: in.Mount}
		if env.Check {
			return Changed(effect), nil
		}
		return Changed(effect), env.System.RAID.GrowFilesystem(ctx, in.Name, in.Mount)
	},
})

// ClearArrayMember removes the md superblock from a disk that left its
// array, so it can be used again.
var ClearArrayMember = Register(Def[DeviceInput, Result]{
	Name:    "ClearArrayMember",
	Summary: "Clear a disk's RAID superblock",
	Description: "Removes the md superblock from a disk that no running array uses, as when the array it belonged to was removed, " +
		"so nothing assembles it again. Disks without one are left as they are.",
	Effects: func(in DeviceInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "clear-superblock", Target: in.Device, Destructive: true}}
	},
	Run: func(ctx context.Context, env *Env, in DeviceInput) (Result, error) {
		disks, err := env.System.Disks.List(ctx)
		if err != nil {
			return Result{}, err
		}
		dev, ok := system.FindDevice(disks, in.Device)
		if !ok {
			return Result{}, ErrNotFound.New("op", "ClearArrayMember", "reason", in.Device+" isn't a disk of this server")
		}
		if dev.FSType() != "linux_raid_member" {
			return Unchanged(), nil
		}
		if err := deviceUnused(ctx, env.System, in.Device); err != nil {
			return Result{}, err
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "clear-superblock", Target: in.Device, Destructive: true}
		if env.Check {
			return Changed(effect), nil
		}
		return Changed(effect), env.System.RAID.Zero(ctx, in.Device)
	},
})

// ZFS

// zfsUsable refuses ZFS work while the tools or the kernel module aren't
// there, saying why. In check mode, where an earlier step may install
// them, only a module Secure Boot keeps out is refused.
func zfsUsable(ctx context.Context, env *Env, op string) (bool, error) {
	st, err := zfsStatus(ctx, env)
	if err != nil {
		return false, err
	}
	switch {
	case st.Installed && st.Loaded:
		return true, nil
	case st.Installed && st.SecureBoot && !st.KeyEnrolled:
		return false, ErrConflict.New("op", op, "reason", zfsKeyReason(st))
	case env.Check:
		return false, nil
	case !st.Installed:
		return false, ErrNotFound.New("op", op, "reason", "ZFS isn't installed")
	case st.Kernel != "" && !st.ModuleFor(st.Kernel) && !st.ModuleFor(st.NextKernel()):
		return false, ErrConflict.New("op", op, "reason", "the ZFS module isn't compiled for the kernel "+st.Kernel+"; set a ZFS pool up again to compile it")
	}
	return false, ErrConflict.New("op", op, "reason", "the ZFS module isn't loaded; restart the server to load it")
}

// importedPools lists the imported pools, none while ZFS can't be used.
func importedPools(ctx context.Context, env *Env) ([]system.ZPool, error) {
	st, err := env.System.ZFS.Status(ctx)
	if err != nil || !st.Installed || !st.Loaded {
		return []system.ZPool{}, err
	}
	return env.System.ZFS.Pools(ctx)
}

// ZFSState is what ZFSStatus answers.
type ZFSState struct {
	system.ZFSStatus
	Pools      []system.ZPool `json:"pools" doc:"The imported pools"`
	Importable []system.ZPool `json:"importable" doc:"Pools on this server's disks that aren't imported"`
}

// ZFSStatus says whether ZFS can be used and lists its pools.
var ZFSStatus = Register(Def[Empty, ZFSState]{
	Name:    "ZFSStatus",
	Summary: "Report where ZFS stands",
	Description: "Says whether ZFS is installed and its kernel module loaded, where the key that signs the module for Secure Boot stands, " +
		"and lists the imported pools and those on this server's disks that could be imported.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, _ Empty) (ZFSState, error) {
		st, err := zfsStatus(ctx, env)
		out := ZFSState{ZFSStatus: st, Pools: []system.ZPool{}, Importable: []system.ZPool{}}
		if err != nil || !st.Installed || !st.Loaded {
			return out, err
		}
		if out.Pools, err = env.System.ZFS.Pools(ctx); err != nil {
			return out, err
		}
		out.Importable, err = env.System.ZFS.Importable(ctx)
		return out, err
	},
})

// CreateZpoolInput is a ZFS pool to create.
type CreateZpoolInput struct {
	Pool system.ZPoolCreate `json:"pool"`
}

// Validate implements Input.
func (in CreateZpoolInput) Validate() error { return in.Pool.Validate() }

func vdevDevices(vdevs []system.ZVdevSpec) []string {
	var out []string
	for _, v := range vdevs {
		out = append(out, v.Devices...)
	}
	return out
}

// CreateZpool creates a ZFS pool from unused disks, mounted at
// /mnt/racksail/<name>.
var CreateZpool = Register(Def[CreateZpoolInput, Result]{
	Name:    "CreateZpool",
	Summary: "Create a ZFS pool",
	Description: "Creates a ZFS pool of single disks, mirrors or RAIDZ groups from disks nothing uses, which destroys what is on them, " +
		"mounted at /mnt/racksail/<name> with compression on. Creating a pool that is imported already does nothing.",
	Effects: func(in CreateZpoolInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "create-zpool", Target: in.Pool.Name, Detail: strings.Join(vdevDevices(in.Pool.Vdevs), ", "), Destructive: true}}
	},
	Run: func(ctx context.Context, env *Env, in CreateZpoolInput) (Result, error) {
		pools, err := importedPools(ctx, env)
		if err != nil {
			return Result{}, err
		}
		if slices.ContainsFunc(pools, func(p system.ZPool) bool { return p.Name == in.Pool.Name }) {
			return Unchanged(), nil
		}
		if err := devicesUnused(ctx, env, vdevDevices(in.Pool.Vdevs)); err != nil {
			return Result{}, err
		}
		if _, err := zfsUsable(ctx, env, "CreateZpool"); err != nil {
			return Result{}, err
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "create-zpool", Target: in.Pool.Name, Detail: strings.Join(vdevDevices(in.Pool.Vdevs), ", "), Destructive: true}
		if env.Check {
			return Changed(effect), nil
		}
		return Changed(effect), env.System.ZFS.Create(ctx, in.Pool)
	},
})

// ImportZpoolInput imports a ZFS pool.
type ImportZpoolInput struct {
	Name       string `json:"name" doc:"The pool's name"`
	Mountpoint string `json:"mountpoint" doc:"Where it is mounted, /mnt/racksail/<name>"`
	ReadOnly   bool   `json:"readOnly,omitempty" doc:"Import it read-only, so nothing on it changes"`
}

// Validate implements Input.
func (in ImportZpoolInput) Validate() error {
	if !system.ValidZPoolName(in.Name) {
		return fmt.Errorf("pool name %q", in.Name)
	}
	return checkMountPoint(in.Mountpoint)
}

// ImportZpool imports a pool on this server's disks, or imports one again
// to switch it between read-only and read-write.
var ImportZpool = Register(Def[ImportZpoolInput, Result]{
	Name:    "ImportZpool",
	Summary: "Import a ZFS pool",
	Description: "Imports a ZFS pool on this server's disks, such as one moved in from another server, mounted at /mnt/racksail/<name>, read-only when asked. " +
		"A pool imported the other way is exported and imported again.",
	Effects: func(in ImportZpoolInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "import-zpool", Target: in.Name, Detail: in.Mountpoint}}
	},
	Run: func(ctx context.Context, env *Env, in ImportZpoolInput) (Result, error) {
		if p, err := dataPool(ctx, env.System); err != nil {
			return Result{}, err
		} else if p != nil && p.Type == usb.PoolZFS && p.Name == in.Name {
			return showDataZpool(ctx, env, *p, in)
		}
		pools, err := importedPools(ctx, env)
		if err != nil {
			return Result{}, err
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "import-zpool", Target: in.Name, Detail: in.Mountpoint}
		reimport := false
		if i := slices.IndexFunc(pools, func(p system.ZPool) bool { return p.Name == in.Name }); i >= 0 {
			if pools[i].ReadOnly == in.ReadOnly {
				return Unchanged(), nil
			}
			reimport = true
		}
		if _, err := zfsUsable(ctx, env, "ImportZpool"); err != nil {
			return Result{}, err
		}
		if reimport {
			effects, err := whileFree(ctx, env, []string{in.Mountpoint}, []system.Effect{effect}, func(ctx context.Context) error {
				if err := env.System.ZFS.Export(ctx, in.Name); err != nil {
					return err
				}
				return env.System.ZFS.Import(ctx, in.Name, in.Mountpoint, in.ReadOnly)
			})
			if err != nil {
				return Result{}, err
			}
			return Changed(effects...), nil
		}
		if env.Check {
			return Changed(effect), nil
		}
		return Changed(effect), env.System.ZFS.Import(ctx, in.Name, in.Mountpoint, in.ReadOnly)
	},
})

// ZpoolNameInput names a ZFS pool.
type ZpoolNameInput struct {
	Name string `json:"name" doc:"The pool's name"`
}

// Validate implements Input.
func (in ZpoolNameInput) Validate() error {
	if !system.ValidZPoolName(in.Name) {
		return fmt.Errorf("pool name %q", in.Name)
	}
	return nil
}

// ExportZpool exports a pool, unmounting it; its disks keep its data.
var ExportZpool = Register(Def[ZpoolNameInput, Result]{
	Name:        "ExportZpool",
	Summary:     "Export a ZFS pool",
	Description: "Unmounts a ZFS pool and exports it, so its disks can be moved or imported again. Its data stays on them.",
	Effects: func(in ZpoolNameInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "export-zpool", Target: in.Name}}
	},
	Run: func(ctx context.Context, env *Env, in ZpoolNameInput) (Result, error) {
		if err := keepDataPool(ctx, env, "ExportZpool", func(p usb.Pool) bool { return p.Type == usb.PoolZFS && p.Name == in.Name }); err != nil {
			return Result{}, err
		}
		pools, err := importedPools(ctx, env)
		if err != nil {
			return Result{}, err
		}
		if !slices.ContainsFunc(pools, func(p system.ZPool) bool { return p.Name == in.Name }) {
			return Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "export-zpool", Target: in.Name}
		if env.Check {
			return Changed(effect), nil
		}
		return Changed(effect), env.System.ZFS.Export(ctx, in.Name)
	},
})

// ChangeZpoolInput changes an imported pool.
type ChangeZpoolInput struct {
	Name string `json:"name" doc:"The pool's name"`
	// Action is add, attach, replace or scrub.
	Action string `json:"action" enum:"add,attach,replace,scrub" doc:"What to do: add a group of devices, mirror a device onto another, replace a device, or scrub the pool"`
	// Vdev is the group add adds.
	Vdev system.ZVdevSpec `json:"vdev,omitzero" doc:"The group of devices to add"`
	// Device is the device attach mirrors or replace replaces, and With
	// the new one.
	Device string `json:"device,omitempty" doc:"The device to mirror or replace"`
	With   string `json:"with,omitempty" doc:"The new device"`
}

// Validate implements Input.
func (in ChangeZpoolInput) Validate() error {
	if !system.ValidZPoolName(in.Name) {
		return fmt.Errorf("pool name %q", in.Name)
	}
	switch in.Action {
	case "add":
		return in.Vdev.Validate()
	case "attach", "replace":
		if err := checkStable(in.With); err != nil {
			return err
		}
		if (!strings.HasPrefix(in.Device, "/dev/") || strings.Contains(in.Device, "..")) && !(in.Action == "attach" && zvdevNamePattern.MatchString(in.Device)) {
			return fmt.Errorf("device %q", in.Device)
		}
		return nil
	case "scrub":
		return nil
	}
	return fmt.Errorf("pool action %q", in.Action)
}

// zvdevNamePattern is a group of a pool as zpool names it, such as
// raidz1-0, which attaching a disk to widens.
var zvdevNamePattern = lazyregexp.New(`^(mirror|raidz[1-3]?)-[0-9]{1,3}$`)

// inZpool reports whether a device belongs to a pool, however it is named.
func inZpool(ctx context.Context, env *Env, p system.ZPool, dev string) bool {
	kernel := kernelDevice(ctx, env.System, dev)
	for _, v := range p.Vdevs {
		for _, d := range v.Devices {
			if d.Path == dev || kernelDevice(ctx, env.System, d.Path) == kernel {
				return true
			}
		}
	}
	return false
}

// ChangeZpool adds devices to a pool, mirrors or replaces one, or scrubs
// it.
var ChangeZpool = Register(Def[ChangeZpoolInput, Result]{
	Name:    "ChangeZpool",
	Summary: "Change a ZFS pool",
	Description: "Adds a group of unused disks to an imported ZFS pool, mirrors one of its devices onto another disk, replaces a device, which ZFS resilvers, " +
		"or starts a scrub that checks every block against its checksum. New disks are destroyed first.",
	Effects: func(in ChangeZpoolInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "zpool-" + in.Action, Target: in.Name, Detail: strings.TrimSpace(in.Device + " " + in.With), Destructive: in.Action != "scrub"}}
	},
	Run: func(ctx context.Context, env *Env, in ChangeZpoolInput) (Result, error) {
		pools, err := importedPools(ctx, env)
		if err != nil {
			return Result{}, err
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "zpool-" + in.Action, Target: in.Name, Detail: strings.TrimSpace(in.Device + " " + in.With)}
		i := slices.IndexFunc(pools, func(p system.ZPool) bool { return p.Name == in.Name })
		if i < 0 {
			if env.Check {
				return Changed(effect), nil
			}
			return Result{}, ErrNotFound.New("op", "ChangeZpool", "reason", "no pool called "+in.Name+" is imported")
		}
		p := pools[i]
		var do func() error
		switch in.Action {
		case "add":
			if !slices.ContainsFunc(in.Vdev.Devices, func(d string) bool { return !inZpool(ctx, env, p, d) }) {
				return Unchanged(), nil
			}
			if err := devicesUnused(ctx, env, in.Vdev.Devices); err != nil {
				return Result{}, err
			}
			effect.Destructive = true
			do = func() error { return env.System.ZFS.AddVdev(ctx, in.Name, in.Vdev) }
		case "attach", "replace":
			if inZpool(ctx, env, p, in.With) {
				return Unchanged(), nil
			}
			if err := deviceUnused(ctx, env.System, in.With); err != nil {
				return Result{}, err
			}
			effect.Destructive = true
			if in.Action == "attach" {
				do = func() error { return env.System.ZFS.Attach(ctx, in.Name, in.Device, in.With) }
			} else {
				do = func() error { return env.System.ZFS.Replace(ctx, in.Name, in.Device, in.With) }
			}
		case "scrub":
			if p.Scan.State == "scanning" {
				if p.Scan.Function == "scrub" {
					return Unchanged(), nil
				}
				return Result{}, ErrConflict.New("op", "ChangeZpool", "reason", "the pool is busy with a "+p.Scan.Function)
			}
			do = func() error { return env.System.ZFS.Scrub(ctx, in.Name) }
		}
		if env.Check {
			return Changed(effect), nil
		}
		return Changed(effect), do()
	},
})

// DatasetInput is a ZFS dataset with the properties it should have.
type DatasetInput struct {
	Name       string            `json:"name" doc:"pool/path"`
	Properties map[string]string `json:"properties,omitempty" doc:"Properties to set, such as quota or compression"`
}

// Validate implements Input.
func (in DatasetInput) Validate() error {
	if !system.ValidZDataset(in.Name) {
		return fmt.Errorf("dataset %q", in.Name)
	}
	if mp, ok := in.Properties["mountpoint"]; ok {
		if err := checkWrite(mp); err != nil || !strings.HasPrefix(mp, system.DataDisksDir+"/") {
			return fmt.Errorf("a dataset is mounted below %s, not at %q", system.DataDisksDir, mp)
		}
	}
	return system.CheckZFSProperties(in.Properties)
}

// EnsureDataset creates a dataset, or sets its properties to what is
// asked.
var EnsureDataset = Register(Def[DatasetInput, Result]{
	Name:    "EnsureDataset",
	Summary: "Create or adjust a ZFS dataset",
	Description: "Creates a ZFS dataset in an imported pool with the given properties, such as its quota and compression, or sets the properties of one " +
		"that exists when they differ. A pool's own top dataset is only adjusted.",
	Effects: func(in DatasetInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "dataset", Target: in.Name}}
	},
	Run: func(ctx context.Context, env *Env, in DatasetInput) (Result, error) {
		pool, _, _ := strings.Cut(in.Name, "/")
		usable, err := zfsUsable(ctx, env, "EnsureDataset")
		if err != nil {
			return Result{}, err
		}
		if !usable {
			return Changed(system.Effect{Type: system.EffectStorage, Action: "create-dataset", Target: in.Name}), nil
		}
		all, err := env.System.ZFS.Datasets(ctx, pool)
		if err != nil {
			if env.Check {
				return Changed(system.Effect{Type: system.EffectStorage, Action: "create-dataset", Target: in.Name}), nil
			}
			return Result{}, err
		}
		if err := keepServersDataset(ctx, env, "EnsureDataset", in.Name); err != nil {
			return Result{}, err
		}
		if !slices.ContainsFunc(all, func(d system.ZDataset) bool { return d.Name == in.Name }) {
			if !strings.Contains(in.Name, "/") {
				return Result{}, ErrNotFound.New("op", "EnsureDataset", "reason", "no pool called "+pool+" is imported")
			}
			effect := system.Effect{Type: system.EffectStorage, Action: "create-dataset", Target: in.Name}
			if env.Check {
				return Changed(effect), nil
			}
			return Changed(effect), env.System.ZFS.CreateDataset(ctx, in.Name, in.Properties)
		}
		current, err := env.System.ZFS.Properties(ctx, in.Name)
		if err != nil {
			return Result{}, err
		}
		todo := map[string]string{}
		for k, v := range in.Properties {
			if system.NormalizeZFSValue(k, v) != current[k] {
				todo[k] = v
			}
		}
		if len(todo) == 0 {
			return Unchanged(), nil
		}
		keys := slices.Sorted(maps.Keys(todo))
		effect := system.Effect{Type: system.EffectStorage, Action: "set", Target: in.Name, Detail: strings.Join(keys, ", ")}
		if env.Check {
			return Changed(effect), nil
		}
		return Changed(effect), env.System.ZFS.SetProperties(ctx, in.Name, todo)
	},
})

// DatasetNameInput names a dataset below a pool's top one.
type DatasetNameInput struct {
	Name string `json:"name" doc:"pool/path"`
}

// Validate implements Input.
func (in DatasetNameInput) Validate() error {
	if !system.ValidZDataset(in.Name) || !strings.Contains(in.Name, "/") {
		return fmt.Errorf("dataset %q", in.Name)
	}
	return nil
}

// DeleteDataset destroys a dataset and its snapshots.
var DeleteDataset = Register(Def[DatasetNameInput, Result]{
	Name:        "DeleteDataset",
	Summary:     "Destroy a ZFS dataset",
	Description: "Destroys a ZFS dataset with everything in it and its snapshots. A dataset with datasets below it is refused.",
	Effects: func(in DatasetNameInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "destroy-dataset", Target: in.Name, Destructive: true}}
	},
	Run: func(ctx context.Context, env *Env, in DatasetNameInput) (Result, error) {
		pool, _, _ := strings.Cut(in.Name, "/")
		pools, err := importedPools(ctx, env)
		if err != nil || !slices.ContainsFunc(pools, func(p system.ZPool) bool { return p.Name == pool }) {
			return Unchanged(), err
		}
		all, err := env.System.ZFS.Datasets(ctx, pool)
		if err != nil {
			return Result{}, err
		}
		if !slices.ContainsFunc(all, func(d system.ZDataset) bool { return d.Name == in.Name }) {
			return Unchanged(), nil
		}
		if err := keepServersDataset(ctx, env, "DeleteDataset", in.Name); err != nil {
			return Result{}, err
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "destroy-dataset", Target: in.Name, Destructive: true}
		if env.Check {
			return Changed(effect), nil
		}
		return Changed(effect), env.System.ZFS.DestroyDataset(ctx, in.Name)
	},
})

// DatasetSnapshotInput takes, deletes or rolls back to a snapshot.
type DatasetSnapshotInput struct {
	Dataset  string `json:"dataset" doc:"pool/path"`
	Snapshot string `json:"snapshot" doc:"The snapshot's name, after the @"`
	// Action is take, delete or rollback.
	Action string `json:"action" enum:"take,delete,rollback" doc:"take, delete or rollback"`
}

// Validate implements Input.
func (in DatasetSnapshotInput) Validate() error {
	if !system.ValidZDataset(in.Dataset) || !system.ValidZSnapshot(in.Snapshot) {
		return fmt.Errorf("snapshot %s@%s", in.Dataset, in.Snapshot)
	}
	switch in.Action {
	case "take", "delete", "rollback":
		return nil
	}
	return fmt.Errorf("snapshot action %q", in.Action)
}

// DatasetSnapshot takes a snapshot of a dataset, deletes one, or puts the
// dataset back as one has it.
var DatasetSnapshot = Register(Def[DatasetSnapshotInput, Result]{
	Name:    "DatasetSnapshot",
	Summary: "Take, delete or roll back a ZFS snapshot",
	Description: "Takes a snapshot of a ZFS dataset, deletes one, or rolls the dataset back to one, which replaces what is in it and destroys the snapshots " +
		"taken after it. Taking one that exists, or deleting one that doesn't, does nothing.",
	Effects: func(in DatasetSnapshotInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "snapshot-" + in.Action, Target: in.Dataset + "@" + in.Snapshot, Destructive: in.Action != "take"}}
	},
	Run: func(ctx context.Context, env *Env, in DatasetSnapshotInput) (Result, error) {
		usable, err := zfsUsable(ctx, env, "DatasetSnapshot")
		if err != nil {
			return Result{}, err
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "snapshot-" + in.Action, Target: in.Dataset + "@" + in.Snapshot, Destructive: in.Action != "take"}
		if !usable {
			return Changed(effect), nil
		}
		snaps, err := env.System.ZFS.Snapshots(ctx, in.Dataset)
		if err != nil {
			if env.Check && errors.Is(err, system.ErrNotFound) {
				return Changed(effect), nil
			}
			return Result{}, err
		}
		if err := keepServersDataset(ctx, env, "DatasetSnapshot", in.Dataset); err != nil {
			return Result{}, err
		}
		exists := slices.ContainsFunc(snaps, func(s system.ZSnapshot) bool { return s.Name == in.Snapshot })
		switch {
		case in.Action == "take" && exists, in.Action == "delete" && !exists:
			return Unchanged(), nil
		case in.Action == "rollback" && !exists:
			return Result{}, ErrNotFound.New("op", "DatasetSnapshot", "reason", "there is no snapshot "+in.Dataset+"@"+in.Snapshot)
		}
		if env.Check {
			return Changed(effect), nil
		}
		switch in.Action {
		case "take":
			err = env.System.ZFS.Snapshot(ctx, in.Dataset, in.Snapshot)
		case "delete":
			err = env.System.ZFS.DestroySnapshot(ctx, in.Dataset, in.Snapshot)
		default:
			err = env.System.ZFS.Rollback(ctx, in.Dataset, in.Snapshot)
		}
		return Changed(effect), err
	},
})

// SnapshotList lists a dataset's snapshots.
type SnapshotList struct {
	Snapshots []system.ZSnapshot `json:"snapshots" doc:"The snapshots, oldest first"`
}

// ListDatasetSnapshots lists a dataset's snapshots.
var ListDatasetSnapshots = Register(Def[DatasetSnapshotsInput, SnapshotList]{
	Name:     "ListDatasetSnapshots",
	Summary:  "List a ZFS dataset's snapshots",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, in DatasetSnapshotsInput) (SnapshotList, error) {
		out := SnapshotList{Snapshots: []system.ZSnapshot{}}
		usable, err := zfsUsable(ctx, env, "ListDatasetSnapshots")
		if err != nil || !usable {
			return out, err
		}
		snaps, err := env.System.ZFS.Snapshots(ctx, in.Dataset)
		if snaps != nil {
			out.Snapshots = snaps
		}
		return out, err
	},
})

// DatasetSnapshotsInput names a dataset whose snapshots to list.
type DatasetSnapshotsInput struct {
	Dataset string `json:"dataset" doc:"pool/path"`
}

// Validate implements Input.
func (in DatasetSnapshotsInput) Validate() error {
	if !system.ValidZDataset(in.Dataset) {
		return fmt.Errorf("dataset %q", in.Dataset)
	}
	return nil
}

// EnrollKeyInput carries the one-time password the person confirms the
// key with at the next boot.
type EnrollKeyInput struct {
	Password string `json:"password" doc:"A one-time password of 8 characters or more, typed again when the server starts to confirm the key"`
}

// Validate implements Input.
func (in EnrollKeyInput) Validate() error {
	if len(in.Password) < 8 || len(in.Password) > 256 || strings.ContainsAny(in.Password, "\x00\n\r") {
		return fmt.Errorf("the one-time password must be between 8 and 256 characters on one line")
	}
	return nil
}

// EnrollModuleKey asks the firmware to trust the key DKMS signs the ZFS
// module with, which Secure Boot requires before it loads the module.
var EnrollModuleKey = Register(Def[EnrollKeyInput, Result]{
	Name:    "EnrollModuleKey",
	Summary: "Enroll the key the ZFS module is signed with",
	Description: "On a server with Secure Boot, asks the firmware to trust the key DKMS signed the ZFS module with. At the next start, the firmware's " +
		"key manager asks to enroll it and for the one-time password given here; then the module loads.",
	Sensitive: true,
	Effects: func(EnrollKeyInput) []system.Effect {
		return []system.Effect{{Type: system.EffectKernel, Action: "enroll-key", Target: "the ZFS module's signing key"}}
	},
	Run: func(ctx context.Context, env *Env, in EnrollKeyInput) (Result, error) {
		st, err := env.System.ZFS.Status(ctx)
		if err != nil {
			return Result{}, err
		}
		if !st.SecureBoot || st.KeyEnrolled || st.KeyPending {
			return Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectKernel, Action: "enroll-key", Target: "the ZFS module's signing key", Detail: "confirmed at the next start"}
		if env.Check {
			return Changed(effect), nil
		}
		return Changed(effect), env.System.ZFS.EnrollKey(ctx, in.Password)
	},
})

// Mounts

// PoolMountInput mounts a pool's filesystem at /mnt/racksail/<name> at
// every boot.
type PoolMountInput struct {
	// Name is the mount point's name under /mnt/racksail.
	Name        string   `json:"name" doc:"The mount point's name under /mnt/racksail"`
	Description string   `json:"description" doc:"What the mount is, for systemd"`
	Source      string   `json:"source" doc:"The disk, partition or array, by its link under /dev/disk"`
	FSType      string   `json:"fsType" doc:"The filesystem on it"`
	Options     []string `json:"options,omitempty" doc:"Mount options; nosuid and nodev are always added"`
	ReadOnly    bool     `json:"readOnly,omitempty" doc:"Mount it read-only and write nothing at all to the disk, its journal and superblock included"`
	// Degraded mounts a Btrfs pool that lost one of its devices, by its
	// filesystem's UUID.
	Degraded bool `json:"degraded,omitempty" doc:"Mount a Btrfs pool that lost one of its disks: its other disks are marked ready for systemd and it is mounted degraded, until the disk is replaced"`
}

func (in PoolMountInput) unit() system.MountUnit {
	opts := slices.DeleteFunc(slices.Clone(in.Options), func(o string) bool { return o == "ro" || o == "rw" || o == "degraded" })
	if in.ReadOnly {
		read := []string{"ro"}
		// Disks of an old server go back to it as they came, with its parity
		// still fitting them, only when nothing at all was written to them.
		if o := system.UntouchedOption(in.FSType); o != "" {
			read = append(read, o)
		}
		opts = append(read, opts...)
	}
	if in.Degraded {
		opts = append(opts, "degraded")
	}
	return system.MountUnit{Description: in.Description, What: in.Source, Where: system.DataDisksDir + "/" + in.Name, Type: in.FSType, Options: opts}
}

// fsUUID is the filesystem a Btrfs pool mounts by, from its link under
// /dev/disk/by-uuid.
func (in PoolMountInput) fsUUID() string {
	uuid, _ := strings.CutPrefix(in.Source, system.DiskByUUIDDir+"/")
	if uuid == in.Source {
		return ""
	}
	return uuid
}

// Validate implements Input.
func (in PoolMountInput) Validate() error {
	if err := checkMountPoint(system.DataDisksDir + "/" + in.Name); err != nil {
		return err
	}
	if in.Degraded {
		if in.FSType != "btrfs" {
			return fmt.Errorf("only a Btrfs pool mounts degraded")
		}
		if _, err := system.DegradedRule(in.Name, in.fsUUID()); err != nil {
			return fmt.Errorf("a degraded pool mounts by its filesystem's link in %s: %w", system.DiskByUUIDDir, err)
		}
	}
	_, err := in.unit().Render()
	return err
}

const progUdevadm = "/usr/bin/udevadm"

// ensureDegradedRule writes, or removes, the udev rule that lets a Btrfs
// pool's devices mount while one of them is gone, and has udev look at the
// filesystem's devices again when it changed.
func ensureDegradedRule(ctx context.Context, env *Env, in PoolMountInput) ([]system.Effect, error) {
	file := system.DegradedRulePath(in.Name)
	var changed bool
	var err error
	if in.Degraded {
		content, rerr := system.DegradedRule(in.Name, in.fsUUID())
		if rerr != nil {
			return nil, rerr
		}
		// udev reads its rules from here, though a minimal system may not
		// have made it yet.
		if !env.Check {
			for _, dir := range []string{path.Dir(system.UdevRulesDir), system.UdevRulesDir} {
				if err := env.System.Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
					return nil, err
				}
			}
		}
		changed, err = writeManagedFile(ctx, env, system.UdevRulesDir, file, content, 0o644)
	} else {
		changed, err = removeManagedFile(ctx, env, system.UdevRulesDir, file)
	}
	if err != nil || !changed {
		return nil, err
	}
	action := "delete"
	if in.Degraded {
		action = "write"
	}
	effects := []system.Effect{{Type: system.EffectFile, Action: action, Target: file}}
	if env.Check {
		return effects, nil
	}
	trigger := []string{"trigger", "--action=change", "--subsystem-match=block"}
	if uuid := in.fsUUID(); uuid != "" {
		trigger = append(trigger, "--property-match=ID_FS_UUID="+uuid)
	}
	for _, args := range [][]string{{"control", "--reload"}, trigger, {"settle", "--timeout=30"}} {
		if _, err := env.System.Exec.Run(ctx, system.Command{Path: progUdevadm, Args: args}); err != nil {
			return nil, err
		}
	}
	return effects, nil
}

// replayDir is where replayJournal mounts a filesystem for a moment, away
// from its own mount point, which systemd watches.
const replayDir = system.RunDir + "/replay"

// replayJournal makes the changes left in the journal of a filesystem that
// wasn't unmounted cleanly, by mounting it once the usual way. It writes them
// to the disk, as the server the disk comes from would with its next start:
// without them, a mount that leaves the disk untouched can miss files, up to
// all of them.
func replayJournal(ctx context.Context, env *Env, in PoolMountInput, mount system.Mount) ([]system.Effect, error) {
	var effects []system.Effect
	if mount.FSType == "xfs" {
		// Its tools say how it was unmounted. A disk brought from another
		// server doesn't bring them along.
		var err error
		if effects, err = ensurePackage(ctx, env, "xfsprogs"); err != nil || env.Check && len(effects) > 0 {
			return effects, err
		}
	}
	unclean, err := env.System.Mounts.Unclean(ctx, mount.Source, mount.FSType)
	if err != nil || !unclean {
		return effects, err
	}
	effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "replay_journal", Target: mount.Source})
	if env.Check {
		return effects, nil
	}
	once := system.Mount{Source: mount.Source, Target: replayDir + "/" + in.Name, FSType: mount.FSType, Options: []string{"ro", "nosuid", "nodev", "noexec"}}
	if in.Degraded {
		once.Options = append(once.Options, "degraded")
	}
	for _, dir := range []string{system.RunDir, replayDir, once.Target} {
		if err := env.System.Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			return nil, err
		}
	}
	if err := env.System.Mounts.Mount(ctx, once); err != nil {
		return nil, ErrUncleanDisk.Wrap(err, "disk", mount.Source, "reason", err.Error())
	}
	return effects, env.System.Mounts.Unmount(ctx, once.Target)
}

// startMount writes a mount's unit, enables it and mounts it: again, once
// nothing uses it, when what is mounted isn't the same. It reports what it
// did.
func startMount(ctx context.Context, env *Env, c mountChange, current *system.Mount, same bool) ([]system.Effect, error) {
	units := env.System.Units
	var effects []system.Effect
	old, err := units.ReadUnit(ctx, c.unit)
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return nil, err
	}
	written := !bytes.Equal(old, c.content)
	if written {
		effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: system.UnitDir + "/" + c.unit})
	}
	st, err := units.Status(ctx, c.unit)
	if err != nil {
		return nil, err
	}
	if st.UnitFileState != "enabled" || written {
		effects = append(effects, system.Effect{Type: system.EffectService, Action: "enable", Target: c.unit})
	}
	if current == nil || !same {
		effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "mount", Target: c.where})
	}
	if current != nil && !same {
		return whileFree(ctx, env, []string{c.where}, effects, func(ctx context.Context) error { return mountAgain(ctx, env, []mountChange{c}, nil) })
	}
	if env.Check || len(effects) == 0 {
		return effects, nil
	}
	if written {
		if err := units.WriteUnit(ctx, c.unit, c.content); err != nil {
			return nil, err
		}
		if err := units.DaemonReload(ctx); err != nil {
			return nil, err
		}
	}
	env.remember(ctx, ledgerUnit, c.unit, c.content)
	if st.UnitFileState != "enabled" || written {
		if err := units.Enable(ctx, c.unit); err != nil {
			return nil, err
		}
	}
	if current == nil {
		if err := units.Start(ctx, c.unit); err != nil {
			return nil, err
		}
	}
	return effects, nil
}

// poolMount is how a mount of a pool is and how it is to be.
type poolMount struct {
	change  mountChange
	mount   system.Mount
	devices []string
	// current is what is mounted there, if anything is.
	current *system.Mount
	// data is the pool with the server's own data when this is its place.
	data *usb.Pool
}

// lookAtMount checks how a pool's mount is to be and finds how it is.
func lookAtMount(ctx context.Context, env *Env, in PoolMountInput) (poolMount, error) {
	u := in.unit()
	content, err := u.Render()
	if err != nil {
		return poolMount{}, err
	}
	out := poolMount{change: mountChange{unit: u.Name(), where: u.Where, content: content, readOnly: in.ReadOnly}}
	if out.mount, err = system.CheckMount(system.Mount{Source: u.What, Target: u.Where, FSType: u.Type, Options: u.Options}); err != nil {
		return poolMount{}, err
	}
	if err := checkNoSymlinks(ctx, env, out.mount.Target); err != nil {
		return poolMount{}, err
	}
	p, err := dataPool(ctx, env.System)
	if err != nil {
		return poolMount{}, err
	}
	if p != nil && p.MountName() == in.Name {
		out.data = p
		return out, nil
	}
	if out.devices, err = checkDataDevice(ctx, env.System, out.mount, env.Check); err != nil {
		return poolMount{}, err
	}
	mounts, err := env.System.Mounts.List(ctx)
	if err != nil {
		return poolMount{}, err
	}
	for _, m := range mounts {
		if m.Target == out.mount.Target {
			if !slices.Contains(out.devices, m.Source) || m.FSType != out.mount.FSType {
				return poolMount{}, ErrConflict.New("op", "EnsurePoolMount", "reason", m.Target+" is mounted from "+m.Source)
			}
			out.current = &m
		}
	}
	return out, nil
}

// EnsurePoolMount mounts a data disk, partition or array at
// /mnt/racksail/<name>, now and at every boot.
var EnsurePoolMount = Register(Def[PoolMountInput, Result]{
	Name:    "EnsurePoolMount",
	Summary: "Mount a pool at every boot",
	Description: "Writes a mount unit for a filesystem on a data disk, partition or software RAID array, by its link under /dev/disk, at /mnt/racksail/<name>, " +
		"enables it and mounts it, with nosuid and nodev. Read-only, when asked, means that nothing is written to the disk, its journal and superblock " +
		"included, once the changes left in the journal of a disk that wasn't unmounted cleanly are made. A Btrfs pool gets its tools installed when the server lacks them, " +
		"as after its disks moved there, and one that lost one of its disks mounts degraded, with a udev rule " +
		"that marks its other disks ready for systemd, until the disk is replaced. The system disk, a disk with something else built on it and a filesystem " +
		"that is mounted somewhere else and not there are refused, as EnsureMounted refuses them.",
	Effects: func(in PoolMountInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "mount", Target: system.DataDisksDir + "/" + in.Name, Detail: in.Source}}
	},
	Run: func(ctx context.Context, env *Env, in PoolMountInput) (Result, error) {
		look, err := lookAtMount(ctx, env, in)
		if err != nil {
			return Result{}, err
		}
		if look.data != nil {
			return showDataPool(ctx, env, *look.data, in)
		}
		var before []system.Effect
		if in.FSType == "btrfs" {
			// A pool that comes from another server, or that a server set up
			// anew finds, doesn't bring along the tools that manage it.
			if before, err = ensurePackage(ctx, env, "btrfs-progs"); err != nil {
				return Result{}, err
			}
			// The rule comes before the mount, so the devices are ready when
			// it starts.
			rule, err := ensureDegradedRule(ctx, env, in)
			if err != nil {
				return Result{}, err
			}
			before = append(before, rule...)
		}
		// One that is mounted is unmounted cleanly before it is mounted
		// again, and one an earlier step makes has nothing in its journal.
		if in.ReadOnly && look.current == nil && len(look.devices) > 0 {
			replayed, err := replayJournal(ctx, env, in, look.mount)
			if err != nil {
				return Result{}, err
			}
			before = append(before, replayed...)
		}
		effects, err := startMount(ctx, env, look.change, look.current, look.current != nil && slices.Contains(look.current.Options, "ro") == in.ReadOnly)
		if err != nil {
			return Unchanged(), err
		}
		if effects = append(before, effects...); len(effects) == 0 {
			return Unchanged(), nil
		}
		return Changed(effects...), nil
	},
})

// MountNameInput names a mount point under /mnt/racksail.
type MountNameInput struct {
	Name string `json:"name" doc:"The mount point's name under /mnt/racksail"`
}

// Validate implements Input.
func (in MountNameInput) Validate() error {
	return checkMountPoint(system.DataDisksDir + "/" + in.Name)
}

// RemovePoolMount unmounts a pool and stops mounting it at boot.
var RemovePoolMount = Register(Def[MountNameInput, Result]{
	Name:    "RemovePoolMount",
	Summary: "Stop mounting a pool",
	Description: "Unmounts what is mounted at /mnt/racksail/<name>, a disk, an array or a union of them, and removes its mount unit. " +
		"The data stays where it is.",
	Effects: func(in MountNameInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "unmount", Target: system.DataDisksDir + "/" + in.Name}}
	},
	Run: func(ctx context.Context, env *Env, in MountNameInput) (Result, error) {
		if err := keepDataPool(ctx, env, "RemovePoolMount", func(p usb.Pool) bool { return p.MountName() == in.Name }); err != nil {
			return Result{}, err
		}
		where := system.DataDisksDir + "/" + in.Name
		name := system.UnitNameForPath(where) + ".mount"
		units := env.System.Units
		var effects []system.Effect
		_, err := units.ReadUnit(ctx, name)
		hasUnit := err == nil
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return Result{}, err
		}
		mounts, err := env.System.Mounts.List(ctx)
		if err != nil {
			return Result{}, err
		}
		mounted := slices.ContainsFunc(mounts, func(m system.Mount) bool { return m.Target == where })
		if mounted {
			effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "unmount", Target: where})
		}
		if hasUnit {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: system.UnitDir + "/" + name})
		}
		if len(effects) == 0 {
			env.forget(ctx, name)
			return Unchanged(), nil
		}
		if env.Check {
			return Changed(effects...), nil
		}
		if hasUnit {
			st, err := units.Status(ctx, name)
			if err != nil {
				return Result{}, err
			}
			if st.Active() {
				if err := units.Stop(ctx, name); err != nil {
					return Result{}, err
				}
			}
			if st.UnitFileState == "enabled" {
				if err := units.Disable(ctx, name); err != nil {
					return Result{}, err
				}
			}
			if err := units.RemoveUnit(ctx, name); err != nil {
				return Result{}, err
			}
			if err := units.DaemonReload(ctx); err != nil {
				return Result{}, err
			}
			env.forget(ctx, name)
		}
		mounts, err = env.System.Mounts.List(ctx)
		if err != nil {
			return Result{}, err
		}
		if slices.ContainsFunc(mounts, func(m system.Mount) bool { return m.Target == where }) {
			if err := env.System.Mounts.Unmount(ctx, where); err != nil {
				return Result{}, err
			}
		}
		return Changed(effects...), nil
	},
})

// UnionMountInput joins directories on data disks into one with mergerfs.
type UnionMountInput struct {
	Name        string               `json:"name" doc:"The mount point's name under /mnt/racksail"`
	Description string               `json:"description" doc:"What the union is, for systemd"`
	Branches    []system.UnionBranch `json:"branches" doc:"The directories joined, in order"`
	// Create is the policy that picks where new files go.
	Create   string `json:"create" enum:"ff,epmfs,mfs,lfs,epff" doc:"Where new files go: ff for the first with room; epmfs for where their directory is as long as there is room, with new directories where the most is free; mfs for the most free space, whatever directory they are in"`
	ReadOnly bool   `json:"readOnly,omitempty" doc:"Mount it read-only"`
}

func (in UnionMountInput) union() system.UnionMount {
	return system.UnionMount{Description: in.Description, Where: system.DataDisksDir + "/" + in.Name, Branches: in.Branches, Create: in.Create, ReadOnly: in.ReadOnly}
}

// Validate implements Input.
func (in UnionMountInput) Validate() error {
	if err := checkMountPoint(system.DataDisksDir + "/" + in.Name); err != nil {
		return err
	}
	return in.union().Validate()
}

// lookAtUnion checks how a union is to be and finds what is mounted there,
// if anything is.
func lookAtUnion(ctx context.Context, env *Env, in UnionMountInput) (mountChange, *system.Mount, error) {
	u := in.union()
	content, err := u.Render()
	if err != nil {
		return mountChange{}, nil, err
	}
	if err := checkNoSymlinks(ctx, env, u.Where); err != nil {
		return mountChange{}, nil, err
	}
	for _, b := range in.Branches {
		if err := checkNoSymlinks(ctx, env, b.Path); err != nil {
			return mountChange{}, nil, err
		}
		if env.Check {
			continue
		}
		files, err := beneath(env, b.Path, true)
		if err != nil {
			return mountChange{}, nil, err
		}
		if info, err := files.Stat(ctx, b.Path); err != nil || !info.IsDir() {
			return mountChange{}, nil, ErrNotFound.New("op", "EnsureUnionMount", "reason", b.Path+" isn't a directory")
		}
	}
	if err := needPackage(ctx, env, "EnsureUnionMount", mergerfsPackage); err != nil {
		return mountChange{}, nil, err
	}
	mounts, err := env.System.Mounts.List(ctx)
	if err != nil {
		return mountChange{}, nil, err
	}
	change := mountChange{unit: u.Name(), where: u.Where, content: content, readOnly: in.ReadOnly}
	i := slices.IndexFunc(mounts, func(m system.Mount) bool { return m.Target == u.Where })
	switch {
	case i < 0:
		return change, nil, nil
	case mounts[i].FSType != "fuse.mergerfs":
		return mountChange{}, nil, ErrConflict.New("op", "EnsureUnionMount", "reason", u.Where+" is mounted from "+mounts[i].Source)
	}
	return change, &mounts[i], nil
}

// EnsureUnionMount joins directories on data disks into one at
// /mnt/racksail/<name> with mergerfs, now and at every boot.
var EnsureUnionMount = Register(Def[UnionMountInput, Result]{
	Name:    "EnsureUnionMount",
	Summary: "Join directories into one with mergerfs",
	Description: "Writes a mount unit that joins directories on data disks into one at /mnt/racksail/<name> with mergerfs, as a parity pool shows its disks, " +
		"and a cache in front of them, as one; enables it and mounts it, again when what it joins changed. What uses it then, such as apps and the " +
		"servers of shares, stops for that moment. Where new files go changes while it stays mounted.",
	Effects: func(in UnionMountInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "mount", Target: system.DataDisksDir + "/" + in.Name, Detail: "mergerfs"}}
	},
	Run: func(ctx context.Context, env *Env, in UnionMountInput) (Result, error) {
		change, current, err := lookAtUnion(ctx, env, in)
		if err != nil {
			return Result{}, err
		}
		old, _ := env.System.Units.ReadUnit(ctx, change.unit)
		same := current != nil && unionJoins(old, change.content) && slices.Contains(current.Options, "ro") == in.ReadOnly
		effects, err := startMount(ctx, env, change, current, same)
		if err != nil {
			return Unchanged(), err
		}
		if same && !in.ReadOnly {
			placed, err := placeFiles(ctx, env, in.union())
			if err != nil {
				return Result{}, err
			}
			effects = append(effects, placed...)
		}
		if len(effects) == 0 {
			return Unchanged(), nil
		}
		return Changed(effects...), nil
	},
})

// placeFiles has a union that stays mounted, such as one an earlier version
// of Racksail mounted, put new files where u says from now on, and reports
// what it changed.
func placeFiles(ctx context.Context, env *Env, u system.UnionMount) ([]system.Effect, error) {
	var effects []system.Effect
	for _, o := range u.Placement() {
		now, err := env.System.Mounts.UnionOption(ctx, u.Where, o.Name)
		if err != nil {
			return nil, err
		}
		if now == o.Value {
			continue
		}
		effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "set", Target: u.Where, Detail: o.Name + "=" + o.Value})
		if env.Check {
			continue
		}
		if err := env.System.Mounts.SetUnionOption(ctx, u.Where, o.Name, o.Value); err != nil {
			return nil, err
		}
	}
	return effects, nil
}

// Parity pools

// ParityInput is a parity pool's SnapRAID configuration and schedule.
type ParityInput struct {
	Pool    string                `json:"pool" doc:"The parity pool's name"`
	Parity  []string              `json:"parity" doc:"The parity files, one per level, each on a disk of its own"`
	Content []string              `json:"content" doc:"Where SnapRAID keeps its lists of files"`
	Data    []system.SnapraidData `json:"data" doc:"The data disks"`
	Exclude []string              `json:"exclude,omitempty" doc:"Patterns of files parity leaves out"`
	// BlockSizeKiB and AutosaveGB are SnapRAID's; its defaults when zero.
	BlockSizeKiB int             `json:"blockSizeKiB,omitempty" minimum:"0" maximum:"16384" doc:"SnapRAID's block size, in KiB; 256 when 0"`
	AutosaveGB   int             `json:"autosaveGB,omitempty" minimum:"0" maximum:"100000" doc:"How often a sync saves its state, in GB; 500 when 0"`
	Sync         system.Schedule `json:"sync" doc:"When parity is brought up to date"`
	Scrub        system.Schedule `json:"scrub" doc:"When data is checked against parity"`
	ScrubPct     int             `json:"scrubPercent" minimum:"1" maximum:"100" doc:"How much of the array a scrub checks, in percent"`
	ScrubAge     int             `json:"scrubOlderThanDays" minimum:"0" maximum:"365" doc:"How old a block's last check must be for a scrub to check it, in days"`
	// Timers runs the schedule; a pool whose disks stay as they came, such
	// as a read-only import, keeps them off.
	Timers bool `json:"timers" doc:"Whether the schedule runs"`
}

func (in ParityInput) config() system.SnapraidConfig {
	return system.SnapraidConfig{Pool: in.Pool, Parity: in.Parity, Content: in.Content, Data: in.Data, Exclude: in.Exclude, BlockSizeKiB: in.BlockSizeKiB, AutosaveGB: in.AutosaveGB}
}

func (in ParityInput) schedule() system.ParitySchedule {
	return system.ParitySchedule{Pool: in.Pool, Mounts: in.config().Mounts(), Sync: in.Sync, Scrub: in.Scrub, ScrubPercent: in.ScrubPct, ScrubOlderThanDays: in.ScrubAge}
}

// Validate implements Input.
func (in ParityInput) Validate() error {
	if _, err := in.config().Render(); err != nil {
		return err
	}
	_, err := in.schedule().Units()
	return err
}

// parityTimers are a pool's timers.
func parityTimers(pool string) []string {
	return []string{system.SnapraidUnitName(pool, "sync", "timer"), system.SnapraidUnitName(pool, "scrub", "timer")}
}

// writeAgentUnits writes units the agent renders, reporting those it
// wrote.
func writeAgentUnits(ctx context.Context, env *Env, files map[string][]byte) ([]system.Effect, error) {
	var effects []system.Effect
	names := slices.Sorted(maps.Keys(files))
	for _, name := range names {
		content := files[name]
		old, err := env.System.Units.ReadUnit(ctx, name)
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return nil, err
		}
		if bytes.Equal(old, content) {
			env.remember(ctx, ledgerUnit, name, content)
			continue
		}
		effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: system.UnitDir + "/" + name})
		if env.Check {
			continue
		}
		if err := env.System.Units.WriteUnit(ctx, name, content); err != nil {
			return nil, err
		}
		env.remember(ctx, ledgerUnit, name, content)
	}
	if len(effects) > 0 && !env.Check {
		if err := env.System.Units.DaemonReload(ctx); err != nil {
			return nil, err
		}
	}
	return effects, nil
}

// setTimers enables and starts timers, or stops and disables them.
func setTimers(ctx context.Context, env *Env, timers []string, on bool) ([]system.Effect, error) {
	var effects []system.Effect
	units := env.System.Units
	for _, t := range timers {
		st, err := units.Status(ctx, t)
		if err != nil {
			return nil, err
		}
		if st.LoadState == "not-found" && !on {
			continue
		}
		enabled := st.UnitFileState == "enabled"
		if on == enabled && on == st.Active() {
			continue
		}
		action := "start"
		if !on {
			action = "stop"
		}
		effects = append(effects, system.Effect{Type: system.EffectService, Action: action, Target: t})
		if env.Check {
			continue
		}
		if on {
			if !enabled {
				if err := units.Enable(ctx, t); err != nil {
					return nil, err
				}
			}
			if !st.Active() {
				if err := units.Start(ctx, t); err != nil {
					return nil, err
				}
			}
			continue
		}
		if st.Active() {
			if err := units.Stop(ctx, t); err != nil {
				return nil, err
			}
		}
		if enabled {
			if err := units.Disable(ctx, t); err != nil {
				return nil, err
			}
		}
	}
	return effects, nil
}

// legacySnapraidConfig is where a parity pool's configuration was kept
// before it left the locations the general file operations write. Setting
// the pool up again, or removing it, takes away what is left there.
func legacySnapraidConfig(pool string) string {
	return system.GeneratedDir + "/storage/snapraid-" + pool + ".conf"
}

// removeSnapraidConfig removes a parity pool's configuration, and the
// copy an earlier release kept, reporting what it removed.
func removeSnapraidConfig(ctx context.Context, env *Env, pool string) ([]system.Effect, error) {
	var effects []system.Effect
	for _, f := range []struct{ root, file string }{
		{path.Dir(system.SnapraidConfigDir), system.SnapraidConfigPath(pool)},
		{system.ConfigDir, legacySnapraidConfig(pool)},
	} {
		removed, err := removeManagedFile(ctx, env, f.root, f.file)
		if err != nil {
			return nil, err
		}
		if removed {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: f.file})
		}
	}
	return effects, nil
}

// EnsureParity writes a parity pool's SnapRAID configuration and the
// services and timers that sync and scrub it. SnapRAID runs as root and
// writes the parity and content files its configuration names, so the
// configuration is the agent's alone to write: it goes in /etc/snapraid,
// which no general file operation reaches, rendered from input whose data
// disks are mount points directly in /mnt/racksail, with every parity and
// content file directly in one of them. None of those may be a link, and
// the runs bind to the disks' mounts and see nothing else of the machine
// but their programs and configuration, so a link planted later leads them
// nowhere either.
var EnsureParity = Register(Def[ParityInput, Result]{
	Name:    "EnsureParity",
	Summary: "Set up a parity pool's SnapRAID",
	Description: "Writes a parity pool's SnapRAID configuration under /etc/snapraid and the services and timers that bring its parity up to date " +
		"and check its data against it on schedule, and starts the timers, or keeps them off when asked. Data disks are mount points directly " +
		"in /mnt/racksail and parity and content files are directly in one, none of them a link; the runs bind to those mounts and see nothing else of the server " +
		"but their programs and configuration.",
	Effects: func(in ParityInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: system.SnapraidConfigPath(in.Pool)}}
	},
	Run: func(ctx context.Context, env *Env, in ParityInput) (Result, error) {
		cfg := in.config()
		config, err := cfg.Render()
		if err != nil {
			return Result{}, err
		}
		schedule := in.schedule()
		schedule.Program = system.FindRacksail(ctx, env.System.Files)
		units, err := schedule.Units()
		if err != nil {
			return Result{}, err
		}
		for _, p := range slices.Concat(cfg.Mounts(), cfg.Parity, cfg.Content) {
			if err := checkNoSymlinks(ctx, env, p); err != nil {
				return Result{}, err
			}
		}
		if err := needPackage(ctx, env, "EnsureParity", snapraidPackage); err != nil {
			return Result{}, err
		}
		var effects []system.Effect
		if !env.Check {
			// The runs bind the directory where rebuilds are noted, and
			// write what they found in the pool's own below it.
			if err := makeParityNotes(ctx, env, in.Pool); err != nil {
				return Result{}, err
			}
		}
		changed, err := writeManagedFile(ctx, env, path.Dir(system.SnapraidConfigDir), system.SnapraidConfigPath(in.Pool), config, 0o644)
		if err != nil {
			return Result{}, err
		}
		if changed {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: system.SnapraidConfigPath(in.Pool)})
		}
		written, err := writeAgentUnits(ctx, env, units)
		if err != nil {
			return Result{}, err
		}
		effects = append(effects, written...)
		// The units read the configuration where it is now, so the copy an
		// earlier release left in a write root goes.
		legacy := legacySnapraidConfig(in.Pool)
		removed, err := removeManagedFile(ctx, env, system.ConfigDir, legacy)
		if err != nil {
			return Result{}, err
		}
		if removed {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: legacy})
		}
		timers, err := setTimers(ctx, env, parityTimers(in.Pool), in.Timers)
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

// PoolNameInput names a pool whose services the agent renders.
type PoolNameInput struct {
	Pool string `json:"pool" doc:"The pool's name"`
}

var renderedPoolPattern = lazyregexp.New(`^[a-z][a-z0-9_-]{0,31}$`)

// Validate implements Input.
func (in PoolNameInput) Validate() error {
	if !renderedPoolPattern.MatchString(in.Pool) {
		return fmt.Errorf("pool name %q", in.Pool)
	}
	return nil
}

// removeAgentUnits stops, disables and removes units the agent rendered.
func removeAgentUnits(ctx context.Context, env *Env, names []string) ([]system.Effect, error) {
	var effects []system.Effect
	units := env.System.Units
	removed := false
	for _, name := range names {
		if _, err := units.ReadUnit(ctx, name); errors.Is(err, system.ErrNotFound) {
			env.forget(ctx, name)
			continue
		} else if err != nil {
			return nil, err
		}
		effects = append(effects, system.Effect{Type: system.EffectService, Action: "remove", Target: name})
		if env.Check {
			continue
		}
		st, err := units.Status(ctx, name)
		if err != nil {
			return nil, err
		}
		if st.Active() {
			if err := units.Stop(ctx, name); err != nil {
				return nil, err
			}
		}
		if st.UnitFileState == "enabled" {
			if err := units.Disable(ctx, name); err != nil {
				return nil, err
			}
		}
		if err := units.RemoveUnit(ctx, name); err != nil {
			return nil, err
		}
		env.forget(ctx, name)
		removed = true
	}
	if removed {
		if err := units.DaemonReload(ctx); err != nil {
			return nil, err
		}
	}
	return effects, nil
}

// RemoveParity removes a parity pool's SnapRAID configuration, services and
// timers. The parity files and data stay on the disks.
var RemoveParity = Register(Def[PoolNameInput, Result]{
	Name:    "RemoveParity",
	Summary: "Remove a parity pool's SnapRAID",
	Description: "Stops and removes a parity pool's sync, scrub and repair services and timers, its SnapRAID configuration, what the agent notes of its disks' rebuilds " +
		"and what its runs noted of damaged files and of its last repair. What is on the disks stays.",
	Effects: func(in PoolNameInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: system.SnapraidConfigPath(in.Pool)}}
	},
	Run: func(ctx context.Context, env *Env, in PoolNameInput) (Result, error) {
		names := append(parityTimers(in.Pool), system.SnapraidUnitName(in.Pool, "sync", "service"), system.SnapraidUnitName(in.Pool, "scrub", "service"), system.PoolTaskUnit(in.Pool, "repair", ""))
		effects, err := removeAgentUnits(ctx, env, names)
		if err != nil {
			return Result{}, err
		}
		removed, err := removeSnapraidConfig(ctx, env, in.Pool)
		if err != nil {
			return Result{}, err
		}
		effects = append(effects, removed...)
		// Without parity, no disk is rebuilt from it, and nothing is
		// repaired.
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

// ResetParity gives up a parity pool's parity, which the next sync then
// builds from scratch.
var ResetParity = Register(Def[PoolNameInput, Result]{
	Name:    "ResetParity",
	Summary: "Give up a pool's parity, to be built from scratch",
	Description: "Removes SnapRAID's list of a parity pool's files, of which every disk of the pool keeps a copy, and what the pool's runs noted of damaged files and of its last repair, " +
		"so the pool's next sync works the parity out anew from every file as it is. The parity gives nothing back until a sync has come to its end, " +
		"which the agent notes where it lasts across restarts. It needs every disk of the pool mounted and none of the pool's runs under way, and doesn't give up the parity a disk is being rebuilt from, " +
		"unless SnapRAID can't read its list on any disk, when no disk can be. The files on the disks stay as they are, and the parity files are written over by the sync.",
	Effects: func(in PoolNameInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "reset-parity", Target: in.Pool, Destructive: true}}
	},
	Run: func(ctx context.Context, env *Env, in PoolNameInput) (Result, error) {
		refuse := func(reason string) error { return ErrConflict.New("op", "ResetParity", "reason", reason) }
		cfg, _, missing, err := parityMounts(ctx, env, in.Pool)
		if errors.Is(err, system.ErrNotFound) {
			return Result{}, ErrNotFound.New("op", "ResetParity", "reason", "the pool "+in.Pool+" has no parity")
		}
		if err != nil {
			return Result{}, err
		}
		if len(missing) > 0 {
			return Result{}, refuse("building the parity from scratch takes every disk of the pool " + in.Pool + ", and " + strings.Join(missing, ", ") + " isn't mounted")
		}
		if err := parityIdle(ctx, env, in.Pool); err != nil {
			return Result{}, err
		}
		if held, err := readRebuild(ctx, env, in.Pool); err != nil {
			return Result{}, err
		} else if len(held) > 0 {
			r, err := parityReport(ctx, env, in.Pool)
			if err != nil {
				return Result{}, err
			}
			if !r.Unreadable {
				return Result{}, refuse("the disk " + strings.Join(r.Rebuilding, ", ") + " of the pool " + in.Pool + " is being rebuilt from the parity there is")
			}
		}
		effects := []system.Effect{{Type: system.EffectStorage, Action: "reset-parity", Target: in.Pool, Destructive: true}}
		var lists []string
		for _, p := range cfg.Content {
			if err := checkNoSymlinks(ctx, env, p); err != nil {
				return Result{}, err
			}
			if _, err := env.System.Files.Stat(ctx, p); errors.Is(err, system.ErrNotFound) {
				continue
			} else if err != nil {
				return Result{}, err
			}
			lists = append(lists, p)
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: p})
		}
		if env.Check {
			return Changed(effects...), nil
		}
		if err := makeParityNotes(ctx, env, in.Pool); err != nil {
			return Result{}, err
		}
		dir, notes := system.SnapraidNotesDir(in.Pool)+"/", env.System.Files.Beneath(system.ParityStateDir)
		// The note comes first: from the moment the first copy of the list
		// goes, the parity counts as given up. Only Racksail's own program
		// takes it away again, not a SnapRAID that runs by itself.
		if system.FindRacksail(ctx, env.System.Files) != "" {
			if err := notes.WriteFile(ctx, dir+system.SnapraidBuildNote, nil, 0o600, system.Owner{}); err != nil {
				return Result{}, err
			}
		}
		for _, p := range lists {
			if err := env.System.Files.Beneath(path.Dir(p)).Remove(ctx, p); err != nil && !errors.Is(err, system.ErrNotFound) {
				return Result{}, err
			}
		}
		for _, note := range []string{system.SnapraidUnreadableNote, system.SnapraidDamageNote, system.SnapraidRepairNote, system.SnapraidFailedNote, system.SnapraidProgressNote} {
			if err := notes.Remove(ctx, dir+note); err != nil && !errors.Is(err, system.ErrNotFound) {
				return Result{}, err
			}
		}
		if _, err := forgetRebuilds(ctx, env, in.Pool); err != nil {
			return Result{}, err
		}
		// A run the schedule started meanwhile read the list before it
		// went, and writes it again as it saves.
		return Changed(effects...), parityIdle(ctx, env, in.Pool)
	},
})

// parityIdle refuses while one of a parity pool's syncs, scrubs, repairs or
// rebuilds runs.
func parityIdle(ctx context.Context, env *Env, pool string) error {
	names := []string{system.SnapraidUnitName(pool, "sync", "service"), system.SnapraidUnitName(pool, "scrub", "service"), system.PoolTaskUnit(pool, "repair", "")}
	fixes, err := env.System.Units.List(ctx, "racksail-snapraid-"+pool+"-fix-*.service")
	if err != nil {
		return err
	}
	for _, f := range fixes {
		names = append(names, f.Name)
	}
	for _, name := range names {
		st, err := env.System.Units.Status(ctx, name)
		if err != nil {
			return err
		}
		if st.Active() || st.ActiveState == "activating" {
			return ErrConflict.New("op", "ResetParity", "reason", name+" of the pool "+pool+" runs, and its parity is given up only once it has ended")
		}
	}
	return nil
}

// parityMarked reports whether one of the notes that say something by being
// there is in a pool's notes.
func parityMarked(ctx context.Context, env *Env, pool, note string) bool {
	_, err := env.System.Files.Beneath(system.ParityStateDir).Stat(ctx, system.SnapraidNotesDir(pool)+"/"+note)
	return err == nil
}

// PoolRunInput starts one of a pool's runs now.
type PoolRunInput struct {
	Pool string `json:"pool" doc:"The pool's name"`
	// Run is sync, scrub or move: a parity pool's sync, a scrub, or the
	// mover of a cache.
	Run string `json:"run" enum:"sync,scrub,move" doc:"sync a parity pool, scrub a pool, or move a cache's files onto the pool's disks"`
	// Parity says the pool is a parity pool, whose scrub SnapRAID runs.
	Parity bool `json:"parity,omitempty" doc:"Whether the pool is a parity pool"`
	// First is for a sync that builds a pool's parity: there is nothing to
	// start once one was built in full.
	First bool `json:"first,omitempty" doc:"Start a sync only when the pool's parity was never built in full"`
	// Rebuilt is the disk, by its SnapRAID name, whose rebuild from parity
	// has ended well since the server started: what the agent notes of the
	// rebuild, which holds the pool's syncs, goes before the sync starts.
	Rebuilt string `json:"rebuilt,omitempty" doc:"The disk whose rebuild from parity ended well, by its SnapRAID name, whose hold on the pool's syncs goes before the sync starts"`
}

// Validate implements Input.
func (in PoolRunInput) Validate() error {
	if err := (PoolNameInput{Pool: in.Pool}).Validate(); err != nil {
		return err
	}
	if in.First && in.Run != "sync" {
		return fmt.Errorf("a first %s: only a sync builds parity", in.Run)
	}
	if in.Rebuilt != "" && (in.Run != "sync" || !in.Parity || !system.SnapraidDiskName(in.Rebuilt)) {
		return fmt.Errorf("a %s after the rebuild of %q: only a parity pool's sync follows a rebuild", in.Run, in.Rebuilt)
	}
	switch in.Run {
	case "sync", "scrub", "move":
		return nil
	}
	return fmt.Errorf("pool run %q", in.Run)
}

func (in PoolRunInput) unit() string {
	switch {
	case in.Run == "move":
		return system.MoverUnitName(in.Pool, "service")
	case in.Run == "scrub" && !in.Parity:
		return system.PoolTaskUnit(in.Pool, "scrub", "")
	}
	return system.SnapraidUnitName(in.Pool, in.Run, "service")
}

// StartPoolRun starts a parity pool's sync or scrub, or its cache's mover,
// now rather than on schedule, without waiting for it to finish.
var StartPoolRun = Register(Def[PoolRunInput, Result]{
	Name:    "StartPoolRun",
	Summary: "Start a pool's sync, scrub or mover now",
	Description: "Starts a parity pool's sync, a pool's scrub, or the mover of a cache, now rather than on schedule. It runs in the background; doing it while it runs does nothing, " +
		"and neither does asking for the sync that builds a pool's parity once that was built, or once it failed, which the schedule's sync or one asked for tries again. The sync after a disk's rebuild from parity first lifts the rebuild's hold " +
		"on the pool's syncs, once the rebuild has ended well since the server started.",
	Effects: func(in PoolRunInput) []system.Effect {
		effects := []system.Effect{{Type: system.EffectService, Action: "start", Target: in.unit()}}
		if in.Rebuilt != "" {
			effects = append([]system.Effect{{Type: system.EffectFile, Action: "write", Target: system.SnapraidRebuildPath(in.Pool)}}, effects...)
		}
		return effects
	},
	Run: func(ctx context.Context, env *Env, in PoolRunInput) (Result, error) {
		var lifted []system.Effect
		if in.Rebuilt != "" {
			var err error
			if lifted, err = liftRebuild(ctx, env, in.Pool, in.Rebuilt); err != nil {
				return Result{}, err
			}
		}
		st, err := env.System.Units.Status(ctx, in.unit())
		if err != nil {
			return Result{}, err
		}
		if st.LoadState == "not-found" && !env.Check {
			return Result{}, ErrNotFound.New("op", "StartPoolRun", "reason", "the pool "+in.Pool+" has no "+in.Run)
		}
		if st.Active() || st.ActiveState == "activating" {
			return changedIf(lifted), nil
		}
		if in.First {
			r, err := parityReport(ctx, env, in.Pool)
			if err != nil {
				return Result{}, err
			}
			// A build that failed isn't tried again with every look at
			// the pool, reading all its disks each time, but by the
			// schedule's sync or one asked for.
			if r.Built || r.Sync == "failed" {
				return changedIf(lifted), nil
			}
		}
		effects := append(lifted, system.Effect{Type: system.EffectService, Action: "start", Target: in.unit()})
		if env.Check {
			return Changed(effects...), nil
		}
		return Changed(effects...), env.System.Tasks.Queue(ctx, in.unit())
	},
})

// changedIf is Changed with effects, Unchanged with none.
func changedIf(effects []system.Effect) Result {
	if len(effects) == 0 {
		return Unchanged()
	}
	return Changed(effects...)
}

// Rebuilds from parity

// RebuildInput names a disk of a parity pool to be rebuilt from parity.
type RebuildInput struct {
	Pool string `json:"pool" doc:"The pool's name"`
	// Disk is the disk's SnapRAID name: a data disk's name in the pool, or
	// a parity level, whose parity is built anew.
	Disk string `json:"disk" doc:"The disk, by its SnapRAID name: a data disk's name in the pool, or a parity level such as parity or 2-parity, whose parity is built anew"`
}

// Validate implements Input.
func (in RebuildInput) Validate() error {
	if err := (PoolNameInput{Pool: in.Pool}).Validate(); err != nil {
		return err
	}
	if !system.SnapraidDiskName(in.Disk) {
		return fmt.Errorf("disk name %q: %w", in.Disk, system.ErrInvalid)
	}
	return nil
}

// HoldForRebuild notes that a disk of a parity pool is to be rebuilt from
// its parity. The note lasts across restarts, and while it is there the
// pool's runs read it and don't sync or scrub.
var HoldForRebuild = Register(Def[RebuildInput, Result]{
	Name:    "HoldForRebuild",
	Summary: "Hold a parity pool's syncs for a disk's rebuild",
	Description: "Notes, in the agent's state where it lasts across restarts, that a disk of a parity pool is to be rebuilt from its parity, or a parity level built anew. " +
		"Until the sync after the rebuild lifts the note, the pool's syncs and scrubs end without running: a sync would take the files not rebuilt yet for deleted " +
		"and give up their parity, the only copy of them left.",
	Effects: func(in RebuildInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: system.SnapraidRebuildPath(in.Pool)}}
	},
	Run: func(ctx context.Context, env *Env, in RebuildInput) (Result, error) {
		held, err := holdRebuild(ctx, env, in.Pool, in.Disk)
		if err != nil || !held {
			return Unchanged(), err
		}
		return Changed(system.Effect{Type: system.EffectFile, Action: "write", Target: system.SnapraidRebuildPath(in.Pool)}), nil
	},
})

// holdRebuild holds a pool's syncs for a disk's rebuild, noting when the
// rebuild's service last ended, unless the disk is held already, and
// reports whether it wasn't.
func holdRebuild(ctx context.Context, env *Env, pool, disk string) (bool, error) {
	holds, err := readRebuild(ctx, env, pool)
	if err != nil || slices.ContainsFunc(holds, func(h system.SnapraidHold) bool { return h.Disk == disk }) {
		return false, err
	}
	if env.Check {
		return true, nil
	}
	fix, err := env.System.Units.Status(ctx, system.PoolTaskUnit(pool, "fix", disk))
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return false, err
	}
	return true, writeRebuild(ctx, env, pool, append(holds, system.SnapraidHold{Disk: disk, Ended: fix.FinishedAt}))
}

// ForgetRebuild lets go of a hold on a parity pool's syncs whose disk left
// the pool, as the highest parity level a pool gives up.
var ForgetRebuild = Register(Def[RebuildInput, Result]{
	Name:    "ForgetRebuild",
	Summary: "Let go of a parity pool's hold for a disk that leaves it",
	Description: "Takes a disk out of what the agent notes of a parity pool's rebuilds, without waiting for its rebuild to end, for a disk that leaves the pool: " +
		"a parity level the pool gives up isn't built any more, and the pool's syncs and scrubs run again once nothing else is held.",
	Effects: func(in RebuildInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: system.SnapraidRebuildPath(in.Pool)}}
	},
	Run: func(ctx context.Context, env *Env, in RebuildInput) (Result, error) {
		holds, err := readRebuild(ctx, env, in.Pool)
		if err != nil {
			return Result{}, err
		}
		rest := slices.DeleteFunc(slices.Clone(holds), func(h system.SnapraidHold) bool { return h.Disk == in.Disk })
		if len(rest) == len(holds) {
			return Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: system.SnapraidRebuildPath(in.Pool)}
		if env.Check {
			return Changed(effect), nil
		}
		return Changed(effect), writeRebuild(ctx, env, in.Pool, rest)
	},
})

// forgetRebuilds takes away all the agent notes of a pool's rebuilds.
func forgetRebuilds(ctx context.Context, env *Env, pool string) ([]system.Effect, error) {
	held, err := readRebuild(ctx, env, pool)
	if err != nil || len(held) == 0 {
		return nil, err
	}
	effects := []system.Effect{{Type: system.EffectFile, Action: "delete", Target: system.SnapraidRebuildPath(pool)}}
	if env.Check {
		return effects, nil
	}
	return effects, writeRebuild(ctx, env, pool, nil)
}

// readRebuild reads which of a pool's disks are held for a rebuild.
func readRebuild(ctx context.Context, env *Env, pool string) ([]system.SnapraidHold, error) {
	data, err := env.System.Files.Beneath(system.ParityStateDir).ReadFile(ctx, system.SnapraidRebuildPath(pool), 4096)
	if errors.Is(err, system.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return system.ParseSnapraidRebuild(data), nil
}

// writeRebuild notes the disks of a pool held for a rebuild, and takes the
// note away when there are none.
func writeRebuild(ctx context.Context, env *Env, pool string, holds []system.SnapraidHold) error {
	file := system.SnapraidRebuildPath(pool)
	files := env.System.Files.Beneath(system.ParityStateDir)
	if len(holds) == 0 {
		if err := files.Remove(ctx, file); err != nil && !errors.Is(err, system.ErrNotFound) {
			return err
		}
		return nil
	}
	if err := makeParityState(ctx, env); err != nil {
		return err
	}
	return files.WriteFile(ctx, file, system.FormatSnapraidRebuild(holds), 0o600, system.Owner{})
}

// makeParityState makes the directory the agent notes rebuilds in, which
// the pool's runs bind to see them.
func makeParityState(ctx context.Context, env *Env) error {
	if err := env.System.Files.Beneath(path.Dir(system.AgentStateDir)).Mkdir(ctx, system.AgentStateDir, 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	if err := env.System.Files.Beneath(system.AgentStateDir).Mkdir(ctx, system.ParityStateDir, 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	return nil
}

// makeParityNotes makes the directory where a pool's runs note what they
// found, which they bind to write there.
func makeParityNotes(ctx context.Context, env *Env, pool string) error {
	if err := makeParityState(ctx, env); err != nil {
		return err
	}
	if err := env.System.Files.Beneath(system.ParityStateDir).Mkdir(ctx, system.SnapraidNotesDir(pool), 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	return nil
}

// readParityNotes reads what a pool's runs noted: which files the latest
// check of its damaged blocks found, and how its last repair went. A note
// that isn't there, or can't be read, is left out: the next run writes it
// again.
func readParityNotes(ctx context.Context, env *Env, pool string) (*system.SnapraidDamage, *system.SnapraidRepair) {
	files := env.System.Files.Beneath(system.ParityStateDir)
	read := func(name string) []byte {
		data, err := files.ReadFile(ctx, system.SnapraidNotesDir(pool)+"/"+name, 1<<20)
		if err != nil {
			return nil
		}
		return data
	}
	var damage *system.SnapraidDamage
	var repair *system.SnapraidRepair
	if data := read(system.SnapraidDamageNote); data != nil {
		if d, err := system.ParseSnapraidDamage(data); err == nil {
			damage = &d
		}
	}
	if data := read(system.SnapraidRepairNote); data != nil {
		if r, err := system.ParseSnapraidRepair(data); err == nil {
			repair = &r
		}
	}
	return damage, repair
}

// syncFailure reads how a pool's last sync failed, as the sync noted it: nil
// when it didn't.
func syncFailure(ctx context.Context, env *Env, pool string) *system.SnapraidFailure {
	data, err := env.System.Files.Beneath(system.ParityStateDir).ReadFile(ctx, system.SnapraidNotesDir(pool)+"/"+system.SnapraidFailedNote, 1<<10)
	var f system.SnapraidFailure
	if err != nil || json.Unmarshal(data, &f) != nil || f.Exit <= 0 {
		return nil
	}
	return &f
}

// progressCounts is how long a run's note of how far it is counts. A run
// writes it anew several times a minute, so an older one is of a run that
// was killed, or says nothing any more, as one whose disk doesn't answer.
const progressCounts = 5 * time.Minute

// runProgress reads how far a pool's run is, as the run noted it: nil when
// it didn't.
func runProgress(ctx context.Context, env *Env, pool string) *system.SnapraidProgress {
	files, note := env.System.Files.Beneath(system.ParityStateDir), system.SnapraidNotesDir(pool)+"/"+system.SnapraidProgressNote
	now := time.Now()
	if env.Runtime != nil {
		now = env.Runtime.now()
	}
	if fi, err := files.Stat(ctx, note); err != nil || now.Sub(fi.ModTime) > progressCounts {
		return nil
	}
	data, err := files.ReadFile(ctx, note, 1<<10)
	var p system.SnapraidProgress
	if err != nil || json.Unmarshal(data, &p) != nil || !slices.Contains([]string{"sync", "scrub", "fix", "check"}, p.Run) || p.Percent < 0 || p.Percent > 100 || p.MinutesLeft < 0 {
		return nil
	}
	return &p
}

// forgetParityNotes takes away what a pool's runs noted.
func forgetParityNotes(ctx context.Context, env *Env, pool string) ([]system.Effect, error) {
	files := env.System.Files.Beneath(system.ParityStateDir)
	dir := system.SnapraidNotesDir(pool)
	if _, err := files.Stat(ctx, dir); errors.Is(err, system.ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	effects := []system.Effect{{Type: system.EffectFile, Action: "delete", Target: dir}}
	if env.Check {
		return effects, nil
	}
	return effects, files.RemoveAll(ctx, dir)
}

// liftRebuild takes a disk's hold off a pool's syncs, once its rebuild,
// which the fix service runs, has come to its end since the hold began.
func liftRebuild(ctx context.Context, env *Env, pool, disk string) ([]system.Effect, error) {
	holds, err := readRebuild(ctx, env, pool)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(holds, func(h system.SnapraidHold) bool { return h.Disk == disk })
	if i < 0 {
		return nil, nil
	}
	fix, err := env.System.Units.Status(ctx, system.PoolTaskUnit(pool, "fix", disk))
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return nil, err
	}
	// A rebuild that came to its end without rebuilding all renamed the
	// files it couldn't give back, and waiting longer saves none of them.
	// One that had ended when the hold began was another disk's.
	ended := fix.ExitStatus == 0 || fix.ExitStatus == system.SnapraidPartial
	if fix.Active() || fix.ActiveState == "activating" || fix.Failed() || fix.FinishedAt.IsZero() || fix.FinishedAt.Equal(holds[i].Ended) || !ended {
		return nil, ErrConflict.New("op", "StartPoolRun", "reason", "the rebuild of the disk "+disk+" of the pool "+pool+" hasn't come to its end since its hold began")
	}
	effects := []system.Effect{{Type: system.EffectFile, Action: "write", Target: system.SnapraidRebuildPath(pool)}}
	if env.Check {
		return effects, nil
	}
	return effects, writeRebuild(ctx, env, pool, slices.Delete(holds, i, i+1))
}

// parityMounts reads a parity pool's disks from its configuration, which
// only the agent writes, and splits their mount points into those mounted
// now and the others.
func parityMounts(ctx context.Context, env *Env, pool string) (cfg system.SnapraidConfig, mounted, missing []string, err error) {
	data, err := env.System.Files.ReadFile(ctx, system.SnapraidConfigPath(pool), 1<<20)
	if err != nil {
		return cfg, nil, nil, err
	}
	if cfg, err = system.ParseSnapraidConfig(pool, data); err != nil {
		return cfg, nil, nil, err
	}
	mounts, err := env.System.Mounts.List(ctx)
	if err != nil {
		return cfg, nil, nil, err
	}
	for _, mp := range cfg.Mounts() {
		if slices.ContainsFunc(mounts, func(m system.Mount) bool { return m.Target == mp }) {
			mounted = append(mounted, mp)
		} else {
			missing = append(missing, mp)
		}
	}
	return cfg, mounted, missing, nil
}

// ParityReport is what ParityStatus answers.
type ParityReport struct {
	// Sync and Scrub are their services' states: idle, running or failed.
	Sync  string `json:"sync" enum:"idle,running,failed,missing" doc:"Whether a sync runs, or the last one failed"`
	Scrub string `json:"scrub" enum:"idle,running,failed,missing" doc:"Whether a scrub runs, or the last one failed"`
	// Synced says the parity covers every file; Errors counts what SnapRAID
	// found wrong.
	Synced bool  `json:"synced" doc:"Whether the parity covers every file"`
	Errors int64 `json:"errors" doc:"What SnapRAID found wrong"`
	// Built says the parity was worked out in full: it covers every file,
	// or a sync came to its end since the server started, rather than being
	// stopped, and left out only files that changed while it ran, which the
	// next one takes up.
	Built bool `json:"built" doc:"Whether the parity was worked out in full, but for files that changed while it was"`
	// Full says the last sync failed because the parity disks have no room
	// for the parity of all the files.
	Full bool `json:"full,omitempty" doc:"Whether the last sync failed because the parity disks have no room for the parity of all the files"`
	// Unreadable says the pool's latest run failed because SnapRAID can't
	// read its list of the pool's files on any of the pool's disks, which
	// only building the parity from scratch sets right.
	Unreadable bool `json:"unreadable,omitempty" doc:"Whether SnapRAID can't read its list of the pool's files on any of the pool's disks, as the latest run found, so the parity gives nothing back until it is built from scratch"`
	// Building says the parity was given up to be built from scratch, and
	// no sync has come to its end since.
	Building bool `json:"building,omitempty" doc:"Whether the parity is being built from scratch, so it gives nothing back until a sync has come to its end"`
	// Progress is how far the pool's sync, scrub, repair or rebuild is
	// while it goes through the data.
	Progress *system.SnapraidProgress `json:"progress,omitempty" doc:"How far the run that goes on is, once it says so"`
	// Rebuilding are the disks held for a rebuild from parity, by their
	// SnapRAID names: until the sync after it, the pool's syncs and scrubs
	// don't run.
	Rebuilding []string `json:"rebuilding,omitempty" doc:"The disks being rebuilt from parity, by their SnapRAID names, until whose rebuild has ended the pool's syncs and scrubs don't run"`
	// ScrubbedPercent is how much of the array was ever checked, and
	// OldestScrubDays the age of the oldest check.
	ScrubbedPercent int `json:"scrubbedPercent" doc:"How much of the array was ever checked against parity, in percent"`
	OldestScrubDays int `json:"oldestScrubDays" doc:"How many days ago the least recently checked block was checked"`
	// Repair is the state of the service that repairs damaged blocks, as
	// Sync and Scrub are theirs; missing before the first repair.
	Repair string `json:"repair,omitempty" enum:"idle,running,failed,missing" doc:"Whether a repair of damaged blocks runs, or the last one failed"`
	// Damaged is what the latest check of the blocks a sync or a scrub
	// marked bad found, and Repaired how the last repair went, as the
	// pool's runs noted them.
	Damaged  *system.SnapraidDamage `json:"damaged,omitempty" doc:"Which files hold the blocks a sync or a scrub found damaged, as the latest check of those blocks found"`
	Repaired *system.SnapraidRepair `json:"repaired,omitempty" doc:"How the last repair of damaged blocks went"`
}

var (
	snapraidUnscrubbed = lazyregexp.New(`([0-9]+)% of the array is not scrubbed`)
	snapraidOldest     = lazyregexp.New(`oldest block was scrubbed ([0-9]+) days? ago`)
	snapraidErrors     = lazyregexp.New(`(?i)([0-9]+) (?:errors?|io errors?|data errors?)`)
)

// parseSnapraidStatus reads what snapraid status prints. Before the first
// sync there is no content file, and SnapRAID takes the array for empty
// and says nothing of it being out of sync, though none of its files has
// parity yet.
func parseSnapraidStatus(out string) ParityReport {
	never := strings.Contains(out, "No content file found")
	r := ParityReport{Synced: !never && !strings.Contains(out, "NOT fully synced") && !strings.Contains(out, "sync in progress"), ScrubbedPercent: 100}
	if never {
		r.ScrubbedPercent = 0
	}
	if m := snapraidUnscrubbed.FindStringSubmatch(out); m != nil {
		n, _ := strconv.Atoi(m[1])
		r.ScrubbedPercent = 100 - n
	}
	if m := snapraidOldest.FindStringSubmatch(out); m != nil {
		r.OldestScrubDays, _ = strconv.Atoi(m[1])
	}
	if !strings.Contains(out, "No error detected") {
		for _, m := range snapraidErrors.FindAllStringSubmatch(out, -1) {
			n, _ := strconv.ParseInt(m[1], 10, 64)
			r.Errors += n
		}
	}
	return r
}

func runState(st system.UnitState) string {
	switch {
	case st.LoadState == "not-found":
		return "missing"
	case st.Active() || st.ActiveState == "activating":
		return "running"
	case st.Failed():
		return "failed"
	}
	return "idle"
}

// ParityStatus reports a parity pool's sync and scrub.
var ParityStatus = Register(Def[PoolNameInput, ParityReport]{
	Name:    "ParityStatus",
	Summary: "Report a parity pool's parity",
	Description: "Says whether a parity pool's sync, scrub or repair runs or last failed, whether its parity covers every file, how much of it was checked and when, " +
		"which of its disks are held for a rebuild from parity, which files hold the blocks a sync or a scrub found damaged, and how the last repair of those went, " +
		"whether SnapRAID can't read its list of the pool's files on any disk, whether the parity is being built from scratch, and how far the run that goes on is.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, in PoolNameInput) (ParityReport, error) {
		r, err := parityStatus(ctx, env, in)
		if err != nil {
			return r, err
		}
		r.Damaged, r.Repaired = readParityNotes(ctx, env, in.Pool)
		if r.Building = parityMarked(ctx, env, in.Pool, system.SnapraidBuildNote) && !r.Synced; r.Building {
			// A sync that came to its end before was of the parity given
			// up.
			r.Built = false
		}
		holds, err := readRebuild(ctx, env, in.Pool)
		r.Rebuilding = system.SnapraidHeld(holds)
		if r.Sync == "running" || r.Scrub == "running" || r.Repair == "running" || len(r.Rebuilding) > 0 {
			r.Progress = runProgress(ctx, env, in.Pool)
		}
		return r, err
	},
})

// parityStatus is what ParityStatus reports but for the disks held for a
// rebuild, what the last runs found damaged and repaired, whether the
// parity is being built from scratch, and how far a run is.
func parityStatus(ctx context.Context, env *Env, in PoolNameInput) (ParityReport, error) {
	var r ParityReport
	units := env.System.Units
	sync, err := units.Status(ctx, system.SnapraidUnitName(in.Pool, "sync", "service"))
	if err != nil {
		return r, err
	}
	scrub, err := units.Status(ctx, system.SnapraidUnitName(in.Pool, "scrub", "service"))
	if err != nil {
		return r, err
	}
	repair, err := units.Status(ctx, system.PoolTaskUnit(in.Pool, "repair", ""))
	if err != nil {
		return r, err
	}
	syncState, scrubState, repairState := runState(sync), runState(scrub), runState(repair)
	ended := sync.ExitStatus
	if f := syncFailure(ctx, env, in.Pool); f != nil && syncState == "idle" {
		// The server restarted since.
		syncState, ended = "failed", f.Exit
	}
	runs := ParityReport{Sync: syncState, Scrub: scrubState, Repair: repairState, Full: syncState == "failed" && ended == system.SnapraidNoRoom,
		Unreadable: parityMarked(ctx, env, in.Pool, system.SnapraidUnreadableNote)}
	if syncState == "missing" || syncState == "running" || scrubState == "running" || repairState == "running" {
		// SnapRAID keeps its lock while it runs, and status would wait.
		return runs, nil
	}
	if runs.Unreadable {
		// Asking SnapRAID would only have it read what it can't again.
		return runs, nil
	}
	ok, err := packageInstalled(ctx, env, snapraidPackage)
	if err != nil || !ok {
		return runs, err
	}
	// Status runs as root too, so it is confined to the pool's disks
	// as its runs are.
	cfg, mounted, missing, err := parityMounts(ctx, env, in.Pool)
	switch {
	case errors.Is(err, system.ErrNotFound):
		return runs, nil
	case err != nil:
		return r, err
	case len(mounted) == 0:
		// None of its disks is there to report on.
		return runs, nil
	}
	r, err = snapraidReport(ctx, env, cfg, mounted, missing)
	r.Sync, r.Scrub, r.Repair, r.Full = runs.Sync, runs.Scrub, runs.Repair, runs.Full
	if err != nil {
		return r, err
	}
	r.Built = r.Synced || syncState == "idle" && !sync.FinishedAt.IsZero() && sync.ExitStatus == 0
	return r, nil
}

// snapraidReport asks SnapRAID for the state of a pool's parity. It answers
// from its content files alone, which take 16 bytes for each 256 KiB of
// data, so for an array of 20 TB it would read more than a gigabyte, and
// wake a disk that sleeps, each time the pool is looked at. So what it said
// last is given again until those files change, as every run changes them.
func snapraidReport(ctx context.Context, env *Env, cfg system.SnapraidConfig, mounted, missing []string) (ParityReport, error) {
	content := contentState(ctx, env, cfg)
	if rt := env.Runtime; rt != nil && content != "" {
		if r, ok := rt.lastParity(cfg.Pool, content); ok {
			return r, nil
		}
	}
	unit := fmt.Sprintf("racksail-snapraid-%s-status-%08x", cfg.Pool, rand.Uint32())
	cmd, err := system.SnapraidStatus(cfg.Pool, unit, mounted, missing)
	if err != nil {
		return ParityReport{}, err
	}
	out, err := env.System.Exec.Run(ctx, cmd)
	r := parseSnapraidStatus(string(out.Stdout) + string(out.Stderr))
	var exitErr *system.ExitError
	if err != nil {
		// Parity that was never synced makes status fail.
		r.Synced = false
		if !errors.As(err, &exitErr) {
			return r, err
		}
		return r, nil
	}
	if rt := env.Runtime; rt != nil && content != "" {
		rt.rememberParity(cfg.Pool, content, r)
	}
	return r, nil
}

// contentState tells a pool's content files from what they were before by
// their sizes and times, which are read without reading them. It is empty
// when none is there.
func contentState(ctx context.Context, env *Env, cfg system.SnapraidConfig) string {
	var b strings.Builder
	for _, p := range cfg.Content {
		st, err := env.System.Files.Stat(ctx, p)
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "%s %d %d %d\n", p, st.Size, st.ModTime.UnixNano(), st.ChangeTime.UnixNano())
	}
	return b.String()
}

// Spin-down

// SpinDownInput is every disk hd-idle spins down and after how long.
type SpinDownInput struct {
	Disks []system.SpinDownDisk `json:"disks" doc:"The disks hd-idle spins down; none stops it"`
}

// Validate implements Input.
func (in SpinDownInput) Validate() error {
	if len(in.Disks) == 0 {
		return nil
	}
	_, err := system.SpinDownUnitFile(in.Disks)
	return err
}

// ConfigureSpinDown has hd-idle spin down the disks given after their idle
// times, and stops it when none are given.
var ConfigureSpinDown = Register(Def[SpinDownInput, Result]{
	Name:    "ConfigureSpinDown",
	Summary: "Spin idle disks down",
	Description: "Runs hd-idle with each disk's idle time, so disks nothing reads or writes spin down; other disks keep spinning. With no disks, it stops " +
		"and removes the service. The service hd-idle's package brings stays off.",
	Effects: func(in SpinDownInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "configure", Target: system.SpinDownUnit}}
	},
	Run: func(ctx context.Context, env *Env, in SpinDownInput) (Result, error) {
		if len(in.Disks) == 0 {
			effects, err := removeAgentUnits(ctx, env, []string{system.SpinDownUnit})
			if err != nil || len(effects) == 0 {
				return Unchanged(), err
			}
			return Changed(effects...), nil
		}
		content, err := system.SpinDownUnitFile(in.Disks)
		if err != nil {
			return Result{}, err
		}
		if err := needPackage(ctx, env, "ConfigureSpinDown", hdIdlePackage); err != nil {
			return Result{}, err
		}
		units := env.System.Units
		var effects []system.Effect
		// The package's own service reads its settings from elsewhere and
		// would spin every disk down.
		if pkg, err := units.Status(ctx, "hd-idle.service"); err == nil && pkg.LoadState != "not-found" && (pkg.Active() || pkg.UnitFileState == "enabled") {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "stop", Target: "hd-idle.service"})
			if !env.Check {
				if pkg.Active() {
					if err := units.Stop(ctx, "hd-idle.service"); err != nil {
						return Result{}, err
					}
				}
				if pkg.UnitFileState == "enabled" {
					if err := units.Disable(ctx, "hd-idle.service"); err != nil {
						return Result{}, err
					}
				}
			}
		}
		written, err := writeAgentUnits(ctx, env, map[string][]byte{system.SpinDownUnit: content})
		if err != nil {
			return Result{}, err
		}
		effects = append(effects, written...)
		st, err := units.Status(ctx, system.SpinDownUnit)
		if err != nil {
			return Result{}, err
		}
		if len(written) > 0 || !st.Active() || st.UnitFileState != "enabled" {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "restart", Target: system.SpinDownUnit})
			if !env.Check {
				if st.UnitFileState != "enabled" {
					if err := units.Enable(ctx, system.SpinDownUnit); err != nil {
						return Result{}, err
					}
				}
				if err := units.Restart(ctx, system.SpinDownUnit); err != nil {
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

// SpinDownDisk spins a disk down now.
var SpinDownDisk = Register(Def[DiskInput, Result]{
	Name:        "SpinDownDisk",
	Summary:     "Spin a disk down now",
	Description: "Spins a disk down at once with hd-idle; the next read or write spins it up again. A disk that sleeps already is left so.",
	Effects: func(in DiskInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "spin-down", Target: in.Name}}
	},
	Run: func(ctx context.Context, env *Env, in DiskInput) (Result, error) {
		if ok, _ := packageInstalled(ctx, env, smartPackage); ok {
			if state, err := env.System.Tasks.PowerState(ctx, in.Name); err == nil && state == system.PowerStandby {
				return Unchanged(), nil
			}
		}
		if err := needPackage(ctx, env, "SpinDownDisk", hdIdlePackage); err != nil {
			return Result{}, err
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "spin-down", Target: in.Name}
		if env.Check {
			return Changed(effect), nil
		}
		return Changed(effect), env.System.Tasks.SpinDown(ctx, in.Name)
	},
})

// DiskState is a disk's power state and, when it was awake, its health.
type DiskState struct {
	// Power is active or standby; unknown until smartmontools is there.
	Power string `json:"power" enum:"active,standby,unknown" doc:"Whether the disk spins: active, standby, or unknown until smartmontools is installed"`
	// SMART is left out for a disk that sleeps, which reading it would wake.
	SMART *system.SMARTReport `json:"smart,omitempty" doc:"The disk's health, left out while it sleeps"`
}

// ReadDiskState reads a disk's health without waking it.
var ReadDiskState = Register(Def[DiskInput, DiskState]{
	Name:        "ReadDiskState",
	Summary:     "Read a disk's health without waking it",
	Description: "Says whether a disk spins and, when it does, reads its SMART report; a disk that sleeps is left asleep. Both need smartmontools.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *Env, in DiskInput) (DiskState, error) {
		ok, err := packageInstalled(ctx, env, smartPackage)
		if err != nil || !ok {
			return DiskState{Power: "unknown"}, err
		}
		power, err := env.System.Tasks.PowerState(ctx, in.Name)
		if err != nil {
			return DiskState{}, err
		}
		if power == system.PowerStandby {
			return DiskState{Power: power}, nil
		}
		report, err := env.System.Disks.SMART(ctx, in.Name)
		if err != nil {
			return DiskState{}, err
		}
		return DiskState{Power: power, SMART: &report}, nil
	},
})

// Cache movers

// MoverInput is the mover of a pool's caches.
type MoverInput struct {
	Pool string `json:"pool" doc:"The pool the caches are in front of"`
	From string `json:"from,omitempty" doc:"The directory of the cache the pool uses, if it uses one"`
	// Retired are caches the pool no longer uses that still hold its
	// files, which the mover empties first and removes the directories of
	// that their files leave.
	Retired  []string        `json:"retired,omitempty" doc:"The directories of caches the pool no longer uses that still hold its files, oldest first: the mover empties them first and removes the directories their moved files leave, so that one it has emptied holds nothing"`
	To       string          `json:"to" doc:"Where their files go, the pool's disks without the cache"`
	Schedule system.Schedule `json:"schedule" doc:"When the mover runs"`
}

func (in MoverInput) mover() system.Mover {
	return system.Mover{Pool: in.Pool, From: in.From, Retired: in.Retired, To: in.To, Schedule: in.Schedule}
}

// Validate implements Input.
func (in MoverInput) Validate() error {
	if len(in.Retired) > 64 {
		return fmt.Errorf("too many caches")
	}
	for _, dir := range in.Retired {
		if err := checkCacheDir(dir, in.Pool); err != nil {
			return err
		}
	}
	_, err := in.mover().Units()
	return err
}

// EnsureMover writes and schedules the mover that moves a pool's caches'
// files onto the disks of the pool behind them. rsync runs as root, so it
// binds to the caches' and the pool's mounts and sees nothing else of the
// machine but its programs: a link a cache's directory becomes after the
// check leads it nowhere, rather than to root's files.
var EnsureMover = Register(Def[MoverInput, Result]{
	Name:    "EnsureMover",
	Summary: "Schedule a cache's mover",
	Description: "Writes the service that moves what a pool's cache holds onto the pool's disks with rsync, and its timer, and starts the timer. " +
		"Files written meanwhile stay on the cache until the next run. Every run first empties the caches the pool no longer uses, oldest first, " +
		"removing the directories their moved files leave so that one it has emptied holds nothing, and then the cache it uses. " +
		"The run sees nothing of the server but those disks and its programs.",
	Effects: func(in MoverInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "schedule", Target: system.MoverUnitName(in.Pool, "timer")}}
	},
	Run: func(ctx context.Context, env *Env, in MoverInput) (Result, error) {
		files, err := in.mover().Units()
		if err != nil {
			return Result{}, err
		}
		paths := append(slices.Clone(in.Retired), in.To)
		if in.From != "" {
			paths = append(paths, in.From)
		}
		for _, p := range paths {
			if err := checkNoSymlinks(ctx, env, p); err != nil {
				return Result{}, err
			}
		}
		if err := needPackage(ctx, env, "EnsureMover", rsyncPackage); err != nil {
			return Result{}, err
		}
		effects, err := writeAgentUnits(ctx, env, files)
		if err != nil {
			return Result{}, err
		}
		timers, err := setTimers(ctx, env, []string{system.MoverUnitName(in.Pool, "timer")}, true)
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

// RemoveMover stops and removes a cache's mover.
var RemoveMover = Register(Def[PoolNameInput, Result]{
	Name:        "RemoveMover",
	Summary:     "Remove a cache's mover",
	Description: "Stops and removes the service and timer that move a pool's cache onto its disks.",
	Effects: func(in PoolNameInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "remove", Target: system.MoverUnitName(in.Pool, "timer")}}
	},
	Run: func(ctx context.Context, env *Env, in PoolNameInput) (Result, error) {
		effects, err := removeAgentUnits(ctx, env, []string{system.MoverUnitName(in.Pool, "timer"), system.MoverUnitName(in.Pool, "service")})
		if err != nil || len(effects) == 0 {
			return Unchanged(), err
		}
		return Changed(effects...), nil
	},
})

// Disk monitoring

// DiskMonitoringInput is how smartd watches the disks; Off stops it.
type DiskMonitoringInput struct {
	Config system.SmartdConfig `json:"config" doc:"How smartd watches the disks"`
	Off    bool                `json:"off,omitempty" doc:"Stop watching the disks"`
}

// Validate implements Input.
func (in DiskMonitoringInput) Validate() error {
	if in.Off {
		return nil
	}
	_, err := in.Config.Render()
	return err
}

const smartdUnit = "smartmontools.service"

// smartdDropIn has smartd run on every server. Debian's service leaves
// virtual machines out, whose disks may be real ones passed through, and
// smartd ends with an error where no disk has SMART, as on a small PC with
// nothing but eMMC, so a service that is checked would never be well there.
// Options an admin gives smartd in /etc/default/smartmontools come first.
const (
	smartdDropInName = "racksail"
	smartdDropIn     = "[Unit]\nConditionVirtualization=\n\n[Service]\nEnvironment=\"smartd_opts=-q never\"\n"
)

// ensureSmartdDropIn writes smartdDropIn, or removes it, reporting what it
// changed.
func ensureSmartdDropIn(ctx context.Context, env *Env, want bool) ([]system.Effect, error) {
	target := system.UnitDir + "/" + smartdUnit + ".d/" + smartdDropInName + ".conf"
	current, err := env.System.Files.ReadFile(ctx, target, 64<<10)
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return nil, err
	}
	effect := system.Effect{Type: system.EffectFile, Action: "write", Target: target}
	switch {
	case want && err == nil && string(current) == smartdDropIn:
		env.remember(ctx, ledgerDropIn, target, current)
		return nil, nil
	case !want && err != nil:
		env.forget(ctx, target)
		return nil, nil
	case !want:
		effect.Action = "delete"
	}
	if env.Check {
		return []system.Effect{effect}, nil
	}
	if want {
		if err := env.System.Units.WriteDropIn(ctx, smartdUnit, smartdDropInName, []byte(smartdDropIn)); err != nil {
			return nil, err
		}
		env.remember(ctx, ledgerDropIn, target, []byte(smartdDropIn))
	} else {
		if err := env.System.Units.RemoveDropIn(ctx, smartdUnit, smartdDropInName); err != nil {
			return nil, err
		}
		env.forget(ctx, target)
	}
	return []system.Effect{effect}, env.System.Units.DaemonReload(ctx)
}

// ConfigureDiskMonitoring has smartd watch every disk and run self-tests on
// schedule, or stops it.
var ConfigureDiskMonitoring = Register(Def[DiskMonitoringInput, Result]{
	Name:    "ConfigureDiskMonitoring",
	Summary: "Watch the disks with smartd",
	Description: "Writes smartd's configuration, which watches every disk's health and temperature without waking sleeping ones and runs self-tests on schedule, " +
		"and restarts smartd; or stops smartd.",
	Effects: func(in DiskMonitoringInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "configure", Target: smartdUnit}}
	},
	Run: func(ctx context.Context, env *Env, in DiskMonitoringInput) (Result, error) {
		units := env.System.Units
		if in.Off {
			st, err := units.Status(ctx, smartdUnit)
			if err != nil || st.LoadState == "not-found" {
				return Unchanged(), err
			}
			effects, err := ensureSmartdDropIn(ctx, env, false)
			if err != nil {
				return Result{}, err
			}
			if !st.Active() && st.UnitFileState != "enabled" {
				if len(effects) == 0 {
					return Unchanged(), nil
				}
				return Changed(effects...), nil
			}
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "stop", Target: smartdUnit})
			if env.Check {
				return Changed(effects...), nil
			}
			if st.Active() {
				if err := units.Stop(ctx, smartdUnit); err != nil {
					return Result{}, err
				}
			}
			if st.UnitFileState == "enabled" {
				if err := units.Disable(ctx, smartdUnit); err != nil {
					return Result{}, err
				}
			}
			return Changed(effects...), nil
		}
		content, err := in.Config.Render()
		if err != nil {
			return Result{}, err
		}
		if err := needPackage(ctx, env, "ConfigureDiskMonitoring", smartPackage); err != nil {
			return Result{}, err
		}
		var effects []system.Effect
		changed, err := writeManagedFile(ctx, env, "/etc", system.SmartdConfigFile, content, 0o644)
		if err != nil {
			return Result{}, err
		}
		if changed {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: system.SmartdConfigFile})
		}
		dropIn, err := ensureSmartdDropIn(ctx, env, true)
		if err != nil {
			return Result{}, err
		}
		effects = append(effects, dropIn...)
		st, err := units.Status(ctx, smartdUnit)
		if err != nil {
			return Result{}, err
		}
		if len(effects) > 0 || !st.Active() || st.UnitFileState != "enabled" {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "restart", Target: smartdUnit})
			if !env.Check {
				if st.UnitFileState != "enabled" {
					if err := units.Enable(ctx, smartdUnit); err != nil {
						return Result{}, err
					}
				}
				if err := units.Restart(ctx, smartdUnit); err != nil {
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

// Burn-in tests

// BurnInInput starts a disk's burn-in test.
type BurnInInput struct {
	Name   string `json:"name" doc:"Kernel name of the disk"`
	Passes int    `json:"passes" minimum:"1" maximum:"4" doc:"How many times every pattern is written and read back"`
}

// Validate implements Input.
func (in BurnInInput) Validate() error {
	if err := (DiskInput{Name: in.Name}).Validate(); err != nil {
		return err
	}
	if in.Passes < 1 || in.Passes > 4 {
		return fmt.Errorf("passes must be between 1 and 4")
	}
	return nil
}

// StartBurnIn starts writing and reading back patterns across a whole
// unused disk, which destroys what is on it.
var StartBurnIn = Register(Def[BurnInInput, Result]{
	Name:    "StartBurnIn",
	Summary: "Start a disk's burn-in test",
	Description: "Writes test patterns across the whole of a disk nothing uses and reads them back with badblocks, in the background, which destroys everything " +
		"on the disk. A burn-in that runs already is left to finish; BurnInStatus follows it.",
	Effects: func(in BurnInInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "burn-in", Target: in.Name, Destructive: true}}
	},
	Run: func(ctx context.Context, env *Env, in BurnInInput) (Result, error) {
		if err := deviceUnused(ctx, env.System, "/dev/"+in.Name); err != nil {
			return Result{}, err
		}
		st, err := env.System.Tasks.BurnIn(ctx, in.Name)
		if err != nil {
			return Result{}, err
		}
		if st.State == "running" {
			return Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "burn-in", Target: in.Name, Destructive: true}
		if env.Check {
			return Changed(effect), nil
		}
		return Changed(effect), env.System.Tasks.StartBurnIn(ctx, in.Name, system.BurnInSpec{Passes: in.Passes})
	},
})

// BurnInStatus reports how a disk's burn-in test is going.
var BurnInStatus = Register(Def[DiskInput, system.BurnInState]{
	Name:     "BurnInStatus",
	Summary:  "Report a disk's burn-in test",
	ReadOnly: true,
	Run: func(ctx context.Context, env *Env, in DiskInput) (system.BurnInState, error) {
		return env.System.Tasks.BurnIn(ctx, in.Name)
	},
})

// StopBurnIn stops a disk's burn-in test.
var StopBurnIn = Register(Def[DiskInput, Result]{
	Name:    "StopBurnIn",
	Summary: "Stop a disk's burn-in test",
	Effects: func(in DiskInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "stop-burn-in", Target: in.Name}}
	},
	Run: func(ctx context.Context, env *Env, in DiskInput) (Result, error) {
		st, err := env.System.Tasks.BurnIn(ctx, in.Name)
		if err != nil {
			return Result{}, err
		}
		if st.State != "running" {
			return Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "stop-burn-in", Target: in.Name}
		if env.Check {
			return Changed(effect), nil
		}
		return Changed(effect), env.System.Tasks.StopBurnIn(ctx, in.Name)
	},
})
