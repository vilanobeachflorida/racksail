package agent

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Operations for the LUKS containers encrypted disks keep their
// filesystems in, as the disks of an Unraid server's encrypted array do.
// Keys come in the operations' input and go to cryptsetup on its standard
// input; the operations are sensitive, so the audit trail leaves them out.

// cryptsetupPackage is the package cryptsetup comes in, which the storage
// module installs the first time a pool's disks are encrypted.
const cryptsetupPackage = "cryptsetup-bin"

// findCrypt finds an open container of the agent's by the link of the
// volume it opened as, by that volume's kernel path, or by the link of the
// filesystem in it.
func findCrypt(ctx context.Context, sys *system.Backend, dev string) ([]system.CryptContainer, error) {
	name, byName := system.CryptName(dev)
	uuid, byUUID := strings.CutPrefix(dev, system.DiskByUUIDDir+"/")
	if !byName && !byUUID && !strings.HasPrefix(dev, "/dev/mapper/racksail-") {
		return nil, nil
	}
	list, err := sys.Crypt.Containers(ctx)
	if err != nil {
		return nil, err
	}
	var out []system.CryptContainer
	for _, c := range list {
		switch {
		case byName && c.Name == name, c.Volume.Path == dev:
			return []system.CryptContainer{c}, nil
		case byUUID && c.Volume.UUID != "" && strings.EqualFold(c.Volume.UUID, uuid) && system.ValidCryptName(c.Name):
			// A filesystem across several volumes, as a Btrfs pool's.
			out = append(out, c)
		}
	}
	return out, nil
}

// checkCryptVolumes holds open volumes to what a data disk is held to:
// none on the system disk, holding the filesystem asked for, and mounted
// nowhere but at target, when one is given. It returns their kernel paths.
func checkCryptVolumes(ctx context.Context, sys *system.Backend, disks []system.Disk, list []system.CryptContainer, m system.Mount, check bool) ([]string, error) {
	mounts, err := sys.Mounts.List(ctx)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, c := range list {
		if d, ok := system.FindDevice(disks, c.Device); ok && d.Disk.System {
			return nil, fmt.Errorf("the encrypted volume %s is on %s, the disk the system runs from: %w", c.Name, d.Disk.Path, system.ErrInvalid)
		}
		if m.FSType != "" && c.Volume.FSType != m.FSType && !(check && c.Volume.FSType == "") {
			return nil, fmt.Errorf("the encrypted volume %s holds %q, not %s: %w", c.Name, c.Volume.FSType, m.FSType, system.ErrInvalid)
		}
		for _, mt := range mounts {
			if mt.Source == c.Volume.Path && mt.Target != m.Target {
				return nil, fmt.Errorf("the encrypted volume %s is mounted at %s: %w", c.Name, mt.Target, system.ErrExists)
			}
		}
		paths = append(paths, c.Volume.Path)
	}
	return paths, nil
}

// cryptVolumeUnused refuses an open volume that holds the system or is
// mounted, as deviceUnused refuses a disk.
func cryptVolumeUnused(ctx context.Context, sys *system.Backend, disks []system.Disk, c system.CryptContainer) error {
	if _, err := checkCryptVolumes(ctx, sys, disks, []system.CryptContainer{c}, system.Mount{}, false); err != nil {
		return err
	}
	if len(c.Volume.MountPoints) > 0 {
		return fmt.Errorf("the encrypted volume %s is mounted at %s: %w", c.Name, c.Volume.MountPoints[0], system.ErrExists)
	}
	if pool, err := zpoolHolding(ctx, sys, disks, c.Volume.Path); err != nil {
		return err
	} else if pool != "" {
		return fmt.Errorf("the encrypted volume %s is in use by the ZFS pool %s: %w", c.Name, pool, system.ErrExists)
	}
	return nil
}

// EncryptedDiskInput opens the LUKS container a pool's disk keeps its
// filesystem in.
type EncryptedDiskInput struct {
	// Device is the disk or partition the container is on.
	Device string `json:"device" doc:"The disk or partition the container is on, by its link under /dev/disk"`
	Name   string `json:"name" doc:"The name it opens as under /dev/mapper, starting with racksail-"`
	// Key is the passphrase's or key file's bytes.
	Key      []byte `json:"key" doc:"The passphrase or key file that opens it"`
	ReadOnly bool   `json:"readOnly,omitempty" doc:"Open it read-only, so nothing in it changes"`
	// Mount and ZPool are what uses the volume, which lets it go first
	// when the container has to open again the other way.
	Mount string `json:"mount,omitempty" doc:"Where the opened volume is mounted, unmounted first when the container opens again the other way"`
	ZPool string `json:"zpool,omitempty" doc:"The ZFS pool on the opened volume, exported first when the container opens again the other way"`
}

// Validate implements Input.
func (in EncryptedDiskInput) Validate() error {
	if err := checkStable(in.Device); err != nil {
		return err
	}
	if !system.ValidCryptName(in.Name) {
		return fmt.Errorf("encrypted volume name %q must start with racksail- and use lowercase letters, digits, ., _ and -", in.Name)
	}
	if in.Mount != "" {
		if err := checkMountPoint(in.Mount); err != nil {
			return err
		}
	}
	if in.ZPool != "" && !system.ValidZPoolName(in.ZPool) {
		return fmt.Errorf("pool name %q", in.ZPool)
	}
	return system.CheckCryptKey(in.Key)
}

// OpenEncryptedDisk opens the LUKS container a pool's disk keeps its
// filesystem in, so the filesystem can be mounted from
// /dev/disk/by-id/dm-name-<name>.
var OpenEncryptedDisk = Register(Def[EncryptedDiskInput, Result]{
	Name:    "OpenEncryptedDisk",
	Summary: "Open an encrypted disk",
	Description: "Opens the LUKS container on a disk or partition with its key, read-only when asked, as /dev/mapper/<name>, installing cryptsetup the " +
		"first time. A container open the other way is closed and opened again, once what uses it let it go. The key is never kept.",
	Sensitive: true,
	Effects: func(in EncryptedDiskInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "open-encrypted", Target: in.Device, Detail: in.Name}}
	},
	Run: func(ctx context.Context, env *Env, in EncryptedDiskInput) (Result, error) {
		effect := system.Effect{Type: system.EffectStorage, Action: "open-encrypted", Target: in.Device, Detail: in.Name}
		if in.ReadOnly {
			effect.Detail += " read-only"
		}
		installed, err := packageInstalled(ctx, env, cryptsetupPackage)
		if err != nil {
			return Result{}, err
		}
		if !installed {
			if env.Check {
				// An earlier step installs it; nothing can be tried before.
				return Changed(effect), nil
			}
			return Result{}, ErrNotFound.New("op", "OpenEncryptedDisk", "reason", cryptsetupPackage+" isn't installed")
		}
		disks, err := env.System.Disks.List(ctx)
		if err != nil {
			return Result{}, err
		}
		dev, ok := system.FindDevice(disks, in.Device)
		if !ok {
			return Result{}, fmt.Errorf("%s isn't a disk or partition of this server: %w", in.Device, system.ErrNotFound)
		}
		if dev.Disk.System {
			return Result{}, fmt.Errorf("%s is on %s, the disk the system runs from: %w", in.Device, dev.Disk.Path, system.ErrInvalid)
		}
		list, err := env.System.Crypt.Containers(ctx)
		if err != nil {
			return Result{}, err
		}
		reopen := false
		for _, c := range list {
			switch {
			case c.Name == in.Name && c.Device != dev.Path():
				return Result{}, ErrConflict.New("op", "OpenEncryptedDisk", "reason", in.Name+" is open on "+c.Device)
			case c.Name == in.Name && c.ReadOnly == in.ReadOnly:
				return Unchanged(), nil
			case c.Name == in.Name:
				reopen = true
			case c.Device == dev.Path():
				return Result{}, ErrConflict.New("op", "OpenEncryptedDisk", "reason", in.Device+" is open as "+c.Name)
			}
		}
		if dev.FSType() != system.FSTypeLUKS {
			return Result{}, ErrConflict.New("op", "OpenEncryptedDisk", "reason", in.Device+" doesn't hold a LUKS container")
		}
		// The key is tried first, which changes nothing, so a preview says
		// when it is wrong.
		if ok, err := env.System.Crypt.Opens(ctx, in.Device, in.Key); err != nil {
			return Result{}, err
		} else if !ok {
			return Result{}, ErrConflict.New("op", "OpenEncryptedDisk", "reason", "the key doesn't open the container on "+in.Device)
		}
		if env.Check {
			return Changed(effect), nil
		}
		if reopen {
			if err := letGo(ctx, env, in); err != nil {
				return Result{}, err
			}
			if err := env.System.Crypt.Close(ctx, in.Name); err != nil {
				return Result{}, err
			}
		}
		return Changed(effect), env.System.Crypt.Open(ctx, in.Device, in.Name, in.Key, in.ReadOnly)
	},
})

// letGo has what uses an open volume let it go: its ZFS pool exported and
// its mount stopped, which the steps after the volume opens again bring
// back.
func letGo(ctx context.Context, env *Env, in EncryptedDiskInput) error {
	if in.ZPool != "" {
		pools, err := importedPools(ctx, env)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(pools, func(p system.ZPool) bool { return p.Name == in.ZPool }) {
			if err := env.System.ZFS.Export(ctx, in.ZPool); err != nil {
				return err
			}
		}
	}
	if in.Mount == "" {
		return nil
	}
	unit := system.UnitNameForPath(in.Mount) + ".mount"
	if st, err := env.System.Units.Status(ctx, unit); err != nil {
		return err
	} else if st.Active() {
		if err := env.System.Units.Stop(ctx, unit); err != nil {
			return err
		}
	}
	mounts, err := env.System.Mounts.List(ctx)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(mounts, func(m system.Mount) bool { return m.Target == in.Mount }) {
		return env.System.Mounts.Unmount(ctx, in.Mount)
	}
	return nil
}

// CryptNameInput names an open container.
type CryptNameInput struct {
	Name string `json:"name" doc:"The name it is open as under /dev/mapper"`
}

// Validate implements Input.
func (in CryptNameInput) Validate() error {
	if !system.ValidCryptName(in.Name) {
		return fmt.Errorf("encrypted volume name %q", in.Name)
	}
	return nil
}

// CloseEncryptedDisk closes the LUKS container of a disk a pool no longer
// uses.
var CloseEncryptedDisk = Register(Def[CryptNameInput, Result]{
	Name:        "CloseEncryptedDisk",
	Summary:     "Close an encrypted disk",
	Description: "Closes an open LUKS container once nothing uses the volume it opened as. What is in it stays, encrypted.",
	Effects: func(in CryptNameInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "close-encrypted", Target: in.Name}}
	},
	Run: func(ctx context.Context, env *Env, in CryptNameInput) (Result, error) {
		installed, err := packageInstalled(ctx, env, cryptsetupPackage)
		if err != nil || !installed {
			return Unchanged(), err
		}
		list, err := env.System.Crypt.Containers(ctx)
		if err != nil {
			return Result{}, err
		}
		if !slices.ContainsFunc(list, func(c system.CryptContainer) bool { return c.Name == in.Name }) {
			return Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "close-encrypted", Target: in.Name}
		if env.Check {
			return Changed(effect), nil
		}
		return Changed(effect), env.System.Crypt.Close(ctx, in.Name)
	},
})

// EncryptDiskInput makes a LUKS container on a disk.
type EncryptDiskInput struct {
	Device string `json:"device" doc:"The disk or partition, by its link under /dev/disk"`
	Key    []byte `json:"key" doc:"The passphrase or key file that opens the container"`
}

// Validate implements Input.
func (in EncryptDiskInput) Validate() error {
	if err := checkStable(in.Device); err != nil {
		return err
	}
	return system.CheckCryptKey(in.Key)
}

// EnsureEncrypted makes a LUKS container on a disk nothing uses, unless it
// holds one the key opens already, so a disk joining an encrypted pool
// keeps what it is given encrypted too.
var EnsureEncrypted = Register(Def[EncryptDiskInput, Result]{
	Name:    "EnsureEncrypted",
	Summary: "Encrypt a disk",
	Description: "Wipes a disk or partition nothing uses and makes a LUKS2 container on it that the key opens, installing cryptsetup the first time. " +
		"A device whose container the key opens already is left as it is; one the key doesn't open is refused.",
	Sensitive: true,
	Effects: func(in EncryptDiskInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "encrypt", Target: in.Device, Destructive: true}}
	},
	Run: func(ctx context.Context, env *Env, in EncryptDiskInput) (Result, error) {
		effect := system.Effect{Type: system.EffectStorage, Action: "encrypt", Target: in.Device, Destructive: true}
		disks, err := env.System.Disks.List(ctx)
		if err != nil {
			return Result{}, err
		}
		dev, ok := system.FindDevice(disks, in.Device)
		if !ok {
			return Result{}, fmt.Errorf("%s isn't a disk or partition of this server: %w", in.Device, system.ErrNotFound)
		}
		installed, err := packageInstalled(ctx, env, cryptsetupPackage)
		if err != nil {
			return Result{}, err
		}
		if dev.FSType() == system.FSTypeLUKS && installed {
			if ok, err := env.System.Crypt.Opens(ctx, in.Device, in.Key); err != nil {
				return Result{}, err
			} else if ok {
				return Unchanged(), nil
			}
			return Result{}, ErrConflict.New("op", "EnsureEncrypted", "reason", in.Device+" holds a LUKS container the key doesn't open")
		}
		if err := deviceUnused(ctx, env.System, in.Device); err != nil {
			return Result{}, err
		}
		pkg, err := ensurePackage(ctx, env, cryptsetupPackage)
		if err != nil {
			return Result{}, err
		}
		if env.Check {
			return Changed(append(pkg, effect)...), nil
		}
		if err := env.System.Disks.Wipe(ctx, in.Device); err != nil {
			return Result{}, err
		}
		return Changed(append(pkg, effect)...), env.System.Crypt.Format(ctx, in.Device, in.Key)
	},
})
