package storage

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// partitioned is a disk that keeps what it holds on its first partition,
// as Unraid's disks do.
func partitioned(name, serial string) system.Disk {
	return system.Disk{Name: name, Model: "SIM SSD", Serial: serial, SizeBytes: 1e12, Transport: "sata",
		Partitions: []system.Partition{{Number: 1, SizeBytes: 1e12 - 32768}}}
}

func ssd(name, serial string) system.Disk {
	return system.Disk{Name: name, Model: "SIM SSD", Serial: serial, SizeBytes: 1e12, Transport: "sata"}
}

// keyless says a change set carries nothing of the key: what a change
// asks for is kept with it, where anyone who reads the change could read
// the key.
func keyless(t *testing.T, cs *changeset.ChangeSet) {
	t.Helper()
	raw, err := json.Marshal(cs)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{string(unraidKey), base64.StdEncoding.EncodeToString(unraidKey)} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("the change set %q carries the pool's key", cs.Title)
		}
	}
}

// openContainers names the open containers, with read-only ones marked.
func openContainers(t *testing.T, e *modulestest.Env) []string {
	t.Helper()
	var out []string
	for _, c := range containers(t, e) {
		name := c.Name
		if c.ReadOnly {
			name += " (read-only)"
		}
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// diskFS is what a disk holds, as blkid would say: at its start, or on
// its first partition when it is partitioned, as Unraid's disks are.
func diskFS(t *testing.T, e *modulestest.Env, serial string) string {
	t.Helper()
	list, err := e.Machine.Backend().Disks.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range list {
		if d.Serial != serial {
			continue
		}
		for _, p := range d.Partitions {
			if p.Number == 1 {
				return p.FSType
			}
		}
		return d.FSType
	}
	t.Fatalf("no disk %s", serial)
	return ""
}

// btrfsDevices are the devices a Btrfs pool's filesystem is on.
func btrfsDevices(t *testing.T, e *modulestest.Env, mount string) []string {
	t.Helper()
	u, err := e.Machine.Backend().Btrfs.Usage(context.Background(), mount)
	if err != nil {
		t.Fatal(err)
	}
	out := slices.Clone(u.Devices)
	slices.Sort(out)
	return out
}

// An encrypted Btrfs pool taken in, as Unraid's encrypted cache pool, adds,
// replaces and removes disks as the server's own pools do: a disk that
// joins is encrypted with the pool's key and opened before Btrfs takes it
// in, and a disk Btrfs let go has its container closed. The key never
// goes with a change.
func TestEncryptedBtrfsPoolChangesItsDisks(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	ctx := context.Background()
	b := e.Machine.Backend()
	addDisks(t, e.Machine, partitioned("sdd", "C0001"), partitioned("sde", "C0002"), ssd("sdf", "C0003"), ssd("sdg", "C0004"))
	if err := b.Disks.Format(ctx, system.FormatSpec{Type: "btrfs", Devices: []string{"/dev/sdd1", "/dev/sde1"}, Label: "cache", Profiles: system.BtrfsProfiles{Data: "raid1", Metadata: "raid1"}}); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"/dev/sdd1", "/dev/sde1"} {
		if err := e.Machine.EncryptDevice(part, unraidKey); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := adopt(t, e, capabilities.PoolItem{Name: "cache", Type: "btrfs", Encrypted: true, Disks: []capabilities.PoolDisk{
		{Slot: "cache", Role: "data", Serial: "C0001", SizeBytes: 1e12},
		{Slot: "cache2", Role: "data", Serial: "C0002", SizeBytes: 1e12},
	}}, unraidKey)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Take the cache in", Changes: plan.Changes})
	pool := plan.Pool.ID
	// A pool taken in read-only changes no disk until it is writable.
	if _, err := e.Submit(t, changeset.Request{Title: "Add", Changes: []changeset.Change{
		action(pool, Pool.Name(), "add_disk", AddDiskInput{Serial: "C0003", Confirm: "C0003"}),
	}}); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("added a disk to a read-only pool: %v", err)
	}
	e.MustApply(t, changeset.Request{Title: "Writable", Changes: []changeset.Change{action(pool, Pool.Name(), "make_writable", ConfirmInput{Confirm: "cache"})}})
	resync(t, e, pool)

	// A disk joins: encrypted with the pool's key, opened, then in Btrfs.
	cs := e.MustApply(t, changeset.Request{Title: "Add C0003", Changes: []changeset.Change{
		action(pool, Pool.Name(), "add_disk", AddDiskInput{Serial: "C0003", Confirm: "C0003"}),
	}})
	keyless(t, cs)
	if !slices.ContainsFunc(cs.Effects, func(ef system.Effect) bool { return ef.Action == "add-device" }) ||
		!slices.ContainsFunc(cs.Effects, func(ef system.Effect) bool { return ef.Action == "encrypt" }) {
		t.Errorf("the preview doesn't say the disk is encrypted and added: %+v", cs.Effects)
	}
	resync(t, e, pool)
	p := getPool(t, e, pool)
	i := slices.IndexFunc(p.Spec.Disks, func(d PoolDisk) bool { return d.Serial == "C0003" })
	if i < 0 || !p.Spec.Disks[i].Encrypted || !p.Spec.Disks[i].Joined || p.Spec.Disks[i].Partition != 0 {
		t.Fatalf("the pool's disks: %+v", p.Spec.Disks)
	}
	if fs := diskFS(t, e, "C0003"); fs != system.FSTypeLUKS {
		t.Fatalf("the new disk holds %q", fs)
	}
	if got := btrfsDevices(t, e, "/mnt/racksail/cache"); !slices.Equal(got, []string{
		"/dev/mapper/racksail-cache-c0001", "/dev/mapper/racksail-cache-c0002", "/dev/mapper/racksail-cache-c0003",
	}) {
		t.Fatalf("the pool's filesystem is on %v", got)
	}
	if states := deviceStates(p); states["C0003"] != "online" || p.Status.Health != HealthHealthy {
		t.Fatalf("after the disk joined: %v %+v", states, p.Status)
	}
	if got := openContainers(t, e); !slices.Equal(got, []string{"racksail-cache-c0001", "racksail-cache-c0002", "racksail-cache-c0003"}) {
		t.Fatalf("open containers = %v", got)
	}

	// A disk taken in leaves: Btrfs moves its data off, and its container
	// closes once it is out.
	cs, job := removeDisk(t, e, pool, "cache", "C0001")
	keyless(t, cs)
	if j := waitJob(t, e, job); j.State != jobs.StateSucceeded {
		t.Fatalf("the removal job: %+v", j)
	}
	resync(t, e, pool)
	p = getPool(t, e, pool)
	if !slices.Equal(serials(p), []string{"C0002", "C0003"}) || p.Status.Health != HealthHealthy {
		t.Fatalf("after the removal: %v %+v", serials(p), p.Status)
	}
	if got := openContainers(t, e); !slices.Equal(got, []string{"racksail-cache-c0002", "racksail-cache-c0003"}) {
		t.Fatalf("open containers after the removal = %v", got)
	}
	// What the disk held stays, encrypted with the pool's key.
	if fs := diskFS(t, e, "C0001"); fs != system.FSTypeLUKS {
		t.Errorf("the disk that left holds %q", fs)
	}
	if _, err := b.Crypt.Opens(ctx, "/dev/disk/by-id/ata-SIM_SSD_C0001-part1", unraidKey); err != nil {
		t.Errorf("the disk that left doesn't open with the pool's key: %v", err)
	}

	// A disk is replaced by another, which is encrypted and joins; the old
	// one leaves once Btrfs has moved its data, and its container closes.
	job2 := replaceDisk(t, e, pool, "C0002", "C0004")
	if job2.State != jobs.StateSucceeded {
		t.Fatalf("the replacement job: %+v", job2)
	}
	resync(t, e, pool)
	p = getPool(t, e, pool)
	if !slices.Equal(serials(p), []string{"C0003", "C0004"}) || p.Status.Health != HealthHealthy {
		t.Fatalf("after the replacement: %v %+v", serials(p), p.Status)
	}
	if got := btrfsDevices(t, e, "/mnt/racksail/cache"); !slices.Equal(got, []string{"/dev/mapper/racksail-cache-c0003", "/dev/mapper/racksail-cache-c0004"}) {
		t.Fatalf("the pool's filesystem is on %v", got)
	}
	if got := openContainers(t, e); !slices.Equal(got, []string{"racksail-cache-c0003", "racksail-cache-c0004"}) {
		t.Fatalf("open containers after the replacement = %v", got)
	}
	// After a restart, the pool opens its disks with its key, the ones that
	// joined too, and mounts again.
	e.Machine.Reboot()
	resync(t, e, pool)
	if _, ok := mounted(t, e.Machine, "/mnt/racksail/cache"); !ok {
		t.Fatal("the pool isn't mounted after the restart")
	}
	if p := getPool(t, e, pool); p.Status.Health != HealthHealthy {
		t.Fatalf("after the restart: %+v", p.Status)
	}
}

// An encrypted ZFS pool taken in mirrors onto a disk that joins, encrypted
// with the pool's key first, and resilvers onto one that replaces a disk
// of its, keeping the old one until the resilver let it go and closing its
// container then.
func TestEncryptedZFSPoolChangesItsDisks(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	ctx := context.Background()
	b := e.Machine.Backend()
	allowZFSHere(t, e)
	addDisks(t, e.Machine, partitioned("sdd", "Z0001"), partitioned("sde", "Z0002"), ssd("sdf", "Z0003"), ssd("sdg", "Z0004"))
	if err := b.ZFS.Create(ctx, system.ZPoolCreate{Name: "tank", Mountpoint: "/mnt/racksail/tank", Vdevs: []system.ZVdevSpec{{Type: "mirror", Devices: []string{
		"/dev/disk/by-id/ata-SIM_SSD_Z0001-part1", "/dev/disk/by-id/ata-SIM_SSD_Z0002-part1",
	}}}}); err != nil {
		t.Fatal(err)
	}
	if err := b.ZFS.Export(ctx, "tank"); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"/dev/sdd1", "/dev/sde1"} {
		if err := e.Machine.EncryptDevice(part, unraidKey); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := adopt(t, e, capabilities.PoolItem{Name: "tank", Type: "zfs", Encrypted: true, Disks: []capabilities.PoolDisk{
		{Slot: "tank", Role: "data", Serial: "Z0001", SizeBytes: 1e12},
		{Slot: "tank2", Role: "data", Serial: "Z0002", SizeBytes: 1e12},
	}}, unraidKey)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Take the pool in", Changes: plan.Changes})
	pool := plan.Pool.ID
	resync(t, e, pool)
	e.MustApply(t, changeset.Request{Title: "Writable", Changes: []changeset.Change{action(pool, Pool.Name(), "make_writable", ConfirmInput{Confirm: "tank"})}})
	resync(t, e, pool)
	if p := getPool(t, e, pool); p.Status.Health != HealthHealthy || deviceStates(p)["Z0002"] != "online" {
		t.Fatalf("the pool taken in: %+v", p.Status)
	}
	vdev := func() []string {
		t.Helper()
		pools, err := b.ZFS.Pools(ctx)
		if err != nil || len(pools) != 1 || len(pools[0].Vdevs) != 1 {
			t.Fatalf("the ZFS pools: %+v %v", pools, err)
		}
		var out []string
		for _, d := range pools[0].Vdevs[0].Devices {
			out = append(out, d.Path)
		}
		slices.Sort(out)
		return out
	}

	// A disk joins the mirror.
	cs := e.MustApply(t, changeset.Request{Title: "Add Z0003", Changes: []changeset.Change{
		action(pool, Pool.Name(), "add_disk", AddDiskInput{Serial: "Z0003", Confirm: "Z0003"}),
	}})
	keyless(t, cs)
	resync(t, e, pool)
	if fs := diskFS(t, e, "Z0003"); fs != system.FSTypeLUKS {
		t.Fatalf("the new disk holds %q", fs)
	}
	if got := vdev(); !slices.Contains(got, system.CryptByID("racksail-tank-z0003")) || len(got) != 3 {
		t.Fatalf("the mirror is on %v", got)
	}
	p := getPool(t, e, pool)
	if states := deviceStates(p); states["Z0003"] != "online" || p.Status.Health != HealthHealthy || p.Status.Redundancy != 2 {
		t.Fatalf("after the disk joined: %v %+v", states, p.Status)
	}

	// A disk is replaced by another: both are the pool's until the
	// resilver is done, then the old one leaves and its container closes.
	job := replaceDisk(t, e, pool, "Z0001", "Z0004")
	if job.State != jobs.StateSucceeded {
		t.Fatalf("the replacement job: %+v", job)
	}
	resync(t, e, pool)
	p = getPool(t, e, pool)
	if !slices.Equal(serials(p), []string{"Z0002", "Z0003", "Z0004"}) || p.Status.Health != HealthHealthy {
		t.Fatalf("after the replacement: %v %+v", serials(p), p.Status)
	}
	if got := vdev(); slices.Contains(got, system.CryptByID("racksail-tank-z0001")) || !slices.Contains(got, system.CryptByID("racksail-tank-z0004")) {
		t.Fatalf("the mirror is on %v", got)
	}
	if got := openContainers(t, e); !slices.Equal(got, []string{"racksail-tank-z0002", "racksail-tank-z0003", "racksail-tank-z0004"}) {
		t.Fatalf("open containers after the replacement = %v", got)
	}
	// A ZFS pool keeps its disks otherwise.
	if _, err := e.Submit(t, changeset.Request{Title: "Remove", Changes: []changeset.Change{
		action(pool, Pool.Name(), "remove_disk", RemoveDiskInput{Serial: "Z0002", Confirm: "tank"}),
	}}); err == nil || !strings.Contains(err.Error(), "replace") {
		t.Fatalf("took a disk out of a ZFS pool: %v", err)
	}
}

// What a disk that joined a pool taken in holds is the pool's: whether it
// joined can't change, and the disks a pool takes in never say so.
func TestJoinedDisksStayJoined(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	for _, tc := range []struct {
		name string
		spec PoolSpec
	}{
		{"a pool of the server's own", PoolSpec{Name: "own", Type: TypeBtrfs, Disks: []PoolDisk{{Serial: "H0001", Joined: true}}}},
		{"a disk a pool takes in", PoolSpec{Name: "taken", Type: TypeBtrfs, Import: &PoolImport{Source: "btrfs"}, ReadOnly: true, Disks: []PoolDisk{{Serial: "H0001", Partition: 1, Joined: true}}}},
	} {
		if _, err := e.Submit(t, changeset.Request{Title: tc.name, Changes: []changeset.Change{createPool(t, tc.spec)}}); err == nil || !strings.Contains(err.Error(), "aren't valid") {
			t.Errorf("%s with a disk that joined: %v", tc.name, err)
		}
	}
	taken := createPool(t, PoolSpec{Name: "taken", Type: TypeBtrfs, Import: &PoolImport{Source: "btrfs"}, Disks: []PoolDisk{{Serial: "H0001"}}})
	if _, err := e.Submit(t, changeset.Request{Title: "Take in", Changes: []changeset.Change{taken}}); err != nil {
		t.Fatal(err)
	}
	p := getPool(t, e, taken.ID)
	spec := p.Spec
	spec.Disks = slices.Clone(spec.Disks)
	spec.Disks[0].Joined = true
	if _, err := e.Submit(t, changeset.Request{Title: "Say it joined", Changes: []changeset.Change{
		{Op: changeset.OpUpdate, Kind: Pool.Name(), ID: p.ID, Spec: jsonOf(t, spec)},
	}}); err == nil || !strings.Contains(err.Error(), "aren't valid") {
		t.Fatalf("a disk taken in said it joined: %v", err)
	}
}

// A ZFS pool may name an encrypted disk's volume by any link udev keeps for
// it, as zpool import -d /dev/disk/by-id picks one, all of which end in the
// volume's name.
func TestZFSNamesForEncryptedVolumes(t *testing.T) {
	link := system.CryptByID("racksail-tank-z0001")
	for _, p := range []string{
		link,
		"/dev/mapper/racksail-tank-z0001",
		"/dev/disk/by-id/dm-uuid-CRYPT-LUKS2-0123456789abcdef0123456789abcdef-racksail-tank-z0001",
	} {
		if !zfsDeviceIs(p, link) {
			t.Errorf("%s isn't taken for %s", p, link)
		}
	}
	for _, p := range []string{
		"/dev/disk/by-id/dm-name-racksail-tank-z00011",
		"/dev/mapper/racksail-tank-z0002",
		"/dev/disk/by-id/dm-uuid-CRYPT-LUKS2-0123456789abcdef0123456789abcdef-racksail-xtank-z0001",
		"/dev/sdd1",
	} {
		if zfsDeviceIs(p, link) {
			t.Errorf("%s is taken for %s", p, link)
		}
	}
	plain := "/dev/disk/by-id/ata-SIM_SSD_Z0001"
	if !zfsDeviceIs(plain+"-part1", plain) || zfsDeviceIs(plain, "") {
		t.Error("a disk's partition isn't taken for the disk")
	}
	z := &system.ZPool{Vdevs: []system.ZVdev{{Type: "mirror", Devices: []system.ZDevice{
		{Path: "/dev/disk/by-id/dm-uuid-CRYPT-LUKS2-0123456789abcdef0123456789abcdef-racksail-tank-z0001", State: "UNAVAIL"},
		{Path: "/dev/disk/by-id/dm-name-racksail-tank-z0002", State: "ONLINE"},
	}}}}
	if got := zfsMissingPath(z, "Z0001", "racksail-tank-z0001", ""); got != z.Vdevs[0].Devices[0].Path {
		t.Errorf("the missing encrypted disk is named %q", got)
	}
	if got := zfsMissingPath(z, "Z0002", "racksail-tank-z0002", ""); got != "" {
		t.Errorf("a disk that is there was taken for the missing one: %q", got)
	}
}
