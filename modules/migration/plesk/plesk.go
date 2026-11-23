// Package plesk imports from Plesk servers, live and read-only over SSH:
// subscriptions as accounts, owned by their customers and on their service
// plans; domains, aliases and subdomains with their document roots and PHP
// handlers; MySQL, MariaDB and PostgreSQL databases with their users and
// grants; mail accounts, forwarders, aliases and automatic replies; DNS
// zones; scheduled tasks; certificates; and the subscriptions' system and
// FTP users, who become SFTP users. It reads Plesk's own database through
// the plesk command, which signs in to it as Plesk's admin, PostgreSQL's
// catalog as its postgres user, and the files Plesk keeps, and changes
// nothing there.
package plesk

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/modules/migration/htaccess"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// Name is the source's name in a migration's settings.
const Name = "plesk"

// Where Plesk keeps things, and the programs that read them.
const (
	pleskBin   = "/usr/sbin/plesk"
	runuserBin = "/usr/sbin/runuser"
	psqlBin    = "/usr/bin/psql"
	pgDumpBin  = "/usr/bin/pg_dump"
	getentBin  = "/usr/bin/getent"
	grepBin    = "/usr/bin/grep"
	shadowFile = "/etc/shadow"
	// SecretKeyFile is the key Plesk encrypts the passwords it can read
	// back with.
	SecretKeyFile = "/etc/psa/private/secret_key"
	mailDir       = "/var/qmail/mailnames"
)

// The engines Plesk's data_bases and DatabaseServers tables name that
// come over.
const (
	engineMySQL    = "mysql"
	enginePostgres = "postgresql"
)

// dumpOptions are what plesk db dump passes on to mysqldump: one
// transaction, rather than the tables locked while the site runs, the
// routines, triggers and events, binary columns as they are, and text in
// the character set every table's fits in.
var dumpOptions = []string{"--single-transaction", "--quick", "--routines", "--triggers", "--events", "--hex-blob",
	"--default-character-set=utf8mb4", "--no-tablespaces"}

// cronDirs are where cron keeps users' crontabs: Debian's and Ubuntu's,
// then those of the distributions descended from Red Hat.
var cronDirs = []string{"/var/spool/cron/crontabs", "/var/spool/cron"}

// Queries are what the importer asks Plesk's database, psa, through plesk
// db, by name. They select and nothing else. Those of pageRows are asked a
// page at a time: the rows after an ID, the first %d, and as many as the
// second says.
var Queries = map[string]string{
	"version":       "SELECT VERSION()",
	"subscriptions": "SELECT d.id, d.name, d.htype, s.login, s.home, c.login, c.pname, c.email FROM domains d JOIN clients c ON c.id = d.cl_id LEFT JOIN hosting h ON h.dom_id = d.id LEFT JOIN sys_users s ON s.id = h.sys_user_id WHERE d.webspace_id = 0 AND d.parentDomainId = 0 ORDER BY d.name",
	"plans":         "SELECT s.object_id, t.name FROM Subscriptions s JOIN PlansSubscriptions p ON p.subscription_id = s.id JOIN Templates t ON t.id = p.plan_id WHERE s.object_type = 'domain' AND t.type = 'domain' ORDER BY s.object_id",
	"planLimits":    "SELECT t.name, d.element, d.value FROM Templates t JOIN tmpl_data d ON d.tmpl_id = t.id WHERE t.type = 'domain' AND d.element IN ('disk_space', 'max_box', 'max_db', 'max_site', 'max_subdom') ORDER BY t.name, d.element",
	"domains":       "SELECT d.id, d.name, d.webspace_id, d.parentDomainId, d.htype, h.www_root, h.php, h.php_handler_id, h.certificate_id FROM domains d LEFT JOIN hosting h ON h.dom_id = d.id ORDER BY d.name",
	"aliases":       "SELECT a.name, a.dom_id, a.web, a.mail FROM domain_aliases a ORDER BY a.name",
	"mail":          "SELECT m.id, m.mail_name, m.dom_id, m.postbox, m.mbox_quota, a.type, a.password, m.redirect, m.redir_addr, m.mail_group FROM mail m LEFT JOIN accounts a ON a.id = m.account_id ORDER BY m.dom_id, m.mail_name",
	"forwards":      "SELECT r.mn_id, r.address FROM mail_redir r ORDER BY r.mn_id, r.address",
	"mailAliases":   "SELECT a.mn_id, a.alias FROM mail_aliases a ORDER BY a.mn_id, a.alias",
	"autoresponders": "SELECT r.mn_id, r.subject, r.text, r.end_date FROM mail_resp r JOIN mail m ON m.id = r.mn_id " +
		"WHERE m.autoresponder = 'true' ORDER BY r.mn_id",
	"catchAll":      "SELECT p.dom_id, p.val FROM dom_param p WHERE p.param = 'nonexist_mail' ORDER BY p.dom_id",
	"databases":     "SELECT b.id, b.name, b.type, b.dom_id, b.db_server_id, s.host FROM data_bases b LEFT JOIN DatabaseServers s ON s.id = b.db_server_id ORDER BY b.name",
	"databaseSizes": "SELECT table_schema, SUM(data_length + index_length) FROM information_schema.TABLES GROUP BY table_schema",
	// A user of one database has its ID; one Plesk lets use every database
	// of a subscription on a database server has none, and the
	// subscription's domain and the server instead.
	"databaseUsers": "SELECT u.login, u.db_id, a.type, a.password, u.dom_id, u.db_server_id, s.type FROM db_users u LEFT JOIN accounts a ON a.id = u.account_id " +
		"LEFT JOIN DatabaseServers s ON s.id = u.db_server_id ORDER BY u.login",
	"mysqlUsers": "SELECT User, Host, authentication_string FROM mysql.user ORDER BY User, Host",
	"grants": "SELECT User, Host, Db, Select_priv, Insert_priv, Update_priv, Delete_priv, Create_priv, Drop_priv, Grant_priv, References_priv, Index_priv, " +
		"Alter_priv, Create_tmp_table_priv, Lock_tables_priv, Create_view_priv, Show_view_priv, Create_routine_priv, Alter_routine_priv, Execute_priv, " +
		"Event_priv, Trigger_priv FROM mysql.db ORDER BY User, Db",
	"zones":           "SELECT z.id, z.name, z.ttl, z.ttl_unit, z.type, z.status FROM dns_zone z ORDER BY z.name",
	"records":         "SELECT r.id, r.dns_zone_id, r.type, r.host, r.val, r.opt FROM dns_recs r WHERE r.id > %d ORDER BY r.id LIMIT %d",
	"certificates":    "SELECT c.id, c.name, c.cert FROM certificates c WHERE c.id IN (SELECT h.certificate_id FROM hosting h) AND c.id > %d ORDER BY c.id LIMIT %d",
	"certificateKeys": "SELECT c.id, c.pvt_key FROM certificates c WHERE c.id IN (SELECT h.certificate_id FROM hosting h) AND c.id > %d ORDER BY c.id LIMIT %d",
	"ftpUsers":        "SELECT s.login, s.home, f.dom_id FROM ftp_users f JOIN sys_users s ON s.id = f.sys_user_id ORDER BY s.login",
}

// columns are how many columns each query answers with.
var columns = map[string]int{
	"version": 1, "subscriptions": 8, "plans": 2, "planLimits": 3, "domains": 9, "aliases": 4, "mail": 10, "forwards": 2,
	"mailAliases": 2, "autoresponders": 4, "catchAll": 2, "databases": 6, "databaseSizes": 2, "databaseUsers": 7,
	"mysqlUsers": 3, "grants": 22, "zones": 6, "records": 6, "certificates": 3, "certificateKeys": 2, "ftpUsers": 3,
	"pgVersion": 1, "pgDatabases": 2, "pgPasswords": 1, "pgRoleHashes": 2,
}

// pageRows are the queries asked a page at a time, by their first column,
// an ID, with how many rows a page holds: their answers could pass what is
// kept of one, a certificate or a key in PEM for every domain, or every
// zone's records.
var pageRows = map[string]int{"records": 10000, "certificates": 1000, "certificateKeys": 1000}

// queryOutput is the most of an answer the importer keeps. An answer that
// fills it fails, rather than coming back without its last rows.
var queryOutput = remote.MaxOutput

// PostgresQueries are what the importer asks the PostgreSQL server Plesk
// runs, as postgres through psql, by name: only when Plesk keeps a
// PostgreSQL database on the server itself.
var PostgresQueries = map[string]string{
	"pgVersion":   "SHOW server_version",
	"pgDatabases": "SELECT datname, pg_database_size(datname) FROM pg_database WHERE NOT datistemplate ORDER BY datname",
	// The roles whose passwords come over as the hashes PostgreSQL keeps,
	// without reading those while the source is scanned.
	"pgPasswords": "SELECT rolname FROM pg_authid WHERE rolcanlogin AND NOT rolsuper AND (rolpassword LIKE 'SCRAM-SHA-256$%' OR rolpassword LIKE 'md5%') " +
		"ORDER BY rolname",
	"pgRoleHashes": "SELECT rolname, rolpassword FROM pg_authid WHERE rolcanlogin AND NOT rolsuper AND rolpassword IS NOT NULL ORDER BY rolname",
}

// scanQueries are the queries a read asks, in order; certificateKeys is
// asked only for the secrets.
var scanQueries = []string{"version", "subscriptions", "plans", "planLimits", "domains", "aliases", "mail", "forwards", "mailAliases",
	"autoresponders", "catchAll", "databases", "databaseSizes", "databaseUsers", "mysqlUsers", "grants", "zones", "records",
	"certificates", "ftpUsers"}

// queryWhat is what each of scanQueries reads, for the plan when it can't.
var queryWhat = map[string]string{
	"version": "database server's version", "plans": "service plans", "planLimits": "service plans' limits", "aliases": "domain aliases",
	"mail": "mail accounts", "forwards": "mail forwarding", "mailAliases": "mail aliases", "autoresponders": "automatic replies",
	"catchAll": "catch-all addresses", "databases": "databases", "databaseSizes": "databases' sizes", "databaseUsers": "database users",
	"mysqlUsers": "MySQL users", "grants": "MySQL grants", "zones": "DNS zones", "records": "DNS records", "certificates": "certificates",
	"ftpUsers": "FTP users",
}

// ErrNotPlesk is what a scan of a server that isn't Plesk answers.
var ErrNotPlesk = i18n.Define("migration.not_plesk", http.StatusUnprocessableEntity,
	"{host} doesn't look like a Plesk server: {reason}. Choose another kind of source, such as any server over SSH.")

func init() {
	source.Register(source.Source{
		Name: Name, Title: "Plesk",
		Description: "Subscriptions, sites, databases, mail, DNS zones, scheduled tasks, certificates and FTP users from a Plesk server, read over SSH as root.",
		Reaches:     []source.Reach{source.ReachSSH},
		Open: func(ctx context.Context, env source.Env) (hooks.Importer, error) {
			if env.Session == nil || env.Settings.SSH == nil {
				return nil, fmt.Errorf("a Plesk server is read over SSH")
			}
			return &Importer{env: env, s: env.Session}, nil
		},
	})
}

// Importer reads a Plesk server.
type Importer struct {
	env      source.Env
	s        *remote.Session
	htaccess map[string]htaccess.Result
}

var (
	_ hooks.Importer          = (*Importer)(nil)
	_ source.SecretReader     = (*Importer)(nil)
	_ source.HtaccessReporter = (*Importer)(nil)
)

// Htaccess implements source.HtaccessReporter.
func (im *Importer) Htaccess() map[string]htaccess.Result { return im.htaccess }

// log says what the importer couldn't read beyond what the plan says,
// such as a password that doesn't decrypt, with the migration it is for.
func (im *Importer) log() *slog.Logger {
	return slog.Default().With("source", Name, "migration", string(im.env.Migration))
}

// subscription is a subscription: its main domain, its system user when it
// has hosting, and the customer who owns it, by login and name.
type subscription struct {
	id                       int64
	domain, htype            string
	login, home              string
	customer, contact, email string
}

type domain struct {
	id, webspace, parent, cert int64
	name, htype, root, handler string
	php                        bool
}

type alias struct {
	name      string
	domain    int64
	web, mail bool
}

type mailAccount struct {
	id, domain               int64
	name, pwType, password   string
	postbox, redirect, group bool
	quota                    int64
	redirAddr                string
}

type vacation struct {
	mail                 int64
	subject, body, until string
}

type database struct {
	id, domain, server int64
	name, engine, host string
}

// dbUser is a database user Plesk made: of one database, or, without one,
// of every database of a subscription's domain on a database server.
type dbUser struct {
	login                        string
	db, domain, server           int64
	pwType, password, serverType string
}

type mysqlUser struct{ user, host, hash string }

type grant struct {
	user, host, db string
	privileges     []string
}

type zone struct {
	id        int64
	name, typ string
	ttl       uint32
	status    int64
}

type ftpUser struct {
	login, home string
	domain      int64
}

// site is a site of a subscription, where its files are on the source.
type site struct {
	key, domain, user, home string
	sub                     int64
	aliases                 []string
	docroot, php            string
	runsPHP                 bool
	cert                    int64
	// dir is what is copied, and root the document root within it.
	dir, root string
	exclude   []string
	// outside says dir isn't within the subscription's home on the source,
	// as written or once links are followed when it was read, so the plan
	// says the site comes over without its files. The copy doesn't rely on
	// it: it reads as the subscription's own user.
	outside bool
}

// server is what the importer read of a Plesk server.
type server struct {
	version             Version
	hostname, osName    string
	dbEngine, dbVersion string
	handlers            map[string]string
	subs                []subscription
	plans               map[int64]string
	limits              map[string]map[string]string
	domains             []domain
	byID                map[int64]domain
	aliases             []alias
	mail                []mailAccount
	forwards            map[int64][]string
	mailAliases         map[int64][]string
	vacations           []vacation
	catchAll            map[int64]string
	databases           []database
	dbSizes             map[string]int64
	dbUsers             []dbUser
	mysqlUsers          []mysqlUser
	grants              []grant
	zones               []zone
	records             map[int64][]Record
	certs               map[int64][]byte
	ftp                 []ftpUser
	crons               map[string][]byte
	configs             map[string][]byte
	htaccess            map[string][]htaccess.File
	// What a scan read of the PostgreSQL server Plesk runs, or why it
	// couldn't: its version, its databases' sizes and the roles whose
	// passwords it keeps as hashes that come over.
	pgVersion   string
	pgSizes     map[string]int64
	pgPasswords map[string]bool
	pgError     error
	// locked are the system and FTP users who can't sign in with a
	// password on the Plesk server: locked, or without one.
	locked map[string]bool
	// resolved is where the homes and sites' directories led on the
	// source when it was read, links followed.
	resolved map[string]string
	sizes    map[string]int64
	phpRoots map[string]bool
	warnings []hooks.ImportWarning
}

// warn adds a warning to the plan, made one line an inventory takes
// whatever the source put in it, such as a directory's name.
func (srv *server) warn(item, format string, args ...any) {
	msg := warningText(fmt.Sprintf(format, args...))
	if msg == "" {
		return
	}
	if item != "" && !capabilities.ValidItemKey(item) {
		item = ""
	}
	srv.warnings = append(srv.warnings, hooks.ImportWarning{Item: item, Message: msg})
}

// query asks Plesk's database one of Queries through plesk db, a page at a
// time for those of pageRows.
func (im *Importer) query(ctx context.Context, name string) ([][]string, error) {
	n := pageRows[name]
	if n == 0 {
		out, err := im.ask(ctx, Queries[name])
		if err != nil {
			return nil, err
		}
		return source.ParseTSV(out, columns[name]), nil
	}
	var rows [][]string
	for after := int64(0); ; {
		out, err := im.ask(ctx, fmt.Sprintf(Queries[name], after, n))
		if err != nil {
			return nil, err
		}
		rows = append(rows, source.ParseTSV(out, columns[name])...)
		// A page of fewer lines than it holds is the last; the next starts
		// after the ID its last line begins with, which has to move on.
		if bytes.Count(out, []byte{'\n'}) < n {
			return rows, nil
		}
		body := bytes.TrimSuffix(out, []byte{'\n'})
		id, _, _ := bytes.Cut(body[bytes.LastIndexByte(body, '\n')+1:], []byte{'\t'})
		last := num(string(id))
		if last <= after {
			return nil, fmt.Errorf("the %s don't read a page at a time: a page's last ID isn't past %d", name, after)
		}
		after = last
	}
}

func (im *Importer) ask(ctx context.Context, statement string) ([]byte, error) {
	return im.s.OutputUpTo(ctx, queryOutput, pleskBin, "db", "-B", "-N", "-e", statement)
}

// pgQuery asks the PostgreSQL server Plesk runs one of PostgresQueries, as
// its postgres user, who signs in over its socket.
func (im *Importer) pgQuery(ctx context.Context, name string) ([][]string, error) {
	out, err := im.s.OutputUpTo(ctx, queryOutput, runuserBin, "-u", "postgres", "--", psqlBin, "-XAt", "-F", "\t", "-d", "postgres", "-c", PostgresQueries[name])
	if err != nil {
		return nil, err
	}
	return source.ParseTSV(out, columns[name]), nil
}

func (im *Importer) host() string {
	if im.env.Settings.SSH != nil {
		return im.env.Settings.SSH.Host
	}
	return ""
}

// read reads what the importer needs of the server; full adds what only a
// scan needs: sizes, .htaccess files, which sites run PHP, which database
// WordPress uses, which users' passwords are locked and what the scan says
// of PostgreSQL.
func (im *Importer) read(ctx context.Context, full bool) (*server, error) {
	srv := &server{dbSizes: map[string]int64{}, sizes: map[string]int64{}, plans: map[int64]string{}, limits: map[string]map[string]string{},
		byID: map[int64]domain{}, forwards: map[int64][]string{}, mailAliases: map[int64][]string{}, catchAll: map[int64]string{},
		records: map[int64][]Record{}, certs: map[int64][]byte{}, handlers: map[string]string{}, pgSizes: map[string]int64{},
		pgPasswords: map[string]bool{}, locked: map[string]bool{}}
	out, err := im.s.Output(ctx, pleskBin, "version")
	if err != nil {
		var exit *remote.ExitError
		if errors.As(err, &exit) {
			return nil, ErrNotPlesk.New("host", im.host(), "reason", "plesk version didn't run: "+oneLine(string(exit.Stderr), 200))
		}
		return nil, err
	}
	v, ok := ParseVersion(out)
	if !ok {
		return nil, ErrNotPlesk.New("host", im.host(), "reason", "plesk version doesn't name a Plesk release")
	}
	srv.version = v
	basics, err := im.s.ReadFiles(ctx, []string{"/etc/hostname", "/etc/os-release"})
	if err != nil {
		return nil, err
	}
	srv.hostname = strings.TrimSpace(string(basics["/etc/hostname"]))
	srv.osName = source.ParseOSRelease(basics["/etc/os-release"])["PRETTY_NAME"]
	if out, err := im.s.Output(ctx, pleskBin, "bin", "php_handler", "--list"); err == nil {
		srv.handlers = ParsePHPHandlers(out)
	} else {
		srv.warn("", "Plesk's PHP handlers couldn't be listed, so sites' PHP versions come from their handlers' names: %v", err)
	}

	rows := map[string][][]string{}
	for _, name := range scanQueries {
		r, err := im.query(ctx, name)
		switch {
		case err == nil:
			rows[name] = r
		case name == "subscriptions" && !errors.Is(err, remote.ErrOutputCut):
			return nil, ErrNotPlesk.New("host", im.host(), "reason", "its subscriptions can't be read: "+oneLine(err.Error(), 300))
		case name == "subscriptions" || name == "domains":
			// Everything else hangs on the subscriptions and their domains.
			return nil, fmt.Errorf("reading Plesk's %s: %w", name, err)
		default:
			srv.warn("", "Plesk's %s couldn't be read, and what depends on that may not come over: %v", queryWhat[name], err)
		}
	}
	// Plesk's own database server is MySQL's or MariaDB's, which says
	// which in its version.
	srv.dbEngine = "mysql"
	if r := rows["version"]; len(r) > 0 {
		srv.dbVersion = r[0][0]
		if strings.Contains(strings.ToLower(r[0][0]), "mariadb") {
			srv.dbEngine = "mariadb"
		}
	}
	for _, r := range rows["subscriptions"] {
		srv.subs = append(srv.subs, subscription{id: num(r[0]), domain: strings.ToLower(r[1]), htype: r[2], login: r[3], home: cleanAbs(r[4]),
			customer: strings.TrimSpace(r[5]), contact: oneLine(r[6], 200), email: strings.TrimSpace(r[7])})
	}
	for _, r := range rows["plans"] {
		srv.plans[num(r[0])] = r[1]
	}
	for _, r := range rows["planLimits"] {
		if srv.limits[r[0]] == nil {
			srv.limits[r[0]] = map[string]string{}
		}
		srv.limits[r[0]][r[1]] = r[2]
	}
	for _, r := range rows["domains"] {
		d := domain{id: num(r[0]), name: strings.ToLower(r[1]), webspace: num(r[2]), parent: num(r[3]), htype: r[4], root: cleanAbs(r[5]),
			php: flag(r[6]), handler: r[7], cert: num(r[8])}
		srv.domains = append(srv.domains, d)
		srv.byID[d.id] = d
	}
	for _, r := range rows["aliases"] {
		srv.aliases = append(srv.aliases, alias{name: strings.ToLower(r[0]), domain: num(r[1]), web: flag(r[2]), mail: flag(r[3])})
	}
	for _, r := range rows["mail"] {
		srv.mail = append(srv.mail, mailAccount{id: num(r[0]), name: strings.ToLower(r[1]), domain: num(r[2]), postbox: flag(r[3]), quota: num(r[4]),
			pwType: r[5], password: r[6], redirect: flag(r[7]), redirAddr: strings.ToLower(strings.TrimSpace(r[8])), group: flag(r[9])})
	}
	for _, r := range rows["forwards"] {
		srv.forwards[num(r[0])] = append(srv.forwards[num(r[0])], strings.ToLower(strings.TrimSpace(r[1])))
	}
	for _, r := range rows["mailAliases"] {
		srv.mailAliases[num(r[0])] = append(srv.mailAliases[num(r[0])], strings.ToLower(strings.TrimSpace(r[1])))
	}
	for _, r := range rows["autoresponders"] {
		srv.vacations = append(srv.vacations, vacation{mail: num(r[0]), subject: r[1], body: r[2], until: r[3]})
	}
	for _, r := range rows["catchAll"] {
		if addr := CatchAll(r[1]); addr != "" {
			srv.catchAll[num(r[0])] = addr
		}
	}
	for _, r := range rows["databases"] {
		srv.databases = append(srv.databases, database{id: num(r[0]), name: r[1], engine: strings.ToLower(r[2]), domain: num(r[3]),
			server: num(r[4]), host: r[5]})
	}
	for _, r := range rows["databaseSizes"] {
		srv.dbSizes[r[0]] = num(r[1])
	}
	for _, r := range rows["databaseUsers"] {
		srv.dbUsers = append(srv.dbUsers, dbUser{login: r[0], db: num(r[1]), pwType: r[2], password: r[3], domain: num(r[4]),
			server: num(r[5]), serverType: strings.ToLower(r[6])})
	}
	for _, r := range rows["mysqlUsers"] {
		srv.mysqlUsers = append(srv.mysqlUsers, mysqlUser{user: r[0], host: r[1], hash: r[2]})
	}
	for _, r := range rows["grants"] {
		db, ok := unescapeDB(r[2])
		if !ok {
			srv.warn("", "%s@%s has a grant on the pattern %s, which doesn't come over", r[0], r[1], r[2])
			continue
		}
		srv.grants = append(srv.grants, grant{user: r[0], host: r[1], db: db, privileges: Privileges(r[3:])})
	}
	for _, r := range rows["zones"] {
		srv.zones = append(srv.zones, zone{id: num(r[0]), name: strings.TrimSuffix(strings.ToLower(r[1]), "."), ttl: ZoneTTL(num(r[2]), num(r[3])),
			typ: r[4], status: num(r[5])})
	}
	for _, r := range rows["records"] {
		id := num(r[1])
		srv.records[id] = append(srv.records[id], Record{Type: r[2], Host: r[3], Value: r[4], Opt: r[5]})
	}
	for _, r := range rows["certificates"] {
		srv.certs[num(r[0])] = []byte(r[2])
	}
	for _, r := range rows["ftpUsers"] {
		srv.ftp = append(srv.ftp, ftpUser{login: r[0], home: cleanAbs(r[1]), domain: num(r[2])})
	}

	// Each subscription's system user's crontab, wherever this
	// distribution's cron keeps them.
	var cronPaths []string
	for _, s := range srv.subs {
		if source.ValidUser(s.login) {
			for _, dir := range cronDirs {
				cronPaths = append(cronPaths, dir+"/"+s.login)
			}
		}
	}
	crons, err := im.s.ReadFiles(ctx, cronPaths)
	if err != nil {
		return nil, err
	}
	srv.crons = map[string][]byte{}
	for _, dir := range cronDirs {
		for p, data := range crons {
			if user, ok := strings.CutPrefix(p, dir+"/"); ok && !strings.Contains(user, "/") && srv.crons[user] == nil {
				srv.crons[user] = data
			}
		}
	}
	if err := im.resolveSites(ctx, srv); err != nil {
		return nil, err
	}
	if !full {
		return srv, nil
	}
	im.readLocked(ctx, srv)
	if slices.ContainsFunc(srv.databases, func(d database) bool { return d.engine == enginePostgres && localDB(d.host) }) {
		im.readPostgres(ctx, srv)
	}
	if err := im.readSites(ctx, srv); err != nil {
		return nil, err
	}
	return srv, nil
}

// readLocked reads which of the subscriptions' system users and FTP users
// can't sign in with a password, locked or without one, from the start of
// each one's line of the shadow file: what grep prints is the user's name
// and that mark alone, so no hash is read while the source is scanned. A
// shadow file that can't be read says nothing, and the copy logs whose
// password it couldn't bring.
func (im *Importer) readLocked(ctx context.Context, srv *server) {
	var users []string
	for _, s := range srv.subs {
		users = append(users, s.login)
	}
	for _, u := range srv.ftp {
		users = append(users, u.login)
	}
	users = slices.DeleteFunc(users, func(u string) bool { return !source.ValidUser(u) })
	slices.Sort(users)
	users = slices.Compact(users)
	for start := 0; start < len(users); start += 200 {
		batch := users[start:min(start+200, len(users))]
		for i, u := range batch {
			batch[i] = regexp.QuoteMeta(u)
		}
		res, err := im.s.Run(ctx, grepBin, "-o", "-E", lockedPattern(batch), "--", shadowFile)
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(res.Stdout), "\n") {
			if user, mark, ok := strings.Cut(line, ":"); ok && (mark == "!" || mark == "*" || mark == ":") {
				srv.locked[user] = true
			}
		}
	}
}

// lockedPattern matches the start of the shadow file's line of one of
// users, written as patterns, up to the mark of a password that is locked,
// ! or *, or that isn't there, the next colon; never the hash itself.
func lockedPattern(users []string) string {
	return "^(" + strings.Join(users, "|") + "):([!*]|:)"
}

// readPostgres reads what a scan says of the PostgreSQL server Plesk runs
// on the server itself: its version, its databases' sizes and which roles'
// passwords it keeps as hashes that come over. A server that can't be read
// leaves its databases behind, and the plan says why.
func (im *Importer) readPostgres(ctx context.Context, srv *server) {
	rows, err := im.pgQuery(ctx, "pgVersion")
	if err == nil && (len(rows) == 0 || pgMajor(rows[0][0]) == "") {
		err = errors.New("it doesn't say which version it runs")
	}
	if err != nil {
		srv.pgError = err
		return
	}
	srv.pgVersion = rows[0][0]
	if rows, err := im.pgQuery(ctx, "pgDatabases"); err == nil {
		for _, r := range rows {
			srv.pgSizes[r[0]] = num(r[1])
		}
	}
	if rows, err := im.pgQuery(ctx, "pgPasswords"); err == nil {
		for _, r := range rows {
			srv.pgPasswords[r[0]] = true
		}
	}
}

// cleanAbs is an absolute path cleaned, or nothing for one that isn't.
func cleanAbs(p string) string {
	p = strings.TrimSpace(p)
	if !path.IsAbs(p) || strings.ContainsAny(p, "\n\r\x00") {
		return ""
	}
	return path.Clean(p)
}

// resolveSites follows the links on the way to each site's directory and
// its subscription's home on the source, so the plan leaves out the files
// of a site whose directory leads out of its home. What keeps a copy to
// the subscription's own files is that it reads them as the
// subscription's own user (Transfers).
func (im *Importer) resolveSites(ctx context.Context, srv *server) error {
	var paths []string
	for _, s := range srv.sites() {
		paths = append(paths, s.home, s.dir)
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	srv.resolved = map[string]string{}
	for start := 0; start < len(paths); start += 200 {
		batch := paths[start:min(start+200, len(paths))]
		out, err := im.s.Resolve(ctx, batch...)
		if err != nil {
			return fmt.Errorf("following the links to the sites' directories: %w", err)
		}
		for i, p := range batch {
			srv.resolved[p] = out[i]
		}
	}
	return nil
}

// readSites reads what a scan needs of the sites' files: their sizes, the
// mail's, which run PHP, their .htaccess files and WordPress's settings.
func (im *Importer) readSites(ctx context.Context, srv *server) error {
	sites := slices.DeleteFunc(srv.sites(), func(s site) bool { return s.outside })
	var roots, sized []string
	for _, s := range sites {
		roots = append(roots, s.docroot)
		sized = append(sized, s.dir)
	}
	for _, m := range srv.mail {
		if dir, ok := srv.maildir(m); ok && m.postbox {
			sized = append(sized, dir)
		}
	}
	srv.phpRoots, srv.configs, srv.htaccess = map[string]bool{}, map[string][]byte{}, map[string][]htaccess.File{}
	for start := 0; start < len(sized); start += 200 {
		res, err := im.s.Run(ctx, append([]string{"/usr/bin/du", "-sb"}, sized[start:min(start+200, len(sized))]...)...)
		if err != nil {
			return err
		}
		for p, n := range source.ParseDu(res.Stdout) {
			srv.sizes[p] = n
		}
	}
	for start := 0; start < len(roots); start += 100 {
		batch := roots[start:min(start+100, len(roots))]
		res, err := im.s.Run(ctx, slices.Concat([]string{"/usr/bin/find"}, batch, []string{"-maxdepth", "2", "-type", "f", "-name", "*.php", "-print0"})...)
		if err != nil {
			return err
		}
		for _, p := range source.ParseFind0(res.Stdout) {
			for _, r := range batch {
				if strings.HasPrefix(p, r+"/") {
					srv.phpRoots[r] = true
				}
			}
		}
		res, err = im.s.Run(ctx, slices.Concat([]string{"/usr/bin/find"}, batch, []string{"-maxdepth", "4", "-type", "f", "-name", ".htaccess", "-size", "-256k", "-print0"})...)
		if err != nil {
			return err
		}
		found := source.ParseFind0(res.Stdout)
		var configs []string
		for _, r := range batch {
			configs = append(configs, r+"/wp-config.php")
		}
		read, err := im.s.ReadFiles(ctx, append(found, configs...))
		if err != nil {
			return err
		}
		for p, data := range read {
			if path.Base(p) == "wp-config.php" {
				srv.configs[path.Dir(p)] = data
				continue
			}
			for _, s := range sites {
				if !strings.HasPrefix(p, s.docroot+"/") || nestedIn(p, s, sites) {
					continue
				}
				srv.htaccess[s.key] = append(srv.htaccess[s.key], htaccess.File{Path: strings.TrimPrefix(p, s.docroot+"/"), Data: data})
			}
		}
	}
	return nil
}

// nestedIn reports whether p belongs to another site whose document root
// is inside s's.
func nestedIn(p string, s site, sites []site) bool {
	for _, o := range sites {
		if o.key != s.key && strings.HasPrefix(o.docroot, s.docroot+"/") && strings.HasPrefix(p, o.docroot+"/") {
			return true
		}
	}
	return false
}

// webspace is the subscription a domain belongs to: a subdomain's parent's,
// an additional domain's, or the domain's own when it is one.
func (srv *server) webspace(id int64) int64 {
	for range 8 {
		d, ok := srv.byID[id]
		switch {
		case !ok:
			return 0
		case d.parent != 0:
			id = d.parent
		case d.webspace != 0:
			return d.webspace
		default:
			return d.id
		}
	}
	return 0
}

func (srv *server) sub(id int64) (subscription, bool) {
	i := slices.IndexFunc(srv.subs, func(s subscription) bool { return s.id == id })
	if i < 0 {
		return subscription{}, false
	}
	return srv.subs[i], true
}

// maildir is a mail account's Maildir on the source.
func (srv *server) maildir(m mailAccount) (string, bool) {
	d, ok := srv.byID[m.domain]
	if !ok || !capabilities.ValidDNSName(d.name) || m.name == "" || strings.ContainsAny(m.name, "/\x00") || m.name == "." || m.name == ".." {
		return "", false
	}
	return path.Join(mailDir, d.name, m.name, "Maildir"), true
}

func (srv *server) address(m mailAccount) string {
	d, ok := srv.byID[m.domain]
	if !ok {
		return ""
	}
	return m.name + "@" + d.name
}

// within reports whether p is below dir.
func within(p, dir string) bool { return strings.HasPrefix(p, dir+"/") }

// webRootNames are document roots whose parent holds the rest of an app,
// such as Laravel's public, so the parent is copied.
var webRootNames = []string{"public", "web", "htdocs", "www", "html", "webroot"}

// sites lists the sites of every subscription: its main domain, its
// additional domains and its subdomains with hosting, with where their
// files are.
func (srv *server) sites() []site {
	var out []site
	for _, d := range srv.domains {
		if d.htype != "vrt_hst" || d.root == "" {
			continue
		}
		sub, ok := srv.sub(srv.webspace(d.id))
		if !ok || sub.login == "" || sub.home == "" {
			continue
		}
		s := site{key: source.Key(capabilities.ItemSite, d.name), domain: d.name, user: sub.login, home: sub.home, sub: sub.id,
			docroot: d.root, runsPHP: d.php, cert: d.cert}
		if d.php {
			s.php = HandlerVersion(d.handler, srv.handlers)
		}
		for _, a := range srv.aliases {
			if a.domain == d.id && a.web && a.name != d.name && capabilities.ValidDNSName(a.name) {
				s.aliases = append(s.aliases, a.name)
			}
		}
		out = append(out, s)
	}
	for i := range out {
		s := &out[i]
		s.dir, s.root = s.docroot, ""
		parent, base := path.Dir(s.docroot), path.Base(s.docroot)
		if slices.Contains(webRootNames, base) && within(parent, s.home) && !isRoot(parent, out) {
			s.dir, s.root = parent, base
		}
		s.outside = !srv.confined(s.dir, s.home)
		for _, o := range out {
			if o.key != s.key && strings.HasPrefix(o.docroot, s.dir+"/") {
				s.exclude = append(s.exclude, "/"+strings.TrimPrefix(o.docroot, s.dir+"/")+"/")
			}
		}
	}
	return out
}

// confined reports whether dir is within home on the source, as written
// and where links led when they were followed.
func (srv *server) confined(dir, home string) bool {
	if !within(dir, home) {
		return false
	}
	if srv.resolved == nil {
		return true
	}
	h, okHome := srv.resolved[home]
	d, okDir := srv.resolved[dir]
	return okHome && okDir && d == h+strings.TrimPrefix(dir, home)
}

func isRoot(p string, sites []site) bool {
	return slices.ContainsFunc(sites, func(s site) bool { return s.docroot == p })
}

// Scan implements hooks.Importer.
func (im *Importer) Scan(ctx context.Context) (*hooks.ImportInventory, error) {
	srv, err := im.read(ctx, true)
	if err != nil {
		return nil, err
	}
	inv, reports := srv.inventory()
	im.htaccess = reports
	return inv, nil
}

// planKey is the key of a service plan's plan.
func planKey(name string) string {
	return source.Key(capabilities.ItemPlan, strings.Join(strings.Fields(strings.ToLower(name)), "-"))
}

type keeper func(*[]capabilities.ArchiveItem, capabilities.ArchiveItem) bool

// adminLogin is the login of Plesk's administrator, whose own
// subscriptions it is the customer of.
const adminLogin = "admin"

// accountName names the account of a subscription without hosting, which
// has no system user to be named after: its customer's login, when that is
// a name an account of the source can have that no other account has, or
// its domain's letters and digits.
func accountName(sub subscription, taken map[string]bool) string {
	if c := sub.customer; c != "" && c != adminLogin && !taken[c] && (capabilities.ArchivedAccount{Slug: c}).ValidateSource() == nil {
		return c
	}
	base := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, sub.domain)
	if base == "" {
		base = "subscription" + strconv.FormatInt(sub.id, 10)
	}
	base = base[:min(len(base), 16)]
	name := base
	for i := 2; taken[name]; i++ {
		suffix := strconv.Itoa(i)
		name = base[:min(len(base), 16-len(suffix))] + suffix
	}
	return name
}

// displayName is what an account is called: the name of the customer who
// owns the subscription, or its domain for the administrator's own.
func displayName(sub subscription) string {
	if sub.customer == adminLogin || sub.contact == "" {
		return oneLine(sub.domain, 200)
	}
	return sub.contact
}

// clashes are the names a MySQL database or user shares with a PostgreSQL
// one on Plesk. Items go by name, so each comes over as MySQL's alone.
type clashes struct{ databases, users map[string]bool }

func (srv *server) clashes() clashes {
	dbs, users := map[string]map[string]bool{}, map[string]map[string]bool{}
	add := func(set map[string]map[string]bool, name, engine string) {
		if set[name] == nil {
			set[name] = map[string]bool{}
		}
		set[name][engine] = true
	}
	for _, d := range srv.databases {
		if localDB(d.host) {
			add(dbs, d.name, d.engine)
		}
	}
	for _, u := range srv.dbUsers {
		add(users, u.login, srv.engineOf(u))
	}
	both := func(set map[string]map[string]bool) map[string]bool {
		out := map[string]bool{}
		for name, engines := range set {
			out[name] = engines[engineMySQL] && engines[enginePostgres]
		}
		return out
	}
	return clashes{databases: both(dbs), users: both(users)}
}

// inventory turns what was read into the inventory's accounts and items.
func (srv *server) inventory() (*hooks.ImportInventory, map[string]htaccess.Result) {
	inv := &hooks.ImportInventory{Source: capabilities.ArchiveSource{Product: Name, Version: srv.version.Number, Hostname: hostname(srv.hostname)}}
	reports := map[string]htaccess.Result{}
	keys := map[string]bool{}
	keep := func(list *[]capabilities.ArchiveItem, it capabilities.ArchiveItem) bool {
		if keys[it.Key] {
			return false
		}
		if err := it.Validate(); err != nil {
			srv.warn("", "%s doesn't come over: %v", it.Title, err)
			return false
		}
		keys[it.Key] = true
		*list = append(*list, it)
		return true
	}
	plans := map[string]string{}
	var planNames []string
	for _, name := range srv.plans {
		planNames = append(planNames, name)
	}
	slices.Sort(planNames)
	for _, name := range slices.Compact(planNames) {
		it := capabilities.ArchiveItem{Type: capabilities.ItemPlan, Key: planKey(name), Title: name,
			Plan: &capabilities.PlanItem{Name: name, Limits: PlanLimits(srv.limits[name])}}
		if keep(&inv.Items, it) {
			plans[name] = it.Key
		}
	}
	sites := srv.sites()
	for _, d := range srv.domains {
		if d.htype == "std_fwd" || d.htype == "frm_fwd" {
			srv.warn("", "%s forwards visitors to another address on Plesk, which doesn't come over; publish a redirect for it here", d.name)
		}
	}
	clash := srv.clashes()
	taken := map[string]bool{}
	for _, sub := range srv.subs {
		if sub.login != "" {
			taken[sub.login] = true
		}
	}
	for _, sub := range srv.subs {
		// A subscription without hosting, such as one for mail alone, has
		// no system user to name its account after.
		name := sub.login
		if name == "" {
			name = accountName(sub, taken)
		}
		acct := hooks.ImportAccount{Account: capabilities.ArchivedAccount{Slug: name, Name: displayName(sub), Plan: plans[srv.plans[sub.id]]}}
		if capabilities.ValidEmail(sub.email) {
			acct.Account.Email = sub.email
		}
		if err := acct.Account.ValidateSource(); err != nil {
			srv.warn("", "The subscription %s doesn't come over: %v", sub.domain, err)
			continue
		}
		items := &acct.Items
		dbs := srv.databaseItems(sub, clash, items, keep)
		srv.databaseUsers(sub, dbs, clash, items, keep)
		for _, s := range sites {
			if s.sub == sub.id {
				srv.siteItem(s, dbs, items, keep, reports)
			}
		}
		srv.mailItems(sub, items, keep)
		srv.zoneItems(sub, items, keep)
		if sub.login != "" {
			srv.cronItems(sub, sites, items, keep)
			srv.sftpItems(sub, items, keep)
		}
		if len(acct.Items) == 0 {
			srv.warn("", "The subscription %s has no hosting on Plesk, and no mail, databases or zones that come over, so it doesn't come over", sub.domain)
			continue
		}
		taken[name] = true
		capabilities.SortItems(acct.Items)
		inv.Accounts = append(inv.Accounts, acct)
	}
	inv.Warnings = srv.warnings
	if len(inv.Warnings) > 500 {
		inv.Warnings = inv.Warnings[:500]
	}
	return inv, reports
}

func hostname(h string) string {
	h = strings.TrimSpace(h)
	if len(h) > 253 || strings.ContainsAny(h, " \t/") {
		return ""
	}
	return h
}

// majorMinor keeps a version's first two numbers, such as 10.6 of
// 10.6.18-MariaDB.
func majorMinor(v string) string {
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return ""
	}
	minor := strings.TrimRightFunc(parts[1], func(r rune) bool { return r < '0' || r > '9' })
	if _, err := strconv.Atoi(parts[0]); err != nil || minor == "" {
		return ""
	}
	return parts[0] + "." + minor
}

func engineVersion(engine, version string) string {
	if v := majorMinor(version); v != "" {
		return engine + " " + v
	}
	return engine
}

// localDB reports whether a database server Plesk names is the one it runs
// itself, which plesk db dump and the postgres user reach.
func localDB(host string) bool {
	return host == "" || host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// engineNames are the names of the database engines Plesk's data_bases
// table names that don't come over.
var engineNames = map[string]string{"mssql": "Microsoft SQL Server"}

func (srv *server) database(id int64) (database, bool) {
	i := slices.IndexFunc(srv.databases, func(d database) bool { return d.id == id })
	if i < 0 {
		return database{}, false
	}
	return srv.databases[i], true
}

// engineOf is the engine a database user is of: its database's, or, for
// one of every database of a subscription, its database server's.
func (srv *server) engineOf(u dbUser) string {
	if u.db != 0 {
		d, _ := srv.database(u.db)
		return d.engine
	}
	return u.serverType
}

// localDatabase reports whether Plesk keeps a database of that name on the
// server itself, of PostgreSQL or of MySQL as the engine an item names.
func (srv *server) localDatabase(name, engine string) bool {
	return slices.ContainsFunc(srv.databases, func(d database) bool {
		return d.name == name && localDB(d.host) && (d.engine == enginePostgres) == (engine == enginePostgres)
	})
}

// localUser reports whether a database user is of a database server Plesk
// runs on the server itself, whose users come over.
func (srv *server) localUser(u dbUser) bool {
	engine := srv.engineOf(u)
	return slices.ContainsFunc(srv.databases, func(d database) bool {
		return (d.id == u.db || u.db == 0 && d.server == u.server) && d.engine == engine && localDB(d.host)
	})
}

// databaseItems adds a subscription's databases on the Plesk server
// itself, MySQL's or MariaDB's and PostgreSQL's, and returns the engine of
// each that came over, by its name.
func (srv *server) databaseItems(sub subscription, clash clashes, items *[]capabilities.ArchiveItem, keep keeper) map[string]string {
	out := map[string]string{}
	for _, d := range srv.databases {
		if srv.webspace(d.domain) != sub.id {
			continue
		}
		switch {
		case d.engine != engineMySQL && d.engine != enginePostgres:
			engine := engineNames[d.engine]
			if engine == "" {
				engine = oneLine(d.engine, 40)
			}
			srv.warn("", "The %s database %s doesn't come over: only MySQL, MariaDB and PostgreSQL databases are copied from Plesk", engine, d.name)
			continue
		case !localDB(d.host):
			srv.warn("", "The database %s is on the database server %s, not on the Plesk server, so it doesn't come over; copy it from there", d.name, d.host)
			continue
		case d.engine == enginePostgres && clash.databases[d.name]:
			srv.warn("", "The PostgreSQL database %s has the name of a MySQL database, so it doesn't come over; copy it by hand", d.name)
			continue
		case d.engine == enginePostgres && srv.pgError != nil:
			srv.warn("", "The PostgreSQL database %s doesn't come over: PostgreSQL on the Plesk server can't be read as its postgres user: %v", d.name, srv.pgError)
			continue
		}
		it := capabilities.ArchiveItem{Type: capabilities.ItemDatabase, Key: source.Key(capabilities.ItemDatabase, d.name), Title: d.name}
		if d.engine == enginePostgres {
			v, engine := pgMajor(srv.pgVersion), enginePostgres
			if v != "" {
				engine += " " + v
			}
			it.Database = &capabilities.DatabaseItem{Engine: enginePostgres, Version: v, Name: d.name}
			it.Data = []capabilities.ItemData{{Name: "dump", Type: capabilities.ContentDatabase, Format: capabilities.FormatSQL, Engine: engine, SizeBytes: srv.pgSizes[d.name]}}
		} else {
			it.Database = &capabilities.DatabaseItem{Engine: srv.dbEngine, Version: majorMinor(srv.dbVersion), Name: d.name}
			it.Data = []capabilities.ItemData{{Name: "dump", Type: capabilities.ContentDatabase, Format: capabilities.FormatSQL,
				Engine: engineVersion(srv.dbEngine, srv.dbVersion), SizeBytes: srv.dbSizes[d.name]}}
		}
		if keep(items, it) {
			out[d.name] = d.engine
		}
	}
	return out
}

// databaseUsers adds the users of a subscription's databases that came
// over: each of one of them, and each Plesk lets use every one on its
// database server. A MySQL user comes with the grants MySQL keeps for it
// on those databases, or all of them when it keeps none there; a
// PostgreSQL role with all of them, as Plesk makes it their owner.
func (srv *server) databaseUsers(sub subscription, dbs map[string]string, clash clashes, items *[]capabilities.ArchiveItem, keep keeper) {
	for _, u := range srv.dbUsers {
		engine := srv.engineOf(u)
		var names []string
		if u.db != 0 {
			d, ok := srv.database(u.db)
			if !ok || srv.webspace(d.domain) != sub.id || dbs[d.name] != d.engine {
				continue
			}
			names = []string{d.name}
		} else {
			if srv.webspace(u.domain) != sub.id {
				continue
			}
			for _, d := range srv.databases {
				if d.server == u.server && d.engine == engine && srv.webspace(d.domain) == sub.id && dbs[d.name] == d.engine {
					names = append(names, d.name)
				}
			}
			if len(names) == 0 {
				srv.warn("", "The database user %s may use every database of %s on its database server on Plesk, and none of them comes over, so neither does it", u.login, sub.domain)
				continue
			}
		}
		if engine == enginePostgres && clash.users[u.login] {
			srv.warn("", "The PostgreSQL user %s has the name of a MySQL user, so it doesn't come over; make it again here", u.login)
			continue
		}
		var it *capabilities.DatabaseUserItem
		if engine == enginePostgres {
			it = &capabilities.DatabaseUserItem{Engine: enginePostgres, Username: u.login}
			for _, n := range names {
				it.Grants = append(it.Grants, capabilities.DatabaseGrant{Database: source.Key(capabilities.ItemDatabase, n), Privileges: []string{"ALL"}})
			}
		} else {
			it = srv.mysqlUser(u.login, names)
		}
		key := source.Key(capabilities.ItemDatabaseUser, u.login)
		if keep(items, capabilities.ArchiveItem{Type: capabilities.ItemDatabaseUser, Key: key, Title: u.login, DatabaseUser: it}) && !srv.passwordKnown(u, engine) {
			srv.warn(key, "The database user %s's password isn't kept in a form Racksail can carry over, so it gets a new one here; put that in the settings of what signs in as it", u.login)
		}
	}
}

// mysqlUser is a MySQL user of the databases names, from where MySQL lets
// it connect and what it grants it on them.
func (srv *server) mysqlUser(login string, names []string) *capabilities.DatabaseUserItem {
	it := &capabilities.DatabaseUserItem{Engine: srv.dbEngine, Username: login}
	for _, m := range srv.mysqlUsers {
		if m.user == login && m.host != "" && !slices.Contains(it.Hosts, m.host) {
			it.Hosts = append(it.Hosts, m.host)
		}
	}
	for _, g := range srv.grants {
		if g.user != login || !slices.Contains(names, g.db) || len(g.privileges) == 0 {
			continue
		}
		key := source.Key(capabilities.ItemDatabase, g.db)
		if !slices.ContainsFunc(it.Grants, func(x capabilities.DatabaseGrant) bool { return x.Database == key }) {
			it.Grants = append(it.Grants, capabilities.DatabaseGrant{Database: key, Privileges: g.privileges})
		}
	}
	if len(it.Grants) == 0 {
		for _, n := range names {
			it.Grants = append(it.Grants, capabilities.DatabaseGrant{Database: source.Key(capabilities.ItemDatabase, n), Privileges: []string{"ALL"}})
		}
	}
	return it
}

// passwordKnown reports whether a database user's password comes over: as
// the hash its engine keeps, when that is of a kind Racksail carries, or
// made from the password Plesk keeps of it.
func (srv *server) passwordKnown(u dbUser, engine string) bool {
	if passwordReadable(u.pwType, u.password) {
		return true
	}
	if engine == enginePostgres {
		return srv.pgPasswords[u.login]
	}
	return slices.ContainsFunc(srv.mysqlUsers, func(m mysqlUser) bool {
		_, ok := source.DatabaseHash(m.hash)
		return ok && m.user == u.login
	})
}

func (srv *server) siteItem(s site, dbs map[string]string, items *[]capabilities.ArchiveItem, keep keeper, reports map[string]htaccess.Result) {
	runtime, version := "static", ""
	if s.runsPHP || srv.phpRoots[s.docroot] {
		runtime, version = "php", s.php
	}
	it := capabilities.ArchiveItem{
		Type: capabilities.ItemSite, Key: s.key, Title: s.domain,
		Site: &capabilities.SiteItem{Domain: s.domain, Aliases: s.aliases, Root: s.root, Runtime: runtime, RuntimeVersion: version},
		Data: []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar, SizeBytes: srv.sizes[s.dir]}},
	}
	if s.outside {
		it.Data = nil
		srv.warn(s.key, "%s's files are in %s, which isn't within %s's home on the old server once its links are followed, so the site comes over without them; copy them by hand",
			s.domain, s.docroot, s.user)
	}
	if db := WordPressDatabase(srv.configs[s.docroot]); db != "" && dbs[db] != "" {
		it.Site.Databases = []string{source.Key(capabilities.ItemDatabase, db)}
	}
	if files := srv.htaccess[s.key]; len(files) > 0 {
		res := htaccess.Translate(files)
		// The password files its protected directories read come over from
		// the subscription's home alone, read as its own user.
		res.Home, res.User = s.home, s.user
		reports[s.key] = res
		if res.Apache {
			source.ReadsHtaccess(it.Site, version)
		}
		apache := 0
		for _, l := range res.Lines {
			switch {
			case l.Outcome == htaccess.Apache && apache < 3:
				apache++
				srv.warn(s.key, "%s: line %d of %s, %q, is something only Apache does, so the site runs on the Apache-compatible stack", s.domain, l.Line, l.File, l.Text)
			case l.Outcome == htaccess.Setting:
				srv.warn(s.key, "%s: %s sets %s for PHP, which PHP-FPM doesn't read there; set it in the site's PHP settings", s.domain, l.File, l.Value)
			}
		}
	}
	if cert, ok := ParseCertificate(srv.certs[s.cert]); ok && s.cert != 0 {
		ckey := source.Key(capabilities.ItemCertificate, s.domain)
		if cert.NotAfter.Before(time.Now()) {
			srv.warn(s.key, "%s's certificate expired on %s, so it doesn't come over; the edge obtains a new one once the domain points here", s.domain, cert.NotAfter.Format(time.DateOnly))
		} else if keep(items, capabilities.ArchiveItem{
			Type: capabilities.ItemCertificate, Key: ckey, Title: s.domain,
			Certificate: &capabilities.CertificateItem{Hosts: cert.Hosts, NotAfter: cert.NotAfter},
		}) {
			it.Site.Certificate = ckey
		}
	}
	keep(items, it)
}

// mailDomains are the domains of a subscription whose mail Plesk serves:
// those with mail accounts or a catch-all address.
func (srv *server) mailDomains(sub subscription) []domain {
	var out []domain
	for _, d := range srv.domains {
		if srv.webspace(d.id) != sub.id {
			continue
		}
		has := srv.catchAll[d.id] != "" || slices.ContainsFunc(srv.mail, func(m mailAccount) bool { return m.domain == d.id })
		if has {
			out = append(out, d)
		}
	}
	return out
}

func (srv *server) mailItems(sub subscription, items *[]capabilities.ArchiveItem, keep keeper) {
	domains := srv.mailDomains(sub)
	ids := map[int64]bool{}
	for _, d := range domains {
		ids[d.id] = true
		keep(items, capabilities.ArchiveItem{Type: capabilities.ItemMailDomain, Key: source.Key(capabilities.ItemMailDomain, d.name), Title: d.name,
			MailDomain: &capabilities.MailDomainItem{Domain: d.name, CatchAll: srv.catchAll[d.id]}})
		for _, a := range srv.aliases {
			if a.domain == d.id && a.mail {
				srv.warn("", "%s receives %s's mail on Plesk as its alias, which doesn't come over; add it as a mail domain here", a.name, d.name)
			}
		}
	}
	boxes := map[int64]string{}
	for _, m := range srv.mail {
		addr := srv.address(m)
		if !ids[m.domain] || !capabilities.ValidEmail(addr) {
			continue
		}
		if m.postbox {
			it := capabilities.ArchiveItem{Type: capabilities.ItemMailbox, Key: source.Key(capabilities.ItemMailbox, addr), Title: addr,
				Mailbox: &capabilities.MailboxItem{Address: addr, QuotaBytes: max(m.quota, 0)}}
			if dir, ok := srv.maildir(m); ok {
				it.Data = []capabilities.ItemData{{Name: "mail", Type: capabilities.ContentMailbox, Format: capabilities.FormatMaildir, SizeBytes: srv.sizes[dir]}}
			}
			if keep(items, it) {
				boxes[m.id] = addr
				if !passwordReadable(m.pwType, m.password) {
					srv.warn(it.Key, "%s's password isn't kept in a form Racksail can carry over, so its owner sets a new password", addr)
				}
			}
		}
		if m.redirect || m.group {
			var dests []string
			for _, g := range append([]string{m.redirAddr}, srv.forwards[m.id]...) {
				if g == "" || g == addr || slices.Contains(dests, g) {
					continue
				}
				if !capabilities.ValidEmail(g) {
					srv.warn(source.Key(capabilities.ItemMailAlias, addr), "%s forwards to %q, which isn't an address, so that part doesn't come over", addr, g)
					continue
				}
				dests = append(dests, g)
			}
			switch {
			case len(dests) == 0:
			case boxes[m.id] != "":
				// An address is a mailbox or an alias here, never both, and a
				// mailbox's own forwarding isn't among what the archive carries.
				srv.warn(source.Key(capabilities.ItemMailbox, addr), "%s keeps its mail and also forwards it to %s on Plesk; the mailbox comes over without that, so set its forwarding again in the mailbox's settings here",
					addr, strings.Join(dests, ", "))
			default:
				keep(items, capabilities.ArchiveItem{Type: capabilities.ItemMailAlias, Key: source.Key(capabilities.ItemMailAlias, addr), Title: addr,
					MailAlias: &capabilities.MailAliasItem{Address: addr, Destinations: dests}})
			}
		}
		d := srv.byID[m.domain]
		for _, a := range srv.mailAliases[m.id] {
			other := a + "@" + d.name
			if !capabilities.ValidEmail(other) || other == addr {
				continue
			}
			keep(items, capabilities.ArchiveItem{Type: capabilities.ItemMailAlias, Key: source.Key(capabilities.ItemMailAlias, other), Title: other,
				MailAlias: &capabilities.MailAliasItem{Address: other, Destinations: []string{addr}}})
		}
	}
	for _, v := range srv.vacations {
		addr, ok := boxes[v.mail]
		if !ok {
			continue
		}
		ar := &capabilities.AutoresponderItem{Address: addr, Subject: oneLine(v.subject, 200), Body: v.body, End: dateOf(v.until)}
		if ar.Subject == "" {
			ar.Subject = "Automatic reply"
		}
		keep(items, capabilities.ArchiveItem{Type: capabilities.ItemAutoresponder, Key: source.Key(capabilities.ItemAutoresponder, addr), Title: addr, Autoresponder: ar})
	}
}

// passwordReadable reports whether a password Plesk keeps can come over:
// a crypt hash Racksail knows, or one Plesk can read back, in plain text
// or encrypted with its secret key.
func passwordReadable(typ, password string) bool {
	switch typ {
	case passwordPlain, passwordSym:
		return password != ""
	case passwordCrypt:
		_, err := source.PasswordHash(password)
		return err == nil
	}
	return false
}

func dateOf(s string) time.Time {
	for _, layout := range []string{time.DateTime, time.DateOnly} {
		if t, err := time.Parse(layout, strings.TrimSpace(s)); err == nil && t.Year() > 1970 && t.Year() < 3000 {
			return t.UTC()
		}
	}
	return time.Time{}
}

// zoneNames are the names of a subscription's domains and aliases, whose
// zones it owns.
func (srv *server) zoneNames(sub subscription) map[string]bool {
	out := map[string]bool{}
	for _, d := range srv.domains {
		if srv.webspace(d.id) == sub.id {
			out[d.name] = true
		}
	}
	for _, a := range srv.aliases {
		if srv.webspace(a.domain) == sub.id {
			out[a.name] = true
		}
	}
	return out
}

func (srv *server) zoneItems(sub subscription, items *[]capabilities.ArchiveItem, keep keeper) {
	names := srv.zoneNames(sub)
	for _, z := range srv.zones {
		if !names[z.name] {
			continue
		}
		key := source.Key(capabilities.ItemDNSZone, z.name)
		switch {
		case z.status != 0:
			srv.warn("", "The zone of %s is switched off on Plesk, so it doesn't come over", z.name)
			continue
		case z.typ == "slave":
			srv.warn("", "Plesk is a secondary server for the zone of %s, so it doesn't come over; it stays with its primary", z.name)
			continue
		}
		data, warnings := ZoneFile(z.name, z.ttl, srv.records[z.id])
		for _, w := range warnings {
			srv.warn(key, "%s: %s, so it doesn't come over", z.name, w)
		}
		parsed, err := source.ParseZone(z.name, data)
		if err != nil {
			srv.warn("", "The zone of %s doesn't come over: %v", z.name, err)
			continue
		}
		for _, w := range parsed.Warnings {
			srv.warn(key, "%s: %s, so it doesn't come over", z.name, w)
		}
		keep(items, capabilities.ArchiveItem{Type: capabilities.ItemDNSZone, Key: key, Title: z.name, DNSZone: parsed.Item})
	}
}

// cronItems adds the tasks of the subscription's system user's crontab,
// each with the site whose files it runs, which it comes over with. Only
// the sites' directories are copied of the subscription's home, so the
// plan names what else of it a task runs.
func (srv *server) cronItems(sub subscription, sites []site, items *[]capabilities.ArchiveItem, keep keeper) {
	jobs, warnings := source.ParseCrontab(srv.crons[sub.login])
	for _, w := range warnings {
		srv.warn("", "%s's scheduled tasks: %s", sub.login, w)
	}
	var copied []string
	for _, s := range sites {
		if s.sub == sub.id && !s.outside {
			copied = append(copied, s.dir)
		}
	}
	for i, j := range jobs {
		key := source.Key(capabilities.ItemCronJob, sub.login+"-"+strconv.Itoa(i+1))
		it := capabilities.ArchiveItem{Type: capabilities.ItemCronJob, Key: key, Title: j.Schedule + " " + oneLine(j.Command, 80),
			CronJob: &capabilities.CronJobItem{Schedule: j.Schedule, Command: j.Command}}
		for _, s := range sites {
			if s.sub == sub.id && strings.Contains(j.Command, s.docroot+"/") {
				it.CronJob.Site = s.key
				break
			}
		}
		if !keep(items, it) {
			continue
		}
		paths := commandPaths(j.Command, sub.home)
		var left []string
		for _, p := range paths {
			if !slices.ContainsFunc(copied, func(d string) bool { return p == d || within(p, d) }) {
				left = append(left, p)
			}
		}
		notCopied := "which isn't copied"
		if len(left) > 1 {
			notCopied = "which aren't copied"
		}
		switch {
		case it.CronJob.Site == "" && len(left) > 0:
			srv.warn(key, "The task at %s runs %s, %s, and none of the sites' files, so it doesn't come over: only the sites' own directories are copied from %s, and a scheduled job comes over with the site it runs. Set it up again by hand",
				j.Schedule, strings.Join(left, ", "), notCopied, sub.home)
		case it.CronJob.Site == "":
			srv.warn(key, "The task at %s runs none of the sites' files, so it doesn't come over: a scheduled job comes over with the site it runs. Set it up again by hand", j.Schedule)
		case len(left) > 0:
			srv.warn(key, "The task at %s runs %s, %s: only the sites' own directories come over from %s. Copy what it needs by hand, and check its command once it is imported",
				j.Schedule, strings.Join(left, ", "), notCopied, sub.home)
		case len(paths) > 0:
			srv.warn(key, "The task at %s names paths under %s, where Plesk keeps the subscription's files; the sites' files are elsewhere here, so check its command once it is imported", j.Schedule, sub.home)
		}
	}
}

// sftpItems adds the subscription's system user, who signs in to its whole
// home, and its additional FTP users, each kept to a directory within it.
func (srv *server) sftpItems(sub subscription, items *[]capabilities.ArchiveItem, keep keeper) {
	key := source.Key(capabilities.ItemSFTPUser, sub.login)
	if keep(items, capabilities.ArchiveItem{Type: capabilities.ItemSFTPUser, Key: key, Title: sub.login,
		SFTPUser: &capabilities.SFTPUserItem{Username: sub.login}}) && srv.locked[sub.login] {
		srv.warn(key, "%s's password is locked on the Plesk server, or it has none, so it comes over as an SFTP user without one; give it one here before it signs in", sub.login)
	}
	for _, u := range srv.ftp {
		if srv.webspace(u.domain) != sub.id {
			continue
		}
		rel := ""
		if u.home != sub.home {
			if !within(u.home, sub.home) {
				srv.warn("", "The FTP user %s is kept to %s, outside %s's files, so it doesn't come over", u.login, u.home, sub.domain)
				continue
			}
			rel = strings.TrimPrefix(u.home, sub.home+"/")
		}
		key := source.Key(capabilities.ItemSFTPUser, u.login)
		if keep(items, capabilities.ArchiveItem{Type: capabilities.ItemSFTPUser, Key: key, Title: u.login,
			SFTPUser: &capabilities.SFTPUserItem{Username: u.login, Home: rel}}) {
			where := "the folder " + rel + " of the account's files"
			if rel == "" {
				where = "the account's files"
			}
			password := "with the password it has there"
			if srv.locked[u.login] {
				password = "without a password, as its own is locked on the Plesk server or it has none, so give it one here"
			}
			srv.warn(key, "%s used FTP, which Racksail doesn't serve, so it comes over as an SFTP user kept to %s, %s; the sites' files are in folders of their own here, so check that it reaches what it should",
				u.login, where, password)
		}
	}
}

// Transfers implements hooks.Importer: sites' files and mailboxes with
// rsync, MySQL's databases with plesk db dump and PostgreSQL's with
// pg_dump as postgres. A site's files are read as its subscription's own
// user, which owns them and every directory on the way below its home, so
// a link the subscription made to something only root reads doesn't bring
// that along. Certificates have nothing to copy: Plesk keeps each one in a
// file with its key, which only the secrets carry.
func (im *Importer) Transfers(ctx context.Context, items []capabilities.ArchiveItem) ([]hooks.ImportTransfer, error) {
	srv, err := im.read(ctx, false)
	if err != nil {
		return nil, err
	}
	ep := im.env.Settings.Endpoint()
	sites := map[string]site{}
	for _, s := range srv.sites() {
		sites[s.key] = s
	}
	boxes := map[string]string{}
	for _, m := range srv.mail {
		if dir, ok := srv.maildir(m); ok && m.postbox {
			boxes[source.Key(capabilities.ItemMailbox, srv.address(m))] = dir
		}
	}
	var out []hooks.ImportTransfer
	for _, it := range items {
		switch it.Type {
		case capabilities.ItemSite:
			s, ok := sites[it.Key]
			if !ok || s.outside {
				continue
			}
			out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "files", Method: hooks.TransferRsync, SSH: ep, Path: s.dir, Exclude: s.exclude,
				SizeBytes: sizeOf(it, "files"), As: s.user})
		case capabilities.ItemDatabase:
			if !srv.localDatabase(it.Database.Name, it.Database.Engine) {
				continue
			}
			cmd := slices.Concat([]string{pleskBin, "db", "dump"}, dumpOptions, []string{it.Database.Name})
			if it.Database.Engine == enginePostgres {
				// Owners and grants are the roles', which come over as the
				// database's users.
				cmd = []string{runuserBin, "-u", "postgres", "--", pgDumpBin, "--no-owner", "--no-privileges", it.Database.Name}
			}
			out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "dump", Method: hooks.TransferDump, SSH: ep, SizeBytes: sizeOf(it, "dump"), Command: cmd})
		case capabilities.ItemMailbox:
			dir, ok := boxes[it.Key]
			if !ok {
				continue
			}
			out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "mail", Method: hooks.TransferRsync, SSH: ep, Path: dir, SizeBytes: sizeOf(it, "mail")})
		}
	}
	return out, nil
}

func sizeOf(it capabilities.ArchiveItem, name string) int64 {
	d, _ := it.DataNamed(name)
	return d.SizeBytes
}

// Secrets implements source.SecretReader: mailboxes', database users' and
// system and FTP users' passwords, as hashes, and certificates' keys.
// Passwords Plesk encrypts are read with its secret key, which is read
// only when one of them is wanted; those Plesk can read back become hashes
// here, so no password leaves as it was typed. A wanted secret that can't
// be had is logged, beyond what the plan said, such as a password that
// doesn't decrypt.
func (im *Importer) Secrets(ctx context.Context, items []capabilities.ArchiveItem) ([]capabilities.ArchiveSecret, error) {
	srv, err := im.read(ctx, false)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	// userEngine is the engine of each database user wanted, by its key.
	userEngine := map[string]string{}
	var logins []string
	certs, pg := false, false
	for _, it := range items {
		want[it.Key] = true
		switch it.Type {
		case capabilities.ItemSFTPUser:
			if it.SFTPUser != nil && source.ValidUser(it.SFTPUser.Username) {
				logins = append(logins, it.SFTPUser.Username)
			}
		case capabilities.ItemCertificate:
			certs = true
		case capabilities.ItemDatabaseUser:
			if it.DatabaseUser != nil {
				userEngine[it.Key] = it.DatabaseUser.Engine
				pg = pg || it.DatabaseUser.Engine == enginePostgres
			}
		}
	}
	log := im.log()
	var key []byte
	keyRead := false
	secretKey := func() []byte {
		if keyRead {
			return key
		}
		keyRead = true
		data, ok, err := im.s.ReadFile(ctx, SecretKeyFile)
		switch {
		case err != nil:
			log.Warn("Plesk's secret key couldn't be read, so the passwords it encrypts don't come over", "file", SecretKeyFile, "err", err)
		case !ok:
			log.Warn("Plesk's secret key isn't there, so the passwords it encrypts don't come over", "file", SecretKeyFile)
		default:
			if key, err = SecretKey(data); err != nil {
				log.Warn("Plesk's secret key can't be used, so the passwords it encrypts don't come over", "file", SecretKeyFile, "err", err)
			}
		}
		return key
	}
	plain := func(item, typ, password string) (string, bool) {
		switch typ {
		case passwordPlain:
			return password, password != ""
		case passwordSym:
			k := secretKey()
			if k == nil {
				return "", false
			}
			p, err := Decrypt(password, k)
			if err == nil && p == "" {
				err = errors.New("it decrypts to nothing")
			}
			if err != nil {
				log.Warn("a password Plesk keeps doesn't decrypt with its secret key, so it doesn't come over", "item", item, "err", err)
				return "", false
			}
			return p, true
		}
		return "", false
	}
	var out []capabilities.ArchiveSecret
	found := map[string]bool{}
	add := func(key, name, value string) {
		if want[key] && value != "" {
			out = append(out, capabilities.ArchiveSecret{Item: key, Name: name, Value: value})
			found[key] = true
		}
	}
	missing := func(key, what string) {
		if want[key] && !found[key] {
			log.Warn(what, "item", key)
		}
	}
	for _, m := range srv.mail {
		k := source.Key(capabilities.ItemMailbox, srv.address(m))
		if !want[k] || !m.postbox {
			continue
		}
		if m.pwType == passwordCrypt {
			if h, err := source.PasswordHash(m.password); err == nil {
				add(k, "passwordHash", h)
			}
		} else if p, ok := plain(k, m.pwType, m.password); ok {
			h, err := source.MailHash(ctx, p)
			if err != nil {
				return nil, err
			}
			add(k, "passwordHash", h)
		}
		missing(k, "a mailbox's password doesn't come over, so its owner sets a new one")
	}
	pgHashes := map[string]string{}
	if pg {
		rows, err := im.pgQuery(ctx, "pgRoleHashes")
		if err != nil {
			log.Warn("PostgreSQL's password hashes couldn't be read, so its roles' passwords come over only as Plesk keeps them", "err", err)
		}
		for _, r := range rows {
			if h, ok := source.PostgresHash(r[1]); ok {
				pgHashes[r[0]] = h
			}
		}
	}
	done := map[string]bool{}
	for _, u := range srv.dbUsers {
		k := source.Key(capabilities.ItemDatabaseUser, u.login)
		isPG := srv.engineOf(u) == enginePostgres
		// A login can be a user of more than one database server on Plesk;
		// the one wanted is of the server itself and the item's engine.
		if !want[k] || done[k] || !srv.localUser(u) || isPG != (userEngine[k] == enginePostgres) {
			continue
		}
		done[k] = true
		if isPG {
			// A hash PostgreSQL keeps as SCRAM works whatever the role is
			// called here, which one made from Plesk's password does too; an
			// MD5 hash is salted with the role's name, so it comes last.
			hash := pgHashes[u.login]
			if !strings.HasPrefix(hash, "SCRAM-SHA-256$") {
				if p, ok := plain(k, u.pwType, u.password); ok {
					if hash, err = PostgresPassword(u.login, p); err != nil {
						return nil, err
					}
				}
			}
			add(k, "passwordHash", hash)
			missing(k, "a database user's password doesn't come over, so it gets a new one")
			continue
		}
		hash := ""
		for _, m := range srv.mysqlUsers {
			if h, ok := source.DatabaseHash(m.hash); ok && m.user == u.login {
				hash = h
				break
			}
		}
		if hash == "" {
			if p, ok := plain(k, u.pwType, u.password); ok {
				hash = NativeHash(p)
			}
		}
		add(k, "passwordHash", hash)
		missing(k, "a database user's password doesn't come over, so it gets a new one")
	}
	if len(logins) > 0 {
		slices.Sort(logins)
		logins = slices.Compact(logins)
		res, err := im.s.Run(ctx, append([]string{getentBin, "shadow"}, logins...)...)
		if err != nil {
			return nil, err
		}
		for user, h := range ParseShadow(res.Stdout) {
			if hash, err := source.PasswordHash(h); err == nil {
				add(source.Key(capabilities.ItemSFTPUser, user), "passwordHash", hash)
			}
		}
		for _, user := range logins {
			missing(source.Key(capabilities.ItemSFTPUser, user), "an SFTP user's password is locked on the Plesk server, or isn't a hash Racksail reads, so it comes over without one")
		}
	}
	if certs {
		rows, err := im.query(ctx, "certificateKeys")
		if err != nil {
			return nil, err
		}
		keys := map[int64]string{}
		for _, r := range rows {
			keys[num(r[0])] = r[1]
		}
		for _, s := range srv.sites() {
			k := source.Key(capabilities.ItemCertificate, s.domain)
			if pem := keys[s.cert]; s.cert != 0 && strings.Contains(pem, "PRIVATE KEY") {
				add(k, "key", pem)
			}
			missing(k, "a certificate's key isn't among Plesk's, so the certificate comes over without it")
		}
	}
	return out, nil
}
