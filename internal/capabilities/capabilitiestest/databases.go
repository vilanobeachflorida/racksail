package capabilitiestest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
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

// Storage is a fake of storage.pools.
type Storage struct {
	// Err, when set, is what every call answers.
	Err error

	mu       sync.Mutex
	pools    []capabilities.StoragePool
	volumes  []capabilities.StorageVolume
	kept     []capabilities.StorageVolume
	requests []capabilities.VolumeRequest
}

var _ capabilities.StorageAllocation = (*Storage)(nil)

// NewStorage returns a fake with the pools given, or one Btrfs pool called
// tank, mounted at /mnt/racksail/tank, without any.
func NewStorage(pools ...capabilities.StoragePool) *Storage {
	if len(pools) == 0 {
		pools = []capabilities.StoragePool{{
			ID: store.NewID("pool"), Name: "tank", Type: "btrfs", Mount: "/mnt/racksail/tank",
			SizeBytes: 4 << 40, FreeBytes: 3 << 40, Default: true, Snapshots: true, Quotas: true, Healthy: true,
		}}
	}
	return &Storage{pools: pools}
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
	for j, v := range s.volumes {
		if v.Owner == req.Owner.ID && v.Name == req.Name {
			v.QuotaBytes = req.QuotaBytes
			s.volumes[j] = v
			return capabilities.VolumePlan{Volume: v}, nil
		}
	}
	v := capabilities.StorageVolume{
		ID: store.NewID("vol"), Owner: req.Owner.ID, Name: req.Name, Pool: pool.ID, QuotaBytes: req.QuotaBytes,
		Path: fmt.Sprintf("%s/%ss/%s/%s", pool.Mount, req.Purpose, req.Owner.ID, req.Name),
	}
	s.volumes = append(s.volumes, v)
	return capabilities.VolumePlan{Volume: v}, nil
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
