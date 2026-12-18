package capabilitiestest

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Databases is a fake of databases.provisioning.
type Databases struct {
	// Err, when set, is what every call answers.
	Err error

	mu       sync.Mutex
	engines  []capabilities.DatabaseEngine
	made     map[store.ID]madeDatabase
	requests []capabilities.DatabaseRequest
}

type madeDatabase struct {
	owner store.ID
	name  string
	user  store.ID
	conn  capabilities.DatabaseConnection
}

var _ capabilities.DatabaseProvisioning = (*Databases)(nil)

// NewDatabases returns a fake offering the engines given, or MariaDB 11.4
// and PostgreSQL 17, each its family's default, without any.
func NewDatabases(engines ...capabilities.DatabaseEngine) *Databases {
	if len(engines) == 0 {
		engines = []capabilities.DatabaseEngine{
			{Engine: capabilities.EngineMariaDB, Family: capabilities.DatabaseMySQL, Version: "11.4", Installed: true, Default: true},
			{Engine: capabilities.EnginePostgreSQL, Family: capabilities.DatabasePostgreSQL, Version: "17", Default: true},
		}
	}
	return &Databases{engines: engines, made: map[store.ID]madeDatabase{}}
}

// Requests lists what Provision was asked, in order.
func (d *Databases) Requests() []capabilities.DatabaseRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.requests)
}

// Engines implements capabilities.DatabaseProvisioning.
func (d *Databases) Engines(ctx context.Context, rd store.Reader) ([]capabilities.DatabaseEngine, error) {
	if d.Err != nil {
		return nil, d.Err
	}
	return slices.Clone(d.engines), nil
}

func (d *Databases) engine(req capabilities.DatabaseRequest) (capabilities.DatabaseEngine, error) {
	for _, e := range d.engines {
		switch {
		case req.Engine != "" && e.Engine == req.Engine && (req.Version == "" || e.Version == req.Version):
			return e, nil
		case req.Engine == "" && e.Family == req.Family && e.Default:
			return e, nil
		}
	}
	return capabilities.DatabaseEngine{}, fmt.Errorf("no %s%s %s is offered", req.Engine, req.Family, req.Version)
}

// Provision implements capabilities.DatabaseProvisioning. Asking again for
// the owner and name answers with the same database.
func (d *Databases) Provision(ctx context.Context, rd store.Reader, req capabilities.DatabaseRequest) (capabilities.DatabasePlan, error) {
	if d.Err != nil {
		return capabilities.DatabasePlan{}, d.Err
	}
	if err := req.Owner.Validate(); err != nil {
		return capabilities.DatabasePlan{}, err
	}
	if req.Name == "" {
		return capabilities.DatabasePlan{}, fmt.Errorf("a database for %s needs a name", req.Owner.ID)
	}
	e, err := d.engine(req)
	if err != nil {
		return capabilities.DatabasePlan{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.requests = append(d.requests, req)
	for id, m := range d.made {
		if m.owner == req.Owner.ID && m.name == req.Name {
			return capabilities.DatabasePlan{Database: id, User: m.user, Connection: m.conn}, nil
		}
	}
	id, user := store.NewID("db"), store.NewID("dbuser")
	name := strings.ReplaceAll(req.Owner.ID.Prefix()+"_"+req.Name, "-", "_")
	conn := capabilities.DatabaseConnection{
		Engine: e.Engine, Family: e.Family, Version: e.Version, Host: "127.0.0.1",
		Database: name, Username: name, Password: secrets.Ref(string(user) + "/password"),
	}
	switch e.Family {
	case capabilities.DatabaseMySQL:
		conn.Port, conn.Socket = 3306, "/run/racksail/mysql/"+e.Engine+"-"+e.Version+".sock"
	case capabilities.DatabasePostgreSQL:
		conn.Port, conn.Socket = 5432, "/run/racksail/postgresql/"+e.Version
	default:
		conn.Port, conn.Username, conn.Password = 6379, "", ""
	}
	d.made[id] = madeDatabase{owner: req.Owner.ID, name: req.Name, user: user, conn: conn}
	return capabilities.DatabasePlan{Database: id, User: user, Connection: conn}, nil
}

// Release implements capabilities.DatabaseProvisioning.
func (d *Databases) Release(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error) {
	if d.Err != nil {
		return nil, d.Err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, m := range d.made {
		if m.owner == owner {
			delete(d.made, id)
		}
	}
	return nil, nil
}

// Connection implements capabilities.DatabaseProvisioning.
func (d *Databases) Connection(ctx context.Context, rd store.Reader, database store.ID) (capabilities.DatabaseConnection, error) {
	if d.Err != nil {
		return capabilities.DatabaseConnection{}, d.Err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	m, ok := d.made[database]
	if !ok {
		return capabilities.DatabaseConnection{}, store.ErrNotFound.New("what", string(database))
	}
	return m.conn, nil
}

// Storage is a fake of storage.pools. Adopt finds every disk it is asked
// for unless Missing names its serial.
type Storage struct {
	// Err, when set, is what every call answers.
	Err error
	// Missing are serials of disks that aren't in the server, which Adopt
	// refuses.
	Missing []string

	mu        sync.Mutex
	pools     []capabilities.StoragePool
	volumes   []capabilities.StorageVolume
	kept      []capabilities.StorageVolume
	requests  []capabilities.VolumeRequest
	mounted   map[store.ID]map[string]string
	snapshots []capabilities.VolumeSnapshotRequest
}

var (
	_ capabilities.StorageAllocation = (*Storage)(nil)
	_ capabilities.VolumeSnapshotter = (*Storage)(nil)
	_ capabilities.ExistingChecker   = (*Storage)(nil)
)

// NewStorage returns a fake with the pools given, or one Btrfs pool called
// tank, mounted at /mnt/racksail/tank, without any.
func NewStorage(pools ...capabilities.StoragePool) *Storage {
	if len(pools) == 0 {
		pools = []capabilities.StoragePool{{
			ID: store.NewID("pool"), Name: "tank", Type: "btrfs", Mount: "/mnt/racksail/tank",
			SizeBytes: 4 << 40, FreeBytes: 3 << 40, Default: true, Snapshots: true, Quotas: true, Healthy: true,
		}}
	}
	return &Storage{pools: pools, mounted: map[store.ID]map[string]string{}}
}

// Requests lists what Allocate was asked, in order.
func (s *Storage) Requests() []capabilities.VolumeRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// Kept lists the volumes released with their data kept.
func (s *Storage) Kept() []capabilities.StorageVolume {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.kept)
}

// Pools implements capabilities.StorageAllocation.
func (s *Storage) Pools(ctx context.Context, rd store.Reader) ([]capabilities.StoragePool, error) {
	if s.Err != nil {
		return nil, s.Err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.pools), nil
}

// Allocate implements capabilities.StorageAllocation.
func (s *Storage) Allocate(ctx context.Context, rd store.Reader, req capabilities.VolumeRequest) (capabilities.VolumePlan, error) {
	if s.Err != nil {
		return capabilities.VolumePlan{}, s.Err
	}
	if err := req.Owner.Validate(); err != nil {
		return capabilities.VolumePlan{}, err
	}
	if req.Name == "" || req.Purpose == "" {
		return capabilities.VolumePlan{}, fmt.Errorf("a volume for %s needs a name and a purpose", req.Owner.ID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, req)
	i := slices.IndexFunc(s.pools, func(p capabilities.StoragePool) bool {
		return p.ID == req.Pool || req.Pool == "" && p.Default
	})
	if i < 0 {
		return capabilities.VolumePlan{}, store.ErrNotFound.New("what", string(req.Pool))
	}
	pool := s.pools[i]
	if req.QuotaBytes > pool.FreeBytes {
		return capabilities.VolumePlan{}, fmt.Errorf("pool %s has %d bytes free, fewer than the %d asked for", pool.Name, pool.FreeBytes, req.QuotaBytes)
	}
	dir := fmt.Sprintf("%s/%ss/%s/%s", pool.Mount, req.Purpose, req.Owner.ID, req.Name)
	if req.Existing != "" {
		if !strings.HasPrefix(req.Existing, pool.Mount+"/") || path.Clean(req.Existing) != req.Existing {
			return capabilities.VolumePlan{}, fmt.Errorf("%q isn't a directory of the pool %s", req.Existing, pool.Name)
		}
		dir = req.Existing
	} else if pool.ReadOnly {
		return capabilities.VolumePlan{}, fmt.Errorf("the pool %s is read-only until someone makes it writable", pool.Name)
	}
	for j, v := range s.volumes {
		if v.Owner == req.Owner.ID && v.Name == req.Name {
			v.QuotaBytes = req.QuotaBytes
			s.volumes[j] = v
			return capabilities.VolumePlan{Volume: v}, nil
		}
	}
	v := capabilities.StorageVolume{
		ID: store.NewID("vol"), Owner: req.Owner.ID, Name: req.Name, Pool: pool.ID, QuotaBytes: req.QuotaBytes, Path: dir,
	}
	// A pool that keeps snapshots keeps them of its datasets on ZFS and
	// of its subvolumes otherwise; data taken in place stays a directory.
	if pool.Snapshots && req.Existing == "" {
		v.Snapshots = "btrfs"
		if pool.Type == "zfs" {
			v.Snapshots, v.Dataset = "zfs", pool.Name+strings.TrimPrefix(dir, pool.Mount)
		}
	}
	s.volumes = append(s.volumes, v)
	return capabilities.VolumePlan{Volume: v}, nil
}

// ownFolders are where the storage module makes volumes at the top of a
// pool, one folder for each purpose.
var ownFolders = []string{"shares", "apps", "vms", "backups"}

// CheckExisting implements capabilities.ExistingChecker as the storage
// module does: the folder is one of the pool's, neither a hidden one nor
// one the module makes volumes in, and no other owner's volume is there,
// holds it or lies inside it.
func (s *Storage) CheckExisting(ctx context.Context, rd store.Reader, pool store.ID, dir string, owner store.ID) error {
	if s.Err != nil {
		return s.Err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.pools, func(p capabilities.StoragePool) bool { return p.ID == pool })
	if i < 0 {
		return store.ErrNotFound.New("what", string(pool))
	}
	p := s.pools[i]
	rel, ok := strings.CutPrefix(dir, p.Mount+"/")
	if !ok || rel == "" || path.Clean(dir) != dir {
		return i18n.ErrBadValue.New("reason", fmt.Sprintf("%s isn't a folder of the pool %s", dir, p.Name))
	}
	if top, _, _ := strings.Cut(rel, "/"); strings.HasPrefix(top, ".") || slices.Contains(ownFolders, top) {
		return i18n.ErrBadValue.New("reason", fmt.Sprintf("%s is where the pool keeps Racksail's own data", dir))
	}
	for _, v := range s.volumes {
		if v.Owner != owner && v.Pool == pool && (v.Path == dir || strings.HasPrefix(v.Path, dir+"/") || strings.HasPrefix(dir, v.Path+"/")) {
			return i18n.ErrBadValue.New("reason", fmt.Sprintf("%s keeps the data of %s", v.Path, v.Owner))
		}
	}
	return nil
}

// SnapshotRequests lists what SnapshotSteps was asked, in order.
func (s *Storage) SnapshotRequests() []capabilities.VolumeSnapshotRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.snapshots)
}

// SnapshotSteps implements capabilities.VolumeSnapshotter: a ZFS volume's
// dataset snapshots, or a Btrfs volume's read-only subvolumes in its
// pool's .snapshots directory, as the storage module takes them.
func (s *Storage) SnapshotSteps(ctx context.Context, rd store.Reader, req capabilities.VolumeSnapshotRequest) ([]agent.Step, error) {
	if s.Err != nil {
		return nil, s.Err
	}
	if err := req.Validate(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.volumes, func(v capabilities.StorageVolume) bool { return v.Owner == req.Owner && v.Name == req.Name })
	if i < 0 {
		return nil, store.ErrNotFound.New("what", "the volume "+req.Name+" of "+string(req.Owner))
	}
	v := s.volumes[i]
	j := slices.IndexFunc(s.pools, func(p capabilities.StoragePool) bool { return p.ID == v.Pool })
	switch {
	case j < 0:
		return nil, store.ErrNotFound.New("what", string(v.Pool))
	case v.Snapshots == "":
		return nil, fmt.Errorf("the volume %s of %s takes no snapshots", v.Name, v.Owner)
	case s.pools[j].ReadOnly:
		return nil, fmt.Errorf("the pool %s is read-only until someone makes it writable", s.pools[j].Name)
	}
	s.snapshots = append(s.snapshots, req)
	step := func(action, name string) agent.Step {
		if v.Snapshots == "zfs" {
			return agent.DatasetSnapshot.Step(agent.DatasetSnapshotInput{Dataset: v.Dataset, Snapshot: name, Action: action})
		}
		return agent.VolumeSnapshot.Step(agent.VolumeSnapshotInput{
			Path: v.Path, SnapshotDir: s.pools[j].Mount + "/.snapshots/" + string(v.ID), Name: name, Action: action,
		})
	}
	var steps []agent.Step
	if req.Take != "" {
		steps = append(steps, step("take", req.Take))
	}
	for _, name := range req.Delete {
		steps = append(steps, step("delete", name))
	}
	return steps, nil
}

// Adopt implements capabilities.StorageAllocation. A pool it keeps is
// mounted at /mnt/racksail/<name>, with a parity pool's data disks at
// /mnt/racksail/disks/<name>/<slot>; disks it doesn't keep are mounted
// under /mnt/racksail/import/<owner>.
func (s *Storage) Adopt(ctx context.Context, rd store.Reader, req capabilities.AdoptRequest) (capabilities.AdoptPlan, error) {
	if s.Err != nil {
		return capabilities.AdoptPlan{}, s.Err
	}
	if err := req.Validate(); err != nil {
		return capabilities.AdoptPlan{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range req.Pool.Disks {
		if slices.Contains(s.Missing, d.Serial) {
			return capabilities.AdoptPlan{}, store.ErrNotFound.New("what", d.Serial)
		}
	}
	name := req.Name
	if name == "" {
		name = req.Pool.Name
	}
	plan := capabilities.AdoptPlan{Mounts: map[string]string{}}
	top, disks := "/mnt/racksail/import/"+string(req.Owner.ID)+"/"+req.Pool.Name, "/mnt/racksail/import/"+string(req.Owner.ID)
	if req.Keep {
		if slices.ContainsFunc(s.pools, func(p capabilities.StoragePool) bool { return p.Name == name }) {
			return capabilities.AdoptPlan{}, fmt.Errorf("there is a pool called %s already", name)
		}
		top, disks = "/mnt/racksail/"+name, "/mnt/racksail/disks/"+name
		plan.Pool = capabilities.StoragePool{
			ID: store.NewID("pool"), Name: name, Type: adoptedType(req.Pool.Type), Mount: top,
			Snapshots: req.Pool.Type != "parity" && req.Pool.Type != "xfs", Quotas: req.Pool.Type != "parity" && req.Pool.Type != "xfs",
			Healthy: true, ReadOnly: true,
		}
		for _, d := range req.Pool.Disks {
			if d.Role == "data" {
				plan.Pool.SizeBytes += d.SizeBytes
			}
		}
		s.pools = append(s.pools, plan.Pool)
	}
	for _, place := range req.Pool.Places() {
		if place == req.Pool.Name {
			plan.Mounts[place] = top
		} else {
			plan.Mounts[place] = disks + "/" + place
		}
	}
	if !req.Keep {
		if s.mounted[req.Owner.ID] == nil {
			s.mounted[req.Owner.ID] = map[string]string{}
		}
		maps.Copy(s.mounted[req.Owner.ID], plan.Mounts)
	}
	return plan, nil
}

// adoptedType is the type of pool a source's pool becomes here: its disks
// with file systems of their own make a parity pool.
func adoptedType(source string) string {
	if source == "btrfs" || source == "zfs" {
		return source
	}
	return "parity"
}

// Mounted returns where the disks Adopt mounted for an owner without
// keeping them are, until Release.
func (s *Storage) Mounted(owner store.ID) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.mounted[owner])
}

// Release implements capabilities.StorageAllocation.
func (s *Storage) Release(ctx context.Context, rd store.Reader, owner store.ID, keepData bool) ([]changeset.Change, error) {
	if s.Err != nil {
		return nil, s.Err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.volumes = slices.DeleteFunc(s.volumes, func(v capabilities.StorageVolume) bool {
		if v.Owner == owner && keepData {
			s.kept = append(s.kept, v)
		}
		return v.Owner == owner
	})
	delete(s.mounted, owner)
	return nil, nil
}

// Volumes implements capabilities.StorageAllocation.
func (s *Storage) Volumes(ctx context.Context, rd store.Reader, owner store.ID) ([]capabilities.StorageVolume, error) {
	if s.Err != nil {
		return nil, s.Err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []capabilities.StorageVolume
	for _, v := range s.volumes {
		if v.Owner == owner {
			out = append(out, v)
		}
	}
	return out, nil
}
