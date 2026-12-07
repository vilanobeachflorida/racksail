package databases

import (
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Names of databases and users are lowercase letters, digits and
// underscores starting with a letter, so they need no quoting on any engine
// and can't be confused with SQL. Statements still quote them. Database
// names leave room for the roles PostgreSQL databases get beside them.
var (
	databaseNamePattern = lazyregexp.New(`^[a-z][a-z0-9_]{0,47}$`)
	userNamePattern     = lazyregexp.New(`^[a-z][a-z0-9_]{0,31}$`)
	serverNamePattern   = lazyregexp.New(`^[a-z][a-z0-9-]{1,19}$`)
	charsetPattern      = lazyregexp.New(`^[a-z0-9_]{2,32}$`)
)

// Names engines keep for themselves, which no database or user may take.
var (
	reservedDatabases = []string{"mysql", "information_schema", "performance_schema", "sys", "postgres", "template0", "template1", "test"}
	reservedUsers     = []string{"root", "mysql", "mariadb", "postgres", "pg_monitor", "public", "admin", "mariadb_sys", "pg_signal_backend"}
)

// checkDatabaseName checks a database's name on its server.
func checkDatabaseName(name string) error {
	switch {
	case !databaseNamePattern.MatchString(name):
		return fmt.Errorf("use lowercase letters, digits and underscores, starting with a letter, at most 48 characters")
	case slices.Contains(reservedDatabases, name), strings.HasPrefix(name, "pg_"):
		return fmt.Errorf("%s is a name the database engines keep for themselves", name)
	case strings.Contains(name, "__"):
		return fmt.Errorf("two underscores in a row are kept for the roles PostgreSQL databases get")
	}
	return nil
}

// checkUserName checks a database user's name.
func checkUserName(name string) error {
	switch {
	case !userNamePattern.MatchString(name):
		return fmt.Errorf("use lowercase letters, digits and underscores, starting with a letter, at most 32 characters")
	case slices.Contains(reservedUsers, name), strings.HasPrefix(name, "pg_"), strings.HasPrefix(name, "racksail"):
		return fmt.Errorf("%s is a name the database engines or Racksail keep for themselves", name)
	case strings.Contains(name, "__"):
		return fmt.Errorf("two underscores in a row are kept for the roles PostgreSQL databases get")
	}
	return nil
}

// sqlString quotes a string as an SQL literal. Every script turns
// backslash escapes off first (NO_BACKSLASH_ESCAPES on MySQL-family
// engines, standard_conforming_strings on PostgreSQL), so doubling quotes
// is the whole escape. NUL bytes can't be sent to any engine.
func sqlString(s string) (string, error) {
	if strings.ContainsRune(s, 0) {
		return "", fmt.Errorf("a value holds a NUL byte")
	}
	return "'" + strings.ReplaceAll(s, "'", "''") + "'", nil
}

// mustString quotes a value already checked against a pattern without
// quotes or NUL bytes, such as a name.
func mustString(s string) string {
	q, err := sqlString(s)
	if err != nil {
		panic(err)
	}
	return q
}

// Access levels a user can have in a database.
const (
	accessAll       = "all"
	accessReadWrite = "readwrite"
	accessReadOnly  = "readonly"
)

// accessLevels lists them, widest first.
var accessLevels = []string{accessAll, accessReadWrite, accessReadOnly}

// MySQL-family privileges on a database, by the columns of mysql.db that
// keep them.
var mysqlPrivileges = []struct{ Name, Column string }{
	{"SELECT", "Select_priv"}, {"INSERT", "Insert_priv"}, {"UPDATE", "Update_priv"}, {"DELETE", "Delete_priv"},
	{"CREATE", "Create_priv"}, {"DROP", "Drop_priv"}, {"REFERENCES", "References_priv"}, {"INDEX", "Index_priv"},
	{"ALTER", "Alter_priv"}, {"CREATE TEMPORARY TABLES", "Create_tmp_table_priv"}, {"LOCK TABLES", "Lock_tables_priv"},
	{"CREATE VIEW", "Create_view_priv"}, {"SHOW VIEW", "Show_view_priv"}, {"CREATE ROUTINE", "Create_routine_priv"},
	{"ALTER ROUTINE", "Alter_routine_priv"}, {"EXECUTE", "Execute_priv"}, {"EVENT", "Event_priv"}, {"TRIGGER", "Trigger_priv"},
}

// mysqlAccess are the privileges of each access level.
var mysqlAccess = map[string][]string{
	accessReadWrite: {"SELECT", "INSERT", "UPDATE", "DELETE", "CREATE TEMPORARY TABLES", "LOCK TABLES", "EXECUTE", "SHOW VIEW"},
	accessReadOnly:  {"SELECT", "LOCK TABLES", "SHOW VIEW"},
}

// mysqlLocked are what users keep in a database whose writes are locked
// over its quota: enough to read it and to delete what takes the space.
var mysqlLocked = []string{"SELECT", "DELETE", "DROP", "LOCK TABLES", "SHOW VIEW", "EXECUTE"}

// mysqlPrivilegesFor returns the privileges of an access level, sorted as
// mysqlPrivileges lists them, narrowed to mysqlLocked when the database's
// writes are locked.
func mysqlPrivilegesFor(access string, locked bool) []string {
	var want []string
	for _, p := range mysqlPrivileges {
		if access == accessAll || slices.Contains(mysqlAccess[access], p.Name) {
			if !locked || slices.Contains(mysqlLocked, p.Name) {
				want = append(want, p.Name)
			}
		}
	}
	return want
}

// mysqlGrantDatabase writes a database's name for GRANT and REVOKE, where
// _ and % are wildcards unless escaped.
func mysqlGrantDatabase(name string) string {
	return "`" + strings.ReplaceAll(name, "_", `\_`) + "`"
}

// mysqlHosts are the hosts a MySQL-family user is created for: the local
// socket and loopback, and the remote addresses allowed.
func mysqlHosts(remote []string) ([]string, error) {
	hosts := []string{"localhost", "127.0.0.1", "::1"}
	for _, r := range remote {
		h, err := mysqlHost(r)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	return hosts, nil
}

// mysqlHost writes a remote address or network the way MySQL-family
// engines take hosts: an address, or an IPv4 network with its netmask.
func mysqlHost(remote string) (string, error) {
	if a, err := netip.ParseAddr(remote); err == nil {
		return a.Unmap().String(), nil
	}
	p, err := netip.ParsePrefix(remote)
	if err != nil {
		return "", fmt.Errorf("%q isn't an address or a network", remote)
	}
	p = p.Masked()
	if p.Addr().Is6() {
		if p.Bits() == 128 {
			return p.Addr().String(), nil
		}
		return "", fmt.Errorf("MySQL-family engines take IPv6 addresses one at a time, not the network %s", p)
	}
	if p.Bits() == 32 {
		return p.Addr().String(), nil
	}
	m := uint32(0)
	if p.Bits() > 0 {
		m = ^uint32(0) << (32 - p.Bits())
	}
	mask := netip.AddrFrom4([4]byte{byte(m >> 24), byte(m >> 16), byte(m >> 8), byte(m)})
	return p.Addr().String() + "/" + mask.String(), nil
}

// remotePrefixes turns remote addresses and networks into prefixes, for
// PostgreSQL's host rules and the firewall.
func remotePrefixes(remote []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, r := range remote {
		if a, err := netip.ParseAddr(r); err == nil {
			a = a.Unmap()
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		p, err := netip.ParsePrefix(r)
		if err != nil {
			return nil, fmt.Errorf("%q isn't an address or a network", r)
		}
		out = append(out, p.Masked())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return slices.Compact(out), nil
}

// mysqlScriptHeader starts every script sent to a MySQL-family engine:
// backslashes are plain characters, so quotes are the only escape.
const mysqlScriptHeader = "SET NAMES utf8mb4;\nSET SESSION sql_mode = CONCAT(@@SESSION.sql_mode, ',NO_BACKSLASH_ESCAPES');\n"

// postgresScriptHeader starts every script sent to PostgreSQL.
const postgresScriptHeader = "SET client_encoding = 'UTF8';\nSET standard_conforming_strings = on;\nSET client_min_messages = warning;\n"

// mysqlCharset returns a database's character set and collation clause.
func mysqlCharset(charset, collation string) string {
	if charset == "" {
		charset = "utf8mb4"
	}
	clause := "CHARACTER SET " + charset
	if collation != "" {
		clause += " COLLATE " + collation
	}
	return clause
}

// mysqlCreateDatabase creates a database if it isn't there and keeps its
// character set.
func mysqlCreateDatabase(name, charset, collation string) string {
	return "CREATE DATABASE IF NOT EXISTS `" + name + "` " + mysqlCharset(charset, collation) + ";\n" +
		"ALTER DATABASE `" + name + "` " + mysqlCharset(charset, collation) + ";\n"
}

// mysqlUserSpec is a user as a MySQL-family engine keeps it.
type mysqlUserSpec struct {
	Name  string
	Hosts []string
	// Password is the value to set, PasswordHash a hash in the engine's own
	// form, and SetPassword asks for it to be set on hosts that exist.
	Password     string
	PasswordHash string
	SetPassword  bool
	// MaxConnections and MaxStatementSeconds are zero for no limit;
	// statement time is only enforced by MariaDB, and watched for the
	// others.
	MaxConnections      int
	MaxStatementSeconds int
	// Grants are the access levels by database, and Locked the databases
	// whose writes are locked.
	Grants map[string]string
	Locked map[string]bool
}

// mysqlCurrentUser is what a MySQL-family engine has of a user.
type mysqlCurrentUser struct {
	// Hosts maps the hosts the user exists for to their limits.
	Hosts map[string]mysqlLimits
	// Privileges are the privileges on each database, by host.
	Privileges map[string]map[string][]string
}

type mysqlLimits struct {
	MaxConnections      int
	MaxStatementSeconds int
	// SSL says the host signs in over TLS alone.
	SSL bool
}

// mysqlRemoteHost reports whether a host is another machine's, whose
// clients sign in over TLS alone so their traffic never crosses the
// network as it is.
func mysqlRemoteHost(host string) bool {
	return host != "localhost" && host != "127.0.0.1" && host != "::1"
}

// mysqlRequire is how a host's clients must connect.
func mysqlRequire(host string) string {
	if mysqlRemoteHost(host) {
		return " REQUIRE SSL"
	}
	return " REQUIRE NONE"
}

// mysqlIdentified writes how a user signs in, for CREATE USER and ALTER
// USER.
func mysqlIdentified(engineID string, u mysqlUserSpec) (string, error) {
	if u.PasswordHash != "" {
		hash, err := sqlString(u.PasswordHash)
		if err != nil {
			return "", err
		}
		if engineID == engineMariaDB {
			return "IDENTIFIED BY PASSWORD " + hash, nil
		}
		return "IDENTIFIED WITH mysql_native_password AS " + hash, nil
	}
	pw, err := sqlString(u.Password)
	if err != nil {
		return "", err
	}
	return "IDENTIFIED BY " + pw, nil
}

// mysqlLimitClause writes a user's resource limits.
func mysqlLimitClause(engineID string, u mysqlUserSpec) string {
	clause := " WITH MAX_USER_CONNECTIONS " + strconv.Itoa(u.MaxConnections)
	if engineID == engineMariaDB {
		clause += " MAX_STATEMENT_TIME " + strconv.Itoa(u.MaxStatementSeconds)
	}
	return clause
}

// mysqlUserScript returns the statements that make a user what it should
// be, given what the engine has, and whether anything changes.
func mysqlUserScript(engineID string, want mysqlUserSpec, have mysqlCurrentUser) (string, bool, error) {
	var b strings.Builder
	identified := ""
	if want.Password != "" || want.PasswordHash != "" {
		var err error
		if identified, err = mysqlIdentified(engineID, want); err != nil {
			return "", false, err
		}
	}
	account := func(host string) string { return mustString(want.Name) + "@" + mustString(host) }
	for host := range have.Hosts {
		if !slices.Contains(want.Hosts, host) {
			b.WriteString("DROP USER " + account(host) + ";\n")
		}
	}
	for _, host := range want.Hosts {
		limits, exists := have.Hosts[host]
		switch {
		case !exists:
			if identified == "" {
				return "", false, fmt.Errorf("user %s needs its password to be created for %s", want.Name, host)
			}
			b.WriteString("CREATE USER " + account(host) + " " + identified + mysqlRequire(host) + mysqlLimitClause(engineID, want) + ";\n")
		case want.SetPassword && identified != "":
			b.WriteString("ALTER USER " + account(host) + " " + identified + mysqlRequire(host) + mysqlLimitClause(engineID, want) + ";\n")
		case limits.MaxConnections != want.MaxConnections || (engineID == engineMariaDB && limits.MaxStatementSeconds != want.MaxStatementSeconds) ||
			limits.SSL != mysqlRemoteHost(host):
			b.WriteString("ALTER USER " + account(host) + mysqlRequire(host) + mysqlLimitClause(engineID, want) + ";\n")
		}
		current := have.Privileges[host]
		var databases []string
		for db := range want.Grants {
			databases = append(databases, db)
		}
		for db := range current {
			if _, ok := want.Grants[db]; !ok {
				databases = append(databases, db)
			}
		}
		sort.Strings(databases)
		databases = slices.Compact(databases)
		for _, db := range databases {
			access, granted := want.Grants[db]
			var privs []string
			if granted {
				privs = mysqlPrivilegesFor(access, want.Locked[db])
			}
			if slices.Equal(privs, current[db]) && exists {
				continue
			}
			if len(current[db]) > 0 {
				b.WriteString("REVOKE ALL PRIVILEGES ON " + mysqlGrantDatabase(db) + ".* FROM " + account(host) + ";\n")
			}
			if len(privs) > 0 {
				b.WriteString("GRANT " + strings.Join(privs, ", ") + " ON " + mysqlGrantDatabase(db) + ".* TO " + account(host) + ";\n")
			}
		}
	}
	if b.Len() == 0 {
		return "", false, nil
	}
	return mysqlScriptHeader + b.String() + "FLUSH PRIVILEGES;\n", true, nil
}

// mysqlUserQuery reads what the engine has of a user: its hosts with their
// limits, then its privileges on databases.
func mysqlUserQuery(engineID, name string) string {
	statement := "IFNULL(max_statement_time, 0)"
	if engineID != engineMariaDB {
		statement = "0"
	}
	var cols []string
	for _, p := range mysqlPrivileges {
		cols = append(cols, p.Column)
	}
	return mysqlScriptHeader +
		"SELECT 'user', Host, max_user_connections, " + statement + ", ssl_type FROM mysql.user WHERE User = " + mustString(name) + ";\n" +
		"SELECT 'db', Host, Db, " + strings.Join(cols, ", ") + " FROM mysql.db WHERE User = " + mustString(name) + ";\n"
}

// parseMySQLUser reads what mysqlUserQuery printed.
func parseMySQLUser(out string) (mysqlCurrentUser, error) {
	have := mysqlCurrentUser{Hosts: map[string]mysqlLimits{}, Privileges: map[string]map[string][]string{}}
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		switch {
		case f[0] == "user" && len(f) == 5:
			conns, err1 := strconv.Atoi(f[2])
			secs, err2 := strconv.ParseFloat(f[3], 64)
			if err1 != nil || err2 != nil {
				return have, fmt.Errorf("the engine described a user as %q", line)
			}
			have.Hosts[f[1]] = mysqlLimits{MaxConnections: conns, MaxStatementSeconds: int(secs), SSL: f[4] != ""}
		case f[0] == "db" && len(f) == 3+len(mysqlPrivileges):
			db := strings.NewReplacer(`\_`, "_", `\%`, "%").Replace(f[2])
			var privs []string
			for i, p := range mysqlPrivileges {
				if f[3+i] == "Y" {
					privs = append(privs, p.Name)
				}
			}
			if have.Privileges[f[1]] == nil {
				have.Privileges[f[1]] = map[string][]string{}
			}
			have.Privileges[f[1]][db] = privs
		default:
			return have, fmt.Errorf("the engine answered %q", line)
		}
	}
	return have, nil
}

// postgresRole names a database's role of an access level: the owner, the
// writers, the readers, and what users keep while its writes are locked.
func postgresRole(database, role string) string { return database + "__" + role }

// Roles every PostgreSQL database gets beside it.
const (
	roleOwner  = "owner"
	roleWrite  = "write"
	roleRead   = "read"
	roleLocked = "locked"
	// roleLoad signs loads in, starting as the owner; see loaderName.
	roleLoad = "load"
)

var postgresRoles = []string{roleOwner, roleWrite, roleRead, roleLocked}

// postgresRoleFor returns the role a user of an access level gets in a
// database, and the locked role while its writes are locked.
func postgresRoleFor(database, access string, locked bool) string {
	switch {
	case locked:
		return postgresRole(database, roleLocked)
	case access == accessAll:
		return postgresRole(database, roleOwner)
	case access == accessReadWrite:
		return postgresRole(database, roleWrite)
	}
	return postgresRole(database, roleRead)
}

func pgIdent(name string) string { return `"` + name + `"` }

// postgresCreateRoles makes a database's roles, in the postgres database.
func postgresCreateRoles(database string) string {
	var b strings.Builder
	for _, r := range postgresRoles {
		role := postgresRole(database, r)
		fmt.Fprintf(&b, "DO $racksail$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = %s) THEN CREATE ROLE %s NOLOGIN; END IF; END $racksail$;\n",
			mustString(role), pgIdent(role))
	}
	return b.String()
}

// postgresCreateDatabase makes a database owned by its owner role; run
// outside a transaction, as CREATE DATABASE has to be.
func postgresCreateDatabase(database string) string {
	return "CREATE DATABASE " + pgIdent(database) + " OWNER " + pgIdent(postgresRole(database, roleOwner)) +
		" ENCODING 'UTF8' TEMPLATE template0;\n"
}

// postgresSetupDatabase gives a database's roles their privileges, run in
// the database itself.
func postgresSetupDatabase(database string) string {
	owner, write, read, locked := pgIdent(postgresRole(database, roleOwner)), pgIdent(postgresRole(database, roleWrite)),
		pgIdent(postgresRole(database, roleRead)), pgIdent(postgresRole(database, roleLocked))
	return "REVOKE ALL ON DATABASE " + pgIdent(database) + " FROM PUBLIC;\n" +
		"GRANT CONNECT, TEMPORARY ON DATABASE " + pgIdent(database) + " TO " + owner + ", " + write + ", " + read + ", " + locked + ";\n" +
		"ALTER SCHEMA public OWNER TO " + owner + ";\n" +
		"REVOKE CREATE ON SCHEMA public FROM PUBLIC;\n" +
		"GRANT USAGE ON SCHEMA public TO " + write + ", " + read + ", " + locked + ";\n" +
		"GRANT SELECT, INSERT, UPDATE, DELETE, TRUNCATE ON ALL TABLES IN SCHEMA public TO " + write + ";\n" +
		"GRANT SELECT ON ALL TABLES IN SCHEMA public TO " + read + ";\n" +
		"GRANT SELECT, DELETE, TRUNCATE ON ALL TABLES IN SCHEMA public TO " + locked + ";\n" +
		"GRANT USAGE, SELECT, UPDATE ON ALL SEQUENCES IN SCHEMA public TO " + write + ";\n" +
		"GRANT SELECT ON ALL SEQUENCES IN SCHEMA public TO " + read + ", " + locked + ";\n" +
		"ALTER DEFAULT PRIVILEGES FOR ROLE " + owner + " IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE, TRUNCATE ON TABLES TO " + write + ";\n" +
		"ALTER DEFAULT PRIVILEGES FOR ROLE " + owner + " IN SCHEMA public GRANT SELECT ON TABLES TO " + read + ";\n" +
		"ALTER DEFAULT PRIVILEGES FOR ROLE " + owner + " IN SCHEMA public GRANT SELECT, DELETE, TRUNCATE ON TABLES TO " + locked + ";\n" +
		"ALTER DEFAULT PRIVILEGES FOR ROLE " + owner + " IN SCHEMA public GRANT USAGE, SELECT, UPDATE ON SEQUENCES TO " + write + ";\n" +
		"ALTER DEFAULT PRIVILEGES FOR ROLE " + owner + " IN SCHEMA public GRANT SELECT ON SEQUENCES TO " + read + ", " + locked + ";\n"
}

// postgresDropDatabase removes a database and its roles, in the postgres
// database, ending the sessions that use it first.
func postgresDropDatabase(database string) string {
	var b strings.Builder
	b.WriteString("SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = " + mustString(database) + " AND pid <> pg_backend_pid();\n")
	b.WriteString("DROP DATABASE IF EXISTS " + pgIdent(database) + ";\n")
	for _, r := range postgresRoles {
		b.WriteString("DROP ROLE IF EXISTS " + pgIdent(postgresRole(database, r)) + ";\n")
	}
	// A load cut short can leave its loader behind.
	b.WriteString("DROP ROLE IF EXISTS " + pgIdent(postgresRole(database, roleLoad)) + ";\n")
	return b.String()
}

// postgresUserSpec is a user as PostgreSQL keeps it.
type postgresUserSpec struct {
	Name         string
	Password     string
	PasswordHash string
	SetPassword  bool
	// MaxConnections is -1 for no limit, and StatementSeconds zero.
	MaxConnections   int
	StatementSeconds int
	// Grants are the access levels by database, and Locked the databases
	// whose writes are locked.
	Grants map[string]string
	Locked map[string]bool
}

// postgresCurrentUser is what PostgreSQL has of a user.
type postgresCurrentUser struct {
	Exists         bool
	MaxConnections int
	// StatementTimeout is the role's own statement_timeout, as PostgreSQL
	// writes it, and Settings the role it starts as in each database.
	StatementTimeout string
	Roles            []string
	StartRoles       map[string]string
}

// postgresUserQuery reads what PostgreSQL has of a user.
func postgresUserQuery(name string) string {
	n := mustString(name)
	return "SELECT 'role', rolconnlimit, COALESCE((SELECT split_part(c, '=', 2) FROM unnest(rolconfig) c WHERE c LIKE 'statement_timeout=%'), '') FROM pg_roles WHERE rolname = " + n + ";\n" +
		"SELECT 'member', r.rolname FROM pg_auth_members m JOIN pg_roles r ON r.oid = m.roleid JOIN pg_roles u ON u.oid = m.member WHERE u.rolname = " + n + ";\n" +
		"SELECT 'start', d.datname, COALESCE((SELECT split_part(c, '=', 2) FROM unnest(s.setconfig) c WHERE c LIKE 'role=%'), '') FROM pg_db_role_setting s JOIN pg_database d ON d.oid = s.setdatabase JOIN pg_roles u ON u.oid = s.setrole WHERE u.rolname = " + n + ";\n"
}

// parsePostgresUser reads what postgresUserQuery printed.
func parsePostgresUser(out string) (postgresCurrentUser, error) {
	have := postgresCurrentUser{StartRoles: map[string]string{}}
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		switch {
		case f[0] == "role" && len(f) == 3:
			n, err := strconv.Atoi(f[1])
			if err != nil {
				return have, fmt.Errorf("PostgreSQL described a role as %q", line)
			}
			have.Exists, have.MaxConnections, have.StatementTimeout = true, n, f[2]
		case f[0] == "member" && len(f) == 2:
			have.Roles = append(have.Roles, f[1])
		case f[0] == "start" && len(f) == 3:
			if f[2] != "" {
				have.StartRoles[f[1]] = f[2]
			}
		default:
			return have, fmt.Errorf("PostgreSQL answered %q", line)
		}
	}
	sort.Strings(have.Roles)
	return have, nil
}

// postgresTimeout writes a statement timeout as PostgreSQL keeps it.
func postgresTimeout(seconds int) string {
	if seconds <= 0 {
		return ""
	}
	return strconv.Itoa(seconds) + "s"
}

// postgresUserScript returns the statements that make a user what it
// should be, given what PostgreSQL has, and whether anything changes. It
// runs in the postgres database.
func postgresUserScript(want postgresUserSpec, have postgresCurrentUser) (string, bool, error) {
	var b strings.Builder
	name := pgIdent(want.Name)
	password := ""
	if want.PasswordHash != "" {
		password = want.PasswordHash
	} else if want.Password != "" {
		password = want.Password
	}
	switch {
	case !have.Exists:
		if password == "" {
			return "", false, fmt.Errorf("user %s needs its password to be created", want.Name)
		}
		pw, err := sqlString(password)
		if err != nil {
			return "", false, err
		}
		b.WriteString("CREATE ROLE " + name + " LOGIN PASSWORD " + pw + " CONNECTION LIMIT " + strconv.Itoa(want.MaxConnections) + ";\n")
	case want.SetPassword && password != "":
		pw, err := sqlString(password)
		if err != nil {
			return "", false, err
		}
		b.WriteString("ALTER ROLE " + name + " PASSWORD " + pw + ";\n")
	}
	if have.Exists && have.MaxConnections != want.MaxConnections {
		b.WriteString("ALTER ROLE " + name + " CONNECTION LIMIT " + strconv.Itoa(want.MaxConnections) + ";\n")
	}
	if timeout := postgresTimeout(want.StatementSeconds); timeout != have.StatementTimeout {
		if timeout == "" {
			b.WriteString("ALTER ROLE " + name + " RESET statement_timeout;\n")
		} else {
			b.WriteString("ALTER ROLE " + name + " SET statement_timeout = " + mustString(timeout) + ";\n")
		}
	}
	var wantRoles []string
	wantStart := map[string]string{}
	for db, access := range want.Grants {
		role := postgresRoleFor(db, access, want.Locked[db])
		wantRoles = append(wantRoles, role)
		if role == postgresRole(db, roleOwner) {
			wantStart[db] = role
		}
	}
	sort.Strings(wantRoles)
	for _, role := range have.Roles {
		if !slices.Contains(wantRoles, role) && isDatabaseRole(role) {
			b.WriteString("REVOKE " + pgIdent(role) + " FROM " + name + ";\n")
		}
	}
	for _, role := range wantRoles {
		if !slices.Contains(have.Roles, role) {
			b.WriteString("GRANT " + pgIdent(role) + " TO " + name + ";\n")
		}
	}
	var dbs []string
	for db := range have.StartRoles {
		dbs = append(dbs, db)
	}
	for db := range wantStart {
		dbs = append(dbs, db)
	}
	sort.Strings(dbs)
	for _, db := range slices.Compact(dbs) {
		switch w, h := wantStart[db], have.StartRoles[db]; {
		case w == h:
		case w == "":
			b.WriteString("ALTER ROLE " + name + " IN DATABASE " + pgIdent(db) + " RESET role;\n")
		default:
			b.WriteString("ALTER ROLE " + name + " IN DATABASE " + pgIdent(db) + " SET role = " + mustString(w) + ";\n")
		}
	}
	if b.Len() == 0 {
		return "", false, nil
	}
	return postgresScriptHeader + b.String(), true, nil
}

// isDatabaseRole reports whether a role is one of those databases get,
// which are the only memberships Racksail changes.
func isDatabaseRole(role string) bool {
	db, kind, ok := strings.Cut(role, "__")
	return ok && databaseNamePattern.MatchString(db) && slices.Contains(postgresRoles, kind)
}

// postgresReleaseUser hands what a user owns in a database to the
// database's owner role and drops its privileges there, which PostgreSQL
// asks of every database before the user can go. It runs in that database.
func postgresReleaseUser(database, name string) string {
	return postgresScriptHeader +
		"DO $racksail$ BEGIN IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = " + mustString(name) + ") THEN " +
		"EXECUTE 'REASSIGN OWNED BY " + pgIdent(name) + " TO " + pgIdent(postgresRole(database, roleOwner)) + "'; " +
		"EXECUTE 'DROP OWNED BY " + pgIdent(name) + "'; END IF; END $racksail$;\n"
}

// postgresDropUser removes a user once it owns nothing, ending its
// sessions first. It runs in the postgres database.
func postgresDropUser(name string) string {
	return postgresScriptHeader +
		"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = " + mustString(name) + ";\n" +
		"DROP ROLE IF EXISTS " + pgIdent(name) + ";\n"
}

// mysqlForgetDatabase removes every user's privileges on a database. The
// server keeps them when the database is dropped, and a database made
// later under the same name would otherwise come with them.
func mysqlForgetDatabase(database string) string {
	return "DELETE FROM mysql.db WHERE Db IN (" + mustString(database) + ", " + mustString(strings.ReplaceAll(database, "_", `\_`)) + ");\n" +
		"FLUSH PRIVILEGES;\n"
}

// mysqlDropUser removes every host of a user.
func mysqlDropUser(name string, hosts []string) string {
	var b strings.Builder
	b.WriteString(mysqlScriptHeader)
	for _, h := range hosts {
		b.WriteString("DROP USER IF EXISTS " + mustString(name) + "@" + mustString(h) + ";\n")
	}
	return b.String()
}
