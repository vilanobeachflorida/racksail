// Package plesk imports from Plesk servers, live and read-only over SSH:
// subscriptions as accounts, owned by their customers and on their service
// plans; domains, aliases and subdomains with their document roots and PHP
// handlers; MySQL and MariaDB databases with their users and grants; mail
// accounts, forwarders, aliases and automatic replies; DNS zones; scheduled
// tasks; certificates; and the subscriptions' system and FTP users, who
// become SFTP users. It reads Plesk's own database through the plesk
// command, which signs in to it as Plesk's admin, and the files Plesk
// keeps, and changes nothing there.
package plesk

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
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

// Where Plesk keeps things.
const (
	pleskBin = "/usr/sbin/plesk"
	// SecretKeyFile is the key Plesk encrypts the passwords it can read
	// back with.
	SecretKeyFile = "/etc/psa/private/secret_key"
	mailDir       = "/var/qmail/mailnames"
	getentBin     = "/usr/bin/getent"
)

// cronDirs are where cron keeps users' crontabs: Debian's and Ubuntu's,
// then those of the distributions descended from Red Hat.
var cronDirs = []string{"/var/spool/cron/crontabs", "/var/spool/cron"}

// Queries are what the importer asks Plesk's database, psa, through plesk
// db, by name. They select and nothing else.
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
	"databases":     "SELECT b.id, b.name, b.type, b.dom_id, s.host FROM data_bases b LEFT JOIN DatabaseServers s ON s.id = b.db_server_id ORDER BY b.name",
	"databaseSizes": "SELECT table_schema, SUM(data_length + index_length) FROM information_schema.TABLES GROUP BY table_schema",
	"databaseUsers": "SELECT u.login, u.db_id, a.type, a.password FROM db_users u LEFT JOIN accounts a ON a.id = u.account_id ORDER BY u.login",
	"mysqlUsers":    "SELECT User, Host, authentication_string FROM mysql.user ORDER BY User, Host",
	"grants": "SELECT User, Host, Db, Select_priv, Insert_priv, Update_priv, Delete_priv, Create_priv, Drop_priv, Grant_priv, References_priv, Index_priv, " +
		"Alter_priv, Create_tmp_table_priv, Lock_tables_priv, Create_view_priv, Show_view_priv, Create_routine_priv, Alter_routine_priv, Execute_priv, " +
		"Event_priv, Trigger_priv FROM mysql.db ORDER BY User, Db",
	"zones":           "SELECT z.id, z.name, z.ttl, z.ttl_unit, z.type, z.status FROM dns_zone z ORDER BY z.name",
	"records":         "SELECT r.dns_zone_id, r.type, r.host, r.val, r.opt FROM dns_recs r ORDER BY r.dns_zone_id, r.id",
	"certificates":    "SELECT c.id, c.name, c.cert FROM certificates c WHERE c.id IN (SELECT h.certificate_id FROM hosting h) ORDER BY c.id",
	"certificateKeys": "SELECT c.id, c.pvt_key FROM certificates c WHERE c.id IN (SELECT h.certificate_id FROM hosting h) ORDER BY c.id",
	"ftpUsers":        "SELECT s.login, s.home, f.dom_id FROM ftp_users f JOIN sys_users s ON s.id = f.sys_user_id ORDER BY s.login",
}

// columns are how many columns each query answers with.
var columns = map[string]int{
	"version": 1, "subscriptions": 8, "plans": 2, "planLimits": 3, "domains": 9, "aliases": 4, "mail": 10, "forwards": 2,
	"mailAliases": 2, "autoresponders": 4, "catchAll": 2, "databases": 5, "databaseSizes": 2, "databaseUsers": 4,
	"mysqlUsers": 3, "grants": 22, "zones": 6, "records": 5, "certificates": 3, "certificateKeys": 2, "ftpUsers": 3,
}

// scanQueries are the queries a read asks, in order; certificateKeys is
// asked only for the secrets.
var scanQueries = []string{"version", "subscriptions", "plans", "planLimits", "domains", "aliases", "mail", "forwards", "mailAliases",
	"autoresponders", "catchAll", "databases", "databaseSizes", "databaseUsers", "mysqlUsers", "grants", "zones", "records",
	"certificates", "ftpUsers"}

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

// subscription is a subscription with hosting: its main domain, its system
// user and the customer who owns it.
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
	id, domain         int64
	name, engine, host string
}

type dbUser struct {
	login            string
	db               int64
	pwType, password string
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
	// resolved is where the homes and sites' directories led on the
	// source when it was read, links followed.
	resolved map[string]string
	sizes    map[string]int64
	phpRoots map[string]bool
	warnings []hooks.ImportWarning
}

func (srv *server) warn(item, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if len(msg) > 900 {
		msg = msg[:900] + "…"
	}
	msg = strings.ReplaceAll(strings.ReplaceAll(msg, "\n", " "), "\r", " ")
	srv.warnings = append(srv.warnings, hooks.ImportWarning{Item: item, Message: msg})
}

func (im *Importer) query(ctx context.Context, name string) ([][]string, error) {
	out, err := im.s.Output(ctx, pleskBin, "db", "-B", "-N", "-e", Queries[name])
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
// scan needs: sizes, .htaccess files, which sites run PHP and which
// database WordPress uses.
func (im *Importer) read(ctx context.Context, full bool) (*server, error) {
	srv := &server{dbSizes: map[string]int64{}, sizes: map[string]int64{}, plans: map[int64]string{}, limits: map[string]map[string]string{},
		byID: map[int64]domain{}, forwards: map[int64][]string{}, mailAliases: map[int64][]string{}, catchAll: map[int64]string{},
		records: map[int64][]Record{}, certs: map[int64][]byte{}, handlers: map[string]string{}}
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
		if err != nil {
			if name == "subscriptions" {
				return nil, ErrNotPlesk.New("host", im.host(), "reason", "its subscriptions can't be read: "+err.Error())
			}
			srv.warn("", "Plesk's %s couldn't be read, so they don't come over: %v", name, err)
			continue
		}
		rows[name] = r
	}
	if r := rows["version"]; len(r) > 0 {
		srv.dbVersion, srv.dbEngine = r[0][0], "mysql"
		if strings.Contains(strings.ToLower(r[0][0]), "mariadb") {
			srv.dbEngine = "mariadb"
		}
	}
	for _, r := range rows["subscriptions"] {
		srv.subs = append(srv.subs, subscription{id: num(r[0]), domain: strings.ToLower(r[1]), htype: r[2], login: r[3], home: cleanAbs(r[4]),
			customer: r[5], contact: r[6], email: strings.TrimSpace(r[7])})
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
		srv.databases = append(srv.databases, database{id: num(r[0]), name: r[1], engine: r[2], domain: num(r[3]), host: r[4]})
	}
	for _, r := range rows["databaseSizes"] {
		srv.dbSizes[r[0]] = num(r[1])
	}
	for _, r := range rows["databaseUsers"] {
		srv.dbUsers = append(srv.dbUsers, dbUser{login: r[0], db: num(r[1]), pwType: r[2], password: r[3]})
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
		id := num(r[0])
		srv.records[id] = append(srv.records[id], Record{Type: r[1], Host: r[2], Value: r[3], Opt: r[4]})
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
	if err := im.readSites(ctx, srv); err != nil {
		return nil, err
	}
	return srv, nil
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
	for _, sub := range srv.subs {
		if sub.login == "" {
			srv.warn("", "The subscription %s has no hosting on Plesk, so it doesn't come over", sub.domain)
			continue
		}
		acct := hooks.ImportAccount{Account: capabilities.ArchivedAccount{Slug: sub.login, Name: sub.domain, Plan: plans[srv.plans[sub.id]]}}
		if capabilities.ValidEmail(sub.email) {
			acct.Account.Email = sub.email
		}
		if err := acct.Account.ValidateSource(); err != nil {
			srv.warn("", "The subscription %s doesn't come over: %v", sub.domain, err)
			continue
		}
		items := &acct.Items
		dbItems := srv.databaseItems(sub, items, keep)
		srv.databaseUsers(dbItems, items, keep)
		for _, s := range sites {
			if s.sub == sub.id {
				srv.siteItem(s, dbItems, items, keep, reports)
			}
		}
		srv.mailItems(sub, items, keep)
		srv.zoneItems(sub, items, keep)
		srv.cronItems(sub, sites, items, keep)
		srv.sftpItems(sub, items, keep)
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

// localDB reports whether a database is on the MySQL server Plesk itself
// runs, which plesk db dump reaches.
func localDB(d database) bool {
	return d.host == "" || d.host == "localhost" || d.host == "127.0.0.1" || d.host == "::1"
}

// engineNames are the names of the database engines Plesk's data_bases
// table names.
var engineNames = map[string]string{"postgresql": "PostgreSQL", "mssql": "Microsoft SQL Server"}

// databaseItems adds a subscription's databases and returns their names.
func (srv *server) databaseItems(sub subscription, items *[]capabilities.ArchiveItem, keep keeper) []string {
	var names []string
	for _, d := range srv.databases {
		if srv.webspace(d.domain) != sub.id {
			continue
		}
		switch {
		case d.engine != "mysql":
			engine := engineNames[d.engine]
			if engine == "" {
				engine = oneLine(d.engine, 40)
			}
			srv.warn("", "The %s database %s doesn't come over: only MySQL and MariaDB databases are copied from Plesk", engine, d.name)
			continue
		case !localDB(d):
			srv.warn("", "The database %s is on the database server %s, not on the Plesk server, so it doesn't come over; copy it from there", d.name, d.host)
			continue
		}
		it := capabilities.ArchiveItem{
			Type: capabilities.ItemDatabase, Key: source.Key(capabilities.ItemDatabase, d.name), Title: d.name,
			Database: &capabilities.DatabaseItem{Engine: srv.dbEngine, Version: majorMinor(srv.dbVersion), Name: d.name},
			Data: []capabilities.ItemData{{Name: "dump", Type: capabilities.ContentDatabase, Format: capabilities.FormatSQL,
				Engine: engineVersion(srv.dbEngine, srv.dbVersion), SizeBytes: srv.dbSizes[d.name]}},
		}
		if keep(items, it) {
			names = append(names, d.name)
		}
	}
	return names
}

func (srv *server) dbName(id int64) string {
	for _, d := range srv.databases {
		if d.id == id {
			return d.name
		}
	}
	return ""
}

// databaseUsers adds the users of a subscription's databases, with the
// grants MySQL keeps for them on those databases, or all on their own
// database when it keeps none.
func (srv *server) databaseUsers(dbs []string, items *[]capabilities.ArchiveItem, keep keeper) {
	for _, u := range srv.dbUsers {
		db := srv.dbName(u.db)
		if !slices.Contains(dbs, db) {
			continue
		}
		it := &capabilities.DatabaseUserItem{Engine: srv.dbEngine, Username: u.login}
		for _, m := range srv.mysqlUsers {
			if m.user == u.login && m.host != "" && !slices.Contains(it.Hosts, m.host) {
				it.Hosts = append(it.Hosts, m.host)
			}
		}
		for _, g := range srv.grants {
			if g.user != u.login || !slices.Contains(dbs, g.db) || len(g.privileges) == 0 {
				continue
			}
			key := source.Key(capabilities.ItemDatabase, g.db)
			if !slices.ContainsFunc(it.Grants, func(x capabilities.DatabaseGrant) bool { return x.Database == key }) {
				it.Grants = append(it.Grants, capabilities.DatabaseGrant{Database: key, Privileges: g.privileges})
			}
		}
		if len(it.Grants) == 0 {
			it.Grants = []capabilities.DatabaseGrant{{Database: source.Key(capabilities.ItemDatabase, db), Privileges: []string{"ALL"}}}
		}
		keep(items, capabilities.ArchiveItem{Type: capabilities.ItemDatabaseUser, Key: source.Key(capabilities.ItemDatabaseUser, u.login), Title: u.login, DatabaseUser: it})
	}
}

func (srv *server) siteItem(s site, dbs []string, items *[]capabilities.ArchiveItem, keep keeper, reports map[string]htaccess.Result) {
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
	if db := WordPressDatabase(srv.configs[s.docroot]); db != "" && slices.Contains(dbs, db) {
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
			if _, ok := srv.maildir(m); ok {
				dir, _ := srv.maildir(m)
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
			if len(dests) > 0 {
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

func (srv *server) cronItems(sub subscription, sites []site, items *[]capabilities.ArchiveItem, keep keeper) {
	jobs, warnings := source.ParseCrontab(srv.crons[sub.login])
	for _, w := range warnings {
		srv.warn("", "%s's scheduled tasks: %s", sub.login, w)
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
		if keep(items, it) && strings.Contains(j.Command, sub.home+"/") {
			srv.warn(key, "The task at %s names paths under %s, which are in the subscription's own directory here; check its command once it is imported", j.Schedule, sub.home)
		}
	}
}

// sftpItems adds the subscription's system user, who signs in to its whole
// home, and its additional FTP users, each kept to a directory within it.
func (srv *server) sftpItems(sub subscription, items *[]capabilities.ArchiveItem, keep keeper) {
	keep(items, capabilities.ArchiveItem{Type: capabilities.ItemSFTPUser, Key: source.Key(capabilities.ItemSFTPUser, sub.login), Title: sub.login,
		SFTPUser: &capabilities.SFTPUserItem{Username: sub.login}})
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
			srv.warn(key, "%s used FTP, which Racksail doesn't serve; it can come over as an SFTP user with the same password once a module here imports SFTP users", u.login)
		}
	}
}

// Transfers implements hooks.Importer: sites' files and mailboxes with
// rsync, and databases with plesk db dump. A site's files are read as its
// subscription's own user, which owns them and every directory on the way
// below its home, so a link the subscription made to something only root
// reads doesn't bring that along. Certificates have nothing to copy: Plesk
// keeps each one in a file with its key, which only the secrets carry.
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
			out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "dump", Method: hooks.TransferDump, SSH: ep, SizeBytes: sizeOf(it, "dump"),
				Command: []string{pleskBin, "db", "dump", it.Database.Name}})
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
// here, so no password leaves as it was typed.
func (im *Importer) Secrets(ctx context.Context, items []capabilities.ArchiveItem) ([]capabilities.ArchiveSecret, error) {
	srv, err := im.read(ctx, false)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	var logins []string
	certs := false
	for _, it := range items {
		want[it.Key] = true
		switch it.Type {
		case capabilities.ItemSFTPUser:
			if it.SFTPUser != nil && source.ValidUser(it.SFTPUser.Username) {
				logins = append(logins, it.SFTPUser.Username)
			}
		case capabilities.ItemCertificate:
			certs = true
		}
	}
	var key []byte
	keyRead := false
	plain := func(typ, password string) (string, bool) {
		switch typ {
		case passwordPlain:
			return password, password != ""
		case passwordSym:
			if !keyRead {
				keyRead = true
				if data, ok, err := im.s.ReadFile(ctx, SecretKeyFile); err == nil && ok {
					key, _ = SecretKey(data)
				}
			}
			p, err := Decrypt(password, key)
			return p, err == nil && p != ""
		}
		return "", false
	}
	var out []capabilities.ArchiveSecret
	add := func(key, name, value string) {
		if want[key] && value != "" {
			out = append(out, capabilities.ArchiveSecret{Item: key, Name: name, Value: value})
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
			continue
		}
		if p, ok := plain(m.pwType, m.password); ok {
			h, err := source.MailHash(ctx, p)
			if err != nil {
				return nil, err
			}
			add(k, "passwordHash", h)
		}
	}
	for _, u := range srv.dbUsers {
		k := source.Key(capabilities.ItemDatabaseUser, u.login)
		if !want[k] {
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
			if p, ok := plain(u.pwType, u.password); ok {
				hash = NativeHash(p)
			}
		}
		add(k, "passwordHash", hash)
	}
	if len(logins) > 0 {
		slices.Sort(logins)
		res, err := im.s.Run(ctx, append([]string{getentBin, "shadow"}, slices.Compact(logins)...)...)
		if err != nil {
			return nil, err
		}
		for user, h := range ParseShadow(res.Stdout) {
			if hash, err := source.PasswordHash(h); err == nil {
				add(source.Key(capabilities.ItemSFTPUser, user), "passwordHash", hash)
			}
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
			if pem := keys[s.cert]; s.cert != 0 && strings.Contains(pem, "PRIVATE KEY") {
				add(source.Key(capabilities.ItemCertificate, s.domain), "key", pem)
			}
		}
	}
	return out, nil
}
