package performance

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The module reads web hosting's sites and the databases module's servers
// as JSON, taking only the fields it needs, so it depends on their
// documented settings rather than on their code.

// siteSpec is what the module reads of a site's settings.
type siteSpec struct {
	Name      string `json:"name,omitempty"`
	Stack     string `json:"stack,omitempty"`
	Framework string `json:"framework,omitempty"`
	Runtime   struct {
		Version string `json:"version,omitempty"`
		Build   string `json:"build,omitempty"`
	} `json:"runtime,omitempty"`
	Source struct {
		Type string `json:"type,omitempty"`
	} `json:"source,omitempty"`
	Domains []struct {
		Name     string `json:"name,omitempty"`
		Redirect bool   `json:"redirect,omitempty"`
	} `json:"domains,omitempty"`
	Shared   []string          `json:"shared,omitempty"`
	AlwaysOn bool              `json:"alwaysOn,omitempty"`
	Database store.ID          `json:"database,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	PHP      struct {
		MemoryLimitMB int `json:"memoryLimitMB,omitempty"`
		UploadMaxMB   int `json:"uploadMaxMB,omitempty"`
		MaxExecutionS int `json:"maxExecutionSeconds,omitempty"`
		MaxInputVars  int `json:"maxInputVars,omitempty"`
		Workers       int `json:"workers,omitempty"`
		OPcache       struct {
			Disabled   bool `json:"disabled,omitempty"`
			MemoryMB   int  `json:"memoryMB,omitempty"`
			CheckFiles bool `json:"checkFiles,omitempty"`
			MaxFiles   int  `json:"maxFiles,omitempty"`
			JIT        bool `json:"jit,omitempty"`
		} `json:"opcache,omitempty"`
		Extensions []string `json:"extensions,omitempty"`
		INI        string   `json:"ini,omitempty"`
	} `json:"php,omitempty"`
	Rules struct {
		Cache *struct {
			Enabled       bool     `json:"enabled,omitempty"`
			TTLSeconds    int      `json:"ttlSeconds,omitempty"`
			BypassCookies []string `json:"bypassCookies,omitempty"`
			Exclude       []string `json:"exclude,omitempty"`
		} `json:"cache,omitempty"`
	} `json:"rules,omitempty"`
	Limits struct {
		MemoryMB int `json:"memoryMB,omitempty"`
		Tasks    int `json:"tasks,omitempty"`
	} `json:"limits,omitempty"`
	Suspended *json.RawMessage `json:"suspended,omitempty"`
}

// siteStatus is what the module reads of a site's status.
type siteStatus struct {
	store.Status
	URL     string   `json:"url,omitempty"`
	Hosts   []string `json:"hosts,omitempty"`
	Dir     string   `json:"dir,omitempty"`
	Units   []string `json:"units,omitempty"`
	Runtime *struct {
		Name    string `json:"name,omitempty"`
		Version string `json:"version,omitempty"`
		Path    string `json:"path,omitempty"`
	} `json:"runtime,omitempty"`
	Framework string `json:"framework,omitempty"`
	Detected  string `json:"detected,omitempty"`
	Suspended bool   `json:"suspended,omitempty"`
}

// site is a site of web hosting as the module sees it.
type site struct {
	res     *store.Resource
	spec    siteSpec
	status  siteStatus
	account string
	limits  account.AccountLimits
}

// Stacks whose sites run PHP-FPM, and the frameworks whose sites do when
// their stack is left to the framework.
var (
	phpStacks     = []string{"php", "apache"}
	phpFrameworks = []string{"wordpress", "laravel", "symfony", "drupal", "joomla", "magento"}
)

// accountLimits are what an account's processes may use together.
func accountLimits(ctx context.Context, rd store.Reader, scope store.Scope) (account.AccountLimits, error) {
	if scope.Level != store.ScopeAccount {
		return account.AccountLimits{}, nil
	}
	acct, err := account.Kind.Get(ctx, rd, scope.ID)
	if err != nil {
		return account.AccountLimits{}, err
	}
	return acct.Spec.Limits, nil
}

// readSite reads a site and its account.
func readSite(ctx context.Context, rd store.Reader, id store.ID) (*site, error) {
	r, err := rd.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if r.Kind != kindSite || r.Deleted() {
		return nil, store.ErrNotFound.New("what", string(id))
	}
	return siteOf(ctx, rd, r)
}

// siteOf decodes a site resource.
func siteOf(ctx context.Context, rd store.Reader, r *store.Resource) (*site, error) {
	s := &site{res: r}
	if err := json.Unmarshal(r.Spec, &s.spec); err != nil {
		return nil, fmt.Errorf("reading site %s: %w", r.ID, err)
	}
	if len(r.Status) > 0 {
		_ = json.Unmarshal(r.Status, &s.status)
	}
	if r.Scope.Level == store.ScopeAccount {
		acct, err := account.Kind.Get(ctx, rd, r.Scope.ID)
		if err != nil {
			return nil, err
		}
		s.account, s.limits = acct.Spec.Slug, acct.Spec.Limits
	}
	return s, nil
}

// php says whether the site runs PHP-FPM.
func (s *site) php() bool {
	if slices.Contains(phpStacks, s.spec.Stack) {
		return true
	}
	if s.spec.Stack != "" {
		return false
	}
	if s.status.Runtime != nil {
		return s.status.Runtime.Name == "php"
	}
	return slices.Contains(phpFrameworks, s.spec.Framework)
}

// app is the app the site runs, as presets and rules know apps: what its
// settings say, or what its files look like. WooCommerce runs on
// WordPress, so a site says so only through a preset of it.
func (s *site) app() string {
	for _, f := range []string{s.spec.Framework, s.status.Framework, s.status.Detected} {
		switch f {
		case "wordpress", "laravel", "magento":
			return f
		}
	}
	return ""
}

// name is how messages name the site: its main domain, or its name.
func (s *site) name() string {
	for _, d := range s.spec.Domains {
		if !d.Redirect {
			return d.Name
		}
	}
	return s.spec.Name
}

// stem is the site's name on the server, which its sockets carry.
func (s *site) stem() string { return s.account + "-" + s.spec.Name }

// unit is the service that runs the site's PHP-FPM.
func (s *site) unit() string { return "racksail-site-" + s.stem() + ".service" }

// dir is where the site's files are.
func (s *site) dir() string { return path.Join(system.AccountDir(s.account), "sites", s.spec.Name) }

// direct says the site's files are edited in place rather than deployed.
func (s *site) direct() bool { return s.spec.Source.Type == "" || s.spec.Source.Type == "direct" }

// suspended says the site is offline.
func (s *site) suspended() bool { return s.spec.Suspended != nil || s.status.Suspended }

// The settings web hosting gives a PHP site that leaves them out.
const (
	siteDefaultWorkers  = 5
	siteDefaultOPcache  = 128
	siteDefaultMaxFiles = 20000
	siteDefaultMemory   = 256
)

func (s *site) workers() int   { return orDefault(s.spec.PHP.Workers, siteDefaultWorkers) }
func (s *site) opcacheMB() int { return orDefault(s.spec.PHP.OPcache.MemoryMB, siteDefaultOPcache) }
func (s *site) maxFiles() int {
	return orDefault(s.spec.PHP.OPcache.MaxFiles, siteDefaultMaxFiles)
}
func (s *site) memoryLimitMB() int { return orDefault(s.spec.PHP.MemoryLimitMB, siteDefaultMemory) }

// pageCache says whether the edge answers the site's anonymous visitors
// from its page cache.
func (s *site) pageCache() bool { return s.spec.Rules.Cache != nil && s.spec.Rules.Cache.Enabled }

// serverSpec is what the module reads of a database server's settings.
type serverSpec struct {
	Name           string            `json:"name,omitempty"`
	Engine         string            `json:"engine,omitempty"`
	Version        string            `json:"version,omitempty"`
	Port           int               `json:"port,omitempty"`
	MemoryMB       int               `json:"memoryMB,omitempty"`
	MaxConnections int               `json:"maxConnections,omitempty"`
	Settings       map[string]string `json:"settings,omitempty"`
	Password       string            `json:"password,omitempty"`
	SlowQueries    struct {
		Disabled    bool `json:"disabled,omitempty"`
		ThresholdMS int  `json:"thresholdMs,omitempty"`
	} `json:"slowQueries,omitempty"`
	Limits struct {
		MemoryMaxMB int `json:"memoryMaxMB,omitempty"`
	} `json:"limits,omitempty"`
}

// slowQuery is a kind of slow query the databases module found.
type slowQuery struct {
	ID          string   `json:"id,omitempty"`
	Fingerprint string   `json:"fingerprint,omitempty"`
	Database    string   `json:"database,omitempty"`
	Count       int64    `json:"count,omitempty"`
	TotalMS     float64  `json:"totalMs,omitempty"`
	MaxMS       float64  `json:"maxMs,omitempty"`
	RowsRead    int64    `json:"rowsRead,omitempty"`
	Suggestions []string `json:"suggestions,omitempty"`
}

// serverStatus is what the module reads of a database server's status.
type serverStatus struct {
	store.Status
	Engine      string      `json:"engine,omitempty"`
	Version     string      `json:"version,omitempty"`
	Unit        string      `json:"unit,omitempty"`
	Socket      string      `json:"socket,omitempty"`
	Port        int         `json:"port,omitempty"`
	Running     bool        `json:"running,omitempty"`
	Databases   int         `json:"databases,omitempty"`
	SizeBytes   int64       `json:"sizeBytes,omitempty"`
	Connections int         `json:"connections,omitempty"`
	SlowQueries []slowQuery `json:"slowQueries,omitempty"`
}

// server is a database server as the module sees it.
type server struct {
	res     *store.Resource
	spec    serverSpec
	status  serverStatus
	account string
	limits  account.AccountLimits
}

// readServer reads a database server.
func readServer(ctx context.Context, rd store.Reader, id store.ID) (*server, error) {
	r, err := rd.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if r.Kind != kindServer || r.Deleted() {
		return nil, store.ErrNotFound.New("what", string(id))
	}
	return serverOf(ctx, rd, r)
}

// serverOf decodes a database server resource.
func serverOf(ctx context.Context, rd store.Reader, r *store.Resource) (*server, error) {
	s := &server{res: r}
	if err := json.Unmarshal(r.Spec, &s.spec); err != nil {
		return nil, fmt.Errorf("reading database server %s: %w", r.ID, err)
	}
	if len(r.Status) > 0 {
		_ = json.Unmarshal(r.Status, &s.status)
	}
	if r.Scope.Level == store.ScopeAccount {
		acct, err := account.Kind.Get(ctx, rd, r.Scope.ID)
		if err != nil {
			return nil, err
		}
		s.account, s.limits = acct.Spec.Slug, acct.Spec.Limits
	}
	return s, nil
}

// Engines, as the databases module names them.
const (
	engineMariaDB    = "mariadb"
	engineMySQL      = "mysql"
	enginePercona    = "percona"
	enginePostgreSQL = "postgresql"
	engineValkey     = "valkey"
	engineMemcached  = "memcached"
)

// mysqlFamily says whether the server speaks MySQL.
func (s *server) mysqlFamily() bool {
	return s.spec.Engine == engineMariaDB || s.spec.Engine == engineMySQL || s.spec.Engine == enginePercona
}

// cache says whether the server is a key-value cache.
func (s *server) cache() bool {
	return s.spec.Engine == engineValkey || s.spec.Engine == engineMemcached
}

// The settings the databases module gives a server that leaves them out.
const (
	serverDefaultMemory       = 256
	serverDefaultCacheMemory  = 64
	mysqlDefaultConnections   = 150
	postgresDefaultConnection = 100
	memcachedDefaultClients   = 1024
)

func (s *server) memoryMB() int {
	if s.cache() {
		return orDefault(s.spec.MemoryMB, serverDefaultCacheMemory)
	}
	return orDefault(s.spec.MemoryMB, serverDefaultMemory)
}

func (s *server) maxConnections() int {
	switch {
	case s.mysqlFamily():
		return orDefault(s.spec.MaxConnections, mysqlDefaultConnections)
	case s.spec.Engine == enginePostgreSQL:
		return orDefault(s.spec.MaxConnections, postgresDefaultConnection)
	case s.spec.Engine == engineMemcached:
		return orDefault(s.spec.MaxConnections, memcachedDefaultClients)
	}
	return s.spec.MaxConnections
}

// input names the server for the agent's operations.
func (s *server) input() DatabaseInput {
	version := s.status.Version
	if version == "" {
		version = s.spec.Version
	}
	return DatabaseInput{Engine: s.spec.Engine, Version: version, Server: s.spec.Name, Account: s.account, Port: s.spec.Port}
}

// target is a site or a database server.
type target struct {
	site   *site
	server *server
}

func (t target) res() *store.Resource {
	if t.site != nil {
		return t.site.res
	}
	return t.server.res
}

// name is how messages name the target.
func (t target) name() string {
	if t.site != nil {
		return t.site.name()
	}
	return t.server.spec.Name
}

// limits are what the target's account may use, empty for the server's
// own.
func (t target) limits() account.AccountLimits {
	if t.site != nil {
		return t.site.limits
	}
	return t.server.limits
}

// readTarget reads a site or a database server.
func readTarget(ctx context.Context, rd store.Reader, id store.ID) (target, error) {
	r, err := rd.Get(ctx, id)
	if err != nil {
		return target{}, err
	}
	if r.Deleted() {
		return target{}, store.ErrNotFound.New("what", string(id))
	}
	switch r.Kind {
	case kindSite:
		s, err := siteOf(ctx, rd, r)
		return target{site: s}, err
	case kindServer:
		s, err := serverOf(ctx, rd, r)
		return target{server: s}, err
	}
	return target{}, ErrNotTarget.New("what", string(id))
}

// eachOf calls fn with every resource of a kind that isn't being deleted.
// A kind the panel doesn't have, as in tests without its module, has none.
func eachOf(ctx context.Context, rd store.Reader, kinds *store.KindRegistry, kind string, fn func(*store.Resource) error) error {
	if kinds != nil {
		if _, ok := kinds.Get(kind); !ok {
			return nil
		}
	}
	q := store.Query{Kind: kind, Limit: store.MaxLimit}
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return err
		}
		for _, r := range page.Items {
			if r.Deleted() {
				continue
			}
			if err := fn(r); err != nil {
				return err
			}
		}
		if page.Next == "" {
			return nil
		}
		q.Cursor = page.Next
	}
}

// listIndexed lists the resources of one of the module's kinds whose index
// has a value, leaving out those being deleted.
func listIndexed[S, T any](ctx context.Context, rd store.Reader, kind *store.KindOf[S, T], index, value string) ([]*store.Object[S, T], error) {
	q := store.Query{Kind: kind.Name(), Index: map[string]string{index: value}, Limit: store.MaxLimit}
	var out []*store.Object[S, T]
	for {
		objs, next, err := kind.List(ctx, rd, q)
		if err != nil {
			return nil, err
		}
		for _, o := range objs {
			if !o.Deleted() {
				out = append(out, o)
			}
		}
		if next == "" {
			return out, nil
		}
		q.Cursor = next
	}
}

// listAll lists every resource of one of the module's kinds that isn't
// being deleted.
func listAll[S, T any](ctx context.Context, rd store.Reader, kind *store.KindOf[S, T]) ([]*store.Object[S, T], error) {
	q := store.Query{Kind: kind.Name(), Limit: store.MaxLimit}
	var out []*store.Object[S, T]
	for {
		objs, next, err := kind.List(ctx, rd, q)
		if err != nil {
			return nil, err
		}
		for _, o := range objs {
			if !o.Deleted() {
				out = append(out, o)
			}
		}
		if next == "" {
			return out, nil
		}
		q.Cursor = next
	}
}

func sortStrings(s []string) { slices.Sort(s) }

func orDefault(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

// decodeJSON reads settings into what the module takes of them.
func decodeJSON(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, v)
}
