package databases

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Where database servers keep what they have. Each server has a root of its
// own under the @db subvolume, which has copy-on-write off: its data and
// logs belong to the user the server runs as, and what the agent stages
// there, dumps and files on their way in or out, to root alone.
const (
	configRoot = system.ConfigDir + "/databases"
	dataRoot   = "/var/lib/racksail-db"
	runRoot    = "/run/racksail-db"
	// keyDir keeps the vendor keys Racksail fetched and checked.
	keyDir = configRoot + "/keys"
	// serversSlice holds the shared database servers, so their use is
	// counted together.
	serversSlice = "racksail-databases.slice"
)

// ServerRef names a database server for the agent: everything else, its
// paths, programs and the user it runs as, follows from these, so an
// operation never takes a path to a server's files from the panel.
type ServerRef struct {
	Name    string `json:"name" doc:"The server's name, which names its unit, user and directories"`
	Engine  string `json:"engine" doc:"The server's engine"`
	Version string `json:"version" doc:"The engine's version"`
	// Account is the slug of the account a dedicated server belongs to,
	// whose user it runs as; empty for a shared server.
	Account string `json:"account,omitempty" doc:"The account a dedicated server runs as; empty for a shared one"`
	// Port is where it listens on TCP; zero for a server reached only on
	// its socket.
	Port int `json:"port,omitempty" doc:"The TCP port it listens on; zero for one reached only on its socket"`
	// Replica is set for the replica of an account's own server on a
	// server of the cluster the account doesn't run on, which has no user
	// of the account's: it runs as a system user of its own there, as a
	// shared server does, until the server runs there.
	Replica bool `json:"replica,omitempty" doc:"Whether it is the replica of an account's own server, which runs as a system user of its own on a server the account doesn't run on"`
}

var accountSlugPattern = lazyregexp.New(`^[a-z][a-z0-9]{2,15}$`)

// Validate checks a reference.
func (s ServerRef) Validate() error {
	if !serverNamePattern.MatchString(s.Name) {
		return fmt.Errorf("server name %q", s.Name)
	}
	if _, _, err := checkEngine(s.Engine, s.Version); err != nil {
		return err
	}
	if s.Account != "" && !accountSlugPattern.MatchString(s.Account) {
		return fmt.Errorf("account %q", s.Account)
	}
	// A dedicated server runs as its account's user and is given its data:
	// no account has a name of the system's or Racksail's own, such as
	// root, mysql or the panel's racksail, so no server runs as one.
	if agent.ReservedName(s.Account) {
		return fmt.Errorf("account %q is a name of the system's, which no account has", s.Account)
	}
	if s.Port < 0 || s.Port > 65535 || (s.Port > 0 && s.Port < 1024) {
		return fmt.Errorf("port %d", s.Port)
	}
	return nil
}

func (s ServerRef) engine() engine {
	e, _ := engineByID(s.Engine)
	return e
}

// Unit is the server's systemd unit.
func (s ServerRef) Unit() string { return "racksail-db-" + s.Name + ".service" }

// dedicated reports whether the server runs as its account, in the
// account's slice: an account's own server does, but not its replica.
func (s ServerRef) dedicated() bool { return s.Account != "" && !s.Replica }

// OSUser is the user the server runs as: its own system user for a shared
// server and a replica, the account's for a dedicated one.
func (s ServerRef) OSUser() string {
	if s.dedicated() {
		return s.Account
	}
	return "racksail-db-" + s.Name
}

// Superuser is who the agent administers a server as: root over the socket
// for MySQL-family engines, and for PostgreSQL the role named after the
// user the server runs as, which signs in by who runs the client. A
// replica holds its server's roles, so it keeps its server's.
func (s ServerRef) Superuser() string {
	if s.engine().mysqlFamily() {
		return "root"
	}
	if s.Account != "" {
		return s.Account
	}
	return "racksail-db-" + s.Name
}

// ConfigDir holds the server's configuration.
func (s ServerRef) ConfigDir() string { return configRoot + "/" + s.Name }

// Root holds everything else of the server.
func (s ServerRef) Root() string { return dataRoot + "/" + s.Name }

// DataDir, LogDir, DumpDir and StagingDir are the server's data, logs,
// dumps kept as restore points, and files on their way in or out.
func (s ServerRef) DataDir() string    { return s.Root() + "/data" }
func (s ServerRef) LogDir() string     { return s.Root() + "/log" }
func (s ServerRef) DumpDir() string    { return s.Root() + "/dumps" }
func (s ServerRef) StagingDir() string { return s.Root() + "/staging" }

// RunDir holds the server's socket. It is outside /run/racksail, which
// sandboxed sites can't see, so they can reach their databases.
func (s ServerRef) RunDir() string { return runRoot + "/" + s.Name }

// Socket is what clients on the same server connect to: the socket file,
// or for PostgreSQL the directory it is in.
func (s ServerRef) Socket() string {
	switch {
	case s.engine().mysqlFamily():
		return s.RunDir() + "/mysqld.sock"
	case s.Engine == enginePostgreSQL:
		return s.RunDir()
	case s.Engine == engineValkey:
		return s.RunDir() + "/valkey.sock"
	}
	return s.RunDir() + "/memcached.sock"
}

// SlowLog is where a MySQL-family server writes slow queries.
func (s ServerRef) SlowLog() string { return s.LogDir() + "/slow.log" }

// postgresPort is the port PostgreSQL names its socket after when the
// server has no TCP port.
func (s ServerRef) postgresPort() int {
	if s.Port > 0 {
		return s.Port
	}
	return 5432
}

// ServerConfig is a server's settings as its configuration files carry
// them. Every value is checked against what the engine's setting takes, so
// a configuration can only tune a server, never load code into it.
type ServerConfig struct {
	Server ServerRef `json:"server" doc:"The server"`
	// Remote listens on every address rather than loopback alone, for
	// clients on other machines.
	Remote bool `json:"remote,omitempty" doc:"Whether the server listens on every address for remote clients"`
	// MemoryMB is what the server may use for caches, which sizes its
	// buffers.
	MemoryMB       int `json:"memoryMB,omitempty" doc:"Memory for the server's caches, in MB"`
	MaxConnections int `json:"maxConnections,omitempty" doc:"How many clients may connect at once"`
	// SlowQueryMS records queries slower than this; zero records none.
	SlowQueryMS int `json:"slowQueryMs,omitempty" doc:"Queries slower than this many milliseconds are recorded; zero records none"`
	// Settings are further engine settings, each from the engine's
	// allowlist.
	Settings map[string]string `json:"settings,omitempty" doc:"Further engine settings, by name"`
	// Rules let users connect from other machines: PostgreSQL's host rules.
	Rules []RemoteRule `json:"rules,omitempty" doc:"Which users may connect to which databases from where"`
	// Password is the password of a shared key-value server.
	Password string `json:"password,omitempty" doc:"The password of a shared key-value server"`
	// Persistence is none, snapshot or log for Valkey, and Eviction its
	// policy once full.
	Persistence string `json:"persistence,omitempty" doc:"What Valkey keeps on disk: none, snapshot or log"`
	Eviction    string `json:"eviction,omitempty" doc:"What Valkey drops once its memory is full"`
	// Replication is set for a server that keeps a replica on another
	// server of a cluster, or is one.
	Replication *Replication `json:"replication,omitempty" doc:"How the server keeps a replica on another server, or follows the server it is a replica of"`
}

// RemoteRule lets a user reach a database from a network.
type RemoteRule struct {
	Database string `json:"database,omitempty" doc:"The database; every one the user may use when empty"`
	User     string `json:"user" doc:"The user"`
	Network  string `json:"network" doc:"The network the user connects from"`
}

// Persistence and eviction choices for Valkey.
var (
	persistenceModes = []string{"none", "snapshot", "log"}
	evictionPolicies = []string{"allkeys-lru", "allkeys-lfu", "volatile-lru", "volatile-lfu", "allkeys-random", "volatile-ttl", "noeviction"}
)

// settingValue is what any setting's value may be: a number, a size, a
// word or a short list, never anything a configuration file would read as
// more than one value.
var settingValue = lazyregexp.New(`^[A-Za-z0-9_.,:+/%-]{1,64}$`)

// allowedSettings are the settings people may change, per SQL engine family
// and per key-value engine, which share no settings.
var allowedSettings = map[string][]string{
	"mysql": {
		"innodb_buffer_pool_size", "innodb_log_file_size", "innodb_flush_log_at_trx_commit", "innodb_io_capacity",
		"max_allowed_packet", "table_open_cache", "tmp_table_size", "max_heap_table_size", "sort_buffer_size",
		"join_buffer_size", "thread_cache_size", "wait_timeout", "interactive_timeout", "sql_mode",
		"character_set_server", "collation_server", "max_connect_errors", "open_files_limit", "transaction_isolation",
		"default_time_zone", "log_queries_not_using_indexes", "long_query_time", "innodb_lock_wait_timeout",
		"group_concat_max_len", "ft_min_word_len", "binlog_expire_logs_seconds",
	},
	"postgresql": {
		"shared_buffers", "effective_cache_size", "work_mem", "maintenance_work_mem", "wal_buffers", "max_wal_size",
		"min_wal_size", "checkpoint_completion_target", "random_page_cost", "effective_io_concurrency",
		"default_statistics_target", "max_parallel_workers", "max_parallel_workers_per_gather", "max_worker_processes",
		"idle_in_transaction_session_timeout", "statement_timeout", "timezone", "datestyle", "autovacuum",
		"autovacuum_naptime", "log_min_duration_statement", "lock_timeout", "temp_buffers",
	},
	engineValkey:    {"timeout", "tcp-keepalive", "maxclients", "databases", "io-threads", "lazyfree-lazy-eviction"},
	engineMemcached: {"threads", "maxclients"},
}

// allowlistOf names the allowlist an engine's settings come from.
func allowlistOf(e engine) string {
	if e.sql() {
		return string(e.Family)
	}
	return e.ID
}

// checkSettings checks extra settings against an allowlist and the values
// settings take.
func checkSettings(allowlist string, settings map[string]string) error {
	for _, k := range slices.Sorted(maps.Keys(settings)) {
		if !slices.Contains(allowedSettings[allowlist], k) {
			return fmt.Errorf("%s isn't a setting Racksail changes; it takes %s", k, strings.Join(allowedSettings[allowlist], ", "))
		}
		if !settingValue.MatchString(settings[k]) {
			return fmt.Errorf("%s=%q isn't a value a setting takes", k, settings[k])
		}
	}
	return nil
}

// Validate checks a configuration before anything is rendered from it.
func (c ServerConfig) Validate() error {
	if err := c.Server.Validate(); err != nil {
		return err
	}
	e := c.Server.engine()
	if err := checkSettings(allowlistOf(e), c.Settings); err != nil {
		return err
	}
	if c.MemoryMB < 0 || c.MemoryMB > 1<<20 || c.MaxConnections < 0 || c.MaxConnections > 100000 || c.SlowQueryMS < 0 {
		return fmt.Errorf("memory, connections and the slow query time can't be negative or that large")
	}
	for _, r := range c.Rules {
		if err := checkUserName(r.User); err != nil {
			return fmt.Errorf("rule for %q: %w", r.User, err)
		}
		if r.Database != "" {
			if err := checkDatabaseName(r.Database); err != nil {
				return fmt.Errorf("rule for %q: %w", r.Database, err)
			}
		}
		if _, err := remotePrefixes([]string{r.Network}); err != nil {
			return err
		}
	}
	if strings.ContainsAny(c.Password, " \t\r\n\"'\\") {
		return fmt.Errorf("the password can't hold spaces, quotes or backslashes")
	}
	if c.Persistence != "" && !slices.Contains(persistenceModes, c.Persistence) {
		return fmt.Errorf("persistence %q; use %s", c.Persistence, strings.Join(persistenceModes, ", "))
	}
	if c.Eviction != "" && !slices.Contains(evictionPolicies, c.Eviction) {
		return fmt.Errorf("eviction %q; use %s", c.Eviction, strings.Join(evictionPolicies, ", "))
	}
	if c.Replication != nil {
		return c.Replication.check(c.Server)
	}
	return nil
}

// ConfigFile is one configuration file of a server.
type ConfigFile struct {
	Path    string
	Content []byte
	// Restart says a change to it needs the server restarted; otherwise
	// reloading it is enough.
	Restart bool
	// Secret files hold a password and are readable by the server alone.
	Secret bool
}

// renderConfig renders a server's configuration files.
func renderConfig(c ServerConfig) ([]ConfigFile, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	s := c.Server
	switch e := s.engine(); {
	case e.mysqlFamily():
		return []ConfigFile{{Path: s.ConfigDir() + "/my.cnf", Content: renderMyCnf(c), Restart: true}}, nil
	case s.Engine == enginePostgreSQL:
		files := []ConfigFile{
			{Path: s.ConfigDir() + "/postgresql.conf", Content: renderPostgresConf(c), Restart: true},
			{Path: s.ConfigDir() + "/pg_hba.conf", Content: renderPgHba(c)},
			{Path: s.ConfigDir() + "/pg_ident.conf", Content: renderPgIdent(c)},
		}
		if c.Replication != nil && c.Replication.Source != nil {
			// The source's password stays out of the file every
			// configuration change shows.
			files = append(files, ConfigFile{Path: s.replicaConf(), Content: renderReplicaConf(c), Secret: true})
		}
		return files, nil
	case s.Engine == engineValkey:
		return []ConfigFile{{Path: s.ConfigDir() + "/valkey.conf", Content: renderValkeyConf(c), Restart: true, Secret: c.Password != ""}}, nil
	}
	// Memcached takes its settings on its command line, in its unit.
	return nil, nil
}

// bufferMB is the part of a server's memory its main cache gets.
func bufferMB(c ServerConfig, share int) int {
	mb := c.MemoryMB
	if mb <= 0 {
		mb = 256
	}
	return max(mb*share/100, 16)
}

func writeSettings(b *bytes.Buffer, settings map[string]string, sep, quote string) {
	for _, k := range slices.Sorted(maps.Keys(settings)) {
		fmt.Fprintf(b, "%s%s%s%s%s\n", k, sep, quote, settings[k], quote)
	}
}

// renderMyCnf renders a MySQL-family server's my.cnf.
func renderMyCnf(c ServerConfig) []byte {
	s := c.Server
	bin := binariesOf(s.Engine, s.Version)
	settings := map[string]string{
		"datadir":                   s.DataDir(),
		"basedir":                   bin.Basedir,
		"socket":                    s.Socket(),
		"pid_file":                  s.RunDir() + "/mysqld.pid",
		"log_error":                 s.LogDir() + "/error.log",
		"bind_address":              "127.0.0.1",
		"skip_name_resolve":         "ON",
		"local_infile":              "OFF",
		"character_set_server":      "utf8mb4",
		"innodb_buffer_pool_size":   strconv.Itoa(bufferMB(c, 60)) + "M",
		"innodb_file_per_table":     "ON",
		"max_connections":           strconv.Itoa(orDefault(c.MaxConnections, 150)),
		"slow_query_log_file":       s.SlowLog(),
		"log_slow_admin_statements": "OFF",
	}
	if s.Port > 0 {
		settings["port"] = strconv.Itoa(s.Port)
	} else {
		settings["skip_networking"] = "ON"
	}
	if c.Remote {
		settings["bind_address"] = "*"
	}
	if c.remoteTLS() {
		settings["ssl_cert"] = s.TLSCert()
		settings["ssl_key"] = s.TLSKey()
	}
	if c.SlowQueryMS > 0 {
		settings["slow_query_log"] = "ON"
		settings["long_query_time"] = strconv.FormatFloat(float64(c.SlowQueryMS)/1000, 'f', -1, 64)
	} else {
		settings["slow_query_log"] = "OFF"
	}
	if s.Engine != engineMariaDB {
		// The agent signs in as root by who it is over the socket, which
		// MySQL and Percona Server do with this plugin.
		settings["plugin_load_add"] = "auth_socket.so"
		settings["mysqlx"] = "OFF"
		// They keep a binary log unless told not to, which nothing here
		// reads: it would write every change twice, and refuse triggers
		// and functions to everyone but root.
		settings["skip_log_bin"] = "ON"
		// Users brought from elsewhere may have only a native password
		// hash, which 8.4 no longer takes unless asked; 8.0 always does.
		// Users made here sign in with caching_sha2_password either way.
		if majorMinor(s.Version) >= 8004 {
			settings["mysql_native_password"] = "ON"
		}
	}
	if s.Engine == enginePercona {
		// Percona Server reports on itself to Percona unless told not to;
		// loose has a build without that part take the setting too.
		settings["loose_percona_telemetry_disable"] = "ON"
	}
	mysqlReplication(c, settings)
	maps.Copy(settings, c.Settings)
	var b bytes.Buffer
	b.WriteString(system.GeneratedHeader + "\n[mysqld]\n")
	writeSettings(&b, settings, " = ", "")
	return b.Bytes()
}

// orDefault returns v, or def when v is zero.
func orDefault(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

// renderPostgresConf renders a PostgreSQL server's postgresql.conf.
func renderPostgresConf(c ServerConfig) []byte {
	s := c.Server
	settings := map[string]string{
		"data_directory":             s.DataDir(),
		"hba_file":                   s.ConfigDir() + "/pg_hba.conf",
		"ident_file":                 s.ConfigDir() + "/pg_ident.conf",
		"external_pid_file":          s.RunDir() + "/postgres.pid",
		"unix_socket_directories":    s.RunDir(),
		"unix_socket_permissions":    "0777",
		"port":                       strconv.Itoa(s.postgresPort()),
		"listen_addresses":           "127.0.0.1",
		"max_connections":            strconv.Itoa(orDefault(c.MaxConnections, 100)),
		"shared_buffers":             strconv.Itoa(bufferMB(c, 25)) + "MB",
		"effective_cache_size":       strconv.Itoa(bufferMB(c, 75)) + "MB",
		"password_encryption":        "scram-sha-256",
		"shared_preload_libraries":   "pg_stat_statements",
		"pg_stat_statements.track":   "top",
		"pg_stat_statements.max":     "5000",
		"compute_query_id":           "on",
		"track_io_timing":            "on",
		"log_destination":            "stderr",
		"logging_collector":          "off",
		"log_line_prefix":            "%m [%p] %q%u@%d ",
		"jit":                        "off",
		"log_min_duration_statement": "-1",
		"cluster_name":               s.Name,
	}
	if s.Port == 0 {
		settings["listen_addresses"] = ""
	}
	if c.Remote && s.Port > 0 {
		settings["listen_addresses"] = "*"
	}
	if c.remoteTLS() {
		settings["ssl"] = "on"
		settings["ssl_cert_file"] = s.TLSCert()
		settings["ssl_key_file"] = s.TLSKey()
		settings["ssl_min_protocol_version"] = "TLSv1.2"
	}
	if c.SlowQueryMS > 0 {
		settings["log_min_duration_statement"] = strconv.Itoa(c.SlowQueryMS)
	}
	postgresReplication(c, settings)
	maps.Copy(settings, c.Settings)
	var b bytes.Buffer
	b.WriteString(system.GeneratedHeader + "\n")
	writeSettings(&b, settings, " = ", "'")
	return b.Bytes()
}

// renderPgHba renders a PostgreSQL server's client authentication rules:
// the agent signs in as the server's own user over the socket, everyone
// else with a password, and from other machines only as the rules allow,
// over TLS once the server listens for them.
func renderPgHba(c ServerConfig) []byte {
	s := c.Server
	var b bytes.Buffer
	b.WriteString(system.GeneratedHeader + "\n")
	fmt.Fprintf(&b, "local all %s peer map=racksail\n", pgHbaWord(s.Superuser()))
	// The md5 method signs a user in with SCRAM whenever the server keeps
	// its password that way, as it keeps every password set here; only
	// users brought from elsewhere with an MD5 hash sign in with it, until
	// their password changes.
	b.WriteString("local all all " + pgPasswordMethod + "\n")
	b.WriteString("host all all 127.0.0.1/32 " + pgPasswordMethod + "\n")
	b.WriteString("host all all ::1/128 " + pgPasswordMethod + "\n")
	remote := "host"
	if c.remoteTLS() {
		remote = "hostssl"
	}
	for _, r := range c.Rules {
		db := "all"
		if r.Database != "" {
			db = r.Database
		}
		prefixes, _ := remotePrefixes([]string{r.Network})
		for _, p := range prefixes {
			fmt.Fprintf(&b, "%s %s %s %s %s\n", remote, db, r.User, p, pgPasswordMethod)
		}
	}
	if c.Replication != nil {
		for _, p := range c.Replication.replicaNetworks() {
			fmt.Fprintf(&b, "hostssl replication %s %s %s\n", replicationUser, p, pgPasswordMethod)
		}
	}
	return b.Bytes()
}

// pgPasswordMethod is how pg_hba.conf has users sign in with a password.
const pgPasswordMethod = "md5"

// renderPgIdent maps who may sign in as the server's superuser by who they
// are on the machine: root, which the agent runs as, and the user the
// server runs as.
func renderPgIdent(c ServerConfig) []byte {
	s := c.Server
	var b bytes.Buffer
	b.WriteString(system.GeneratedHeader + "\n")
	fmt.Fprintf(&b, "racksail root %s\n", pgHbaWord(s.Superuser()))
	fmt.Fprintf(&b, "racksail %s %s\n", pgHbaWord(s.OSUser()), pgHbaWord(s.Superuser()))
	return b.Bytes()
}

// pgHbaWord quotes a name in pg_hba.conf when it isn't a plain word.
func pgHbaWord(s string) string {
	if strings.ContainsAny(s, "-") {
		return `"` + s + `"`
	}
	return s
}

// renderValkeyConf renders a Valkey server's configuration.
func renderValkeyConf(c ServerConfig) []byte {
	s := c.Server
	var b bytes.Buffer
	b.WriteString(system.GeneratedHeader + "\n")
	fmt.Fprintf(&b, "port %d\n", s.Port)
	if s.Port > 0 {
		if c.Remote {
			b.WriteString("bind * -::*\n")
		} else {
			b.WriteString("bind 127.0.0.1 -::1\n")
		}
	}
	fmt.Fprintf(&b, "unixsocket %s\n", s.Socket())
	if s.Account != "" {
		b.WriteString("unixsocketperm 700\n")
	} else {
		b.WriteString("unixsocketperm 777\n")
	}
	fmt.Fprintf(&b, "dir %s\n", s.DataDir())
	b.WriteString("daemonize no\nsupervised no\nprotected-mode yes\nlogfile \"\"\n")
	fmt.Fprintf(&b, "maxmemory %dmb\n", bufferMB(c, 100))
	eviction := c.Eviction
	if eviction == "" {
		eviction = "allkeys-lru"
	}
	fmt.Fprintf(&b, "maxmemory-policy %s\n", eviction)
	switch c.Persistence {
	case "snapshot":
		b.WriteString("save 3600 1 300 100 60 10000\nappendonly no\n")
	case "log":
		b.WriteString("save \"\"\nappendonly yes\nappendfsync everysec\n")
	default:
		b.WriteString("save \"\"\nappendonly no\n")
	}
	if c.Password != "" {
		fmt.Fprintf(&b, "requirepass %s\n", c.Password)
	}
	writeSettings(&b, c.Settings, " ", "")
	return b.Bytes()
}

// memcachedArgs is Memcached's command line.
func memcachedArgs(c ServerConfig) []string {
	s := c.Server
	args := []string{binariesOf(s.Engine, s.Version).Server, "-m", strconv.Itoa(bufferMB(c, 100)), "-c", strconv.Itoa(orDefault(c.MaxConnections, 1024)), "-U", "0"}
	if s.Port > 0 {
		listen := "127.0.0.1"
		if c.Remote {
			listen = "0.0.0.0"
		}
		args = append(args, "-l", listen, "-p", strconv.Itoa(s.Port))
	} else {
		args = append(args, "-s", s.Socket(), "-a", "0700")
	}
	if t, ok := c.Settings["threads"]; ok {
		args = append(args, "-t", t)
	}
	if t, ok := c.Settings["maxclients"]; ok {
		args[slices.Index(args, "-c")+1] = t
	}
	return args
}

// serverUnit renders a server's systemd unit. A shared server runs as its
// own system user in the databases' slice, confined to its own files; a
// dedicated one runs as its account, in the account's slice and sandbox.
func serverUnit(c ServerConfig, limits system.ResourceLimits) ([]byte, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	s := c.Server
	bin := binariesOf(s.Engine, s.Version)
	var exec []string
	typ := "exec"
	switch e := s.engine(); {
	case s.Engine == engineMariaDB:
		exec, typ = []string{bin.Server, "--defaults-file=" + s.ConfigDir() + "/my.cnf"}, "notify"
	case e.mysqlFamily():
		exec = []string{bin.Server, "--defaults-file=" + s.ConfigDir() + "/my.cnf"}
	case s.Engine == enginePostgreSQL:
		exec, typ = []string{bin.Server, "-D", s.DataDir(), "-c", "config_file=" + s.ConfigDir() + "/postgresql.conf"}, "notify"
	case s.Engine == engineValkey:
		exec = []string{bin.Server, s.ConfigDir() + "/valkey.conf"}
	default:
		exec = memcachedArgs(c)
	}
	start, err := system.QuoteExec(exec)
	if err != nil {
		return nil, err
	}
	var u system.UnitFile
	unit := u.Section("Unit").
		Add("Description", engineTitle(s.Engine, s.Version)+" database server "+s.Name).
		Add("After", "network.target")
	if !s.dedicated() {
		unit.Add("PartOf", serversSlice)
	}
	svc := u.Section("Service").Add("Type", typ).Add("ExecStart", start)
	for _, e := range bin.env() {
		svc.Add("Environment", `"`+e+`"`)
	}
	if s.Engine == enginePostgreSQL {
		svc.Add("ExecReload", "/usr/bin/kill -s HUP $MAINPID")
		svc.Add("KillMode", "mixed").Add("KillSignal", "INT")
	}
	svc.Add("Restart", "on-failure").Add("RestartSec", "5s").
		Add("TimeoutStartSec", "300s").Add("TimeoutStopSec", "600s").
		Add("LimitNOFILE", "65536").
		Add("RuntimeDirectory", "racksail-db/"+s.Name).
		Add("SyslogIdentifier", "racksail-db-"+s.Name)
	entries, err := limits.Entries()
	if err != nil {
		return nil, err
	}
	if s.dedicated() {
		svc.Add("Slice", system.AccountSlice(s.Account))
		svc.Add("RuntimeDirectoryMode", "0750")
		sandbox := system.Sandbox{
			User: s.Account, Group: s.Account, BindPaths: []string{s.Root()},
			AllowWriteExecute: false,
		}
		if s.Port > 0 {
			sandbox.SocketBindAllow = []string{"tcp:" + strconv.Itoa(s.Port)}
		}
		sb, err := sandbox.Entries()
		if err != nil {
			return nil, err
		}
		svc.AddEntries(entries...).AddEntries(sb...)
	} else {
		svc.Add("Slice", serversSlice)
		svc.Add("RuntimeDirectoryMode", "0755")
		svc.Add("User", s.OSUser()).Add("Group", s.OSUser())
		svc.AddEntries(entries...)
		svc.AddEntries(sharedSandbox(s)...)
	}
	u.Section("Install").Add("WantedBy", "multi-user.target")
	return u.Render()
}

// sharedSandbox confines a shared server to its own files: it reads its
// configuration and programs, writes its data, logs and socket, and sees
// nothing of the accounts or the platform's sockets.
func sharedSandbox(s ServerRef) []system.UnitEntry {
	return []system.UnitEntry{
		{Key: "ProtectSystem", Value: "strict"},
		{Key: "ReadWritePaths", Value: s.DataDir() + " " + s.LogDir()},
		{Key: "ProtectHome", Value: "yes"},
		{Key: "PrivateTmp", Value: "yes"},
		{Key: "PrivateDevices", Value: "yes"},
		{Key: "NoNewPrivileges", Value: "yes"},
		{Key: "ProtectKernelTunables", Value: "yes"},
		{Key: "ProtectKernelModules", Value: "yes"},
		{Key: "ProtectKernelLogs", Value: "yes"},
		{Key: "ProtectControlGroups", Value: "yes"},
		{Key: "ProtectClock", Value: "yes"},
		{Key: "ProtectHostname", Value: "yes"},
		{Key: "RestrictSUIDSGID", Value: "yes"},
		{Key: "RestrictRealtime", Value: "yes"},
		{Key: "RestrictNamespaces", Value: "yes"},
		{Key: "LockPersonality", Value: "yes"},
		{Key: "CapabilityBoundingSet", Value: ""},
		{Key: "SystemCallArchitectures", Value: "native"},
		{Key: "SystemCallFilter", Value: "@system-service"},
		{Key: "RestrictAddressFamilies", Value: "AF_UNIX AF_INET AF_INET6"},
		{Key: "InaccessiblePaths", Value: "-" + system.RunDir},
		{Key: "UMask", Value: "0027"},
	}
}

// sliceUnit is the slice shared servers run in.
func sliceUnit() ([]byte, error) {
	return system.SliceSpec{Description: "Racksail database servers"}.Render()
}

// clusterConfig keeps the PostgreSQL packages from creating a cluster of
// their own when they're installed: every PostgreSQL server is one of
// Racksail's.
var clusterConfig = []byte(system.GeneratedHeader + "\ncreate_main_cluster = false\n")

// clusterConfigPath is where postgresql-common reads it from.
const clusterConfigPath = "/etc/postgresql-common/createcluster.d/50-racksail.conf"

// readyTimeout is how long operations wait for a server that was just
// started to answer.
const readyTimeout = 2 * time.Minute
