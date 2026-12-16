package performance

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Where database servers listen, as the databases module runs them: each
// in a runtime directory of its own, named after the server.
const dbRunDir = "/run/racksail-db"

// The programs that read a server's statistics: each engine's own
// administration client, which the server's packages bring.
const (
	progMariaDBAdmin = "/usr/bin/mariadb-admin"
	progPsql         = "/usr/bin/psql"
	progValkeyCLI    = "/usr/bin/valkey-cli"
	progMemcachedCLI = "/usr/share/memcached/scripts/memcached-tool"
)

// The upstream ids the databases module installs MySQL and Percona Server
// as, whose versions run from their own directories under the runtimes.
var vendorUpstream = map[string]string{engineMySQL: "mysql", enginePercona: "percona-server"}

var (
	serverNamePattern = lazyregexp.New(`^[a-z][a-z0-9-]{1,19}$`)
	versionPattern    = lazyregexp.New(`^[0-9]{1,2}(\.[0-9]{1,2})?$`)
	engines           = []string{engineMariaDB, engineMySQL, enginePercona, enginePostgreSQL, engineValkey, engineMemcached}
)

// DatabaseInput names a database server whose statistics are read.
type DatabaseInput struct {
	Engine  string `json:"engine" doc:"The server's engine"`
	Version string `json:"version" doc:"The engine's version"`
	Server  string `json:"server" doc:"The server's name, which names its unit and directories"`
	// Account is the slug of the account a dedicated server runs as.
	Account string `json:"account,omitempty" doc:"The account a dedicated server runs as; empty for a shared one"`
	Port    int    `json:"port,omitempty" doc:"The server's TCP port, which PostgreSQL names its socket after"`
	// Password is what a Valkey server's clients sign in with.
	Password string `json:"password,omitempty" doc:"The password a Valkey server's clients sign in with"`
}

// Validate implements agent.Input.
func (in DatabaseInput) Validate() error {
	ok := false
	for _, e := range engines {
		ok = ok || e == in.Engine
	}
	switch {
	case !ok:
		return fmt.Errorf("engine %q: %w", in.Engine, system.ErrInvalid)
	case !versionPattern.MatchString(in.Version):
		return fmt.Errorf("version %q: %w", in.Version, system.ErrInvalid)
	case !serverNamePattern.MatchString(in.Server):
		return fmt.Errorf("server %q: %w", in.Server, system.ErrInvalid)
	case in.Account != "" && !slugPattern.MatchString(in.Account):
		return fmt.Errorf("account %q: %w", in.Account, system.ErrInvalid)
	case in.Port < 0 || in.Port > 65535:
		return fmt.Errorf("port %d: %w", in.Port, system.ErrInvalid)
	case strings.ContainsAny(in.Password, "\x00\r\n"):
		return fmt.Errorf("the password holds a control character: %w", system.ErrInvalid)
	}
	return nil
}

func (in DatabaseInput) runDir() string { return path.Join(dbRunDir, in.Server) }

// osUser is who a server runs as, and PostgreSQL's superuser.
func (in DatabaseInput) osUser() string {
	if in.Account != "" {
		return in.Account
	}
	return "racksail-db-" + in.Server
}

// DatabaseReading is what a server's statistics say. Counters only grow
// while the server runs; the panel works out what changed between two
// readings, and Started tells a restart from a counter that went down.
type DatabaseReading struct {
	Running bool `json:"running" doc:"Whether the server answered"`
	// Started is when the server started, in seconds since 1970.
	Started  int64              `json:"started,omitempty" doc:"When the server started, in seconds since 1970"`
	Counters map[string]float64 `json:"counters,omitempty" doc:"What the server counted since it started, by name"`
	Gauges   map[string]float64 `json:"gauges,omitempty" doc:"What the server holds now, by name"`
}

// Names of what readings hold, the same for every engine.
const (
	cQueries        = "queries"
	cBufferRequests = "buffer_requests"
	cBufferReads    = "buffer_reads"
	cTmpTables      = "tmp_tables"
	cTmpDiskTables  = "tmp_disk_tables"
	cSlowQueries    = "slow_queries"
	cRefused        = "refused"
	cHits           = "hits"
	cMisses         = "misses"
	cEvictions      = "evictions"

	gConnections      = "connections"
	gConnectionsPeak  = "connections_peak"
	gConnectionsLimit = "connections_limit"
	gBufferMB         = "buffer_mb"
	gUsedMB           = "used_mb"
	gLimitMB          = "limit_mb"
	gKeys             = "keys"
)

// ReadDatabase reads a database server's statistics with its engine's
// administration client, over the server's own socket.
var ReadDatabase = agent.Register(agent.Def[DatabaseInput, DatabaseReading]{
	Name:      "performance.ReadDatabase",
	Summary:   "Read a database server's statistics",
	Sensitive: true,
	ReadOnly:  true,
	Description: "Reads what a database server counted since it started and what it holds now, such as its connections, buffer " +
		"hits and misses or a cache's evictions, with the engine's own administration client over the server's socket. A server " +
		"that doesn't answer is reported as not running.",
	Run: func(ctx context.Context, env *agent.Env, in DatabaseInput) (DatabaseReading, error) {
		cmd := databaseCommand(in)
		out, err := env.System.Exec.Run(ctx, cmd)
		if err != nil {
			var exit *system.ExitError
			if errors.As(err, &exit) && notRunning(exit.Stderr+string(out.Stdout)) {
				return DatabaseReading{}, nil
			}
			return DatabaseReading{}, fmt.Errorf("reading %s's statistics: %w", in.Server, err)
		}
		r, err := parseDatabase(in.Engine, string(out.Stdout), time.Now())
		if err != nil {
			return DatabaseReading{}, fmt.Errorf("reading %s's statistics: %w", in.Server, err)
		}
		return r, nil
	},
})

// postgresStatistics is what PostgreSQL is asked, one name and value a
// line.
const postgresStatistics = "SELECT 'buffer_requests', sum(blks_hit) + sum(blks_read) FROM pg_stat_database;\n" +
	"SELECT 'buffer_reads', sum(blks_read) FROM pg_stat_database;\n" +
	"SELECT 'queries', sum(xact_commit) + sum(xact_rollback) FROM pg_stat_database;\n" +
	"SELECT 'tmp_disk_tables', sum(temp_files) FROM pg_stat_database;\n" +
	"SELECT 'connections', count(*) FROM pg_stat_activity WHERE backend_type = 'client backend';\n" +
	"SELECT 'connections_limit', setting FROM pg_settings WHERE name = 'max_connections';\n" +
	"SELECT 'buffer_mb', setting::bigint * current_setting('block_size')::bigint / 1048576 FROM pg_settings WHERE name = 'shared_buffers';\n" +
	"SELECT 'started', extract(epoch FROM pg_postmaster_start_time())::bigint;\n"

// databaseCommand is the program that reads a server's statistics.
func databaseCommand(in DatabaseInput) system.Command {
	timeout := 30 * time.Second
	switch in.Engine {
	case engineMariaDB, engineMySQL, enginePercona:
		args := []string{"--no-defaults", "--protocol=socket", "--socket=" + path.Join(in.runDir(), "mysqld.sock"), "--user=root"}
		if up, ok := vendorUpstream[in.Engine]; ok {
			return system.Command{
				Path: modules.RuntimeDir(up, in.Version) + "/bin/mysqladmin", Args: append(args, "extended-status", "variables"),
				Env: []string{"LD_LIBRARY_PATH=" + modules.RuntimeDir(up, "lib")}, Timeout: timeout,
			}
		}
		// MariaDB's client insists on TLS, which a server has no
		// certificate for before version 11.4, and which a socket has no
		// use for.
		return system.Command{Path: progMariaDBAdmin, Args: append(args, "--skip-ssl", "extended-status", "variables"), Timeout: timeout}
	case enginePostgreSQL:
		return system.Command{Path: progPsql, Timeout: timeout, Stdin: []byte(postgresStatistics), Args: []string{
			"--no-psqlrc", "--no-align", "--tuples-only", "--quiet", "--field-separator=\t", "--set=ON_ERROR_STOP=1", "--no-password",
			"--host=" + in.runDir(), "--port=" + strconv.Itoa(orDefault(in.Port, 5432)), "--username=" + in.osUser(), "--dbname=postgres",
		}}
	case engineValkey:
		cmd := system.Command{Path: progValkeyCLI, Timeout: timeout, Args: []string{"-s", path.Join(in.runDir(), "valkey.sock"), "--no-auth-warning", "INFO"}}
		if in.Password != "" {
			// The client reads the password from its environment, which no
			// other user can see, rather than from its arguments.
			cmd.Env = []string{"REDISCLI_AUTH=" + in.Password}
		}
		return cmd
	}
	return system.Command{Path: progMemcachedCLI, Timeout: timeout, Args: []string{path.Join(in.runDir(), "memcached.sock"), "stats"}}
}

// notRunning says a client's failure is the server not answering.
func notRunning(msg string) bool {
	for _, s := range []string{"Can't connect", "No such file or directory", "connection to server", "Could not connect", "Connection refused", "Couldn't connect"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

// parseDatabase reads what an engine's client printed.
func parseDatabase(engine, out string, now time.Time) (DatabaseReading, error) {
	r := DatabaseReading{Running: true, Counters: map[string]float64{}, Gauges: map[string]float64{}}
	values := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch engine {
		case engineMariaDB, engineMySQL, enginePercona:
			// | Name | Value |
			f := strings.Split(line, "|")
			if len(f) >= 4 {
				values[strings.TrimSpace(f[1])] = strings.TrimSpace(f[2])
			}
		case enginePostgreSQL:
			if k, v, ok := strings.Cut(line, "\t"); ok {
				values[k] = v
			}
		case engineValkey:
			if k, v, ok := strings.Cut(line, ":"); ok && !strings.HasPrefix(line, "#") {
				values[k] = v
			}
		case engineMemcached:
			f := strings.Fields(line)
			if len(f) == 2 && !strings.HasPrefix(line, "#") {
				values[f[0]] = f[1]
			}
		}
	}
	if err := sc.Err(); err != nil {
		return r, err
	}
	if len(values) == 0 {
		return r, fmt.Errorf("the client printed nothing to read")
	}
	num := func(k string) (float64, bool) {
		v, ok := values[k]
		if !ok {
			return 0, false
		}
		n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return n, err == nil
	}
	counter := func(to, from string) {
		if n, ok := num(from); ok {
			r.Counters[to] = n
		}
	}
	gauge := func(to, from string, scale float64) {
		if n, ok := num(from); ok {
			r.Gauges[to] = round(n * scale)
		}
	}
	uptime := func(from string) {
		if n, ok := num(from); ok && n > 0 {
			// To the minute, so readings of one start agree.
			r.Started = now.Add(-time.Duration(n)*time.Second).Unix() / 60 * 60
		}
	}
	const mb = 1.0 / (1 << 20)
	switch engine {
	case engineMariaDB, engineMySQL, enginePercona:
		counter(cQueries, "Questions")
		counter(cBufferRequests, "Innodb_buffer_pool_read_requests")
		counter(cBufferReads, "Innodb_buffer_pool_reads")
		counter(cTmpTables, "Created_tmp_tables")
		counter(cTmpDiskTables, "Created_tmp_disk_tables")
		counter(cSlowQueries, "Slow_queries")
		counter(cRefused, "Connection_errors_max_connections")
		gauge(gConnections, "Threads_connected", 1)
		gauge(gConnectionsPeak, "Max_used_connections", 1)
		gauge(gConnectionsLimit, "max_connections", 1)
		gauge(gBufferMB, "innodb_buffer_pool_size", mb)
		uptime("Uptime")
	case enginePostgreSQL:
		for _, c := range []string{cBufferRequests, cBufferReads, cQueries, cTmpDiskTables} {
			counter(c, c)
		}
		gauge(gConnections, gConnections, 1)
		gauge(gConnectionsLimit, gConnectionsLimit, 1)
		gauge(gBufferMB, gBufferMB, 1)
		if n, ok := num("started"); ok {
			r.Started = int64(n) / 60 * 60
		}
	case engineValkey:
		counter(cHits, "keyspace_hits")
		counter(cMisses, "keyspace_misses")
		counter(cEvictions, "evicted_keys")
		counter(cQueries, "total_commands_processed")
		gauge(gConnections, "connected_clients", 1)
		gauge(gUsedMB, "used_memory", mb)
		gauge(gLimitMB, "maxmemory", mb)
		r.Gauges[gKeys] = valkeyKeys(values)
		uptime("uptime_in_seconds")
	case engineMemcached:
		counter(cHits, "get_hits")
		counter(cMisses, "get_misses")
		counter(cEvictions, "evictions")
		counter(cQueries, "cmd_get")
		gauge(gConnections, "curr_connections", 1)
		gauge(gUsedMB, "bytes", mb)
		gauge(gLimitMB, "limit_maxbytes", mb)
		gauge(gKeys, "curr_items", 1)
		uptime("uptime")
	}
	return r, nil
}

// valkeyKeys adds up the keys of every database INFO lists, as
// db0:keys=12,expires=0,avg_ttl=0.
func valkeyKeys(values map[string]string) float64 {
	var total float64
	for k, v := range values {
		if !strings.HasPrefix(k, "db") {
			continue
		}
		for _, part := range strings.Split(v, ",") {
			if n, ok := strings.CutPrefix(part, "keys="); ok {
				if x, err := strconv.ParseFloat(n, 64); err == nil {
					total += x
				}
			}
		}
	}
	return total
}
