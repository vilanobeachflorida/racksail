package storage

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

type poolReconciler struct{ m *Module }

// Turn implements reconcile.InTurn: pools are there before anything that
// keeps files on them, and before the parity pools they are a cache of.
func (r *poolReconciler) Turn(res *store.Resource) reconcile.Turn {
	if obj, err := Pool.Decode(res); err == nil && obj.Spec.Type == TypeParity {
		return reconcile.TurnUnions
	}
	return reconcile.TurnPools
}

// member is one of a pool's disks as the server has it now.
type member struct {
	PoolDisk
	// Device is what holds the disk's part of the pool, by its link under
	// /dev/disk: the disk, its partition, or for an encrypted disk the
	// volume its container opens as; empty while the disk isn't in the
	// server.
	Device string
	// Raw is an encrypted disk's own disk or partition, where its
	// container is.
	Raw  string
	Fact system.DiskFact
}

// members finds a pool's disks in the server. A pool that was never set up
// needs all of them; one that runs carries on without the missing ones, but
// not when the server can't say which disks it has or which one is meant:
// the pool then stays as it is until it can.
func members(obj *store.Object[PoolSpec, PoolStatus], facts system.MachineFacts) ([]member, error) {
	out := make([]member, 0, len(obj.Spec.Disks))
	for _, d := range obj.Spec.Disks {
		mb := member{PoolDisk: d}
		f, err := poolFact(facts, d.Serial)
		switch {
		case err == nil:
			mb.Fact, mb.Device = f, memberDevice(f.ByID, d.Partition)
			if d.Encrypted {
				mb.Raw, mb.Device = mb.Device, system.CryptByID(cryptName(obj.Spec.Name, d.Serial))
			}
		case !ErrDiskMissing.Is(err) || obj.Status.ObservedGeneration == 0:
			return nil, err
		}
		out = append(out, mb)
	}
	return out, nil
}

// poolFact finds a disk for a pool, which names its disks by their links
// under /dev/disk/by-id: one without a link isn't there for it.
func poolFact(facts system.MachineFacts, serial string) (system.DiskFact, error) {
	f, err := findFact(facts, serial)
	if err == nil && f.ByID == "" {
		return f, ErrDiskMissing.New("serial", serial)
	}
	return f, err
}

// poolKey is the key a pool's encrypted disks open with.
func poolKey(ctx context.Context, sec secrets.Reader, s PoolSpec) ([]byte, error) {
	if s.EncryptionKey == "" || sec == nil {
		return nil, ErrNoKey.New("pool", s.Name)
	}
	raw, err := sec.Get(ctx, secrets.Ref(s.EncryptionKey))
	if secrets.ErrNotFound.Is(err) {
		return nil, ErrNoKey.New("pool", s.Name)
	}
	if err != nil {
		return nil, err
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(key) == 0 {
		return nil, ErrNoKey.New("pool", s.Name)
	}
	return key, nil
}

// openSteps open the containers of a pool's encrypted disks, the disks it
// formats encrypted first: once the pool is writable, its parity disks
// and the disks that join it. A read-only pool opens its containers
// read-only and leaves its parity disks be.
func (r *poolReconciler) openSteps(ctx context.Context, req reconcile.Request, obj *store.Object[PoolSpec, PoolStatus], ms []member) ([]agent.Step, error) {
	s := obj.Spec
	if !slices.ContainsFunc(ms, func(m member) bool { return m.Encrypted && m.Raw != "" }) {
		return nil, nil
	}
	steps, err := r.m.install(ctx, req.Read, "cryptsetup")
	if err != nil {
		return nil, err
	}
	key, err := poolKey(ctx, req.Secrets, s)
	if err != nil {
		return nil, err
	}
	for _, m := range ms {
		if !m.Encrypted || m.Raw == "" || s.ReadOnly && m.Role == RoleParity {
			continue
		}
		if formats(s, m) {
			steps = append(steps, agent.EnsureEncrypted.Titled("Encrypt the disk "+diskName(m)+" of "+s.Name, agent.EncryptDiskInput{Device: m.Raw, Key: key}))
		}
		in := agent.EncryptedDiskInput{Device: m.Raw, Name: cryptName(s.Name, m.Serial), Key: key, ReadOnly: s.ReadOnly}
		switch {
		case s.Type == TypeParity && m.FileSystem == "zfs":
			in.ZPool = zpoolName(m.PoolDisk)
		case s.Type == TypeParity:
			in.Mount = poolMount(memberMountName(s.Name, m.Slot))
		case s.Type == TypeZFS:
			in.ZPool = s.Name
		default:
			in.Mount = poolMount(s.Name)
		}
		steps = append(steps, agent.OpenEncryptedDisk.Titled("Open the encrypted disk "+m.Serial+" of "+s.Name, in))
	}
	return steps, nil
}

// mountOptions are a pool's mount options. An encrypted disk's volume is
// only there once the panel opened its container, so the boot doesn't wait
// for it: its mount waits on its own and mounts it when it comes.
func mountOptions(encrypted bool, opts ...string) []string {
	if encrypted {
		return append(slices.Clone(opts), "nofail")
	}
	return opts
}

// formats reports whether a pool formats a disk of its own. A parity pool
// formats every disk of a pool it made, the parity disks once a pool it
// took in is writable, and the disks that joined such a pool later, which
// say no filesystem of their own; a Btrfs or ZFS pool taken in formats the
// disks that joined it, which Btrfs or ZFS then takes in.
func formats(s PoolSpec, m member) bool {
	switch {
	case s.Type != TypeParity:
		return m.Joined && !s.ReadOnly
	case m.Role == RoleParity:
		return !s.ReadOnly
	case s.Import == nil:
		return true
	}
	return m.FileSystem == ""
}

// made reports whether a pool was set up on its disks once. From then on a
// disk that goes leaves the pool degraded; nothing is made again from the
// disks that are left.
func made(obj *store.Object[PoolSpec, PoolStatus]) bool {
	switch obj.Spec.Type {
	case TypeBtrfs:
		return obj.Status.FSUUID != ""
	case TypeMD:
		return obj.Status.ArrayUUID != ""
	case TypeZFS:
		return obj.Status.SizeBytes > 0
	}
	return obj.Status.ObservedGeneration > 0
}

// diskName names a disk in a step's title: a parity pool's by its slot,
// the others' by their serial.
func diskName(m member) string {
	if m.Slot != "" {
		return m.Slot
	}
	return m.Serial
}

func devicesOf(ms []member, roles ...string) []string {
	var out []string
	for _, m := range ms {
		if m.Device != "" && slices.Contains(roles, m.Role) {
			out = append(out, m.Device)
		}
	}
	return out
}

func (r *poolReconciler) Plan(ctx context.Context, obj *store.Object[PoolSpec, PoolStatus], req reconcile.Request) (reconcile.Plan, error) {
	serverData := req.Facts.DataPool() == obj.Spec.Name
	if obj.Deleted() {
		if serverData {
			return reconcile.Plan{}, ErrServerData.New("pool", obj.Spec.Name)
		}
		return r.planDelete(ctx, obj)
	}
	ms, err := members(obj, req.Facts)
	if err != nil {
		return reconcile.Plan{}, err
	}
	if req.Facts.Stick != nil && obj.Spec.Type == TypeZFS && len(ms) > 0 && !slices.ContainsFunc(ms, func(m member) bool { return m.Device != "" }) {
		// A new stick may have no ZFS yet, and it takes minutes to compile,
		// which is no use to a pool that has none of its disks here.
		return reconcile.Plan{}, ErrDiskMissing.New("serial", ms[0].Serial)
	}
	opened, err := r.openSteps(ctx, req, obj, ms)
	if err != nil {
		return reconcile.Plan{}, err
	}
	var steps []agent.Step
	var caches cacheView
	switch obj.Spec.Type {
	case TypeBtrfs:
		steps, err = r.planBtrfs(obj, ms)
	case TypeMD:
		steps, err = r.planMD(ctx, req.Read, obj, ms)
	case TypeZFS:
		steps, err = r.planZFS(ctx, req, obj, ms)
	case TypeParity:
		if caches, err = cachesOf(ctx, req.Read, obj); err == nil {
			steps, err = r.planParity(ctx, req, obj, ms, caches, serverData)
		}
	}
	if err != nil {
		return reconcile.Plan{}, err
	}
	read := readPoolInput(obj, ms)
	read.Caches = caches.others
	steps = append(opened, steps...)
	if obj.Spec.Import != nil && obj.Status.Mounted {
		steps = remountFirst(obj.Spec, steps)
	}
	steps = append(steps, agent.ListDisks.Titled("List the disks", agent.Empty{}),
		agent.ReadPool.Titled("Read the state of the pool "+obj.Spec.Name, read))
	return reconcile.Plan{Steps: steps}, nil
}

// remountFirst has a pool that was taken in read-only, and is mounted, be
// made writable in one step before the others. Those mount a disk at a time,
// which fails for each as long as apps and file servers use the pool.
func remountFirst(s PoolSpec, steps []agent.Step) []agent.Step {
	in := agent.RemountPoolInput{Name: s.Name}
	var first, rest []agent.Step
	for _, st := range steps {
		switch v := st.Input.(type) {
		case agent.EnsureDirInput:
			// What the pool's union joins from a cache is there before it.
			first = append(first, st)
			continue
		case agent.EncryptedDiskInput:
			in.Disks = append(in.Disks, v)
		case agent.PoolMountInput:
			in.Mounts = append(in.Mounts, v)
		case agent.ImportZpoolInput:
			in.ZPools = append(in.ZPools, v)
		case agent.UnionMountInput:
			in.Unions = append(in.Unions, v)
		}
		rest = append(rest, st)
	}
	title := "Make the pool " + s.Name + " writable"
	if s.ReadOnly {
		title = "Make the pool " + s.Name + " read-only"
	}
	return slices.Concat(first, []agent.Step{agent.RemountPool.Titled(title, in)}, rest)
}

// cacheView is what a parity pool's plan knows of the caches in front of
// it.
type cacheView struct {
	// dir is where the cache the pool uses keeps its files, on the pool
	// named pool; both are empty without one.
	dir, pool string
	// draining are the directories of caches the pool no longer uses that
	// may still hold its files, oldest first, and retiring says the cache
	// it used until now is among them.
	draining []string
	retiring bool
	// others are the directories other pools would keep the pool's files
	// in as its cache, which ReadPool looks through for what caches it no
	// longer uses left there.
	others []string
}

// cachesOf finds a parity pool's cache and the caches it no longer uses
// that may still hold its files. Only a mounted pool can be looked through
// and joined, so a directory on a pool that is gone or isn't mounted is
// left out, and found again once the pool is back.
func cachesOf(ctx context.Context, rd store.Reader, obj *store.Object[PoolSpec, PoolStatus]) (cacheView, error) {
	var v cacheView
	s := obj.Spec
	if c := s.Cache; c != nil {
		cache, err := Pool.Get(ctx, rd, c.Pool)
		if err != nil {
			return v, ErrPoolMissing.New("pool", string(c.Pool))
		}
		v.dir, v.pool = cacheDir(cache.Spec.Name, s.Name), cache.Spec.Name
	}
	pools, err := listAll(ctx, rd, Pool, store.Query{})
	if err != nil {
		return v, err
	}
	reachable := map[string]bool{}
	for _, p := range pools {
		if p.ID == obj.ID || p.Server != obj.Server || p.Spec.Type == TypeParity || p.Spec.ReadOnly || !p.Status.Mounted {
			continue
		}
		dir := cacheDir(p.Spec.Name, s.Name)
		reachable[dir] = true
		if dir != v.dir {
			v.others = append(v.others, dir)
		}
	}
	slices.Sort(v.others)
	for _, dir := range append(slices.Clone(obj.Status.Draining), obj.Status.Cache) {
		if dir != "" && dir != v.dir && reachable[dir] && !slices.Contains(v.draining, dir) {
			v.draining = append(v.draining, dir)
			v.retiring = v.retiring || dir == obj.Status.Cache
		}
	}
	return v, nil
}

// readPoolInput says what to read of a pool.
func readPoolInput(obj *store.Object[PoolSpec, PoolStatus], ms []member) agent.ReadPoolInput {
	in := agent.ReadPoolInput{Name: obj.Spec.Name, Type: obj.Spec.Type}
	for _, m := range ms {
		if m.Device != "" {
			in.Members = append(in.Members, m.Device)
		}
		if obj.Spec.Type == TypeParity {
			in.MemberMounts = append(in.MemberMounts, poolMount(memberMountName(obj.Spec.Name, m.Slot)))
		}
	}
	in.Parity = obj.Spec.Type == TypeParity && !obj.Spec.ReadOnly && slices.ContainsFunc(ms, func(m member) bool { return m.Role == RoleParity })
	return in
}

func (r *poolReconciler) planBtrfs(obj *store.Object[PoolSpec, PoolStatus], ms []member) ([]agent.Step, error) {
	s := obj.Spec
	devices := devicesOf(ms, RoleData)
	var steps []agent.Step
	if s.Import == nil && !made(obj) {
		steps = append(steps, agent.EnsureFilesystem.Titled("Make the Btrfs filesystem of the pool "+s.Name, agent.FilesystemInput{
			Devices: devices, Type: "btrfs", Label: fsLabel(obj.ID, "pool"), Profiles: btrfsProfiles(s.Layout, len(devices)),
		}))
	}
	source := ""
	if obj.Status.FSUUID != "" {
		source = system.DiskByUUIDDir + "/" + obj.Status.FSUUID
	} else if len(devices) > 0 {
		source = devices[0]
	}
	if source == "" {
		return nil, ErrDiskMissing.New("serial", s.Disks[0].Serial)
	}
	opts := []string{"noatime"}
	switch s.Compression {
	case "zstd":
		opts = append(opts, "compress=zstd:1")
	case "lzo":
		opts = append(opts, "compress=lzo")
	}
	// A pool that lost a disk mounts without it, at the next boot too, so
	// the disk can be replaced; once the pool has all its disks again it
	// mounts as before.
	encrypted := slices.ContainsFunc(ms, func(m member) bool { return m.Encrypted })
	mount := agent.PoolMountInput{Name: s.Name, Description: "Racksail pool " + s.Name, Source: source, FSType: "btrfs", Options: mountOptions(encrypted, opts...), ReadOnly: s.ReadOnly}
	title := "Mount the pool " + s.Name
	if made(obj) && slices.ContainsFunc(ms, func(m member) bool { return m.Role == RoleData && m.Device == "" }) {
		mount.Degraded, title = true, "Mount the pool "+s.Name+" without its missing disk"
	}
	steps = append(steps,
		agent.EnsurePoolMount.Titled(title, mount),
		agent.EnsurePoolScrub.Titled("Schedule the scrub of "+s.Name, agent.PoolScrubInput{Pool: s.Name, Type: TypeBtrfs, Schedule: s.Scrub, Off: s.ReadOnly}))
	return steps, nil
}

func (r *poolReconciler) planMD(ctx context.Context, rd store.Reader, obj *store.Object[PoolSpec, PoolStatus], ms []member) ([]agent.Step, error) {
	s := obj.Spec
	steps, err := r.m.install(ctx, rd, "mdadm")
	if err != nil {
		return nil, err
	}
	uuid := mdUUID(obj.ID)
	switch {
	case s.Import != nil:
		uuid = s.Import.ArrayUUID
		steps = append(steps, agent.AssembleArray.Titled("Start the array of the pool "+s.Name, agent.AssembleArrayInput{UUID: uuid, Name: s.Name, ReadOnly: s.ReadOnly}))
	case made(obj):
		// The array runs, perhaps without a disk; it is started again if it
		// stopped, and keeps its spares.
		uuid = obj.Status.ArrayUUID
		steps = append(steps, agent.AssembleArray.Titled("Start the array of the pool "+s.Name, agent.AssembleArrayInput{UUID: uuid, Name: s.Name}))
		for _, d := range devicesOf(ms, RoleSpare) {
			steps = append(steps, agent.ChangeArray.Titled("Keep a spare for the array of "+s.Name, agent.ChangeArrayInput{Name: s.Name, Action: "add", Device: d}))
		}
	default:
		steps = append(steps, agent.CreateArray.Titled("Create the array of the pool "+s.Name, agent.CreateArrayInput{Array: system.MDCreate{
			Name: s.Name, UUID: uuid, Level: s.Layout, Devices: devicesOf(ms, RoleData),
		}}))
		for _, d := range devicesOf(ms, RoleSpare) {
			steps = append(steps, agent.ChangeArray.Titled("Keep a spare for the array of "+s.Name, agent.ChangeArrayInput{Name: s.Name, Action: "add", Device: d}))
		}
		steps = append(steps, agent.EnsureFilesystem.Titled("Make the filesystem of the pool "+s.Name, agent.FilesystemInput{
			Devices: []string{system.MDByID(uuid)}, Type: s.FileSystem, Label: fsLabel(obj.ID, "pool"),
		}))
	}
	steps = append(steps,
		agent.EnsurePoolMount.Titled("Mount the pool "+s.Name, agent.PoolMountInput{Name: s.Name, Description: "Racksail pool " + s.Name, Source: system.MDByID(uuid), FSType: s.FileSystem, Options: []string{"noatime"}, ReadOnly: s.ReadOnly}))
	if !s.ReadOnly && (s.Import != nil || made(obj)) {
		// An array that grew onto another disk gains its space once it has
		// reshaped and its filesystem grows into it.
		steps = append(steps, agent.GrowArrayFilesystem.Titled("Grow the filesystem of "+s.Name+" onto its array", agent.ArrayFilesystemInput{Name: s.Name, Mount: poolMount(s.Name)}))
	}
	steps = append(steps, agent.EnsurePoolScrub.Titled("Schedule the check of "+s.Name, agent.PoolScrubInput{Pool: s.Name, Type: TypeMD, Schedule: s.Scrub, Off: s.ReadOnly}))
	return steps, nil
}

func (r *poolReconciler) planZFS(ctx context.Context, req reconcile.Request, obj *store.Object[PoolSpec, PoolStatus], ms []member) ([]agent.Step, error) {
	s := obj.Spec
	steps, err := r.m.installZFS(ctx, req)
	if err != nil {
		return nil, err
	}
	if s.Import != nil || made(obj) {
		steps = append(steps, agent.ImportZpool.Titled("Import the ZFS pool "+s.Name, agent.ImportZpoolInput{Name: s.Name, Mountpoint: poolMount(s.Name), ReadOnly: s.ReadOnly}))
	} else {
		steps = append(steps, agent.CreateZpool.Titled("Create the ZFS pool "+s.Name, agent.CreateZpoolInput{Pool: system.ZPoolCreate{
			Name: s.Name, Mountpoint: poolMount(s.Name), Vdevs: zfsVdevs(s.Layout, devicesOf(ms, RoleData)), Compression: zfsCompression(s.Compression),
		}}))
	}
	if !s.ReadOnly {
		steps = append(steps, agent.EnsureDataset.Titled("Set the compression of "+s.Name, agent.DatasetInput{Name: s.Name, Properties: map[string]string{"compression": zfsCompression(s.Compression)}}))
	}
	steps = append(steps, agent.EnsurePoolScrub.Titled("Schedule the scrub of "+s.Name, agent.PoolScrubInput{Pool: s.Name, Type: TypeZFS, Schedule: s.Scrub, Off: s.ReadOnly}))
	return steps, nil
}

func zfsCompression(c string) string {
	switch c {
	case "", "lz4":
		return "lz4"
	case "none":
		return "off"
	}
	return c
}

func (r *poolReconciler) planParity(ctx context.Context, req reconcile.Request, obj *store.Object[PoolSpec, PoolStatus], ms []member, caches cacheView, serverData bool) ([]agent.Step, error) {
	s, rd := obj.Spec, req.Read
	steps, err := r.m.install(ctx, rd, "mergerfs")
	if err != nil {
		return nil, err
	}
	hasParity := slices.ContainsFunc(ms, func(m member) bool { return m.Role == RoleParity })
	if hasParity && !s.ReadOnly {
		install, err := r.m.install(ctx, rd, "snapraid")
		if err != nil {
			return nil, err
		}
		steps = append(steps, install...)
	}
	// Unraid formats some array disks with ZFS, each a pool of its own,
	// which is imported where the disk is mounted.
	if slices.ContainsFunc(ms, func(m member) bool { return m.FileSystem == "zfs" && m.Device != "" }) {
		install, err := r.m.installZFS(ctx, req)
		if err != nil {
			return nil, err
		}
		steps = append(steps, install...)
	}
	var branches []system.UnionBranch
	var parityFiles, content []string
	var data []system.SnapraidData
	for _, m := range ms {
		mount := memberMountName(s.Name, m.Slot)
		if m.Device == "" {
			// A disk that went keeps its place in the parity, which is how
			// its files are rebuilt onto the disk that replaces it.
			switch {
			case s.ReadOnly:
			case m.Role == RoleData:
				data = append(data, system.SnapraidData{Name: m.Slot, Dir: poolMount(mount)})
			case m.Role == RoleParity:
				parityFiles = append(parityFiles, poolMount(mount)+"/snapraid.parity")
			}
			continue
		}
		fsType := s.FileSystem
		if m.FileSystem != "" {
			fsType = m.FileSystem
		}
		switch {
		case m.Role == RoleParity && s.ReadOnly:
			// What an imported array's parity disks hold is the old
			// server's parity; they stay as they are until the pool is
			// made writable, which builds parity anew.
			continue
		case m.Role == RoleParity:
			fsType = s.FileSystem
			steps = append(steps, agent.EnsureFilesystem.Titled("Format the parity disk "+m.Slot+" of "+s.Name, agent.FilesystemInput{
				Devices: []string{m.Device}, Type: fsType, Label: fsLabel(obj.ID, m.Slot), OneFile: true,
			}))
		case formats(s, m):
			steps = append(steps, agent.EnsureFilesystem.Titled("Format the disk "+m.Slot+" of "+s.Name, agent.FilesystemInput{
				Devices: []string{m.Device}, Type: fsType, Label: fsLabel(obj.ID, m.Slot),
			}))
		}
		if m.FileSystem == "zfs" {
			steps = append(steps, agent.ImportZpool.Titled("Import the ZFS pool of the disk "+m.Slot+" of "+s.Name, agent.ImportZpoolInput{
				Name: zpoolName(m.PoolDisk), Mountpoint: poolMount(mount), ReadOnly: s.ReadOnly,
			}))
		} else {
			steps = append(steps, agent.EnsurePoolMount.Titled("Mount the disk "+m.Slot+" of "+s.Name, agent.PoolMountInput{
				Name: mount, Description: "Disk " + m.Slot + " of the Racksail pool " + s.Name, Source: m.Device, FSType: fsType,
				Options: mountOptions(m.Encrypted, "noatime"), ReadOnly: s.ReadOnly,
			}))
		}
		dir := poolMount(mount)
		switch m.Role {
		case RoleData:
			branches = append(branches, system.UnionBranch{Path: dir})
			data = append(data, system.SnapraidData{Name: m.Slot, Dir: dir})
			content = append(content, dir+"/.snapraid.content")
		case RoleParity:
			parityFiles = append(parityFiles, dir+"/snapraid.parity")
			content = append(content, dir+"/.snapraid.content")
		}
	}
	// Disks the pool no longer has are unmounted.
	for _, d := range obj.Status.Devices {
		if d.Slot != "" && !slices.ContainsFunc(s.Disks, func(pd PoolDisk) bool { return pd.Slot == d.Slot }) {
			steps = append(steps, agent.RemovePoolMount.Titled("Unmount the disk "+d.Slot+" the pool "+s.Name+" no longer has", agent.MountNameInput{Name: memberMountName(s.Name, d.Slot)}))
		}
	}
	create := "epmfs"
	var front []system.UnionBranch
	if caches.dir != "" {
		front = append(front, system.UnionBranch{Path: caches.dir, MinFreeGB: s.Cache.MinFreeGB})
		create = "ff"
	}
	// A cache the pool no longer uses stays in it, never given new files,
	// until the mover has moved what it still holds onto the disks, so
	// those files neither leave the pool's folder nor stay behind.
	for _, dir := range caches.draining {
		front = append(front, system.UnionBranch{Path: dir, Mode: "NC"})
	}
	if len(front) > 0 {
		rsync, err := r.m.install(ctx, rd, "rsync")
		if err != nil {
			return nil, err
		}
		steps = append(steps, rsync...)
		array := agent.UnionMountInput{
			Name: arrayMountName(s.Name), Description: "The disks of the Racksail pool " + s.Name, Branches: branches, Create: "epmfs", ReadOnly: s.ReadOnly,
		}
		if err := r.m.patchUnion(ctx, &array); err != nil {
			return nil, err
		}
		// Every run of the mover empties the caches the pool no longer
		// uses first, oldest first, removing the directories their files
		// leave so that one it has emptied counts as empty, and then the
		// one it uses: one that still holds files never keeps those of the
		// others from the disks' parity.
		schedule := defaultMove
		if s.Cache != nil {
			schedule = s.Cache.Move
		}
		mover := agent.MoverInput{Pool: s.Name, From: caches.dir, Retired: caches.draining, To: poolMount(arrayMountName(s.Name)), Schedule: schedule}
		if err := r.m.patchMover(ctx, &mover); err != nil {
			return nil, err
		}
		if caches.dir != "" {
			steps = append(steps, agent.EnsureDir.Titled("Make the cache's directory on "+caches.pool, agent.EnsureDirInput{Path: caches.dir, Mode: 0o755, Parents: true}))
		}
		steps = append(steps,
			agent.EnsureUnionMount.Titled("Join the disks of "+s.Name+" without the cache", array),
			agent.EnsureMover.Titled("Schedule the mover of "+s.Name, mover))
		branches = append(front, branches...)
	} else {
		steps = append(steps,
			agent.RemoveMover.Titled("Remove the mover of "+s.Name, agent.PoolNameInput{Pool: s.Name}),
			agent.RemovePoolMount.Titled("Unmount the cache-less view of "+s.Name, agent.MountNameInput{Name: arrayMountName(s.Name)}))
	}
	if len(branches) == 0 {
		return nil, ErrDiskMissing.New("serial", s.Disks[0].Serial)
	}
	union := agent.UnionMountInput{Name: s.Name, Description: "Racksail pool " + s.Name, Branches: branches, Create: create, ReadOnly: s.ReadOnly}
	if err := r.m.patchUnion(ctx, &union); err != nil {
		return nil, err
	}
	steps = append(steps, agent.EnsureUnionMount.Titled("Join the disks of "+s.Name, union))
	if caches.retiring {
		// What the cache the pool used until now holds starts moving onto
		// its disks with the change, rather than at the mover's next run.
		steps = append(steps, agent.StartPoolRun.Titled("Move what the old cache of "+s.Name+" holds onto its disks", agent.PoolRunInput{Pool: s.Name, Run: "move"}))
	}
	if hasParity && !s.ReadOnly {
		in := agent.ParityInput{
			Pool: s.Name, Parity: parityFiles, Content: content, Data: data, Exclude: s.Exclude, Sync: s.Sync, Scrub: s.Scrub,
			ScrubPct: s.ScrubPercent, ScrubAge: s.ScrubOlderThanDays, Timers: true,
		}
		if serverData {
			// The server's own data changes while parity is worked out.
			in.Exclude = append(slices.Clone(s.Exclude), "/"+usb.DataFolder+"/")
		}
		if err := r.m.patchSnapraid(ctx, &in); err != nil {
			return nil, err
		}
		steps = append(steps, agent.EnsureParity.Titled("Set up the parity of "+s.Name, in))
		if !obj.Status.ParityBuilt {
			steps = append(steps, agent.StartPoolRun.Titled("Build the parity of "+s.Name, agent.PoolRunInput{Pool: s.Name, Run: "sync", Parity: true, First: true}))
		}
	} else {
		steps = append(steps, agent.RemoveParity.Titled("Remove the parity of "+s.Name, agent.PoolNameInput{Pool: s.Name}))
	}
	return steps, nil
}

func (r *poolReconciler) planDelete(ctx context.Context, obj *store.Object[PoolSpec, PoolStatus]) (reconcile.Plan, error) {
	s := obj.Spec
	steps := []agent.Step{agent.RemovePoolServices.Titled("Remove the services of "+s.Name, agent.PoolNameInput{Pool: s.Name})}
	switch s.Type {
	case TypeBtrfs:
		steps = append(steps, agent.RemovePoolMount.Titled("Unmount the pool "+s.Name, agent.MountNameInput{Name: s.Name}))
	case TypeMD:
		steps = append(steps,
			agent.RemovePoolMount.Titled("Unmount the pool "+s.Name, agent.MountNameInput{Name: s.Name}),
			agent.StopArray.Titled("Stop the array of "+s.Name, agent.ArrayNameInput{Name: s.Name}))
	case TypeZFS:
		steps = append(steps, agent.ExportZpool.Titled("Export the ZFS pool "+s.Name, agent.ZpoolNameInput{Name: s.Name}))
	case TypeParity:
		steps = append(steps,
			agent.RemovePoolMount.Titled("Unmount the pool "+s.Name, agent.MountNameInput{Name: s.Name}),
			agent.RemovePoolMount.Titled("Unmount the cache-less view of "+s.Name, agent.MountNameInput{Name: arrayMountName(s.Name)}))
		slots := map[string]bool{}
		for _, d := range s.Disks {
			slots[d.Slot] = true
		}
		for _, d := range obj.Status.Devices {
			if d.Slot != "" {
				slots[d.Slot] = true
			}
		}
		for _, slot := range sortedKeys(slots) {
			i := slices.IndexFunc(s.Disks, func(d PoolDisk) bool { return d.Slot == slot })
			if i >= 0 && s.Disks[i].FileSystem == "zfs" {
				steps = append(steps, agent.ExportZpool.Titled("Export the ZFS pool of the disk "+slot+" of "+s.Name, agent.ZpoolNameInput{Name: zpoolName(s.Disks[i])}))
				continue
			}
			steps = append(steps, agent.RemovePoolMount.Titled("Unmount the disk "+slot+" of "+s.Name, agent.MountNameInput{Name: memberMountName(s.Name, slot)}))
		}
	}
	// Encrypted disks close once nothing uses them; what is in them stays.
	for _, d := range s.Disks {
		if d.Encrypted {
			steps = append(steps, agent.CloseEncryptedDisk.Titled("Close the encrypted disk "+d.Serial+" of "+s.Name, agent.CryptNameInput{Name: cryptName(s.Name, d.Serial)}))
		}
	}
	return reconcile.Plan{Steps: steps}, nil
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		if k != "" {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func (r *poolReconciler) Apply(ctx context.Context, obj *store.Object[PoolSpec, PoolStatus], plan reconcile.Plan, ex reconcile.Executor) (PoolStatus, error) {
	st := obj.Status
	before := st.Health
	results, runErr := ex.Run(ctx, plan.Steps)
	if obj.Deleted() {
		return st, runErr
	}
	now := time.Now().UTC()
	disks, _ := output[agent.DiskList](results, agent.ListDisks.Name())
	state, read := output[agent.PoolState](results, agent.ReadPool.Name())
	if obj.Spec.Type == TypeParity {
		observeCaches(&st, obj.Spec.Name, plan, state, read)
	}
	if read {
		observePool(&st, obj.Spec, state, disks.Disks, now, r.thresholds(ctx))
		if wait := lookAgain(st, parityRunning(obj.Spec.Name, state)); wait > 0 {
			r.m.lookAgain(obj.ID, wait)
		}
		if p := state.Parity; p != nil && len(p.Rebuilding) > 0 && obj.Spec.Type == TypeParity {
			r.m.followRebuilds(ctx, obj, p.Rebuilding)
		}
	}
	outcome(&st.Status, obj.Generation, runErr, now)
	if runErr == nil && (st.Health == HealthDegraded || st.Health == HealthFailing) {
		st.Phase = store.PhaseDegraded
		st.Message = poolProblemMessage(st)
	}
	// Until the reconcile Notify queues has the pool join or leave those
	// caches, it isn't what its settings make it, so a resync that gets
	// there first carries that out without taking it for drift.
	if st.Phase == store.PhaseReady && obj.Spec.Type == TypeParity && cachesMoved(obj.Status, st) {
		st.Phase = store.PhaseApplying
	}
	if before != st.Health {
		r.m.poolHealthChanged(ctx, obj, before, st)
	}
	return st, runErr
}

// lookAgain is how soon to look at a pool again while something runs on it,
// parity saying that one of a parity pool's runs does: 0 when nothing does,
// or nothing that says how far it is. The pool's page then keeps up with
// how far that is, and soon tells that it ended, so the less it still takes
// the sooner the next look comes.
func lookAgain(st PoolStatus, parity bool) time.Duration {
	switch {
	case parity:
		var left time.Duration
		if p := st.Parity; p != nil && p.Progress != nil {
			left = time.Duration(p.Progress.MinutesLeft) * time.Minute
		}
		return min(max(left/50, time.Minute), 10*time.Minute)
	case st.Parity == nil && (st.Rebuild != nil || st.Scrub.Running):
		return 5 * time.Minute
	}
	return 0
}

// parityRunning reports whether a sync, scrub, repair or rebuild of a parity
// pool goes on.
func parityRunning(name string, state agent.PoolState) bool {
	p := state.Parity
	return p != nil && (p.Sync == "running" || p.Scrub == "running" || p.Repair == "running" ||
		slices.ContainsFunc(state.Units, func(u system.UnitState) bool { return fixUnit(name, u.Name) && unitRun(u) == "running" }))
}

// fixUnit reports whether a unit is one that rebuilds a disk of a parity
// pool.
func fixUnit(pool, unit string) bool {
	return strings.HasPrefix(unit, "racksail-snapraid-"+pool+"-fix-")
}

// parityPercent is how far a run of a parity pool's is, by what SnapRAID
// does in it: 0 while it doesn't say.
func parityPercent(p *agent.ParityReport, run string) float64 {
	if p == nil || p.Progress == nil || p.Progress.Run != run {
		return 0
	}
	return float64(p.Progress.Percent)
}

// observeCaches records where a parity pool's cache keeps its files, the
// one its plan makes, and which caches it no longer uses still hold its
// files, as ReadPool found, and which of those it couldn't look through.
// When the steps stopped before the pool was read, every cache that may
// still hold its files stays, the one it used until now included, and so
// does what was known of which couldn't be looked through.
func observeCaches(st *PoolStatus, name string, plan reconcile.Plan, state agent.PoolState, read bool) {
	current := ""
	for _, step := range plan.Steps {
		if in, ok := step.Input.(agent.EnsureDirInput); ok && step.Op == agent.EnsureDir.Name() && strings.HasSuffix(in.Path, "/.cache/"+name) {
			current = in.Path
		}
	}
	was := append(slices.Clone(st.Draining), st.Cache)
	unread := st.Unread
	if read {
		unread = state.Unread
	}
	st.Cache, st.Draining, st.Unread = current, nil, nil
	held := func(dir string) bool { return !read || slices.Contains(state.Cached, dir) }
	for _, dir := range append(was, state.Cached...) {
		if dir != "" && dir != current && held(dir) && !slices.Contains(st.Draining, dir) {
			st.Draining = append(st.Draining, dir)
			if slices.Contains(unread, dir) {
				st.Unread = append(st.Unread, dir)
			}
		}
	}
}

// Notify has a pool reconciled again when the reconcile that just ran
// learned what changes the pool's own mounts, which the next resync would
// otherwise take for drift: once a Btrfs pool's filesystem's UUID is first
// known, as after the reconcile that made the filesystem, the pool mounts
// by the UUID, whichever of its disks are there, rather than by its first
// disk; and once a cache a parity pool no longer uses holds none of its
// files, or one is found that still does, the pool leaves it or joins it.
func (r *poolReconciler) Notify(_ context.Context, before *store.Resource, applied json.RawMessage) []reconcile.Dependent {
	obj, err := Pool.Decode(before)
	if err != nil || obj.Deleted() {
		return nil
	}
	var st PoolStatus
	if err := json.Unmarshal(applied, &st); err != nil {
		return nil
	}
	switch obj.Spec.Type {
	case TypeBtrfs:
		if obj.Status.FSUUID == "" && st.FSUUID != "" {
			return []reconcile.Dependent{{ID: obj.ID, Reason: "its filesystem's UUID is known"}}
		}
	case TypeParity:
		if cachesMoved(obj.Status, st) {
			return []reconcile.Dependent{{ID: obj.ID, Reason: "what caches it no longer uses hold of its files changed"}}
		}
	}
	return nil
}

// cachesMoved reports whether the caches a parity pool no longer uses that
// still hold its files differ from those its last plan kept in the pool,
// which were what it had recorded, the cache it used until then included.
func cachesMoved(before, after PoolStatus) bool {
	kept := slices.Clone(before.Draining)
	if before.Cache != "" && before.Cache != after.Cache {
		kept = append(kept, before.Cache)
	}
	slices.Sort(kept)
	return !slices.Equal(slices.Compact(kept), slices.Sorted(slices.Values(after.Draining)))
}

func (r *poolReconciler) thresholds(ctx context.Context) SettingsSpec {
	if svc := r.m.services(); svc != nil {
		if s, err := settings(ctx, svc.Store); err == nil {
			return s
		}
	}
	return defaultSettingsSpec
}

// observePool fills a pool's status from what ReadPool found.
func observePool(st *PoolStatus, s PoolSpec, state agent.PoolState, disks []system.Disk, now time.Time, set SettingsSpec) {
	st.Mount, st.Mounted = poolMount(s.Name), state.Mounted
	if s.Type == TypeZFS {
		st.Mounted = state.Zpool != nil
	}
	if u := state.Usage; u != nil {
		st.SizeBytes, st.UsedBytes, st.FreeBytes = u.SizeBytes, u.UsedBytes, u.FreeBytes
	}
	if z := state.Zpool; z != nil {
		st.SizeBytes, st.UsedBytes, st.FreeBytes = z.AllocBytes+z.FreeBytes, z.AllocBytes, z.FreeBytes
		if state.Usage != nil {
			st.UsedBytes, st.FreeBytes = state.Usage.UsedBytes, state.Usage.FreeBytes
			st.SizeBytes = st.UsedBytes + st.FreeBytes
		}
	}
	bySerial := map[string]system.Disk{}
	for _, d := range disks {
		bySerial[d.Serial] = d
	}
	// ZFS names a disk that is gone by where it last saw it, which is how
	// the disk is replaced.
	seen := map[string]PoolDeviceStatus{}
	for _, d := range st.Devices {
		seen[d.Serial] = d
	}
	removing := ""
	if slices.ContainsFunc(state.Units, func(u system.UnitState) bool {
		return u.Name == system.PoolTaskUnit(s.Name, "remove", "") && (u.Active() || u.ActiveState == "activating")
	}) {
		removing = state.Removing
	}
	var problems []string
	missing, parity, data := 0, 0, 0
	st.Devices = nil
	for _, d := range s.Disks {
		ds := PoolDeviceStatus{Serial: d.Serial, Role: d.Role, Slot: d.Slot, State: "pending"}
		if disk, ok := bySerial[d.Serial]; ok {
			ds.Present, ds.Device = true, memberDevice(disk.ByID, d.Partition)
		}
		switch d.Role {
		case RoleParity:
			parity++
		case RoleData:
			data++
		}
		// An encrypted disk is in the pool as the volume its container
		// opens as.
		link := ds.Device
		if d.Encrypted && ds.Present {
			link = system.CryptByID(cryptName(s.Name, d.Serial))
		}
		ds.State = deviceState(s, state, ds, link, disks)
		if ds.State == "missing" || ds.State == "faulty" {
			missing++
		}
		if s.Type == TypeParity {
			mount := poolMount(memberMountName(s.Name, d.Slot))
			for _, u := range state.MemberUsage {
				if u.Mount == mount {
					ds.SizeBytes, ds.UsedBytes = u.SizeBytes, u.UsedBytes
				}
			}
		}
		if s.Type == TypeZFS {
			ds.PoolPath = zfsPath(state.Zpool, link)
			if !ds.Present {
				crypt := ""
				if d.Encrypted {
					crypt = cryptName(s.Name, d.Serial)
				}
				ds.PoolPath = zfsMissingPath(state.Zpool, d.Serial, crypt, seen[d.Serial].PoolPath)
			}
		}
		if s.Type == TypeBtrfs && ds.Present {
			for _, m := range state.Members {
				if m.Device == link && m.FSType == "btrfs" && m.UUID != "" {
					st.FSUUID = m.UUID
				}
			}
			if removing != "" && ds.Device == removing {
				ds.State = "removing"
			}
		}
		st.Devices = append(st.Devices, ds)
	}
	// What the pool can lose is what it is on its disks, when the server
	// says: a pool taken in keeps the layout it came with.
	switch {
	case state.Zpool != nil && len(state.Zpool.Vdevs) > 0:
		st.Redundancy = zpoolRedundancy(state.Zpool)
	case state.Btrfs != nil && state.Btrfs.Profiles.Data != "":
		st.Redundancy = btrfsRedundancy(state.Btrfs.Profiles)
	default:
		st.Redundancy = redundancy(s.Type, s.Layout, data, parity)
	}
	st.Rebuild = nil
	switch {
	case state.Btrfs != nil:
		p := state.Btrfs.Profiles
		st.Profiles = &p
		sc := state.Btrfs.Scrub
		st.Scrub = ScrubState{Running: sc.Running, Errors: sc.Errors}
		if !sc.StartedAt.IsZero() && !sc.Running {
			st.Scrub.Finished = sc.StartedAt
		}
		// The filesystem knows what it lost, whatever the pool's settings
		// still list.
		if state.Btrfs.MissingDevices > 0 || state.Btrfs.MissingBytes > 0 {
			problems = append(problems, "degraded")
		}
	case state.Array != nil:
		a := state.Array
		st.ArrayUUID = a.UUID
		switch a.SyncAction {
		case "resync", "recover", "reshape":
			st.Rebuild = &RebuildState{Action: a.SyncAction, Percent: a.SyncPercent}
		case "check", "repair":
			st.Scrub = ScrubState{Running: true, Percent: a.SyncPercent}
		default:
			if st.Scrub.Running {
				st.Scrub = ScrubState{Finished: now, Errors: a.MismatchSectors}
			}
		}
		if a.Degraded {
			problems = append(problems, "degraded")
		}
	case state.Zpool != nil:
		z := state.Zpool
		switch {
		case z.Scan.Function == "resilver" && z.Scan.State == "scanning":
			st.Rebuild = &RebuildState{Action: "resilver", Percent: z.Scan.Percent}
		case z.Scan.Function == "scrub":
			st.Scrub = ScrubState{Running: z.Scan.State == "scanning", Percent: z.Scan.Percent, Errors: z.Scan.Errors, Finished: z.Scan.Finished}
		}
		switch z.State {
		case "DEGRADED":
			problems = append(problems, "degraded")
		case "FAULTED", "UNAVAIL", "SUSPENDED":
			problems = append(problems, "faulted")
		}
		if z.Errors > 0 {
			problems = append(problems, "data_errors")
		}
	}
	if p := state.Parity; p != nil {
		r := *p
		if prev := st.Parity; prev != nil && (r.Sync == "running" || r.Scrub == "running" || r.Repair == "running") {
			// SnapRAID isn't asked while one of the pool's runs holds its
			// lock, so the damaged blocks it last counted stay counted
			// until the run ends.
			r.Errors = prev.Errors
		}
		if !parityRunning(s.Name, state) {
			// What a run that was killed noted of how far it was.
			r.Progress = nil
		}
		st.Parity = &r
		switch {
		case r.Building:
			// What was built before was given up.
			st.ParityBuilt = false
		case (r.Synced || r.Built) && r.Sync != "running":
			st.ParityBuilt = true
		}
		switch {
		case r.Unreadable:
			problems = append(problems, "parity_unreadable")
		case r.Sync == "failed" && r.Full:
			problems = append(problems, "parity_full")
		case r.Sync == "failed":
			problems = append(problems, "sync_failed")
		}
		if r.Errors > 0 {
			problems = append(problems, "parity_errors")
		}
		st.Scrub = ScrubState{Running: r.Scrub == "running", Percent: parityPercent(&r, "scrub"), Errors: r.Errors, Finished: st.Scrub.Finished}
		for _, u := range state.Units {
			// One that found damaged blocks came to its end too.
			if u.Name == system.SnapraidUnitName(s.Name, "scrub", "service") && r.Scrub != "running" && !u.FinishedAt.IsZero() && (u.ExitStatus == 0 || u.ExitStatus == 1 && r.Errors > 0) {
				st.Scrub.Finished = u.FinishedAt
			}
		}
	}
	st.Mover = ""
	for _, u := range state.Units {
		switch {
		case u.Name == system.MoverUnitName(s.Name, "service"):
			st.Mover = unitRun(u)
		case u.Name == system.PoolTaskUnit(s.Name, "balance", "") && unitRun(u) == "running":
			st.Rebuild = &RebuildState{Action: "balance"}
		case u.Name == system.PoolTaskUnit(s.Name, "remove", "") && unitRun(u) == "running":
			st.Rebuild = &RebuildState{Action: "remove"}
		case fixUnit(s.Name, u.Name) && unitRun(u) == "running":
			// A oneshot service is activating, not active, while it runs.
			st.Rebuild = &RebuildState{Action: "fix", Percent: parityPercent(st.Parity, "fix")}
		case u.Name == system.PoolTaskUnit(s.Name, "scrub", "") && u.Failed():
			problems = append(problems, "scrub_failed")
		case u.Name == system.PoolTaskUnit(s.Name, "balance", "") && u.Failed():
			problems = append(problems, "balance_failed")
		case u.Name == system.PoolTaskUnit(s.Name, "remove", "") && u.Failed() && removalPending(s, state):
			problems = append(problems, "remove_failed")
		}
	}
	rebuilding := state.Parity != nil && len(state.Parity.Rebuilding) > 0
	if rebuilding {
		// Until the rebuild ended well, what it rebuilds is only in the
		// parity, and the pool's syncs and scrubs wait for it.
		if st.Rebuild == nil {
			st.Rebuild = &RebuildState{Action: "fix"}
			if !state.Parity.Unreadable {
				problems = append(problems, "rebuild_waiting")
			}
		}
	}
	if b := state.Btrfs; b != nil && b.MultipleProfiles && st.Rebuild == nil {
		problems = append(problems, "mixed_profiles")
	}
	if st.Mover == "failed" {
		problems = append(problems, "mover_failed")
	}
	if len(st.Draining) > 0 {
		problems = append(problems, "cache_draining")
	}
	if len(st.Unread) > 0 {
		problems = append(problems, "cache_unreadable")
	}
	if st.Scrub.Errors > 0 && !slices.Contains(problems, "parity_errors") {
		problems = append(problems, "scrub_errors")
	}
	if missing > 0 {
		problems = append(problems, "disks_missing")
	}
	if !st.Mounted {
		problems = append(problems, "not_mounted")
	}
	if s.ReadOnly {
		problems = append(problems, "read_only")
	}
	if st.SizeBytes > 0 && st.UsedBytes*100 >= int64(set.CapacityWarnPercent)*st.SizeBytes {
		problems = append(problems, "nearly_full")
	}
	st.Problems = problems
	switch {
	case !st.Mounted || slices.Contains(problems, "faulted") || missing > st.Redundancy:
		st.Health = HealthFailing
	case missing > 0 || rebuilding || slices.ContainsFunc(problems, func(p string) bool {
		// Files a failed mover leaves on the cache are only as safe as the
		// cache until it runs again, as are those of a cache the pool no
		// longer uses that can't be looked through, which may never reach
		// the disks; chunks a Btrfs pool wrote while it ran without a disk
		// keep fewer copies until they are converted. A failed removal
		// leaves the disk in the pool with its data, which only needs
		// saying.
		return slices.Contains([]string{"degraded", "data_errors", "sync_failed", "parity_full", "parity_unreadable", "parity_errors", "scrub_errors", "mover_failed", "cache_unreadable", "mixed_profiles", "rebuild_waiting"}, p)
	}):
		st.Health = HealthDegraded
	default:
		st.Health = HealthHealthy
	}
	if st.SizeBytes > 0 {
		st.Usage = addSample(st.Usage, UsageSample{Time: now, UsedBytes: st.UsedBytes, SizeBytes: st.SizeBytes})
		st.Forecast = forecast(st.Usage, now)
	}
}

// deviceState says how a pool has one of its disks now, which is in the
// pool as the device link names.
func deviceState(s PoolSpec, state agent.PoolState, ds PoolDeviceStatus, link string, disks []system.Disk) string {
	if !ds.Present {
		return "missing"
	}
	kernel := ""
	if d, ok := system.FindDevice(disks, link); ok {
		kernel = d.Path()
	}
	for _, m := range state.Members {
		if m.Device == link && m.Present {
			kernel = m.Kernel
		}
	}
	switch s.Type {
	case TypeBtrfs:
		if state.Btrfs != nil && slices.Contains(state.Btrfs.Devices, kernel) {
			return "online"
		}
	case TypeMD:
		if state.Array != nil {
			for _, m := range state.Array.Members {
				if m.Device == kernel {
					switch m.State {
					case "active":
						return "online"
					case "spare", "rebuilding", "faulty":
						return m.State
					}
				}
			}
		}
	case TypeZFS:
		if state.Zpool != nil {
			for _, v := range state.Zpool.Vdevs {
				for _, d := range v.Devices {
					if d.Path == kernel || zfsDeviceIs(d.Path, link) {
						switch d.State {
						case "ONLINE", "DEGRADED":
							return "online"
						case "UNAVAIL", "REMOVED":
							return "missing"
						}
						return "faulty"
					}
				}
			}
		}
	case TypeParity:
		mount := poolMount(memberMountName(s.Name, ds.Slot))
		if slices.ContainsFunc(state.MemberUsage, func(u system.FSUsage) bool { return u.Mount == mount }) {
			return "online"
		}
		if ds.Role == RoleParity && s.ReadOnly {
			return "pending"
		}
	}
	return "pending"
}

// removalPending reports whether a Btrfs pool still has the disk its last
// removal was for, which a failed removal leaves where it was.
func removalPending(s PoolSpec, state agent.PoolState) bool {
	if state.Removing == "missing" {
		return state.Btrfs == nil || state.Btrfs.MissingDevices > 0 || state.Btrfs.MissingBytes > 0
	}
	return state.Removing != "" && slices.ContainsFunc(state.Members, func(m agent.MemberState) bool { return m.Device == state.Removing })
}

// zfsMissingPath is how a ZFS pool names a disk that is gone: as it was
// named when it was there, or as the pool lists a device it can't reach
// that the disk's link under /dev/disk/by-id, which ends in its serial,
// names, or for an encrypted disk a link of the volume its container
// opened as, which ends in that volume's name.
func zfsMissingPath(z *system.ZPool, serial, crypt, before string) string {
	if before != "" || z == nil {
		return before
	}
	for _, v := range z.Vdevs {
		for _, d := range v.Devices {
			base, _, _ := strings.Cut(path.Base(d.Path), "-part")
			if d.State != "ONLINE" && (strings.HasSuffix(base, "_"+serial) || crypt != "" && strings.HasSuffix(path.Base(d.Path), "-"+crypt)) {
				return d.Path
			}
		}
	}
	return ""
}

// zfsDeviceIs reports whether a ZFS pool's name for a device is the device
// a link under /dev/disk names: the link or a partition of it, or, for the
// volume an encrypted disk's container opens as, the volume under
// /dev/mapper or any of the links udev keeps for it, all of which end in
// its name, as zpool import -d /dev/disk/by-id may name it by its dm-uuid
// link rather than its dm-name one.
func zfsDeviceIs(p, link string) bool {
	if link == "" {
		return false
	}
	if p == link || strings.HasPrefix(p, link+"-part") {
		return true
	}
	name, ok := system.CryptName(link)
	return ok && (p == "/dev/mapper/"+name || strings.HasPrefix(p, system.DiskByIDDir+"/") && strings.HasSuffix(p, "-"+name))
}

// zfsPath is how a ZFS pool names a device.
func zfsPath(z *system.ZPool, device string) string {
	if z == nil || device == "" {
		return device
	}
	for _, v := range z.Vdevs {
		for _, d := range v.Devices {
			if zfsDeviceIs(d.Path, device) {
				return d.Path
			}
		}
	}
	return device
}

func unitRun(u system.UnitState) string {
	switch {
	case u.Active() || u.ActiveState == "activating":
		return "running"
	case u.Failed():
		return "failed"
	}
	return "idle"
}

// poolProblems say what a pool's problems are, in English.
var poolProblems = map[string]string{
	"not_mounted":       "The pool isn't mounted.",
	"faulted":           "The pool has lost its data's redundancy and can't keep it.",
	"degraded":          "The pool runs without all its redundancy.",
	"disks_missing":     "Disks of the pool are missing or failed.",
	"data_errors":       "The pool found errors in its data.",
	"sync_failed":       "The last parity sync failed.",
	"parity_full":       "The parity disks have no room for the parity of all the files, so the last sync failed. Sparse files, such as virtual machines' disk images, count at their full size, and many small files take more parity than they hold. Use larger parity disks, move files off the fullest data disk, or name the folders of files that change all the time, such as disk images, in Left out of parity under Advanced in the pool's settings.",
	"parity_unreadable": "SnapRAID can't read its list of the pool's files on any of the pool's disks, so the parity can't be brought up to date, and can't give back the files of a disk that fails. Build parity from scratch on the pool's page. A list damaged on every disk points to the server's memory, so test that first.",
	"rebuild_waiting":   "A disk's rebuild from parity hasn't finished and isn't running. Until it has finished, the pool's parity isn't brought up to date. If its job failed, retry it from the job's page.",
	"parity_errors":     "SnapRAID found damaged blocks. The pool's page lists the files they belong to, and Repair damaged files there rewrites them from parity.",
	"scrub_errors":      "The last scrub found errors.",
	"scrub_failed":      "The last scrub failed.",
	"balance_failed":    "The last change of the pool's layout failed, so part of its data keeps the old one.",
	"remove_failed":     "Taking a disk out failed, so it stays in the pool with what it holds.",
	"mixed_profiles":    "Part of the pool's data keeps fewer copies than its layout, as what it wrote while it ran without a disk does, until its layout is converted again.",
	"mover_failed":      "The cache's mover failed, so new files stay on the cache until it runs again.",
	"cache_draining":    "A cache the pool no longer uses still holds some of its files, which the pool keeps showing until the mover has moved them onto its disks.",
	"cache_unreadable":  "A cache the pool no longer uses couldn't be read in full, so the pool keeps it until it can be. Check the disks of the pool it is on.",
	"nearly_full":       "The pool is nearly full.",
	"read_only":         "The pool is read-only until you make it writable.",
}

func poolProblemMessage(st PoolStatus) string {
	for _, p := range st.Problems {
		if p == "read_only" || p == "nearly_full" || p == "cache_draining" {
			continue
		}
		if msg, ok := poolProblems[p]; ok {
			return msg
		}
	}
	return "The pool needs attention."
}

// poolHealthChanged publishes what changed of a pool's health.
func (m *Module) poolHealthChanged(ctx context.Context, obj *store.Object[PoolSpec, PoolStatus], before string, st PoolStatus) {
	svc := m.services()
	if svc == nil || svc.Events == nil || before == "" {
		return
	}
	data, _ := json.Marshal(PoolHealthEvent{Name: obj.Spec.Name, Type: obj.Spec.Type, Health: st.Health, Was: before, Problems: st.Problems})
	ev := events.Event{Subject: obj.ID, Kind: Pool.Name(), Scope: store.ServerScope(), Data: data}
	switch st.Health {
	case HealthFailing:
		ev.Type, ev.Severity, ev.Message = EventPoolFailing, events.SeverityCritical, "The pool "+obj.Spec.Name+" is failing: "+poolProblemMessage(st)
	case HealthDegraded:
		ev.Type, ev.Severity, ev.Message = EventPoolDegraded, events.SeverityError, "The pool "+obj.Spec.Name+" is degraded: "+poolProblemMessage(st)
	case HealthHealthy:
		if before != HealthDegraded && before != HealthFailing {
			return
		}
		ev.Type, ev.Severity, ev.Message = EventPoolHealthy, events.SeverityInfo, "The pool "+obj.Spec.Name+" is healthy again."
	default:
		return
	}
	if err := svc.Events.Publish(ctx, ev); err != nil && svc.Log != nil {
		svc.Log.Warn("publishing a pool's health", "pool", obj.ID, "error", err)
	}
}

// PlanAction implements reconcile.ActionPlanner.
func (r *poolReconciler) PlanAction(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	obj, err := Pool.Decode(req.Resource)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	s := obj.Spec
	ms, err := members(obj, req.Facts)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	notFor := func(reason string) error { return ErrNotForType.New("type", s.Type, "reason", reason) }
	// A parity pool's syncs and scrubs wait for a disk's rebuild.
	rebuilding := s.Type == TypeParity && obj.Status.Parity != nil && len(obj.Status.Parity.Rebuilding) > 0
	switch req.Action {
	case "scrub":
		if s.ReadOnly {
			return reconcile.ActionPlan{}, ErrPoolReadOnly.New("pool", s.Name)
		}
		if rebuilding {
			return reconcile.ActionPlan{}, ErrBusy.New("pool", s.Name, "reason", "a disk is being rebuilt from parity, and the pool is scrubbed once it is")
		}
		return steps(agent.StartPoolRun.Titled("Scrub "+s.Name, agent.PoolRunInput{Pool: s.Name, Run: "scrub", Parity: s.Type == TypeParity}))
	case "sync":
		if s.Type != TypeParity || !slices.ContainsFunc(ms, func(m member) bool { return m.Role == RoleParity }) {
			return reconcile.ActionPlan{}, notFor("only a parity pool with parity disks syncs")
		}
		if s.ReadOnly {
			return reconcile.ActionPlan{}, ErrPoolReadOnly.New("pool", s.Name)
		}
		if rebuilding {
			return reconcile.ActionPlan{}, ErrBusy.New("pool", s.Name, "reason", "a disk is being rebuilt from parity, and its parity is brought up to date once it is")
		}
		return steps(agent.StartPoolRun.Titled("Sync the parity of "+s.Name, agent.PoolRunInput{Pool: s.Name, Run: "sync", Parity: true}))
	case "repair":
		return planRepair(obj, ms, rebuilding)
	case "build_parity":
		return planBuildParity(req, obj, ms)
	case "run_mover":
		if s.Cache == nil && len(obj.Status.Draining) == 0 {
			return reconcile.ActionPlan{}, notFor("the pool has no cache")
		}
		return steps(agent.StartPoolRun.Titled("Run the mover of "+s.Name, agent.PoolRunInput{Pool: s.Name, Run: "move"}))
	case "balance":
		var in BalanceInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		if s.Type != TypeBtrfs {
			return reconcile.ActionPlan{}, notFor("only a Btrfs pool changes its layout in place")
		}
		if s.ReadOnly {
			return reconcile.ActionPlan{}, ErrPoolReadOnly.New("pool", s.Name)
		}
		data := len(devicesOf(ms, RoleData))
		if minimum, ok := minDisks(TypeBtrfs, in.Layout); !ok || data < minimum {
			return reconcile.ActionPlan{}, notFor(fmt.Sprintf("the %s layout needs at least %d disks", in.Layout, minimum))
		}
		s.Layout = in.Layout
		return withSpec(s, agent.StartPoolTask.Titled("Convert "+s.Name+" to "+in.Layout, agent.PoolTaskInput{Pool: s.Name, Task: "balance", Profiles: btrfsProfiles(in.Layout, data)}))
	case "add_disk":
		return r.planAddDisk(ctx, req, obj, ms)
	case "remove_disk":
		return r.planRemoveDisk(req, obj, ms)
	case "replace_disk":
		return r.planReplaceDisk(ctx, req, obj, ms)
	case "make_writable":
		var in ConfirmInput
		if err := decodeInput(req.Input, &in); err != nil {
			return reconcile.ActionPlan{}, err
		}
		if in.Confirm != s.Name {
			return reconcile.ActionPlan{}, ErrConfirm.New("expected", s.Name)
		}
		if !s.ReadOnly {
			return reconcile.ActionPlan{}, ErrPoolWritable.New("pool", s.Name)
		}
		s.ReadOnly = false
		return withSpec(s)
	}
	return reconcile.ActionPlan{}, notFor("there is no action " + req.Action)
}

// planRepair plans the repair of the blocks a parity pool's sync or scrub
// found damaged, which a job then follows. SnapRAID needs every disk for
// it, and parity that was built; while a disk is rebuilt, the repair waits
// as the pool's syncs do.
func planRepair(obj *store.Object[PoolSpec, PoolStatus], ms []member, rebuilding bool) (reconcile.ActionPlan, error) {
	s, p := obj.Spec, obj.Status.Parity
	switch {
	case s.Type != TypeParity || !slices.ContainsFunc(ms, func(m member) bool { return m.Role == RoleParity }):
		return reconcile.ActionPlan{}, ErrNotForType.New("type", s.Type, "reason", "only a parity pool with parity disks repairs damaged blocks from its parity")
	case s.ReadOnly:
		return reconcile.ActionPlan{}, ErrPoolReadOnly.New("pool", s.Name)
	case rebuilding:
		return reconcile.ActionPlan{}, ErrBusy.New("pool", s.Name, "reason", "a disk is being rebuilt from parity, and damaged blocks are repaired once it is")
	case p != nil && p.Repair == "running":
		return reconcile.ActionPlan{}, ErrBusy.New("pool", s.Name, "reason", "a repair runs already")
	case !obj.Status.ParityBuilt:
		return reconcile.ActionPlan{}, ErrBusy.New("pool", s.Name, "reason", "its parity isn't built yet, and only built parity repairs anything")
	}
	if i := slices.IndexFunc(ms, func(m member) bool { return m.Device == "" }); i >= 0 {
		return reconcile.ActionPlan{}, ErrBusy.New("pool", s.Name, "reason", "the disk "+ms[i].Serial+" isn't in the server, and a repair needs every disk. Replace it first, which rebuilds its files from parity")
	}
	if p != nil && p.Unreadable {
		return reconcile.ActionPlan{}, ErrUnreadable.New("pool", s.Name)
	}
	if p == nil || p.Errors == 0 {
		return reconcile.ActionPlan{}, ErrNoDamage.New("pool", s.Name)
	}
	if renamedSinceSync(p) {
		return reconcile.ActionPlan{}, ErrSyncFirst.New("pool", s.Name)
	}
	return steps(agent.StartPoolTask.Titled("Repair the damaged files of "+s.Name+" from its parity", agent.PoolTaskInput{Pool: s.Name, Task: "repair"}))
}

// planBuildParity plans giving up what a parity pool's parity holds and
// building it anew from every file as it is. It takes every disk of the
// pool: one that isn't there has its files in the parity alone, as does one
// being rebuilt, unless SnapRAID can't read its list of the pool's files
// any more, when the parity gives back nothing.
func planBuildParity(req reconcile.ActionRequest, obj *store.Object[PoolSpec, PoolStatus], ms []member) (reconcile.ActionPlan, error) {
	var in ConfirmInput
	if err := decodeInput(req.Input, &in); err != nil {
		return reconcile.ActionPlan{}, err
	}
	s, p := obj.Spec, obj.Status.Parity
	if p == nil {
		p = &agent.ParityReport{}
	}
	busy := func(reason string) (reconcile.ActionPlan, error) {
		return reconcile.ActionPlan{}, ErrBusy.New("pool", s.Name, "reason", reason)
	}
	switch {
	case s.Type != TypeParity || !slices.ContainsFunc(ms, func(m member) bool { return m.Role == RoleParity }):
		return reconcile.ActionPlan{}, ErrNotForType.New("type", s.Type, "reason", "only a parity pool with parity disks has parity to build")
	case in.Confirm != s.Name:
		return reconcile.ActionPlan{}, ErrConfirm.New("expected", s.Name)
	case s.ReadOnly:
		return reconcile.ActionPlan{}, ErrPoolReadOnly.New("pool", s.Name)
	}
	if i := slices.IndexFunc(ms, func(m member) bool { return m.Device == "" }); i >= 0 {
		if p.Unreadable {
			return busy("the disk " + ms[i].Serial + " isn't in the server, and parity is built from every disk of the pool. Replace it first")
		}
		return busy("the disk " + ms[i].Serial + " isn't in the server, and only the parity there is can give back what it held. Replace it first, which does that")
	}
	switch {
	case len(p.Rebuilding) > 0 && !p.Unreadable:
		return busy("a disk is being rebuilt from the parity there is")
	case p.Sync == "running":
		return busy("its parity is being brought up to date")
	case p.Scrub == "running":
		return busy("its data is being checked against its parity")
	case p.Repair == "running":
		return busy("its damaged files are being repaired from its parity")
	}
	return steps(
		agent.ResetParity.Titled("Give up the parity of "+s.Name, agent.PoolNameInput{Pool: s.Name}),
		agent.StartPoolRun.Titled("Build the parity of "+s.Name+" from every file on its disks", agent.PoolRunInput{Pool: s.Name, Run: "sync", Parity: true}))
}

// renamedSinceSync reports whether the last repair renamed files it
// couldn't repair, and nothing found damage since. Their blocks stay marked
// until a sync takes the files for deleted, and a repair before then can
// give back no more of them: SnapRAID's fix may only make them again from
// parity under their own names, and rename them over the files it renamed
// before.
func renamedSinceSync(p *agent.ParityReport) bool {
	r := p.Repaired
	if r == nil || r.Stopped || r.Failed != "" || r.Unrecoverable.Count == 0 {
		return false
	}
	return p.Damaged == nil || !p.Damaged.Checked.After(r.Finished)
}

func steps(s ...agent.Step) (reconcile.ActionPlan, error) {
	return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: s}}, nil
}

func withSpec(spec PoolSpec, s ...agent.Step) (reconcile.ActionPlan, error) {
	raw, err := json.Marshal(spec)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	return reconcile.ActionPlan{Spec: raw, Plan: reconcile.Plan{Steps: s}}, nil
}

// newDisk checks a disk joining a pool: in the server, and in no pool.
func newDisk(ctx context.Context, rd store.Reader, facts system.MachineFacts, serial string) (system.DiskFact, error) {
	f, err := poolFact(facts, serial)
	if err != nil {
		return system.DiskFact{}, err
	}
	p, err := poolOfDisk(ctx, rd, serial)
	if err != nil {
		return system.DiskFact{}, err
	}
	if p != nil {
		return system.DiskFact{}, ErrDiskInPool.New("serial", serial, "pool", p.Spec.Name)
	}
	return f, nil
}

func (r *poolReconciler) planAddDisk(ctx context.Context, req reconcile.ActionRequest, obj *store.Object[PoolSpec, PoolStatus], ms []member) (reconcile.ActionPlan, error) {
	var in AddDiskInput
	if err := decodeInput(req.Input, &in); err != nil {
		return reconcile.ActionPlan{}, err
	}
	s := obj.Spec
	if in.Confirm != in.Serial {
		return reconcile.ActionPlan{}, ErrConfirm.New("expected", in.Serial)
	}
	if s.ReadOnly {
		return reconcile.ActionPlan{}, ErrPoolReadOnly.New("pool", s.Name)
	}
	if in.Role == "" {
		in.Role = RoleData
	}
	f, err := newDisk(ctx, req.Read, req.Facts, in.Serial)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	notFor := func(reason string) error { return ErrNotForType.New("type", s.Type, "reason", reason) }
	if in.Role == RoleParity && s.Type != TypeParity || in.Role == RoleSpare && s.Type != TypeMD {
		return reconcile.ActionPlan{}, notFor("the disk's role isn't one this pool has")
	}
	// An encrypted pool's reconcile encrypts the disk with its key, and a
	// Btrfs or ZFS pool taken in formats the disks that join it.
	disk := PoolDisk{Serial: in.Serial, Role: in.Role, Encrypted: s.EncryptionKey != "", Joined: takenIn(s)}
	s.Disks = append(s.Disks, disk)
	if s.Type == TypeParity {
		s.Disks = defaultSlots(s.Disks)
	}
	dev := f.ByID
	data := len(devicesOf(ms, RoleData))
	var st []agent.Step
	switch s.Type {
	case TypeBtrfs, TypeZFS:
		if disk.Encrypted {
			dev = system.CryptByID(cryptName(s.Name, in.Serial))
		}
		join, err := joinSteps(obj, in.Serial, dev)
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		if joinsLater(s) {
			return withLater(s, join)
		}
		st = join
	case TypeMD:
		st = append(st, agent.ChangeArray.Titled("Add the disk "+in.Serial+" to "+s.Name, agent.ChangeArrayInput{Name: s.Name, Action: "add", Device: dev}))
		if in.Role == RoleData {
			st = append(st, agent.ChangeArray.Titled("Grow the array of "+s.Name, agent.ChangeArrayInput{Name: s.Name, Action: "grow", Devices: data + 1}))
		}
	case TypeParity:
		if in.Role == RoleParity && !obj.Status.ParityBuilt && slices.ContainsFunc(obj.Spec.Disks, func(d PoolDisk) bool { return d.Role == RoleParity }) {
			// The first build covers the parity disks the pool had as it
			// began, and SnapRAID won't sync a level it didn't build.
			return reconcile.ActionPlan{}, ErrBusy.New("pool", s.Name, "reason", "its parity is being built for the first time, and a parity disk that joins before that is done isn't built with it. Add this one once the parity is built")
		}
		if level, ok := newParityLevel(obj, ms, in.Role); ok {
			// The parity of a pool whose parity was built is synced, not
			// built again, so a new level is built from the data by a job,
			// and the pool's syncs wait for it.
			st = append(st, agent.HoldForRebuild.Titled("Hold the syncs of "+s.Name+" until the parity on "+in.Serial+" is built", agent.RebuildInput{Pool: s.Name, Disk: level}))
		}
	}
	return withSpec(s, st...)
}

// newParityLevel is the parity level a disk added to a parity pool in the
// role given builds, by SnapRAID's name, when the pool's parity was built:
// syncs only bring the levels it has up to date. A pool whose parity was
// never built builds all of it at once.
func newParityLevel(obj *store.Object[PoolSpec, PoolStatus], ms []member, role string) (string, bool) {
	if obj.Spec.Type != TypeParity || role != RoleParity || !obj.Status.ParityBuilt {
		return "", false
	}
	n := 0
	for _, m := range ms {
		if m.Role == RoleParity {
			n++
		}
	}
	level := system.SnapraidParityLevel(n)
	return level, level != ""
}

// takenIn reports whether a pool is a Btrfs or ZFS pool taken in, whose
// disks that join it later the pool formats.
func takenIn(s PoolSpec) bool {
	return s.Import != nil && (s.Type == TypeBtrfs || s.Type == TypeZFS)
}

// joinsLater reports whether a disk joins a pool only after the pool's
// reconcile, as for a Btrfs or ZFS pool whose disks are encrypted: the
// reconcile makes the disk's container and opens it with the pool's key,
// which a change's own steps never carry, as they are kept with the
// change, and Btrfs or ZFS takes in the volume it opens as once it is
// there. The action's panel side then puts the disk in.
func joinsLater(s PoolSpec) bool {
	return (s.Type == TypeBtrfs || s.Type == TypeZFS) && s.EncryptionKey != ""
}

// withLater is withSpec for an action whose steps run after the pool's
// reconcile, from the action's panel side: the preview says what they do.
func withLater(spec PoolSpec, later []agent.Step) (reconcile.ActionPlan, error) {
	plan, err := withSpec(spec)
	if err != nil {
		return plan, err
	}
	plan.Plan.Effects, err = agent.PlannedEffects(later)
	return plan, err
}

// joinSteps put a disk in a Btrfs or ZFS pool, by the device that holds
// its part of the pool: the disk, or the volume its container opens as.
func joinSteps(obj *store.Object[PoolSpec, PoolStatus], serial, dev string) ([]agent.Step, error) {
	s := obj.Spec
	switch s.Type {
	case TypeBtrfs:
		return []agent.Step{agent.ReplaceBtrfsDevice.Titled("Add the disk "+serial+" to "+s.Name, agent.BtrfsReplaceInput{Mount: poolMount(s.Name), Device: dev})}, nil
	case TypeZFS:
		switch s.Layout {
		case "single":
			return []agent.Step{agent.ChangeZpool.Titled("Add the disk "+serial+" to "+s.Name, agent.ChangeZpoolInput{Name: s.Name, Action: "add", Vdev: system.ZVdevSpec{Type: "disk", Devices: []string{dev}}})}, nil
		case "mirror":
			first := ""
			for _, d := range obj.Status.Devices {
				if d.PoolPath != "" && d.State == "online" && d.Serial != serial {
					first = d.PoolPath
					break
				}
			}
			if first == "" {
				return nil, ErrNotForType.New("type", s.Type, "reason", "the mirror has no working disk to copy onto the new one")
			}
			return []agent.Step{agent.ChangeZpool.Titled("Mirror "+s.Name+" onto the disk "+serial, agent.ChangeZpoolInput{Name: s.Name, Action: "attach", Device: first, With: dev})}, nil
		default:
			return []agent.Step{agent.ChangeZpool.Titled("Widen the "+s.Layout+" group of "+s.Name, agent.ChangeZpoolInput{Name: s.Name, Action: "attach", Device: s.Layout + "-0", With: dev})}, nil
		}
	}
	return nil, nil
}

func (r *poolReconciler) planRemoveDisk(req reconcile.ActionRequest, obj *store.Object[PoolSpec, PoolStatus], ms []member) (reconcile.ActionPlan, error) {
	var in RemoveDiskInput
	if err := decodeInput(req.Input, &in); err != nil {
		return reconcile.ActionPlan{}, err
	}
	s := obj.Spec
	if in.Confirm != s.Name {
		return reconcile.ActionPlan{}, ErrConfirm.New("expected", s.Name)
	}
	if s.ReadOnly {
		return reconcile.ActionPlan{}, ErrPoolReadOnly.New("pool", s.Name)
	}
	i := slices.IndexFunc(ms, func(m member) bool { return m.Serial == in.Serial })
	if i < 0 {
		return reconcile.ActionPlan{}, ErrDiskMissing.New("serial", in.Serial)
	}
	gone := ms[i]
	notFor := func(reason string) error { return ErrNotForType.New("type", s.Type, "reason", reason) }
	if s.Type == TypeParity {
		// Each file of a parity pool lives on one data disk, and SnapRAID's
		// content files list every data disk it knows, so a data disk only
		// leaves by being replaced. SnapRAID numbers its parity levels in
		// order and only gives up the highest, which keeps the others where
		// they are.
		if gone.Role != RoleParity {
			return reconcile.ActionPlan{}, notFor("its data disks hold the pool's files, so a data disk leaves only by being replaced")
		}
		last := ""
		for _, d := range s.Disks {
			if d.Role == RoleParity {
				last = d.Serial
			}
		}
		if gone.Serial != last {
			return reconcile.ActionPlan{}, notFor("SnapRAID only gives up its highest parity level, so take out the last parity disk or replace this one")
		}
	}
	s.Disks = slices.DeleteFunc(slices.Clone(s.Disks), func(d PoolDisk) bool { return d.Serial == in.Serial })
	left := 0
	for _, d := range s.Disks {
		if d.Role == RoleData {
			left++
		}
	}
	if gone.Role == RoleData {
		if minimum, ok := minDisks(s.Type, s.Layout); left == 0 || ok && left < minimum {
			return reconcile.ActionPlan{}, notFor("the pool would have too few disks for its layout")
		}
	}
	var st []agent.Step
	switch s.Type {
	case TypeBtrfs:
		// The disk stays in the pool's settings until Btrfs has moved what
		// it holds and let it go, which the removal's job follows; it closes
		// an encrypted disk's container once the disk is out.
		task, err := btrfsRemoval(obj, ms, gone, nil)
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		title := "Move the data off " + in.Serial + " and take it out of " + s.Name
		if task.Before.Metadata != "" {
			title = "Convert the metadata of " + s.Name + " to " + task.Before.Metadata + ", move the data off " + in.Serial + " and take it out"
		}
		return steps(agent.StartPoolTask.Titled(title, task))
	case TypeMD:
		switch {
		case gone.Role == RoleSpare && gone.Device != "":
			st = append(st, agent.ChangeArray.Titled("Take the spare "+in.Serial+" out of "+s.Name, agent.ChangeArrayInput{Name: s.Name, Action: "remove", Device: gone.Device}))
		case gone.Role == RoleData && s.Layout == "raid1" && gone.Device != "":
			// Without closing its place, the mirror would wait for a disk
			// to take it and count itself degraded.
			st = append(st,
				agent.ChangeArray.Titled("Take "+in.Serial+" out of the mirror "+s.Name, agent.ChangeArrayInput{Name: s.Name, Action: "remove", Device: gone.Device}),
				agent.ChangeArray.Titled("Close the place "+in.Serial+" left in "+s.Name, agent.ChangeArrayInput{Name: s.Name, Action: "grow", Devices: left}))
		default:
			return reconcile.ActionPlan{}, notFor("an mdadm array only gives up a spare or a disk of a mirror with more than two; replace a member instead")
		}
	case TypeZFS:
		return reconcile.ActionPlan{}, notFor("a ZFS pool keeps its disks; replace a disk instead")
	case TypeParity:
		// A level being built when the pool gives it up isn't built any
		// more, and the pool's syncs don't wait for it.
		st = append(st, agent.ForgetRebuild.Titled("Stop holding the syncs of "+s.Name+" for the parity on "+in.Serial, agent.RebuildInput{Pool: s.Name, Disk: snapraidName(obj.Spec.Disks, gone.Slot)}))
		if gone.Encrypted {
			// The pool's reconcile unmounts the disk; its container closes
			// first, which unmounting it lets happen.
			st = append(st,
				agent.RemovePoolMount.Titled("Unmount the disk "+gone.Slot+" of "+s.Name, agent.MountNameInput{Name: memberMountName(s.Name, gone.Slot)}),
				agent.CloseEncryptedDisk.Titled("Close the encrypted disk "+in.Serial, agent.CryptNameInput{Name: cryptName(s.Name, in.Serial)}))
		}
	}
	return withSpec(s, st...)
}

// btrfsRemoval checks that a Btrfs pool can let a disk go, with another
// joining it when the disk is replaced, and says how Btrfs takes it out:
// the metadata of a pool left with fewer disks than it keeps copies on is
// converted first, and what the pool wrote with fewer copies while it ran
// without a disk is converted back to its profiles once the disk is out.
func btrfsRemoval(obj *store.Object[PoolSpec, PoolStatus], ms []member, gone member, joining *system.DiskFact) (agent.PoolTaskInput, error) {
	s, st := obj.Spec, obj.Status
	notFor := func(reason string) error { return ErrNotForType.New("type", s.Type, "reason", reason) }
	if !st.Mounted {
		return agent.PoolTaskInput{}, ErrNotMounted.New("pool", s.Name)
	}
	if st.Rebuild != nil {
		return agent.PoolTaskInput{}, ErrBusy.New("pool", s.Name, "reason", busyReason(st.Rebuild.Action))
	}
	data := 0
	var sizes []int64
	for _, m := range ms {
		if m.Role != RoleData {
			continue
		}
		data++
		if m.Serial != gone.Serial && m.Device != "" {
			sizes = append(sizes, m.Fact.SizeBytes)
		}
	}
	if joining != nil {
		sizes = append(sizes, joining.SizeBytes)
	}
	have := btrfsProfiles(s.Layout, data)
	if p := st.Profiles; p != nil && p.Data != "" {
		have = *p
	}
	target, ok := btrfsTarget(have, len(sizes))
	if !ok {
		return agent.PoolTaskInput{}, notFor(fmt.Sprintf("its data is kept as %s, which needs %d disks; change its layout first", have.Data, system.BtrfsMinDevices(have.Data)))
	}
	dev := gone.Device
	if dev == "" {
		dev = "missing"
		if system.BtrfsTolerance(have.Data) == 0 {
			return agent.PoolTaskInput{}, ErrNoCopy.New("pool", s.Name, "serial", gone.Serial)
		}
	}
	if used := st.UsedBytes; used > 0 {
		need := used + btrfsHeadroom(used)
		if room := system.BtrfsUsable(sizes, target.Data); room < need {
			return agent.PoolTaskInput{}, ErrNoRoom.New("pool", s.Name, "room", humanBytes(room), "need", humanBytes(need))
		}
	}
	task := agent.PoolTaskInput{Pool: s.Name, Task: "remove", Device: dev, Profiles: target}
	if target.Metadata != have.Metadata {
		task.Before = system.BtrfsProfiles{Metadata: target.Metadata}
	}
	return task, nil
}

// busyReason says what a pool is busy with.
func busyReason(action string) string {
	switch action {
	case "remove":
		return "a disk is being taken out"
	case "balance":
		return "its layout is being converted"
	case "resilver", "recover", "resync", "reshape", "fix":
		return "it is rebuilding"
	}
	return "it is busy with " + action
}

func (r *poolReconciler) planReplaceDisk(ctx context.Context, req reconcile.ActionRequest, obj *store.Object[PoolSpec, PoolStatus], ms []member) (reconcile.ActionPlan, error) {
	var in ReplaceDiskInput
	if err := decodeInput(req.Input, &in); err != nil {
		return reconcile.ActionPlan{}, err
	}
	s := obj.Spec
	if in.Confirm != in.With {
		return reconcile.ActionPlan{}, ErrConfirm.New("expected", in.With)
	}
	if s.ReadOnly {
		return reconcile.ActionPlan{}, ErrPoolReadOnly.New("pool", s.Name)
	}
	i := slices.IndexFunc(ms, func(m member) bool { return m.Serial == in.Serial })
	if i < 0 {
		return reconcile.ActionPlan{}, ErrDiskMissing.New("serial", in.Serial)
	}
	old := ms[i]
	if s.Type == TypeParity && req.Facts.DataPool() == s.Name && req.Facts.DataPlace() == memberMountName(s.Name, old.Slot) {
		// The disk would have to be unmounted, with all the server keeps.
		return reconcile.ActionPlan{}, ErrServerData.New("pool", s.Name)
	}
	f, err := newDisk(ctx, req.Read, req.Facts, in.With)
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	s.Disks = slices.Clone(s.Disks)
	// The new disk is the pool's to format, encrypted with the pool's key
	// when it has one.
	joined := PoolDisk{Serial: in.With, Role: old.Role, Encrypted: s.EncryptionKey != "", Joined: takenIn(s)}
	if s.Type == TypeBtrfs || joinsLater(s) {
		// Both disks are the pool's until the pool has let the old one go,
		// which the job follows before it takes the old one out of the
		// pool's settings.
		s.Disks = append(s.Disks, joined)
	} else {
		for j := range s.Disks {
			if s.Disks[j].Serial == in.Serial {
				joined.Slot = s.Disks[j].Slot
				s.Disks[j] = joined
			}
		}
	}
	dev := f.ByID
	if joined.Encrypted && s.Type != TypeParity {
		dev = system.CryptByID(cryptName(s.Name, in.With))
	}
	var st []agent.Step
	switch s.Type {
	case TypeBtrfs:
		task, err := btrfsRemoval(obj, ms, old, &f)
		if err != nil {
			return reconcile.ActionPlan{}, err
		}
		st = btrfsReplaceSteps(s, in.Serial, in.With, dev, task)
	case TypeMD:
		if old.Device != "" && slices.ContainsFunc(obj.Status.Devices, func(d PoolDeviceStatus) bool { return d.Serial == in.Serial && d.State == "online" }) {
			st = append(st, agent.ChangeArray.Titled("Copy "+in.Serial+" onto "+in.With, agent.ChangeArrayInput{Name: s.Name, Action: "replace", Device: old.Device, With: dev}))
		} else {
			if old.Device != "" {
				st = append(st, agent.ChangeArray.Titled("Take "+in.Serial+" out of "+s.Name, agent.ChangeArrayInput{Name: s.Name, Action: "remove", Device: old.Device}))
			}
			st = append(st, agent.ChangeArray.Titled("Rebuild "+s.Name+" onto "+in.With, agent.ChangeArrayInput{Name: s.Name, Action: "add", Device: dev}))
		}
	case TypeZFS:
		if st, err = zfsReplaceSteps(obj, old, in.With, dev); err != nil {
			return reconcile.ActionPlan{}, err
		}
	case TypeParity:
		if reason := cantRebuild(obj, old); reason != "" {
			return reconcile.ActionPlan{}, ErrBusy.New("pool", s.Name, "reason", reason)
		}
		// The pool's reconcile formats and mounts the new disk in the old
		// one's place, which the old disk lets go of first; the job then
		// rebuilds it from parity. Until it has, the pool's syncs don't
		// run, which would give up the parity of what isn't rebuilt yet.
		st = append(st, agent.HoldForRebuild.Titled("Hold the syncs of "+s.Name+" until "+in.With+" is rebuilt", agent.RebuildInput{Pool: s.Name, Disk: snapraidName(s.Disks, old.Slot)}))
		if old.FileSystem == "zfs" {
			st = append(st, agent.ExportZpool.Titled("Export the ZFS pool of "+in.Serial, agent.ZpoolNameInput{Name: zpoolName(old.PoolDisk)}))
		} else {
			st = append(st, agent.RemovePoolMount.Titled("Unmount "+in.Serial+" from its place in "+s.Name, agent.MountNameInput{Name: memberMountName(s.Name, old.Slot)}))
		}
		if old.Encrypted {
			st = append(st, agent.CloseEncryptedDisk.Titled("Close the encrypted disk "+in.Serial, agent.CryptNameInput{Name: cryptName(s.Name, in.Serial)}))
		}
	}
	if joinsLater(s) {
		return withLater(s, st)
	}
	return withSpec(s, st...)
}

// cantRebuild says why a data disk of a parity pool that is still in the
// server isn't replaced now, or "": the parity can't give back what it
// holds, so the pool would lose files the disk still has. A disk that is
// gone is replaced all the same, since waiting brings none of its files
// back.
func cantRebuild(obj *store.Object[PoolSpec, PoolStatus], old member) string {
	if old.Role != RoleData || old.Device == "" {
		return ""
	}
	const now = "Replacing the disk now would take the files it holds out of the pool, so "
	const gone = ", or, if the disk can't be read any more, take it out of the server first"
	switch p := obj.Status.Parity; {
	case !slices.ContainsFunc(obj.Spec.Disks, func(d PoolDisk) bool { return d.Role == RoleParity }):
		return "it has no parity disk, which is what a disk's files are rebuilt from. " + now + "add a parity disk first" + gone
	case p != nil && p.Unreadable:
		return "SnapRAID can't read its list of the pool's files, so the parity can't rebuild the disk. " + now + "build parity from scratch first" + gone
	case !obj.Status.ParityBuilt:
		return "its parity, which rebuilds the disk, isn't built yet. " + now + "replace it once the parity is built" + gone
	}
	return ""
}

// btrfsReplaceSteps add a new disk to a Btrfs pool, by the device that
// holds its part of the pool, and start moving the old one's data onto the
// pool's disks, which the replacement's job follows.
func btrfsReplaceSteps(s PoolSpec, serial, with, dev string, task agent.PoolTaskInput) []agent.Step {
	return []agent.Step{
		agent.ReplaceBtrfsDevice.Titled("Add the disk "+with+" to "+s.Name, agent.BtrfsReplaceInput{Mount: poolMount(s.Name), Device: dev}),
		agent.StartPoolTask.Titled("Move the data off "+serial+" onto the pool's disks", task),
	}
}

// zfsReplaceSteps resilver a ZFS pool onto a new disk in the place of an
// old one, which the pool names as it last saw it when it is gone.
func zfsReplaceSteps(obj *store.Object[PoolSpec, PoolStatus], old member, with, dev string) ([]agent.Step, error) {
	path := ""
	for _, d := range obj.Status.Devices {
		if d.Serial == old.Serial {
			path = d.PoolPath
		}
	}
	if path == "" {
		path = old.Device
	}
	if path == "" {
		return nil, ErrNotForType.New("type", obj.Spec.Type, "reason", "the pool's name for the old disk isn't known yet")
	}
	return []agent.Step{agent.ChangeZpool.Titled("Resilver "+obj.Spec.Name+" onto "+with, agent.ChangeZpoolInput{Name: obj.Spec.Name, Action: "replace", Device: path, With: dev})}, nil
}

// ApplyAction implements reconcile.ActionApplier. A disk that joins a
// Btrfs or ZFS pool whose disks are encrypted joins it here, once the
// pool's reconcile has made its container and opened it.
func (r *poolReconciler) ApplyAction(ctx context.Context, req reconcile.ActionRequest) (any, error) {
	defer r.m.enqueue(req.Resource.ID, req.Action)
	obj, err := Pool.Decode(req.Resource)
	if err != nil {
		return nil, err
	}
	switch req.Action {
	case "add_disk":
		var in AddDiskInput
		if err := decodeInput(req.Input, &in); err != nil {
			return nil, err
		}
		if p := obj.Status.Parity; p != nil && obj.Spec.Type == TypeParity && in.Role == RoleParity {
			// A level the change holds the pool's syncs for, as the pool's
			// parity was built before, is built by a job: the pool, as the
			// reconcile after the change read it, says which.
			i := slices.IndexFunc(obj.Spec.Disks, func(d PoolDisk) bool { return d.Serial == in.Serial })
			if i >= 0 && slices.Contains(p.Rebuilding, snapraidName(obj.Spec.Disks, obj.Spec.Disks[i].Slot)) {
				_, err := r.m.startReplaceJob(ctx, obj, replaceArgs{Pool: obj.ID, With: in.Serial})
				return nil, err
			}
		}
		if !joinsLater(obj.Spec) {
			return nil, nil
		}
		steps, err := joinSteps(obj, in.Serial, system.CryptByID(cryptName(obj.Spec.Name, in.Serial)))
		if err != nil {
			return nil, err
		}
		return nil, r.m.runNow(ctx, obj, steps)
	case "replace_disk":
		var in ReplaceDiskInput
		if err := decodeInput(req.Input, &in); err != nil {
			return nil, err
		}
		args := replaceArgs{Pool: obj.ID, Serial: in.Serial, With: in.With}
		if obj.Spec.Type == TypeBtrfs {
			task, err := r.removalTask(obj, req.Facts, in.Serial)
			if err != nil {
				return nil, err
			}
			args.Task = &task
		}
		if joinsLater(obj.Spec) {
			if err := r.replaceNow(ctx, obj, req.Facts, in, args.Task); err != nil {
				return nil, err
			}
		}
		job, err := r.m.startReplaceJob(ctx, obj, args)
		if err != nil {
			return nil, err
		}
		return ReplaceOutput{Job: job}, nil
	case "repair":
		job, err := r.m.startRepairJob(ctx, obj)
		if err != nil {
			return nil, err
		}
		return RepairOutput{Job: job}, nil
	case "remove_disk":
		var in RemoveDiskInput
		if err := decodeInput(req.Input, &in); err != nil {
			return nil, err
		}
		if obj.Spec.Type != TypeBtrfs {
			// The array and the parity let the disk go as the change applied.
			r.m.publishRemoval(ctx, removeArgs{Pool: obj.ID, Serial: in.Serial}, "", nil)
			return RemoveOutput{}, nil
		}
		task, err := r.removalTask(obj, req.Facts, in.Serial)
		if err != nil {
			return nil, err
		}
		job, err := r.m.startRemoveJob(ctx, obj, removeArgs{Pool: obj.ID, Serial: in.Serial, Task: task})
		if err != nil {
			return nil, err
		}
		return RemoveOutput{Job: job}, nil
	}
	return nil, nil
}

// replaceNow puts a new disk in the place of an old one of a Btrfs or ZFS
// pool whose disks are encrypted, once the pool's reconcile has opened the
// new disk's container, as the action's own steps do for other pools.
func (r *poolReconciler) replaceNow(ctx context.Context, obj *store.Object[PoolSpec, PoolStatus], facts system.MachineFacts, in ReplaceDiskInput, task *agent.PoolTaskInput) error {
	ms, err := members(obj, facts)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(ms, func(m member) bool { return m.Serial == in.Serial })
	if i < 0 {
		return ErrDiskMissing.New("serial", in.Serial)
	}
	dev := system.CryptByID(cryptName(obj.Spec.Name, in.With))
	var steps []agent.Step
	switch obj.Spec.Type {
	case TypeBtrfs:
		if task == nil {
			return nil
		}
		steps = btrfsReplaceSteps(obj.Spec, in.Serial, in.With, dev, *task)
	case TypeZFS:
		if steps, err = zfsReplaceSteps(obj, ms[i], in.With, dev); err != nil {
			return err
		}
	}
	return r.m.runNow(ctx, obj, steps)
}

// runNow runs steps for a pool from the panel, as an action's panel side
// does once the pool's reconcile is done.
func (m *Module) runNow(ctx context.Context, obj *store.Object[PoolSpec, PoolStatus], steps []agent.Step) error {
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return errors.New("storage: the module isn't started")
	}
	_, err := agent.Execute(ctx, svc.Agent, steps, agent.CallOptions{Owner: obj.ID}, nil)
	return err
}

// removalTask is how a Btrfs pool's disk is taken out, as its removal's
// job starts it again when it stopped before the disk was out, such as
// when the server restarted meanwhile. The pool's state may have moved on
// since the action was planned, so nothing is checked again.
func (r *poolReconciler) removalTask(obj *store.Object[PoolSpec, PoolStatus], facts system.MachineFacts, serial string) (agent.PoolTaskInput, error) {
	ms, err := members(obj, facts)
	if err != nil {
		return agent.PoolTaskInput{}, err
	}
	task := agent.PoolTaskInput{Pool: obj.Spec.Name, Task: "remove", Device: "missing"}
	data := 0
	for _, m := range ms {
		switch {
		case m.Role != RoleData:
		case m.Serial == serial:
			if m.Device != "" {
				task.Device = m.Device
			}
		default:
			data++
		}
	}
	have := btrfsProfiles(obj.Spec.Layout, data+1)
	if p := obj.Status.Profiles; p != nil && p.Data != "" {
		have = *p
	}
	if target, ok := btrfsTarget(have, data); ok {
		task.Profiles = target
		if target.Metadata != have.Metadata {
			task.Before = system.BtrfsProfiles{Metadata: target.Metadata}
		}
	}
	return task, nil
}

// snapraidPoint is where hooks patch a parity pool's SnapRAID configuration.
const (
	snapraidPoint       = "system.snapraid.config"
	snapraidDescription = "Patches a parity pool's SnapRAID settings before they are written: the patterns of files parity leaves out, its block size and how often a sync saves its state."
)

// snapraidDoc is the part of SnapRAID's configuration hooks may patch.
func snapraidDoc(in agent.ParityInput) map[string]any {
	exclude := make([]any, len(in.Exclude))
	for i, e := range in.Exclude {
		exclude[i] = e
	}
	block, autosave := in.BlockSizeKiB, in.AutosaveGB
	if block == 0 {
		block = 256
	}
	if autosave == 0 {
		autosave = 500
	}
	return map[string]any{"pool": in.Pool, "exclude": exclude, "blocksize": block, "autosave": autosave}
}

// fromSnapraidDoc takes back what hooks may patch.
func fromSnapraidDoc(doc map[string]any, in *agent.ParityInput) error {
	in.Exclude = nil
	if list, ok := doc["exclude"].([]any); ok {
		for _, e := range list {
			s, ok := e.(string)
			if !ok {
				return fmt.Errorf("exclude holds %v, which isn't a pattern", e)
			}
			in.Exclude = append(in.Exclude, s)
		}
	}
	number := func(key string) (int, error) {
		switch v := doc[key].(type) {
		case int:
			return v, nil
		case float64:
			return int(v), nil
		case json.Number:
			n, err := v.Int64()
			return int(n), err
		}
		return 0, fmt.Errorf("%s isn't a number", key)
	}
	var err error
	if in.BlockSizeKiB, err = number("blocksize"); err != nil {
		return err
	}
	in.AutosaveGB, err = number("autosave")
	return err
}

// patchSnapraid offers a parity pool's SnapRAID settings to the hooks at
// system.snapraid.config, such as an add-on that leaves more files out of
// parity, and takes back what they patched.
func (m *Module) patchSnapraid(ctx context.Context, in *agent.ParityInput) error {
	svc := m.services()
	if svc == nil || svc.Hooks == nil {
		return nil
	}
	res, err := svc.Hooks.PatchConfig(ctx, "snapraid", "config", snapraidDoc(*in))
	if err != nil {
		return err
	}
	return fromSnapraidDoc(res.Config, in)
}

// checkSnapraidDoc is the check every patch of the configuration passes:
// SnapRAID could read it.
func checkSnapraidDoc(ctx context.Context, doc map[string]any) error {
	in := agent.ParityInput{
		Pool: "check", Parity: []string{system.DataDisksDir + "/check.parity1/snapraid.parity"},
		Content: []string{system.DataDisksDir + "/check.disk1/.snapraid.content"},
		Data:    []system.SnapraidData{{Name: "disk1", Dir: system.DataDisksDir + "/check.disk1"}},
	}
	if err := fromSnapraidDoc(doc, &in); err != nil {
		return err
	}
	_, err := system.SnapraidConfig{Pool: in.Pool, Parity: in.Parity, Content: in.Content, Data: in.Data, Exclude: in.Exclude, BlockSizeKiB: in.BlockSizeKiB, AutosaveGB: in.AutosaveGB}.Render()
	return err
}
