package usb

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

// Programs the start runs. Like the agent, it never looks programs up.
const (
	progBtrfs    = "/usr/bin/btrfs"
	progCp       = "/usr/bin/cp"
	progFind     = "/usr/bin/find"
	progHostname = "/usr/bin/hostname"
	progMdadm    = "/usr/sbin/mdadm"
	progModprobe = "/usr/sbin/modprobe"
	progMount    = "/usr/bin/mount"
	progZfs      = "/usr/sbin/zfs"
	progZpool    = "/usr/sbin/zpool"

	// The units run this one.
	progJournalctl = "/usr/bin/journalctl"
)

// PoolDir is where the data pool is mounted while the server runs, and
// dataDir its folder with the server's data.
const (
	PoolDir = RunDir + "/pool"
	dataDir = RunDir + "/data"
)

// dataFolder is the folder's name on a pool, and zfsData the dataset that
// takes its place on a ZFS pool.
const (
	dataFolder = ".racksail"
	zfsData    = "/racksail"
)

// dirs are where a pool and its data folder are mounted.
type dirs struct{ pool, data string }

var (
	inUse = dirs{pool: PoolDir, data: dataDir}
	// next are those of a pool the data moves to.
	next = dirs{pool: RunDir + "/next-pool", data: RunDir + "/next-data"}
)

// PoolWait is how long a start waits for the data pool's disks, some of
// which take their time to spin up.
var PoolWait = 30 * time.Second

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
	options := append([]string{"noatime"}, p.Options...)
	if !until(ctx, wait, ready) {
		degraded = true
		if p.Type == PoolMD {
			if err := assembleDegraded(ctx, sys, p); err != nil {
				return false, err
			}
		}
		if !there() {
			return false, errMissing
		}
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

// openData mounts the folder of a pool with the server's data.
func openData(ctx context.Context, sys *system.Backend, p Pool, at dirs) error {
	if err := mkdirAll(ctx, sys.Files, at.data); err != nil {
		return err
	}
	if p.Type == PoolZFS {
		if _, err := run(ctx, sys, progZfs, "list", "-H", "-o", "name", "--", p.Name+zfsData); err != nil {
			return errNoData
		}
		return mountAlone(ctx, sys, system.Mount{Source: p.Name + zfsData, Target: at.data, FSType: "zfs"})
	}
	data := path.Join(at.pool, dataFolder)
	if info, err := sys.Files.Stat(ctx, data); errors.Is(err, system.ErrNotFound) {
		return errNoData
	} else if err != nil {
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("%s on the pool %s isn't a folder: %w", dataFolder, p.Name, system.ErrInvalid)
	}
	return mountAlone(ctx, sys, bound(data, at.data))
}

// makeData makes the folder for a server's data on a pool that has none.
func makeData(ctx context.Context, sys *system.Backend, p Pool, at dirs) error {
	if p.Type == PoolZFS {
		// It is mounted where the start wants it, not where the pool is.
		_, err := run(ctx, sys, progZfs, "create", "-o", "mountpoint=legacy", "-o", "atime=off", "-o", "readonly=off", "--", p.Name+zfsData)
		return err
	}
	return sys.Files.Mkdir(ctx, path.Join(at.pool, dataFolder), 0o700, system.Owner{})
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

// inactiveArray matches an array in /proc/mdstat that waits for more of its
// disks, with the disks it has.
var inactiveArray = lazyregexp.New(`(?m)^(md[0-9]+) : inactive (.*)$`)

// assembleDegraded starts an array without the disks that didn't come. udev
// has put those that did in an array that waits for the rest, which has to
// let go of them first.
func assembleDegraded(ctx context.Context, sys *system.Backend, p Pool) error {
	found, err := sys.RAID.Foreign(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(found, func(a system.MDArray) bool { return a.UUID == p.Array })
	if i < 0 {
		return errMissing
	}
	stat, err := sys.Files.ReadFile(ctx, "/proc/mdstat", 1<<20)
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return err
	}
	for _, m := range inactiveArray.FindAllStringSubmatch(string(stat), -1) {
		holds := slices.ContainsFunc(strings.Fields(m[2]), func(f string) bool {
			name, _, _ := strings.Cut(f, "[")
			return slices.ContainsFunc(found[i].Members, func(d system.MDMember) bool { return d.Device == "/dev/"+name })
		})
		if !holds {
			continue
		}
		if _, err := run(ctx, sys, progMdadm, "--stop", "/dev/"+m[1]); err != nil {
			return err
		}
	}
	return sys.RAID.Assemble(ctx, p.Array, p.Name, false)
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
