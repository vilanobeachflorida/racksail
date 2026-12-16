package databases

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// serverFiles is the view the servers' files are reached through: below
// dataRoot, never following a link. A view rooted at a server's own root
// would take a link planted there to wherever it leads.
func serverFiles(env *agent.Env) system.Files { return env.System.Files.Beneath(dataRoot) }

// initializedFile records which engine and version made a server's data, in
// the root that only root writes.
func initializedFile(s ServerRef) string { return s.Root() + "/initialized" }

// initializingFile says, while it is there, that a server's data directory
// is being made, or was when that broke off.
func initializingFile(s ServerRef) string { return s.Root() + "/initializing" }

// initializedBy returns the engine and version that made a server's data.
func initializedBy(ctx context.Context, env *agent.Env, s ServerRef) (string, error) {
	data, err := serverFiles(env).ReadFile(ctx, initializedFile(s), 256)
	if errors.Is(err, system.ErrNotFound) {
		return "", nil
	}
	return strings.TrimSpace(string(data)), err
}

func engineMark(s ServerRef) string { return s.Engine + " " + s.Version }

// ServerInput names a server.
type ServerInput struct {
	Server ServerRef `json:"server" doc:"The server"`
}

// Validate implements agent.Input.
func (in ServerInput) Validate() error { return in.Server.Validate() }

// InitServer makes a server's data directory with its engine, once: the
// MySQL-family engines with root signing in by who runs the client over
// the socket, PostgreSQL with its superuser signing in the same way.
var InitServer = agent.Register(agent.Def[ServerInput, agent.Result]{
	Name:    "databases.InitServer",
	Summary: "Make a database server's data directory",
	Description: "Initializes the data directory of a server with its engine, so its administrator signs in only by being root on " +
		"the machine. A directory made before is left alone, and one made by another engine is refused.",
	Effects: func(in ServerInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "initialize", Target: in.Server.DataDir(), Detail: engineTitle(in.Server.Engine, in.Server.Version)}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ServerInput) (agent.Result, error) {
		s := in.Server
		mark, err := initializedBy(ctx, env, s)
		if err != nil {
			return agent.Result{}, err
		}
		if mark == engineMark(s) {
			if err := removeInitializing(ctx, env, s); err != nil {
				return agent.Result{}, err
			}
			return takeOver(ctx, env, s)
		}
		if mark != "" {
			return agent.Result{}, fmt.Errorf("the data of %s was made by %s, not %s: %w", s.Name, mark, engineTitle(s.Engine, s.Version), system.ErrExists)
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "initialize", Target: s.DataDir(), Detail: engineTitle(s.Engine, s.Version)}
		if env.Check {
			return agent.Changed(effect), nil
		}
		var cmd system.Command
		switch e := s.engine(); {
		case s.Engine == engineMariaDB:
			cmd = mariadbInit(s)
		case e.mysqlFamily():
			cmd = mysqlInit(s)
		case s.Engine == enginePostgreSQL:
			cmd = postgresInit(s)
		default:
			// A cache has nothing to initialize.
			return agent.Changed(effect), markInitialized(ctx, env, s)
		}
		if err := prepareDataDir(ctx, env, s); err != nil {
			return agent.Result{}, err
		}
		if s.Engine != engineMariaDB && s.engine().mysqlFamily() {
			// root signs in by who runs the client from the start: the
			// data directory never has an administrator without one.
			if err := writeInitSQL(ctx, env, s); err != nil {
				return agent.Result{}, err
			}
			defer env.System.Files.Beneath(runRoot).Remove(context.WithoutCancel(ctx), s.initSQL())
		}
		cmd.Timeout, cmd.Env = 10*time.Minute, binariesOf(s.Engine, s.Version).env()
		if _, err := env.System.Exec.Run(ctx, cmd); err != nil {
			return agent.Result{}, fmt.Errorf("initializing %s: %w", s.Name, err)
		}
		if err := markInitialized(ctx, env, s); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), removeInitializing(ctx, env, s)
	},
})

// removeInitializing takes the mark of a data directory being made off a
// server whose data is whole.
func removeInitializing(ctx context.Context, env *agent.Env, s ServerRef) error {
	if env.Check {
		return nil
	}
	if err := serverFiles(env).Remove(ctx, initializingFile(s)); err != nil && !errors.Is(err, system.ErrNotFound) {
		return err
	}
	return nil
}

// The initializers run as the user the server runs as, never as root. As
// root, mariadb-install-db gives the data directory to the user it is told
// to with chown, which follows a link planted there, and hands that user
// PAM's helper directory in the base directory, whose helper it makes
// setuid root; as the server's user, an initializer reaches nothing that
// user couldn't, wherever a path leads. They read no option file, the
// server's my.cnf included, which the agent's file operations write and
// backups restore: everything they need is on their command line, from
// the server's reference alone.

// mariadbInit makes a MariaDB server's data directory with root signing in
// by who runs the client over the socket, and the user the server runs as
// too, as when mariadb-install-db starts as root and becomes that user.
// The base directory is Debian's /usr, or where a version from MariaDB's
// archives was unpacked.
func mariadbInit(s ServerRef) system.Command {
	bin := binariesOf(s.Engine, s.Version)
	return system.Command{Path: bin.Init, User: s.OSUser(), Args: []string{
		"--no-defaults", "--basedir=" + bin.Basedir, "--datadir=" + s.DataDir(),
		"--auth-root-authentication-method=socket", "--auth-root-socket-user=" + s.OSUser(), "--skip-test-db",
	}}
}

// mysqlInit makes a MySQL or Percona Server data directory, and has root
// sign in by who runs the client before any server runs on it.
func mysqlInit(s ServerRef) system.Command {
	bin := binariesOf(s.Engine, s.Version)
	return system.Command{Path: bin.Init, User: s.OSUser(), Args: []string{
		"--no-defaults", "--initialize-insecure", "--basedir=" + bin.Basedir, "--datadir=" + s.DataDir(),
		"--init-file=" + s.initSQL(),
	}}
}

// postgresInit makes a PostgreSQL data directory whose superuser signs in
// by who runs the client over the socket.
func postgresInit(s ServerRef) system.Command {
	bin := binariesOf(s.Engine, s.Version)
	return system.Command{Path: bin.Init, User: s.OSUser(), Args: []string{
		"--pgdata=" + s.DataDir(), "--username=" + s.Superuser(), "--auth-local=peer", "--auth-host=scram-sha-256",
		"--encoding=UTF8", "--locale=C.UTF-8", "--data-checksums",
	}}
}

// checkServerUser makes sure the user a server runs as is one it may run
// as, before anything runs as that user or is given to them: a dedicated
// server's is its account's user, never a user of the system's that has
// the account's name.
func checkServerUser(ctx context.Context, env *agent.Env, s ServerRef) error {
	u, err := env.System.Users.LookupUser(ctx, s.OSUser())
	if err != nil {
		return fmt.Errorf("the user %s runs as: %w", s.Name, err)
	}
	if s.dedicated() && (u.UID < system.AccountUIDMin || u.UID > system.AccountUIDMax) {
		return fmt.Errorf("%s isn't an account's user: %w", s.Account, system.ErrInvalid)
	}
	return nil
}

// prepareDataDir makes sure a server's data directory is a directory of
// the user it runs as, below a root of root's, before its initializer runs
// in it as that user, and empties one whose making broke off. A link at the
// server's root or at the data directory is refused, never followed.
func prepareDataDir(ctx context.Context, env *agent.Env, s ServerRef) error {
	if err := checkServerUser(ctx, env, s); err != nil {
		return err
	}
	files := serverFiles(env)
	if err := ensureDirs(ctx, files, dataRoot, s.Root(), 0o755); err != nil {
		return err
	}
	for _, dir := range []string{s.Root(), s.DataDir()} {
		if err := agent.CheckNoSymlinks(ctx, env, dir); err != nil {
			return err
		}
	}
	if err := startAfresh(ctx, files, s); err != nil {
		return err
	}
	owner := system.Owner{User: s.OSUser(), Group: s.OSUser()}
	info, err := files.Stat(ctx, s.DataDir())
	switch {
	case errors.Is(err, system.ErrNotFound):
		return files.Mkdir(ctx, s.DataDir(), 0o700, owner)
	case err != nil:
		return err
	case !info.IsDir():
		return fmt.Errorf("%s isn't a directory: %w", s.DataDir(), system.ErrInvalid)
	}
	if info.Owner != owner.User || info.Group != owner.Group {
		if err := files.Chown(ctx, s.DataDir(), owner); err != nil {
			return err
		}
	}
	if info.Perm() != 0o700 {
		return files.Chmod(ctx, s.DataDir(), 0o700)
	}
	return nil
}

// startAfresh removes a data directory whose making broke off, as when the
// machine stopped meanwhile: the initializers refuse a directory that isn't
// empty, or take it for a whole one. Only a directory that was empty is
// marked as being made, so no other is ever removed.
func startAfresh(ctx context.Context, files system.Files, s ServerRef) error {
	mark := initializingFile(s)
	_, err := files.Stat(ctx, mark)
	switch {
	case err == nil:
		if err := files.RemoveAll(ctx, s.DataDir()); err != nil && !errors.Is(err, system.ErrNotFound) {
			return err
		}
		return nil
	case !errors.Is(err, system.ErrNotFound):
		return err
	}
	entries, err := files.ReadDir(ctx, s.DataDir())
	if len(entries) > 0 || err != nil && !errors.Is(err, system.ErrNotFound) {
		return err
	}
	return files.WriteFile(ctx, mark, nil, 0o600, system.Owner{})
}

// initStatements are what a MySQL or Percona Server initializer runs once
// it has made the data directory: root signs in with the plugin the server's
// configuration loads. ALTER USER would ask for the plugin, and while the
// directory is made none is loaded.
const initStatements = "UPDATE mysql.user SET plugin = 'auth_socket', authentication_string = '' WHERE User = 'root' AND Host = 'localhost';\n"

// initSQL is where a MySQL or Percona Server initializer reads
// initStatements. The server reads the file as the user it runs as, so the
// file is that user's group's to read; and it runs what the file says with
// every privilege, so it is outside the roots the agent's file operations
// write.
func (s ServerRef) initSQL() string { return runRoot + "/" + s.Name + ".init.sql" }

// writeInitSQL writes initStatements where the server's initializer reads
// them.
func writeInitSQL(ctx context.Context, env *agent.Env, s ServerRef) error {
	if err := ensureDirs(ctx, env.System.Files, "/run", runRoot, 0o755); err != nil {
		return err
	}
	return env.System.Files.Beneath(runRoot).WriteFile(ctx, s.initSQL(), []byte(initStatements), 0o640, system.Owner{Group: s.OSUser()})
}

// takeOver gives a server's data and logs to the user it runs as, when
// they belong to another: a server that comes back after its module was
// removed keeping the data runs as a new user. It never follows a link.
func takeOver(ctx context.Context, env *agent.Env, s ServerRef) (agent.Result, error) {
	files := serverFiles(env)
	owner := system.Owner{User: s.OSUser(), Group: s.OSUser()}
	var effects []system.Effect
	for _, dir := range []string{s.DataDir(), s.LogDir()} {
		info, err := files.Stat(ctx, dir)
		if errors.Is(err, system.ErrNotFound) {
			continue
		}
		if err != nil {
			return agent.Result{}, err
		}
		if err := notLinked(info); err != nil {
			return agent.Result{}, err
		}
		if info.Owner == owner.User && info.Group == owner.Group {
			continue
		}
		effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "take over", Target: dir, Detail: "for " + owner.User})
		if env.Check {
			continue
		}
		if err := checkServerUser(ctx, env, s); err != nil {
			return agent.Result{}, err
		}
		if err := chownTree(ctx, files, dir, owner); err != nil {
			return agent.Result{}, err
		}
	}
	if len(effects) == 0 {
		return agent.Unchanged(), nil
	}
	return agent.Changed(effects...), nil
}

// notLinked refuses a server's directory that is a symbolic link, which a
// server's directories never are.
func notLinked(info system.FileInfo) error {
	if info.IsSymlink() {
		return fmt.Errorf("%s is a symbolic link, which isn't followed here: %w", info.Path, system.ErrInvalid)
	}
	return nil
}

// chownTree gives a directory and everything in it to owner, leaving links
// alone. The directory itself goes last, so one whose owner is right was
// given away whole.
func chownTree(ctx context.Context, files system.Files, dir string, owner system.Owner) error {
	entries, err := files.ReadDir(ctx, dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		switch {
		case e.IsSymlink():
		case e.IsDir():
			if err := chownTree(ctx, files, e.Path, owner); err != nil {
				return err
			}
		default:
			if err := files.Chown(ctx, e.Path, owner); err != nil {
				return err
			}
		}
	}
	return files.Chown(ctx, dir, owner)
}

// ConfigureInput is a server's configuration.
type ConfigureInput struct {
	Config ServerConfig `json:"config" doc:"The server's settings"`
}

// Validate implements agent.Input.
func (in ConfigureInput) Validate() error { return in.Config.Validate() }

// ConfigureServer writes a server's configuration files, rendered here from
// its checked settings, and restarts the server when a file it only reads
// at start changed, or reloads it otherwise.
var ConfigureServer = agent.Register(agent.Def[ConfigureInput, agent.Result]{
	Name:      "databases.ConfigureServer",
	Summary:   "Configure a database server",
	Sensitive: true,
	Description: "Renders a server's configuration from its settings, each from the engine's allowlist, writes the files that changed " +
		"and restarts or reloads the server if it runs. A PostgreSQL server taking remote clients first gets a certificate of its own for them.",
	Effects: func(in ConfigureInput) []system.Effect {
		files, _ := renderConfig(in.Config)
		var out []system.Effect
		for _, f := range files {
			out = append(out, system.Effect{Type: system.EffectFile, Action: "write", Target: f.Path})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in ConfigureInput) (agent.Result, error) {
		s := in.Config.Server
		rendered, err := renderConfig(in.Config)
		if err != nil {
			return agent.Result{}, err
		}
		files := env.System.Files.Beneath(configRoot)
		var effects []system.Effect
		restart, reload := false, false
		if in.Config.remoteTLS() {
			// The certificate comes first: the server reads it as soon as
			// its configuration names it.
			tls, err := ensureTLS(ctx, env, s)
			if err != nil {
				return agent.Result{}, err
			}
			effects = append(effects, tls...)
			restart = restart || len(tls) > 0
		}
		var changed []ConfigFile
		for _, f := range rendered {
			have, err := files.ReadFile(ctx, f.Path, 1<<20)
			if err == nil && bytes.Equal(have, f.Content) {
				// A file a replica of the server's left, run as another
				// user, changes hands with the same content.
				if info, err := files.Stat(ctx, f.Path); err != nil || info.Group == s.OSUser() {
					continue
				}
			}
			changed = append(changed, f)
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: f.Path})
			restart = restart || f.Restart
			reload = reload || !f.Restart
		}
		if len(changed) == 0 && len(effects) == 0 {
			return agent.Unchanged(), nil
		}
		up, err := running(ctx, env, s)
		if err != nil {
			return agent.Result{}, err
		}
		if up {
			action := "reload"
			if restart {
				action = "restart"
			}
			effects = append(effects, system.Effect{Type: system.EffectService, Action: action, Target: s.Unit()})
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		if err := ensureDirs(ctx, env.System.Files, system.ConfigDir, s.ConfigDir(), 0o755); err != nil {
			return agent.Result{}, err
		}
		owner := system.Owner{Group: s.OSUser()}
		for _, f := range changed {
			if err := files.WriteFile(ctx, f.Path, f.Content, 0o640, owner); err != nil {
				return agent.Result{}, err
			}
		}
		switch {
		case up && restart:
			err = env.System.Units.Restart(ctx, s.Unit())
		case up && reload:
			err = env.System.Units.Reload(ctx, s.Unit())
		}
		return agent.Changed(effects...), err
	},
})

// PrepareServer waits for a server that was just started and sets up what
// Racksail reads from it: PostgreSQL's statement statistics.
var PrepareServer = agent.Register(agent.Def[ServerInput, agent.Result]{
	Name:    "databases.PrepareServer",
	Summary: "Wait for a database server and prepare it",
	Description: "Waits until a server answers, then sets up what Racksail reads from it, such as PostgreSQL's statement statistics " +
		"for slow queries, and has a MySQL or Percona Server's administrator sign in only by being root on the machine.",
	Effects: func(in ServerInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "prepare", Target: in.Server.Unit()}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ServerInput) (agent.Result, error) {
		s := in.Server
		if !s.engine().sql() {
			return agent.Unchanged(), nil
		}
		up, err := reachable(ctx, env, s)
		if err != nil {
			return agent.Result{}, err
		}
		effect := system.Effect{Type: system.EffectService, Action: "prepare", Target: s.Unit()}
		if !up {
			if env.Check {
				return agent.Changed(effect), nil
			}
			return agent.Result{}, ErrNotRunning.New("server", s.Name)
		}
		var ask, prepared, prepare string
		switch s.Engine {
		case enginePostgreSQL:
			ask, prepared = "SELECT count(*) FROM pg_extension WHERE extname = 'pg_stat_statements';\n", "1"
			prepare = postgresScriptHeader + "CREATE EXTENSION IF NOT EXISTS pg_stat_statements;\n"
		case engineMySQL, enginePercona:
			// Its initializer was told to, which is made sure of here.
			ask, prepared = "SELECT plugin FROM mysql.user WHERE User = 'root' AND Host = 'localhost';\n", "auth_socket"
			prepare = "ALTER USER 'root'@'localhost' IDENTIFIED WITH auth_socket;\n"
		default:
			return agent.Unchanged(), nil
		}
		out, err := runSQL(ctx, env, s, "", ask)
		if err != nil {
			return agent.Result{}, err
		}
		if strings.TrimSpace(out) == prepared {
			return agent.Unchanged(), nil
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		_, err = runSQL(ctx, env, s, "", prepare)
		return agent.Changed(effect), err
	},
})

// DatabaseSize is what measuring found of one database.
type DatabaseSize struct {
	Name      string `json:"name" doc:"The database"`
	SizeBytes int64  `json:"sizeBytes" doc:"How much it takes, in bytes"`
	Tables    int    `json:"tables" doc:"How many tables it has"`
}

// Measurement is what measuring a server found.
type Measurement struct {
	Databases   []DatabaseSize `json:"databases" doc:"Every database of the server"`
	Connections int            `json:"connections" doc:"How many clients are connected"`
}

const mysqlMeasure = "SELECT 'db', s.SCHEMA_NAME, COALESCE(SUM(t.DATA_LENGTH + t.INDEX_LENGTH), 0), COUNT(t.TABLE_NAME) " +
	"FROM information_schema.SCHEMATA s LEFT JOIN information_schema.TABLES t ON t.TABLE_SCHEMA = s.SCHEMA_NAME " +
	"WHERE s.SCHEMA_NAME NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys') GROUP BY s.SCHEMA_NAME;\n" +
	"SHOW GLOBAL STATUS LIKE 'Threads_connected';\n"

// mysqlSizesNow has MySQL and Percona Server look at their tables, whose
// sizes they otherwise answer as they were up to a day ago. MariaDB always
// looks.
const mysqlSizesNow = "SET SESSION information_schema_stats_expiry = 0;\n"

const postgresMeasure = "SELECT 'db', d.datname, pg_database_size(d.datname), 0 FROM pg_database d " +
	"WHERE NOT d.datistemplate AND d.datname <> 'postgres';\n" +
	"SELECT 'connections', count(*) FROM pg_stat_activity WHERE backend_type = 'client backend';\n"

// parseMeasurement reads what the measuring queries printed.
func parseMeasurement(out string) (Measurement, error) {
	m := Measurement{Databases: []DatabaseSize{}}
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		switch {
		case f[0] == "db" && len(f) == 4:
			size, err1 := strconv.ParseInt(f[2], 10, 64)
			tables, err2 := strconv.Atoi(f[3])
			if err1 != nil || err2 != nil {
				return m, fmt.Errorf("the server described a database as %q", line)
			}
			m.Databases = append(m.Databases, DatabaseSize{Name: f[1], SizeBytes: size, Tables: tables})
		case (f[0] == "connections" || f[0] == "Threads_connected") && len(f) == 2:
			n, err := strconv.Atoi(f[1])
			if err != nil {
				return m, fmt.Errorf("the server counted connections as %q", f[1])
			}
			m.Connections = n
		}
	}
	return m, nil
}

// MeasureServer measures every database of a server and its connections.
var MeasureServer = agent.Register(agent.Def[ServerInput, Measurement]{
	Name:        "databases.MeasureServer",
	Summary:     "Measure a database server's databases",
	Description: "Reports how much each database of a server takes and how many clients are connected to it.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in ServerInput) (Measurement, error) {
		s := in.Server
		if !s.engine().sql() {
			return Measurement{Databases: []DatabaseSize{}}, nil
		}
		query := mysqlMeasure
		switch s.Engine {
		case enginePostgreSQL:
			query = postgresMeasure
		case engineMySQL, enginePercona:
			query = mysqlSizesNow + mysqlMeasure
		}
		out, err := runSQL(ctx, env, s, "", query)
		if err != nil {
			return Measurement{}, err
		}
		return parseMeasurement(out)
	},
})

// ServerFacts are what a server holds that decides whether it can move to
// another engine.
type ServerFacts struct {
	Databases int `json:"databases" doc:"How many databases it holds"`
	// Engines counts tables by storage engine, and Features what the
	// databases use that not every engine has, by name.
	Engines    map[string]int `json:"engines,omitempty" doc:"How many tables each storage engine keeps"`
	Features   map[string]int `json:"features,omitempty" doc:"How often the databases use what not every engine has"`
	Extensions []string       `json:"extensions,omitempty" doc:"PostgreSQL extensions in use"`
}

const mysqlInspect = "SELECT 'databases', COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys');\n" +
	"SELECT 'engine', ENGINE, COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys') AND ENGINE IS NOT NULL GROUP BY ENGINE;\n" +
	"SELECT 'feature', CONCAT('table_type:', TABLE_TYPE), COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys') GROUP BY TABLE_TYPE;\n" +
	"SELECT 'feature', CONCAT('column_type:', DATA_TYPE), COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys') GROUP BY DATA_TYPE;\n" +
	"SELECT 'feature', CONCAT('collation:', COLLATION_NAME), COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys') AND COLLATION_NAME IS NOT NULL GROUP BY COLLATION_NAME;\n"

// mysqlInspectDatabase is mysqlInspect for one database.
func mysqlInspectDatabase(database string) string {
	return strings.ReplaceAll(mysqlInspect, "TABLE_SCHEMA NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys')", "TABLE_SCHEMA = "+mustString(database))
}

const postgresInspect = "SELECT 'databases', count(*) FROM pg_database WHERE NOT datistemplate AND datname <> 'postgres';\n" +
	"SELECT 'extension', extname FROM pg_extension WHERE extname NOT IN ('plpgsql', 'pg_stat_statements');\n"

// parseFacts reads what the inspecting queries printed.
func parseFacts(out string) (ServerFacts, error) {
	f := ServerFacts{Engines: map[string]int{}, Features: map[string]int{}}
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		cols := strings.Split(line, "\t")
		count := func(i int) (int, error) {
			n, err := strconv.Atoi(cols[i])
			if err != nil {
				return 0, fmt.Errorf("the server answered %q", line)
			}
			return n, nil
		}
		switch {
		case cols[0] == "databases" && len(cols) == 2:
			n, err := count(1)
			if err != nil {
				return f, err
			}
			f.Databases = n
		case cols[0] == "engine" && len(cols) == 3:
			n, err := count(2)
			if err != nil {
				return f, err
			}
			f.Engines[strings.ToLower(cols[1])] += n
		case cols[0] == "feature" && len(cols) == 3:
			n, err := count(2)
			if err != nil {
				return f, err
			}
			f.Features[strings.ToLower(cols[1])] += n
		case cols[0] == "extension" && len(cols) == 2:
			f.Extensions = append(f.Extensions, cols[1])
		}
	}
	slices.Sort(f.Extensions)
	return f, nil
}

// InspectServer reports what a server's databases use that decides whether
// it can move to another engine.
var InspectServer = agent.Register(agent.Def[ServerInput, ServerFacts]{
	Name:        "databases.InspectServer",
	Summary:     "Inspect what a database server's databases use",
	Description: "Counts a server's tables by storage engine, the column types, table types and collations they use, and PostgreSQL's extensions, for the engine switch's compatibility check.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in ServerInput) (ServerFacts, error) {
		s := in.Server
		if !s.engine().sql() {
			return ServerFacts{}, nil
		}
		query := mysqlInspect
		if s.Engine == enginePostgreSQL {
			query = postgresInspect
		}
		out, err := runSQL(ctx, env, s, "", query)
		if err != nil {
			return ServerFacts{}, err
		}
		return parseFacts(out)
	},
})

// SlowReadInput asks for a server's slow queries since an offset into its
// slow query log.
type SlowReadInput struct {
	Server ServerRef `json:"server" doc:"The server"`
	Offset int64     `json:"offset,omitempty" minimum:"0" doc:"How far into the slow query log the last read got"`
	// Reset starts PostgreSQL's statistics over, as a week passes.
	Reset bool `json:"reset,omitempty" doc:"Whether to start PostgreSQL's statement statistics over after reading them"`
}

// Validate implements agent.Input.
func (in SlowReadInput) Validate() error {
	if in.Offset < 0 {
		return fmt.Errorf("offset %d", in.Offset)
	}
	return in.Server.Validate()
}

// SlowRead is what reading slow queries found.
type SlowRead struct {
	Entries []SlowEntry `json:"entries" doc:"The slow queries found"`
	// Offset is where the next read starts; Cumulative says the entries
	// are totals since the statistics started, as PostgreSQL keeps them.
	Offset     int64 `json:"offset" doc:"Where the next read of the log starts"`
	Cumulative bool  `json:"cumulative,omitempty" doc:"Whether the entries are totals since the statistics started rather than single runs"`
}

// Slow query logs are read in pieces of this size, and rotated past the
// larger.
const (
	slowReadMax   = 4 << 20
	slowRotateMax = 64 << 20
)

// ReadSlowQueries reads what a server recorded as slow: a MySQL-family
// server's slow query log from where the last read stopped, or PostgreSQL's
// statement statistics.
var ReadSlowQueries = agent.Register(agent.Def[SlowReadInput, SlowRead]{
	Name:    "databases.ReadSlowQueries",
	Summary: "Read a database server's slow queries",
	Description: "Reads the slow query log of a MySQL-family server from where the last read stopped, starting it over once it grows large, " +
		"or the statements PostgreSQL's statistics found slow.",
	Run: func(ctx context.Context, env *agent.Env, in SlowReadInput) (SlowRead, error) {
		s := in.Server
		if s.Engine == enginePostgreSQL {
			out, err := runSQL(ctx, env, s, "", postgresSlowQuery)
			if err != nil {
				return SlowRead{}, err
			}
			entries, err := parsePostgresStatements(out)
			if err != nil {
				return SlowRead{}, err
			}
			if in.Reset && !env.Check {
				if _, err := runSQL(ctx, env, s, "", "SELECT pg_stat_statements_reset();\n"); err != nil {
					return SlowRead{}, err
				}
			}
			return SlowRead{Entries: entries, Cumulative: true}, nil
		}
		if !s.engine().mysqlFamily() {
			return SlowRead{Entries: []SlowEntry{}}, nil
		}
		logs := serverFiles(env)
		info, err := logs.Stat(ctx, s.SlowLog())
		if errors.Is(err, system.ErrNotFound) {
			return SlowRead{Entries: []SlowEntry{}}, nil
		}
		if err != nil {
			return SlowRead{}, err
		}
		offset := in.Offset
		if offset > info.Size {
			offset = 0
		}
		f, err := logs.OpenRandom(ctx, s.SlowLog())
		if err != nil {
			return SlowRead{}, err
		}
		size := min(info.Size-offset, slowReadMax)
		buf := make([]byte, size)
		n, err := f.ReadAt(buf, offset)
		f.Close()
		if err != nil && !errors.Is(err, io.EOF) {
			return SlowRead{}, err
		}
		buf = buf[:n]
		// Stop at the last complete entry, so the next read starts at one.
		if offset+int64(n) < info.Size {
			if i := bytes.LastIndex(buf, []byte("\n# Time:")); i > 0 {
				buf = buf[:i+1]
			}
		}
		entries := parseSlowLog(buf)
		next := offset + int64(len(buf))
		if next >= info.Size && info.Size > slowRotateMax && !env.Check {
			if err := logs.Rename(ctx, s.SlowLog(), s.SlowLog()+".old"); err != nil {
				return SlowRead{}, err
			}
			if _, err := runSQL(ctx, env, s, "", "FLUSH SLOW LOGS;\n"); err != nil {
				return SlowRead{}, err
			}
			next = 0
		}
		return SlowRead{Entries: entries, Offset: next}, nil
	},
})

// postgresSlowQuery reads the statements PostgreSQL found slowest.
const postgresSlowQuery = "SELECT d.datname, r.rolname, s.calls, round(s.total_exec_time::numeric, 3), round(s.max_exec_time::numeric, 3), s.rows, " +
	"s.shared_blks_hit + s.shared_blks_read, replace(replace(s.query, E'\\n', ' '), E'\\t', ' ') FROM pg_stat_statements s " +
	"JOIN pg_database d ON d.oid = s.dbid JOIN pg_roles r ON r.oid = s.userid " +
	"WHERE s.calls > 0 AND d.datname <> 'postgres' ORDER BY s.total_exec_time DESC LIMIT 200;\n"

// parsePostgresStatements reads what postgresSlowQuery printed.
func parsePostgresStatements(out string) ([]SlowEntry, error) {
	entries := []SlowEntry{}
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		f := strings.SplitN(line, "\t", 8)
		if len(f) != 8 {
			return nil, fmt.Errorf("PostgreSQL described a statement as %q", line)
		}
		calls, err1 := strconv.ParseInt(f[2], 10, 64)
		total, err2 := strconv.ParseFloat(f[3], 64)
		maxMS, err3 := strconv.ParseFloat(f[4], 64)
		rows, err4 := strconv.ParseInt(f[5], 10, 64)
		blocks, err5 := strconv.ParseInt(f[6], 10, 64)
		if err := errors.Join(err1, err2, err3, err4, err5); err != nil {
			return nil, fmt.Errorf("PostgreSQL described a statement as %q", line)
		}
		entries = append(entries, SlowEntry{
			Database: f[0], User: f[1], Count: calls, QueryMS: total, MaxMS: maxMS, RowsSent: rows, RowsRead: blocks, Query: f[7],
		})
	}
	return entries, nil
}

// LimitInput lists how long users' queries may run on a server.
type LimitInput struct {
	Server ServerRef   `json:"server" doc:"The server"`
	Limits []UserLimit `json:"limits" doc:"How long each user's queries may run"`
}

// UserLimit is how long one user's queries may run.
type UserLimit struct {
	User    string `json:"user" doc:"The user"`
	Seconds int    `json:"seconds" minimum:"1" doc:"How long a query may run, in seconds"`
}

// Validate implements agent.Input.
func (in LimitInput) Validate() error {
	if err := in.Server.Validate(); err != nil {
		return err
	}
	for _, l := range in.Limits {
		if err := checkUserName(l.User); err != nil {
			return fmt.Errorf("user %q: %w", l.User, err)
		}
		if l.Seconds < 1 {
			return fmt.Errorf("user %s: a limit of %d seconds", l.User, l.Seconds)
		}
	}
	return nil
}

// Stopped is how many queries were stopped.
type Stopped struct {
	agent.Result
	Queries int `json:"queries" doc:"How many queries were stopped"`
}

// KillLongQueries stops queries that ran longer than their user may, on
// MySQL and Percona Server, which have no limit of their own for it.
var KillLongQueries = agent.Register(agent.Def[LimitInput, Stopped]{
	Name:    "databases.KillLongQueries",
	Summary: "Stop queries that run past their user's limit",
	Description: "Stops the queries of users with a query time limit that ran longer than it, on servers whose engine doesn't enforce " +
		"such a limit itself. The users stay connected.",
	Effects: func(in LimitInput) []system.Effect {
		return []system.Effect{{Type: system.EffectProcess, Action: "stop", Target: "long queries on " + in.Server.Name}}
	},
	Run: func(ctx context.Context, env *agent.Env, in LimitInput) (Stopped, error) {
		s := in.Server
		if !s.engine().mysqlFamily() || len(in.Limits) == 0 {
			return Stopped{}, nil
		}
		var names []string
		limit := map[string]int{}
		for _, l := range in.Limits {
			names = append(names, mustString(l.User))
			limit[l.User] = l.Seconds
		}
		out, err := runSQL(ctx, env, s, "", "SELECT ID, USER, TIME FROM information_schema.PROCESSLIST WHERE COMMAND = 'Query' AND USER IN ("+strings.Join(names, ", ")+");\n")
		if err != nil {
			return Stopped{}, err
		}
		var kills []string
		for _, line := range strings.Split(out, "\n") {
			f := strings.Split(line, "\t")
			if len(f) != 3 {
				continue
			}
			id, err1 := strconv.ParseInt(f[0], 10, 64)
			secs, err2 := strconv.Atoi(f[2])
			if err1 != nil || err2 != nil || secs <= limit[f[1]] {
				continue
			}
			kills = append(kills, "KILL QUERY "+strconv.FormatInt(id, 10)+";")
		}
		if len(kills) == 0 {
			return Stopped{}, nil
		}
		res := Stopped{Result: agent.Changed(system.Effect{Type: system.EffectProcess, Action: "stop", Target: strconv.Itoa(len(kills)) + " queries on " + s.Name}), Queries: len(kills)}
		if env.Check {
			return res, nil
		}
		// A query that ended meanwhile is no error.
		for _, k := range kills {
			if _, err := runSQL(ctx, env, s, "", k+"\n"); err != nil && !strings.Contains(err.Error(), "Unknown thread") {
				return Stopped{}, err
			}
		}
		return res, nil
	},
})
