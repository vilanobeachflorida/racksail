package databases

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// DatabaseInput names a database on a server, with its character set.
type DatabaseInput struct {
	Server    ServerRef `json:"server" doc:"The server"`
	Database  string    `json:"database" doc:"The database's name on the server"`
	Charset   string    `json:"charset,omitempty" doc:"Its default character set, on MySQL-family servers"`
	Collation string    `json:"collation,omitempty" doc:"Its default collation, on MySQL-family servers"`
}

// Validate implements agent.Input.
func (in DatabaseInput) Validate() error {
	if err := in.Server.Validate(); err != nil {
		return err
	}
	if !in.Server.engine().sql() {
		return fmt.Errorf("%s keeps no databases", in.Server.engine().Title)
	}
	if !databaseNamePattern.MatchString(in.Database) {
		return fmt.Errorf("database name %q", in.Database)
	}
	if (in.Charset != "" && !charsetPattern.MatchString(in.Charset)) || (in.Collation != "" && !charsetPattern.MatchString(in.Collation)) {
		return fmt.Errorf("character set %q or collation %q", in.Charset, in.Collation)
	}
	return nil
}

// notRunning is what a step that needs its server answers when the server
// isn't running: in check mode, that the step would make what it makes.
func notRunning(env *agent.Env, s ServerRef, effect system.Effect) (agent.Result, error) {
	if env.Check {
		return agent.Changed(effect), nil
	}
	return agent.Result{}, ErrNotRunning.New("server", s.Name)
}

// EnsureDatabase makes a database, keeping its character set; on
// PostgreSQL it also makes the roles its users get.
var EnsureDatabase = agent.Register(agent.Def[DatabaseInput, agent.Result]{
	Name:    "databases.EnsureDatabase",
	Summary: "Make a database",
	Description: "Creates a database on its server when it isn't there and keeps its character set; on PostgreSQL it also makes the " +
		"roles the database's users get: its owner, writers, readers, and what users keep while its writes are locked.",
	Effects: func(in DatabaseInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "create", Target: "database " + in.Database + " on " + in.Server.Name}}
	},
	Run: func(ctx context.Context, env *agent.Env, in DatabaseInput) (agent.Result, error) {
		s := in.Server
		effect := system.Effect{Type: system.EffectStorage, Action: "create", Target: "database " + in.Database + " on " + s.Name}
		up, err := reachable(ctx, env, s)
		if err != nil {
			return agent.Result{}, err
		}
		if !up {
			return notRunning(env, s, effect)
		}
		if s.engine().mysqlFamily() {
			out, err := runSQL(ctx, env, s, "", "SELECT DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = "+mustString(in.Database)+";\n")
			if err != nil {
				return agent.Result{}, err
			}
			if f := strings.Split(strings.TrimSpace(out), "\t"); len(f) == 2 {
				charset := in.Charset
				if charset == "" {
					charset = "utf8mb4"
				}
				if f[0] == charset && (in.Collation == "" || f[1] == in.Collation) {
					return agent.Unchanged(), nil
				}
				effect.Action = "update"
			}
			if env.Check {
				return agent.Changed(effect), nil
			}
			_, err = runSQL(ctx, env, s, "", mysqlScriptHeader+mysqlCreateDatabase(in.Database, in.Charset, in.Collation))
			return agent.Changed(effect), err
		}
		roles := make([]string, len(postgresRoles))
		for i, r := range postgresRoles {
			roles[i] = mustString(postgresRole(in.Database, r))
		}
		out, err := runSQL(ctx, env, s, "", "SELECT (SELECT count(*) FROM pg_database WHERE datname = "+mustString(in.Database)+
			"), (SELECT count(*) FROM pg_roles WHERE rolname IN ("+strings.Join(roles, ", ")+"));\n")
		if err != nil {
			return agent.Result{}, err
		}
		if f := strings.Split(strings.TrimSpace(out), "\t"); len(f) == 2 && f[0] == "1" && f[1] == strconv.Itoa(len(postgresRoles)) {
			owner, err := runSQL(ctx, env, s, in.Database, "SELECT nspowner::regrole FROM pg_namespace WHERE nspname = 'public';\n")
			if err != nil {
				return agent.Result{}, err
			}
			if strings.Trim(strings.TrimSpace(owner), `"`) == postgresRole(in.Database, roleOwner) {
				return agent.Unchanged(), nil
			}
		} else if len(f) == 2 && f[0] == "1" {
			effect.Action = "update"
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if _, err := runSQL(ctx, env, s, "", postgresScriptHeader+postgresCreateRoles(in.Database)); err != nil {
			return agent.Result{}, err
		}
		exists, err := runSQL(ctx, env, s, "", "SELECT count(*) FROM pg_database WHERE datname = "+mustString(in.Database)+";\n")
		if err != nil {
			return agent.Result{}, err
		}
		if strings.TrimSpace(exists) == "0" {
			if _, err := runSQL(ctx, env, s, "", postgresCreateDatabase(in.Database)); err != nil {
				return agent.Result{}, err
			}
		}
		_, err = runSQL(ctx, env, s, in.Database, postgresScriptHeader+postgresSetupDatabase(in.Database))
		return agent.Changed(effect), err
	},
})

// databaseExists reports whether a server has a database.
func databaseExists(ctx context.Context, env *agent.Env, s ServerRef, name string) (bool, error) {
	query := "SELECT count(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = " + mustString(name) + ";\n"
	if s.Engine == enginePostgreSQL {
		query = "SELECT count(*) FROM pg_database WHERE datname = " + mustString(name) + ";\n"
	}
	out, err := runSQL(ctx, env, s, "", query)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "0", nil
}

// DropDatabase removes a database with its data.
var DropDatabase = agent.Register(agent.Def[DatabaseInput, agent.Result]{
	Name:        "databases.DropDatabase",
	Summary:     "Delete a database",
	Description: "Deletes a database with everything in it, and on PostgreSQL the roles it had, ending the sessions that use it.",
	Effects: func(in DatabaseInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "delete", Target: "database " + in.Database + " on " + in.Server.Name, Destructive: true}}
	},
	Run: func(ctx context.Context, env *agent.Env, in DatabaseInput) (agent.Result, error) {
		s := in.Server
		effect := system.Effect{Type: system.EffectStorage, Action: "delete", Target: "database " + in.Database + " on " + s.Name, Destructive: true}
		up, err := reachable(ctx, env, s)
		if err != nil || !up {
			// A server that doesn't run has nothing to delete in it; its own
			// removal takes its data.
			return agent.Unchanged(), err
		}
		exists, err := databaseExists(ctx, env, s, in.Database)
		if err != nil {
			return agent.Result{}, err
		}
		if !exists && s.Engine != enginePostgreSQL {
			return agent.Unchanged(), nil
		}
		if !exists {
			roles := make([]string, len(postgresRoles))
			for i, r := range postgresRoles {
				roles[i] = mustString(postgresRole(in.Database, r))
			}
			out, err := runSQL(ctx, env, s, "", "SELECT count(*) FROM pg_roles WHERE rolname IN ("+strings.Join(roles, ", ")+");\n")
			if err != nil {
				return agent.Result{}, err
			}
			if strings.TrimSpace(out) == "0" {
				return agent.Unchanged(), nil
			}
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		script := mysqlScriptHeader + "DROP DATABASE IF EXISTS `" + in.Database + "`;\n" +
			"DROP USER IF EXISTS " + mustString(loaderName(s, in.Database)) + "@'localhost';\n" +
			mysqlForgetDatabase(in.Database)
		if s.Engine == enginePostgreSQL {
			script = postgresScriptHeader + postgresDropDatabase(in.Database)
		}
		_, err = runSQL(ctx, env, s, "", script)
		return agent.Changed(effect), err
	},
})

// UserInput is a database user as its server should have it. It carries
// the user's password, so the agent's audit trail keeps no hash of it.
type UserInput struct {
	Server   ServerRef `json:"server" doc:"The server"`
	Username string    `json:"username" doc:"The user's name"`
	// Password or PasswordHash is what the user signs in with; it is set
	// when the user is created on a host, and on the others when
	// SetPassword asks.
	Password        string      `json:"password,omitempty" doc:"The user's password"`
	PasswordHash    string      `json:"passwordHash,omitempty" doc:"A hash of the password in the engine's own form"`
	SetPassword     bool        `json:"setPassword,omitempty" doc:"Whether to set the password where the user exists already"`
	RemoteHosts     []string    `json:"remoteHosts,omitempty" doc:"Addresses and networks the user may connect from besides this machine"`
	MaxConnections  int         `json:"maxConnections,omitempty" minimum:"0" doc:"How many connections the user may have at once; no limit when zero"`
	MaxQuerySeconds int         `json:"maxQuerySeconds,omitempty" minimum:"0" doc:"How long a query of the user's may run, in seconds; no limit when zero"`
	Grants          []UserGrant `json:"grants,omitempty" doc:"The databases the user may use"`
}

// UserGrant is a user's access to one database.
type UserGrant struct {
	Database string `json:"database" doc:"The database's name on the server"`
	Access   string `json:"access" enum:"all,readwrite,readonly" doc:"How the user may use it"`
	// Locked says the database's writes are locked over its quota.
	Locked bool `json:"locked,omitempty" doc:"Whether the database's writes are locked because it is over its quota"`
}

var hashPattern = lazyregexp.New(`^[A-Za-z0-9*$./:+=-]{16,512}$`)

// Validate implements agent.Input.
func (in UserInput) Validate() error {
	if err := in.Server.Validate(); err != nil {
		return err
	}
	if !in.Server.engine().sql() {
		return fmt.Errorf("%s has no users", in.Server.engine().Title)
	}
	if !userNamePattern.MatchString(in.Username) {
		return fmt.Errorf("user name %q", in.Username)
	}
	if strings.ContainsRune(in.Password, 0) || len(in.Password) > 512 {
		return fmt.Errorf("the password holds a NUL byte or is longer than 512 characters")
	}
	if in.PasswordHash != "" && !hashPattern.MatchString(in.PasswordHash) {
		return fmt.Errorf("the password hash isn't in a form an engine keeps")
	}
	if in.MaxConnections < 0 || in.MaxQuerySeconds < 0 {
		return fmt.Errorf("limits can't be negative")
	}
	if _, err := remotePrefixes(in.RemoteHosts); err != nil {
		return err
	}
	for _, g := range in.Grants {
		if !databaseNamePattern.MatchString(g.Database) || !slices.Contains(accessLevels, g.Access) {
			return fmt.Errorf("grant of %q as %q", g.Database, g.Access)
		}
	}
	return nil
}

func (in UserInput) grants() (map[string]string, map[string]bool) {
	grants, locked := map[string]string{}, map[string]bool{}
	for _, g := range in.Grants {
		grants[g.Database] = g.Access
		locked[g.Database] = g.Locked
	}
	return grants, locked
}

// userScript returns what makes a user as the input says, and whether
// anything changes.
func userScript(ctx context.Context, env *agent.Env, in UserInput) (string, bool, error) {
	s := in.Server
	grants, locked := in.grants()
	if s.engine().mysqlFamily() {
		hosts, err := mysqlHosts(in.RemoteHosts)
		if err != nil {
			return "", false, err
		}
		out, err := runSQL(ctx, env, s, "", mysqlUserQuery(s.Engine, in.Username))
		if err != nil {
			return "", false, err
		}
		have, err := parseMySQLUser(out)
		if err != nil {
			return "", false, err
		}
		return mysqlUserScript(s.Engine, mysqlUserSpec{
			Name: in.Username, Hosts: hosts, Password: in.Password, PasswordHash: in.PasswordHash, SetPassword: in.SetPassword,
			MaxConnections: in.MaxConnections, MaxStatementSeconds: in.MaxQuerySeconds, Grants: grants, Locked: locked,
		}, have)
	}
	out, err := runSQL(ctx, env, s, "", postgresUserQuery(in.Username))
	if err != nil {
		return "", false, err
	}
	have, err := parsePostgresUser(out)
	if err != nil {
		return "", false, err
	}
	conns := in.MaxConnections
	if conns == 0 {
		conns = -1
	}
	return postgresUserScript(postgresUserSpec{
		Name: in.Username, Password: in.Password, PasswordHash: in.PasswordHash, SetPassword: in.SetPassword,
		MaxConnections: conns, StatementSeconds: in.MaxQuerySeconds, Grants: grants, Locked: locked,
	}, have)
}

// EnsureUser makes a database user, sets its password when asked, and
// keeps where it may connect from, its limits and its grants.
var EnsureUser = agent.Register(agent.Def[UserInput, agent.Result]{
	Name:      "databases.EnsureUser",
	Summary:   "Make a database user",
	Sensitive: true,
	Description: "Creates a user on its server for this machine and the remote hosts it may connect from, sets its password when asked, " +
		"and keeps its connection and query time limits and its access to databases, narrowed to reading and deleting where a database's writes are locked.",
	Effects: func(in UserInput) []system.Effect {
		return []system.Effect{{Type: system.EffectUser, Action: "update", Target: "database user " + in.Username + " on " + in.Server.Name}}
	},
	Run: func(ctx context.Context, env *agent.Env, in UserInput) (agent.Result, error) {
		s := in.Server
		effect := system.Effect{Type: system.EffectUser, Action: "update", Target: "database user " + in.Username + " on " + s.Name}
		up, err := reachable(ctx, env, s)
		if err != nil {
			return agent.Result{}, err
		}
		if !up {
			effect.Action = "create"
			return notRunning(env, s, effect)
		}
		script, changed, err := userScript(ctx, env, in)
		if err != nil || !changed {
			return agent.Result{}, err
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		_, err = runSQL(ctx, env, s, "", script)
		return agent.Changed(effect), err
	},
})

// DropUserInput names a user to remove, with the databases it worked in.
type DropUserInput struct {
	Server    ServerRef `json:"server" doc:"The server"`
	Username  string    `json:"username" doc:"The user's name"`
	Databases []string  `json:"databases,omitempty" doc:"The databases the user worked in, whose owner takes what it owned there"`
}

// Validate implements agent.Input.
func (in DropUserInput) Validate() error {
	if err := in.Server.Validate(); err != nil {
		return err
	}
	if !userNamePattern.MatchString(in.Username) {
		return fmt.Errorf("user name %q", in.Username)
	}
	for _, db := range in.Databases {
		if !databaseNamePattern.MatchString(db) {
			return fmt.Errorf("database name %q", db)
		}
	}
	return nil
}

// DropUser removes a database user, ending its sessions.
var DropUser = agent.Register(agent.Def[DropUserInput, agent.Result]{
	Name:        "databases.DropUser",
	Summary:     "Delete a database user",
	Description: "Deletes a user from its server, for every host it could connect from, ending its sessions; on PostgreSQL what it owned goes to the owners of the databases it worked in.",
	Effects: func(in DropUserInput) []system.Effect {
		return []system.Effect{{Type: system.EffectUser, Action: "delete", Target: "database user " + in.Username + " on " + in.Server.Name}}
	},
	Run: func(ctx context.Context, env *agent.Env, in DropUserInput) (agent.Result, error) {
		s := in.Server
		effect := system.Effect{Type: system.EffectUser, Action: "delete", Target: "database user " + in.Username + " on " + s.Name}
		up, err := reachable(ctx, env, s)
		if err != nil || !up {
			return agent.Unchanged(), err
		}
		if s.engine().mysqlFamily() {
			out, err := runSQL(ctx, env, s, "", mysqlUserQuery(s.Engine, in.Username))
			if err != nil {
				return agent.Result{}, err
			}
			have, err := parseMySQLUser(out)
			if err != nil {
				return agent.Result{}, err
			}
			if len(have.Hosts) == 0 {
				return agent.Unchanged(), nil
			}
			if env.Check {
				return agent.Changed(effect), nil
			}
			hosts := make([]string, 0, len(have.Hosts))
			for h := range have.Hosts {
				hosts = append(hosts, h)
			}
			slices.Sort(hosts)
			_, err = runSQL(ctx, env, s, "", mysqlDropUser(in.Username, hosts))
			return agent.Changed(effect), err
		}
		out, err := runSQL(ctx, env, s, "", "SELECT count(*) FROM pg_roles WHERE rolname = "+mustString(in.Username)+";\n")
		if err != nil {
			return agent.Result{}, err
		}
		if strings.TrimSpace(out) == "0" {
			return agent.Unchanged(), nil
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		for _, db := range in.Databases {
			exists, err := databaseExists(ctx, env, s, db)
			if err != nil {
				return agent.Result{}, err
			}
			if exists {
				if _, err := runSQL(ctx, env, s, db, postgresReleaseUser(db, in.Username)); err != nil {
					return agent.Result{}, err
				}
			}
		}
		_, err = runSQL(ctx, env, s, "", postgresDropUser(in.Username))
		return agent.Changed(effect), err
	},
})

// Where a dump goes, or a load comes from.
const (
	// placeDumps is the server's own dumps, kept as restore points.
	placeDumps = "dumps"
	// placeAccount is a file in an account's directory.
	placeAccount = "account"
	// placeDir is a file in a directory an archive or a backup is made in.
	placeDir = "dir"
)

var dumpNamePattern = lazyregexp.New(`^[0-9]{8}-[0-9]{6}$`)

// FilePlace says where a dump file is: one of the server's own dumps by
// name, a file in an account's directory, or a file where an archive is
// made.
type FilePlace struct {
	Place   string `json:"place" enum:"dumps,account,dir" doc:"Where the file is: the server's dumps, an account's directory, or where an archive is made"`
	Name    string `json:"name,omitempty" doc:"The dump's name, among the server's dumps"`
	Account string `json:"account,omitempty" doc:"The account whose directory the file is in"`
	Path    string `json:"path,omitempty" doc:"The file's path: relative to the account's directory, or absolute where an archive is made"`
}

// withDefaults names a dump the operation writes when the plan left its
// name to it: a dump by when it is made, an export likewise in the
// account's databases directory or the transfer directory. Plans leave
// names that depend on time to the operation, so a preview and its apply
// plan the same.
func (p FilePlace) withDefaults(database string, now time.Time) FilePlace {
	name := database + "-" + stamp(now) + ".sql.gz"
	switch {
	case p.Place == placeDumps && p.Name == "":
		p.Name = stamp(now)
	case p.Place == placeAccount && p.Path == "":
		p.Path = "databases/" + name
	case p.Place == placeDir && (p.Path == "" || p.Path == transferDir):
		p.Path = transferDir + "/" + name
	}
	return p
}

// resolve returns the root a file is below and its absolute path.
func (p FilePlace) resolve(s ServerRef, database string) (root, file string, err error) {
	switch p.Place {
	case placeDumps:
		if !dumpNamePattern.MatchString(p.Name) {
			return "", "", fmt.Errorf("dump name %q", p.Name)
		}
		// Below the servers' root, so a link at the server's own root or
		// at its dumps is refused rather than followed.
		return dataRoot, s.DumpDir() + "/" + database + "/" + p.Name + ".sql.gz", nil
	case placeAccount:
		if !accountSlugPattern.MatchString(p.Account) {
			return "", "", fmt.Errorf("account %q", p.Account)
		}
		rel, err := cleanRelative(p.Path)
		if err != nil {
			return "", "", err
		}
		home := accountHome(p.Account)
		return home, home + "/" + rel, nil
	case placeDir:
		root, ok := rootOf(p.Path)
		if !ok {
			return "", "", fmt.Errorf("%s isn't where archives are made", p.Path)
		}
		return root, p.Path, nil
	}
	return "", "", fmt.Errorf("place %q", p.Place)
}

// DumpOpInput dumps a database somewhere.
type DumpOpInput struct {
	Server   ServerRef `json:"server" doc:"The server"`
	Database string    `json:"database" doc:"The database"`
	To       FilePlace `json:"to" doc:"Where the dump goes"`
}

// Validate implements agent.Input.
func (in DumpOpInput) Validate() error {
	if err := (DatabaseInput{Server: in.Server, Database: in.Database}).Validate(); err != nil {
		return err
	}
	_, _, err := in.To.withDefaults(in.Database, time.Now()).resolve(in.Server, in.Database)
	return err
}

// DumpResult says where a dump was written.
type DumpResult struct {
	agent.Result
	Path      string `json:"path" doc:"Where the dump was written"`
	SizeBytes int64  `json:"sizeBytes" doc:"The dump's size, in bytes"`
}

// stagingFile is a new file of root's alone in a server's staging
// directory.
func stagingFile(s ServerRef, what string) string {
	return s.StagingDir() + "/" + what + "-" + strconv.FormatInt(time.Now().UnixNano(), 36) + ".sql"
}

// dumpCommand writes a database as SQL to a file of root's.
func dumpCommand(s ServerRef, database, file string) system.Command {
	bin := binariesOf(s.Engine, s.Version)
	if s.engine().mysqlFamily() {
		args := append(socketArgs(s, "root"), "--single-transaction", "--quick", "--routines", "--triggers", "--events", "--hex-blob",
			"--no-tablespaces", "--default-character-set=utf8mb4", "--result-file="+file)
		if s.Engine != engineMariaDB {
			args = append(args, "--set-gtid-purged=OFF")
		}
		return system.Command{Path: bin.Dump, Args: append(args, database), Timeout: bulkTimeout, Env: bin.env()}
	}
	return system.Command{Path: bin.Dump, Timeout: bulkTimeout, Args: []string{
		"--host=" + s.Socket(), "--port=" + strconv.Itoa(s.postgresPort()), "--username=" + s.Superuser(), "--no-password",
		"--no-owner", "--no-privileges", "--format=plain", "--file=" + file, database,
	}}
}

// ensureStaging makes a server's staging directory, root's alone.
func ensureStaging(ctx context.Context, env *agent.Env, s ServerRef) error {
	return ensureDirs(ctx, env.System.Files, dataRoot, s.StagingDir(), 0o700)
}

// dumpTo dumps a database to a staging file and returns its path.
func dumpTo(ctx context.Context, env *agent.Env, s ServerRef, database string) (string, error) {
	if err := ensureStaging(ctx, env, s); err != nil {
		return "", err
	}
	staged := stagingFile(s, "dump")
	if _, err := env.System.Exec.Run(ctx, dumpCommand(s, database, staged)); err != nil {
		_ = env.System.Files.Remove(ctx, staged)
		return "", fmt.Errorf("dumping %s: %w", database, sqlError(s, err))
	}
	return staged, nil
}

// DumpDatabase writes a database out as SQL: as a restore point among the
// server's dumps, into an account's directory, or where an archive is made.
var DumpDatabase = agent.Register(agent.Def[DumpOpInput, DumpResult]{
	Name:    "databases.DumpDatabase",
	Summary: "Dump a database",
	Description: "Writes a consistent dump of a database as SQL, gzip-compressed among the server's dumps or in an account's directory, " +
		"plain where an archive is made. Files in an account's directory belong to the account.",
	Effects: func(in DumpOpInput) []system.Effect {
		_, file, _ := in.To.withDefaults(in.Database, time.Now()).resolve(in.Server, in.Database)
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: file, Detail: "dump of " + in.Database}}
	},
	Run: func(ctx context.Context, env *agent.Env, in DumpOpInput) (DumpResult, error) {
		s := in.Server
		to := in.To.withDefaults(in.Database, time.Now())
		root, file, _ := to.resolve(s, in.Database)
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: file, Detail: "dump of " + in.Database}
		if env.Check {
			return DumpResult{Result: agent.Changed(effect), Path: file}, nil
		}
		if up, err := reachable(ctx, env, s); err != nil || !up {
			if err == nil {
				err = ErrNotRunning.New("server", s.Name)
			}
			return DumpResult{}, err
		}
		if to.Place == placeDir {
			// A dump never takes the place of a file that isn't one.
			if info, err := env.System.Files.Beneath(root).Stat(ctx, file); err == nil && (info.Owner != "root" || !info.Mode.IsRegular()) {
				return DumpResult{}, ErrBadPath.New("path", file, "reason", "a file that isn't a dump is there")
			}
		}
		staged, err := dumpTo(ctx, env, s, in.Database)
		if err != nil {
			return DumpResult{}, err
		}
		defer env.System.Files.Remove(ctx, staged)
		// Dumps are named by the second they're made in, so one made
		// within the same second as another takes the next free second
		// rather than the other's place.
		for at := time.Now(); in.To.Place == placeDumps && in.To.Name == ""; {
			if _, err := env.System.Files.Beneath(root).Stat(ctx, file); errors.Is(err, system.ErrNotFound) {
				break
			} else if err != nil {
				return DumpResult{}, err
			}
			at = at.Add(time.Second)
			to = in.To.withDefaults(in.Database, at)
			_, file, _ = to.resolve(s, in.Database)
			effect.Target = file
		}
		var owner system.Owner
		if in.To.Place == placeAccount {
			owner = system.Owner{User: in.To.Account, Group: in.To.Account}
			if err := ensureDirsAs(ctx, env.System.Files.Beneath(root), root, path.Dir(file), owner); err != nil {
				return DumpResult{}, err
			}
		} else if err := ensureDirs(ctx, env.System.Files.Beneath(root), root, path.Dir(file), 0o700); err != nil {
			return DumpResult{}, err
		}
		var size int64
		if !strings.HasSuffix(file, ".gz") {
			src, err := env.System.Files.Open(ctx, staged)
			if err != nil {
				return DumpResult{}, err
			}
			counted := &countingReader{r: src}
			err = env.System.Files.Beneath(root).WriteFrom(ctx, file, counted, 0o600, system.Owner{})
			src.Close()
			if err != nil {
				return DumpResult{}, err
			}
			size = counted.n
		} else if size, err = copyOut(ctx, env, staged, root, file, owner); err != nil {
			return DumpResult{}, err
		}
		effect.DiskBytes = size
		return DumpResult{Result: agent.Changed(effect), Path: file, SizeBytes: size}, nil
	},
})

// ensureDirsAs makes the directories missing below root up to dir, owned
// by owner, as an account's own directories are.
func ensureDirsAs(ctx context.Context, files system.Files, root, dir string, owner system.Owner) error {
	if dir == root || !strings.HasPrefix(dir, root+"/") {
		return nil
	}
	if err := ensureDirsAs(ctx, files, root, path.Dir(dir), owner); err != nil {
		return err
	}
	err := files.Mkdir(ctx, dir, 0o750, owner)
	if errors.Is(err, system.ErrExists) {
		return nil
	}
	return err
}

// LoadInput loads an SQL file into a database.
type LoadInput struct {
	Server   ServerRef `json:"server" doc:"The server"`
	Database string    `json:"database" doc:"The database"`
	From     FilePlace `json:"from" doc:"Where the SQL file is"`
	// Replace empties the database first.
	Replace bool `json:"replace,omitempty" doc:"Whether to empty the database before loading the file"`
	// Charset is the database's, for making it again when it is emptied.
	Charset   string `json:"charset,omitempty" doc:"The database's character set, to make it again with"`
	Collation string `json:"collation,omitempty" doc:"The database's collation, to make it again with"`
	// MaxBytes bounds the SQL the file may hold once decompressed, which
	// is staged before anything loads.
	MaxBytes int64 `json:"maxBytes,omitempty" minimum:"0" doc:"The most SQL the file may hold once decompressed, in bytes; the largest a load takes when zero"`
}

// Validate implements agent.Input.
func (in LoadInput) Validate() error {
	if err := (DatabaseInput{Server: in.Server, Database: in.Database, Charset: in.Charset, Collation: in.Collation}).Validate(); err != nil {
		return err
	}
	if in.MaxBytes < 0 {
		return fmt.Errorf("the most a load takes can't be negative")
	}
	_, _, err := in.From.resolve(in.Server, in.Database)
	return err
}

// maxSQLBytes bounds the SQL a load takes in.
const maxSQLBytes = 64 << 30

// Bounds on the SQL loaded into an account's database: a few times its
// quota, as SQL takes more room than the tables it makes, or a default
// when it has none. A small compressed file can hold far more, and it is
// staged where every account's servers keep their data.
const (
	accountSQLBytes = 8 << 30
	quotaSQLFactor  = 3
	minSQLBytes     = 64 << 20
)

// sqlLimit is the most SQL a load into a database may take in.
func sqlLimit(account bool, quotaBytes int64) int64 {
	switch {
	case quotaBytes > 0:
		return min(max(quotaBytes*quotaSQLFactor, minSQLBytes), maxSQLBytes)
	case account:
		return accountSQLBytes
	}
	return maxSQLBytes
}

// roomToStage narrows a load's limit to the space free where it is staged,
// keeping some of the filesystem free for the servers that share it.
func roomToStage(ctx context.Context, env *agent.Env, s ServerRef, limit int64) (int64, error) {
	m, err := env.System.Metrics.System(ctx)
	if err != nil {
		return 0, err
	}
	dir := s.StagingDir()
	var fs *system.FSUsage
	for i, f := range m.Filesystems {
		if (f.Mount == "/" || dir == f.Mount || strings.HasPrefix(dir, f.Mount+"/")) && (fs == nil || len(f.Mount) > len(fs.Mount)) {
			fs = &m.Filesystems[i]
		}
	}
	if fs == nil {
		return limit, nil
	}
	room := fs.FreeBytes - max(fs.SizeBytes/20, 1<<30)
	if room < minSQLBytes {
		return 0, fmt.Errorf("%s has too little free space to stage SQL in: %w", fs.Mount, system.ErrTooLarge)
	}
	return min(limit, room), nil
}

// emptyDatabase makes a database again with nothing in it.
func emptyDatabase(ctx context.Context, env *agent.Env, s ServerRef, database, charset, collation string) error {
	if s.engine().mysqlFamily() {
		_, err := runSQL(ctx, env, s, "", mysqlScriptHeader+"DROP DATABASE IF EXISTS `"+database+"`;\n"+mysqlCreateDatabase(database, charset, collation))
		return err
	}
	if _, err := runSQL(ctx, env, s, "", postgresScriptHeader+
		"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = "+mustString(database)+" AND pid <> pg_backend_pid();\n"+
		"DROP DATABASE IF EXISTS "+pgIdent(database)+";\n"); err != nil {
		return err
	}
	if _, err := runSQL(ctx, env, s, "", postgresCreateDatabase(database)); err != nil {
		return err
	}
	_, err := runSQL(ctx, env, s, database, postgresScriptHeader+postgresSetupDatabase(database))
	return err
}

// LoadDump loads an SQL file into a database: one of the server's dumps, a
// file in an account's directory, or one of an archive being imported.
var LoadDump = agent.Register(agent.Def[LoadInput, agent.Result]{
	Name:    "databases.LoadDump",
	Summary: "Load an SQL file into a database",
	Description: "Copies an SQL file, plain or gzip-compressed, from where it is to a place of root's alone, never following a link on " +
		"the way, and loads it into a database, emptying the database first when asked. The engine's client runs as a user with no " +
		"privileges on the machine, signed in as the database's loader, which reaches that database alone, with the client's own commands turned off.",
	Effects: func(in LoadInput) []system.Effect {
		_, file, _ := in.From.resolve(in.Server, in.Database)
		return []system.Effect{{Type: system.EffectStorage, Action: "load", Target: "database " + in.Database, Detail: file, Destructive: in.Replace}}
	},
	Run: func(ctx context.Context, env *agent.Env, in LoadInput) (agent.Result, error) {
		s := in.Server
		root, file, _ := in.From.resolve(s, in.Database)
		effect := system.Effect{Type: system.EffectStorage, Action: "load", Target: "database " + in.Database, Detail: file, Destructive: in.Replace}
		info, err := env.System.Files.Beneath(root).Stat(ctx, file)
		if err != nil {
			return agent.Result{}, ErrBadPath.Wrap(err, "path", file, "reason", err.Error())
		}
		if !info.Mode.IsRegular() {
			return agent.Result{}, ErrBadPath.New("path", file, "reason", "it isn't a regular file")
		}
		if in.From.Place == placeDir && info.Owner != "root" {
			// Archives and backups are unpacked and dumped by the agent, as
			// root; anything else there is someone's own file.
			return agent.Result{}, ErrBadPath.New("path", file, "reason", "it isn't a file of an archive or a backup")
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if up, err := reachable(ctx, env, s); err != nil || !up {
			if err == nil {
				err = ErrNotRunning.New("server", s.Name)
			}
			return agent.Result{}, err
		}
		limit := int64(maxSQLBytes)
		if in.MaxBytes > 0 {
			limit = min(in.MaxBytes, limit)
		}
		if limit, err = roomToStage(ctx, env, s, limit); err != nil {
			return agent.Result{}, err
		}
		src, err := openSQL(ctx, env, root, file)
		if err != nil {
			return agent.Result{}, err
		}
		staged, _, err := stageLoad(ctx, env, s, src, limit)
		src.Close()
		if err != nil {
			return agent.Result{}, fmt.Errorf("reading %s: %w", path.Base(file), err)
		}
		defer env.System.Files.Remove(context.WithoutCancel(ctx), staged)
		// The database is emptied only once the file has been read whole.
		if in.Replace {
			if err := emptyDatabase(ctx, env, s, in.Database, in.Charset, in.Collation); err != nil {
				return agent.Result{}, err
			}
		}
		return agent.Changed(effect), loadStaged(ctx, env, s, in.Database, staged)
	},
})

// CopyInput copies one database into another.
type CopyInput struct {
	From         ServerRef `json:"from" doc:"The source database's server"`
	FromDatabase string    `json:"fromDatabase" doc:"The source database"`
	To           ServerRef `json:"to" doc:"The copy's server"`
	ToDatabase   string    `json:"toDatabase" doc:"The copy"`
	// Replace empties the copy first, as pushing a staging site's database
	// to production does; Charset and Collation are what the copy is made
	// again with then, on MySQL-family servers.
	Replace   bool   `json:"replace,omitempty" doc:"Whether the copy is emptied first, once the source's dump has been read whole"`
	Charset   string `json:"charset,omitempty" doc:"The copy's default character set when it is emptied, on MySQL-family servers"`
	Collation string `json:"collation,omitempty" doc:"The copy's default collation when it is emptied, on MySQL-family servers"`
}

// Validate implements agent.Input.
func (in CopyInput) Validate() error {
	if err := (DatabaseInput{Server: in.From, Database: in.FromDatabase}).Validate(); err != nil {
		return err
	}
	if err := (DatabaseInput{Server: in.To, Database: in.ToDatabase}).Validate(); err != nil {
		return err
	}
	if in.From.engine().Family != in.To.engine().Family {
		return fmt.Errorf("%s databases can't be copied to %s", in.From.engine().Title, in.To.engine().Title)
	}
	if in.From.Name == in.To.Name && in.FromDatabase == in.ToDatabase {
		return fmt.Errorf("a database can't be copied onto itself")
	}
	return (DatabaseInput{Server: in.To, Database: in.ToDatabase, Charset: in.Charset, Collation: in.Collation}).Validate()
}

// copyEffect is what a copy changes: a copy that replaces what the target
// holds empties it first, which previews say as they do for a load.
func copyEffect(in CopyInput) system.Effect {
	return system.Effect{Type: system.EffectStorage, Action: "copy", Target: "database " + in.ToDatabase, Detail: "from " + in.FromDatabase, Destructive: in.Replace}
}

// CopyDatabase copies a database's tables and data into another, which may
// be on another server of the same family, such as a clone for staging.
var CopyDatabase = agent.Register(agent.Def[CopyInput, agent.Result]{
	Name:        "databases.CopyDatabase",
	Summary:     "Copy a database into another",
	Description: "Dumps a database and loads the dump into another one, which may be on another server of the same family, as a clone for staging is made.",
	Effects: func(in CopyInput) []system.Effect {
		return []system.Effect{copyEffect(in)}
	},
	Run: func(ctx context.Context, env *agent.Env, in CopyInput) (agent.Result, error) {
		effect := copyEffect(in)
		// What the copy's engine lacks stops it in its preview, rather than
		// partway through loading.
		c, err := copyCompatibility(ctx, env, in)
		if err != nil {
			return agent.Result{}, err
		}
		if c.Blocked() {
			return agent.Result{}, ErrCloneBlocked.New("source", in.FromDatabase, "target", c.To, "problems", c.Summary(true))
		}
		if env.Check {
			return agent.Changed(effect), nil
		}
		for _, s := range []ServerRef{in.From, in.To} {
			if up, err := reachable(ctx, env, s); err != nil || !up {
				if err == nil {
					err = ErrNotRunning.New("server", s.Name)
				}
				return agent.Result{}, err
			}
		}
		staged, err := dumpTo(ctx, env, in.From, in.FromDatabase)
		if err != nil {
			return agent.Result{}, err
		}
		defer env.System.Files.Remove(context.WithoutCancel(ctx), staged)
		var empty func() error
		if in.Replace {
			empty = func() error { return emptyDatabase(ctx, env, in.To, in.ToDatabase, in.Charset, in.Collation) }
		}
		return agent.Changed(effect), loadFile(ctx, env, in.To, in.ToDatabase, staged, empty)
	},
})

// copyCompatibility checks what a database uses against the engine and
// version it is copied to, as a switch of its server would be checked. A
// copy to the same engine and version needs no check, and one whose source
// doesn't answer is left to fail as it runs.
func copyCompatibility(ctx context.Context, env *agent.Env, in CopyInput) (Compatibility, error) {
	from, to := in.From, in.To
	if from.Engine == to.Engine && from.Version == to.Version {
		return Compatibility{}, nil
	}
	if up, err := reachable(ctx, env, from); err != nil || !up {
		return Compatibility{}, nil
	}
	facts, err := inspectDatabase(ctx, env, from, in.FromDatabase)
	if err != nil {
		return Compatibility{}, err
	}
	return compatibility(from.Engine, from.Version, to.Engine, to.Version, facts, ""), nil
}

// inspectDatabase reports what one database uses that not every engine
// or version has.
func inspectDatabase(ctx context.Context, env *agent.Env, s ServerRef, database string) (ServerFacts, error) {
	script, in := mysqlInspectDatabase(database), ""
	if !s.engine().mysqlFamily() {
		script, in = postgresInspect, database
	}
	out, err := runSQL(ctx, env, s, in, script)
	if err != nil {
		return ServerFacts{}, err
	}
	return parseFacts(out)
}

// InspectDatabase reports what a database uses that decides whether it can
// be copied to another engine or version.
var InspectDatabase = agent.Register(agent.Def[DatabaseInput, ServerFacts]{
	Name:        "databases.InspectDatabase",
	Summary:     "Inspect what a database uses",
	Description: "Counts a database's tables by storage engine, the column types, table types and collations they use, and its PostgreSQL extensions, for checking a copy of it onto another engine or version.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in DatabaseInput) (ServerFacts, error) {
		return inspectDatabase(ctx, env, in.Server, in.Database)
	},
})

// OptimizeDatabase rebuilds a database's tables and refreshes its
// statistics.
var OptimizeDatabase = agent.Register(agent.Def[DatabaseInput, agent.Result]{
	Name:        "databases.OptimizeDatabase",
	Summary:     "Optimize a database",
	Description: "Rebuilds a MySQL-family database's tables to give back unused space, or vacuums a PostgreSQL database, and refreshes the statistics query plans are made from.",
	Effects: func(in DatabaseInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "optimize", Target: "database " + in.Database}}
	},
	Run: func(ctx context.Context, env *agent.Env, in DatabaseInput) (agent.Result, error) {
		s := in.Server
		effect := system.Effect{Type: system.EffectStorage, Action: "optimize", Target: "database " + in.Database}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if up, err := reachable(ctx, env, s); err != nil || !up {
			if err == nil {
				err = ErrNotRunning.New("server", s.Name)
			}
			return agent.Result{}, err
		}
		if s.Engine == enginePostgreSQL {
			_, err := runSQL(ctx, env, s, in.Database, "VACUUM (ANALYZE);\n")
			return agent.Changed(effect), err
		}
		out, err := runSQL(ctx, env, s, "", "SELECT TABLE_NAME FROM information_schema.TABLES WHERE TABLE_SCHEMA = "+mustString(in.Database)+" AND TABLE_TYPE = 'BASE TABLE';\n")
		if err != nil {
			return agent.Result{}, err
		}
		var tables []string
		for _, t := range strings.Split(out, "\n") {
			if t = strings.TrimSpace(t); t != "" && !strings.ContainsRune(t, '`') {
				tables = append(tables, "`"+in.Database+"`.`"+t+"`")
			}
		}
		for chunk := range slices.Chunk(tables, 50) {
			if _, err := runSQL(ctx, env, s, "", "OPTIMIZE NO_WRITE_TO_BINLOG TABLE "+strings.Join(chunk, ", ")+";\n"); err != nil {
				return agent.Result{}, err
			}
		}
		return agent.Changed(effect), nil
	},
})

// SchemaInput asks for some of a database's tables.
type SchemaInput struct {
	Server   ServerRef `json:"server" doc:"The server"`
	Database string    `json:"database" doc:"The database"`
	Tables   []string  `json:"tables" doc:"The tables to describe"`
}

var tableNamePattern = lazyregexp.New(`^[A-Za-z0-9_$]{1,64}$`)

// Validate implements agent.Input.
func (in SchemaInput) Validate() error {
	if err := (DatabaseInput{Server: in.Server, Database: in.Database}).Validate(); err != nil {
		return err
	}
	if len(in.Tables) == 0 || len(in.Tables) > 32 {
		return fmt.Errorf("describe from 1 to 32 tables, not %d", len(in.Tables))
	}
	for _, t := range in.Tables {
		if !tableNamePattern.MatchString(t) {
			return fmt.Errorf("table name %q", t)
		}
	}
	return nil
}

// Schema describes tables: their columns, indexes and rough size.
type Schema struct {
	Tables []TableSchema `json:"tables" doc:"The tables found"`
}

// TableSchema is one table.
type TableSchema struct {
	Name    string     `json:"name" doc:"The table"`
	Columns []string   `json:"columns" doc:"Its columns, in order"`
	Indexes [][]string `json:"indexes,omitempty" doc:"Its indexes, each as the columns it covers in order"`
	Rows    int64      `json:"rows,omitempty" doc:"About how many rows it holds"`
}

// InspectSchema describes tables of a database, for index suggestions.
var InspectSchema = agent.Register(agent.Def[SchemaInput, Schema]{
	Name:        "databases.InspectSchema",
	Summary:     "Describe a database's tables",
	Description: "Lists the columns and indexes of some of a database's tables and about how many rows they hold, from which slow queries get index suggestions.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *agent.Env, in SchemaInput) (Schema, error) {
		s := in.Server
		names := make([]string, len(in.Tables))
		for i, t := range in.Tables {
			names[i] = mustString(t)
		}
		list := strings.Join(names, ", ")
		var query string
		db := ""
		if s.engine().mysqlFamily() {
			where := " WHERE TABLE_SCHEMA = " + mustString(in.Database) + " AND TABLE_NAME IN (" + list + ")"
			query = "SELECT 'table', TABLE_NAME, COALESCE(TABLE_ROWS, 0) FROM information_schema.TABLES" + where + ";\n" +
				"SELECT 'column', TABLE_NAME, COLUMN_NAME FROM information_schema.COLUMNS" + where + " ORDER BY TABLE_NAME, ORDINAL_POSITION;\n" +
				"SELECT 'index', TABLE_NAME, INDEX_NAME, COLUMN_NAME FROM information_schema.STATISTICS" + where + " ORDER BY TABLE_NAME, INDEX_NAME, SEQ_IN_INDEX;\n"
			if s.Engine != engineMariaDB {
				query = mysqlSizesNow + query
			}
		} else {
			db = in.Database
			query = "SELECT 'table', c.relname, c.reltuples::bigint FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'public' AND c.relkind = 'r' AND c.relname IN (" + list + ");\n" +
				"SELECT 'column', table_name, column_name FROM information_schema.columns WHERE table_schema = 'public' AND table_name IN (" + list + ") ORDER BY table_name, ordinal_position;\n" +
				"SELECT 'index', t.relname, i.relname, a.attname FROM pg_index x JOIN pg_class t ON t.oid = x.indrelid JOIN pg_class i ON i.oid = x.indexrelid " +
				"JOIN pg_namespace n ON n.oid = t.relnamespace CROSS JOIN LATERAL unnest(x.indkey) WITH ORDINALITY k(attnum, ord) JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = k.attnum " +
				"WHERE n.nspname = 'public' AND t.relname IN (" + list + ") ORDER BY t.relname, i.relname, k.ord;\n"
		}
		out, err := runSQL(ctx, env, s, db, query)
		if err != nil {
			return Schema{}, err
		}
		return parseSchema(out), nil
	},
})

// parseSchema reads what InspectSchema's queries printed.
func parseSchema(out string) Schema {
	tables := map[string]*TableSchema{}
	var order []string
	get := func(name string) *TableSchema {
		t, ok := tables[name]
		if !ok {
			t = &TableSchema{Name: name, Columns: []string{}}
			tables[name] = t
			order = append(order, name)
		}
		return t
	}
	indexes := map[string]map[string][]string{}
	var indexOrder []string
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(line, "\t")
		switch {
		case f[0] == "table" && len(f) == 3:
			n, _ := strconv.ParseInt(f[2], 10, 64)
			get(f[1]).Rows = n
		case f[0] == "column" && len(f) == 3:
			t := get(f[1])
			t.Columns = append(t.Columns, f[2])
		case f[0] == "index" && len(f) == 4:
			if indexes[f[1]] == nil {
				indexes[f[1]] = map[string][]string{}
			}
			key := f[1] + "\x00" + f[2]
			if _, ok := indexes[f[1]][f[2]]; !ok {
				indexOrder = append(indexOrder, key)
			}
			indexes[f[1]][f[2]] = append(indexes[f[1]][f[2]], f[3])
		}
	}
	for _, key := range indexOrder {
		table, index, _ := strings.Cut(key, "\x00")
		t := get(table)
		t.Indexes = append(t.Indexes, indexes[table][index])
	}
	schema := Schema{Tables: []TableSchema{}}
	for _, name := range order {
		schema.Tables = append(schema.Tables, *tables[name])
	}
	return schema
}
