package storage

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// unraidKey is the passphrase the old server's array was encrypted with.
var unraidKey = []byte("old server passphrase")

// putFiles puts the old server's files where the pool's disks are mounted,
// as the simulator keeps files by their path.
func putFiles(t *testing.T, e *modulestest.Env, files map[string]string) {
	t.Helper()
	ctx := context.Background()
	b := e.Machine.Backend()
	for name, data := range files {
		parts := strings.Split(strings.TrimPrefix(path.Dir(name), "/"), "/")
		for i := range parts {
			dir := "/" + strings.Join(parts[:i+1], "/")
			if err := b.Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
				t.Fatal(err)
			}
		}
		if err := b.Files.WriteFile(ctx, name, []byte(data), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
}

func adopt(t *testing.T, e *modulestest.Env, item capabilities.PoolItem, key []byte) (capabilities.AdoptPlan, error) {
	t.Helper()
	alloc, err := capabilities.Storage.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	owner := capabilities.Owner{ID: store.NewID("mig"), Kind: "migration.migration", Scope: store.ServerScope()}
	return alloc.Adopt(context.Background(), e.Store, capabilities.AdoptRequest{Owner: owner, Pool: item, Keep: true, Key: key})
}

func containers(t *testing.T, e *modulestest.Env) []system.CryptContainer {
	t.Helper()
	list, err := e.Machine.Backend().Crypt.Containers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func TestAdoptEncryptedUnraidArray(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	unraidDisks(t, e)
	for _, part := range []string{"/dev/sdd1", "/dev/sde1"} {
		if err := e.Machine.EncryptDevice(part, unraidKey); err != nil {
			t.Fatal(err)
		}
	}
	putFiles(t, e, map[string]string{
		"/mnt/racksail/array.disk1/movies/film1.mkv": "frames",
		"/mnt/racksail/array.disk2/movies/film2.mkv": "frames",
	})
	item := unraidPool()
	item.Encrypted = true
	if _, err := adopt(t, e, item, nil); err == nil || !strings.Contains(err.Error(), "key") {
		t.Fatalf("took in an encrypted array without its key: %v", err)
	}
	// With a wrong key nothing opens, and the pool waits, read-only, for
	// the right one.
	plan, err := adopt(t, e, item, []byte("not the passphrase"))
	if err != nil {
		t.Fatal(err)
	}
	cs, err := e.Submit(t, changeset.Request{Title: "Take the array in", Changes: plan.Changes})
	if err != nil || cs.State != changeset.StateFailed || !strings.Contains(cs.Error, "key doesn't open") {
		t.Fatalf("a wrong key: %+v %v", cs, err)
	}
	if list := containers(t, e); len(list) != 0 {
		t.Fatalf("a wrong key opened %+v", list)
	}
	pool := plan.Pool.ID
	p := getPool(t, e, pool)
	key := func(k []byte) changeset.Change {
		return changeset.Change{Op: changeset.OpUpdate, Kind: Pool.Name(), ID: pool, Spec: jsonOf(t, p.Spec),
			Secrets: map[string]string{"encryptionKey": base64.StdEncoding.EncodeToString(k)}}
	}
	if cs, err := e.Submit(t, changeset.Request{Title: "Key", Changes: []changeset.Change{key([]byte("wrong again"))}}); err != nil || cs.State != changeset.StateFailed {
		t.Fatalf("another wrong key: %+v %v", cs, err)
	}
	p = getPool(t, e, pool)
	e.MustApply(t, changeset.Request{Title: "Key", Changes: []changeset.Change{key(unraidKey)}})
	p = getPool(t, e, pool)
	// The pool keeps a reference to its key, never the key.
	spec := string(jsonOf(t, p.Spec))
	if p.Spec.EncryptionKey == "" || strings.Contains(spec, base64.StdEncoding.EncodeToString(unraidKey)) || strings.Contains(spec, string(unraidKey)) {
		t.Fatalf("the pool's settings: %s", spec)
	}
	for _, d := range p.Spec.Disks {
		if !d.Encrypted {
			t.Fatalf("disk %s isn't encrypted: %+v", d.Serial, p.Spec.Disks)
		}
	}
	// The data disks' containers are open read-only, and nothing writes to
	// them; the parity disk stays as it came.
	if list := containers(t, e); len(list) != 2 || !list[0].ReadOnly || !list[1].ReadOnly {
		t.Fatalf("containers = %+v", list)
	}
	b := e.Machine.Backend()
	ctx := context.Background()
	if _, ok := mounted(t, e.Machine, "/mnt/racksail/array"); !ok {
		t.Fatal("the union isn't mounted")
	}
	if _, err := b.Files.Stat(ctx, "/mnt/racksail/array.disk2/movies/film2.mkv"); err != nil {
		t.Fatalf("the second disk: %v", err)
	}
	if err := b.Files.WriteFile(ctx, "/mnt/racksail/array.disk1/new", nil, 0o644, system.Owner{}); err == nil {
		t.Fatal("wrote to an encrypted disk taken in read-only")
	}
	if p.Status.Health != HealthHealthy || !slices.Contains(p.Status.Problems, "read_only") {
		t.Fatalf("status: %+v", p.Status)
	}
	if !installed(t, e.Machine, "cryptsetup-bin") {
		t.Error("cryptsetup wasn't installed")
	}
	// Writable, the containers open read-write and the parity disk is
	// encrypted with the same key before parity is built on it.
	e.MustApply(t, changeset.Request{Title: "Writable", Changes: []changeset.Change{action(pool, Pool.Name(), "make_writable", ConfirmInput{Confirm: "array"})}})
	resync(t, e, pool)
	p = getPool(t, e, pool)
	if p.Spec.ReadOnly || !p.Status.ParityBuilt || p.Status.Health != HealthHealthy {
		t.Fatalf("after making it writable: %+v", p.Status)
	}
	list := containers(t, e)
	if len(list) != 3 || slices.ContainsFunc(list, func(c system.CryptContainer) bool { return c.ReadOnly }) {
		t.Fatalf("containers once writable = %+v", list)
	}
	if ok, err := b.Crypt.Opens(ctx, "/dev/disk/by-id/ata-SIM_HDD_U0003", unraidKey); err != nil || !ok {
		t.Fatalf("the parity disk isn't encrypted with the pool's key: %v %v", ok, err)
	}
	if err := b.Files.WriteFile(ctx, "/mnt/racksail/array.disk1/new", nil, 0o644, system.Owner{}); err != nil {
		t.Fatalf("the writable pool refuses writes: %v", err)
	}
	// After a restart the containers open again with the pool's key.
	e.Machine.Reboot()
	resync(t, e, pool)
	if list := containers(t, e); len(list) != 3 {
		t.Fatalf("containers after the restart = %+v", list)
	}
	if _, ok := mounted(t, e.Machine, "/mnt/racksail/array.disk1"); !ok {
		t.Fatal("the first disk isn't mounted after the restart")
	}
	if p := getPool(t, e, pool); p.Status.Health != HealthHealthy {
		t.Fatalf("after the restart: %+v", p.Status)
	}
	// A data disk that fails is replaced by one encrypted with the same key.
	addDisks(t, e.Machine, hdd("sdg", "U0004", 8))
	if err := e.Machine.RemoveDisk("sde"); err != nil {
		t.Fatal(err)
	}
	resync(t, e, pool)
	if job := replaceDisk(t, e, pool, "U0002", "U0004"); job.State != jobs.StateSucceeded {
		t.Fatalf("the replacement job: %+v", job)
	}
	resync(t, e, pool)
	p = getPool(t, e, pool)
	i := slices.IndexFunc(p.Spec.Disks, func(d PoolDisk) bool { return d.Serial == "U0004" })
	if i < 0 || !p.Spec.Disks[i].Encrypted || p.Spec.Disks[i].Slot != "disk2" || p.Status.Health != HealthHealthy {
		t.Fatalf("after the replacement: %+v %+v", p.Spec.Disks, p.Status)
	}
	if ok, _ := b.Crypt.Opens(ctx, "/dev/disk/by-id/ata-SIM_HDD_U0004", unraidKey); !ok {
		t.Fatal("the new disk isn't encrypted with the pool's key")
	}
	// Deleted, the pool closes its containers; the disks keep what is in
	// them.
	e.MustApply(t, changeset.Request{Title: "Delete", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Pool.Name(), ID: pool}}})
	if list := containers(t, e); len(list) != 0 {
		t.Fatalf("containers after the pool went = %+v", list)
	}
}

// allowZFSHere has an admin allow ZFS and sets it up on the server, as
// the first ZFS pool's plan and the server's console would.
func allowZFSHere(t *testing.T, e *modulestest.Env) {
	t.Helper()
	ctx := context.Background()
	id, _ := e.Manager.Resource("storage")
	mod, err := modules.Kind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	spec := mod.Spec
	spec.OptIn = append(spec.OptIn, "zfs")
	e.MustApply(t, changeset.Request{Title: "Allow ZFS", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: modules.Kind.Name(), ID: id, Spec: jsonOf(t, spec)}}})
	setUpZFS(t, e)
	if err := e.Machine.Backend().ZFS.EnrollKey(ctx, "one-time password"); err != nil {
		t.Fatal(err)
	}
	e.Machine.Reboot()
}

// setUpZFS installs ZFS on a server that was installed to a disk, as the
// steps the first ZFS pool's plan starts with do.
func setUpZFS(t *testing.T, e *modulestest.Env) {
	t.Helper()
	steps := []agent.Step{
		agent.EnsureZFSSource.Step(agent.Empty{}),
		agent.InstallKernelHeaders.Step(agent.Empty{}),
		agent.InstallPackages.Step(agent.InstallPackagesInput{Packages: []system.PackageRequest{{Name: "zfs-dkms"}, {Name: "zfsutils-linux"}}}),
	}
	if _, err := agent.Execute(context.Background(), e.Agent, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestAdoptUnraidDiskFormattedWithZFS(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	unraidDisks(t, e)
	item := unraidPool()
	item.Disks[1].FileSystem = "zfs"
	if _, err := adopt(t, e, item, nil); err == nil || !strings.Contains(err.Error(), "ZFS") {
		t.Fatalf("took in a ZFS disk before ZFS was allowed: %v", err)
	}
	allowZFSHere(t, e)
	// Unraid made disk1 a ZFS pool of its own, called after its slot.
	ctx := context.Background()
	b := e.Machine.Backend()
	if err := b.Disks.Wipe(ctx, "/dev/sdd1"); err != nil {
		t.Fatal(err)
	}
	if err := b.ZFS.Create(ctx, system.ZPoolCreate{Name: "disk1", Mountpoint: "/mnt/racksail/disk1", Vdevs: []system.ZVdevSpec{{Type: "disk", Devices: []string{"/dev/disk/by-id/ata-SIM_HDD_U0001-part1"}}}}); err != nil {
		t.Fatal(err)
	}
	if err := b.ZFS.Export(ctx, "disk1"); err != nil {
		t.Fatal(err)
	}
	putFiles(t, e, map[string]string{
		"/mnt/racksail/array.disk1/photos/a.jpg": "pixels",
		"/mnt/racksail/array.disk2/movies/b.mkv": "frames",
	})
	plan, err := adopt(t, e, item, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Take the array in", Changes: plan.Changes})
	pool := plan.Pool.ID
	resync(t, e, pool)
	p := getPool(t, e, pool)
	if p.Status.Health != HealthHealthy || deviceStates(p)["U0001"] != "online" {
		t.Fatalf("the pool: %+v", p.Status)
	}
	mt, ok := mounted(t, e.Machine, "/mnt/racksail/array.disk1")
	if !ok || mt.FSType != "zfs" || !slices.Contains(mt.Options, "ro") {
		t.Fatalf("the ZFS disk's mount: %+v", mt)
	}
	if u, ok := mounted(t, e.Machine, "/mnt/racksail/array"); !ok || !strings.Contains(u.Source, "/mnt/racksail/array.disk1") {
		t.Fatalf("the union: %+v", u)
	}
	// Writable, the disk's pool is imported read-write in the same place.
	e.MustApply(t, changeset.Request{Title: "Writable", Changes: []changeset.Change{action(pool, Pool.Name(), "make_writable", ConfirmInput{Confirm: "array"})}})
	resync(t, e, pool)
	if mt, ok := mounted(t, e.Machine, "/mnt/racksail/array.disk1"); !ok || slices.Contains(mt.Options, "ro") {
		t.Fatalf("the ZFS disk once writable: %+v", mt)
	}
	if p := getPool(t, e, pool); p.Status.Health != HealthHealthy || !p.Status.ParityBuilt {
		t.Fatalf("once writable: %+v", p.Status)
	}
	// Deleted, the pool exports the disk's ZFS pool.
	e.MustApply(t, changeset.Request{Title: "Delete", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Pool.Name(), ID: pool}}})
	if pools, err := b.ZFS.Pools(ctx); err != nil || len(pools) != 0 {
		t.Fatalf("ZFS pools after the pool went: %+v %v", pools, err)
	}
}

func TestAdoptEncryptedUnraidPool(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	ctx := context.Background()
	b := e.Machine.Backend()
	// Unraid's cache pool: Btrfs in RAID 1 across two SSDs, each encrypted
	// on its first partition.
	ssd := func(name, serial string) system.Disk {
		return system.Disk{Name: name, Model: "SIM SSD", Serial: serial, SizeBytes: 1e12, Transport: "sata",
			Partitions: []system.Partition{{Number: 1, SizeBytes: 1e12 - 32768}}}
	}
	addDisks(t, e.Machine, ssd("sdd", "C0001"), ssd("sde", "C0002"))
	if err := b.Disks.Format(ctx, system.FormatSpec{Type: "btrfs", Devices: []string{"/dev/sdd1", "/dev/sde1"}, Label: "cache", Profiles: system.BtrfsProfiles{Data: "raid1", Metadata: "raid1"}}); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"/dev/sdd1", "/dev/sde1"} {
		if err := e.Machine.EncryptDevice(part, unraidKey); err != nil {
			t.Fatal(err)
		}
	}
	item := capabilities.PoolItem{Name: "cache", Type: "btrfs", Encrypted: true, Disks: []capabilities.PoolDisk{
		{Slot: "cache", Role: "data", Serial: "C0001", SizeBytes: 1e12},
		{Slot: "cache2", Role: "data", Serial: "C0002", SizeBytes: 1e12},
	}}
	plan, err := adopt(t, e, item, unraidKey)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Take the cache in", Changes: plan.Changes})
	pool := plan.Pool.ID
	resync(t, e, pool)
	p := getPool(t, e, pool)
	if p.Status.Health != HealthHealthy || p.Status.Redundancy != 1 || p.Status.FSUUID == "" || deviceStates(p)["C0002"] != "online" {
		t.Fatalf("the pool: %+v", p.Status)
	}
	mt, ok := mounted(t, e.Machine, "/mnt/racksail/cache")
	if !ok || !slices.Contains(mt.Options, "ro") || !strings.HasPrefix(mt.Source, "/dev/mapper/racksail-cache-") {
		t.Fatalf("the pool's mount: %+v", mt)
	}
	e.MustApply(t, changeset.Request{Title: "Writable", Changes: []changeset.Change{action(pool, Pool.Name(), "make_writable", ConfirmInput{Confirm: "cache"})}})
	resync(t, e, pool)
	if mt, ok := mounted(t, e.Machine, "/mnt/racksail/cache"); !ok || slices.Contains(mt.Options, "ro") {
		t.Fatalf("the pool once writable: %+v", mt)
	}
	if list := containers(t, e); len(list) != 2 || list[0].ReadOnly || list[1].ReadOnly {
		t.Fatalf("containers once writable = %+v", list)
	}
	if err := b.Files.WriteFile(ctx, "/mnt/racksail/cache/new", []byte("x"), 0o644, system.Owner{}); err != nil {
		t.Fatalf("the writable pool refuses writes: %v", err)
	}
	// After a restart, it opens and mounts again.
	e.Machine.Reboot()
	resync(t, e, pool)
	if _, ok := mounted(t, e.Machine, "/mnt/racksail/cache"); !ok {
		t.Fatal("the pool isn't mounted after the restart")
	}
}

// A server that runs from a USB stick keeps its own data on a pool from the
// start, perhaps on the old server's cache pool. A migration then uses that
// pool as it is, whatever it was called here, and leaves it behind.
func TestAdoptPoolTakenInBefore(t *testing.T) {
	for name, tt := range map[string]struct {
		fs   string
		made PoolSpec
		want map[string]string
	}{
		"btrfs": {
			fs:   "btrfs",
			made: PoolSpec{Name: "main", Type: TypeBtrfs, Layout: "raid1", ReadOnly: true, Import: &PoolImport{Source: "btrfs"}, Disks: []PoolDisk{{Serial: "C0002", Partition: 1}, {Serial: "C0001", Partition: 1}}},
			want: map[string]string{"cache": "/mnt/racksail/main"},
		},
		"xfs": {
			fs:   "xfs",
			made: PoolSpec{Name: "main", Type: TypeParity, ReadOnly: true, Import: &PoolImport{Source: "disks"}, Disks: []PoolDisk{{Serial: "C0001", Partition: 1, FileSystem: "xfs"}}},
			want: map[string]string{"nvme": "/mnt/racksail/main.disk1"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, modulestest.Options{Machine: fastMachine()})
			ctx := context.Background()
			item := capabilities.PoolItem{Name: "cache", Type: tt.fs}
			if tt.fs == "xfs" {
				item.Name = "nvme"
			}
			for i, d := range tt.made.Disks {
				disk := system.Disk{Name: "sd" + string(rune('d'+i)), Model: "SIM SSD", Serial: d.Serial, SizeBytes: 1e12, Transport: "sata",
					Partitions: []system.Partition{{Number: 1, SizeBytes: 1e12 - 32768, FSType: tt.fs, UUID: "uuid-" + d.Serial}}}
				addDisks(t, e.Machine, disk)
				slot := item.Name
				if i > 0 {
					slot += "2"
				}
				item.Disks = append(item.Disks, capabilities.PoolDisk{Slot: slot, Role: "data", Serial: d.Serial, SizeBytes: 1e12})
			}
			if tt.fs == "btrfs" {
				if err := e.Machine.Backend().Disks.Format(ctx, system.FormatSpec{Type: "btrfs", Devices: []string{"/dev/sdd1", "/dev/sde1"}, Label: "cache", Profiles: system.BtrfsProfiles{Data: "raid1", Metadata: "raid1"}}); err != nil {
					t.Fatal(err)
				}
			}
			create := createPool(t, tt.made)
			e.MustApply(t, changeset.Request{Title: "Take the cache in", Changes: []changeset.Change{create}})

			plan, err := adopt(t, e, item, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Changes) != 0 || plan.Pool.ID != create.ID || plan.Pool.Name != "main" || !plan.Pool.ReadOnly || !maps.Equal(plan.Mounts, tt.want) {
				t.Errorf("the pool that is here already came back as %+v", plan)
			}
			// What is found on its disk is the pool's.
			if at, ok := plan.Pool.Holds(plan.Mounts[item.Name] + "/appdata"); !ok || at != "/mnt/racksail/main/appdata" {
				t.Errorf("the pool has what is on it at %q, %v", at, ok)
			}

			// To copy from it, it stays the server's too.
			alloc, err := capabilities.Storage.Get(e.Capabilities)
			if err != nil {
				t.Fatal(err)
			}
			owner := capabilities.Owner{ID: store.NewID("mig"), Kind: "migration.migration", Scope: store.ServerScope()}
			plan, err = alloc.Adopt(ctx, e.Store, capabilities.AdoptRequest{Owner: owner, Pool: item})
			if err != nil || len(plan.Changes) != 0 || plan.Pool.ID != "" || !maps.Equal(plan.Mounts, tt.want) {
				t.Errorf("copying from it would take %+v: %v", plan, err)
			}
			if changes, err := alloc.Release(ctx, e.Store, owner.ID, false); err != nil || len(changes) != 0 {
				t.Errorf("the migration lets go of %+v: %v", changes, err)
			}
		})
	}
}

// Disks that hold something else by now aren't the old server's pool.
func TestAdoptRefusesDisksOfANewPool(t *testing.T) {
	e := newEnv(t, modulestest.Options{})
	e.MustApply(t, changeset.Request{Title: "Pool", Changes: []changeset.Change{createPool(t, PoolSpec{Name: "cache", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "H0001"}}})}})
	item := capabilities.PoolItem{Name: "cache", Type: "btrfs", Disks: []capabilities.PoolDisk{{Slot: "cache", Role: "data", Serial: "H0001", SizeBytes: 1e12}}}
	if plan, err := adopt(t, e, item, nil); !errors.Is(err, ErrDiskInPool) {
		t.Errorf("a pool made anew was taken for the old server's: %+v, %v", plan, err)
	}
}

// Someone who took the old server's cache disk in by hand may have called
// the pool what the old array is called.
func TestAdoptBesideAPoolOfTheSameName(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	unraidDisks(t, e)
	e.MustApply(t, changeset.Request{Title: "Pools", Changes: []changeset.Change{
		createPool(t, PoolSpec{Name: "array", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "H0001"}}}),
		createPool(t, PoolSpec{Name: "array2", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "H0002"}}}),
	}})
	plan, err := adopt(t, e, unraidPool(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Pool.Name != "array3" || plan.Mounts["array"] != "/mnt/racksail/array3" || plan.Mounts["disk1"] != "/mnt/racksail/array3.disk1" {
		t.Errorf("the array came in as %q, mounted at %v", plan.Pool.Name, plan.Mounts)
	}
	e.MustApply(t, changeset.Request{Title: "Take the array in", Changes: plan.Changes})
	if _, ok := mounted(t, e.Machine, "/mnt/racksail/array3"); !ok {
		t.Error("the array isn't mounted under its new name")
	}
	// ZFS knows a pool by its name, so it can't have another.
	zfs := capabilities.PoolItem{Name: "array", Type: "zfs", Disks: []capabilities.PoolDisk{{Slot: "array", Role: "data", Serial: "Z0001", SizeBytes: 1e12}}}
	if plan, err := adopt(t, e, zfs, nil); err == nil {
		t.Errorf("a ZFS pool was renamed: %+v", plan)
	}
}

func TestTakenInDisksKeepWhatTheyHold(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	unraidDisks(t, e)
	plan, err := adopt(t, e, unraidPool(), nil)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Take the array in", Changes: plan.Changes})
	p := getPool(t, e, plan.Pool.ID)
	// A disk said to hold no filesystem of its own would be formatted.
	for _, change := range []func(d *PoolDisk){
		func(d *PoolDisk) { d.FileSystem = "" },
		func(d *PoolDisk) { d.Encrypted = true },
		func(d *PoolDisk) { d.Partition = 0 },
	} {
		spec := p.Spec
		spec.Disks = slices.Clone(spec.Disks)
		i := slices.IndexFunc(spec.Disks, func(d PoolDisk) bool { return d.Role == RoleData })
		change(&spec.Disks[i])
		_, err := e.Submit(t, changeset.Request{Title: "Change", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Pool.Name(), ID: p.ID, Spec: jsonOf(t, spec)}}})
		var invalid *i18n.Error
		if !errors.As(err, &invalid) || !slices.ContainsFunc(invalid.Fields, func(f i18n.FieldError) bool {
			return f.Path == fmt.Sprintf("spec.disks[%d]", i) && strings.Contains(f.Message, "can't change")
		}) {
			t.Fatalf("changed what a disk taken in holds: %v", err)
		}
	}
}
