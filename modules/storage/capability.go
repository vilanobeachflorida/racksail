package storage

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Capabilities implements modules.CapabilityProvider: storage.pools, which
// makes volumes and takes in pools of disks moved in, monitoring.targets, and
// core.under-way, which says what goes on in the pools.
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	m.bind(svc)
	return []capabilities.Provision{
		capabilities.Storage.Provide(&allocation{m: m}),
		capabilities.Monitoring.Provide(&targets{m: m}),
		capabilities.UnderWay.Provide(underWay{m: m}),
	}
}

type allocation struct{ m *Module }

var _ capabilities.StorageAllocation = (*allocation)(nil)

// storagePool is a pool as the capability answers with it.
func storagePool(p *store.Object[PoolSpec, PoolStatus]) capabilities.StoragePool {
	out := capabilities.StoragePool{
		ID: p.ID, Name: p.Spec.Name, Type: p.Spec.Type, Mount: poolMount(p.Spec.Name),
		SizeBytes: p.Status.SizeBytes, FreeBytes: p.Status.FreeBytes, Default: p.Spec.Default,
		Snapshots: supportsSnapshots(p.Spec), Quotas: supportsQuotas(p.Spec),
		Healthy:  p.Status.Health == HealthHealthy || p.Status.Health == "",
		ReadOnly: p.Spec.ReadOnly, Server: p.Server,
	}
	if p.Spec.Type == TypeParity {
		for _, d := range p.Spec.Disks {
			if d.Role == RoleData {
				out.DiskMounts = append(out.DiskMounts, poolMount(memberMountName(p.Spec.Name, d.Slot)))
			}
		}
	}
	return out
}

// serverPools are the pools that are the server's, leaving out disks
// mounted for a migration to copy from.
func serverPools(ctx context.Context, rd store.Reader) ([]*store.Object[PoolSpec, PoolStatus], error) {
	all, err := listAll(ctx, rd, Pool, store.Query{})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(p *store.Object[PoolSpec, PoolStatus]) bool { return p.Labels[capabilities.OwnerLabel] != "" }), nil
}

// Pools implements capabilities.StorageAllocation.
func (a *allocation) Pools(ctx context.Context, rd store.Reader) ([]capabilities.StoragePool, error) {
	pools, err := serverPools(ctx, rd)
	if err != nil {
		return nil, err
	}
	def := defaultPool(pools)
	out := make([]capabilities.StoragePool, 0, len(pools))
	for _, p := range pools {
		sp := storagePool(p)
		sp.Default = def != nil && p.ID == def.ID
		out = append(out, sp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// defaultPool is the pool volumes go in when none is named: the one marked
// default, or the writable pool with the most room.
func defaultPool(pools []*store.Object[PoolSpec, PoolStatus]) *store.Object[PoolSpec, PoolStatus] {
	var best *store.Object[PoolSpec, PoolStatus]
	for _, p := range pools {
		if p.Spec.Default && !p.Spec.ReadOnly {
			return p
		}
	}
	for _, p := range pools {
		if p.Spec.ReadOnly {
			continue
		}
		if best == nil || p.Status.FreeBytes > best.Status.FreeBytes {
			best = p
		}
	}
	return best
}

// ownedVolumes lists the volumes made for an owner, kept ones left out.
func ownedVolumes(ctx context.Context, rd store.Reader, owner store.ID) ([]*store.Object[VolumeSpec, VolumeStatus], error) {
	res, err := capabilities.OwnedBy(ctx, rd, Volume.Name(), owner)
	if err != nil {
		return nil, err
	}
	out := make([]*store.Object[VolumeSpec, VolumeStatus], 0, len(res))
	for _, r := range res {
		obj, err := Volume.Decode(r)
		if err != nil {
			return nil, err
		}
		out = append(out, obj)
	}
	return out, nil
}

// Allocate implements capabilities.StorageAllocation.
func (a *allocation) Allocate(ctx context.Context, rd store.Reader, req capabilities.VolumeRequest) (capabilities.VolumePlan, error) {
	if err := req.Owner.Validate(); err != nil {
		return capabilities.VolumePlan{}, err
	}
	if !volumeNameRe.MatchString(req.Name) {
		return capabilities.VolumePlan{}, i18n.Invalid(i18n.Field("name", i18n.ErrBadValue, "reason", "use lowercase letters, digits, ., - and _"))
	}
	switch req.Purpose {
	case capabilities.VolumeShare, capabilities.VolumeApp, capabilities.VolumeVM, capabilities.VolumeBackup:
	default:
		return capabilities.VolumePlan{}, i18n.Invalid(i18n.Field("purpose", i18n.ErrBadValue, "reason", "a volume holds a share's files, an app's data, a VM's disks or backups"))
	}
	pools, err := serverPools(ctx, rd)
	if err != nil {
		return capabilities.VolumePlan{}, err
	}
	var pool *store.Object[PoolSpec, PoolStatus]
	if req.Pool != "" {
		i := slices.IndexFunc(pools, func(p *store.Object[PoolSpec, PoolStatus]) bool { return p.ID == req.Pool })
		if i < 0 {
			return capabilities.VolumePlan{}, ErrPoolMissing.New("pool", string(req.Pool))
		}
		pool = pools[i]
	} else if pool = defaultPool(pools); pool == nil {
		return capabilities.VolumePlan{}, ErrNoPool.New()
	}
	if pool.Spec.ReadOnly && req.Existing == "" {
		return capabilities.VolumePlan{}, ErrPoolReadOnly.New("pool", pool.Spec.Name)
	}
	if req.QuotaBytes > 0 && !supportsQuotas(pool.Spec) {
		return capabilities.VolumePlan{}, ErrNoQuotas.New("type", pool.Spec.Type, "pool", pool.Spec.Name)
	}
	spec := VolumeSpec{
		Pool: pool.ID, Name: req.Name, Purpose: req.Purpose, QuotaBytes: req.QuotaBytes, NoCopyOnWrite: req.NoCopyOnWrite,
		FileOwner: req.FileOwner, Mode: req.Mode, Existing: req.Existing, KeepOwner: req.KeepOwner && req.Existing != "",
	}
	if req.Compression != "" && pool.Spec.Type == TypeZFS {
		spec.Compression = req.Compression
	}
	owned, err := ownedVolumes(ctx, rd, req.Owner.ID)
	if err != nil {
		return capabilities.VolumePlan{}, err
	}
	i := slices.IndexFunc(owned, func(v *store.Object[VolumeSpec, VolumeStatus]) bool { return v.Spec.Name == req.Name })
	if i >= 0 {
		v := owned[i]
		// Asking again changes what may change; the place stays.
		spec.Pool, spec.Purpose, spec.Existing = v.Spec.Pool, v.Spec.Purpose, v.Spec.Existing
		spec.KeepOwner = req.KeepOwner && spec.Existing != ""
		if p, err := Pool.Get(ctx, rd, v.Spec.Pool); err == nil {
			pool = p
		}
		raw, err := jsonSpec(spec)
		if err != nil {
			return capabilities.VolumePlan{}, err
		}
		v.Spec = spec
		return capabilities.VolumePlan{
			Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Volume.Name(), ID: v.ID, Spec: raw, Labels: req.Owner.Labels(v.Labels)}},
			Volume:  volumeView(v, pool),
		}, nil
	}
	if extra := req.QuotaBytes - pool.Status.FreeBytes; req.QuotaBytes > 0 && pool.Status.SizeBytes > 0 && extra > 0 {
		return capabilities.VolumePlan{}, ErrPoolFull.New("pool", pool.Spec.Name, "free", humanBytes(pool.Status.FreeBytes), "quota", humanBytes(req.QuotaBytes))
	}
	raw, err := jsonSpec(spec)
	if err != nil {
		return capabilities.VolumePlan{}, err
	}
	id := store.NewID(Volume.Info().Prefix)
	labels := req.Owner.Labels(nil)
	obj := &store.Object[VolumeSpec, VolumeStatus]{Meta: store.Meta{ID: id, Labels: labels}, Spec: spec}
	return capabilities.VolumePlan{
		Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: Volume.Name(), ID: id, Scope: req.Owner.Scope, Spec: raw, Labels: labels}},
		Volume:  volumeView(obj, pool),
	}, nil
}

// Release implements capabilities.StorageAllocation.
func (a *allocation) Release(ctx context.Context, rd store.Reader, owner store.ID, keepData bool) ([]changeset.Change, error) {
	var out []changeset.Change
	volumes, err := ownedVolumes(ctx, rd, owner)
	if err != nil {
		return nil, err
	}
	for i := len(volumes) - 1; i >= 0; i-- {
		v := volumes[i]
		if !keepData {
			out = append(out, changeset.Change{Op: changeset.OpDelete, Kind: Volume.Name(), ID: v.ID})
			continue
		}
		spec := v.Spec
		spec.Kept, spec.KeptFrom = true, owner
		raw, err := jsonSpec(spec)
		if err != nil {
			return nil, err
		}
		labels := cloneLabels(v.Labels)
		delete(labels, capabilities.OwnerLabel)
		out = append(out, changeset.Change{Op: changeset.OpUpdate, Kind: Volume.Name(), ID: v.ID, Spec: raw, Labels: labels})
	}
	// Disks mounted for the owner alone are unmounted; their data stays.
	pools, err := capabilities.ReleaseOwned(ctx, rd, owner, Pool.Name())
	if err != nil {
		return nil, err
	}
	return append(out, pools...), nil
}

func cloneLabels(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// Volumes implements capabilities.StorageAllocation.
func (a *allocation) Volumes(ctx context.Context, rd store.Reader, owner store.ID) ([]capabilities.StorageVolume, error) {
	volumes, err := ownedVolumes(ctx, rd, owner)
	if err != nil {
		return nil, err
	}
	out := make([]capabilities.StorageVolume, 0, len(volumes))
	for _, v := range volumes {
		pool, err := Pool.Get(ctx, rd, v.Spec.Pool)
		if err != nil {
			continue
		}
		out = append(out, volumeView(v, pool))
	}
	return out, nil
}

var _ capabilities.VolumeSnapshotter = (*allocation)(nil)

// SnapshotSteps implements capabilities.VolumeSnapshotter: a ZFS volume's
// snapshots are its dataset's, and a Btrfs volume's are read-only
// subvolumes in its pool's snapshot directory, as its own snapshot action
// takes them. A volume made from data in place, or kept after its owner
// went, takes none.
func (a *allocation) SnapshotSteps(ctx context.Context, rd store.Reader, req capabilities.VolumeSnapshotRequest) ([]agent.Step, error) {
	if err := req.Validate(); err != nil {
		return nil, i18n.Invalid(i18n.Field("snapshot", i18n.ErrBadValue, "reason", err.Error()))
	}
	volumes, err := ownedVolumes(ctx, rd, req.Owner)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(volumes, func(v *store.Object[VolumeSpec, VolumeStatus]) bool { return v.Spec.Name == req.Name })
	if i < 0 {
		return nil, store.ErrNotFound.New("what", "the volume "+req.Name+" of "+string(req.Owner))
	}
	v := volumes[i]
	pool, err := Pool.Get(ctx, rd, v.Spec.Pool)
	if err != nil || pool.Deleted() {
		return nil, ErrPoolMissing.New("pool", string(v.Spec.Pool))
	}
	if !supportsSnapshots(pool.Spec) || v.Spec.Existing != "" || v.Spec.Kept {
		return nil, ErrNoSnapshots.New("type", pool.Spec.Type, "pool", pool.Spec.Name)
	}
	if pool.Spec.ReadOnly {
		return nil, ErrPoolReadOnly.New("pool", pool.Spec.Name)
	}
	p := placeOf(v, pool)
	var steps []agent.Step
	if req.Take != "" {
		steps = append(steps, volumeSnapshotStep(p, v, "take", req.Take))
	}
	for _, name := range req.Delete {
		steps = append(steps, volumeSnapshotStep(p, v, "delete", name))
	}
	return steps, nil
}

var poolNameChars = lazyregexp.New(`[^a-z0-9_]`)

// adoptedName is the name a pool moved in gets here.
func adoptedName(req capabilities.AdoptRequest) string {
	name := req.Name
	if name == "" {
		name = req.Pool.Name
	}
	name = poolNameChars.ReplaceAllString(strings.ToLower(name), "_")
	if name == "" || name[0] < 'a' || name[0] > 'z' {
		name = "p" + name
	}
	if len(name) > 32 {
		name = name[:32]
	}
	return name
}

// freePoolName is the name, or the name with the first number after it that
// makes it one no pool has yet.
func freePoolName(name string, pools []*store.Object[PoolSpec, PoolStatus]) string {
	taken := func(n string) bool {
		return slices.ContainsFunc(pools, func(p *store.Object[PoolSpec, PoolStatus]) bool { return p.Spec.Name == n })
	}
	free := name
	for i := 2; taken(free); i++ {
		number := strconv.Itoa(i)
		free = name[:min(len(name), 32-len(number))] + number
	}
	return free
}

// parityFileSystems are the filesystems a parity pool's data disks keep:
// a data disk Unraid formats with ZFS is a ZFS pool of its own.
var parityFileSystems = []string{"xfs", "btrfs", "ext4", "zfs"}

// poolOfDisks is the server's own pool of the same disks, with what they
// held, if someone took them in before: a server that runs from a USB stick
// may keep its own data on the old server's cache pool, and needs that
// first.
func poolOfDisks(pools []*store.Object[PoolSpec, PoolStatus], src capabilities.PoolItem) *store.Object[PoolSpec, PoolStatus] {
	kind := TypeParity
	switch src.Type {
	case "btrfs":
		kind = TypeBtrfs
	case "zfs":
		kind = TypeZFS
	}
	i := slices.IndexFunc(pools, func(p *store.Object[PoolSpec, PoolStatus]) bool {
		if p.Labels[capabilities.OwnerLabel] != "" || p.Spec.Import == nil || p.Spec.Type != kind || len(p.Spec.Disks) != len(src.Disks) {
			return false
		}
		return !slices.ContainsFunc(src.Disks, func(d capabilities.PoolDisk) bool {
			return !slices.ContainsFunc(p.Spec.Disks, func(have PoolDisk) bool { return have.Serial == d.Serial && have.Role == d.Role })
		})
	})
	if i < 0 {
		return nil
	}
	return pools[i]
}

// adoptMounts are where the data of another server's pool is mounted once
// it is a pool here, by the names it had: the pool's, and those of a parity
// pool's data disks. A pool of one disk has everything on that disk, whose
// own mount apps and VMs read it from without mergerfs in between.
func adoptMounts(p PoolSpec, src capabilities.PoolItem) map[string]string {
	out := map[string]string{src.Name: poolMount(p.Name)}
	if p.Type != TypeParity {
		return out
	}
	var disks []string
	for _, d := range src.Disks {
		i := slices.IndexFunc(p.Disks, func(have PoolDisk) bool { return have.Serial == d.Serial })
		if d.Role == RoleData && i >= 0 {
			at := poolMount(memberMountName(p.Name, p.Disks[i].Slot))
			out[d.Slot], disks = at, append(disks, at)
		}
	}
	if len(disks) == 1 {
		out[src.Name] = disks[0]
	}
	return out
}

// Adopt implements capabilities.StorageAllocation: the disks become a pool,
// read-only, mounted where the data is found by the names it had. The
// containers of encrypted disks open read-only with the key the request
// carries, which the pool keeps as its secret. Disks that are a pool here
// already stay as they are.
func (a *allocation) Adopt(ctx context.Context, rd store.Reader, req capabilities.AdoptRequest) (capabilities.AdoptPlan, error) {
	if err := req.Validate(); err != nil {
		return capabilities.AdoptPlan{}, err
	}
	src := req.Pool
	perDisk := slices.ContainsFunc(src.Disks, func(d capabilities.PoolDisk) bool { return d.Encrypted })
	encrypted := src.Encrypted || perDisk
	if encrypted && len(req.Key) == 0 {
		return capabilities.AdoptPlan{}, ErrEncrypted.New("pool", src.Name)
	}
	name := adoptedName(req)
	all, err := listAll(ctx, rd, Pool, store.Query{})
	if err != nil {
		return capabilities.AdoptPlan{}, err
	}
	if p := poolOfDisks(all, src); p != nil {
		plan := capabilities.AdoptPlan{Mounts: adoptMounts(p.Spec, src)}
		if req.Keep {
			plan.Pool = storagePool(p)
		}
		return plan, nil
	}
	for _, d := range src.Disks {
		for _, p := range all {
			if slices.ContainsFunc(p.Spec.Disks, func(have PoolDisk) bool { return have.Serial == d.Serial }) {
				return capabilities.AdoptPlan{}, ErrDiskInPool.New("serial", d.Serial, "pool", p.Spec.Name)
			}
		}
	}
	// Another pool may have the name already, as the old server's cache pool
	// taken in by hand for the server's own data.
	if src.Type != "zfs" {
		name = freePoolName(name, all)
	} else if slices.ContainsFunc(all, func(p *store.Object[PoolSpec, PoolStatus]) bool { return p.Spec.Name == name }) {
		return capabilities.AdoptPlan{}, i18n.Invalid(i18n.Field("name", i18n.ErrBadValue, "reason", "there is a pool called "+name+" already, and a ZFS pool keeps its name here"))
	}
	spec := PoolSpec{Name: name, ReadOnly: true}
	switch src.Type {
	case "parity", "xfs":
		spec.Type, spec.FileSystem = TypeParity, "xfs"
		spec.Import = &PoolImport{Source: "unraid"}
		if src.Type == "xfs" {
			spec.Import.Source = "disks"
		}
	case "btrfs":
		spec.Type, spec.Import = TypeBtrfs, &PoolImport{Source: "btrfs"}
	case "zfs":
		if name != src.Name || !system.ValidZPoolName(name) {
			return capabilities.AdoptPlan{}, i18n.Invalid(i18n.Field("name", i18n.ErrBadValue, "reason", "a ZFS pool keeps its name here"))
		}
		spec.Type, spec.Import = TypeZFS, &PoolImport{Source: "zfs", ZPool: src.Name}
	}
	data, zfsChecked := 0, false
	for _, d := range src.Disks {
		if spec.Type == TypeParity && d.Role == RoleData && d.FileSystem != "" && !slices.Contains(parityFileSystems, d.FileSystem) {
			return capabilities.AdoptPlan{}, ErrAdoptFS.New("slot", d.Slot, "pool", src.Name, "fs", d.FileSystem)
		}
		// A data disk that is a ZFS pool of its own needs ZFS, which an
		// admin allows first, so the migration says so before it starts.
		if spec.Type == TypeParity && d.FileSystem == "zfs" && !zfsChecked {
			if _, err := a.m.install(ctx, rd, "zfs"); err != nil {
				return capabilities.AdoptPlan{}, ErrZFSOptIn.Wrap(err)
			}
			zfsChecked = true
		}
		pd := PoolDisk{Serial: d.Serial, Role: d.Role, Slot: d.Slot, FileSystem: d.FileSystem}
		if spec.Type != TypeParity {
			pd.Slot, pd.FileSystem = "", ""
		}
		// A data disk is encrypted as its pool says, or as it says itself
		// when only some are; parity disks are formatted anew, encrypted
		// with the pool's key, when the pool is made writable.
		switch {
		case d.Role != RoleData:
			pd.Encrypted = encrypted
		case perDisk:
			pd.Encrypted = d.Encrypted
		default:
			pd.Encrypted = src.Encrypted
		}
		// The disks of Unraid and most other servers keep their data, or
		// the container it is encrypted in, on their first partition; ZFS
		// finds its own, and parity disks are formatted anew when the
		// pool is made writable.
		if d.Role == RoleData && (spec.Type != TypeZFS || pd.Encrypted) {
			pd.Partition = 1
		}
		if src.Type == "xfs" && pd.FileSystem == "" {
			pd.FileSystem = "xfs"
		}
		if d.Role == RoleData {
			data++
		}
		spec.Disks = append(spec.Disks, pd)
	}
	switch spec.Type {
	case TypeBtrfs:
		spec.Layout = map[bool]string{true: "raid1", false: "single"}[data >= 2]
	case TypeZFS:
		spec.Layout = map[bool]string{true: "mirror", false: "single"}[data >= 2]
	}
	labels := map[string]string{}
	if !req.Keep {
		labels = req.Owner.Labels(nil)
	}
	id := store.NewID(Pool.Info().Prefix)
	obj := &store.Object[PoolSpec, PoolStatus]{Meta: store.Meta{ID: id, Labels: labels}, Spec: spec}
	if err := poolDefaults(ctx, obj); err != nil {
		return capabilities.AdoptPlan{}, err
	}
	raw, err := jsonSpec(obj.Spec)
	if err != nil {
		return capabilities.AdoptPlan{}, err
	}
	create := changeset.Change{Op: changeset.OpCreate, Kind: Pool.Name(), ID: id, Scope: store.ServerScope(), Spec: raw, Labels: labels}
	if encrypted {
		create.Secrets = map[string]string{"encryptionKey": base64.StdEncoding.EncodeToString(req.Key)}
	}
	plan := capabilities.AdoptPlan{Changes: []changeset.Change{create}, Mounts: adoptMounts(obj.Spec, src)}
	// The disks are watched from now on, as the server's own are.
	disks, err := listAll(ctx, rd, Disk, store.Query{})
	if err != nil {
		return capabilities.AdoptPlan{}, err
	}
	for _, d := range src.Disks {
		if slices.ContainsFunc(disks, func(o *store.Object[DiskSpec, DiskStatus]) bool { return o.Spec.Serial == d.Serial }) {
			continue
		}
		raw, err := jsonSpec(DiskSpec{Serial: d.Serial, Label: src.Name + " " + d.Slot})
		if err != nil {
			return capabilities.AdoptPlan{}, err
		}
		plan.Changes = append(plan.Changes, changeset.Change{Op: changeset.OpCreate, Kind: Disk.Name(), Scope: store.ServerScope(), Spec: raw})
	}
	if req.Keep {
		plan.Pool = storagePool(obj)
		plan.Pool.ReadOnly = true
	}
	return plan, nil
}

// targets is monitoring.targets.
type targets struct{ m *Module }

var _ capabilities.MonitoringTargets = (*targets)(nil)

// Targets implements capabilities.MonitoringTargets: each pool, with the
// units that mount it and keep it, and the module's own services.
func (t *targets) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	pools, err := listAll(ctx, rd, Pool, store.Query{})
	if err != nil {
		return nil, err
	}
	var out []capabilities.MonitoringTarget
	for _, p := range pools {
		s := p.Spec
		mount := system.UnitNameForPath(poolMount(s.Name)) + ".mount"
		units := []string{}
		var checks []reconcile.HealthCheck
		if s.Type != TypeZFS {
			units = append(units, mount)
			checks = append(checks, reconcile.HealthCheck{Name: "mounted", Type: reconcile.CheckUnit, Target: mount})
		}
		switch {
		case s.Type == TypeParity && !s.ReadOnly:
			units = append(units, system.SnapraidUnitName(s.Name, "sync", "timer"), system.SnapraidUnitName(s.Name, "scrub", "timer"))
			if s.Cache != nil || len(p.Status.Draining) > 0 {
				units = append(units, system.MoverUnitName(s.Name, "timer"))
			}
		case !s.ReadOnly:
			units = append(units, system.ScrubTimerUnit(s.Name))
		}
		var deps []store.ID
		if s.Cache != nil {
			deps = append(deps, s.Cache.Pool)
		}
		// The pool shows what caches it no longer uses still hold, so it
		// depends on their pools too until the mover has emptied them.
		for _, c := range pools {
			if c.ID != p.ID && c.Server == p.Server && !slices.Contains(deps, c.ID) && slices.ContainsFunc(p.Status.Draining, func(dir string) bool {
				return strings.HasPrefix(dir, poolMount(c.Spec.Name)+"/")
			}) {
				deps = append(deps, c.ID)
			}
		}
		out = append(out, capabilities.MonitoringTarget{
			Name: "Pool " + s.Name, Resource: p.ID, Kind: Pool.Name(), Scope: store.ServerScope(),
			Units: units, Checks: checks, DependsOn: deps,
		})
	}
	disks, err := listAll(ctx, rd, Disk, store.Query{})
	if err != nil {
		return nil, err
	}
	if len(disks) > 0 {
		out = append(out, capabilities.MonitoringTarget{
			Name: "Disk health", Scope: store.ServerScope(), Units: []string{"smartmontools.service"},
			Checks: []reconcile.HealthCheck{{Name: "smartd", Type: reconcile.CheckUnit, Target: "smartmontools.service"}},
		})
		if slices.ContainsFunc(disks, spinsDown) {
			out = append(out, capabilities.MonitoringTarget{
				Name: "Disk spin-down", Scope: store.ServerScope(), Units: []string{system.SpinDownUnit},
				Checks: []reconcile.HealthCheck{{Name: "hd-idle", Type: reconcile.CheckUnit, Target: system.SpinDownUnit}},
			})
		}
	}
	return out, nil
}

// healthValue writes a health as a number for metrics.
func healthValue(h string) float64 {
	switch h {
	case HealthHealthy:
		return 0
	case HealthWarning, HealthDegraded:
		return 1
	case HealthFailing:
		return 2
	}
	return -1
}

// Collect implements capabilities.MonitoringTargets: the pools' space and
// health and the disks' health and temperature, as last read.
func (t *targets) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	svc := t.m.services()
	if svc == nil {
		return nil, errors.New("storage: the module isn't started")
	}
	pools, err := listAll(ctx, svc.Store, Pool, store.Query{})
	if err != nil {
		return nil, err
	}
	var out []capabilities.MetricSample
	for _, p := range pools {
		l := map[string]string{"pool": p.Spec.Name, "type": p.Spec.Type}
		out = append(out,
			capabilities.MetricSample{Name: "racksail_storage_pool_size_bytes", Help: "A pool's usable size", Labels: l, Value: float64(p.Status.SizeBytes), Resource: p.ID},
			capabilities.MetricSample{Name: "racksail_storage_pool_used_bytes", Help: "What a pool's data takes", Labels: l, Value: float64(p.Status.UsedBytes), Resource: p.ID},
			capabilities.MetricSample{Name: "racksail_storage_pool_health", Help: "A pool's health: 0 healthy, 1 degraded, 2 failing, -1 unknown", Labels: l, Value: healthValue(p.Status.Health), Resource: p.ID},
		)
		if d := p.Status.Forecast.DaysToFull; d != nil {
			out = append(out, capabilities.MetricSample{Name: "racksail_storage_pool_days_to_full", Help: "Days until a pool is full at the pace it grows", Labels: l, Value: float64(*d), Resource: p.ID})
		}
	}
	disks, err := listAll(ctx, svc.Store, Disk, store.Query{})
	if err != nil {
		return nil, err
	}
	for _, d := range disks {
		l := map[string]string{"serial": d.Spec.Serial, "model": d.Status.Model}
		out = append(out, capabilities.MetricSample{Name: "racksail_storage_disk_health", Help: "A disk's health: 0 healthy, 1 warning, 2 failing, -1 unknown", Labels: l, Value: healthValue(d.Status.Health), Resource: d.ID})
		if d.Status.TemperatureC > 0 {
			out = append(out, capabilities.MetricSample{Name: "racksail_storage_disk_temperature_celsius", Help: "A disk's temperature", Labels: l, Value: float64(d.Status.TemperatureC), Resource: d.ID})
		}
		out = append(out,
			capabilities.MetricSample{Name: "racksail_storage_disk_reallocated_sectors", Help: "Sectors a disk moved after they failed", Labels: l, Value: float64(d.Status.ReallocatedSectors), Resource: d.ID},
			capabilities.MetricSample{Name: "racksail_storage_disk_power_on_hours", Help: "How long a disk has run", Counter: true, Labels: l, Value: float64(d.Status.PowerOnHours), Resource: d.ID},
		)
	}
	return out, nil
}

// jsonSpec encodes a spec for a change.
func jsonSpec(v any) (json.RawMessage, error) { return json.Marshal(v) }
