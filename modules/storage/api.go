package storage

import (
	"context"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// ErrNotStarted answers the module's operations while it is off.
var ErrNotStarted = i18n.Define("storage.not_started", http.StatusConflict, "The storage module is off. Turn it on to see and manage disks.")

// InventoryPartition is a partition of a disk.
type InventoryPartition struct {
	Number      int      `json:"number" doc:"The partition's number"`
	Path        string   `json:"path" doc:"Its kernel path"`
	ByID        string   `json:"byId,omitempty" doc:"Its link under /dev/disk/by-id"`
	SizeBytes   int64    `json:"sizeBytes" doc:"Its size, in bytes"`
	FSType      string   `json:"fsType,omitempty" doc:"What it holds"`
	Label       string   `json:"label,omitempty" doc:"Its filesystem's label"`
	UUID        string   `json:"uuid,omitempty" doc:"Its filesystem's UUID"`
	MountPoints []string `json:"mountPoints,omitempty" doc:"Where it is mounted"`
}

// InventoryDisk is a disk of the server, as Racksail sees it now.
type InventoryDisk struct {
	Name        string               `json:"name" doc:"The kernel's name for it, such as sda"`
	Path        string               `json:"path" doc:"Its kernel path"`
	ByID        string               `json:"byId,omitempty" doc:"Its link under /dev/disk/by-id"`
	Model       string               `json:"model,omitempty" doc:"Its model"`
	Serial      string               `json:"serial,omitempty" doc:"Its serial number"`
	SizeBytes   int64                `json:"sizeBytes" doc:"Its size, in bytes"`
	Rotational  bool                 `json:"rotational" doc:"Whether it spins"`
	Removable   bool                 `json:"removable" doc:"Whether it is removable, as a USB stick is"`
	Transport   string               `json:"transport,omitempty" doc:"How it is attached: sata, nvme, usb, sas or virtio"`
	System      bool                 `json:"system" doc:"Whether the running system is on it"`
	FSType      string               `json:"fsType,omitempty" doc:"What the whole disk holds, such as linux_raid_member or zfs_member"`
	Label       string               `json:"label,omitempty" doc:"Its filesystem's label"`
	MountPoints []string             `json:"mountPoints,omitempty" doc:"Where it is mounted"`
	Holders     []string             `json:"holders,omitempty" doc:"What is built on it, such as an array"`
	Partitions  []InventoryPartition `json:"partitions,omitempty" doc:"Its partitions"`
	// Disk is the disk's resource once Racksail watches it, and Pool the
	// pool it is in.
	Disk     store.ID `json:"disk,omitempty" doc:"The disk's resource, once Racksail watches it"`
	Pool     store.ID `json:"pool,omitempty" doc:"The pool the disk is in"`
	PoolName string   `json:"poolName,omitempty" doc:"The name of the pool the disk is in"`
	// Blank says the disk holds nothing at all; Available that nothing uses
	// it, so it may join a pool or be tested, after its contents are
	// destroyed.
	Blank     bool `json:"blank" doc:"Whether the disk holds no partitions and no filesystem"`
	Available bool `json:"available" doc:"Whether nothing uses the disk, so it can join a pool or be burned in"`
}

// ImportMember is a disk of something that can be taken in.
type ImportMember struct {
	Serial    string `json:"serial" doc:"The disk's serial number"`
	Device    string `json:"device" doc:"The device that holds the data, by its link under /dev/disk"`
	Partition int    `json:"partition,omitempty" doc:"The partition that holds the data; 0 for the whole disk"`
	FSType    string `json:"fsType,omitempty" doc:"What the device holds"`
	SizeBytes int64  `json:"sizeBytes" doc:"The device's size, in bytes"`
}

// ImportCandidate is storage on this server's disks that a pool can take
// in: an array, a ZFS pool, a Btrfs filesystem or a disk with a filesystem
// of its own.
type ImportCandidate struct {
	// Source is mdadm, zfs, btrfs or disk.
	Source  string         `json:"source" enum:"mdadm,zfs,btrfs,disk" doc:"What it is: an mdadm array, a ZFS pool, a Btrfs filesystem or a disk with a filesystem of its own"`
	Name    string         `json:"name,omitempty" doc:"Its name, where it has one"`
	UUID    string         `json:"uuid,omitempty" doc:"An array's or filesystem's UUID"`
	Level   string         `json:"level,omitempty" doc:"An array's RAID level, or a ZFS pool's layout when all its groups of devices share one"`
	FSType  string         `json:"fsType,omitempty" doc:"The filesystem on it"`
	State   string         `json:"state,omitempty" doc:"Whether all of it is here: complete or degraded; missing for a ZFS pool on a server that has no ZFS yet, which can't tell"`
	Members []ImportMember `json:"members" doc:"Its disks"`
	// Encrypted says a disk keeps its filesystem in a LUKS container,
	// which shows only once the disk's key opens it.
	Encrypted bool `json:"encrypted,omitempty" doc:"Whether the disk keeps its filesystem in a LUKS container, which its key opens"`
}

// Inventory is every disk and what can be taken in.
type Inventory struct {
	Disks      []InventoryDisk   `json:"disks" doc:"The server's disks"`
	Candidates []ImportCandidate `json:"candidates" doc:"Storage on disks nothing uses yet that a pool can take in"`
	// SecureBoot says the firmware only loads signed kernel modules, which
	// matters for ZFS.
	SecureBoot bool `json:"secureBoot" doc:"Whether Secure Boot is on"`
}

type inventoryOutput struct {
	Body Inventory
}

// ZFSState is where ZFS stands, for the screens.
type ZFSState struct {
	system.ZFSStatus
	// Allowed says an admin allowed the module to install ZFS.
	Allowed    bool               `json:"allowed" doc:"Whether an admin allowed the storage module to install ZFS"`
	Pools      []system.ZPool     `json:"pools" doc:"The imported pools"`
	Importable []system.ZPool     `json:"importable" doc:"Pools on this server's disks that aren't imported"`
	Module     store.ID           `json:"module,omitempty" doc:"The storage module's resource, which the permission to install ZFS is set on"`
	Software   []modules.Software `json:"software,omitempty" doc:"What installing ZFS brings in"`
	Steps      []ZFSSetupStep     `json:"steps" doc:"The steps of setting ZFS up, and where each stands"`
	Problems   []ZFSProblem       `json:"problems,omitempty" doc:"What keeps ZFS from working now"`
}

// ZFSSetupStep is one step of setting ZFS up.
type ZFSSetupStep struct {
	// ID is allow, install, enroll or reboot.
	ID    string `json:"id" enum:"allow,install,enroll,reboot" doc:"allow, install, enroll or reboot"`
	Done  bool   `json:"done" doc:"Whether the step is done"`
	Needs bool   `json:"needed" doc:"Whether this server needs the step"`
}

// ZFSProblem is what keeps ZFS from working now, or after the next start.
type ZFSProblem struct {
	// Code is not_allowed, key_not_enrolled, restart_needed, not_compiled
	// or next_kernel.
	Code string `json:"code" enum:"not_allowed,key_not_enrolled,restart_needed,not_compiled,next_kernel" doc:"not_allowed until an admin allows ZFS, key_not_enrolled while Secure Boot waits for the module key, restart_needed until the server starts again, not_compiled while the ZFS module isn't compiled for the kernel that runs, which setting a ZFS pool up compiles, or next_kernel while it isn't compiled for the kernel the server starts with next, as after a kernel update"`
	// Kernel is the kernel the module isn't compiled for.
	Kernel string `json:"kernel,omitempty" doc:"The kernel the ZFS module isn't compiled for, for not_compiled and next_kernel"`
}

type zfsOutput struct {
	Body ZFSState
}

type enrollInput struct {
	api.KeyedParams
	Body struct {
		Password string `json:"password" minLength:"8" maxLength:"256" doc:"A one-time password, which you type again when the server starts to confirm the key"`
	}
}

type enrollOutput struct {
	Body struct {
		Pending bool `json:"pending" doc:"Whether the key waits for the next start to be confirmed"`
	}
}

// RegisterAPI implements modules.APIProvider.
func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	m.bind(svc)
	op := huma.Operation{
		OperationID: "getStorageInventory",
		Method:      http.MethodGet,
		Path:        api.Prefix + "/storage/inventory",
		Summary:     "List the server's disks",
		Description: "Lists every disk of the server with its partitions, what it holds and whether something uses it, the disks Racksail watches and the pools " +
			"they are in, and storage on unused disks a pool can take in: arrays, ZFS pools, Btrfs filesystems and disks with filesystems of their own, " +
			"such as an Unraid server's.",
		Tags:     []string{"Storage"},
		Security: api.Protected,
	}
	api.Describe(&op, api.Info{Kind: Disk.Name(), Operation: "inventory", Permission: "storage.disk.read", Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *struct{}) (*inventoryOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, "storage.disk.read", auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		inv, err := m.inventory(ctx)
		if err != nil {
			return nil, err
		}
		return &inventoryOutput{Body: inv}, nil
	})

	op = huma.Operation{
		OperationID: "getStorageZFS",
		Method:      http.MethodGet,
		Path:        api.Prefix + "/storage/zfs",
		Summary:     "Say where ZFS stands",
		Description: "Says whether an admin allowed ZFS, whether it is installed and its kernel module loaded, where the key that signs the module for Secure Boot " +
			"stands, and lists its pools, with the steps that set ZFS up.",
		Tags:     []string{"Storage"},
		Security: api.Protected,
	}
	api.Describe(&op, api.Info{Kind: Pool.Name(), Operation: "zfs", Permission: "storage.pool.read", Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *struct{}) (*zfsOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, "storage.pool.read", auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		st, err := m.zfsState(ctx)
		if err != nil {
			return nil, err
		}
		return &zfsOutput{Body: st}, nil
	})

	op = huma.Operation{
		OperationID: "listStoragePoolFolders",
		Method:      http.MethodGet,
		Path:        api.Prefix + "/storage/pools/{id}/folders",
		Summary:     "List the folders at the top of a pool",
		Description: "Lists the folders at the top of a mounted pool, the merged view of a parity pool's disks, such as those an old server's disks " +
			"brought along, with the volume that is each folder or lies inside it and what that volume keeps the data of, such as a share made of " +
			"the folder where it is. It reads that one directory without changing anything, so it works on a read-only pool too, and leaves out " +
			"hidden folders and Racksail's own: those it makes volumes in, SnapRAID's files and the server's own data on a USB stick server.",
		Tags:     []string{"Storage"},
		Security: api.Protected,
	}
	api.Describe(&op, api.Info{Kind: Pool.Name(), Operation: "folders", Permission: "storage.pool.read", Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *poolFoldersInput) (*poolFoldersOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, "storage.pool.read", auth.Target{Scope: store.ServerScope(), Object: in.ID}); err != nil {
			return nil, err
		}
		folders, err := m.poolFolders(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		return &poolFoldersOutput{Body: folders}, nil
	})

	op = huma.Operation{
		OperationID: "enrollStorageZFSKey",
		Method:      http.MethodPost,
		Path:        api.Prefix + "/storage/zfs/key",
		Summary:     "Enroll the ZFS module's signing key",
		Description: "On a server with Secure Boot, asks the firmware to trust the key the ZFS module is signed with. At the next start the firmware's key " +
			"manager shows a blue screen that asks to enroll it and for the one-time password given here; once confirmed, ZFS loads. " +
			"The password isn't kept anywhere.",
		Tags:     []string{"Storage"},
		Security: api.Protected,
	}
	api.Describe(&op, api.Info{Kind: Pool.Name(), Operation: "enroll_key", Permission: "storage.pool.create", Risk: store.RiskHigh, StepUp: true})
	huma.Register(a, op, func(ctx context.Context, in *enrollInput) (*enrollOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, "storage.pool.create", auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "enrollStorageZFSKey", in.KeyedParams, func() (*enrollOutput, error) {
			return m.enrollKey(ctx, in.Body.Password, in.DryRun)
		})
	})
}

func (m *Module) running() (*modules.Services, error) {
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return nil, ErrNotStarted.New()
	}
	return svc, nil
}

func (m *Module) inventory(ctx context.Context) (Inventory, error) {
	svc, err := m.running()
	if err != nil {
		return Inventory{}, err
	}
	list, err := agent.ListDisks.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return Inventory{}, err
	}
	arrays, err := agent.ListArrays.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return Inventory{}, err
	}
	zfs, err := agent.ZFSStatus.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return Inventory{}, err
	}
	watched, err := listAll(ctx, svc.Store, Disk, store.Query{})
	if err != nil {
		return Inventory{}, err
	}
	pools, err := listAll(ctx, svc.Store, Pool, store.Query{})
	if err != nil {
		return Inventory{}, err
	}
	inv := buildInventory(list.Disks, watched, pools)
	if svc.Stick.OnStick() {
		leaveSticks(inv.Disks)
	}
	if !zfs.Loaded {
		zfs.Importable = unseenZPools(list.Disks)
	}
	inv.Candidates = importCandidates(list.Disks, arrays.Foreign, zfs.Importable, pools)
	inv.SecureBoot = zfs.SecureBoot
	return inv, nil
}

// buildInventory joins the server's disks with the disks Racksail watches
// and the pools they are in.
func buildInventory(disks []system.Disk, watched []*store.Object[DiskSpec, DiskStatus], pools []*store.Object[PoolSpec, PoolStatus]) Inventory {
	inv := Inventory{Disks: []InventoryDisk{}, Candidates: []ImportCandidate{}}
	for _, d := range disks {
		out := InventoryDisk{
			Name: d.Name, Path: d.Path, ByID: d.ByID, Model: d.Model, Serial: d.Serial, SizeBytes: d.SizeBytes,
			Rotational: d.Rotational, Removable: d.Removable, Transport: d.Transport, System: d.System,
			FSType: d.FSType, Label: d.Label, MountPoints: d.MountPoints, Holders: d.Holders,
		}
		used := len(d.MountPoints) > 0 || len(d.Holders) > 0
		for _, p := range d.Partitions {
			ip := InventoryPartition{Number: p.Number, Path: p.Path, SizeBytes: p.SizeBytes, FSType: p.FSType, Label: p.Label, UUID: p.UUID, MountPoints: p.MountPoints}
			if d.ByID != "" {
				ip.ByID = memberDevice(d.ByID, p.Number)
			}
			out.Partitions = append(out.Partitions, ip)
			used = used || len(p.MountPoints) > 0 || len(p.Holders) > 0
		}
		if i := slices.IndexFunc(watched, func(w *store.Object[DiskSpec, DiskStatus]) bool { return w.Spec.Serial == d.Serial && d.Serial != "" }); i >= 0 {
			out.Disk = watched[i].ID
		}
		for _, p := range pools {
			if slices.ContainsFunc(p.Spec.Disks, func(pd PoolDisk) bool { return pd.Serial == d.Serial && d.Serial != "" }) {
				out.Pool, out.PoolName = p.ID, p.Spec.Name
			}
		}
		out.Blank = len(d.Partitions) == 0 && d.FSType == ""
		out.Available = !d.System && !used && out.Pool == "" && d.Serial != ""
		inv.Disks = append(inv.Disks, out)
	}
	sort.Slice(inv.Disks, func(i, j int) bool { return inv.Disks[i].Name < inv.Disks[j].Name })
	return inv
}

// importCandidates finds storage on disks nothing uses that a pool can
// take in, leaving out what a pool took in already.
func importCandidates(disks []system.Disk, foreign []system.MDArray, zpools []system.ZPool, pools []*store.Object[PoolSpec, PoolStatus]) []ImportCandidate {
	out := []ImportCandidate{}
	taken := map[string]bool{}
	for _, p := range pools {
		for _, d := range p.Spec.Disks {
			taken[d.Serial] = true
		}
	}
	type device struct {
		disk system.Disk
		part *system.Partition
	}
	var devices []device
	for _, d := range disks {
		if d.System || taken[d.Serial] || d.Serial == "" {
			continue
		}
		if len(d.Partitions) == 0 {
			devices = append(devices, device{disk: d})
		}
		for i := range d.Partitions {
			devices = append(devices, device{disk: d, part: &d.Partitions[i]})
		}
	}
	member := func(dev device) ImportMember {
		m := ImportMember{Serial: dev.disk.Serial, Device: dev.disk.ByID, SizeBytes: dev.disk.SizeBytes, FSType: dev.disk.FSType}
		if dev.part != nil {
			m.Partition, m.Device, m.SizeBytes, m.FSType = dev.part.Number, memberDevice(dev.disk.ByID, dev.part.Number), dev.part.SizeBytes, dev.part.FSType
		}
		return m
	}
	byKernel := func(path string) (device, bool) {
		for _, dev := range devices {
			if dev.part != nil && dev.part.Path == path || dev.part == nil && dev.disk.Path == path {
				return dev, true
			}
		}
		return device{}, false
	}
	for _, a := range foreign {
		c := ImportCandidate{Source: "mdadm", Name: a.Name, UUID: a.UUID, Level: a.Level, State: "complete"}
		for _, mb := range a.Members {
			if dev, ok := byKernel(mb.Device); ok {
				c.Members = append(c.Members, member(dev))
			}
		}
		if len(c.Members) < a.RaidDevices {
			c.State = "degraded"
		}
		if len(c.Members) > 0 {
			out = append(out, c)
		}
	}
	for _, z := range zpools {
		c := ImportCandidate{Source: "zfs", Name: z.Name, UUID: z.GUID, Level: zpoolLayout(z), State: "complete"}
		switch z.State {
		case "ONLINE":
		case "":
			c.State = ""
		default:
			c.State = "degraded"
		}
		for _, v := range z.Vdevs {
			for _, d := range v.Devices {
				for _, dev := range devices {
					if dev.disk.ByID != "" && (d.Path == dev.disk.ByID || strings.HasPrefix(d.Path, dev.disk.ByID+"-part")) {
						c.Members = append(c.Members, member(device{disk: dev.disk}))
						break
					}
				}
			}
		}
		if z.State == "" && len(c.Members) == 0 {
			// Its disks are in a pool already, which waits for ZFS.
			continue
		}
		out = append(out, c)
	}
	// Btrfs filesystems, which may span disks, by their UUID; other
	// filesystems one by one.
	btrfs := map[string]*ImportCandidate{}
	for _, dev := range devices {
		fs, uuid, label := dev.disk.FSType, dev.disk.UUID, dev.disk.Label
		if dev.part != nil {
			fs, uuid, label = dev.part.FSType, dev.part.UUID, dev.part.Label
		}
		if dev.part == nil && len(dev.disk.MountPoints) > 0 || dev.part != nil && len(dev.part.MountPoints) > 0 {
			continue
		}
		switch fs {
		case "btrfs":
			c, ok := btrfs[uuid]
			if !ok {
				c = &ImportCandidate{Source: "btrfs", Name: label, UUID: uuid, FSType: fs, State: "complete"}
				btrfs[uuid] = c
			}
			c.Members = append(c.Members, member(dev))
		case "xfs", "ext4":
			out = append(out, ImportCandidate{Source: "disk", Name: label, UUID: uuid, FSType: fs, State: "complete", Members: []ImportMember{member(dev)}})
		case system.FSTypeLUKS:
			out = append(out, ImportCandidate{Source: "disk", UUID: uuid, FSType: fs, State: "complete", Encrypted: true, Members: []ImportMember{member(dev)}})
		}
	}
	keys := make([]string, 0, len(btrfs))
	for k := range btrfs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, *btrfs[k])
	}
	return out
}

func (m *Module) zfsState(ctx context.Context) (ZFSState, error) {
	svc, err := m.running()
	if err != nil {
		return ZFSState{}, err
	}
	st, err := agent.ZFSStatus.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return ZFSState{}, err
	}
	out := ZFSState{ZFSStatus: st.ZFSStatus, Pools: st.Pools, Importable: st.Importable}
	if id, ok := svc.Modules.Resource(m.Manifest().ID); ok {
		out.Module = id
		if obj, err := modules.Kind.Get(ctx, svc.Store, id); err == nil {
			out.Allowed = slices.Contains(obj.Spec.OptIn, "zfs")
			for _, sw := range obj.Status.Software {
				if sw.ID == "zfs" {
					out.Software = append(out.Software, modules.Software{Upstream: zfsUpstream(m), Packages: sw.Packages, DownloadBytes: sw.DownloadBytes, DiskBytes: sw.DiskBytes, Installed: sw.Installed})
				}
			}
		}
	}
	out.Steps = []ZFSSetupStep{
		{ID: "allow", Done: out.Allowed, Needs: true},
		{ID: "install", Done: st.Installed, Needs: true},
		{ID: "enroll", Done: st.KeyEnrolled || st.KeyPending, Needs: st.SecureBoot},
		{ID: "reboot", Done: st.Loaded, Needs: st.SecureBoot},
	}
	out.Problems = problemsOfZFS(out.Allowed, st.ZFSStatus)
	return out, nil
}

// problemsOfZFS says what keeps ZFS from working, now or once the server
// starts again.
func problemsOfZFS(allowed bool, st system.ZFSStatus) []ZFSProblem {
	running, next := st.Kernel, st.NextKernel()
	switch {
	case !allowed:
		return []ZFSProblem{{Code: "not_allowed"}}
	case !st.Installed:
		return nil
	case !st.Loaded && running != "" && !st.ModuleFor(running) && !st.ModuleFor(next):
		return []ZFSProblem{{Code: "not_compiled", Kernel: running}}
	case !st.Loaded && st.SecureBoot && !st.KeyEnrolled && !st.KeyPending:
		return []ZFSProblem{{Code: "key_not_enrolled"}}
	case !st.Loaded:
		return []ZFSProblem{{Code: "restart_needed"}}
	case next != running && !st.ModuleFor(next):
		return []ZFSProblem{{Code: "next_kernel", Kernel: next}}
	}
	return nil
}

func zfsUpstream(m *Module) modules.Upstream {
	for _, u := range m.Manifest().Upstream {
		if u.ID == "zfs" {
			return u
		}
	}
	return modules.Upstream{ID: "zfs"}
}

func (m *Module) enrollKey(ctx context.Context, password string, dryRun bool) (*enrollOutput, error) {
	svc, err := m.running()
	if err != nil {
		return nil, err
	}
	res, err := agent.EnrollModuleKey.Call(ctx, svc.Agent, agent.EnrollKeyInput{Password: password}, agent.CallOptions{Check: dryRun})
	if err != nil {
		return nil, err
	}
	if !dryRun && res.Changed && svc.Audit != nil {
		actor, _ := auth.ActorFrom(ctx)
		svc.Audit.Record(ctx, auditEnroll(actor))
	}
	out := &enrollOutput{}
	// A key just handed to the firmware, or one a preview would hand it,
	// waits for the next start whatever a later read says.
	if res.Changed {
		out.Body.Pending = true
		return out, nil
	}
	// Otherwise the key may wait already, or need no enrolling; a read that
	// fails says so rather than answer that nothing waits.
	st, err := agent.ZFSStatus.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return nil, err
	}
	out.Body.Pending = st.KeyPending
	return out, nil
}
