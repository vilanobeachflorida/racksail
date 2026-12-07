package cpanel

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// The database clients on a cPanel server: MySQL's signs in as root
// through the ~/.my.cnf cPanel keeps, and PostgreSQL's as postgres.
const (
	mysqlBin   = "/usr/bin/mysql"
	runuserBin = "/usr/sbin/runuser"
	psqlBin    = "/usr/bin/psql"
)

// Queries are what a live transfer asks the server's MySQL, by name, for
// the accounts' databases, their users and what those may do, and its
// PostgreSQL, when it has one, for the databases that don't come over:
// they select and nothing else.
var Queries = map[string]string{
	"version":   "SELECT VERSION()",
	"databases": "SELECT s.SCHEMA_NAME, s.DEFAULT_CHARACTER_SET_NAME, COALESCE(SUM(t.data_length + t.index_length), 0) FROM information_schema.SCHEMATA s LEFT JOIN information_schema.TABLES t ON t.table_schema = s.SCHEMA_NAME GROUP BY s.SCHEMA_NAME, s.DEFAULT_CHARACTER_SET_NAME",
	"users":     "SELECT User, Host, authentication_string FROM mysql.user",
	// MariaDB before 10.4 and MySQL before 5.7 keep a password's hash in
	// Password, and authentication_string only for other plugins.
	"users_password": "SELECT User, Host, IF(Password <> '', Password, authentication_string) FROM mysql.user",
	"grants":         "SELECT User, Host, Db, Select_priv, Insert_priv, Update_priv, Delete_priv, Create_priv, Drop_priv, Grant_priv, References_priv, Index_priv, Alter_priv, Create_tmp_table_priv, Lock_tables_priv, Create_view_priv, Show_view_priv, Create_routine_priv, Alter_routine_priv, Execute_priv, Event_priv, Trigger_priv FROM mysql.db",
	"tables":         "SELECT User, Host, Db, Table_name FROM mysql.tables_priv",
	"postgres":       "SELECT datname FROM pg_database",
}

// queryColumns are how many columns each query answers with.
var queryColumns = map[string]int{"version": 1, "databases": 3, "users": 3, "users_password": 3, "grants": 22, "tables": 4}

// privilegeNames are the privileges of mysql.db's columns after User,
// Host and Db, in the order the grants query selects them.
var privilegeNames = []string{
	"SELECT", "INSERT", "UPDATE", "DELETE", "CREATE", "DROP", "GRANT OPTION", "REFERENCES", "INDEX", "ALTER",
	"CREATE TEMPORARY TABLES", "LOCK TABLES", "CREATE VIEW", "SHOW VIEW", "CREATE ROUTINE", "ALTER ROUTINE",
	"EXECUTE", "EVENT", "TRIGGER",
}

// mysqlServer is what the server's MySQL holds of every account, read
// once for all of them.
type mysqlServer struct {
	engine, version string
	// usersQuery is the query of Queries that reads the users' hashes on
	// this server's version.
	usersQuery string
	databases  map[string]database
	users      []MySQLUser
	// grants are on databases by their names; patterns and tables are
	// what the plan says of the users granted them.
	grants   []Grant
	patterns []Grant
	tables   [][]string
	err      error
	// postgres are PostgreSQL's databases, none without PostgreSQL.
	postgres []string
}

// mysql reads what the server's MySQL holds, once.
func (im *Importer) mysql(ctx context.Context) *mysqlServer {
	im.dbMu.Lock()
	defer im.dbMu.Unlock()
	if im.db != nil {
		return im.db
	}
	srv := &mysqlServer{databases: map[string]database{}, usersQuery: "users"}
	rows := map[string][][]string{}
	for _, name := range []string{"version", "databases", "users", "grants", "tables"} {
		q := name
		if name == "users" {
			if v := rows["version"]; len(v) > 0 {
				srv.usersQuery = usersQuery(v[0][0])
			}
			q = srv.usersQuery
		}
		out, err := im.live.session.Output(ctx, mysqlBin, "--batch", "--skip-column-names", "-e", Queries[q])
		if err != nil {
			srv.err = fmt.Errorf("the server's MySQL can't be read over SSH: %w", err)
			break
		}
		rows[name] = source.ParseTSV(out, queryColumns[q])
	}
	if srv.err == nil {
		srv.read(rows)
	}
	// Most cPanel servers have no PostgreSQL, so psql failing says only
	// that there is nothing of it to look at.
	if out, err := im.live.session.Output(ctx, runuserBin, "-u", "postgres", "--", psqlBin, "-XAt", "-c", Queries["postgres"]); err == nil {
		for _, r := range source.ParseTSV(out, 1) {
			srv.postgres = append(srv.postgres, r[0])
		}
	}
	if ctx.Err() == nil {
		im.db = srv
	}
	return srv
}

// usersQuery names the query of Queries that reads the users' hashes on
// a server of the version SELECT VERSION() answers with: users_password
// on MariaDB before 10.4 and MySQL before 5.7, and users on later ones
// and those whose version doesn't read as one.
func usersQuery(version string) string {
	major, minor, _ := strings.Cut(majorMinor(version), ".")
	x, err := strconv.Atoi(major)
	y, err2 := strconv.Atoi(minor)
	if err != nil || err2 != nil {
		return "users"
	}
	before := 5*100 + 7
	if strings.Contains(strings.ToLower(version), "mariadb") {
		before = 10*100 + 4
	}
	if x*100+y < before {
		return "users_password"
	}
	return "users"
}

// read takes in the rows the queries answered with.
func (srv *mysqlServer) read(rows map[string][][]string) {
	srv.engine = "mysql"
	if v := rows["version"]; len(v) > 0 {
		if strings.Contains(strings.ToLower(v[0][0]), "mariadb") {
			srv.engine = "mariadb"
		}
		srv.version = majorMinor(v[0][0])
	}
	for _, r := range rows["databases"] {
		size, _ := strconv.ParseInt(r[2], 10, 64)
		srv.databases[r[0]] = database{name: r[0], charset: r[1], engine: srv.engine, version: srv.version, size: max(size, 0)}
	}
	for _, r := range rows["users"] {
		srv.users = append(srv.users, MySQLUser{User: r[0], Host: r[1], Hash: r[2]})
	}
	for _, r := range rows["grants"] {
		g := Grant{User: r[0], Host: r[1]}
		db, ok := databaseName(r[2])
		if !ok {
			g.Database = r[2]
			srv.patterns = append(srv.patterns, g)
			continue
		}
		g.Database, g.Privileges = db, privilegesOf(r[3:])
		if len(g.Privileges) > 0 {
			srv.grants = append(srv.grants, g)
		}
	}
	srv.tables = rows["tables"]
}

// privilegesOf are the privileges a row of mysql.db grants, ALL for every
// one; the right to grant them on isn't one that comes over.
func privilegesOf(cols []string) []string {
	var out []string
	all := len(cols) == len(privilegeNames)
	for i, c := range cols {
		if i >= len(privilegeNames) || privilegeNames[i] == "GRANT OPTION" {
			continue
		}
		if strings.EqualFold(c, "Y") {
			out = append(out, privilegeNames[i])
		} else {
			all = false
		}
	}
	if all {
		return []string{"ALL"}
	}
	return out
}

// validDatabase is a database's name as cPanel makes them, which names
// its dump in the account's archive.
func validDatabase(name string) bool {
	return name != "" && len(name) <= 64 && utf8.ValidString(name) &&
		!strings.ContainsAny(name, "/\\`%") && !strings.ContainsFunc(name, unicode.IsControl)
}

// liveUsers are the server's MySQL users as they are now, with their
// hashes; nil when it isn't a live transfer or MySQL can't be read.
func (im *Importer) liveUsers(ctx context.Context) []MySQLUser {
	if im.env.Reach != source.ReachAPI || im.live == nil {
		return nil
	}
	srv := im.mysql(ctx)
	if srv.err != nil {
		return nil
	}
	out, err := im.live.session.Output(ctx, mysqlBin, "--batch", "--skip-column-names", "-e", Queries[srv.usersQuery])
	if err != nil {
		return nil
	}
	users := []MySQLUser{}
	for _, r := range source.ParseTSV(out, queryColumns[srv.usersQuery]) {
		users = append(users, MySQLUser{User: r[0], Host: r[1], Hash: r[2]})
	}
	return users
}

// liveDatabases reads a live account's databases, their users and what
// those may do: WHM says which databases are the account's and which
// users each has, and the server's MySQL the rest, in place of what the
// account's settings may say of them. A database WHM lists that MySQL
// doesn't have, as one being removed, doesn't come over. scan says the
// account is read for a scan rather than for a copy.
func (im *Importer) liveDatabases(ctx context.Context, a *account, scan bool) error {
	a.databases, a.dbUsers, a.grants, a.grantWarnings, a.postgres = nil, nil, nil, nil, nil
	var listed struct {
		Databases map[string][]string `json:"mysql_databases"`
	}
	if err := im.live.whm(ctx, "list_mysql_databases_and_users", url.Values{"user": {a.user}}, &listed); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// The plan says the scan found none; a copy can't tell which of
		// the databases chosen are the account's, so it stops.
		if !scan {
			return fmt.Errorf("WHM doesn't list %s's databases: %w", a.user, err)
		}
		a.w.add("", "%s's databases don't come over, as WHM doesn't list them: %v", a.user, err)
		return nil
	}
	a.dbUserNames = map[string]bool{a.user: true}
	var names []string
	for db, users := range listed.Databases {
		if validDatabase(db) {
			names = append(names, db)
		}
		for _, u := range users {
			a.dbUserNames[u] = true
		}
	}
	slices.Sort(names)
	srv := im.mysql(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	// cPanel names an account's PostgreSQL databases as its MySQL ones.
	for _, db := range srv.postgres {
		if strings.HasPrefix(db, a.user+"_") {
			a.postgres = append(a.postgres, db)
		}
	}
	if srv.err != nil {
		for _, db := range names {
			a.databases = append(a.databases, database{name: db, engine: "mysql"})
		}
		a.w.add("", "%v, so %s's databases come over without what they take, and its database users don't come over; set them up again here", srv.err, a.user)
		return nil
	}
	for _, db := range names {
		d, ok := srv.databases[db]
		if !ok {
			a.w.add("", "%s's database %s is listed by WHM but not in the server's MySQL, so it doesn't come over", a.user, db)
			continue
		}
		a.databases = append(a.databases, d)
	}
	for _, u := range srv.users {
		if a.dbUserNames[u.User] {
			a.dbUsers = append(a.dbUsers, u)
		}
	}
	for _, g := range srv.grants {
		if a.dbUserNames[g.User] {
			a.grants = append(a.grants, g)
		}
	}
	for _, g := range srv.patterns {
		if a.dbUserNames[g.User] {
			a.grantWarnings = append(a.grantWarnings, fmt.Sprintf("%s@%s's grant on %s is on a pattern of databases, which doesn't come over", g.User, g.Host, g.Database))
		}
	}
	for _, t := range srv.tables {
		if a.dbUserNames[t[0]] {
			a.grantWarnings = append(a.grantWarnings, fmt.Sprintf("%s@%s's grant on %s.%s is on a table, which doesn't come over", t[0], t[1], t[2], t[3]))
		}
	}
	return nil
}
