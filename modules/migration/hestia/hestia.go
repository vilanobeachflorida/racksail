// Package hestia imports from HestiaCP and VestaCP backups, the archive
// v-backup-user writes of a user, uploaded or fetched over HTTPS: the user
// with its package as a plan, web domains with their aliases, document
// roots, PHP versions and certificates, databases with their users, mail
// domains with their mailboxes, aliases, catch-alls, automatic replies and
// password hashes, DNS zones, cron jobs, and FTP users, who become SFTP
// users. It reads the settings the backup keeps, lines of KEY='value'
// pairs, and has the migration take the data out of the archives the
// backup holds: each web domain's files, each mail domain's mailboxes and
// each database's compressed dump. A scan reads the first lines of the
// dumps, and the .htaccess files of the sites Apache served out of the
// archives of their files, as far as it reads them.
package hestia

import (
	"context"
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
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/migration/htaccess"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// Name is the source's name in a migration's settings.
const Name = "hestiacp"

// ErrNotHestia is what a scan of an archive that isn't a backup of a
// HestiaCP or VestaCP user answers.
var ErrNotHestia = i18n.Define("migration.not_hestia", http.StatusUnprocessableEntity,
	"{archive} doesn't look like a HestiaCP or VestaCP backup: {reason}. Upload the .tar file the panel's backups page downloads, as it is.")

func init() {
	source.Register(source.Source{
		Name: Name, Title: "HestiaCP or VestaCP",
		Description: "A user's sites, databases, mail, DNS zones, cron jobs, certificates and FTP users from a HestiaCP or VestaCP backup, uploaded or fetched over HTTPS.",
		Reaches:     []source.Reach{source.ReachUpload, source.ReachDownload},
		Open: func(_ context.Context, env source.Env) (hooks.Importer, error) {
			if env.Archive == nil {
				return nil, fmt.Errorf("a HestiaCP or VestaCP backup is read from an archive, uploaded or fetched")
			}
			return &Importer{env: env, arc: env.Archive}, nil
		},
	})
}

// Importer reads a HestiaCP or VestaCP backup.
type Importer struct {
	env source.Env
	arc archive
	// htaccess is what the .htaccess files of the sites Apache served came
	// to, by the site's key, once Scan read them.
	htaccess map[string]htaccess.Result
}

// archive is what the importer reads of the backup's archive: what it
// holds, and the settings files in it.
type archive interface {
	List(ctx context.Context) ([]remote.ArchiveEntry, bool, error)
	ReadFiles(ctx context.Context, max int64, names ...string) (map[string][]byte, error)
}

var (
	_ hooks.Importer          = (*Importer)(nil)
	_ source.SecretReader     = (*Importer)(nil)
	_ source.HtaccessReporter = (*Importer)(nil)
)

// Scan implements hooks.Importer.
func (im *Importer) Scan(ctx context.Context) (*hooks.ImportInventory, error) {
	b, err := im.read(ctx, true)
	if err != nil {
		return nil, err
	}
	inv, reports, err := b.inventory()
	if err != nil {
		return nil, err
	}
	im.htaccess = reports
	return inv, nil
}

// Htaccess implements source.HtaccessReporter. The reports name no home on
// the old server, which a backup doesn't reach, so the password files of
// protected directories are set by hand.
func (im *Importer) Htaccess() map[string]htaccess.Result { return im.htaccess }

type keeper func(*[]capabilities.ArchiveItem, capabilities.ArchiveItem) bool

// site is a site of the backup, with where its files are in it.
type site struct {
	key, domain string
	web         *web
	aliases     []string
	// from is the web domain whose archive holds the site's files, dir
	// what is copied of it and root the document root within that.
	from      *web
	dir, root string
	// docroot is the document root within the domain's directory on the
	// panel, and cert the certificate the backup keeps of it.
	docroot string
	cert    string
	// notes are what the plan says of the site's names and files.
	notes []string
}

func (s *site) note(format string, args ...any) {
	s.notes = append(s.notes, fmt.Sprintf(format, args...))
}

// webRootNames are document roots whose parent holds the rest of an app,
// such as Laravel's public, so the parent is copied.
var webRootNames = []string{"public", "web", "htdocs", "www", "html", "webroot"}

// maxAliases is the most names a site answers on besides its domain.
const maxAliases = 100

// findSites lists the backup's web domains as sites, with where their
// files are in it.
func (b *backup) findSites() []site {
	byDir := map[string]*web{}
	for _, w := range b.webs {
		byDir[w.dir] = w
	}
	base := path.Join(b.home, "web") + "/"
	var out []site
	for _, w := range b.webs {
		s := site{key: source.Key(capabilities.ItemSite, w.domain), domain: w.domain, web: w, from: w, docroot: "public_html"}
		// However many aliases a domain lists, its notes stay few, so they
		// don't push the plan's other warnings out of those it keeps.
		bad, past := 0, ""
		for _, a := range List(Text(w.conf["ALIAS"]), ",") {
			switch name := Alias(a); {
			case name == "":
				if bad++; bad <= maxNamed {
					s.note("%s's alias %q isn't a domain name, so the site doesn't answer on it here", w.domain, oneLine(a, 255))
				}
			case name == w.domain || slices.Contains(s.aliases, name):
			case len(s.aliases) == maxAliases:
				if past == "" {
					past = name
				}
			default:
				s.aliases = append(s.aliases, name)
			}
		}
		if bad > maxNamed {
			s.note("%s has %d more aliases that aren't domain names, which the site doesn't answer on here either", w.domain, bad-maxNamed)
		}
		if past != "" {
			s.note("%s answered on more than %d other names, so %s and those after it don't come over", w.domain, maxAliases, past)
		}
		root := absolute(strings.TrimSpace(w.conf["CUSTOM_DOCROOT"]))
		if root == "" {
			root = w.vhost.Root
		}
		if rest, ok := strings.CutPrefix(root, base); ok {
			dir, rel, _ := strings.Cut(rest, "/")
			switch other := byDir[dir]; {
			case other == nil:
				s.note("%s's document root was %s, in the files of a domain the backup doesn't have, so the site comes over with its own public_html", w.domain, root)
			case rel == "":
				s.note("%s's document root was the whole of %s, so the site comes over with its public_html", w.domain, root)
				s.from = other
			default:
				s.from, s.docroot = other, rel
				if other != w {
					s.note("%s's document root was %s, in %s's files, so its files come out of the backup's archive of those", w.domain, root, other.domain)
				}
			}
		} else if root != "" {
			s.note("%s's document root was %s, outside the user's web domains, so the site comes over with its own public_html", w.domain, root)
		}
		out = append(out, s)
	}
	isRoot := func(from *web, rel string) bool {
		return slices.ContainsFunc(out, func(o site) bool { return o.from == from && o.docroot == rel })
	}
	for i := range out {
		s := &out[i]
		s.dir = s.docroot
		parent, name := path.Dir(s.docroot), path.Base(s.docroot)
		if parent != "." && slices.Contains(webRootNames, name) && !isRoot(s.from, parent) {
			s.dir, s.root = parent, name
		}
	}
	for i := range out {
		s := &out[i]
		for _, o := range out {
			if rel, ok := nested(s, o); ok {
				s.note("%s's files hold %s, which %s served: it comes over with %s, or with %s when %s isn't chosen", s.domain, path.Join(s.dir, rel), o.domain, o.domain, s.domain, o.domain)
			}
		}
	}
	return out
}

// nested reports whether the folder another site's files are copied from
// is within a site's, and where in it.
func nested(s *site, o site) (string, bool) {
	if o.key == s.key || o.from != s.from {
		return "", false
	}
	return strings.CutPrefix(o.dir, s.dir+"/")
}

// excludeOf are the patterns a site's copy leaves out: the folders of the
// sites chosen to come over whose files are within its own, which come
// over with them instead.
func excludeOf(s *site, sites []site, chosen map[string]bool) []string {
	var out []string
	for _, o := range sites {
		if rel, ok := nested(s, o); ok && chosen[o.key] {
			out = append(out, "/"+globEscape(rel)+"/")
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// planKey is the key of a package's plan.
func planKey(name string) string {
	return source.Key(capabilities.ItemPlan, strings.Join(strings.Fields(strings.ToLower(name)), "-"))
}

// inventory turns what was read into the inventory's account and items,
// with what the .htaccess files of the sites Apache served came to.
func (b *backup) inventory() (*hooks.ImportInventory, map[string]htaccess.Result, error) {
	inv := &hooks.ImportInventory{Source: capabilities.ArchiveSource{Product: b.product}}
	keys := map[string]bool{}
	keep := func(list *[]capabilities.ArchiveItem, it capabilities.ArchiveItem) bool {
		if keys[it.Key] {
			return false
		}
		if err := it.Validate(); err != nil {
			b.warn("", "%s doesn't come over: %v", it.Title, err)
			return false
		}
		keys[it.Key] = true
		*list = append(*list, it)
		return true
	}
	acct := hooks.ImportAccount{Account: capabilities.ArchivedAccount{Slug: b.user, Name: b.displayName()}}
	if e := strings.TrimSpace(b.conf["CONTACT"]); capabilities.ValidEmail(e) {
		acct.Account.Email = e
	}
	if it, ok := b.planItem(); ok && keep(&inv.Items, it) {
		acct.Account.Plan = it.Key
	}
	if err := acct.Account.ValidateSource(); err != nil {
		return nil, nil, err
	}
	if strings.EqualFold(b.conf["SUSPENDED"], "yes") {
		b.warn("", "%s was suspended on the panel; the account comes over active", b.user)
	}
	b.excluded()
	items := &acct.Items
	reports := map[string]htaccess.Result{}
	b.databaseItems(items, keep)
	for i := range b.sites {
		b.siteItem(&b.sites[i], items, keep, reports)
	}
	b.ftpItems(b.sites, items, keep)
	b.mailItems(items, keep)
	b.zoneItems(items, keep)
	b.cronItems(b.sites, items, keep)
	if len(b.webs) > 0 {
		b.warn("", "Each site comes over with its document root's folder; what the backup keeps beside it, such as private, cgi-bin and document_errors, stays in the backup")
	}
	if len(b.userDirs) > 0 {
		names := b.userDirs
		if len(names) > 10 {
			names = append(slices.Clone(names[:10]), "…")
		}
		b.warn("", "The backup's archives of the rest of %s's home, in user_dir (%s), stay behind: SSH keys and files outside the sites, mail and databases are set up again by hand",
			b.user, strings.Join(names, ", "))
	}
	capabilities.SortItems(acct.Items)
	inv.Accounts = []hooks.ImportAccount{acct}
	inv.Warnings = b.warnings
	if len(inv.Warnings) > 500 {
		inv.Warnings = inv.Warnings[:500]
	}
	return inv, reports, nil
}

// excludedKinds are the kinds of the backup's exclusions that keep whole
// domains or databases out of it, with what the plan says of them.
var excludedKinds = []struct{ kind, all, one string }{
	{"WEB", "The backup's exclusions kept all of %s's web domains out of it, so no site comes over",
		"The backup's exclusions kept the web domain %s out of it, so its site doesn't come over"},
	{"MAIL", "The backup's exclusions kept all of %s's mail out of it, so no mail domain comes over",
		"The backup's exclusions kept the mail domain %s out of it, so its mail doesn't come over"},
	{"DB", "The backup's exclusions kept all of %s's databases out of it, so no database comes over",
		"The backup's exclusions kept the database %s out of it, so it doesn't come over"},
	{"DNS", "The backup's exclusions kept all of %s's DNS zones out of it, so no zone comes over",
		"The backup's exclusions kept the zone of %s out of it, so it doesn't come over"},
	{"CRON", "The backup's exclusions kept all of %s's cron jobs out of it, so no job comes over", ""},
}

// excluded says what the backup's exclusions kept out of it whole, which
// is missing from it.
func (b *backup) excluded() {
	for _, k := range excludedKinds {
		if b.excludes.all(k.kind) {
			b.warn("", k.all, b.user)
			continue
		}
		if k.one == "" {
			continue
		}
		said := 0
		for _, n := range b.excludes.whole(k.kind) {
			// What the backup has all the same wasn't kept out of it.
			if !b.holds(k.kind, n) && said < 20 {
				said++
				b.warn("", k.one, oneLine(n, 255))
			}
		}
	}
}

// holds reports whether the backup has a domain of a kind of its
// exclusions, by its directory's name or its name, or a database.
func (b *backup) holds(kind, name string) bool {
	d := Domain(name)
	switch kind {
	case "WEB":
		return slices.ContainsFunc(b.webs, func(w *web) bool { return w.dir == name || w.domain == d })
	case "MAIL":
		return slices.ContainsFunc(b.mails, func(m *mailDomain) bool { return m.dir == name || m.domain == d })
	case "DNS":
		return slices.ContainsFunc(b.zones, func(z *zone) bool { return z.dir == name || z.domain == d })
	}
	return slices.ContainsFunc(b.dbs, func(db *database) bool { return db.name == name })
}

// displayName is the user's name as people know it: NAME, or the first
// and last names older versions keep.
func (b *backup) displayName() string {
	name := Text(b.conf["NAME"])
	if strings.TrimSpace(name) == "" {
		name = Text(b.conf["FNAME"]) + " " + Text(b.conf["LNAME"])
	}
	return oneLine(name, 200)
}

// planItem is the user's package as a plan, with its limits: the
// package's own settings, which the panel copies into the user's.
func (b *backup) planItem() (capabilities.ArchiveItem, bool) {
	name := oneLine(Text(b.conf["PACKAGE"]), 200)
	if name == "" {
		return capabilities.ArchiveItem{}, false
	}
	limits := map[string]int64{}
	set := func(meter string, v int64, ok bool) {
		if ok && v > 0 {
			limits[meter] = v
		}
	}
	webs, okWebs := Limit(b.conf["WEB_DOMAINS"])
	set("web.sites", webs, okWebs)
	domains, okDomains := Limit(b.conf["MAIL_DOMAINS"])
	set("mail.domains", domains, okDomains)
	// The panels limit mailboxes per mail domain.
	if perDomain, ok := Limit(b.conf["MAIL_ACCOUNTS"]); ok && okDomains && domains > 0 && perDomain > 0 && perDomain < 1<<31 && domains < 1<<31 {
		set("mail.mailboxes", perDomain*domains, true)
	}
	dbs, okDBs := Limit(b.conf["DATABASES"])
	set("databases.databases", dbs, okDBs)
	set("databases.users", dbs, okDBs)
	set("hosting.disk", mebibytes(b.conf["DISK_QUOTA"]), true)
	set("hosting.bandwidth", mebibytes(b.conf["BANDWIDTH"]), true)
	it := capabilities.ArchiveItem{Type: capabilities.ItemPlan, Key: planKey(name), Title: name, Plan: &capabilities.PlanItem{Name: name, Limits: limits}}
	switch shell := path.Base(strings.TrimSpace(b.conf["SHELL"])); shell {
	case "", ".", "/", "nologin", "false":
	default:
		it.Plan.Features = []string{"hosting.shell"}
	}
	return it, true
}

func (b *backup) databaseItems(items *[]capabilities.ArchiveItem, keep keeper) {
	users := map[string]*capabilities.DatabaseUserItem{}
	hashes := map[string]string{}
	var order []string
	for _, d := range b.dbs {
		key := source.Key(capabilities.ItemDatabase, d.name)
		it := capabilities.ArchiveItem{Type: capabilities.ItemDatabase, Key: key, Title: d.name,
			Database: &capabilities.DatabaseItem{Engine: d.engine, Version: d.version, Name: d.name}}
		if cs := strings.ToLower(strings.TrimSpace(d.conf["CHARSET"])); d.engine != "postgresql" && charset.MatchString(cs) {
			it.Database.Charset = cs
		}
		if d.dump != "" {
			size := mebibytes(d.conf["U_DISK"])
			if size == 0 {
				size = b.sizes[d.dump]
			}
			it.Data = []capabilities.ItemData{{Name: "dump", Type: capabilities.ContentDatabase, Format: capabilities.FormatSQL,
				Engine: engineVersion(d.engine, d.version), SizeBytes: size}}
		} else {
			b.warn(key, "The backup has no dump of %s, so the database comes over empty", d.name)
		}
		if !keep(items, it) {
			continue
		}
		if strings.EqualFold(d.conf["SUSPENDED"], "yes") {
			b.warn(key, "%s was suspended on the panel; it comes over in use", d.name)
		}
		name := strings.TrimSpace(d.conf["DBUSER"])
		if name == "" {
			b.warn(key, "%s has no user in the backup, so it comes over without one", d.name)
			continue
		}
		u := users[name]
		if u == nil {
			u = &capabilities.DatabaseUserItem{Engine: d.engine, Username: name, Hosts: []string{"localhost"}}
			users[name] = u
			order = append(order, name)
			hashes[name] = d.conf["MD5"]
		} else if u.Engine != d.engine {
			b.warn(key, "%s's user %s is a user of another engine's databases too, so it comes over without %s", d.name, name, d.name)
			continue
		}
		u.Grants = append(u.Grants, capabilities.DatabaseGrant{Database: key, Privileges: []string{"ALL"}})
	}
	for _, name := range order {
		u := users[name]
		key := source.Key(capabilities.ItemDatabaseUser, name)
		if keep(items, capabilities.ArchiveItem{Type: capabilities.ItemDatabaseUser, Key: key, Title: name, DatabaseUser: u}) {
			if _, ok := databaseHash(u.Engine, hashes[name]); !ok {
				b.warn(key, "%s's password hash isn't one Racksail takes, so it gets a new password; set it where the user's sites connect", name)
			}
		}
	}
}

var charset = lazyregexp.New(`^[a-z0-9_]{1,32}$`)

// databaseHash is a database user's password hash as its engine keeps it.
func databaseHash(engine, h string) (string, bool) {
	if engine == "postgresql" {
		return source.PostgresHash(h)
	}
	return source.DatabaseHash(h)
}

func (b *backup) siteItem(s *site, items *[]capabilities.ArchiveItem, keep keeper, reports map[string]htaccess.Result) {
	w := s.web
	runtime, php := "php", BackendPHP(w.conf["BACKEND"])
	if php == "" {
		php = w.vhost.PHP
	}
	if strings.EqualFold(w.conf["BACKEND"], "no-php") || strings.EqualFold(w.conf["TPL"], "no-php") {
		runtime, php = "static", ""
	}
	it := capabilities.ArchiveItem{
		Type: capabilities.ItemSite, Key: s.key, Title: s.domain,
		Site: &capabilities.SiteItem{Domain: s.domain, Aliases: s.aliases, Root: s.root, Runtime: runtime, RuntimeVersion: php},
	}
	for _, n := range s.notes {
		b.warn(s.key, "%s", n)
	}
	if s.from.data != "" {
		size := mebibytes(s.from.conf["U_DISK"])
		if size == 0 {
			size = b.sizes[s.from.data]
		}
		it.Data = []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar, SizeBytes: size}}
		b.keptPaths(s)
	} else {
		b.warn(s.key, "The backup has no archive of %s's files, so the site comes over without them", s.from.domain)
	}
	if w.apache && s.from.data != "" {
		b.htaccessOf(s, it.Site, php, reports)
	}
	if strings.EqualFold(w.conf["SUSPENDED"], "yes") {
		b.warn(s.key, "%s was suspended on the panel; the site comes over serving", s.domain)
	}
	if strings.EqualFold(w.conf["SSL_HOME"], "single") {
		b.warn(s.key, "%s served HTTPS from public_shtml, a folder of its own, which stays behind: here the same files serve both", s.domain)
	}
	if r := strings.TrimSpace(Text(w.conf["REDIRECT"])); r != "" {
		b.warn(s.key, "%s redirected to %s, which doesn't come over; set the redirect up in the site's settings", s.domain, oneLine(r, 255))
	}
	if strings.TrimSpace(w.conf["AUTH_USER"]) != "" {
		b.warn(s.key, "%s was protected by a password, which doesn't come over; protect it again in the site's settings", s.domain)
	}
	if len(w.custom) > 0 {
		b.warn(s.key, "%s had settings of its own added to its web server's (%s), which don't come over", s.domain, strings.Join(w.custom, ", "))
	}
	b.certificateItem(s, it.Site, items, keep)
	keep(items, it)
}

// keptPaths says which paths of a site's folder the backup's exclusions
// kept out of the archive of its files: those within the folder, or
// patterns that may match in it.
func (b *backup) keptPaths(s *site) {
	var kept []string
	for _, p := range b.excludes.webPaths(s.from.dir) {
		rel := strings.TrimSuffix(path.Clean("/" + p)[1:], "/*")
		if rel == "" || rel == s.dir || strings.HasPrefix(rel, s.dir+"/") || strings.HasPrefix(s.dir, rel+"/") || strings.ContainsAny(rel, "*?[") {
			kept = append(kept, oneLine(p, 255))
		}
	}
	if len(kept) > 10 {
		kept = append(kept[:10], "…")
	}
	if len(kept) > 0 {
		b.warn(s.key, "The backup's exclusions kept %s of %s's files out of it, so they don't come over", strings.Join(kept, ", "), s.from.domain)
	}
}

// htaccessOf has a site Apache served run on the Apache-compatible stack
// when its .htaccess files say things only Apache does, as the scan read
// them out of the archive of its files, and says when it couldn't.
func (b *backup) htaccessOf(s *site, it *capabilities.SiteItem, php string, reports map[string]htaccess.Result) {
	if s.from.htaccess == nil {
		why := s.from.unread
		if why == "" {
			why = "the scan didn't read the archive of its files"
		}
		b.warn(s.key, "%s ran on Apache, but %s, so its .htaccess files weren't read and it runs on the native stack: check them once its files are copied, and move it to the Apache-compatible stack if they say things only Apache does",
			s.domain, why)
		return
	}
	var files []htaccess.File
	for name, data := range s.from.htaccess {
		if rel, ok := b.htaccessPath(s, name); ok {
			files = append(files, htaccess.File{Path: rel, Data: data})
		}
	}
	if len(files) == 0 {
		return
	}
	res := htaccess.Translate(files)
	reports[s.key] = res
	if res.Apache {
		source.ReadsHtaccess(it, php)
	}
	apache := 0
	for _, l := range res.Lines {
		switch {
		case l.Outcome == htaccess.Apache && apache < 3:
			apache++
			b.warn(s.key, "%s: line %d of %s, %q, is something only Apache does, so the site runs on the Apache-compatible stack", s.domain, l.Line, l.File, l.Text)
		case l.Outcome == htaccess.Setting:
			b.warn(s.key, "%s: %s sets %s for PHP, which PHP-FPM doesn't read there; set it in the site's PHP settings", s.domain, l.File, l.Value)
		}
	}
}

// htaccessPath is where a .htaccess file of a domain's archive is within a
// site's document root, when it is the site's: those within another
// site's document root inside it are that site's.
func (b *backup) htaccessPath(s *site, name string) (string, bool) {
	rel, ok := strings.CutPrefix(name, s.docroot+"/")
	if !ok {
		return "", false
	}
	for _, o := range b.sites {
		if o.key != s.key && o.from == s.from && len(o.docroot) > len(s.docroot) && strings.HasPrefix(name, o.docroot+"/") {
			return "", false
		}
	}
	return rel, true
}

// certificate finds the certificate the backup keeps of a web domain: the
// file of the backup that holds it, with what it is for, or why it doesn't
// come over. The panels keep it with its chain in .pem, and alone in .crt.
func (b *backup) certificate(w *web) (member string, cert Certificate, problem string) {
	dir := "web/" + w.dir + "/" + b.panel + "/" + w.dir
	if !strings.EqualFold(w.conf["SSL"], "yes") || !b.has(dir+".crt") && !b.has(dir+".pem") {
		return "", Certificate{}, ""
	}
	if !b.has(dir + ".key") {
		return "", Certificate{}, fmt.Sprintf("The backup has %s's certificate without its key, so it doesn't come over", w.domain)
	}
	member = dir + ".pem"
	if data := b.files[member]; data == nil || HasPrivateKey(data) {
		member = dir + ".crt"
	}
	cert, ok := ParseCertificate(b.files[member])
	switch {
	case !ok && b.files[member] == nil && (b.unread[dir+".crt"] || b.unread[dir+".pem"]):
		return "", Certificate{}, fmt.Sprintf("%s's certificate wasn't read, as the backup's settings come to more than a scan reads of them, so it doesn't come over", w.domain)
	case !ok:
		return "", Certificate{}, fmt.Sprintf("%s's certificate can't be read, so it doesn't come over", w.domain)
	case cert.NotAfter.Before(time.Now()):
		return "", Certificate{}, fmt.Sprintf("%s's certificate expired on %s, so it doesn't come over", w.domain, cert.NotAfter.Format(time.DateOnly))
	}
	return member, cert, ""
}

// certificateItem has a site's certificate come over, when the backup
// keeps one that is still valid, with its key.
func (b *backup) certificateItem(s *site, it *capabilities.SiteItem, items *[]capabilities.ArchiveItem, keep keeper) {
	member, cert, problem := b.certificate(s.web)
	if problem != "" {
		b.warn(s.key, "%s; the edge obtains a new one once the domain points here", problem)
		return
	}
	if member == "" {
		return
	}
	key := source.Key(capabilities.ItemCertificate, s.domain)
	if keep(items, capabilities.ArchiveItem{
		Type: capabilities.ItemCertificate, Key: key, Title: s.domain,
		Certificate: &capabilities.CertificateItem{Hosts: cert.Hosts, NotAfter: cert.NotAfter},
		Data:        []capabilities.ItemData{{Name: "pem", Type: capabilities.ContentCertificate, Format: capabilities.FormatPEM}},
	}) {
		it.Certificate = key
		s.cert = member
	}
}

// siteFolder is the folder of the account's files the web module gives
// the site of a domain when the name is free, as an SFTP user's home.
func siteFolder(domain string, taken map[string]bool) string {
	name := strings.TrimPrefix(domain, "www.")
	if i := strings.IndexByte(name, '.'); i > 0 {
		name = name[:i]
	}
	name = strings.Trim(nonName.ReplaceAllString(name, "-"), "-")
	if name == "" || name[0] < 'a' || name[0] > 'z' {
		name = "site-" + name
	}
	if len(name) > 28 {
		name = strings.TrimRight(name[:28], "-")
	}
	base := name
	for i := 2; taken[name]; i++ {
		name = base + "-" + strconv.Itoa(i)
	}
	taken[name] = true
	return "sites/" + name
}

var nonName = lazyregexp.New(`[^a-z0-9-]+`)

// ftpItems has each web domain's FTP users come over as SFTP users kept
// to the site's folder.
func (b *backup) ftpItems(sites []site, items *[]capabilities.ArchiveItem, keep keeper) {
	taken := map[string]bool{}
	folders := map[string]string{}
	for _, s := range sites {
		folders[s.key] = siteFolder(s.domain, taken)
	}
	for _, s := range sites {
		w := s.web
		for _, u := range ftpUsers(w) {
			rel := strings.Trim(path.Clean("/"+u.path), "/")
			home, note := folders[s.key], ""
			switch {
			case s.from != w:
				note = "; the site's files come from another domain's folder, so check its folder"
			case rel == "" || rel == s.dir:
			case strings.HasPrefix(rel, s.dir+"/"):
				home += "/" + strings.TrimPrefix(rel, s.dir+"/")
			default:
				note = fmt.Sprintf("; it was kept to %s, which doesn't come over, so it is kept to the site's files", rel)
			}
			password := " with the same password"
			if u.hash == "" {
				password = ""
			}
			key := source.Key(capabilities.ItemSFTPUser, u.login)
			if !keep(items, capabilities.ArchiveItem{Type: capabilities.ItemSFTPUser, Key: key, Title: u.login,
				SFTPUser: &capabilities.SFTPUserItem{Username: u.login, Home: home}}) {
				continue
			}
			b.warn(key, "%s was an FTP user of %s, which Racksail doesn't serve; it comes over as an SFTP user%s, kept to %s, the folder the site's files go in while its name is free%s",
				u.login, s.domain, password, home, note)
			if u.hash == "" {
				b.warn(key, "%s's password hash isn't one this server's logins read, so it comes over without a password; set one once it is imported", u.login)
			}
		}
	}
}

// ftpUser is an FTP user of a web domain: its login, the path below the
// domain's directory it was kept to, and its password hash as archives
// carry it, when it is one the system reads.
type ftpUser struct{ login, path, hash string }

// ftpUsers are a web domain's FTP users, whose logins, paths and password
// hashes the panels keep in lists split by colons, one place each. The
// hash is the one /etc/shadow has of the user, which chpasswd writes with
// yescrypt on Debian 11 and Ubuntu 22.04 onwards, so every crypt hash the
// system reads comes over: in Dovecot's form, as archives keep hashes,
// and yescrypt as {CRYPT}, which the files module reads as it is.
func ftpUsers(w *web) []ftpUser {
	logins, paths, hashes := strings.Split(w.conf["FTP_USER"], ":"), strings.Split(w.conf["FTP_PATH"], ":"), strings.Split(w.conf["FTP_MD5"], ":")
	var out []ftpUser
	for i, login := range logins {
		if login = strings.TrimSpace(login); login == "" {
			continue
		}
		u := ftpUser{login: login}
		if i < len(paths) {
			u.path = strings.TrimSpace(paths[i])
		}
		if i < len(hashes) {
			u.hash = shadowHash(hashes[i])
		}
		out = append(out, u)
	}
	return out
}

// shadowHash is a hash /etc/shadow keeps as archives carry it, or "" when
// the system's logins can't read it.
func shadowHash(h string) string {
	h = strings.TrimSpace(h)
	if !system.ValidCryptHash(h) {
		return ""
	}
	if dovecot, err := source.PasswordHash(h); err == nil {
		return dovecot
	}
	return "{CRYPT}" + h
}

func (b *backup) mailItems(items *[]capabilities.ArchiveItem, keep keeper) {
	for _, m := range b.mails {
		dkey := source.Key(capabilities.ItemMailDomain, m.domain)
		catchAll := strings.ToLower(strings.TrimSpace(Text(m.conf["CATCHALL"])))
		if catchAll != "" && !capabilities.ValidEmail(catchAll) {
			b.warn(dkey, "%s's mail to addresses nobody has went to %q, which isn't an address, so it is refused", m.domain, oneLine(catchAll, 255))
			catchAll = ""
		}
		if !keep(items, capabilities.ArchiveItem{Type: capabilities.ItemMailDomain, Key: dkey, Title: m.domain,
			MailDomain: &capabilities.MailDomainItem{Domain: m.domain, CatchAll: catchAll}}) {
			continue
		}
		if m.dkim {
			b.warn(dkey, "%s signed its mail with a DKIM key, which stays behind; publish the DKIM record of the key it gets here before mail goes out from this server", m.domain)
		}
		if strings.EqualFold(m.conf["SUSPENDED"], "yes") {
			b.warn(dkey, "%s's mail was suspended on the panel; it comes over receiving mail", m.domain)
		}
		boxes := map[string]bool{}
		for _, a := range m.accounts {
			boxes[strings.ToLower(strings.TrimSpace(a["ACCOUNT"]))+"@"+m.domain] = true
		}
		for _, a := range m.accounts {
			local := strings.ToLower(strings.TrimSpace(a["ACCOUNT"]))
			addr := local + "@" + m.domain
			key := source.Key(capabilities.ItemMailbox, addr)
			quota, _ := Limit(a["QUOTA"])
			if quota > 1<<40 {
				quota = 0
			}
			it := capabilities.ArchiveItem{Type: capabilities.ItemMailbox, Key: key, Title: addr,
				Mailbox: &capabilities.MailboxItem{Address: addr, QuotaBytes: quota << 20}}
			kept := b.excludes.mailKept(m.dir, local)
			if m.data != "" && !kept {
				it.Data = []capabilities.ItemData{{Name: "mail", Type: capabilities.ContentMailbox, Format: capabilities.FormatMaildir, SizeBytes: mebibytes(a["U_DISK"])}}
			}
			if !capabilities.ValidEmail(addr) {
				b.warn("", "The mailbox %q of %s doesn't come over: it isn't an address", oneLine(local, 64), m.domain)
				continue
			}
			if !keep(items, it) {
				continue
			}
			switch {
			case kept:
				b.warn(key, "The backup's exclusions kept %s's mail out of it, so the mailbox comes over without its mail", addr)
			case m.data == "":
				b.warn(key, "The backup has no archive of %s's mailboxes, so %s comes over without its mail", m.domain, addr)
			}
			if _, err := source.PasswordHash(a["MD5"]); err != nil {
				b.warn(key, "%s's password hash isn't one Racksail knows, so its owner sets a new password", addr)
			}
			if strings.EqualFold(a["SUSPENDED"], "yes") {
				b.warn(key, "%s was suspended on the panel; it comes over receiving mail", addr)
			}
			if fwd := List(Text(a["FWD"]), ","); len(fwd) > 0 {
				b.warn(key, "%s forwarded its mail to %s, which doesn't come over; set the forward up again in the mailbox's settings", addr, oneLine(strings.Join(fwd, ", "), 500))
			}
			for _, alias := range List(Text(a["ALIAS"]), ",") {
				alias = strings.ToLower(alias)
				if !strings.Contains(alias, "@") {
					alias += "@" + m.domain
				}
				switch {
				case !capabilities.ValidEmail(alias):
					b.warn(key, "%s's alias %q doesn't come over: it isn't an address", addr, oneLine(alias, 255))
				case boxes[alias]:
					b.warn(key, "%s is a mailbox of its own as well as %s's alias, so the alias doesn't come over", alias, addr)
				default:
					keep(items, capabilities.ArchiveItem{Type: capabilities.ItemMailAlias, Key: source.Key(capabilities.ItemMailAlias, alias), Title: alias,
						MailAlias: &capabilities.MailAliasItem{Address: alias, Destinations: []string{addr}}})
				}
			}
			if strings.EqualFold(a["AUTOREPLY"], "yes") {
				b.autoresponder(m, local, addr, items, keep)
			}
		}
	}
}

// maxReply is the longest automatic reply's text archives carry.
const maxReply = 64 << 10

// autoresponder has a mailbox's automatic reply come over, whose text the
// backup keeps in <account>@<domain>.msg; the panels' replies have no
// subject of their own.
func (b *backup) autoresponder(m *mailDomain, local, addr string, items *[]capabilities.ArchiveItem, keep keeper) {
	key := source.Key(capabilities.ItemAutoresponder, addr)
	name := "mail/" + m.dir + "/" + b.panel + "/" + local + "@" + m.dir + ".msg"
	data, ok := b.files[name]
	body := strings.TrimSpace(strings.ToValidUTF8(strings.ReplaceAll(string(data), "\r\n", "\n"), ""))
	switch {
	case b.unread[name]:
		b.warn(source.Key(capabilities.ItemMailbox, addr), "%s replied to mail automatically, but the text of the reply wasn't read, as the backup's settings come to "+
			"more than a scan reads of them, so it doesn't come over", addr)
		return
	case !ok || body == "":
		b.warn(source.Key(capabilities.ItemMailbox, addr), "%s replied to mail automatically, but the backup has no text of the reply, so it doesn't come over", addr)
		return
	case len(body) > maxReply:
		b.warn(key, "%s's automatic reply is longer than 64 KiB, so it comes over cut short", addr)
		body = strings.ToValidUTF8(body[:maxReply], "")
	}
	keep(items, capabilities.ArchiveItem{Type: capabilities.ItemAutoresponder, Key: key, Title: addr,
		Autoresponder: &capabilities.AutoresponderItem{Address: addr, Subject: "Automatic reply", Body: body}})
}

func (b *backup) zoneItems(items *[]capabilities.ArchiveItem, keep keeper) {
	for _, z := range b.zones {
		key := source.Key(capabilities.ItemDNSZone, z.domain)
		if strings.EqualFold(z.conf["SLAVE"], "yes") || strings.EqualFold(z.conf["TYPE"], "slave") {
			b.warn("", "The zone of %s was a secondary on the panel, kept from another server, so it doesn't come over", z.domain)
			continue
		}
		parsed, dropped := b.zoneOf(z)
		if parsed == nil {
			continue
		}
		for _, d := range dropped {
			b.warn(key, "%s: %s, so it doesn't come over", z.domain, d)
		}
		for _, w := range parsed.Warnings {
			b.warn(key, "%s: %s, so it doesn't come over", z.domain, w)
		}
		if !keep(items, capabilities.ArchiveItem{Type: capabilities.ItemDNSZone, Key: key, Title: z.domain, DNSZone: parsed.Item}) {
			continue
		}
		if strings.EqualFold(z.conf["DNSSEC"], "yes") {
			b.warn(key, "%s was signed with DNSSEC on the panel and comes over unsigned: remove its DS record at the registrar before its name servers change, or resolvers will refuse it", z.domain)
		}
		if strings.EqualFold(z.conf["SUSPENDED"], "yes") {
			b.warn(key, "The zone of %s was suspended on the panel; it comes over served", z.domain)
		}
	}
}

// zoneOf reads a zone from the records the panel keeps of it, written as
// it writes them for BIND, or from the zone file the backup has of it when
// the records can't be read; it returns the records left out with it.
func (b *backup) zoneOf(z *zone) (*source.Zone, []string) {
	ttl := "14400"
	if n, err := strconv.ParseUint(strings.TrimSpace(z.conf["TTL"]), 10, 31); err == nil && n > 0 {
		ttl = strconv.FormatUint(n, 10)
	}
	head := "$ORIGIN " + z.domain + ".\n$TTL " + ttl + "\n"
	var lines, dropped []string
	for _, r := range z.records {
		line, ok := ZoneLine(r)
		if !ok {
			if !strings.EqualFold(r["SUSPENDED"], "yes") {
				dropped = append(dropped, fmt.Sprintf("the %s record of %s can't be read", oneLine(r["TYPE"], 16), oneLine(r["RECORD"], 255)))
			}
			continue
		}
		lines = append(lines, line)
	}
	if len(lines) > 0 {
		parsed, err := source.ParseZone(z.domain, []byte(head+strings.Join(lines, "\n")+"\n"))
		if err == nil {
			return parsed, dropped
		}
		// One record the zone parser refuses fails the whole zone, so
		// each is tried alone and those it refuses are left out.
		var good []string
		for _, l := range lines {
			if _, err := source.ParseZone(z.domain, []byte(head+l+"\n")); err != nil {
				dropped = append(dropped, fmt.Sprintf("the record %q can't be read", oneLine(l, 300)))
				continue
			}
			good = append(good, l)
		}
		if len(good) > 0 {
			if parsed, err := source.ParseZone(z.domain, []byte(head+strings.Join(good, "\n")+"\n")); err == nil {
				return parsed, dropped
			}
		}
	}
	if z.file != "" {
		parsed, err := source.ParseZone(z.domain, b.files[z.file])
		if err == nil {
			return parsed, nil
		}
		b.warn("", "The zone of %s doesn't come over: %v", z.domain, err)
		return nil, nil
	}
	b.warn("", "The zone of %s has no records the backup keeps that can be read, so it doesn't come over", z.domain)
	return nil, nil
}

// panelBins are where the panels keep their commands, which their own
// jobs run.
var panelBins = []string{"/usr/local/hestia/", "/usr/local/vesta/", "$HESTIA/", "$VESTA/", "${HESTIA}/", "${VESTA}/"}

var jobID = lazyregexp.New(`^[0-9]{1,9}$`)

func (b *backup) cronItems(sites []site, items *[]capabilities.ArchiveItem, keep keeper) {
	home := b.home + "/"
	for i, j := range b.crons {
		id := strings.TrimSpace(j["JOB"])
		if !jobID.MatchString(id) {
			id = strconv.Itoa(i + 1)
		}
		cmd := strings.TrimSpace(CronCommand(j["CMD"]))
		if strings.EqualFold(j["SUSPENDED"], "yes") {
			b.warn("", "Cron job %s, %s, was suspended on the panel, so it doesn't come over", id, oneLine(cmd, 200))
			continue
		}
		if slices.ContainsFunc(panelBins, func(p string) bool { return strings.Contains(cmd, p) }) {
			b.warn("", "Cron job %s runs one of the panel's own commands, %s, so it doesn't come over", id, oneLine(cmd, 200))
			continue
		}
		fields := []string{j["MIN"], j["HOUR"], j["DAY"], j["MONTH"], j["WDAY"]}
		for k, f := range fields {
			fields[k] = strings.TrimSpace(f)
		}
		jobs, warnings := source.ParseCrontab([]byte(strings.Join(fields, " ") + " " + cmd + "\n"))
		if len(jobs) != 1 {
			why := "it can't be read as a crontab's line"
			if len(warnings) > 0 {
				why = strings.TrimPrefix(warnings[0], "line 1 ")
			}
			b.warn("", "Cron job %s, %s, doesn't come over: %s", id, oneLine(cmd, 200), why)
			continue
		}
		job := jobs[0]
		key := source.Key(capabilities.ItemCronJob, b.user+"-"+id)
		it := capabilities.ArchiveItem{Type: capabilities.ItemCronJob, Key: key, Title: job.Schedule + " " + oneLine(job.Command, 80),
			CronJob: &capabilities.CronJobItem{Schedule: job.Schedule, Command: job.Command}}
		for _, s := range sites {
			if strings.Contains(job.Command, home+"web/"+s.web.dir+"/") || urlOf(job.Command, s.domain) {
				it.CronJob.Site = s.key
				break
			}
		}
		if keep(items, it) && strings.Contains(job.Command, home) {
			b.warn(key, "The job at %s names paths under %s, which are in the account's own directory here; check its command once it is imported", job.Schedule, home)
		}
	}
}

// urlOf reports whether a command fetches a page of a domain, as jobs that
// run a site's cron over HTTP do.
func urlOf(cmd, domain string) bool {
	for _, scheme := range []string{"http://", "https://"} {
		for rest := cmd; ; {
			i := strings.Index(rest, scheme+domain)
			if i < 0 {
				break
			}
			rest = rest[i+len(scheme+domain):]
			if rest == "" || strings.ContainsRune("/:?#'\" \t", rune(rest[0])) {
				return true
			}
		}
	}
	return false
}
