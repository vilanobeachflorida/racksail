package databases

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// The simulated server runs the engines' programs as a small engine of its
// own: it keeps each server's databases, tables, users, grants and roles in
// a file in the server's data directory, and answers exactly the
// statements Racksail sends, so every operation works against it as it
// would against the real engines. A simulated server has no network: the
// vendors' keys it downloads are its own.

func init() {
	for _, e := range engines {
		for _, v := range e.Versions {
			bin := binariesOf(e.ID, v.Version)
			switch {
			case e.mysqlFamily():
				sim.RegisterProgram(bin.Client, simMySQLClient)
				sim.RegisterProgram(bin.Dump, simMySQLDump)
				sim.RegisterProgram(bin.Init, simMySQLInit)
			case e.ID == enginePostgreSQL:
				sim.RegisterProgram(bin.Client, simPsql)
				sim.RegisterProgram(bin.Dump, simPgDump)
				sim.RegisterProgram(bin.Init, simInitdb)
				sim.RegisterProgram(bin.BaseBackup, simBaseBackup)
				for _, p := range v.Packages {
					sim.RegisterPackage(p, sim.PackageInfo{
						Version: v.Version + ".2-1.pgdg13+1", Origin: "apt.postgresql.org", DownloadBytes: 18 << 20, InstalledBytes: 60 << 20,
						Depends: []string{"postgresql-common"},
					})
				}
			}
		}
	}
	sim.RegisterPackage("postgresql-common", sim.PackageInfo{Version: "283.pgdg13+1", Origin: "apt.postgresql.org", DownloadBytes: 200 << 10, InstalledBytes: 800 << 10, Units: []string{"postgresql.service"}})
	sim.RegisterPackage("adminer", sim.PackageInfo{Version: "5.3.0-1", DownloadBytes: 300 << 10, InstalledBytes: 1 << 20})
	for _, p := range []string{"php8.4-cli", "php8.4-mysql", "php8.4-pgsql"} {
		sim.RegisterPackage(p, sim.PackageInfo{Version: "8.4.11-1", DownloadBytes: 1 << 20, InstalledBytes: 4 << 20})
	}
	for _, k := range vendorKeys {
		sim.RegisterDownload(k.URL, simVendor.armored)
	}
}

// simVendor is the key the simulated vendors publish, made afresh for each
// process, with its fingerprint: a simulated server takes this key alone
// in place of the vendors' own, which nothing but their vendors can sign
// with.
var simVendor = newSimVendor()

type simVendorKey struct {
	armored     []byte
	fingerprint string
}

func newSimVendor() simVendorKey {
	e, err := openpgp.NewEntity("Simulated vendor", "", "vendor@racksail.com", &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA})
	if err != nil {
		return simVendorKey{}
	}
	var b bytes.Buffer
	w, err := armor.Encode(&b, openpgp.PublicKeyType, nil)
	if err != nil {
		return simVendorKey{}
	}
	if err := e.Serialize(w); err != nil {
		return simVendorKey{}
	}
	if err := w.Close(); err != nil {
		return simVendorKey{}
	}
	fp, err := fingerprintOf(b.Bytes())
	if err != nil {
		return simVendorKey{}
	}
	return simVendorKey{armored: b.Bytes(), fingerprint: fp}
}

// simState is a simulated server's contents.
type simState struct {
	Engine    string                 `json:"engine"`
	Version   string                 `json:"version"`
	Databases map[string]*simDB      `json:"databases"`
	Users     map[string]*simUser    `json:"users"`
	Grants    map[string]simPrivs    `json:"grants"`
	Roles     map[string]*simRole    `json:"roles"`
	Members   map[string][]string    `json:"members"`
	Start     map[string]string      `json:"start"`
	Running   []simQuery             `json:"running,omitempty"`
	Stats     []SlowEntry            `json:"statements,omitempty"`
	Extension bool                   `json:"extension,omitempty"`
	Owners    map[string]string      `json:"owners,omitempty"`
	Extras    map[string]interface{} `json:"extras,omitempty"`

	// Seq counts the writes the server took, which its log positions
	// stand for; Applied, those of the server it follows a replica applied.
	Seq      int64 `json:"seq,omitempty"`
	Applied  int64 `json:"applied,omitempty"`
	ReadOnly bool  `json:"readOnly,omitempty"`
	// Source is the server a MariaDB replica follows, and Following
	// whether it does.
	Source    *simSource `json:"source,omitempty"`
	Following bool       `json:"following,omitempty"`
	// Reached says whether a replica reached its server when it last
	// tried, and Unreached why it didn't.
	Reached   bool   `json:"reached,omitempty"`
	Unreached string `json:"unreached,omitempty"`
	// Slots are a PostgreSQL server's replication slots, with the write
	// each was made at.
	Slots map[string]int64 `json:"slots,omitempty"`
}

type simDB struct {
	Charset   string               `json:"charset"`
	Collation string               `json:"collation"`
	Tables    map[string]*simTable `json:"tables"`
	// Told is the size MySQL and Percona Server answered last, which they
	// answer again until they're told to look.
	Told *int64 `json:"told,omitempty"`
}

type simTable struct {
	Columns []string   `json:"columns"`
	Indexes [][]string `json:"indexes,omitempty"`
	Rows    int64      `json:"rows"`
	Bytes   int64      `json:"bytes"`
	Engine  string     `json:"engine,omitempty"`
	Types   []string   `json:"types,omitempty"`
}

type simUser struct {
	Password       string `json:"password"`
	MaxConnections int    `json:"maxConnections"`
	MaxStatement   int    `json:"maxStatement"`
	SSL            bool   `json:"ssl,omitempty"`
	Timeout        string `json:"timeout,omitempty"`
}

type simPrivs map[string][]string

type simRole struct {
	Login       bool `json:"login"`
	Replication bool `json:"replication,omitempty"`
}

type simQuery struct {
	ID      int64  `json:"id"`
	User    string `json:"user"`
	Seconds int    `json:"seconds"`
}

// simLocks keeps one server's state from being changed by two programs at
// once, by machine and data directory: a replica on another machine has
// its server's.
var simLocks sync.Map

type simLockKey struct {
	m   *sim.Machine
	dir string
}

func simLock(m *sim.Machine, dir string) *sync.Mutex {
	l, _ := simLocks.LoadOrStore(simLockKey{m, dir}, &sync.Mutex{})
	return l.(*sync.Mutex)
}

func simStateFile(dataDir string) string { return dataDir + "/racksail-sim.json" }

func loadState(ctx context.Context, m *sim.Machine, dataDir string) (*simState, error) {
	data, err := m.Backend().Files.ReadFile(ctx, simStateFile(dataDir), 0)
	if err != nil {
		return nil, err
	}
	var st simState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, err
	}
	for _, mp := range []any{&st.Databases, &st.Users, &st.Grants, &st.Roles, &st.Members, &st.Start, &st.Owners} {
		switch p := mp.(type) {
		case *map[string]*simDB:
			if *p == nil {
				*p = map[string]*simDB{}
			}
		case *map[string]*simUser:
			if *p == nil {
				*p = map[string]*simUser{}
			}
		case *map[string]simPrivs:
			if *p == nil {
				*p = map[string]simPrivs{}
			}
		case *map[string]*simRole:
			if *p == nil {
				*p = map[string]*simRole{}
			}
		case *map[string][]string:
			if *p == nil {
				*p = map[string][]string{}
			}
		case *map[string]string:
			if *p == nil {
				*p = map[string]string{}
			}
		}
	}
	for _, db := range st.Databases {
		if db.Tables == nil {
			db.Tables = map[string]*simTable{}
		}
	}
	return &st, nil
}

func saveState(ctx context.Context, m *sim.Machine, dataDir string, st *simState) error {
	data, err := json.MarshalIndent(st, "", " ")
	if err != nil {
		return err
	}
	return m.Backend().Files.WriteFile(ctx, simStateFile(dataDir), data, 0o600, system.Owner{})
}

func newState(engineID, version string) *simState {
	return &simState{
		Engine: engineID, Version: version, Databases: map[string]*simDB{}, Users: map[string]*simUser{},
		Grants: map[string]simPrivs{}, Roles: map[string]*simRole{}, Members: map[string][]string{},
		Start: map[string]string{}, Owners: map[string]string{},
	}
}

func fail(code int, format string, args ...any) (system.Output, error) {
	return system.Output{ExitCode: code, Stderr: []byte(fmt.Sprintf(format, args...) + "\n")}, nil
}

// option returns the value of a --name=value argument.
func option(args []string, name string) string {
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, "--"+name+"="); ok {
			return v
		}
	}
	return ""
}

var (
	simSocketServer = lazyregexp.New(`^/run/racksail-db/([a-z][a-z0-9-]{1,19})(?:/mysqld\.sock)?$`)
	simDatadir      = lazyregexp.New(`(?m)^datadir = (.+)$`)
)

// simServer finds the server a client connects to, and whether it runs.
func simServer(ctx context.Context, m *sim.Machine, socket string) (string, bool, error) {
	match := simSocketServer.FindStringSubmatch(socket)
	if match == nil {
		return "", false, fmt.Errorf("no server listens on %s", socket)
	}
	st, err := m.Backend().Units.Status(ctx, "racksail-db-"+match[1]+".service")
	if err != nil {
		return "", false, err
	}
	return match[1], st.Active(), nil
}

func dataDirOf(name string) string { return dataRoot + "/" + name + "/data" }

// simMySQLInit makes a data directory as mariadb-install-db and mysqld
// --initialize do: their options come from the option file their first
// argument names, unless it is --no-defaults, then from their command
// line. They run as the user they are started as, or, started as root, as
// the user --user names, and as that user they write the data directory
// and mysqld reads its --init-file.
func simMySQLInit(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	var defaults []byte
	if len(cmd.Args) == 0 || cmd.Args[0] != "--no-defaults" {
		if len(cmd.Args) == 0 || !strings.HasPrefix(cmd.Args[0], "--defaults-file=") {
			return fail(1, "an option file of the server's own is read, which the simulated server has none of")
		}
		cnf := strings.TrimPrefix(cmd.Args[0], "--defaults-file=")
		data, err := m.Backend().Files.ReadFile(ctx, cnf, 0)
		if err != nil {
			return fail(1, "Could not open required defaults file: %s", cnf)
		}
		defaults = data
	}
	dir := option(cmd.Args, "datadir")
	if match := simDatadir.FindSubmatch(defaults); dir == "" && match != nil {
		dir = string(match[1])
	}
	if dir == "" {
		return fail(1, "no data directory")
	}
	user := cmd.User
	if user == "" || user == "root" {
		user = option(cmd.Args, "user")
	}
	if err := simWritableDir(ctx, m, user, dir); err != nil {
		return fail(1, "[ERROR] Can't create/write to the data directory %s: %v", dir, err)
	}
	engineID, version := simEngineOf(cmd.Path)
	if engineID == engineMariaDB {
		// A directory with the user table is taken for a whole one.
		if _, err := m.Backend().Files.Stat(ctx, dir+"/mysql/user.frm"); err == nil {
			return system.Output{Stdout: []byte("mysql.user table already exists!\n")}, nil
		}
	} else if entries, err := m.Backend().Files.ReadDir(ctx, dir); err != nil {
		return system.Output{}, err
	} else if len(entries) > 0 {
		return fail(1, "[ERROR] [MY-010457] [Server] --initialize specified but the data directory has files in it. Aborting.")
	}
	st := newState(engineID, version)
	root := &simUser{}
	st.Users["root@localhost"] = root
	if engineID == engineMariaDB {
		if option(cmd.Args, "auth-root-authentication-method") == "socket" {
			root.Password = simBySocket
		}
		return system.Output{}, saveState(ctx, m, dir, st)
	}
	if init := option(cmd.Args, "init-file"); init != "" {
		script, err := simReadAs(ctx, m, user, init)
		if err != nil {
			return fail(1, "[ERROR] [MY-010455] [Server] Failed to open the bootstrap file %s", init)
		}
		for _, stmt := range statements(string(script)) {
			if strings.HasPrefix(stmt, "ALTER USER") && strings.Contains(stmt, "IDENTIFIED WITH auth_socket") {
				// mysqld loads no plugin while it initializes, whatever
				// its options say.
				return fail(1, "[ERROR] [MY-000061] [Server] 1524  Plugin 'auth_socket' is not loaded.")
			}
			if !simRootBySocket.MatchString(stmt) {
				return fail(1, "[ERROR] [MY-000061] [Server] 1064  the simulated engine doesn't know %q", stmt)
			}
			root.Password = simBySocket
		}
	}
	return system.Output{}, saveState(ctx, m, dir, st)
}

// simBySocket stands for the password of a user who signs in by who runs
// the client.
const simBySocket = "socket"

// rootBySocket reports whether root signs in by who runs the client.
func (st *simState) rootBySocket() bool {
	root := st.Users["root@localhost"]
	return root != nil && root.Password == simBySocket
}

// simRootBySocket is how the user table is told that root does.
var simRootBySocket = lazyregexp.New(`^UPDATE mysql\.user SET plugin = 'auth_socket', authentication_string = '' WHERE User = 'root' AND Host = 'localhost'$`)

// simReadAs reads a file as a user would, or as root when none is named.
func simReadAs(ctx context.Context, m *sim.Machine, user, path string) ([]byte, error) {
	files := m.Backend().Files
	if user == "" || user == "root" {
		return files.ReadFile(ctx, path, 0)
	}
	u, err := m.Backend().Users.LookupUser(ctx, user)
	if err != nil {
		return nil, err
	}
	view, err := system.ReadingAs(files.Beneath("/"), u.UID, u.GID)
	if err != nil {
		return nil, err
	}
	return view.ReadFile(ctx, path, 0)
}

// simWritableDir says why a user couldn't write in a directory, as a
// program run as them would find: it isn't there, isn't a directory or
// isn't theirs to write in. Root writes anywhere.
func simWritableDir(ctx context.Context, m *sim.Machine, user, dir string) error {
	if user == "" || user == "root" {
		return nil
	}
	u, err := m.Backend().Users.LookupUser(ctx, user)
	if err != nil {
		return err
	}
	info, err := m.Backend().Files.Stat(ctx, dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.UID != u.UID || info.Perm()&0o200 == 0 {
		return fmt.Errorf("%s isn't a directory %s may write in", dir, user)
	}
	return nil
}

func simInitdb(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	dir := option(cmd.Args, "pgdata")
	if dir == "" || cmd.User == "" || cmd.User == "root" {
		return fail(1, "initdb: cannot be run as root")
	}
	if err := simWritableDir(ctx, m, cmd.User, dir); err != nil {
		return fail(1, "initdb: error: could not access directory %q: %v", dir, err)
	}
	if entries, err := m.Backend().Files.ReadDir(ctx, dir); err != nil {
		return system.Output{}, err
	} else if len(entries) > 0 {
		return fail(1, "initdb: error: directory %q exists but is not empty", dir)
	}
	_, version := simEngineOf(cmd.Path)
	st := newState(enginePostgreSQL, version)
	st.Roles[option(cmd.Args, "username")] = &simRole{Login: true}
	return system.Output{}, saveState(ctx, m, dir, st)
}

// simEngineOf tells which engine and version a program is of, by its path.
func simEngineOf(program string) (string, string) {
	for _, e := range engines {
		for _, v := range e.Versions {
			b := binariesOf(e.ID, v.Version)
			if slices.Contains([]string{b.Client, b.Dump, b.Init, b.Server, b.BaseBackup}, program) {
				return e.ID, v.Version
			}
		}
	}
	return "", ""
}

// simSession is a client's connection to a simulated server.
type simSession struct {
	m        *sim.Machine
	dir      string
	st       *simState
	database string
	out      strings.Builder
	// pg is whether the server is PostgreSQL, and standby whether it runs
	// as a replica; promote has it take over once the session ends.
	pg, standby, promote bool
	// columns and raw are how the MySQL client prints results: with the
	// columns' names, and values as they are.
	columns, raw bool
	// looks is whether MySQL was told to look at its tables for their size.
	looks bool
	// conf is a MySQL-family server's my.cnf, and repeats whether the client
	// repeats a statement that fails before the error.
	conf    string
	repeats bool
	// before is what the server held as the session began.
	before []byte
}

func openSession(ctx context.Context, m *sim.Machine, socket, database string, pg bool) (*simSession, *sync.Mutex, *system.Output, error) {
	name, up, err := simServer(ctx, m, socket)
	if err != nil {
		return nil, nil, nil, err
	}
	if !up {
		msg := fmt.Sprintf("ERROR 2002 (HY000): Can't connect to local server through socket '%s' (2)", socket)
		if pg {
			msg = fmt.Sprintf("psql: error: connection to server on socket \"%s/.s.PGSQL\" failed: No such file or directory", socket)
		}
		return nil, nil, &system.Output{ExitCode: 2, Stderr: []byte(msg + "\n")}, nil
	}
	dir := dataDirOf(name)
	lock := simLock(m, dir)
	lock.Lock()
	st, err := loadState(ctx, m, dir)
	if err != nil {
		lock.Unlock()
		return nil, nil, nil, err
	}
	standby := false
	if pg {
		if standby, err = simStandby(ctx, m, dir); err != nil {
			lock.Unlock()
			return nil, nil, nil, err
		}
	}
	// A replica catches up as it is used, which a real one does all along.
	if err := simFollow(ctx, m, name, dir, st, pg, standby); err != nil {
		lock.Unlock()
		return nil, nil, nil, err
	}
	if database != "" && database != "postgres" {
		if _, ok := st.Databases[database]; !ok {
			lock.Unlock()
			msg := fmt.Sprintf("ERROR 1049 (42000): Unknown database '%s'", database)
			if pg {
				msg = fmt.Sprintf("psql: error: FATAL:  database \"%s\" does not exist", database)
			}
			return nil, nil, &system.Output{ExitCode: 1, Stderr: []byte(msg + "\n")}, nil
		}
	}
	return &simSession{m: m, dir: dir, st: st, database: database, pg: pg, standby: standby, before: st.content()}, lock, nil, nil
}

func (s *simSession) row(fields ...any) {
	parts := make([]string, len(fields))
	for i, f := range fields {
		parts[i] = fmt.Sprint(f)
	}
	s.out.WriteString(strings.Join(parts, "\t") + "\n")
}

// statements splits a script into statements: one per line, as Racksail
// writes them.
func statements(script string) []string {
	var out []string
	for _, line := range strings.Split(script, "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "--") {
			out = append(out, strings.TrimSuffix(line, ";"))
		}
	}
	return out
}

var (
	reQuoted    = lazyregexp.New(`'((?:[^']|'')*)'`)
	reBacktick  = lazyregexp.New("`([^`]*)`")
	reDouble    = lazyregexp.New(`"([^"]*)"`)
	reAccount   = lazyregexp.New(`'((?:[^']|'')*)'@'((?:[^']|'')*)'`)
	reLimits    = lazyregexp.New(`MAX_USER_CONNECTIONS (\d+)(?: MAX_STATEMENT_TIME (\d+))?`)
	reGrant     = lazyregexp.New("^GRANT (.+) ON `([^`]*)`\\.\\* TO (.+)$")
	reRevoke    = lazyregexp.New("^REVOKE ALL PRIVILEGES ON `([^`]*)`\\.\\* FROM (.+)$")
	reCharset   = lazyregexp.New(`CHARACTER SET ([a-z0-9_]+)(?: COLLATE ([a-z0-9_]+))?`)
	reCreateTbl = lazyregexp.New("^CREATE TABLE (?:IF NOT EXISTS )?[`\"]?([A-Za-z0-9_$]+)[`\"]? \\((.*)\\)")
	reRows      = lazyregexp.New("^-- rows [`\"]?([A-Za-z0-9_$]+)[`\"]? (\\d+) bytes (\\d+)")
	reInsert    = lazyregexp.New("^INSERT INTO [`\"]?([A-Za-z0-9_$]+)[`\"]?")
)

func unquote(s string) string { return strings.ReplaceAll(s, "''", "'") }

func simMySQLClient(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	s, lock, early, err := openSession(ctx, m, option(cmd.Args, "socket"), option(cmd.Args, "database"), false)
	if early != nil || err != nil {
		if early != nil {
			return *early, nil
		}
		return system.Output{}, err
	}
	defer lock.Unlock()
	if s.refusesPlain(cmd.Args) {
		return fail(1, simNoTLS)
	}
	s.columns, s.raw = !slices.Contains(cmd.Args, "--skip-column-names"), slices.Contains(cmd.Args, "--raw")
	s.repeats = s.st.Engine == engineMariaDB && !slices.Contains(cmd.Args, "--skip-print-query-on-error")
	conf, err := m.Backend().Files.ReadFile(ctx, configRoot+"/"+path.Base(path.Dir(s.dir))+"/my.cnf", 0)
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return system.Output{}, err
	}
	s.conf = string(conf)
	script := string(cmd.Stdin)
	user := option(cmd.Args, "user")
	if user == "root" {
		// root signs in by who runs the client, as the socket tells, unless
		// nobody told the server to ask.
		if cmd.User != "" && cmd.User != "root" && s.st.rootBySocket() {
			return fail(1, "ERROR 1698 (28000): Access denied for user 'root'@'localhost'")
		}
	} else if u := s.st.Users[user+"@localhost"]; u == nil || u.Password != envOf(cmd, "MYSQL_PWD") {
		return fail(1, "ERROR 1045 (28000): Access denied for user '%s'@'localhost' (using password: YES)", user)
	} else if len(s.st.Grants[user+"@localhost"][s.database]) == 0 {
		return fail(1, "ERROR 1044 (42000): Access denied for user '%s'@'localhost' to database '%s'", user, s.database)
	}
	if option(cmd.Args, "execute") != "" {
		return fail(1, "unexpected --execute")
	}
	if slices.Contains(cmd.Args, "--binary-mode") {
		// In binary mode the client hands everything but delimiters to the
		// server, which takes the client's commands for bad SQL.
		for _, line := range strings.Split(script, "\n") {
			line = strings.TrimSpace(line)
			upper := strings.ToUpper(line)
			word, _, _ := strings.Cut(upper, " ")
			switch {
			case strings.HasPrefix(line, "\\"), slices.Contains([]string{"SYSTEM", "SOURCE", "TEE", "CONNECT", "PAGER"}, word):
				return s.refuse(line, "ERROR 1064 (42000): You have an error in your SQL syntax near '%s'", line)
			case user != "root" && slices.ContainsFunc([]string{"GRANT ", "REVOKE ", "SET PASSWORD", "CREATE USER", "ALTER USER", "DROP USER", "RENAME USER"},
				func(p string) bool { return strings.HasPrefix(upper, p) }):
				// A loader has privileges on its database alone.
				return s.refuse(line, "ERROR 1227 (42000): Access denied; you need (at least one of) the CREATE USER privilege(s) for this operation")
			case user != "root" && simLogged.MatchString(upper) && s.logsWrites() && !strings.Contains(s.conf, "\nlog_bin_trust_function_creators = ON\n"):
				return s.refuse(line, "ERROR 1419 (HY000): You do not have the SUPER privilege and binary logging is enabled "+
					"(you *might* want to use the less safe log_bin_trust_function_creators variable)")
			}
		}
		if seq, content, ok := parseFullDump(script); ok {
			// A dump of every database with its position, as a replica's
			// seed loads, stays out of the replica's own count of writes.
			if user != "root" {
				return fail(1, "ERROR 1227 (42000): Access denied; you need (at least one of) the SUPER privilege(s) for this operation")
			}
			if err := s.st.setContent(content); err != nil {
				return fail(1, "ERROR 1064 (42000): %v", err)
			}
			s.st.Seq, s.st.Applied, s.before = seq, seq, s.st.content()
			return system.Output{}, s.save(ctx)
		}
		if err := s.load(script); err != nil {
			return fail(1, "ERROR 1064 (42000): %v", err)
		}
		return system.Output{}, s.save(ctx)
	}
	for _, stmt := range statements(script) {
		if err := s.mysql(stmt); err != nil {
			return s.refuse(stmt, "ERROR 1064 (42000): %v", err)
		}
	}
	if err := s.save(ctx); err != nil {
		return system.Output{}, err
	}
	return system.Output{Stdout: []byte(s.out.String())}, nil
}

// refuse is a MySQL-family client's end at a statement its server refused.
func (s *simSession) refuse(stmt, format string, args ...any) (system.Output, error) {
	msg := fmt.Sprintf(format, args...)
	if s.repeats {
		const line = "--------------\n"
		msg = line + stmt + "\n" + line + "\n" + msg
	}
	return fail(1, "%s", msg)
}

// simLogged are the statements a server with a binary log takes from no one
// but its superuser, unless told to.
var simLogged = lazyregexp.New(`^(?:/\*!\d+ )?CREATE\b.*\b(?:TRIGGER|FUNCTION)\b`)

// logsWrites reports whether a MySQL-family server keeps a binary log:
// MariaDB does when told to, and the others unless told not to.
func (s *simSession) logsWrites() bool {
	if s.st.Engine == engineMariaDB {
		return strings.Contains(s.conf, "\nlog_bin = ")
	}
	return !strings.Contains(s.conf, "\nskip_log_bin = ON\n")
}

// simNoTLS is what MariaDB's clients say of a server that offers no TLS,
// which they insist on unless told otherwise.
const simNoTLS = "ERROR 2026 (HY000): TLS/SSL error: SSL is required, but the server does not support it"

// refusesPlain reports whether a client of the server's gives up because the
// server offers no TLS: MariaDB's does, and servers before version 11.4
// have no certificate they weren't given.
func (s *simSession) refusesPlain(args []string) bool {
	return s.st.Engine == engineMariaDB && s.st.Version == "10.11" && !slices.Contains(args, "--skip-ssl")
}

// mysqlColumns are mysql.db's privilege columns, in order.
func mysqlColumnsOf(privs []string) []string {
	out := make([]string, len(mysqlPrivileges))
	for i, p := range mysqlPrivileges {
		out[i] = "N"
		if slices.Contains(privs, p.Name) {
			out[i] = "Y"
		}
	}
	return out
}

func (s *simSession) mysql(stmt string) error {
	if ok, err := s.mysqlReplica(stmt); ok {
		return err
	}
	st := s.st
	switch {
	case stmt == strings.TrimSuffix(mysqlSizesNow, ";\n"):
		if st.Engine == engineMariaDB {
			return errors.New("unknown system variable 'information_schema_stats_expiry'")
		}
		s.looks = true
	case strings.HasPrefix(stmt, "SET "), stmt == "FLUSH PRIVILEGES", stmt == "FLUSH SLOW LOGS", strings.HasPrefix(stmt, "OPTIMIZE "):
	case stmt == "SELECT 1":
		s.row(1)
	case strings.HasPrefix(stmt, "SELECT DEFAULT_CHARACTER_SET_NAME"):
		name := unquote(reQuoted.FindStringSubmatch(stmt)[1])
		if db, ok := st.Databases[name]; ok {
			s.row(db.Charset, db.Collation)
		}
	case strings.HasPrefix(stmt, "SELECT count(*) FROM information_schema.SCHEMATA"):
		_, ok := st.Databases[unquote(reQuoted.FindStringSubmatch(stmt)[1])]
		s.row(map[bool]int{true: 1, false: 0}[ok])
	case strings.HasPrefix(stmt, "CREATE DATABASE IF NOT EXISTS"), strings.HasPrefix(stmt, "ALTER DATABASE"):
		name := reBacktick.FindStringSubmatch(stmt)[1]
		cs := reCharset.FindStringSubmatch(stmt)
		db, ok := st.Databases[name]
		if !ok {
			if strings.HasPrefix(stmt, "ALTER") {
				return fmt.Errorf("unknown database %s", name)
			}
			db = &simDB{Tables: map[string]*simTable{}}
			st.Databases[name] = db
		}
		db.Charset, db.Collation = cs[1], cs[2]
		if db.Collation == "" {
			db.Collation = cs[1] + "_general_ci"
		}
	case strings.HasPrefix(stmt, "DROP DATABASE IF EXISTS"):
		delete(st.Databases, reBacktick.FindStringSubmatch(stmt)[1])
	case strings.HasPrefix(stmt, "DELETE FROM mysql.db WHERE Db IN"):
		for _, q := range reQuoted.FindAllStringSubmatch(stmt, -1) {
			for _, privs := range st.Grants {
				delete(privs, strings.ReplaceAll(unquote(q[1]), `\_`, "_"))
			}
		}
	case strings.HasPrefix(stmt, "SELECT 'user', Host"):
		user := unquote(reQuoted.FindAllStringSubmatch(stmt, -1)[1][1])
		for _, key := range sortedKeys(st.Users) {
			u, host, _ := strings.Cut(key, "@")
			if u == user {
				ssl := ""
				if st.Users[key].SSL {
					ssl = "ANY"
				}
				s.row("user", host, st.Users[key].MaxConnections, st.Users[key].MaxStatement, ssl)
			}
		}
	case strings.HasPrefix(stmt, "SELECT 'db', Host, Db"):
		user := unquote(reQuoted.FindAllStringSubmatch(stmt, -1)[1][1])
		for _, key := range sortedKeys(st.Grants) {
			u, host, _ := strings.Cut(key, "@")
			if u != user {
				continue
			}
			for _, db := range sortedKeys(st.Grants[key]) {
				fields := append([]any{"db", host, strings.ReplaceAll(db, "_", `\_`)}, anySlice(mysqlColumnsOf(st.Grants[key][db]))...)
				s.row(fields...)
			}
		}
	case stmt == "SELECT plugin FROM mysql.user WHERE User = 'root' AND Host = 'localhost'":
		if st.rootBySocket() {
			s.row("auth_socket")
		} else {
			s.row("caching_sha2_password")
		}
	case stmt == "ALTER USER 'root'@'localhost' IDENTIFIED WITH auth_socket":
		if !strings.Contains(s.conf, "\nplugin_load_add = auth_socket.so\n") {
			return errors.New("plugin 'auth_socket' is not loaded")
		}
		st.Users["root@localhost"] = &simUser{Password: simBySocket}
	case strings.HasPrefix(stmt, "CREATE USER"), strings.HasPrefix(stmt, "ALTER USER"):
		acct := reAccount.FindStringSubmatch(stmt)
		key := unquote(acct[1]) + "@" + unquote(acct[2])
		u, ok := st.Users[key]
		if !ok {
			if strings.HasPrefix(stmt, "ALTER") {
				return fmt.Errorf("unknown user %s", key)
			}
			u = &simUser{}
			st.Users[key] = u
		} else if strings.HasPrefix(stmt, "CREATE") {
			return fmt.Errorf("user %s exists", key)
		}
		if strings.Contains(stmt, " IDENTIFIED ") {
			all := reQuoted.FindAllStringSubmatch(stmt, -1)
			u.Password = unquote(all[2][1])
		}
		switch {
		case strings.Contains(stmt, " REQUIRE SSL"):
			u.SSL = true
		case strings.Contains(stmt, " REQUIRE NONE"):
			u.SSL = false
		}
		if lim := reLimits.FindStringSubmatch(stmt); lim != nil {
			u.MaxConnections, _ = strconv.Atoi(lim[1])
			if lim[2] != "" {
				u.MaxStatement, _ = strconv.Atoi(lim[2])
			}
		}
	case strings.HasPrefix(stmt, "DROP USER"):
		acct := reAccount.FindStringSubmatch(stmt)
		key := unquote(acct[1]) + "@" + unquote(acct[2])
		if _, ok := st.Users[key]; !ok && !strings.Contains(stmt, "IF EXISTS") {
			return fmt.Errorf("unknown user %s", key)
		}
		delete(st.Users, key)
		delete(st.Grants, key)
	case reRevoke.MatchString(stmt):
		m := reRevoke.FindStringSubmatch(stmt)
		acct := reAccount.FindStringSubmatch(m[2])
		key := unquote(acct[1]) + "@" + unquote(acct[2])
		delete(st.Grants[key], strings.ReplaceAll(m[1], `\_`, "_"))
	case reGrant.MatchString(stmt):
		m := reGrant.FindStringSubmatch(stmt)
		acct := reAccount.FindStringSubmatch(m[3])
		key := unquote(acct[1]) + "@" + unquote(acct[2])
		if _, ok := st.Users[key]; !ok {
			return fmt.Errorf("unknown user %s", key)
		}
		if st.Grants[key] == nil {
			st.Grants[key] = simPrivs{}
		}
		st.Grants[key][strings.ReplaceAll(m[2], `\_`, "_")] = strings.Split(m[1], ", ")
	case strings.HasPrefix(stmt, "SELECT 'db', s.SCHEMA_NAME"):
		for _, name := range sortedKeys(st.Databases) {
			db := st.Databases[name]
			size, tables := db.size()
			if st.Engine != engineMariaDB {
				if db.Told == nil || s.looks {
					db.Told = &size
				}
				size = *db.Told
			}
			s.row("db", name, size, tables)
		}
	case stmt == "SHOW GLOBAL STATUS LIKE 'Threads_connected'":
		s.row("Threads_connected", len(st.Running)+1)
	case strings.HasPrefix(stmt, "SELECT SCHEMA_NAME FROM information_schema.SCHEMATA"):
		for _, name := range sortedKeys(st.Databases) {
			s.row(name)
		}
	case strings.HasPrefix(stmt, "SELECT TABLE_NAME FROM information_schema.TABLES"):
		db := st.Databases[unquote(reQuoted.FindStringSubmatch(stmt)[1])]
		if db != nil {
			for _, t := range sortedKeys(db.Tables) {
				s.row(t)
			}
		}
	case strings.HasPrefix(stmt, "SELECT 'databases', COUNT(*)"):
		s.row("databases", len(st.Databases))
	case strings.HasPrefix(stmt, "SELECT 'engine'"):
		counts := map[string]int{}
		for _, db := range st.Databases {
			for _, t := range db.Tables {
				counts[or(t.Engine, "InnoDB")]++
			}
		}
		for _, e := range sortedKeys(counts) {
			s.row("engine", e, counts[e])
		}
	case strings.HasPrefix(stmt, "SELECT 'feature', CONCAT('column_type:'"):
		counts := map[string]int{}
		for _, db := range st.Databases {
			for _, t := range db.Tables {
				for _, typ := range t.Types {
					counts["column_type:"+typ]++
				}
			}
		}
		for _, f := range sortedKeys(counts) {
			s.row("feature", f, counts[f])
		}
	case strings.HasPrefix(stmt, "SELECT 'feature'"):
	case strings.HasPrefix(stmt, "SELECT ID, USER, TIME FROM information_schema.PROCESSLIST"):
		for _, q := range st.Running {
			s.row(q.ID, q.User, q.Seconds)
		}
	case strings.HasPrefix(stmt, "KILL QUERY "):
		id, _ := strconv.ParseInt(strings.TrimPrefix(stmt, "KILL QUERY "), 10, 64)
		st.Running = slices.DeleteFunc(st.Running, func(q simQuery) bool { return q.ID == id })
	case strings.HasPrefix(stmt, "SELECT 'table', TABLE_NAME"), strings.HasPrefix(stmt, "SELECT 'column', TABLE_NAME"), strings.HasPrefix(stmt, "SELECT 'index', TABLE_NAME"):
		s.schemaRows(reQuoted.FindStringSubmatch(stmt)[1], unquote(reSchema.FindStringSubmatch(stmt)[1]), stmt)
	default:
		return fmt.Errorf("the simulated engine doesn't know %q", stmt)
	}
	return nil
}

var reSchema = lazyregexp.New(`TABLE_SCHEMA = '((?:[^']|'')*)'`)

// schemaRows answers the queries that describe tables: kind is table,
// column or index, and the tables are those the query's IN list names.
func (s *simSession) schemaRows(kind, database, stmt string) {
	db := s.st.Databases[database]
	if db == nil {
		return
	}
	var wanted []string
	if i := strings.LastIndex(stmt, " IN ("); i >= 0 {
		for _, q := range reQuoted.FindAllStringSubmatch(stmt[i:], -1) {
			wanted = append(wanted, unquote(q[1]))
		}
	}
	for _, name := range wanted {
		t, ok := db.Tables[name]
		if !ok {
			continue
		}
		switch kind {
		case "table":
			s.row("table", name, t.Rows)
		case "column":
			for _, c := range t.Columns {
				s.row("column", name, c)
			}
		default:
			for i, ix := range t.Indexes {
				for _, c := range ix {
					s.row("index", name, "idx"+strconv.Itoa(i), c)
				}
			}
		}
	}
}

func (db *simDB) size() (int64, int) {
	var size int64
	for _, t := range db.Tables {
		size += t.Bytes
	}
	return size, len(db.Tables)
}

// load runs a dump or an SQL file into the session's database.
func (s *simSession) load(sql string) error {
	db := s.st.Databases[s.database]
	if db == nil {
		return fmt.Errorf("no database selected")
	}
	sc := bufio.NewScanner(strings.NewReader(sql))
	sc.Buffer(make([]byte, 64<<10), 64<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case reCreateTbl.MatchString(line):
			m := reCreateTbl.FindStringSubmatch(line)
			t := &simTable{}
			for _, part := range strings.Split(m[2], ", ") {
				part = strings.TrimSpace(part)
				switch {
				case strings.HasPrefix(part, "PRIMARY KEY"), strings.HasPrefix(part, "KEY "), strings.HasPrefix(part, "INDEX "), strings.HasPrefix(part, "UNIQUE"):
					var cols []string
					open := strings.LastIndex(part, "(")
					for _, c := range strings.Split(strings.Trim(part[open+1:], ")"), ",") {
						cols = append(cols, strings.Trim(strings.TrimSpace(c), "`\""))
					}
					t.Indexes = append(t.Indexes, cols)
				default:
					f := strings.Fields(part)
					if len(f) > 0 {
						t.Columns = append(t.Columns, strings.Trim(f[0], "`\""))
					}
					if len(f) > 1 {
						t.Types = append(t.Types, strings.ToLower(strings.TrimRight(f[1], ",")))
					}
				}
			}
			if strings.Contains(line, "ENGINE=Aria") {
				t.Engine = "Aria"
			}
			db.Tables[m[1]] = t
		case reRows.MatchString(line):
			m := reRows.FindStringSubmatch(line)
			if t := db.Tables[m[1]]; t != nil {
				t.Rows, _ = strconv.ParseInt(m[2], 10, 64)
				t.Bytes, _ = strconv.ParseInt(m[3], 10, 64)
			}
		case reInsert.MatchString(line):
			m := reInsert.FindStringSubmatch(line)
			if t := db.Tables[m[1]]; t != nil {
				rows := int64(strings.Count(line, "),(") + 1)
				t.Rows += rows
				t.Bytes += int64(len(line))
			}
		case strings.HasPrefix(line, "DROP TABLE"):
			if m := regexp.MustCompile("[`\"]([A-Za-z0-9_$]+)[`\"]").FindStringSubmatch(line); m != nil {
				delete(db.Tables, m[1])
			}
		}
	}
	return sc.Err()
}

// dump writes a database as the simulated dump tools do.
func (st *simState) dump(name string, pg bool) []byte {
	var b strings.Builder
	q := func(s string) string { return "`" + s + "`" }
	if pg {
		q = func(s string) string { return `"` + s + `"` }
	}
	fmt.Fprintf(&b, "-- Racksail's simulated dump of %s (%s %s)\n", name, st.Engine, st.Version)
	db := st.Databases[name]
	for _, t := range sortedKeys(db.Tables) {
		tab := db.Tables[t]
		var parts []string
		for i, c := range tab.Columns {
			typ := "text"
			if i < len(tab.Types) {
				typ = tab.Types[i]
			}
			parts = append(parts, q(c)+" "+typ)
		}
		for _, ix := range tab.Indexes {
			cols := make([]string, len(ix))
			for i, c := range ix {
				cols[i] = q(c)
			}
			parts = append(parts, "KEY ("+strings.Join(cols, ",")+")")
		}
		engine := ""
		if tab.Engine != "" && !pg {
			engine = " ENGINE=" + tab.Engine
		}
		fmt.Fprintf(&b, "CREATE TABLE %s (%s)%s;\n", q(t), strings.Join(parts, ", "), engine)
		fmt.Fprintf(&b, "-- rows %s %d bytes %d\n", q(t), tab.Rows, tab.Bytes)
	}
	return []byte(b.String())
}

func simMySQLDump(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	if host := option(cmd.Args, "host"); host != "" {
		return simRemoteDump(ctx, m, cmd, host)
	}
	s, lock, early, err := openSession(ctx, m, option(cmd.Args, "socket"), "", false)
	if early != nil || err != nil {
		if early != nil {
			return *early, nil
		}
		return system.Output{}, err
	}
	defer lock.Unlock()
	if s.refusesPlain(cmd.Args) {
		return fail(2, simNoTLS)
	}
	name := cmd.Args[len(cmd.Args)-1]
	if _, ok := s.st.Databases[name]; !ok {
		return fail(2, "mysqldump: Got error: 1049: \"Unknown database '%s'\" when selecting the database", name)
	}
	return system.Output{}, m.Backend().Files.WriteFile(ctx, option(cmd.Args, "result-file"), s.st.dump(name, false), 0o600, system.Owner{})
}

func simPgDump(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	name := cmd.Args[len(cmd.Args)-1]
	s, lock, early, err := openSession(ctx, m, option(cmd.Args, "host"), name, true)
	if early != nil || err != nil {
		if early != nil {
			return *early, nil
		}
		return system.Output{}, err
	}
	defer lock.Unlock()
	return system.Output{}, m.Backend().Files.WriteFile(ctx, option(cmd.Args, "file"), s.st.dump(name, true), 0o600, system.Owner{})
}

func simPsql(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	database := option(cmd.Args, "dbname")
	s, lock, early, err := openSession(ctx, m, option(cmd.Args, "host"), database, true)
	if early != nil || err != nil {
		if early != nil {
			return *early, nil
		}
		return system.Output{}, err
	}
	defer lock.Unlock()
	user := option(cmd.Args, "username")
	if u := s.st.Users[user]; u != nil {
		if u.Password != envOf(cmd, "PGPASSWORD") {
			return fail(2, "psql: error: FATAL:  password authentication failed for user \"%s\"", user)
		}
		if database != "" && database != "postgres" && !slices.Contains(s.st.Members[user], postgresRole(database, roleOwner)) &&
			!slices.Contains(s.st.Members[user], postgresRole(database, roleWrite)) && !slices.Contains(s.st.Members[user], postgresRole(database, roleRead)) &&
			!slices.Contains(s.st.Members[user], postgresRole(database, roleLocked)) {
			return fail(2, "psql: error: FATAL:  permission denied for database \"%s\"", database)
		}
	} else if cmd.User != "" && cmd.User != "root" && !strings.HasPrefix(cmd.User, "racksail-db-") {
		// The superuser signs in by who runs the client.
		return fail(2, "psql: error: FATAL:  Peer authentication failed for user \"%s\"", user)
	}
	if option(cmd.Args, "file") != "" {
		return fail(1, "unexpected --file")
	}
	if key, ok := strings.CutPrefix(string(cmd.Stdin), "\\restrict "); ok {
		key, rest, _ := strings.Cut(key, "\n")
		if err := simRestricted(rest, key); err != nil {
			return fail(3, "psql:<stdin>: error: %v", err)
		}
		if err := s.load(rest); err != nil {
			return fail(3, "psql:<stdin>: ERROR:  %v", err)
		}
		if s.changed() && s.readOnly() {
			return fail(3, "psql:<stdin>: ERROR:  cannot execute COPY FROM in a read-only transaction")
		}
		return system.Output{}, s.save(ctx)
	}
	for _, stmt := range statements(string(cmd.Stdin)) {
		if err := s.postgres(stmt); err != nil {
			return fail(3, "psql:<stdin>: ERROR:  %v", err)
		}
	}
	if s.changed() && s.readOnly() {
		// What changed is rolled back with the transaction that refused it.
		return fail(3, "psql:<stdin>: ERROR:  cannot execute this statement in a read-only transaction")
	}
	if s.promote {
		if err := m.Backend().Files.Remove(ctx, s.dir+"/standby.signal"); err != nil {
			return system.Output{}, err
		}
	}
	if err := s.save(ctx); err != nil {
		return system.Output{}, err
	}
	return system.Output{Stdout: []byte(s.out.String())}, nil
}

// envOf returns a variable a program was started with.
func envOf(cmd system.Command, name string) string {
	for _, e := range cmd.Env {
		if v, ok := strings.CutPrefix(e, name+"="); ok {
			return v
		}
	}
	return ""
}

// simRestricted refuses what psql refuses in restricted mode: every
// command but \unrestrict with the key, outside the rows of a COPY.
func simRestricted(sql, key string) error {
	inCopy := false
	for _, line := range strings.Split(sql, "\n") {
		switch {
		case inCopy:
			inCopy = line != `\.`
		case copyFromStdin.MatchString(line):
			inCopy = true
		case line == `\unrestrict `+key:
			return nil
		case strings.HasPrefix(strings.TrimSpace(line), `\`):
			return fmt.Errorf("backslash commands are restricted; only \\unrestrict is allowed")
		}
	}
	return nil
}

var (
	reRoleName   = lazyregexp.New(`rolname = '((?:[^']|'')*)'`)
	reCreateRole = lazyregexp.New(`CREATE ROLE "([^"]+)" (NOLOGIN|LOGIN PASSWORD '((?:[^']|'')*)' CONNECTION LIMIT (-?\d+))`)
	reRoleIn     = lazyregexp.New(`^ALTER ROLE "([^"]+)" IN DATABASE "([^"]+)" (?:SET role = '([^']+)'|RESET role)$`)
	reRoleConn   = lazyregexp.New(`^ALTER ROLE "([^"]+)" CONNECTION LIMIT (-?\d+)$`)
	reRolePass   = lazyregexp.New(`^ALTER ROLE "([^"]+)" PASSWORD '((?:[^']|'')*)'$`)
	reRoleTime   = lazyregexp.New(`^ALTER ROLE "([^"]+)" (?:SET statement_timeout = '([^']+)'|RESET statement_timeout)$`)
	reGrantRole  = lazyregexp.New(`^GRANT "([^"]+)" TO "([^"]+)"$`)
	reRevokeRole = lazyregexp.New(`^REVOKE "([^"]+)" FROM "([^"]+)"$`)
)

func (s *simSession) postgres(stmt string) error {
	if ok, err := s.postgresReplica(stmt); ok {
		return err
	}
	st := s.st
	switch {
	case strings.HasPrefix(stmt, "SET "), strings.HasPrefix(stmt, "SELECT pg_terminate_backend"), strings.HasPrefix(stmt, "VACUUM"),
		strings.HasPrefix(stmt, "REVOKE ALL ON DATABASE"), strings.HasPrefix(stmt, "GRANT CONNECT"), strings.HasPrefix(stmt, "REVOKE CREATE ON SCHEMA"),
		strings.HasPrefix(stmt, "GRANT USAGE ON SCHEMA"), strings.HasPrefix(stmt, "GRANT SELECT"), strings.HasPrefix(stmt, "GRANT USAGE, SELECT"),
		strings.HasPrefix(stmt, "ALTER DEFAULT PRIVILEGES"):
	case stmt == "SELECT 1":
		s.row(1)
	case stmt == "SELECT pg_stat_statements_reset()":
		st.Stats = nil
		s.row("")
	case strings.HasPrefix(stmt, "SELECT count(*) FROM pg_extension"):
		s.row(map[bool]int{true: 1, false: 0}[st.Extension])
	case strings.HasPrefix(stmt, "CREATE EXTENSION IF NOT EXISTS pg_stat_statements"):
		st.Extension = true
	case strings.HasPrefix(stmt, "SELECT (SELECT count(*) FROM pg_database"):
		all := reQuoted.FindAllStringSubmatch(stmt, -1)
		_, exists := st.Databases[unquote(all[0][1])]
		roles := 0
		for _, q := range all[1:] {
			if _, ok := st.Roles[unquote(q[1])]; ok {
				roles++
			}
		}
		s.row(map[bool]int{true: 1, false: 0}[exists], roles)
	case strings.HasPrefix(stmt, "SELECT nspowner::regrole"):
		s.row(st.Owners[s.database])
	case strings.HasPrefix(stmt, "SELECT count(*) FROM pg_database WHERE datname"):
		_, ok := st.Databases[unquote(reQuoted.FindStringSubmatch(stmt)[1])]
		s.row(map[bool]int{true: 1, false: 0}[ok])
	case strings.HasPrefix(stmt, "SELECT count(*) FROM pg_roles WHERE rolname IN"):
		n := 0
		for _, q := range reQuoted.FindAllStringSubmatch(stmt, -1) {
			if _, ok := st.Roles[unquote(q[1])]; ok {
				n++
			}
		}
		s.row(n)
	case strings.HasPrefix(stmt, "SELECT count(*) FROM pg_roles WHERE rolname ="):
		_, ok := st.Roles[unquote(reRoleName.FindStringSubmatch(stmt)[1])]
		s.row(map[bool]int{true: 1, false: 0}[ok])
	case strings.HasPrefix(stmt, "DO $racksail$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles"):
		name := unquote(reRoleName.FindStringSubmatch(stmt)[1])
		if _, ok := st.Roles[name]; !ok {
			st.Roles[name] = &simRole{}
		}
	case strings.HasPrefix(stmt, "DO $racksail$ BEGIN IF EXISTS (SELECT 1 FROM pg_roles"):
	case strings.HasPrefix(stmt, "CREATE DATABASE"):
		names := reDouble.FindAllStringSubmatch(stmt, -1)
		if _, ok := st.Databases[names[0][1]]; ok {
			return fmt.Errorf("database %q already exists", names[0][1])
		}
		st.Databases[names[0][1]] = &simDB{Charset: "UTF8", Tables: map[string]*simTable{}}
	case strings.HasPrefix(stmt, "ALTER SCHEMA public OWNER TO"):
		st.Owners[s.database] = reDouble.FindStringSubmatch(stmt)[1]
	case strings.HasPrefix(stmt, "DROP DATABASE IF EXISTS"):
		name := reDouble.FindStringSubmatch(stmt)[1]
		delete(st.Databases, name)
		delete(st.Owners, name)
		for k := range st.Start {
			if strings.HasSuffix(k, "@"+name) {
				delete(st.Start, k)
			}
		}
	case strings.HasPrefix(stmt, "DROP ROLE IF EXISTS"):
		name := reDouble.FindStringSubmatch(stmt)[1]
		delete(st.Roles, name)
		delete(st.Users, name)
		delete(st.Members, name)
		for u, roles := range st.Members {
			st.Members[u] = slices.DeleteFunc(roles, func(r string) bool { return r == name })
		}
	case strings.HasPrefix(stmt, "SELECT 'role'"):
		name := unquote(reRoleName.FindStringSubmatch(stmt)[1])
		if u, ok := st.Users[name]; ok {
			s.row("role", u.MaxConnections, u.Timeout)
		}
	case strings.HasPrefix(stmt, "SELECT 'member'"):
		name := unquote(reRoleName.FindStringSubmatch(stmt)[1])
		for _, r := range st.Members[name] {
			s.row("member", r)
		}
	case strings.HasPrefix(stmt, "SELECT 'start'"):
		name := unquote(reRoleName.FindStringSubmatch(stmt)[1])
		for _, k := range sortedKeys(st.Start) {
			if u, db, _ := strings.Cut(k, "@"); u == name {
				s.row("start", db, st.Start[k])
			}
		}
	case reCreateRole.MatchString(stmt):
		m := reCreateRole.FindStringSubmatch(stmt)
		if _, ok := st.Roles[m[1]]; ok {
			return fmt.Errorf("role %q already exists", m[1])
		}
		st.Roles[m[1]] = &simRole{Login: m[2] != "NOLOGIN"}
		if m[2] != "NOLOGIN" {
			conns, _ := strconv.Atoi(m[4])
			st.Users[m[1]] = &simUser{Password: unquote(m[3]), MaxConnections: conns}
		}
	case reRolePass.MatchString(stmt):
		m := reRolePass.FindStringSubmatch(stmt)
		st.Users[m[1]].Password = unquote(m[2])
	case reRoleConn.MatchString(stmt):
		m := reRoleConn.FindStringSubmatch(stmt)
		st.Users[m[1]].MaxConnections, _ = strconv.Atoi(m[2])
	case reRoleTime.MatchString(stmt):
		m := reRoleTime.FindStringSubmatch(stmt)
		st.Users[m[1]].Timeout = m[2]
	case reGrantRole.MatchString(stmt):
		m := reGrantRole.FindStringSubmatch(stmt)
		if _, ok := st.Roles[m[1]]; !ok {
			return fmt.Errorf("role %q does not exist", m[1])
		}
		if !slices.Contains(st.Members[m[2]], m[1]) {
			st.Members[m[2]] = append(st.Members[m[2]], m[1])
			sort.Strings(st.Members[m[2]])
		}
	case reRevokeRole.MatchString(stmt):
		m := reRevokeRole.FindStringSubmatch(stmt)
		st.Members[m[2]] = slices.DeleteFunc(st.Members[m[2]], func(r string) bool { return r == m[1] })
	case reRoleIn.MatchString(stmt):
		m := reRoleIn.FindStringSubmatch(stmt)
		if m[3] == "" {
			delete(st.Start, m[1]+"@"+m[2])
		} else {
			st.Start[m[1]+"@"+m[2]] = m[3]
		}
	case strings.HasPrefix(stmt, "SELECT 'db', d.datname"):
		for _, name := range sortedKeys(st.Databases) {
			size, _ := st.Databases[name].size()
			s.row("db", name, size+8<<20, 0)
		}
	case strings.HasPrefix(stmt, "SELECT 'connections'"):
		s.row("connections", 1)
	case strings.HasPrefix(stmt, "SELECT datname FROM pg_database"):
		for _, name := range sortedKeys(st.Databases) {
			s.row(name)
		}
	case strings.HasPrefix(stmt, "SELECT 'databases', count(*)"):
		s.row("databases", len(st.Databases))
	case strings.HasPrefix(stmt, "SELECT 'extension'"):
	case strings.HasPrefix(stmt, "SELECT d.datname, r.rolname, s.calls"):
		for _, e := range st.Stats {
			s.row(e.Database, e.User, e.Count, e.QueryMS, e.MaxMS, e.RowsSent, e.RowsRead, e.Query)
		}
	case strings.HasPrefix(stmt, "SELECT 'table', c.relname"), strings.HasPrefix(stmt, "SELECT 'column', table_name"), strings.HasPrefix(stmt, "SELECT 'index', t.relname"):
		s.schemaRows(reQuoted.FindStringSubmatch(stmt)[1], s.database, stmt)
	default:
		return fmt.Errorf("the simulated engine doesn't know %q", stmt)
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func anySlice(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
