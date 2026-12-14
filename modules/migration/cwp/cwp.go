// Package cwp imports from CentOS Web Panel servers, live and read-only
// over SSH: accounts with their packages as plans, domains, subdomains and
// their aliases with document roots and PHP versions, databases with their
// users and grants, mail domains, mailboxes, aliases, forwarders and
// automatic replies with password hashes, DNS zones, certificates, cron
// jobs, and FTP users, who become SFTP users. It reads CWP's own MariaDB
// tables and the files its Apache, BIND, Pure-FTPd and cron keep, and
// changes nothing there.
package cwp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"sort"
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
const Name = "cwp"

// Where CWP keeps things.
const (
	VersionFile = "/usr/local/cwpsrv/htdocs/resources/admin/include/version.php"
	// VersionScript is the script CWP's version is checked with, which
	// tells CWP apart where no version file says which release it is.
	VersionScript = "/usr/local/cwpsrv/htdocs/resources/scripts/cwp_version"
	vhostDir      = "/usr/local/apache/conf.d/vhosts"
	zoneDir       = "/var/named"
	cronDir       = "/var/spool/cron"
	certDir       = "/etc/pki/tls/certs"
	keyDir        = "/etc/pki/tls/private"
	vmailDir      = "/var/vmail"
	ftpPasswd     = "/etc/pure-ftpd/pureftpd.passwd"
	mysqlBin      = "/usr/bin/mysql"
	dumpBin       = "/usr/bin/mysqldump"
	phpBin        = "/usr/local/bin/php"
)

// Queries are what the importer asks CWP's MariaDB, by name. They select
// and nothing else; root's own ~/.my.cnf, which CWP keeps, signs them in.
var Queries = map[string]string{
	"version":        "SELECT VERSION()",
	"accounts":       "SELECT u.username, u.domain, u.email, p.package_name, u.ip_address FROM root_cwp.user u LEFT JOIN root_cwp.packages p ON p.id = u.package ORDER BY u.username",
	"packages":       "SELECT package_name, disk_quota, bandwidth, ftp_accounts, email_accounts, `databases`, sub_domains, parked_domains, addons_domains FROM root_cwp.packages ORDER BY package_name",
	"domains":        "SELECT domain, user, path FROM root_cwp.domains ORDER BY domain",
	"subdomains":     "SELECT subdomain, domain, user, path FROM root_cwp.subdomains ORDER BY domain, subdomain",
	"mailDomains":    "SELECT domain, active FROM postfix.domain ORDER BY domain",
	"mailboxes":      "SELECT username, password, name, maildir, quota, domain, active FROM postfix.mailbox ORDER BY username",
	"aliases":        "SELECT address, goto, domain FROM postfix.alias WHERE active = 1 ORDER BY address",
	"autoresponders": "SELECT email, subject, body, start_date, end_date, send_date_range FROM postfix.vacation WHERE active = 1 ORDER BY email",
	"databases":      "SELECT SCHEMA_NAME, DEFAULT_CHARACTER_SET_NAME FROM information_schema.SCHEMATA ORDER BY SCHEMA_NAME",
	"databaseSizes":  "SELECT table_schema, SUM(data_length + index_length) FROM information_schema.TABLES GROUP BY table_schema",
	"databaseUsers":  "SELECT User, Host, authentication_string FROM mysql.user ORDER BY User, Host",
	// MariaDB before 10.4 and MySQL before 5.7 keep a password's hash in
	// Password, and authentication_string only for other plugins.
	"databaseUsersPassword": "SELECT User, Host, IF(Password <> '', Password, authentication_string) FROM mysql.user ORDER BY User, Host",
	"databaseGrants":        "SELECT User, Host, Db, Select_priv, Insert_priv, Update_priv, Delete_priv, Create_priv, Drop_priv, Grant_priv, References_priv, Index_priv, Alter_priv, Create_tmp_table_priv, Lock_tables_priv, Create_view_priv, Show_view_priv, Create_routine_priv, Alter_routine_priv, Execute_priv, Event_priv, Trigger_priv FROM mysql.db ORDER BY User, Db",
}

// queryOutput is the most of a database's answer the importer keeps. An
// answer that fills it fails, rather than coming back without its last
// rows.
var queryOutput = remote.MaxOutput

// columns are how many columns each query answers with.
var columns = map[string]int{
	"version": 1, "accounts": 5, "packages": 9, "domains": 3, "subdomains": 4, "mailDomains": 2, "mailboxes": 7,
	"aliases": 3, "autoresponders": 6, "databases": 2, "databaseSizes": 2, "databaseUsers": 3, "databaseUsersPassword": 3, "databaseGrants": 22,
}

// ErrNotCWP is what a scan of a server that isn't CWP answers.
var ErrNotCWP = i18n.Define("migration.not_cwp", http.StatusUnprocessableEntity,
	"{host} doesn't look like a CentOS Web Panel server: {reason}. Choose another kind of source, such as any server over SSH.")

func init() {
	source.Register(source.Source{
		Name: Name, Title: "CentOS Web Panel",
		Description: "Accounts, sites, databases, mail, DNS zones, certificates, cron jobs and FTP users from a CWP server, read over SSH as root.",
		Reaches:     []source.Reach{source.ReachSSH},
		Open: func(ctx context.Context, env source.Env) (hooks.Importer, error) {
			if env.Session == nil || env.Settings.SSH == nil {
				return nil, fmt.Errorf("a CWP server is read over SSH")
			}
			return &Importer{env: env, s: env.Session}, nil
		},
	})
}

// Importer reads a CWP server.
type Importer struct {
	env      source.Env
	s        *remote.Session
	htaccess map[string]htaccess.Result
	// scanned is what the last scan read, which the transfers it asks for
	// next take rather than reading the server again (transfersRead).
	scanned *server
}

var (
	_ hooks.Importer          = (*Importer)(nil)
	_ source.SecretReader     = (*Importer)(nil)
	_ source.HtaccessReporter = (*Importer)(nil)
	_ source.ZoneWriter       = (*Importer)(nil)
)

// ZoneFile implements source.ZoneWriter: CWP's BIND keeps every zone in
// /var/named.
func (im *Importer) ZoneFile(domain string) (string, bool) {
	if !capabilities.ValidDNSName(domain) || strings.HasPrefix(domain, "*.") {
		return "", false
	}
	return zoneDir + "/" + domain + ".db", true
}

// Htaccess implements source.HtaccessReporter.
func (im *Importer) Htaccess() map[string]htaccess.Result { return im.htaccess }

type account struct {
	name, domain, email, plan string
}

type pkg struct {
	name                                                          string
	diskMB, bandwidthMB, ftp, email, databases, subs, parked, add int64
}

type place struct{ name, domain, user, path string }

type mailbox struct {
	address, hash, name, maildir, domain string
	quota                                int64
	// off is a mailbox CWP has turned off, which receives no mail there.
	off bool
}

type alias struct{ address, gotos, domain string }

// vacation is an automatic reply, which replies between from and until
// when dated, and whenever it is on otherwise.
type vacation struct {
	address, subject, body, from, until string
	dated                               bool
}

type dbUser struct{ user, host, hash string }

type grant struct {
	user, host, db string
	privileges     []string
}

// site is a site of an account, where its files are on the source.
type site struct {
	key, domain, user string
	aliases           []string
	docroot           string
	php               string
	// dir is what is copied, and root the document root within it.
	dir, root string
	exclude   []string
	// outside says dir isn't within the account's home on the source, as
	// written or once links are followed when it was read, so the plan
	// says the site comes over without its files. The copy doesn't rely
	// on it, since the account can change its links any time after: it
	// reads as the account's own user.
	outside bool
}

// homeOf is an account's home on a CWP server.
func homeOf(user string) string { return "/home/" + user }

// within reports whether p is below dir.
func within(p, dir string) bool { return strings.HasPrefix(p, dir+"/") }

// server is what the importer read of a CWP server.
type server struct {
	version, hostname   string
	dbEngine, dbVersion string
	php                 string
	accounts            []account
	packages            []pkg
	domains             []place
	subdomains          []place
	mailDomains         map[string]bool
	mailboxes           []mailbox
	aliases             []alias
	vacations           []vacation
	databases           [][2]string
	dbSizes             map[string]int64
	dbUsers             []dbUser
	grants              []grant
	uids                map[int]string
	ftp                 []FTPUser
	vhosts              map[string]Vhost
	zones               map[string][]byte
	crons               map[string][]byte
	certs               map[string][]byte
	configs             map[string][]byte
	htaccess            map[string][]htaccess.File
	// resolved is where the homes and sites' directories led on the
	// source when it was read, links followed.
	resolved map[string]string
	sizes    map[string]int64
	// missing are the paths du finished without finding.
	missing  map[string]bool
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

// query runs one of Queries in UTF-8, which CWP's tables keep names and
// automatic replies in, whatever the client would talk in otherwise.
func (im *Importer) query(ctx context.Context, name string) ([][]string, error) {
	out, err := im.s.OutputUpTo(ctx, queryOutput, mysqlBin, "--batch", "--skip-column-names", "--default-character-set=utf8mb4", "-e", Queries[name])
	if err != nil {
		return nil, err
	}
	return source.ParseTSV(out, columns[name]), nil
}

// read reads what the importer needs of the server; full adds what only a
// scan needs: sizes, .htaccess files, which sites run PHP and which
// database WordPress uses.
func (im *Importer) read(ctx context.Context, full bool) (*server, error) {
	srv := &server{vhosts: map[string]Vhost{}, dbSizes: map[string]int64{}, mailDomains: map[string]bool{}, sizes: map[string]int64{}, missing: map[string]bool{}}
	host := ""
	if im.env.Settings.SSH != nil {
		host = im.env.Settings.SSH.Host
	}
	ver, ok, err := im.s.ReadFile(ctx, VersionFile)
	if err != nil {
		return nil, err
	}
	if ok {
		srv.version = ParseVersion(ver)
	} else {
		// A release that keeps no version file still has the script its
		// version is checked with, and the plan names no version.
		_, script, err := im.s.ReadFile(ctx, VersionScript)
		if err != nil {
			return nil, err
		}
		if !script {
			return nil, ErrNotCWP.New("host", host, "reason", "it has neither "+VersionFile+" nor "+VersionScript)
		}
	}
	basics, err := im.s.ReadFiles(ctx, []string{"/etc/hostname", "/etc/passwd", ftpPasswd})
	if err != nil {
		return nil, err
	}
	srv.hostname = strings.TrimSpace(string(basics["/etc/hostname"]))
	srv.uids = ParsePasswd(basics["/etc/passwd"])
	srv.ftp = ParseFTPUsers(basics[ftpPasswd])

	rows := map[string][][]string{}
	for _, name := range []string{"version", "accounts", "packages", "domains", "subdomains", "mailDomains", "mailboxes", "aliases",
		"autoresponders", "databases", "databaseSizes", "databaseUsers", "databaseGrants"} {
		q := name
		if v := rows["version"]; name == "databaseUsers" && len(v) > 0 {
			q = usersQuery(v[0][0])
		}
		r, err := im.query(ctx, q)
		if err != nil {
			if name == "accounts" && errors.Is(err, remote.ErrOutputCut) {
				// Too many to read is no sign the server isn't CWP.
				return nil, fmt.Errorf("CWP's accounts can't be read: %w", err)
			}
			if name == "accounts" {
				return nil, ErrNotCWP.New("host", host, "reason", "its accounts can't be read: "+err.Error())
			}
			srv.warn("", "CWP's %s couldn't be read, so they don't come over: %v", name, err)
			continue
		}
		rows[name] = r
	}
	if v := rows["version"]; len(v) > 0 {
		srv.dbVersion, srv.dbEngine = v[0][0], "mysql"
		if strings.Contains(strings.ToLower(v[0][0]), "mariadb") {
			srv.dbEngine = "mariadb"
		}
	}
	for _, r := range rows["accounts"] {
		srv.accounts = append(srv.accounts, account{name: r[0], domain: strings.ToLower(r[1]), email: r[2], plan: r[3]})
	}
	for _, r := range rows["packages"] {
		srv.packages = append(srv.packages, pkg{name: r[0], diskMB: source.Int(r[1]), bandwidthMB: source.Int(r[2]), ftp: source.Int(r[3]),
			email: source.Int(r[4]), databases: source.Int(r[5]), subs: source.Int(r[6]), parked: source.Int(r[7]), add: source.Int(r[8])})
	}
	for _, r := range rows["domains"] {
		srv.domains = append(srv.domains, place{name: strings.ToLower(r[0]), user: r[1], path: path.Clean(r[2])})
	}
	for _, r := range rows["subdomains"] {
		srv.subdomains = append(srv.subdomains, place{name: strings.ToLower(r[0]), domain: strings.ToLower(r[1]), user: r[2], path: path.Clean(r[3])})
	}
	for _, r := range rows["mailDomains"] {
		// Whether CWP has the domain's mail on.
		srv.mailDomains[strings.ToLower(r[0])] = source.Int(r[1]) > 0
	}
	for _, r := range rows["mailboxes"] {
		srv.mailboxes = append(srv.mailboxes, mailbox{address: strings.ToLower(r[0]), hash: r[1], name: r[2], maildir: r[3], quota: source.Int(r[4]), domain: strings.ToLower(r[5]),
			off: source.Int(r[6]) == 0})
	}
	for _, r := range rows["aliases"] {
		srv.aliases = append(srv.aliases, alias{address: strings.ToLower(r[0]), gotos: r[1], domain: strings.ToLower(r[2])})
	}
	for _, r := range rows["autoresponders"] {
		srv.vacations = append(srv.vacations, vacation{address: strings.ToLower(r[0]), subject: r[1], body: r[2], from: r[3], until: r[4], dated: source.Int(r[5]) > 0})
	}
	for _, r := range rows["databases"] {
		srv.databases = append(srv.databases, [2]string{r[0], r[1]})
	}
	for _, r := range rows["databaseSizes"] {
		srv.dbSizes[r[0]] = source.Int(r[1])
	}
	for _, r := range rows["databaseUsers"] {
		srv.dbUsers = append(srv.dbUsers, dbUser{user: r[0], host: r[1], hash: r[2]})
	}
	for _, r := range rows["databaseGrants"] {
		db, ok := unescapeDB(r[2])
		if !ok {
			srv.warn("", "%s@%s has a grant on the pattern %s, which doesn't come over", r[0], r[1], r[2])
			continue
		}
		srv.grants = append(srv.grants, grant{user: r[0], host: r[1], db: db, privileges: Privileges(r[3:])})
	}

	// Apache's virtual hosts, the zones of every domain and the crontab and
	// certificate of every account and site, each read in batches.
	listing, err := im.s.Output(ctx, "/usr/bin/find", vhostDir, "-maxdepth", "1", "-type", "f", "-name", "*.conf", "-print0")
	if err != nil {
		srv.warn("", "Apache's virtual hosts in %s couldn't be listed, so sites come over without the aliases they name, such as www, "+
			"with the document roots CWP's tables keep, and on the server's own PHP rather than their handlers' versions: %v", vhostDir, err)
	}
	vhostFiles := source.ParseFind0(listing)
	files, err := im.s.ReadFiles(ctx, vhostFiles)
	if err != nil {
		return nil, err
	}
	for _, f := range vhostFiles {
		for _, v := range ParseVhosts(files[f]) {
			srv.vhosts[v.Name] = merge([]Vhost{srv.vhosts[v.Name]}, v)[0]
			if srv.vhosts[v.Name].Name == "" {
				srv.vhosts[v.Name] = v
			}
		}
	}
	if err := im.resolveSites(ctx, srv); err != nil {
		return nil, err
	}
	var zonePaths, cronPaths, certPaths []string
	for _, d := range srv.zoneDomains() {
		zonePaths = append(zonePaths, zoneDir+"/"+d+".db")
	}
	for _, a := range srv.accounts {
		cronPaths = append(cronPaths, cronDir+"/"+a.name)
	}
	for _, s := range srv.sites() {
		certPaths = append(certPaths, certDir+"/"+s.domain+".cert")
	}
	all := slices.Concat(zonePaths, cronPaths, certPaths)
	read, err := im.s.ReadFiles(ctx, all)
	if err != nil {
		return nil, err
	}
	srv.zones, srv.crons, srv.certs = map[string][]byte{}, map[string][]byte{}, map[string][]byte{}
	for p, data := range read {
		switch {
		case strings.HasPrefix(p, zoneDir+"/"):
			srv.zones[strings.TrimSuffix(strings.TrimPrefix(p, zoneDir+"/"), ".db")] = data
		case strings.HasPrefix(p, cronDir+"/"):
			srv.crons[strings.TrimPrefix(p, cronDir+"/")] = data
		case strings.HasPrefix(p, certDir+"/"):
			srv.certs[strings.TrimSuffix(strings.TrimPrefix(p, certDir+"/"), ".cert")] = data
		}
	}
	if !full {
		return srv, nil
	}
	if out, err := im.s.Output(ctx, phpBin, "-v"); err == nil {
		srv.php = ParsePHPVersion(out)
	}
	if err := im.readSites(ctx, srv); err != nil {
		return nil, err
	}
	return srv, nil
}

// resolveSites follows the links on the way to each site's directory and
// its account's home on the source, so the plan leaves out the files of a
// site whose directory leads out of its account's home. That is what the
// source said when it was read, and the account can replace a directory
// with a link any time after; what keeps a copy to the account's own files
// is that it reads them as the account's own user (Transfers).
func (im *Importer) resolveSites(ctx context.Context, srv *server) error {
	var paths []string
	for _, s := range srv.sites() {
		paths = append(paths, homeOf(s.user), s.dir)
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
	for _, m := range srv.mailboxes {
		if dir, ok := maildirPath(m.maildir); ok {
			sized = append(sized, dir)
		}
	}
	srv.phpRoots, srv.configs, srv.htaccess = map[string]bool{}, map[string][]byte{}, map[string][]htaccess.File{}
	for start := 0; start < len(sized); start += 200 {
		batch := sized[start:min(start+200, len(sized))]
		res, err := im.s.Run(ctx, append([]string{"/usr/bin/du", "-sb"}, batch...)...)
		if err != nil {
			return err
		}
		for p, n := range source.ParseDu(res.Stdout) {
			srv.sizes[p] = n
		}
		// du sizes every path that is there and exits with 1 when one
		// isn't. One that didn't finish, as one ended by the time limit,
		// may not have got to a path that is there.
		if res.ExitCode == 0 || res.ExitCode == 1 {
			for _, p := range batch {
				if _, ok := srv.sizes[p]; !ok {
					srv.missing[p] = true
				}
			}
		}
	}
	if len(roots) == 0 {
		return nil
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

// maildirPath is a mailbox's Maildir on the source, from postfix's
// maildir column, which is relative to /var/vmail.
func maildirPath(rel string) (string, bool) {
	rel = strings.Trim(rel, "/")
	if rel == "" || strings.Contains(rel, "..") {
		return "", false
	}
	return path.Join(vmailDir, rel), true
}

// zoneDomains are the domains whose zones CWP may keep: each account's
// main domain and its addon domains.
func (srv *server) zoneDomains() []string {
	var out []string
	for _, a := range srv.accounts {
		out = append(out, a.domain)
	}
	for _, d := range srv.domains {
		out = append(out, d.name)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// owner returns the account a domain belongs to.
func (srv *server) owner(domain string) string {
	for _, a := range srv.accounts {
		if a.domain == domain {
			return a.name
		}
	}
	for _, d := range srv.domains {
		if d.name == domain {
			return d.user
		}
	}
	for _, s := range srv.subdomains {
		if s.name+"."+s.domain == domain {
			return s.user
		}
	}
	return ""
}

// webRootNames are document roots whose parent holds the rest of an app,
// such as Laravel's public, so the parent is copied.
var webRootNames = []string{"public", "web", "htdocs", "www", "html", "webroot"}

// sites lists the sites of every account: its main domain, its addon
// domains and its subdomains, with where their files are.
func (srv *server) sites() []site {
	var out []site
	add := func(domain, user, root string) {
		if domain == "" || user == "" {
			return
		}
		v := srv.vhosts[domain]
		if v.Root != "" {
			root = v.Root
		}
		if root == "" || !path.IsAbs(root) {
			return
		}
		s := site{key: source.Key(capabilities.ItemSite, domain), domain: domain, user: user, docroot: path.Clean(root), php: v.PHP}
		for _, a := range v.Aliases {
			if a != domain && !strings.HasPrefix(a, "*.") {
				s.aliases = append(s.aliases, a)
			}
		}
		out = append(out, s)
	}
	for _, a := range srv.accounts {
		add(a.domain, a.name, "/home/"+a.name+"/public_html")
	}
	for _, d := range srv.domains {
		add(d.name, d.user, d.path)
	}
	for _, s := range srv.subdomains {
		add(s.name+"."+s.domain, s.user, s.path)
	}
	for i := range out {
		s := &out[i]
		s.dir, s.root = s.docroot, ""
		parent, base := path.Dir(s.docroot), path.Base(s.docroot)
		home := homeOf(s.user)
		if slices.Contains(webRootNames, base) && within(parent, home) && !isRoot(parent, out) {
			s.dir, s.root = parent, base
		}
		s.outside = !srv.confined(s.dir, home)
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
	im.htaccess, im.scanned = reports, srv
	return inv, nil
}

// transfersRead is what Transfers works from: what the scan just read,
// once, as a scan asks for the transfers of what it found to say what
// can't be copied, and the server as it is now otherwise.
func (im *Importer) transfersRead(ctx context.Context) (*server, error) {
	if srv := im.scanned; srv != nil {
		im.scanned = nil
		return srv, nil
	}
	return im.read(ctx, false)
}

// planKey is the key of a package's plan.
func planKey(name string) string {
	return source.Key(capabilities.ItemPlan, strings.Join(strings.Fields(strings.ToLower(name)), "-"))
}

// inventory turns what was read into the inventory's accounts and items.
func (srv *server) inventory() (*hooks.ImportInventory, map[string]htaccess.Result) {
	inv := &hooks.ImportInventory{Source: capabilities.ArchiveSource{Product: Name, Version: srv.version, Hostname: hostname(srv.hostname)}}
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
	srv.unowned()
	plans := map[string]string{}
	for _, p := range srv.packages {
		limits := map[string]int64{}
		set := func(meter string, v int64) {
			if v > 0 {
				limits[meter] = v
			}
		}
		if p.add > 0 || p.subs > 0 {
			set("web.sites", 1+p.add+p.subs)
		}
		set("web.disk", p.diskMB<<20)
		set("mail.mailboxes", p.email)
		set("databases.databases", p.databases)
		it := capabilities.ArchiveItem{Type: capabilities.ItemPlan, Key: planKey(p.name), Title: p.name, Plan: &capabilities.PlanItem{Name: p.name, Limits: limits}}
		if keep(&inv.Items, it) {
			plans[p.name] = it.Key
		}
	}
	sites := srv.sites()
	for _, a := range srv.accounts {
		acct := hooks.ImportAccount{Account: capabilities.ArchivedAccount{Slug: a.name, Name: a.name, Plan: plans[a.plan]}}
		if capabilities.ValidEmail(a.email) {
			acct.Account.Email = a.email
		}
		if err := acct.Account.ValidateSource(); err != nil {
			srv.warn("", "The account %q doesn't come over: %v", a.name, err)
			continue
		}
		items := &acct.Items
		var dbItems []string
		for _, d := range srv.databases {
			name := d[0]
			if !strings.HasPrefix(name, a.name+"_") {
				continue
			}
			it := capabilities.ArchiveItem{
				Type: capabilities.ItemDatabase, Key: source.Key(capabilities.ItemDatabase, name), Title: name,
				Database: &capabilities.DatabaseItem{Engine: srv.dbEngine, Version: majorMinor(srv.dbVersion), Name: name, Charset: d[1]},
				Data: []capabilities.ItemData{{Name: "dump", Type: capabilities.ContentDatabase, Format: capabilities.FormatSQL,
					Engine: engineVersion(srv.dbEngine, srv.dbVersion), SizeBytes: srv.dbSizes[name]}},
			}
			if keep(items, it) {
				dbItems = append(dbItems, name)
			}
		}
		srv.databaseUsers(a, dbItems, items, keep)
		for _, s := range sites {
			if s.user != a.name {
				continue
			}
			srv.siteItem(s, dbItems, items, keep, reports)
		}
		srv.mailItems(a, items, keep)
		srv.zoneItems(a, items, keep)
		srv.cronItems(a, sites, items, keep)
		srv.ftpItems(a, items, keep)
		capabilities.SortItems(acct.Items)
		inv.Accounts = append(inv.Accounts, acct)
	}
	inv.Warnings = srv.warnings
	if len(inv.Warnings) > 500 {
		inv.Warnings = inv.Warnings[:500]
	}
	return inv, reports
}

// systemDatabases are MariaDB's own databases and CWP's, which belong to
// no account.
var systemDatabases = []string{"information_schema", "mysql", "performance_schema", "sys", "root_cwp", "postfix", "oauthv2", "roundcube"}

// unowned warns of what CWP keeps that belongs to no account, and so
// doesn't come over: databases with tables and the users of accounts'
// databases whose names don't start with an account's name and an
// underscore, as root's own may not, and mail domains no account has.
func (srv *server) unowned() {
	ownedBy := func(name string, exact bool) bool {
		return slices.ContainsFunc(srv.accounts, func(a account) bool { return exact && name == a.name || strings.HasPrefix(name, a.name+"_") })
	}
	for _, d := range srv.databases {
		if !ownedBy(d[0], false) && !slices.Contains(systemDatabases, d[0]) && srv.dbSizes[d[0]] > 0 {
			srv.warn("", "The database %s belongs to no account, as its name doesn't start with an account's name and an underscore, so it doesn't come over; copy it by hand", d[0])
		}
	}
	warned := map[string]bool{}
	for _, g := range srv.grants {
		if warned[g.user] || ownedBy(g.user, true) || !ownedBy(g.db, false) {
			continue
		}
		warned[g.user] = true
		srv.warn("", "The database user %s has grants on %s but belongs to no account, as its name doesn't start with an account's name and an underscore, "+
			"so it doesn't come over; create it again here", g.user, g.db)
	}
	var domains []string
	for d := range srv.mailDomains {
		if srv.owner(d) == "" {
			domains = append(domains, d)
		}
	}
	slices.Sort(domains)
	for _, d := range domains {
		srv.warn("", "The mail domain %s belongs to no account, as no account has the domain, so it doesn't come over with its mailboxes", d)
	}
}

func hostname(h string) string {
	h = strings.TrimSpace(h)
	if len(h) > 253 || strings.ContainsAny(h, " \t/") {
		return ""
	}
	return h
}

// majorMinor keeps a version's first two numbers, such as 10.4 of
// 10.4.31-MariaDB.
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

// usersQuery names the query of Queries that reads the database users'
// hashes on a server of the version SELECT VERSION() answers with:
// databaseUsersPassword where the hashes are in Password, and
// databaseUsers elsewhere.
func usersQuery(version string) string {
	if source.HashInPassword(version) {
		return "databaseUsersPassword"
	}
	return "databaseUsers"
}

func engineVersion(engine, version string) string {
	if v := majorMinor(version); v != "" {
		return engine + " " + v
	}
	return engine
}

type keeper func(*[]capabilities.ArchiveItem, capabilities.ArchiveItem) bool

func (srv *server) databaseUsers(a account, dbs []string, items *[]capabilities.ArchiveItem, keep keeper) {
	byUser := map[string]*capabilities.DatabaseUserItem{}
	var order []string
	for _, u := range srv.dbUsers {
		if u.user != a.name && !strings.HasPrefix(u.user, a.name+"_") {
			continue
		}
		it := byUser[u.user]
		if it == nil {
			it = &capabilities.DatabaseUserItem{Engine: srv.dbEngine, Username: u.user}
			byUser[u.user] = it
			order = append(order, u.user)
		}
		if u.host != "" && !slices.Contains(it.Hosts, u.host) {
			it.Hosts = append(it.Hosts, u.host)
		}
	}
	for _, g := range srv.grants {
		it := byUser[g.user]
		if it == nil || !slices.Contains(dbs, g.db) || len(g.privileges) == 0 {
			continue
		}
		key := source.Key(capabilities.ItemDatabase, g.db)
		if slices.ContainsFunc(it.Grants, func(x capabilities.DatabaseGrant) bool { return x.Database == key }) {
			continue
		}
		it.Grants = append(it.Grants, capabilities.DatabaseGrant{Database: key, Privileges: g.privileges})
	}
	for _, name := range order {
		u := byUser[name]
		keep(items, capabilities.ArchiveItem{Type: capabilities.ItemDatabaseUser, Key: source.Key(capabilities.ItemDatabaseUser, name), Title: name, DatabaseUser: u})
	}
}

func (srv *server) siteItem(s site, dbs []string, items *[]capabilities.ArchiveItem, keep keeper, reports map[string]htaccess.Result) {
	runtime, version := "static", ""
	if s.php != "" || srv.phpRoots[s.docroot] {
		runtime, version = "php", s.php
		if version == "" {
			version = srv.php
		}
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
		// the account's home alone, read as the account's own user.
		res.Home, res.User = homeOf(s.user), s.user
		reports[s.key] = res
		if res.Apache {
			source.ReadsHtaccess(it.Site, srv.php)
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
	if cert, ok := ParseCertificate(srv.certs[s.domain]); ok {
		ckey := source.Key(capabilities.ItemCertificate, s.domain)
		if cert.NotAfter.Before(time.Now()) {
			srv.warn(s.key, "%s's certificate expired on %s, so it doesn't come over; the edge obtains a new one once the domain points here", s.domain, cert.NotAfter.Format(time.DateOnly))
		} else if keep(items, capabilities.ArchiveItem{
			Type: capabilities.ItemCertificate, Key: ckey, Title: s.domain,
			Certificate: &capabilities.CertificateItem{Hosts: cert.Hosts, NotAfter: cert.NotAfter},
			Data:        []capabilities.ItemData{{Name: "pem", Type: capabilities.ContentCertificate, Format: capabilities.FormatPEM}},
		}) {
			it.Site.Certificate = ckey
		}
	}
	keep(items, it)
}

func (srv *server) mailItems(a account, items *[]capabilities.ArchiveItem, keep keeper) {
	domains := map[string]bool{}
	for d := range srv.mailDomains {
		if srv.owner(d) == a.name {
			domains[d] = true
		}
	}
	names := make([]string, 0, len(domains))
	for d := range domains {
		names = append(names, d)
	}
	sort.Strings(names)
	catchAll := map[string]string{}
	for _, al := range srv.aliases {
		if strings.HasPrefix(al.address, "@") && domains[al.domain] {
			for _, g := range strings.Split(al.gotos, ",") {
				if g = strings.ToLower(strings.TrimSpace(g)); capabilities.ValidEmail(g) {
					catchAll[al.domain] = g
					break
				}
			}
		}
	}
	for _, d := range names {
		key := source.Key(capabilities.ItemMailDomain, d)
		if keep(items, capabilities.ArchiveItem{Type: capabilities.ItemMailDomain, Key: key, Title: d,
			MailDomain: &capabilities.MailDomainItem{Domain: d, CatchAll: catchAll[d]}}) && !srv.mailDomains[d] {
			srv.warn(key, "%s's mail was turned off on CWP; it comes over receiving mail", d)
		}
	}
	boxes := map[string]bool{}
	for _, m := range srv.mailboxes {
		if !domains[m.domain] {
			continue
		}
		dir, ok := maildirPath(m.maildir)
		it := capabilities.ArchiveItem{Type: capabilities.ItemMailbox, Key: source.Key(capabilities.ItemMailbox, m.address), Title: m.address,
			Mailbox: &capabilities.MailboxItem{Address: m.address, Name: oneLine(m.name, 200), QuotaBytes: m.quota}}
		// A mailbox has no Maildir until mail first comes to it.
		there := !srv.missing[dir]
		if ok && there {
			it.Data = []capabilities.ItemData{{Name: "mail", Type: capabilities.ContentMailbox, Format: capabilities.FormatMaildir, SizeBytes: srv.sizes[dir]}}
		}
		if keep(items, it) {
			boxes[m.address] = true
			if _, err := source.PasswordHash(m.hash); err != nil {
				srv.warn(it.Key, "%s's password hash isn't one Racksail knows, so its owner sets a new password", m.address)
			}
			if ok && !there {
				srv.warn(it.Key, "%s has no Maildir at %s, as a mailbox has none until mail first comes to it, so it comes over empty; "+
					"scan again if mail comes to it before the switch", m.address, dir)
			}
			if m.off {
				srv.warn(it.Key, "%s was turned off on CWP; it comes over receiving mail", m.address)
			}
		}
	}
	for _, al := range srv.aliases {
		if !domains[al.domain] || strings.HasPrefix(al.address, "@") {
			continue
		}
		var dests []string
		for _, g := range strings.Split(al.gotos, ",") {
			g = strings.ToLower(strings.TrimSpace(g))
			if g == al.address || g == "" || autoreplyAddress(g) {
				continue
			}
			if !capabilities.ValidEmail(g) {
				srv.warn(source.Key(capabilities.ItemMailAlias, al.address), "%s goes on to %q, which isn't an address, so that part doesn't come over", al.address, g)
				continue
			}
			dests = append(dests, g)
		}
		if len(dests) == 0 {
			// A mailbox's alias to itself, which postfixadmin keeps for
			// every mailbox.
			continue
		}
		if boxes[al.address] {
			// A mailbox's forward, which an alias of the mailbox's own
			// address can't be here.
			srv.warn(source.Key(capabilities.ItemMailbox, al.address), "%s forwards its mail to %s, which doesn't come over; set the forward up again in the mailbox's settings",
				al.address, strings.Join(dests, ", "))
			continue
		}
		keep(items, capabilities.ArchiveItem{Type: capabilities.ItemMailAlias, Key: source.Key(capabilities.ItemMailAlias, al.address), Title: al.address,
			MailAlias: &capabilities.MailAliasItem{Address: al.address, Destinations: dests}})
	}
	for _, v := range srv.vacations {
		if !boxes[v.address] {
			continue
		}
		ar := &capabilities.AutoresponderItem{Address: v.address, Subject: oneLine(v.subject, 200), Body: v.body}
		if v.dated {
			ar.Start, ar.End = dateOf(v.from), dateOf(v.until)
		}
		if ar.Subject == "" {
			ar.Subject = "Automatic reply"
		}
		keep(items, capabilities.ArchiveItem{Type: capabilities.ItemAutoresponder, Key: source.Key(capabilities.ItemAutoresponder, v.address), Title: v.address, Autoresponder: ar})
	}
}

// autoreplyAddress reports whether an alias's destination is the address
// postfixadmin's automatic replies go through, jo#example.com at its
// autoreply domain for jo@example.com. The reply comes over as one of its
// own, so that address is no forward.
func autoreplyAddress(a string) bool {
	local, domain, _ := strings.Cut(a, "@")
	return strings.Contains(local, "#") && strings.HasPrefix(domain, "autoreply.")
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }), " ")
	if len([]rune(s)) > n {
		s = string([]rune(s)[:n])
	}
	return strings.TrimSpace(s)
}

func dateOf(s string) time.Time {
	for _, layout := range []string{time.DateTime, time.DateOnly} {
		if t, err := time.Parse(layout, strings.TrimSpace(s)); err == nil && t.Year() > 1970 && t.Year() < 3000 {
			return t.UTC()
		}
	}
	return time.Time{}
}

func (srv *server) zoneItems(a account, items *[]capabilities.ArchiveItem, keep keeper) {
	for _, d := range srv.zoneDomains() {
		data, ok := srv.zones[d]
		if !ok || srv.owner(d) != a.name {
			continue
		}
		z, err := source.ParseZone(d, data)
		key := source.Key(capabilities.ItemDNSZone, d)
		if err != nil {
			srv.warn("", "The zone of %s doesn't come over: %v", d, err)
			continue
		}
		for _, w := range z.Warnings {
			srv.warn(key, "%s: %s, so it doesn't come over", d, w)
		}
		keep(items, capabilities.ArchiveItem{Type: capabilities.ItemDNSZone, Key: key, Title: d, DNSZone: z.Item})
	}
}

func (srv *server) cronItems(a account, sites []site, items *[]capabilities.ArchiveItem, keep keeper) {
	jobs, warnings := source.ParseCrontab(srv.crons[a.name])
	for _, w := range warnings {
		srv.warn("", "%s's crontab: %s", a.name, w)
	}
	home := "/home/" + a.name + "/"
	for i, j := range jobs {
		key := source.Key(capabilities.ItemCronJob, a.name+"-"+strconv.Itoa(i+1))
		it := capabilities.ArchiveItem{Type: capabilities.ItemCronJob, Key: key, Title: j.Schedule + " " + oneLine(j.Command, 80),
			CronJob: &capabilities.CronJobItem{Schedule: j.Schedule, Command: j.Command}}
		for _, s := range sites {
			if s.user == a.name && strings.Contains(j.Command, s.docroot+"/") {
				it.CronJob.Site = s.key
				break
			}
		}
		if keep(items, it) && strings.Contains(j.Command, home) {
			srv.warn(key, "The job at %s names paths under %s, which are in the account's own directory here; check its command once it is imported", j.Schedule, home)
		}
	}
}

func (srv *server) ftpItems(a account, items *[]capabilities.ArchiveItem, keep keeper) {
	home := "/home/" + a.name
	for _, u := range srv.ftp {
		if srv.uids[u.UID] != a.name {
			continue
		}
		rel := ""
		if u.Home != home {
			if !strings.HasPrefix(u.Home, home+"/") {
				srv.warn("", "The FTP user %s is kept to %s, outside %s's files, so it doesn't come over", u.Login, u.Home, a.name)
				continue
			}
			rel = strings.TrimPrefix(u.Home, home+"/")
			// public_html is where the account's main site's files are,
			// which are the site's directory here.
		}
		key := source.Key(capabilities.ItemSFTPUser, u.Login)
		if keep(items, capabilities.ArchiveItem{Type: capabilities.ItemSFTPUser, Key: key, Title: u.Login,
			SFTPUser: &capabilities.SFTPUserItem{Username: u.Login, Home: rel}}) {
			where := "the folder " + rel + " of the account's files"
			if rel == "" {
				where = "the account's files"
			}
			password := "with the password it has there"
			if _, err := source.PasswordHash(u.Hash); err != nil {
				password = "without a password, as Pure-FTPd keeps its own in a form Racksail can't carry over, so give it one here"
			}
			srv.warn(key, "%s used FTP, which Racksail doesn't serve, so it comes over as an SFTP user kept to %s, %s; the sites' files are in folders of their own here, so check that it reaches what it should",
				u.Login, where, password)
		}
	}
}

// Transfers implements hooks.Importer: sites' files and mailboxes with
// rsync, databases with mysqldump and certificates as their files. A
// site's files are read as its account's own user, which owns them and
// every directory on the way below its home: the source is read as root,
// and an account that replaced one of those with a link to something only
// root reads, at any time, would otherwise find it among its files here.
// What the account's user can't read in its own site stays behind, and
// the copy says so.
func (im *Importer) Transfers(ctx context.Context, items []capabilities.ArchiveItem) ([]hooks.ImportTransfer, error) {
	srv, err := im.transfersRead(ctx)
	if err != nil {
		return nil, err
	}
	ep := im.env.Settings.Endpoint()
	sites := map[string]site{}
	for _, s := range srv.sites() {
		sites[s.key] = s
	}
	boxes := map[string]string{}
	for _, m := range srv.mailboxes {
		boxes[source.Key(capabilities.ItemMailbox, m.address)] = m.maildir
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
				Command: []string{dumpBin, "--single-transaction", "--quick", "--routines", "--triggers", "--events", "--hex-blob",
					"--default-character-set=utf8mb4", "--no-tablespaces", it.Database.Name}})
		case capabilities.ItemMailbox:
			dir, ok := maildirPath(boxes[it.Key])
			if _, has := it.DataNamed("mail"); !ok || !has {
				continue
			}
			out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "mail", Method: hooks.TransferRsync, SSH: ep, Path: dir, SizeBytes: sizeOf(it, "mail")})
		case capabilities.ItemCertificate:
			domain := strings.TrimPrefix(it.Key, string(capabilities.ItemCertificate)+":")
			out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "pem", Method: hooks.TransferRsync, SSH: ep, Path: certDir + "/" + domain + ".cert"})
		}
	}
	return out, nil
}

func sizeOf(it capabilities.ArchiveItem, name string) int64 {
	d, _ := it.DataNamed(name)
	return d.SizeBytes
}

// Secrets implements source.SecretReader: mailboxes', database users' and
// FTP users' password hashes, and certificates' keys.
func (im *Importer) Secrets(ctx context.Context, items []capabilities.ArchiveItem) ([]capabilities.ArchiveSecret, error) {
	srv, err := im.read(ctx, false)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	var certs, files []string
	for _, it := range items {
		want[it.Key] = true
		if it.Type == capabilities.ItemCertificate {
			domain := strings.TrimPrefix(it.Key, string(capabilities.ItemCertificate)+":")
			certs = append(certs, domain)
			files = append(files, keyDir+"/"+domain+".key", certDir+"/"+domain+".bundle")
		}
	}
	var out []capabilities.ArchiveSecret
	add := func(key, name, value string) {
		if want[key] && value != "" {
			out = append(out, capabilities.ArchiveSecret{Item: key, Name: name, Value: value})
		}
	}
	for _, m := range srv.mailboxes {
		if h, err := source.PasswordHash(m.hash); err == nil {
			add(source.Key(capabilities.ItemMailbox, m.address), "passwordHash", h)
		}
	}
	seen := map[string]bool{}
	for _, u := range srv.dbUsers {
		if h, ok := source.DatabaseHash(u.hash); ok && !seen[u.user] {
			seen[u.user] = true
			add(source.Key(capabilities.ItemDatabaseUser, u.user), "passwordHash", h)
		}
	}
	for _, u := range srv.ftp {
		if h, err := source.PasswordHash(u.Hash); err == nil {
			add(source.Key(capabilities.ItemSFTPUser, u.Login), "passwordHash", h)
		}
	}
	read, err := im.s.ReadFiles(ctx, files)
	if err != nil {
		return nil, err
	}
	for _, domain := range certs {
		k := source.Key(capabilities.ItemCertificate, domain)
		add(k, "key", string(read[keyDir+"/"+domain+".key"]))
		// The authorities that signed it are in a bundle of their own,
		// which the copy of its file leaves behind, so its chain comes
		// with the key.
		add(k, "chain", Chain(srv.certs[domain], read[certDir+"/"+domain+".bundle"]))
	}
	return out, nil
}
