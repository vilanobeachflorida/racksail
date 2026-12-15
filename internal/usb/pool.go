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
)

// Where the data pool is while the server runs: the pool itself, and the
// folder on it with the server's data.
const (
	poolDir = RunDir + "/pool"
	dataDir = RunDir + "/data"
	// dataFolder is the folder's name on a pool, and zfsData the dataset
	// that takes its place on a ZFS pool.
	dataFolder = ".racksail"
	zfsData    = "/racksail"
)

// PoolWait is how long a start waits for the data pool's disks, some of
// which take their time to spin up.
const PoolWait = 30 * time.Second

// errMissing says too few of the data pool's disks are there to use it.
var errMissing = errors.New("the data pool isn't there")

// run runs a program for as long as it takes: copying a server's data or
// starting a large pool may take a good while.
func run(ctx context.Context, sys *system.Backend, prog string, args ...string) (string, error) {
	out, err := sys.Exec.Run(ctx, system.Command{Path: prog, Args: args, Timeout: 24 * time.Hour})
	return string(out.Stdout), err
}

// openPool brings the data pool up and mounts it, with its data folder, and
// reports whether it lacks a disk. It waits for every disk of it first. A
// pool that keeps its data on more than one disk is used without the one
// that didn't come, as it would be on a running server.
func openPool(ctx context.Context, sys *system.Backend, p Pool, wait time.Duration) (degraded bool, err error) {
	if err := p.Validate(); err != nil {
		return false, err
	}
	for _, dir := range []string{poolDir, dataDir} {
		if err := mkdirAll(ctx, sys.Files, dir); err != nil {
			return false, err
		}
	}
	if p.Type == PoolZFS {
		if degraded, err = importZFS(ctx, sys, p, wait); err != nil {
			return false, err
		}
		err = sys.Mounts.Mount(ctx, system.Mount{Source: p.Name + zfsData, Target: dataDir, FSType: "zfs"})
		return degraded, err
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
	if err := sys.Mounts.Mount(ctx, system.Mount{Source: device, Target: poolDir, FSType: p.FSType, Options: options}); err != nil {
		if degraded {
			return false, errors.Join(errMissing, err)
		}
		return false, err
	}
	data := path.Join(poolDir, dataFolder)
	if err := sys.Files.Mkdir(ctx, data, 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		return false, err
	}
	return degraded, bind(ctx, sys, data, dataDir)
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

// importZFS brings a ZFS pool in and mounts the datasets people use, at
// the places the storage module gave them.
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
	// The server's data is mounted before anything else of the pool is,
	// and the pool isn't written to a cache file, since the start always
	// looks for it.
	if _, err := run(ctx, sys, progZpool, "import", "-N", "-f", "-o", "cachefile=none", "-d", system.DiskByIDDir, "--", p.UUID); err != nil {
		return false, fmt.Errorf("importing the data pool %s: %w", p.Name, err)
	}
	if _, err := run(ctx, sys, progZfs, "mount", "-a"); err != nil {
		return false, fmt.Errorf("mounting the data pool %s: %w", p.Name, err)
	}
	return state == "DEGRADED", nil
}

// bind mounts a folder at another place too.
func bind(ctx context.Context, sys *system.Backend, from, to string) error {
	return sys.Mounts.Mount(ctx, system.Mount{Source: from, Target: to, FSType: "none", Options: []string{"bind"}})
}
