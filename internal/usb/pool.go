package usb

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Programs the start runs. Like the agent, it never looks programs up.
const (
	progBtrfs    = "/usr/bin/btrfs"
	progChmod    = "/usr/bin/chmod"
	progCp       = "/usr/bin/cp"
	progDu       = "/usr/bin/du"
	progFind     = "/usr/bin/find"
	progLsattr   = "/usr/bin/lsattr"
	progHostname = "/usr/bin/hostname"
	progMdadm    = "/usr/sbin/mdadm"
	progModprobe = "/usr/sbin/modprobe"
	progMount    = "/usr/bin/mount"
	progUmount   = "/usr/bin/umount"
	progZfs      = "/usr/sbin/zfs"
	progZpool    = "/usr/sbin/zpool"

	progSystemctl = "/usr/bin/systemctl"

	// The units run this one.
	progJournalctl = "/usr/bin/journalctl"
)

// PoolDir is where the data pool is mounted while the server runs, and
// DataDir is its folder with the server's data.
const (
	PoolDir = RunDir + "/pool"
	DataDir = RunDir + "/data"
)

// DataFolder is the name of the folder on a pool with a server's data, and
// zfsData the dataset that takes its place on a ZFS pool.
const (
	DataFolder = ".racksail"
	zfsData    = "/racksail"
)

// asideEnd is what the name of data that was set aside ends in: when that
// was.
const asideEnd = "-20060102-150405"

// IsData reports whether a folder at the top of a pool is called as one with
// a server's data, the one in use or one that was set aside.
func IsData(name string) bool { return named(name, DataFolder) }

// IsDataset is the same for a dataset at the top of a ZFS pool.
func IsDataset(name string) bool { return named(name, strings.TrimPrefix(zfsData, "/")) }

func named(name, data string) bool {
	end, ok := strings.CutPrefix(name, data)
	if !ok || end == "" {
		return ok
	}
	_, err := time.Parse(asideEnd, end)
	return err == nil
}

// dirs are where a pool and its data folder are mounted.
type dirs struct{ pool, data string }

var (
	inUse = dirs{pool: PoolDir, data: DataDir}
	// next are those of a pool the data moves to.
	next = dirs{pool: RunDir + "/next-pool", data: RunDir + "/next-data"}
)

// PoolWait is how long a start waits for the data pool's last disks, some
// of which take their time to spin up, before it uses the pool without
// them.
var PoolWait = 30 * time.Second

// poolTries is how often it waits that long for a pool that can't be used
// without them.
const poolTries = 3

// errMissing says too few of the data pool's disks are there to use it.
var errMissing = errors.New("the data pool isn't there")

// errNoData says the pool is there without the folder of the server's data.
var errNoData = errors.New("the pool has no folder with a server's data")

// run runs a program for as long as it takes: copying a server's data or
// starting a large pool may take a good while.
func run(ctx context.Context, sys *system.Backend, prog string, args ...string) (string, error) {
	out, err := sys.Exec.Run(ctx, system.Command{Path: prog, Args: args, Timeout: 24 * time.Hour})
	return string(out.Stdout), err
}

// openPool brings a pool up, mounts it and reports whether it lacks a disk.
// It waits for every disk of it first. A pool that keeps its data on more
// than one disk is used without the one that didn't come, as it would be on
// a running server.
func openPool(ctx context.Context, sys *system.Backend, p Pool, at dirs, wait time.Duration) (degraded bool, err error) {
	if err := p.Validate(); err != nil {
		return false, err
	}
	if p.Type == PoolZFS {
		return importZFS(ctx, sys, p, wait)
	}
	if err := mkdirAll(ctx, sys.Files, at.pool); err != nil {
		return false, err
	}
	device := path.Join(system.DiskByUUIDDir, p.UUID)
	there := func() bool {
		_, err := sys.Files.Stat(ctx, device)
		return err == nil
	}
	ready := there
	if p.FSType == "btrfs" {
		// The link is there with the first of its disks.
		ready = func() bool {
			if !there() {
				return false
			}
			_, err := run(ctx, sys, progBtrfs, "device", "ready", device)
			return err == nil
		}
	}
	if p.Type == PoolMD && !there() {
		if degraded, err = startArray(ctx, sys, p, wait); err != nil {
			return false, err
		}
	}
	options := append([]string{"noatime"}, p.Options...)
	if !until(ctx, wait, ready) {
		if !there() {
			return false, errMissing
		}
		degraded = true
		if p.Type == PoolBtrfs {
			options = append(options, "degraded")
		}
	}
	if err := mountAlone(ctx, sys, system.Mount{Source: device, Target: at.pool, FSType: p.FSType, Options: options}); err != nil {
		if degraded {
			return false, errors.Join(errMissing, err)
		}
		return false, err
	}
	return degraded, nil
}

// hasData looks for the folder with a server's data on a pool that is
// mounted at pool, and says errNoData when there is none.
func hasData(ctx context.Context, sys *system.Backend, p Pool, pool string) error {
	if p.Type == PoolZFS {
		if _, err := run(ctx, sys, progZfs, "list", "-H", "-o", "name", "--", p.Name+zfsData); err != nil {
			return errNoData
		}
		return nil
	}
	info, err := sys.Files.Stat(ctx, path.Join(pool, DataFolder))
	switch {
	case errors.Is(err, system.ErrNotFound):
		return errNoData
	case err != nil:
		return err
	case !info.IsDir():
		return fmt.Errorf("%s on the pool %s isn't a folder: %w", DataFolder, p.Name, system.ErrInvalid)
	}
	return nil
}

// openData mounts the folder of a pool with the server's data.
func openData(ctx context.Context, sys *system.Backend, p Pool, at dirs) error {
	if err := hasData(ctx, sys, p, at.pool); err != nil {
		return err
	}
	if err := mkdirAll(ctx, sys.Files, at.data); err != nil {
		return err
	}
	if p.Type == PoolZFS {
		return mountAlone(ctx, sys, system.Mount{Source: p.Name + zfsData, Target: at.data, FSType: "zfs"})
	}
	return mountAlone(ctx, sys, bound(path.Join(at.pool, DataFolder), at.data))
}

// makeData makes the folder for a server's data on a pool that has none.
func makeData(ctx context.Context, sys *system.Backend, p Pool, at dirs) error {
	if p.Type == PoolZFS {
		// It is mounted where the start wants it, not where the pool is.
		_, err := run(ctx, sys, progZfs, "create", "-o", "mountpoint=legacy", "-o", "atime=off", "-o", "readonly=off", "--", p.Name+zfsData)
		return err
	}
	return sys.Files.Mkdir(ctx, path.Join(at.pool, DataFolder), 0o700, system.Owner{})
}

// until asks whether something is so until it is, for at most a while.
func until(ctx context.Context, wait time.Duration, so func() bool) bool {
	end := time.Now().Add(wait)
	for {
		if so() {
			return true
		}
		if !time.Now().Before(end) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// startArray starts the data pool's array, under the name the storage module
// has for it, once all of its disks are there or with those that came in
// time. The image has udev leave arrays alone, so no array runs that nobody
// asked for, and none under another name.
func startArray(ctx context.Context, sys *system.Backend, p Pool, wait time.Duration) (degraded bool, err error) {
	var found system.MDArray
	complete := until(ctx, wait, func() bool {
		arrays, err := sys.RAID.Foreign(ctx)
		if err != nil {
			return false
		}
		i := slices.IndexFunc(arrays, func(a system.MDArray) bool { return a.UUID == p.Array })
		if i < 0 {
			return false
		}
		found = arrays[i]
		// A spare isn't one of the array's devices. Started without a disk
		// that is only late, the array would rebuild it onto the spare.
		return len(found.Members) >= max(found.RaidDevices, len(p.Disks))
	})
	if found.UUID == "" {
		return false, errMissing
	}
	if err := sys.RAID.Assemble(ctx, p.Array, p.Name, false); err != nil {
		if !complete {
			return false, errors.Join(errMissing, err)
		}
		return false, err
	}
	running, err := sys.RAID.Arrays(ctx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(running, func(a system.MDArray) bool { return a.UUID == p.Array && a.Degraded }), nil
}

// importZFS brings a ZFS pool in. Nothing of it is mounted yet: its data
// folder is next, and the storage module mounts the rest.
func importZFS(ctx context.Context, sys *system.Backend, p Pool, wait time.Duration) (degraded bool, err error) {
	if _, err := run(ctx, sys, progModprobe, "zfs"); err != nil {
		return false, fmt.Errorf("loading the ZFS module of this image: %w", err)
	}
	state := ""
	until(ctx, wait, func() bool {
		pools, err := sys.ZFS.Importable(ctx)
		if err != nil {
			return false
		}
		state = ""
		if i := slices.IndexFunc(pools, func(z system.ZPool) bool { return z.GUID == p.UUID }); i >= 0 {
			state = pools[i].State
		}
		return state == "ONLINE"
	})
	if state != "ONLINE" && state != "DEGRADED" {
		return false, errMissing
	}
	// The pool isn't written to a cache file, since the start always looks
	// for it.
	if _, err := run(ctx, sys, progZpool, "import", "-N", "-f", "-o", "cachefile=none", "-d", system.DiskByIDDir, "--", p.UUID); err != nil {
		return false, fmt.Errorf("importing the data pool %s: %w", p.Name, err)
	}
	return state == "DEGRADED", nil
}

// bound is a folder that is at another place too.
func bound(from, to string) system.Mount {
	return system.Mount{Source: from, Target: to, FSType: "none", Options: []string{"bind"}}
}

// bind mounts a folder at another place too.
func bind(ctx context.Context, sys *system.Backend, from, to string) error {
	return sys.Mounts.Mount(ctx, bound(from, to))
}

// mountAlone mounts what folders are put in their places from. What is
// mounted inside those places later doesn't show here as well.
func mountAlone(ctx context.Context, sys *system.Backend, m system.Mount) error {
	if err := sys.Mounts.Mount(ctx, m); err != nil {
		return err
	}
	_, err := run(ctx, sys, progMount, "--make-private", m.Target)
	return err
}
