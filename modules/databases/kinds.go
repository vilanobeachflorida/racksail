package databases

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge/publishing"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// ServerSpec is a database server: an engine and version running as a unit
// of its own, shared by the accounts on this server or dedicated to one.
type ServerSpec struct {
	Name    string `json:"name" doc:"The server's name, which names its unit and directories: lowercase letters, digits and hyphens" example:"main"`
	Engine  string `json:"engine" enum:"mariadb,mysql,percona,postgresql,valkey,memcached" doc:"The database engine it runs"`
	Version string `json:"version,omitempty" doc:"The engine's version; the engine's default when left out" example:"11.8"`
	// Default makes the server where new databases of its family go when
	// they name no server.
	Default bool `json:"default,omitempty" doc:"Whether new databases of its engine's family go to this server when they name none"`
	Port    int  `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"The TCP port it listens on; the next free one from the engine's usual port when left out, or for a server of an account's own from 20000 up to 29999, such as 23306 for MySQL, and none for a cache reached on its socket alone"`
	// RemoteAccess lets users allowed to connect from other machines in.
	RemoteAccess   bool              `json:"remoteAccess,omitempty" doc:"Whether it listens on every address, so users allowed to connect from other machines can; the firewall still only lets their networks in"`
	MemoryMB       int               `json:"memoryMB,omitempty" minimum:"0" maximum:"1048576" doc:"Memory for its caches and buffers, in MB"`
	MaxConnections int               `json:"maxConnections,omitempty" minimum:"0" maximum:"100000" doc:"How many clients may connect at once; the engine's usual number when left out"`
	SlowQueries    SlowQuerySettings `json:"slowQueries,omitzero" doc:"Which queries are recorded as slow"`
	// Settings are further engine settings from the allowlist.
	Settings map[string]string `json:"settings,omitempty" doc:"Further engine settings, by the engine's name for them, such as max_allowed_packet or work_mem"`
	Limits   ServerLimits      `json:"limits,omitzero" doc:"How much of the machine the server may use"`
	// Persistence and Eviction are Valkey's.
	Persistence string `json:"persistence,omitempty" enum:"none,snapshot,log" doc:"What Valkey keeps on disk: nothing, snapshots, or a log of every write"`
	Eviction    string `json:"eviction,omitempty" enum:"allkeys-lru,allkeys-lfu,volatile-lru,volatile-lfu,allkeys-random,volatile-ttl,noeviction" doc:"What Valkey drops once its memory is full"`
	// Password is what Valkey clients sign in with. A server that others
	// than its own account could reach, a shared one or one listening on
	// TCP, always has one: the module makes it when none is set.
	Password    string `json:"password,omitempty" doc:"A reference to the password Valkey clients sign in with; Racksail makes one for a server other accounts could reach when none is set"`
	Description string `json:"description,omitempty" maxLength:"200" doc:"What the server is for"`
	// Replica is where the server keeps a replica of itself on another
	// server of the cluster, which a standby pair of the server it runs
	// on sets: MariaDB and PostgreSQL servers listening on a port keep
	// one, and others ignore it, as does the server once it runs there.
	// Nothing else may set or move it (checkReplica, carryReplica), since
	// a server keeping a replica listens on the network and lets the
	// replica's server in.
	Replica *ReplicaPlace `json:"replica,omitempty" readOnly:"true" doc:"Where it keeps a replica of itself on another server of the cluster, which only a standby pair of the server it runs on sets; MariaDB and PostgreSQL servers on a port keep one"`
}

// ReplicaPlace is where a database server keeps its replica.
type ReplicaPlace struct {
	On store.ID `json:"on,omitempty" doc:"The server of the cluster the replica runs on; the panel's own when left out"`
}

// SlowQuerySettings say which queries are recorded as slow.
type SlowQuerySettings struct {
	Disabled    bool `json:"disabled,omitempty" doc:"Whether slow queries go unrecorded"`
	ThresholdMS int  `json:"thresholdMs,omitempty" minimum:"0" maximum:"3600000" doc:"Queries slower than this many milliseconds are recorded; one second when left out"`
}

// ServerLimits are what the server's unit may use of the machine.
type ServerLimits struct {
	MemoryMaxMB     int `json:"memoryMaxMB,omitempty" minimum:"0" doc:"The most memory the server may use, in MB; it is stopped past it"`
	CPUQuotaPercent int `json:"cpuQuotaPercent,omitempty" minimum:"0" maximum:"409600" doc:"How much CPU time it may use, in percent of one CPU"`
}

// ServerStatus is what the server was last seen as.
type ServerStatus struct {
	store.Status
	// Engine and Version are what made the server's data, which differ
	// from the spec while it switches.
	Engine  string `json:"engine,omitempty" doc:"The engine that made the server's data"`
	Version string `json:"version,omitempty" doc:"The engine version that made the server's data"`
	Unit    string `json:"unit,omitempty" doc:"The server's systemd unit"`
	Socket  string `json:"socket,omitempty" doc:"Where clients on this machine connect"`
	Port    int    `json:"port,omitempty" doc:"The TCP port it listens on"`
	// Running says the unit was active when last looked at.
	Running     bool      `json:"running,omitempty" doc:"Whether the server was running when last checked"`
	Databases   int       `json:"databases,omitempty" doc:"How many databases it holds"`
	SizeBytes   int64     `json:"sizeBytes,omitempty" doc:"How much its databases take, in bytes"`
	Connections int       `json:"connections,omitempty" doc:"How many clients were connected when last measured"`
	MeasuredAt  time.Time `json:"measuredAt,omitzero" doc:"When its databases were last measured"`
	// SlowQueries are digests of the slowest queries of the last week.
	SlowQueries   []SlowQueryDigest `json:"slowQueries,omitempty" doc:"The slowest kinds of query of the last week, slowest first"`
	SlowLogOffset int64             `json:"slowLogOffset,omitempty" doc:"How far into the slow query log the server's queries were read"`
	SlowCheckedAt time.Time         `json:"slowCheckedAt,omitzero" doc:"When slow queries were last collected"`
	SlowResetAt   time.Time         `json:"slowResetAt,omitzero" doc:"When PostgreSQL's statement statistics last started over"`
	// Replica is where the server last kept its replica, which goes once
	// it keeps none there.
	Replica *ReplicaPlace `json:"replica,omitempty" doc:"Where the server last kept its replica"`
}

// SlowQueryDigest is one kind of slow query: the queries that differ only
// in their values, with how often and how slowly they ran.
type SlowQueryDigest struct {
	ID          string    `json:"id" doc:"What tells the kind of query apart"`
	Fingerprint string    `json:"fingerprint" doc:"The query with its values replaced by question marks"`
	Example     string    `json:"example,omitempty" doc:"One query of the kind, with its values replaced"`
	Database    string    `json:"database,omitempty" doc:"The database it ran in"`
	User        string    `json:"user,omitempty" doc:"The user who ran it"`
	Count       int64     `json:"count" doc:"How many times it ran slowly"`
	TotalMS     float64   `json:"totalMs" doc:"How long it ran in all, in milliseconds"`
	MaxMS       float64   `json:"maxMs" doc:"Its slowest run, in milliseconds"`
	RowsSent    int64     `json:"rowsSent,omitempty" doc:"Rows it returned in all"`
	RowsRead    int64     `json:"rowsRead,omitempty" doc:"Rows it read in all"`
	FirstSeen   time.Time `json:"firstSeen" doc:"When it first ran slowly"`
	LastSeen    time.Time `json:"lastSeen" doc:"When it last ran slowly"`
	Suggestions []string  `json:"suggestions,omitempty" doc:"Indexes that would let it read fewer rows, as statements to create them"`
}

// AvgMS is how long the query took on average.
func (d SlowQueryDigest) AvgMS() float64 {
	if d.Count == 0 {
		return 0
	}
	return d.TotalMS / float64(d.Count)
}

// SwitchEngineInput asks a server to move to another engine or version.
type SwitchEngineInput struct {
	Engine  string `json:"engine" enum:"mariadb,mysql,percona,postgresql" doc:"The engine to switch to"`
	Version string `json:"version" doc:"The version to switch to"`
	// AcceptWarnings switches in spite of what the compatibility check
	// warns about; what it finds blocking always stops the switch.
	AcceptWarnings bool `json:"acceptWarnings,omitempty" doc:"Whether to switch in spite of the compatibility check's warnings"`
}

// Server is the databases.server kind.
var Server = store.Define[ServerSpec, ServerStatus](store.KindInfo{
	Name: "databases.server", Prefix: "dbserver", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeAccount},
	Title: "Database server", Plural: "servers",
	Description: "A database server: MariaDB, MySQL, Percona Server, PostgreSQL, Valkey or Memcached at a version of its own, " +
		"shared by the accounts on this machine or dedicated to one, running as a sandboxed systemd unit. Its software is installed the first time a server of its engine and version is created.",
	Indexes: []store.Index{
		{Name: "name", Path: "name", Unique: true, Conflict: ErrServerTaken},
		{Name: "engine", Path: "engine"},
		{Name: "port", Path: "port", Unique: true, Conflict: ErrPortTaken},
	},
	Risks: store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskCritical},
	Backup: store.Backup{ArchiveExclude: true, ArchiveReason: "The archive carries a server's databases and users as items of their own, which an import puts on a server where the archive goes; " +
		"what a server keeps itself is configuration made from its settings and, for Valkey, a snapshot of its cache."},
	Actions: []store.Action{
		{
			Name: "restart", Title: "Restart", Summary: "Restart the database server",
			Description: "Stops and starts the server, which ends every connection to it for a moment.",
			Risk:        store.RiskMedium,
		},
		{
			Name: "switch_engine", Title: "Switch engine", ChangeTitle: "Switch a database server's engine", Summary: "Move the server to another engine or a newer version",
			Description: "Dumps every database, keeps the old data aside, starts the new engine and loads the dumps into it with the same databases, users and grants. " +
				"MariaDB, MySQL and Percona Server switch between each other; PostgreSQL moves to a newer version. The compatibility check runs first and stops the switch when something can't move.",
			Risk: store.RiskHigh, Past: "engine_switched", Input: SwitchEngineInput{}, Long: true,
		},
	},
	UI: store.UIHints{
		Icon: "server", TitleField: "name", SubtitleField: "engine",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.engine", Format: "badge"}, {Field: "spec.version"}, {Field: "spec.port"}, {Field: "status.sizeBytes", Format: "bytes"}, {Field: "status.phase", Format: "status"}},
		Groups: []store.FieldGroup{
			{Name: "engine", Fields: []string{"name", "engine", "version", "default", "description"}},
			{Name: "network", Fields: []string{"port", "remoteAccess"}},
			{Name: "tuning", Fields: []string{"memoryMB", "maxConnections", "slowQueries", "settings", "limits", "persistence", "eviction"}, Advanced: true},
		},
		Fields: map[string]store.FieldHint{
			"name":     {CreateOnly: true, Placeholder: "main"},
			"engine":   {CreateOnly: true, Widget: "select"},
			"version":  {CreateOnly: true},
			"password": {Sensitive: true},
		},
	},
})

// DatabaseSpec is a database on a server.
type DatabaseSpec struct {
	// Server is where the database is; when a new one names none, the
	// default server of the MySQL family takes it, or else PostgreSQL's.
	Server store.ID `json:"server,omitempty" doc:"The database server it is on; when a new database names none, the default MySQL-family server, or else the default PostgreSQL server"`
	// Name is the database's name on its server; on a shared server it
	// starts with the account's name.
	Name      string `json:"name" doc:"The database's name on its server; on a shared server it starts with the account's name and an underscore" example:"acme_shop"`
	Charset   string `json:"charset,omitempty" doc:"Its default character set, on MySQL-family servers; utf8mb4 when left out"`
	Collation string `json:"collation,omitempty" doc:"Its default collation, on MySQL-family servers; the character set's default when left out"`
	// QuotaBytes is how much the database may take; KeepWritable lets
	// writes go on past it, with a warning, instead of locking them.
	QuotaBytes   int64 `json:"quotaBytes,omitempty" minimum:"0" doc:"How much the database may take, in bytes; no limit when left out"`
	KeepWritable bool  `json:"keepWritable,omitempty" doc:"Whether writes go on over the quota, with a warning, instead of being locked until it shrinks"`
	// Source makes the database start as a copy of another.
	Source      *DatabaseSource `json:"source,omitempty" doc:"Another database the new one starts as a copy of, as a clone for staging"`
	Description string          `json:"description,omitempty" maxLength:"200" doc:"What the database is for"`
}

// DatabaseSource is the database a new one is copied from.
type DatabaseSource struct {
	Database store.ID `json:"database" doc:"The database copied"`
}

// DatabaseStatus is what the database was last seen as.
type DatabaseStatus struct {
	store.Status
	Engine     string    `json:"engine,omitempty" doc:"The engine of the server it is on"`
	SizeBytes  int64     `json:"sizeBytes,omitempty" doc:"How much it takes, in bytes"`
	Tables     int       `json:"tables,omitempty" doc:"How many tables it has"`
	MeasuredAt time.Time `json:"measuredAt,omitzero" doc:"When it was last measured"`
	// QuotaPercent is how much of its quota it takes.
	QuotaPercent int `json:"quotaPercent,omitempty" doc:"How much of its quota it takes, in percent"`
	// Warning says it is close to its quota, and WriteLocked that writes
	// are locked because it is over.
	Warning     bool      `json:"warning,omitempty" doc:"Whether it is close to its quota"`
	WriteLocked bool      `json:"writeLocked,omitempty" doc:"Whether writes are locked because it is over its quota"`
	LockedAt    time.Time `json:"lockedAt,omitzero" doc:"When its writes were locked"`
	// Copied says the copy of its source was made.
	Copied bool `json:"copied,omitempty" doc:"Whether the copy of its source was made"`
	// Dumps are its restore points, newest first.
	Dumps []DumpInfo `json:"dumps,omitempty" doc:"Its dumps, newest first"`
}

// DumpInfo is a dump of a database kept on its server.
type DumpInfo struct {
	Name      string    `json:"name" doc:"The dump's name, which restoring it names" example:"20261019-120000"`
	Time      time.Time `json:"time" doc:"When it was made"`
	SizeBytes int64     `json:"sizeBytes,omitempty" doc:"Its size, in bytes"`
	Label     string    `json:"label,omitempty" doc:"Why it was made"`
	Engine    string    `json:"engine,omitempty" doc:"The engine and version that wrote it"`
}

// ImportInput loads an SQL file into a database.
type ImportInput struct {
	// Path is relative to the account's directory, or to the server's
	// transfer directory for a database of the server's own.
	Path string `json:"path" doc:"The SQL file to load, relative to the account's directory; plain or gzip-compressed" example:"imports/shop.sql.gz"`
	// Replace empties the database first.
	Replace bool `json:"replace,omitempty" doc:"Whether to empty the database before loading the file"`
}

// ExportInput writes a database out as SQL.
type ExportInput struct {
	Path string `json:"path,omitempty" doc:"Where to write the dump, relative to the account's directory; databases/<name>-<time>.sql.gz when left out" example:"databases/shop.sql.gz"`
}

// DumpInput keeps a dump of a database as a restore point.
type DumpInput struct {
	Label string `json:"label,omitempty" maxLength:"100" doc:"Why the dump is made, shown with it"`
}

// RestoreInput loads one of a database's dumps back.
type RestoreInput struct {
	Dump string `json:"dump" doc:"The name of the dump to restore" example:"20261019-120000"`
}

// DumpOutput says where a dump or an export went.
type DumpOutput struct {
	Name      string `json:"name,omitempty" doc:"The dump's name"`
	Path      string `json:"path,omitempty" doc:"Where the file was written"`
	SizeBytes int64  `json:"sizeBytes,omitempty" doc:"The file's size, in bytes"`
}

// MeasureOutput is what measuring a database found.
type MeasureOutput struct {
	SizeBytes int64 `json:"sizeBytes" doc:"How much the database takes, in bytes"`
	Tables    int   `json:"tables" doc:"How many tables it has"`
}

// Database is the databases.database kind.
var Database = store.Define[DatabaseSpec, DatabaseStatus](store.KindInfo{
	Name: "databases.database", Prefix: "db", Scope: store.ScopeAccount, Levels: []store.ScopeLevel{store.ScopeServer},
	Title: "Database", Plural: "databases",
	Description: "A database on a database server, with its size measured against its quota: past the quota its writes are locked until it shrinks. " +
		"It can be filled from an SQL file, exported, dumped and restored, and copied for staging.",
	Indexes: []store.Index{{Name: "onServer", Path: "server"}, {Name: "name", Path: "name"}},
	Actions: []store.Action{
		{
			Name: "import", Title: "Import SQL", ChangeTitle: "Import SQL into a database", Summary: "Load an SQL file into the database",
			Description: "Loads an SQL file from the account's directory into the database, plain or gzip-compressed, emptying the database first when asked.",
			Risk:        store.RiskHigh, Input: ImportInput{}, Long: true, Destructive: true, Past: "imported",
		},
		{
			Name: "export", Title: "Export SQL", ChangeTitle: "Export a database as SQL", Summary: "Write the database out as an SQL file",
			Description: "Dumps the database as a gzip-compressed SQL file into the account's directory.",
			Risk:        store.RiskLow, Input: ExportInput{}, Output: DumpOutput{}, Long: true, Past: "exported",
		},
		{
			Name: "dump", Title: "Dump", Summary: "Keep a dump of the database as a restore point",
			Description: "Dumps the database on its server, where the dump is kept as a restore point; the newest ten are kept.",
			Risk:        store.RiskLow, Input: DumpInput{}, Output: DumpOutput{}, Long: true, Past: "dumped",
		},
		{
			Name: "restore", Title: "Restore", Summary: "Put the database back as one of its dumps has it",
			Description: "Empties the database and loads one of its dumps back, after keeping a dump of how it is now.",
			Risk:        store.RiskHigh, Input: RestoreInput{}, Long: true, Destructive: true, Past: "restored",
		},
		{
			Name: "optimize", Title: "Optimize", Summary: "Rebuild the database's tables and statistics",
			Description: "Rebuilds tables to give back unused space and refreshes the statistics query plans are made from.",
			Risk:        store.RiskLow, Long: true, Past: "optimized",
		},
		{
			Name: "measure", Title: "Measure", Summary: "Measure the database's size now",
			Description: "Measures how much the database takes and checks it against its quota, which otherwise happens every few minutes.",
			Risk:        store.RiskLow, Output: MeasureOutput{}, Past: "measured",
		},
	},
	UI: store.UIHints{
		Icon: "database", TitleField: "name", SubtitleField: "description",
		Columns: []store.Column{{Field: "spec.name"}, {Field: "spec.server", Format: "link"}, {Field: "status.sizeBytes", Format: "bytes"}, {Field: "spec.quotaBytes", Format: "bytes"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"server":          {Widget: "resource", Kind: "databases.server", CreateOnly: true},
			"name":            {CreateOnly: true},
			"quotaBytes":      {Widget: "size"},
			"source.database": {Widget: "resource", Kind: "databases.database", CreateOnly: true},
			"charset":         {Advanced: true, CreateOnly: true},
			"collation":       {Advanced: true, CreateOnly: true},
		},
	},
})

// UserSpec is a user of a database server.
type UserSpec struct {
	// Server is where the user signs in; when a new user names none, the
	// server of the first database it may use.
	Server   store.ID `json:"server,omitempty" doc:"The database server the user signs in to; when a new user names none, the server of the first database it may use"`
	Username string   `json:"username" doc:"The user's name on its server; on a shared server it starts with the account's name and an underscore" example:"acme_shop"`
	// Password and PasswordHash refer to the user's password, or to a hash
	// of it in the engine's own form, as imported users bring.
	Password     string  `json:"password,omitempty" doc:"A reference to the user's password, set through the change's secrets"`
	PasswordHash string  `json:"passwordHash,omitempty" doc:"A reference to a hash of the password in the engine's own form, as users imported from elsewhere have"`
	Grants       []Grant `json:"grants,omitempty" doc:"The databases the user may use, and how"`
	// RemoteHosts lets the user connect from other machines.
	RemoteHosts     []string `json:"remoteHosts,omitempty" doc:"Addresses or networks the user may connect from besides this machine, such as 203.0.113.7 or 10.0.0.0/8; the firewall lets them in" example:"[\"203.0.113.7\"]"`
	MaxConnections  int      `json:"maxConnections,omitempty" minimum:"0" maximum:"100000" doc:"How many connections the user may have at once; no limit when left out"`
	MaxQuerySeconds int      `json:"maxQuerySeconds,omitempty" minimum:"0" maximum:"86400" doc:"How long one of the user's queries may run before it is stopped, in seconds; no limit when left out"`
	Description     string   `json:"description,omitempty" maxLength:"200" doc:"What the user is for"`
}

// Grant gives a user access to a database.
type Grant struct {
	Database store.ID `json:"database" doc:"The database"`
	Access   string   `json:"access" enum:"all,readwrite,readonly" doc:"all to change its tables as well as their rows, readwrite to change rows, readonly to read them"`
}

// UserStatus is what the user was last seen as.
type UserStatus struct {
	store.Status
	// PasswordApplied is the reference of the password the server has.
	PasswordApplied string    `json:"passwordApplied,omitempty" doc:"The password the server was last given, as a reference"`
	Hosts           []string  `json:"hosts,omitempty" doc:"Where the user may connect from, as the server keeps it"`
	Engine          string    `json:"engine,omitempty" doc:"The engine of its server"`
	RotatedAt       time.Time `json:"rotatedAt,omitzero" doc:"When the user's password last changed"`
}

// User is the databases.user kind.
var User = store.Define[UserSpec, UserStatus](store.KindInfo{
	Name: "databases.user", Prefix: "dbuser", Scope: store.ScopeAccount, Levels: []store.ScopeLevel{store.ScopeServer},
	Title: "Database user", Plural: "users",
	Description: "A user of a database server, with the databases it may use and how, where it may connect from, " +
		"and how many connections and how long a query it may have. Its password is set through the change's secrets and rotated with rotateDatabasesUserPassword.",
	Indexes: []store.Index{{Name: "onServer", Path: "server"}, {Name: "username", Path: "username"}, {Name: "database", Path: "grants.database"}},
	Risks:   store.Risks{Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "key-round", TitleField: "username", SubtitleField: "description",
		Columns: []store.Column{{Field: "spec.username"}, {Field: "spec.server", Format: "link"}, {Field: "spec.grants"}, {Field: "status.phase", Format: "status"}},
		Fields: map[string]store.FieldHint{
			"server":          {Widget: "resource", Kind: "databases.server", CreateOnly: true},
			"username":        {CreateOnly: true},
			"password":        {Sensitive: true},
			"passwordHash":    {Sensitive: true, Advanced: true},
			"grants.database": {Widget: "resource", Kind: "databases.database"},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
})

// AdminerSpec is Adminer, the web interface to databases.
type AdminerSpec struct {
	// Host is the name Adminer is served at.
	Host string `json:"host,omitempty" doc:"The host name Adminer is served at; when left out, a name under the server's own, or a port of the server while the panel has no full host name" example:"adminer.example.com"`
}

// AdminerStatus is where Adminer is reached.
type AdminerStatus struct {
	store.Status
	URL  string `json:"url,omitempty" doc:"Where Adminer is reached, at its host name"`
	Port int    `json:"port,omitempty" doc:"The port of the server Adminer is reached at, when there is no host name for it: it opens over HTTPS at any name or address the server is reached at" example:"62000"`
	// Access is panel when the edge signs people in through the panel, and
	// tickets when only one-time links from the panel sign them in.
	Access string `json:"access,omitempty" doc:"panel when the edge lets only people signed in to the panel through, tickets when Adminer takes one-time links from the panel alone"`
}

// Adminer is the databases.adminer kind.
var Adminer = store.Define[AdminerSpec, AdminerStatus](store.KindInfo{
	Name: "databases.adminer", Prefix: "adminer", Scope: store.ScopeServer, Singleton: true,
	Title: "Adminer", Plural: "adminer",
	Description: "Adminer, the web interface to databases, run by Racksail and reached through the edge. People open a database in it from the panel " +
		"with a one-time link that signs them in as one of the database's users; it takes no passwords of its own.",
	Risks:  store.Risks{Create: store.RiskMedium},
	Backup: store.Backup{Exclude: true, Reason: "Adminer keeps nothing of its own beyond its settings: its sessions and sign-in links last minutes."},
	UI:     store.UIHints{Icon: "app-window", TitleField: "host", Hidden: true},
})

// kinds lists the module's kinds.
var kinds = []store.Kind{Server, Database, User, Adminer}

// Kinds' defaults and validation read other resources of the same kinds,
// so they are attached once the kinds exist.
func init() {
	Server.WithDefaults(defaultServer).WithValidator(validateServer)
	Database.WithDefaults(defaultDatabase).WithValidator(validateDatabase)
	User.WithDefaults(defaultUser).WithValidator(validateUser)
	Adminer.WithValidator(validateAdminer)
}

// Defaults.
const (
	defaultSlowQueryMS = 1000
	defaultMemoryMB    = 256
	defaultCacheMB     = 64
)

func defaultServer(ctx context.Context, obj *store.Object[ServerSpec, ServerStatus]) error {
	s := &obj.Spec
	e, ok := engineByID(s.Engine)
	if !ok {
		return nil
	}
	// The version and port the server was made with stay when new settings
	// leave them out, rather than the version that is the default now and
	// whichever port is free.
	if was, ok := store.Previous(ctx, obj); ok && was.Engine == s.Engine {
		if s.Version == "" {
			s.Version = was.Version
		}
		if s.Port == 0 {
			s.Port = was.Port
		}
	}
	if s.Version == "" {
		s.Version = e.defaultVersion().Version
	}
	if s.MemoryMB == 0 {
		s.MemoryMB = defaultMemoryMB
		if !e.sql() {
			s.MemoryMB = defaultCacheMB
		}
	}
	if e.sql() && !s.SlowQueries.Disabled && s.SlowQueries.ThresholdMS == 0 {
		s.SlowQueries.ThresholdMS = defaultSlowQueryMS
	}
	// A dedicated cache is reached on its socket alone; everything else
	// gets a port.
	if s.Port == 0 && (e.sql() || obj.Scope.Level != store.ScopeAccount) {
		start := portStart(e.Port, obj.Scope)
		if rd, ok := store.ReaderFrom(ctx); ok {
			port, err := freePort(ctx, rd, start, obj.ID)
			if err != nil {
				return err
			}
			s.Port = port
		} else {
			s.Port = start
		}
	}
	if s.Engine == engineValkey && s.Persistence == "" {
		s.Persistence = "none"
	}
	return nil
}

// Ports of an account's own servers. Their units may bind them, and they
// start at boot alongside everything else, so they keep to a range of
// their own rather than taking ports other services use.
const (
	accountPortFirst = 20000
	accountPortLast  = 29999
)

// portStart is the port a new server of an engine is offered first: the
// engine's own, or for an account's server its place in the accounts'
// range, such as 23306 for MySQL.
func portStart(enginePort int, scope store.Scope) int {
	if scope.Level == store.ScopeAccount {
		return accountPortFirst + enginePort%(accountPortLast-accountPortFirst+1)
	}
	return enginePort
}

// portProblem says what is wrong with a server's port, if anything.
func portProblem(port int, scope store.Scope) string {
	switch {
	case port == 0:
		return ""
	case port < 1024:
		return "use a port from 1024 up"
	case system.ReservedPort(port):
		return "the port is one of Racksail's own"
	case scope.Level == store.ScopeAccount && (port < accountPortFirst || port > accountPortLast):
		return fmt.Sprintf("a server of an account's own takes a port from %d to %d", accountPortFirst, accountPortLast)
	}
	return ""
}

// freePort returns the first port from start that no other server has,
// keeping to the accounts' range when it starts there.
func freePort(ctx context.Context, rd store.Reader, start int, self store.ID) (int, error) {
	used := map[int]bool{}
	if err := eachServer(ctx, rd, func(s *store.Object[ServerSpec, ServerStatus]) {
		if s.ID != self {
			used[s.Spec.Port] = true
		}
	}); err != nil {
		return 0, err
	}
	first, last := 1024, 65535
	if start >= accountPortFirst && start <= accountPortLast {
		first, last = accountPortFirst, accountPortLast
	}
	free := func(p int) bool { return !used[p] && !system.ReservedPort(p) }
	for p := start; p <= last; p++ {
		if free(p) {
			return p, nil
		}
	}
	for p := first; p < start; p++ {
		if free(p) {
			return p, nil
		}
	}
	return 0, fmt.Errorf("no port is free from %d", start)
}

// UsedPorts implements modules.PortProvider: the ports database servers
// listen on.
func (m *Module) UsedPorts(ctx context.Context, rd store.Reader) ([]int, error) {
	var out []int
	err := eachServer(ctx, rd, func(s *store.Object[ServerSpec, ServerStatus]) {
		if s.Spec.Port != 0 {
			out = append(out, s.Spec.Port)
		}
	})
	return out, err
}

// eachServer calls fn with every server that isn't being deleted.
func eachServer(ctx context.Context, rd store.Reader, fn func(*store.Object[ServerSpec, ServerStatus])) error {
	q := store.Query{Limit: store.MaxLimit}
	for {
		objs, next, err := Server.List(ctx, rd, q)
		if err != nil {
			return err
		}
		for _, o := range objs {
			if !o.Deleted() {
				fn(o)
			}
		}
		if next == "" {
			return nil
		}
		q.Cursor = next
	}
}

// listOf lists every resource of a kind matching an index, leaving out
// those being deleted.
func listOf[S, T any](ctx context.Context, rd store.Reader, kind *store.KindOf[S, T], index map[string]string) ([]*store.Object[S, T], error) {
	var out []*store.Object[S, T]
	q := store.Query{Index: index, Limit: store.MaxLimit}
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

func validateServer(ctx context.Context, obj, old *store.Object[ServerSpec, ServerStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	bad := func(path, reason string) {
		fields = append(fields, i18n.Field("spec."+path, i18n.ErrBadValue, "reason", reason))
	}
	if !serverNamePattern.MatchString(s.Name) {
		bad("name", "use 2 to 20 lowercase letters, digits and hyphens, starting with a letter")
	}
	e, _, err := checkEngine(s.Engine, s.Version)
	if err != nil {
		bad("version", err.Error())
	}
	// A port a server has already stays, as servers made before the
	// accounts' range had theirs chosen freely.
	if reason := portProblem(s.Port, obj.Scope); reason != "" && (old == nil || old.Spec.Port != s.Port) {
		bad("port", reason)
	}
	if err == nil {
		if s.Default && obj.Scope.Level != store.ScopeServer {
			bad("default", "only a shared server is where databases go by default")
		}
		if s.RemoteAccess && s.Port == 0 {
			bad("remoteAccess", "a server reached on its socket alone can't take remote clients")
		}
		if s.RemoteAccess && !e.sql() {
			bad("remoteAccess", "only SQL servers take remote clients, from where their users may connect")
		}
		if e.sql() && (s.Persistence != "" || s.Eviction != "") {
			bad("persistence", "persistence and eviction are Valkey's")
		}
		if s.Engine == engineMemcached && (s.Persistence != "" && s.Persistence != "none" || s.Eviction != "") {
			bad("persistence", "Memcached keeps nothing on disk and drops what was used least")
		}
		if s.Engine == engineMemcached && s.Port != 0 && obj.Scope.Level == store.ScopeAccount {
			bad("port", "Memcached runs without a sign-in, so a server of an account's own is reached on its socket alone")
		}
		if s.Password != "" && s.Engine != engineValkey {
			bad("password", "only Valkey servers have a password")
		}
		if err := checkSettings(allowlistOf(e), s.Settings); err != nil {
			bad("settings", err.Error())
		}
		if s.Limits.MemoryMaxMB > 0 && s.Limits.MemoryMaxMB < 64 {
			bad("limits.memoryMaxMB", "give a database server at least 64 MB")
		}
	}
	if s.Replica != nil && s.Replica.On != "" && !s.Replica.On.Valid() {
		bad("replica.on", "name a server of the cluster")
	}
	if old != nil {
		if old.Spec.Name != s.Name {
			fields = append(fields, i18n.Field("spec.name", i18n.ErrImmutable))
		}
		if err == nil && (old.Spec.Engine != s.Engine || old.Spec.Version != s.Version) {
			if reason := switchProblem(old.Spec.Engine, old.Spec.Version, s.Engine, s.Version); reason != nil {
				return reason
			}
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	if s.Port != 0 && (old == nil || old.Spec.Port != s.Port) {
		served, err := publishing.AtPort(ctx, rd, s.Port)
		if err != nil {
			return err
		}
		if len(served) > 0 {
			return i18n.Invalid(i18n.Field("spec.port", i18n.ErrBadValue, "reason", "an app is reached at the port"))
		}
	}
	if s.Default {
		var other string
		if err := eachServer(ctx, rd, func(o *store.Object[ServerSpec, ServerStatus]) {
			if o.ID != obj.ID && o.Spec.Default && o.Scope.Level == store.ScopeServer && sameFamily(o.Spec.Engine, s.Engine) {
				other = o.Spec.Name
			}
		}); err != nil {
			return err
		}
		if other != "" {
			return i18n.Invalid(i18n.Field("spec.default", i18n.ErrBadValue, "reason", other+" is the default server of its family already"))
		}
	}
	return nil
}

// needsPassword reports whether a Valkey server makes its clients sign in:
// a shared one, whose socket every account reaches, and one listening on
// TCP, which every process on the machine can connect to. A cache of an
// account's own on its socket alone is the account's to reach.
func needsPassword(engineID string, scope store.Scope, port int) bool {
	return engineID == engineValkey && (scope.Level != store.ScopeAccount || port > 0)
}

// sameFamily reports whether two engines' clients speak the same protocol.
func sameFamily(a, b string) bool {
	ea, ok1 := engineByID(a)
	eb, ok2 := engineByID(b)
	return ok1 && ok2 && ea.Family == eb.Family
}

// switchProblem says why a server can't move from one engine and version
// to another: MySQL-family servers move between the family's engines, and
// PostgreSQL to a newer version; nothing else moves.
func switchProblem(fromEngine, fromVersion, toEngine, toVersion string) error {
	from, to := engineTitle(fromEngine, fromVersion), engineTitle(toEngine, toVersion)
	switch {
	case mysqlLike(fromEngine) && mysqlLike(toEngine):
		return nil
	case fromEngine == enginePostgreSQL && toEngine == enginePostgreSQL:
		f, _ := strconv.Atoi(fromVersion)
		t, _ := strconv.Atoi(toVersion)
		if t > f {
			return nil
		}
	}
	return ErrSwitchFamily.New("from", from, "to", to)
}

// accountSlug returns the slug of the account a scope belongs to, or ""
// for the server's.
func accountSlug(ctx context.Context, rd store.Reader, scope store.Scope) (string, error) {
	if scope.Level != store.ScopeAccount || rd == nil {
		return "", nil
	}
	acct, err := account.Kind.Get(ctx, rd, scope.ID)
	if err != nil {
		return "", err
	}
	return acct.Spec.Slug, nil
}

// serverFor reads the server a database or user is on, refusing one that
// isn't a server or belongs to another account.
func serverFor(ctx context.Context, rd store.Reader, id store.ID, scope store.Scope) (*store.Object[ServerSpec, ServerStatus], error) {
	srv, err := Server.Get(ctx, rd, id)
	if store.ErrNotFound.Is(err) {
		return nil, i18n.Invalid(i18n.Field("spec.server", ErrUnknownServer, "server", string(id)))
	}
	if err != nil {
		return nil, err
	}
	if srv.Deleted() {
		return nil, i18n.Invalid(i18n.Field("spec.server", ErrUnknownServer, "server", srv.Spec.Name))
	}
	if srv.Scope.Level == store.ScopeAccount && srv.Scope != scope {
		return nil, i18n.Invalid(i18n.Field("spec.server", ErrOtherAccount, "what", srv.Spec.Name))
	}
	if e, ok := engineByID(srv.Spec.Engine); ok && !e.sql() {
		return nil, i18n.Invalid(i18n.Field("spec.server", ErrNotSQL, "engine", e.Title))
	}
	return srv, nil
}

// checkPrefix holds a name on a shared server to its account's prefix, so
// accounts' names never meet.
func checkPrefix(ctx context.Context, rd store.Reader, scope store.Scope, srv *store.Object[ServerSpec, ServerStatus], path, name string) error {
	if scope.Level != store.ScopeAccount || srv.Scope.Level == store.ScopeAccount {
		return nil
	}
	slug, err := accountSlug(ctx, rd, scope)
	if err != nil || slug == "" {
		return err
	}
	if !strings.HasPrefix(name, slug+"_") {
		return i18n.Invalid(i18n.Field(path, ErrNamePrefix, "example", slug+"_shop"))
	}
	return nil
}

// placesFor lists the SQL servers a database or user of a scope can be on:
// the shared servers, and for an account its dedicated ones.
func placesFor(ctx context.Context, rd store.Reader, scope store.Scope) ([]*store.Object[ServerSpec, ServerStatus], error) {
	var out []*store.Object[ServerSpec, ServerStatus]
	err := eachServer(ctx, rd, func(s *store.Object[ServerSpec, ServerStatus]) {
		e, ok := engineByID(s.Spec.Engine)
		if !ok || !e.sql() || s.Deleted() || (s.Scope.Level == store.ScopeAccount && s.Scope != scope) {
			return
		}
		out = append(out, s)
	})
	return out, err
}

// defaultPlace is the server a new database that names none goes on: the
// default server of the MySQL family, or else PostgreSQL's, among those
// its scope can use, or the only one there is.
func defaultPlace(places []*store.Object[ServerSpec, ServerStatus]) store.ID {
	for _, family := range []capabilities.DatabaseFamily{capabilities.DatabaseMySQL, capabilities.DatabasePostgreSQL} {
		for _, s := range places {
			if s.Spec.Default && familyOf(s.Spec.Engine) == family {
				return s.ID
			}
		}
	}
	if len(places) == 1 {
		return places[0].ID
	}
	return ""
}

func defaultDatabase(ctx context.Context, obj *store.Object[DatabaseSpec, DatabaseStatus]) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	if obj.Spec.Server == "" && obj.Revision == 0 {
		places, err := placesFor(ctx, rd, obj.Scope)
		if err != nil {
			return err
		}
		obj.Spec.Server = defaultPlace(places)
	}
	if obj.Spec.Server == "" {
		return nil
	}
	srv, err := Server.Get(ctx, rd, obj.Spec.Server)
	if err != nil {
		return nil
	}
	if mysqlLike(srv.Spec.Engine) && obj.Spec.Charset == "" {
		obj.Spec.Charset = "utf8mb4"
	}
	return nil
}

// defaultUser puts a new user that names no server on the server of the
// first database it may use.
func defaultUser(ctx context.Context, obj *store.Object[UserSpec, UserStatus]) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok || obj.Spec.Server != "" || obj.Revision != 0 || len(obj.Spec.Grants) == 0 {
		return nil
	}
	db, err := Database.Get(ctx, rd, obj.Spec.Grants[0].Database)
	if err == nil {
		obj.Spec.Server = db.Spec.Server
	}
	return nil
}

// sameCharset says whether a database's character set stays as it is. One
// left out is utf8mb4, the one a MySQL-family database is given when its
// spec names none, so a spec that leaves it out keeps that, as a recipe's
// does that puts its database on a server of any engine.
func sameCharset(old, s string) bool {
	const given = "utf8mb4"
	return old == s || (old == "" && s == given) || (old == given && s == "")
}

func validateDatabase(ctx context.Context, obj, old *store.Object[DatabaseSpec, DatabaseStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	if s.Server == "" {
		fields = append(fields, i18n.Field("spec.server", i18n.ErrBadValue, "reason", "choose a server; none is the default for new databases"))
	}
	if err := checkDatabaseName(s.Name); err != nil {
		fields = append(fields, i18n.Field("spec.name", i18n.ErrBadValue, "reason", err.Error()))
	}
	if s.Charset != "" && !charsetPattern.MatchString(s.Charset) {
		fields = append(fields, i18n.Field("spec.charset", i18n.ErrBadValue, "reason", "use a character set's name, such as utf8mb4"))
	}
	if s.Collation != "" && !charsetPattern.MatchString(s.Collation) {
		fields = append(fields, i18n.Field("spec.collation", i18n.ErrBadValue, "reason", "use a collation's name, such as utf8mb4_unicode_ci"))
	}
	if old != nil {
		for path, changed := range map[string]bool{
			"server": old.Spec.Server != s.Server, "name": old.Spec.Name != s.Name, "charset": !sameCharset(old.Spec.Charset, s.Charset),
			"collation": old.Spec.Collation != s.Collation, "source": !sameSource(old.Spec.Source, s.Source),
		} {
			if changed {
				fields = append(fields, i18n.Field("spec."+path, i18n.ErrImmutable))
			}
		}
	}
	if len(fields) > 0 {
		slices.SortFunc(fields, func(a, b i18n.FieldError) int { return strings.Compare(a.Path, b.Path) })
		return i18n.Invalid(fields...)
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	srv, err := serverFor(ctx, rd, s.Server, obj.Scope)
	if err != nil {
		return err
	}
	if !mysqlLike(srv.Spec.Engine) && (s.Charset != "" || s.Collation != "") {
		return i18n.Invalid(i18n.Field("spec.charset", i18n.ErrBadValue, "reason", "PostgreSQL databases are always UTF-8"))
	}
	if old == nil {
		if err := checkPrefix(ctx, rd, obj.Scope, srv, "spec.name", s.Name); err != nil {
			return err
		}
	}
	others, err := listOf(ctx, rd, Database, map[string]string{"onServer": string(s.Server)})
	if err != nil {
		return err
	}
	for _, o := range others {
		if o.ID != obj.ID && o.Spec.Name == s.Name {
			return i18n.Invalid(i18n.Field("spec.name", ErrDatabaseTaken, "server", srv.Spec.Name, "name", s.Name))
		}
	}
	if s.Source != nil && old == nil {
		return checkSource(ctx, rd, srv, s.Source.Database)
	}
	return nil
}

func sameSource(a, b *DatabaseSource) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && a.Database == b.Database)
}

// checkSource makes sure a clone's source is a database the person may
// read, of the same family as the server the copy goes to.
func checkSource(ctx context.Context, rd store.Reader, target *store.Object[ServerSpec, ServerStatus], id store.ID) error {
	src, err := Database.Get(ctx, rd, id)
	if store.ErrNotFound.Is(err) {
		return i18n.Invalid(i18n.Field("spec.source.database", i18n.ErrNotFound, "what", string(id)))
	}
	if err != nil {
		return err
	}
	if !mayRead(ctx, src.Meta) {
		return i18n.Invalid(i18n.Field("spec.source.database", i18n.ErrNotFound, "what", string(id)))
	}
	srcServer, err := Server.Get(ctx, rd, src.Spec.Server)
	if err != nil {
		return err
	}
	if !sameFamily(srcServer.Spec.Engine, target.Spec.Engine) {
		return i18n.Invalid(i18n.Field("spec.source.database", ErrCloneFamily, "source", src.Spec.Name,
			"from", engineTitle(srcServer.Spec.Engine, srcServer.Spec.Version), "to", engineTitle(target.Spec.Engine, target.Spec.Version)))
	}
	return nil
}

// mayRead reports whether whoever makes a change may read a resource it
// names. Changes the panel makes itself, with no one signed in, may.
func mayRead(ctx context.Context, m store.Meta) bool {
	return mayDo(ctx, m, "read")
}

// mayDo reports whether the person behind a change may take an action on an
// object; changes made by the platform itself carry no actor.
func mayDo(ctx context.Context, m store.Meta, verb string) bool {
	actor, ok := auth.ActorFrom(ctx)
	if !ok {
		return true
	}
	authz, ok := auth.AuthorizerFrom(ctx)
	if !ok {
		return true
	}
	return authz.Authorize(ctx, actor, auth.KindPermission(m.Kind, verb), auth.Target{Scope: m.Scope, Object: m.ID}) == nil
}

func validateUser(ctx context.Context, obj, old *store.Object[UserSpec, UserStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	if s.Server == "" {
		fields = append(fields, i18n.Field("spec.server", i18n.ErrBadValue, "reason", "choose a server, or a database the user may use"))
	}
	if err := checkUserName(s.Username); err != nil {
		fields = append(fields, i18n.Field("spec.username", i18n.ErrBadValue, "reason", err.Error()))
	}
	seen := map[store.ID]bool{}
	for i, g := range s.Grants {
		if seen[g.Database] {
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.grants[%d].database", i), i18n.ErrBadValue, "reason", "the database is granted twice"))
		}
		seen[g.Database] = true
		if !slices.Contains(accessLevels, g.Access) {
			fields = append(fields, i18n.Field(fmt.Sprintf("spec.grants[%d].access", i), i18n.ErrBadValue, "reason", "use all, readwrite or readonly"))
		}
	}
	if _, err := remotePrefixes(s.RemoteHosts); err != nil {
		fields = append(fields, i18n.Field("spec.remoteHosts", i18n.ErrBadValue, "reason", err.Error()))
	}
	if old != nil {
		if old.Spec.Server != s.Server {
			fields = append(fields, i18n.Field("spec.server", i18n.ErrImmutable))
		}
		if old.Spec.Username != s.Username {
			fields = append(fields, i18n.Field("spec.username", i18n.ErrImmutable))
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	srv, err := serverFor(ctx, rd, s.Server, obj.Scope)
	if err != nil {
		return err
	}
	if old == nil {
		if err := checkPrefix(ctx, rd, obj.Scope, srv, "spec.username", s.Username); err != nil {
			return err
		}
	}
	if len(s.RemoteHosts) > 0 {
		if !srv.Spec.RemoteAccess {
			return i18n.Invalid(i18n.Field("spec.remoteHosts", ErrNoRemoteAccess, "server", srv.Spec.Name))
		}
		if mysqlLike(srv.Spec.Engine) {
			if _, err := mysqlHosts(s.RemoteHosts); err != nil {
				return i18n.Invalid(i18n.Field("spec.remoteHosts", i18n.ErrBadValue, "reason", err.Error()))
			}
		}
	}
	others, err := listOf(ctx, rd, User, map[string]string{"onServer": string(s.Server)})
	if err != nil {
		return err
	}
	for _, o := range others {
		if o.ID != obj.ID && o.Spec.Username == s.Username {
			return i18n.Invalid(i18n.Field("spec.username", ErrUserTaken, "server", srv.Spec.Name, "name", s.Username))
		}
	}
	for i, g := range s.Grants {
		db, err := Database.Get(ctx, rd, g.Database)
		path := fmt.Sprintf("spec.grants[%d].database", i)
		if store.ErrNotFound.Is(err) || (err == nil && db.Deleted()) {
			// A grant kept on a database someone else deleted does
			// nothing until the delete is undone.
			if keepsGrant(old, g) {
				continue
			}
			return i18n.Invalid(i18n.Field(path, i18n.ErrNotFound, "what", string(g.Database)))
		}
		if err != nil {
			return err
		}
		if db.Spec.Server != s.Server {
			return i18n.Invalid(i18n.Field(path, i18n.ErrBadValue, "reason", db.Spec.Name+" is on another server"))
		}
		if db.Scope != obj.Scope && db.Scope.Level != store.ScopeServer && obj.Scope.Level != store.ScopeServer {
			return i18n.Invalid(i18n.Field(path, i18n.ErrNotFound, "what", string(g.Database)))
		}
		// Access to a database of another scope, such as one of the
		// server's own, is given only by someone who may read it, and the
		// right to change its rows or tables only by someone who may change
		// it. A grant the user had already stays through changes to the
		// rest as long as it doesn't widen.
		if db.Scope != obj.Scope && !keepsGrant(old, g) {
			if !mayRead(ctx, db.Meta) {
				return i18n.Invalid(i18n.Field(path, i18n.ErrNotFound, "what", string(g.Database)))
			}
			if g.Access != accessReadOnly && !mayDo(ctx, db.Meta, "update") {
				return i18n.Invalid(i18n.Field(fmt.Sprintf("spec.grants[%d].access", i), ErrGrantTooWide, "name", db.Spec.Name))
			}
		}
	}
	return nil
}

// keepsGrant reports whether a user already had a grant at least as wide
// before a change.
func keepsGrant(old *store.Object[UserSpec, UserStatus], g Grant) bool {
	if old == nil {
		return false
	}
	return slices.ContainsFunc(old.Spec.Grants, func(o Grant) bool {
		return o.Database == g.Database && accessRank(g.Access) <= accessRank(o.Access)
	})
}

// accessRank orders access levels from the narrowest to the widest.
func accessRank(access string) int {
	switch access {
	case accessReadOnly:
		return 1
	case accessReadWrite:
		return 2
	case accessAll:
		return 3
	}
	return 4
}

func validateAdminer(ctx context.Context, obj, old *store.Object[AdminerSpec, AdminerStatus]) error {
	if h := obj.Spec.Host; h != "" && !hostPattern.MatchString(h) {
		return i18n.Invalid(i18n.Field("spec.host", i18n.ErrBadValue, "reason", "use a host name such as adminer.example.com"))
	}
	return nil
}

// familyOf returns an engine's family.
func familyOf(engineID string) capabilities.DatabaseFamily {
	e, _ := engineByID(engineID)
	return e.Family
}
