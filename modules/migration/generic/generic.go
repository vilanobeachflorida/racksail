// Package generic imports from any Linux server reached over SSH that
// runs no panel Racksail knows: Discover lists the directories that look
// like sites and the databases its MariaDB, MySQL or PostgreSQL keep, and
// people map them on the migration's mapping screen to sites, databases
// and mailboxes of one account, whose mail is copied from the server's
// IMAP. Nothing on the server changes.
package generic

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/modules/migration/htaccess"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// Name is the source's name in a migration's settings.
const Name = "ssh"

// Programs on the source.
const (
	mysqlBin   = "/usr/bin/mysql"
	dumpBin    = "/usr/bin/mysqldump"
	runuserBin = "/usr/sbin/runuser"
	psqlBin    = "/usr/bin/psql"
	pgDumpBin  = "/usr/bin/pg_dump"
	phpBin     = "/usr/bin/php"
)

// queryOutput is the most of a database's answer the importer keeps. An
// answer that fills it fails, rather than coming back without its last
// rows.
var queryOutput = remote.MaxOutput

// Queries are what the importer asks the source's database servers, by
// name.
var Queries = map[string]string{
	"version":       "SELECT VERSION()",
	"databases":     "SELECT s.SCHEMA_NAME, COALESCE(SUM(t.data_length + t.index_length), 0) FROM information_schema.SCHEMATA s LEFT JOIN information_schema.TABLES t ON t.table_schema = s.SCHEMA_NAME WHERE s.SCHEMA_NAME NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys') GROUP BY s.SCHEMA_NAME ORDER BY s.SCHEMA_NAME",
	"databaseUsers": "SELECT User, Host, authentication_string FROM mysql.user ORDER BY User, Host",
	// MariaDB before 10.4 and MySQL before 5.7 keep a password's hash in
	// Password, and authentication_string only for other plugins.
	"databaseUsersPassword": "SELECT User, Host, IF(Password <> '', Password, authentication_string) FROM mysql.user ORDER BY User, Host",
	"databaseGrants":        "SELECT User, Host, Db, Select_priv, Insert_priv, Update_priv, Delete_priv, Create_priv, Drop_priv, Grant_priv, References_priv, Index_priv, Alter_priv, Create_tmp_table_priv, Lock_tables_priv, Create_view_priv, Show_view_priv, Create_routine_priv, Alter_routine_priv, Execute_priv, Event_priv, Trigger_priv FROM mysql.db ORDER BY User, Db",
	"pgDatabases":           "SELECT datname, pg_database_size(datname) FROM pg_database WHERE NOT datistemplate AND datname <> 'postgres' ORDER BY datname",
	// Roles that sign in and own a database or were granted something on
	// it, with what: ALL for its owner, CREATE, or CONNECT alone.
	"pgDatabaseRoles": "SELECT r.rolname, d.datname, CASE WHEN d.datdba = r.oid THEN 'ALL' WHEN has_database_privilege(r.oid, d.oid, 'CREATE') THEN 'CREATE' ELSE 'CONNECT' END FROM pg_database d JOIN pg_roles r ON r.rolcanlogin AND NOT r.rolsuper WHERE NOT d.datistemplate AND (d.datdba = r.oid OR EXISTS (SELECT 1 FROM aclexplode(d.datacl) a WHERE a.grantee = r.oid)) ORDER BY r.rolname, d.datname",
	// Within one database, what each role that signs in may do with its
	// tables, views and sequences: what was granted, and ALL for what it
	// owns.
	"pgTableRoles": "SELECT r.rolname, string_agg(DISTINCT p.privilege, ',' ORDER BY p.privilege) FROM (SELECT a.grantee AS role, a.privilege_type AS privilege FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace CROSS JOIN LATERAL aclexplode(c.relacl) a WHERE c.relkind IN ('r', 'v', 'm', 'p', 'f', 'S') AND n.nspname NOT IN ('pg_catalog', 'information_schema') UNION ALL SELECT c.relowner, 'ALL' FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('r', 'v', 'm', 'p', 'f', 'S') AND n.nspname NOT IN ('pg_catalog', 'information_schema')) p JOIN pg_roles r ON r.oid = p.role WHERE r.rolcanlogin AND NOT r.rolsuper GROUP BY r.rolname ORDER BY r.rolname",
	"pgRoleHashes": "SELECT rolname, rolpassword FROM pg_authid WHERE rolcanlogin AND NOT rolsuper AND rolpassword IS NOT NULL ORDER BY rolname",
}

// webDirs are where sites are usually kept; homeDirs are the directories
// of a user's home that hold one.
var (
	webDirs  = []string{"/var/www", "/srv/www", "/srv/http", "/usr/share/nginx"}
	homeDirs = []string{"public_html", "www", "htdocs", "web"}
)

func init() {
	source.Register(source.Source{
		Name: Name, Title: "Any server over SSH",
		Description: "Sites' files, databases and mail from any Linux server, which you map to sites and mailboxes yourself.",
		Reaches:     []source.Reach{source.ReachSSH}, Mapping: true,
		Open: func(ctx context.Context, env source.Env) (hooks.Importer, error) {
			if env.Session == nil || env.Settings.SSH == nil {
				return nil, fmt.Errorf("the server is read over SSH")
			}
			return &Importer{env: env, s: env.Session}, nil
		},
	})
}

// Importer reads a server people map by hand.
type Importer struct {
	env      source.Env
	s        *remote.Session
	htaccess map[string]htaccess.Result
}

var (
	_ hooks.Importer          = (*Importer)(nil)
	_ source.Discoverer       = (*Importer)(nil)
	_ source.SecretReader     = (*Importer)(nil)
	_ source.HtaccessReporter = (*Importer)(nil)
)

// Htaccess implements source.HtaccessReporter.
func (im *Importer) Htaccess() map[string]htaccess.Result { return im.htaccess }

func (im *Importer) query(ctx context.Context, name string, cols int) ([][]string, error) {
	out, err := im.s.OutputUpTo(ctx, queryOutput, mysqlBin, "--batch", "--skip-column-names", "-e", Queries[name])
	if err != nil {
		return nil, err
	}
	return source.ParseTSV(out, cols), nil
}

func (im *Importer) pgQuery(ctx context.Context, name string, cols int) ([][]string, error) {
	return im.pgQueryIn(ctx, "postgres", name, cols)
}

// pgQueryIn runs a query in one database, as what a database keeps of its
// tables only its own connections see.
func (im *Importer) pgQueryIn(ctx context.Context, db, name string, cols int) ([][]string, error) {
	out, err := im.s.OutputUpTo(ctx, queryOutput, runuserBin, "-u", "postgres", "--", psqlBin, "-XAt", "-F", "\t", "-d", db, "-c", Queries[name])
	if err != nil {
		return nil, err
	}
	return source.ParseTSV(out, cols), nil
}

// GuessDomain is the domain a directory's name suggests, such as
// example.com for /var/www/example.com, empty when it suggests none.
func GuessDomain(dir string) string {
	base := strings.ToLower(path.Base(dir))
	if !strings.Contains(base, ".") || !capabilities.ValidDNSName(base) || strings.HasPrefix(base, "*.") {
		return ""
	}
	return base
}

// Discover implements source.Discoverer.
func (im *Importer) Discover(ctx context.Context) (*source.Discovery, error) {
	out := &source.Discovery{}
	var dirs []string
	res, err := im.s.Run(ctx, append(append([]string{"/usr/bin/find"}, webDirs...), "-mindepth", "1", "-maxdepth", "1", "-type", "d", "-print0")...)
	if err != nil {
		return nil, err
	}
	dirs = append(dirs, source.ParseFind0(res.Stdout)...)
	res, err = im.s.Run(ctx, "/usr/bin/find", "/home", "-mindepth", "2", "-maxdepth", "2", "-type", "d", "-print0")
	if err != nil {
		return nil, err
	}
	for _, d := range source.ParseFind0(res.Stdout) {
		if slices.Contains(homeDirs, path.Base(d)) {
			dirs = append(dirs, d)
		}
	}
	slices.Sort(dirs)
	dirs = slices.Compact(dirs)
	if len(dirs) > 500 {
		dirs = dirs[:500]
	}
	sizes := map[string]int64{}
	php := map[string]bool{}
	public := map[string]bool{}
	readers := map[string]remote.Reader{}
	if len(dirs) > 0 {
		if res, err := im.s.Run(ctx, append([]string{"/usr/bin/du", "-sb"}, dirs...)...); err == nil {
			sizes = source.ParseDu(res.Stdout)
		}
		if rs, err := im.s.Readers(ctx, dirs...); err == nil {
			for i, d := range dirs {
				readers[d] = rs[i]
			}
		}
		res, err := im.s.Run(ctx, slices.Concat([]string{"/usr/bin/find"}, dirs, []string{"-maxdepth", "2", "-type", "f", "-name", "*.php", "-print0"})...)
		if err == nil {
			for _, p := range source.ParseFind0(res.Stdout) {
				for _, d := range dirs {
					if strings.HasPrefix(p, d+"/") {
						php[d] = true
						if path.Dir(p) == d+"/public" {
							public[d] = true
						}
					}
				}
			}
		}
	}
	for _, d := range dirs {
		f := source.FoundDirectory{Path: d, SizeBytes: sizes[d], Domain: GuessDomain(d), Runtime: "static"}
		if rd, ok := readers[d]; ok {
			f.ReadAs, f.Shared = rd.As, rd.Shared
			if rd.As == "" && rd.Shared == "" {
				f.ReadAs = im.s.User()
			}
		}
		if php[d] {
			f.Runtime = "php"
		}
		if public[d] {
			f.Root = "public"
		}
		if f.Domain == "" && slices.Contains(homeDirs, path.Base(d)) {
			f.Domain = GuessDomain(path.Dir(d))
		}
		out.Directories = append(out.Directories, f)
	}
	if rows, err := im.query(ctx, "databases", 2); err == nil {
		engine := im.mysqlEngine(ctx)
		for _, r := range rows {
			out.Databases = append(out.Databases, source.FoundDatabase{Engine: engine, Name: r[0], SizeBytes: source.Int(r[1])})
		}
	}
	if rows, err := im.pgQuery(ctx, "pgDatabases", 2); err == nil {
		for _, r := range rows {
			out.Databases = append(out.Databases, source.FoundDatabase{Engine: "postgresql", Name: r[0], SizeBytes: source.Int(r[1])})
		}
	}
	return out, nil
}

// readers works out who each mapped site's files are read as, by its
// path, for the sites whose mapping names no one.
func (im *Importer) readers(ctx context.Context, sites []source.SiteMapping) (map[string]remote.Reader, error) {
	var paths []string
	for _, s := range sites {
		if s.User == "" {
			paths = append(paths, path.Clean(s.Path))
		}
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	out := map[string]remote.Reader{}
	if len(paths) == 0 {
		return out, nil
	}
	rs, err := im.s.Readers(ctx, paths...)
	if err != nil {
		return nil, err
	}
	for i, p := range paths {
		out[p] = rs[i]
	}
	return out, nil
}

// reader is who a mapped site's files are read as, and from where: the
// user its mapping names, from where it is mapped, or the one the source's
// directories say, from where the path led then.
func reader(s source.SiteMapping, readers map[string]remote.Reader) remote.Reader {
	if s.User != "" {
		return remote.Reader{Path: path.Clean(s.Path), As: s.User}
	}
	return readers[path.Clean(s.Path)]
}

func (im *Importer) mysqlEngine(ctx context.Context) string {
	rows, err := im.query(ctx, "version", 1)
	if err == nil && len(rows) > 0 && strings.Contains(strings.ToLower(rows[0][0]), "mariadb") {
		return "mariadb"
	}
	return "mysql"
}

// account is the name everything mapped goes under.
func (im *Importer) account() string {
	if m := im.env.Mapping; m != nil && strings.TrimSpace(m.Account) != "" {
		return strings.TrimSpace(m.Account)
	}
	return "imported"
}

// Scan implements hooks.Importer: what the mapping chose, as one account.
func (im *Importer) Scan(ctx context.Context) (*hooks.ImportInventory, error) {
	inv := &hooks.ImportInventory{Source: capabilities.ArchiveSource{Product: Name}}
	if host, ok, err := im.s.ReadFile(ctx, "/etc/hostname"); err == nil && ok {
		if h := strings.TrimSpace(string(host)); len(h) <= 253 && !strings.ContainsAny(h, " \t/") {
			inv.Source.Hostname = h
		}
	}
	m := im.env.Mapping
	if m == nil || len(m.Sites)+len(m.Databases)+len(m.Mailboxes) == 0 {
		inv.Warnings = append(inv.Warnings, hooks.ImportWarning{Message: "Nothing is mapped yet: choose the directories, databases and mailboxes that come over on the mapping screen, then scan again."})
		return inv, nil
	}
	warn := func(item, format string, args ...any) {
		inv.Warnings = append(inv.Warnings, hooks.ImportWarning{Item: item, Message: fmt.Sprintf(format, args...)})
	}
	acct := hooks.ImportAccount{Account: capabilities.ArchivedAccount{Slug: im.account(), Name: im.account()}}
	if capabilities.ValidEmail(m.Email) {
		acct.Account.Email = m.Email
	}
	keys := map[string]bool{}
	keep := func(it capabilities.ArchiveItem) bool {
		if keys[it.Key] {
			warn("", "%s is mapped twice, so only the first comes over", it.Title)
			return false
		}
		if err := it.Validate(); err != nil {
			warn("", "%s doesn't come over: %v", it.Title, err)
			return false
		}
		keys[it.Key] = true
		acct.Items = append(acct.Items, it)
		return true
	}
	php := ""
	if out, err := im.s.Output(ctx, phpBin, "-v"); err == nil {
		php = phpMajorMinor(out)
	}
	engine := ""
	var dbKeys []string
	// The sizes say how much the copies bring, which the server checks it
	// has room for.
	dbSizes := map[string]int64{}
	for _, q := range []struct {
		name string
		run  func(context.Context, string, int) ([][]string, error)
		pg   bool
	}{{"databases", im.query, false}, {"pgDatabases", im.pgQuery, true}} {
		if !slices.ContainsFunc(m.Databases, func(d source.DatabaseMapping) bool { return (d.Engine == "postgresql") == q.pg }) {
			continue
		}
		if rows, err := q.run(ctx, q.name, 2); err == nil {
			for _, r := range rows {
				dbSizes[q.name+" "+r[0]] = source.Int(r[1])
			}
		}
	}
	for _, d := range m.Databases {
		e := d.Engine
		size := dbSizes["pgDatabases "+d.Name]
		if e != "postgresql" {
			if engine == "" {
				engine = im.mysqlEngine(ctx)
			}
			e, size = engine, dbSizes["databases "+d.Name]
		}
		it := capabilities.ArchiveItem{
			Type: capabilities.ItemDatabase, Key: source.Key(capabilities.ItemDatabase, d.Name), Title: d.Name,
			Database: &capabilities.DatabaseItem{Engine: e, Name: d.Name},
			Data:     []capabilities.ItemData{{Name: "dump", Type: capabilities.ContentDatabase, Format: capabilities.FormatSQL, Engine: e, SizeBytes: size}},
		}
		if keep(it) {
			dbKeys = append(dbKeys, it.Key)
		}
	}
	if engine != "" {
		im.databaseUsers(ctx, engine, m.Databases, keep)
	}
	im.pgRoles(ctx, m.Databases, keep)
	im.htaccess = map[string]htaccess.Result{}
	var roots []string
	for _, s := range m.Sites {
		roots = append(roots, path.Join(s.Path, s.Root))
	}
	found := map[string][]htaccess.File{}
	sizes := map[string]int64{}
	if len(roots) > 0 {
		var dirs []string
		for _, s := range m.Sites {
			dirs = append(dirs, s.Path)
		}
		if res, err := im.s.Run(ctx, append([]string{"/usr/bin/du", "-sb"}, dirs...)...); err == nil {
			sizes = source.ParseDu(res.Stdout)
		}
		res, err := im.s.Run(ctx, slices.Concat([]string{"/usr/bin/find"}, roots, []string{"-maxdepth", "4", "-type", "f", "-name", ".htaccess", "-size", "-256k", "-print0"})...)
		if err != nil {
			return nil, err
		}
		files, err := im.s.ReadFiles(ctx, source.ParseFind0(res.Stdout))
		if err != nil {
			return nil, err
		}
		for p, data := range files {
			for _, r := range roots {
				if strings.HasPrefix(p, r+"/") {
					found[r] = append(found[r], htaccess.File{Path: strings.TrimPrefix(p, r+"/"), Data: data})
				}
			}
		}
	}
	readers, err := im.readers(ctx, m.Sites)
	if err != nil {
		return nil, err
	}
	login := im.s.User()
	for _, s := range m.Sites {
		runtime := s.Runtime
		if runtime == "" {
			runtime = "php"
		}
		domain := strings.ToLower(s.Domain)
		key := source.Key(capabilities.ItemSite, domain)
		// Each site's files are read as the user who could change what is
		// on the way to them, so a link made later leads nowhere that user
		// couldn't read anyway.
		rd := reader(s, readers)
		switch {
		case rd.Shared != "":
			warn("", "%s doesn't come over: %s on the old server can be changed by users other than root, so its files aren't read there as root. Choose the user they're read as on the mapping screen.", domain, rd.Shared)
			continue
		case rd.As != "" && rd.As != login && login != "root":
			warn(key, "%s's files are read as %s on the old server, and the migration signs in as %s, so they don't come over: sign in as root or as %s, or choose %s as the user they're read as on the mapping screen.",
				domain, rd.As, login, rd.As, login)
		}
		version := s.RuntimeVersion
		if version == "" && runtime == "php" {
			version = php
		}
		it := capabilities.ArchiveItem{
			Type: capabilities.ItemSite, Key: key, Title: domain,
			Site: &capabilities.SiteItem{Domain: domain, Aliases: s.Aliases, Root: s.Root, Runtime: runtime, RuntimeVersion: version},
			Data: []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar, SizeBytes: sizes[s.Path]}},
		}
		for _, name := range s.Databases {
			if k := source.Key(capabilities.ItemDatabase, name); slices.Contains(dbKeys, k) {
				it.Site.Databases = append(it.Site.Databases, k)
			}
		}
		if files := found[path.Join(s.Path, s.Root)]; len(files) > 0 {
			res := htaccess.Translate(files)
			// Password files come over from the site's own directory, which
			// people mapped, read as its files are; those elsewhere they
			// set by hand.
			res.Home, res.User = s.Path, rd.As
			im.htaccess[it.Key] = res
			// The plan says where the site runs, and what a Node, Python or
			// Ruby site, which doesn't read them, leaves out.
			if res.Apache {
				source.ReadsHtaccess(it.Site, php)
			}
		}
		keep(it)
	}
	domains := map[string]bool{}
	for _, mb := range m.Mailboxes {
		addr := strings.ToLower(mb.Address)
		if _, d, ok := strings.Cut(addr, "@"); ok && !domains[d] && capabilities.ValidDNSName(d) {
			domains[d] = keep(capabilities.ArchiveItem{Type: capabilities.ItemMailDomain, Key: source.Key(capabilities.ItemMailDomain, d), Title: d,
				MailDomain: &capabilities.MailDomainItem{Domain: d}})
		}
		keep(capabilities.ArchiveItem{Type: capabilities.ItemMailbox, Key: source.Key(capabilities.ItemMailbox, addr), Title: addr,
			Mailbox: &capabilities.MailboxItem{Address: addr, Name: mb.Name},
			Data:    []capabilities.ItemData{{Name: "mail", Type: capabilities.ContentMailbox, Format: capabilities.FormatMaildir}}})
	}
	if len(m.Mailboxes) > 0 && (im.env.Settings.Mail == nil || im.env.Settings.Mail.Host == "") {
		warn("", "Mailboxes are mapped, but no IMAP server to copy their mail from is set")
	}
	capabilities.SortItems(acct.Items)
	inv.Accounts = append(inv.Accounts, acct)
	return inv, nil
}

// phpVersion is how php -v starts, such as PHP 8.2.20 (cli).
var phpVersion = lazyregexp.New(`\bPHP ([0-9]{1,3})\.([0-9]{1,3})(\.[0-9]+)?\b`)

// phpMajorMinor reads the version php -v printed, such as 8.2, and is
// empty when it printed none.
func phpMajorMinor(out []byte) string {
	if m := phpVersion.FindSubmatch(out); m != nil {
		return string(m[1]) + "." + string(m[2])
	}
	return ""
}

// databaseUsers adds the users with grants on the mapped MySQL databases.
func (im *Importer) databaseUsers(ctx context.Context, engine string, dbs []source.DatabaseMapping, keep func(capabilities.ArchiveItem) bool) {
	grants, err := im.query(ctx, "databaseGrants", 22)
	if err != nil {
		return
	}
	mapped := map[string]bool{}
	for _, d := range dbs {
		if d.Engine != "postgresql" {
			mapped[d.Name] = true
		}
	}
	byUser := map[string]*capabilities.DatabaseUserItem{}
	var order []string
	for _, g := range grants {
		db := strings.ReplaceAll(g[2], `\_`, "_")
		if !mapped[db] || g[0] == "root" {
			continue
		}
		u := byUser[g[0]]
		if u == nil {
			u = &capabilities.DatabaseUserItem{Engine: engine, Username: g[0]}
			byUser[g[0]] = u
			order = append(order, g[0])
		}
		if !slices.Contains(u.Hosts, g[1]) {
			u.Hosts = append(u.Hosts, g[1])
		}
		privs := privileges(g[3:])
		key := source.Key(capabilities.ItemDatabase, db)
		if len(privs) > 0 && !slices.ContainsFunc(u.Grants, func(x capabilities.DatabaseGrant) bool { return x.Database == key }) {
			u.Grants = append(u.Grants, capabilities.DatabaseGrant{Database: key, Privileges: privs})
		}
	}
	for _, name := range order {
		keep(capabilities.ArchiveItem{Type: capabilities.ItemDatabaseUser, Key: source.Key(capabilities.ItemDatabaseUser, name), Title: name, DatabaseUser: byUser[name]})
	}
}

// pgRoles are the PostgreSQL roles that sign in and may use a mapped
// database, as its users, with what they may do there: the dumps leave
// out owners and grants, so the grants come with the users instead.
func (im *Importer) pgRoles(ctx context.Context, dbs []source.DatabaseMapping, keep func(capabilities.ArchiveItem) bool) {
	var mapped []string
	for _, d := range dbs {
		if d.Engine == "postgresql" {
			mapped = append(mapped, d.Name)
		}
	}
	if len(mapped) == 0 {
		return
	}
	privs := map[string]map[string][]string{}
	add := func(role, db string, p ...string) {
		if role == "" || role == "postgres" {
			return
		}
		if privs[role] == nil {
			privs[role] = map[string][]string{}
		}
		for _, x := range p {
			if x = strings.ToUpper(strings.TrimSpace(x)); x != "" && x != "CONNECT" && !slices.Contains(privs[role][db], x) {
				privs[role][db] = append(privs[role][db], x)
			}
		}
	}
	if rows, err := im.pgQuery(ctx, "pgDatabaseRoles", 3); err == nil {
		for _, r := range rows {
			if slices.Contains(mapped, r[1]) {
				add(r[0], r[1], r[2])
			}
		}
	}
	for _, db := range mapped {
		rows, err := im.pgQueryIn(ctx, db, "pgTableRoles", 2)
		if err != nil {
			continue
		}
		for _, r := range rows {
			add(r[0], db, strings.Split(r[1], ",")...)
		}
	}
	for _, role := range slices.Sorted(maps.Keys(privs)) {
		u := &capabilities.DatabaseUserItem{Engine: "postgresql", Username: role}
		for _, db := range mapped {
			if p := privs[role][db]; len(p) > 0 {
				slices.Sort(p)
				u.Grants = append(u.Grants, capabilities.DatabaseGrant{Database: source.Key(capabilities.ItemDatabase, db), Privileges: p})
			}
		}
		if len(u.Grants) > 0 {
			keep(capabilities.ArchiveItem{Type: capabilities.ItemDatabaseUser, Key: source.Key(capabilities.ItemDatabaseUser, role), Title: role, DatabaseUser: u})
		}
	}
}

var privilegeNames = []string{
	"SELECT", "INSERT", "UPDATE", "DELETE", "CREATE", "DROP", "GRANT OPTION", "REFERENCES", "INDEX", "ALTER",
	"CREATE TEMPORARY TABLES", "LOCK TABLES", "CREATE VIEW", "SHOW VIEW", "CREATE ROUTINE", "ALTER ROUTINE",
	"EXECUTE", "EVENT", "TRIGGER",
}

func privileges(cols []string) []string {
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

// Transfers implements hooks.Importer: sites' files with rsync, read as
// the user who owns them, databases with mysqldump or pg_dump, and
// mailboxes from the IMAP server.
func (im *Importer) Transfers(ctx context.Context, items []capabilities.ArchiveItem) ([]hooks.ImportTransfer, error) {
	ep := im.env.Settings.Endpoint()
	m := im.env.Mapping
	if m == nil {
		m = &source.Mapping{}
	}
	var mapped []source.SiteMapping
	for _, it := range items {
		if it.Type != capabilities.ItemSite {
			continue
		}
		if i := slices.IndexFunc(m.Sites, func(s source.SiteMapping) bool { return strings.ToLower(s.Domain) == it.Site.Domain }); i >= 0 {
			mapped = append(mapped, m.Sites[i])
		}
	}
	readers, err := im.readers(ctx, mapped)
	if err != nil {
		return nil, err
	}
	var out []hooks.ImportTransfer
	for _, it := range items {
		switch it.Type {
		case capabilities.ItemSite:
			for _, s := range mapped {
				if strings.ToLower(s.Domain) != it.Site.Domain {
					continue
				}
				// The copy reads as the user who could change what is on
				// the way, from where the path led, so a link made since
				// leads nowhere that user couldn't read.
				rd := reader(s, readers)
				if rd.Shared != "" {
					return nil, source.ErrSharedDirectory.New("dir", rd.Shared, "item", it.Site.Domain)
				}
				out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "files", Method: hooks.TransferRsync, SSH: ep, Path: rd.Path, Exclude: s.Exclude, As: rd.As})
				break
			}
		case capabilities.ItemDatabase:
			cmd := []string{dumpBin, "--single-transaction", "--quick", "--routines", "--triggers", "--events", "--hex-blob", "--default-character-set=utf8mb4", "--no-tablespaces", it.Database.Name}
			if it.Database.Engine == "postgresql" {
				cmd = []string{runuserBin, "-u", "postgres", "--", pgDumpBin, "--no-owner", "--no-privileges", it.Database.Name}
			}
			out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "dump", Method: hooks.TransferDump, SSH: ep, Command: cmd})
		case capabilities.ItemMailbox:
			mail := im.env.Settings.Mail
			if mail == nil || mail.Host == "" {
				continue
			}
			user := it.Mailbox.Address
			for _, mb := range m.Mailboxes {
				if strings.EqualFold(mb.Address, user) && mb.Username != "" {
					user = mb.Username
				}
			}
			out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "mail", Method: hooks.TransferIMAP,
				IMAP: &hooks.IMAPEndpoint{Host: mail.Host, Port: mail.Port, Username: user, Password: source.SettingMailPasswords}})
		}
	}
	return out, nil
}

// Secrets implements source.SecretReader: database users' password
// hashes, and hashes of the mailboxes' passwords people typed, so the
// mailboxes keep them.
func (im *Importer) Secrets(ctx context.Context, items []capabilities.ArchiveItem) ([]capabilities.ArchiveSecret, error) {
	var out []capabilities.ArchiveSecret
	// The engine each wanted user is of, since a role of PostgreSQL may
	// have the name of a user of MySQL.
	want := map[string]string{}
	for _, it := range items {
		if it.Type == capabilities.ItemDatabaseUser && it.DatabaseUser != nil {
			want[it.Key] = it.DatabaseUser.Engine
		}
	}
	seen := map[string]bool{}
	found := func(rows [][]string, pg bool, hash func(string) (string, bool)) {
		for _, r := range rows {
			key := source.Key(capabilities.ItemDatabaseUser, r[0])
			engine, ok := want[key]
			if !ok || (engine == "postgresql") != pg || seen[key] {
				continue
			}
			if h, ok := hash(r[1]); ok {
				seen[key] = true
				out = append(out, capabilities.ArchiveSecret{Item: key, Name: "passwordHash", Value: h})
			}
		}
	}
	users := "databaseUsers"
	if v, err := im.query(ctx, "version", 1); err == nil && len(v) > 0 && source.HashInPassword(v[0][0]) {
		users = "databaseUsersPassword"
	}
	if rows, err := im.query(ctx, users, 3); err == nil {
		for i := range rows {
			rows[i] = []string{rows[i][0], rows[i][2]}
		}
		found(rows, false, source.DatabaseHash)
	}
	if slices.Contains(slices.Collect(maps.Values(want)), "postgresql") {
		if rows, err := im.pgQuery(ctx, "pgRoleHashes", 2); err == nil {
			found(rows, true, source.PostgresHash)
		}
	}
	return out, nil
}
