package hestia

import (
	"context"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// maxConf bounds a settings file, zone, certificate or automatic reply
// read out of the backup.
const maxConf = 4 << 20

// maxSettings bounds what a read holds of those in all, so a backup of
// many large ones, which compress to little, can't have the panel hold
// more than that. Files count at the sizes the listing gives. Tests make
// it small.
var maxSettings int64 = 32 << 20

// maxNamed is how many names a warning lists before it counts the rest.
const maxNamed = 10

// maxDump bounds a compressed dump read for the first lines that say what
// it came from; larger dumps are taken for the engine the panel's settings
// name.
const maxDump = 8 << 20

// maxDumps bounds the dumps one read holds, so a scan keeps only a few in
// memory at once.
var maxDumps int64 = 16 << 20

// maxSiteArchive bounds an archive of a web domain's files a scan reads for
// the .htaccess files of the sites Apache served, and maxSiteArchives what
// it reads of them in all; the sites of the others run on the native
// stack, and the plan says to check their .htaccess files.
var (
	maxSiteArchive  int64 = 32 << 20
	maxSiteArchives int64 = 256 << 20
)

// panels are the directories a backup keeps the panel's settings in, with
// the product each says the backup is from.
var panels = []struct{ dir, product string }{{"hestia", "hestiacp"}, {"vesta", "vestacp"}}

// backup is what the importer read of a backup.
type backup struct {
	// panel is the directory the backup keeps the panel's settings in, and
	// product what it is from.
	panel, product string
	// user is the user's name on the panel, and home its home there.
	user, home string
	sizes      map[string]int64
	files      map[string][]byte
	conf       map[string]string
	webs       []*web
	mails      []*mailDomain
	dbs        []*database
	zones      []*zone
	crons      []map[string]string
	userDirs   []string
	// excludes is what the backup's exclusions kept out of it, and sites
	// its web domains as sites.
	excludes exclusions
	sites    []site
	// held is what the read holds of the settings files, at the sizes the
	// listing gives, and unread those left past maxSettings.
	held     int64
	unread   map[string]bool
	warnings []hooks.ImportWarning
}

// web is a web domain of the backup.
type web struct {
	domain string
	// dir is its directory in the backup, web/<dir>, as the panel named it.
	dir  string
	conf map[string]string
	// vhost is what its server settings say, and apache whether Apache
	// served it, behind nginx or alone.
	vhost  Vhost
	apache bool
	// data is the archive of its files in the backup.
	data string
	// custom are its own additions to the server settings.
	custom []string
	// htaccess are the .htaccess files in its archive, by their paths
	// below its directory, once a scan read them, and unread why it
	// didn't.
	htaccess map[string][]byte
	unread   string
}

type mailDomain struct {
	domain, dir string
	conf        map[string]string
	accounts    []map[string]string
	// data is the archive of its mailboxes in the backup, and dkim whether
	// it keeps a DKIM key.
	data string
	dkim bool
}

type database struct {
	name            string
	conf            map[string]string
	dump            string
	engine, version string
}

type zone struct {
	domain, dir string
	conf        map[string]string
	records     []map[string]string
	// file is the zone file the panel wrote for BIND, when the backup has
	// it.
	file string
}

func (b *backup) warn(item, format string, args ...any) {
	msg := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(fmt.Sprintf(format, args...), ""))
	if utf8.RuneCountInString(msg) > 900 {
		msg = string([]rune(msg)[:900]) + "…"
	}
	b.warnings = append(b.warnings, hooks.ImportWarning{Item: item, Message: msg})
}

func (b *backup) has(name string) bool {
	_, ok := b.sizes[name]
	return ok
}

// databaseName is a database's name as the panels make them, user_name.
var databaseName = lazyregexp.New(`^[A-Za-z0-9_][A-Za-z0-9_$-]{0,63}$`)

// read reads the backup's settings; full adds what only a scan needs: the
// first lines of the dumps, which say the engine they came from.
func (im *Importer) read(ctx context.Context, full bool) (*backup, error) {
	a := im.arc
	entries, truncated, err := a.List(ctx)
	if err != nil {
		return nil, err
	}
	b := &backup{sizes: map[string]int64{}, files: map[string][]byte{}}
	for _, e := range entries {
		if e.Type == remote.EntryFile {
			b.sizes[e.Name] = e.Size
		}
	}
	for _, p := range panels {
		if b.has(p.dir + "/user.conf") {
			b.panel, b.product = p.dir, p.product
			break
		}
	}
	if b.panel == "" {
		reason := "it has neither hestia/user.conf nor vesta/user.conf, which every backup of a user has"
		if truncated {
			reason = "it holds more than 100,000 entries, and hestia/user.conf or vesta/user.conf isn't among the first"
		}
		return nil, ErrNotHestia.New("archive", im.archiveName(), "reason", reason)
	}
	if truncated {
		b.warn("", "The backup holds more than 100,000 entries and only the first were read, so what comes after them doesn't come over")
	}
	p := b.panel

	webDirs, mailDirs, dbDirs, dnsDirs := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for name := range b.sizes {
		parts := strings.Split(name, "/")
		switch {
		case len(parts) == 4 && parts[2] == p && parts[3] == "web.conf" && parts[0] == "web":
			webDirs[parts[1]] = true
		case len(parts) == 4 && parts[2] == p && parts[3] == "mail.conf" && parts[0] == "mail":
			mailDirs[parts[1]] = true
		case len(parts) == 4 && parts[2] == p && parts[3] == "db.conf" && parts[0] == "db":
			dbDirs[parts[1]] = true
		case len(parts) == 4 && parts[2] == p && parts[3] == "dns.conf" && parts[0] == "dns":
			dnsDirs[parts[1]] = true
		case len(parts) == 2 && parts[0] == "user_dir" && parts[1] != "":
			b.userDirs = append(b.userDirs, parts[1])
		// A backup that keeps the domains' and databases' settings only in
		// the panel's directory at its top still has each one's accounts,
		// records, files or dump below its own.
		case len(parts) == 4 && parts[2] == p && parts[3] == parts[1]+".conf" && parts[0] == "mail":
			mailDirs[parts[1]] = true
		case len(parts) == 4 && parts[2] == p && parts[3] == parts[1]+".conf" && parts[0] == "dns":
			dnsDirs[parts[1]] = true
		case len(parts) == 3 && parts[0] == "web" && strings.HasPrefix(parts[2], "domain_data.tar"):
			webDirs[parts[1]] = true
		case len(parts) == 3 && parts[0] == "db" && strings.HasPrefix(parts[2], parts[1]+".") && strings.Contains(parts[2], ".sql"):
			dbDirs[parts[1]] = true
		}
	}
	sort.Strings(b.userDirs)

	// The settings are wanted in the order they matter, within what a read
	// holds of them in all: what makes the user's items first, then what
	// the sites' servers said of them, and last the zone files, which the
	// records stand in for, the certificates and the automatic replies.
	var want, unread []string
	add := func(name string) {
		size, ok := b.sizes[name]
		switch {
		case !ok:
		case size > maxConf:
			b.warn("", "%s in the backup is larger than 4 MiB, so it isn't read and what it says doesn't come over", name)
		case b.held+size > maxSettings:
			unread = append(unread, name)
		default:
			b.held += size
			want = append(want, name)
		}
	}
	for _, n := range []string{p + "/user.conf", p + "/backup-excludes.conf", "pam/passwd", "cron/cron.conf", p + "/cron.conf", p + "/web.conf", p + "/mail.conf", p + "/db.conf", p + "/dns.conf"} {
		add(n)
	}
	for _, d := range sorted(webDirs) {
		add("web/" + d + "/" + p + "/web.conf")
	}
	for _, d := range sorted(mailDirs) {
		add("mail/" + d + "/" + p + "/mail.conf")
		add("mail/" + d + "/" + p + "/" + d + ".conf")
	}
	for _, d := range sorted(dbDirs) {
		add("db/" + d + "/" + p + "/db.conf")
	}
	for _, d := range sorted(dnsDirs) {
		add("dns/" + d + "/" + p + "/dns.conf")
		add("dns/" + d + "/" + p + "/" + d + ".conf")
	}
	for _, d := range sorted(webDirs) {
		for _, n := range []string{"nginx.conf", "apache2.conf", "httpd.conf"} {
			add("web/" + d + "/conf/" + n)
		}
	}
	for _, d := range sorted(dnsDirs) {
		add("dns/" + d + "/conf/" + d + ".db")
	}
	for _, d := range sorted(webDirs) {
		add("web/" + d + "/" + p + "/" + d + ".crt")
		add("web/" + d + "/" + p + "/" + d + ".pem")
	}
	var replies []string
	for name := range b.sizes {
		// Automatic replies, mail/<domain>/<panel>/<account>@<domain>.msg.
		if parts := strings.Split(name, "/"); len(parts) == 4 && parts[0] == "mail" && parts[2] == p && strings.HasSuffix(parts[3], "@"+parts[1]+".msg") {
			replies = append(replies, name)
		}
	}
	slices.Sort(replies)
	for _, n := range replies {
		add(n)
	}
	if len(unread) > 0 {
		b.unread = map[string]bool{}
		for _, n := range unread {
			b.unread[n] = true
		}
		b.warn("", "The backup's settings come to more than the %s a scan reads of them, so these weren't read and what they say doesn't come over: %s",
			sizeText(maxSettings), someOf(unread))
	}
	slices.Sort(want)
	if b.files, err = a.ReadFiles(ctx, maxConf, want...); err != nil {
		return nil, err
	}
	b.conf = first(ParseConf(b.files[p+"/user.conf"]))
	if b.conf == nil {
		return nil, ErrNotHestia.New("archive", im.archiveName(), "reason", p+"/user.conf holds none of the user's settings")
	}
	b.user, b.home = passwdEntry(b.files["pam/passwd"])
	if !source.ValidUser(b.user) {
		b.user = im.userFromName()
	}
	// The top's settings, which older backups keep beside each domain's.
	top := func(file, key string) map[string]map[string]string {
		out := map[string]map[string]string{}
		for _, rec := range ParseConf(b.files[p+"/"+file]) {
			if k := rec[key]; k != "" {
				out[k] = rec
			}
		}
		return out
	}
	topWeb, topMail, topDB, topDNS := top("web.conf", "DOMAIN"), top("mail.conf", "DOMAIN"), top("db.conf", "DB"), top("dns.conf", "DOMAIN")

	for _, d := range sorted(webDirs) {
		w := &web{dir: d, conf: first(ParseConf(b.files["web/"+d+"/"+p+"/web.conf"]))}
		if w.conf == nil {
			w.conf = topWeb[d]
		}
		if w.domain = b.domainOf(d, w.conf); w.domain == "" {
			continue
		}
		for _, n := range []string{"apache2.conf", "httpd.conf", "nginx.conf"} {
			data, ok := b.files["web/"+d+"/conf/"+n]
			if !ok {
				continue
			}
			v := ParseVhost(data)
			if w.vhost.Root == "" {
				w.vhost.Root = v.Root
			}
			if w.vhost.PHP == "" {
				w.vhost.PHP = v.PHP
			}
			if n != "nginx.conf" {
				w.apache = true
			}
		}
		for _, ext := range []string{".tar.zst", ".tar.gz", ".tar"} {
			if n := "web/" + d + "/domain_data" + ext; b.has(n) {
				w.data = n
				break
			}
		}
		for name := range b.sizes {
			// The settings a user adds to a domain's, such as
			// nginx.conf_custom or nginx.ssl.conf_redirects; those the
			// panel writes itself for Let's Encrypt are left alone.
			if rest, ok := strings.CutPrefix(name, "web/"+d+"/conf/"); ok && strings.Contains(rest, ".conf_") && !strings.Contains(rest, "letsencrypt") && !strings.Contains(rest, "/") {
				w.custom = append(w.custom, rest)
			}
		}
		sort.Strings(w.custom)
		b.webs = append(b.webs, w)
	}
	for _, d := range sorted(mailDirs) {
		m := &mailDomain{dir: d, conf: first(ParseConf(b.files["mail/"+d+"/"+p+"/mail.conf"]))}
		if m.conf == nil {
			m.conf = topMail[d]
		}
		if m.domain = b.domainOf(d, m.conf); m.domain == "" {
			continue
		}
		if m.conf == nil {
			m.conf = map[string]string{}
		}
		m.accounts = ParseConf(b.files["mail/"+d+"/"+p+"/"+d+".conf"])
		for _, ext := range []string{".tar.zst", ".tar.gz", ".tar"} {
			if n := "mail/" + d + "/accounts" + ext; b.has(n) {
				m.data = n
				break
			}
		}
		m.dkim = b.has("mail/"+d+"/"+p+"/"+d+".pem") || strings.EqualFold(m.conf["DKIM"], "yes")
		b.mails = append(b.mails, m)
	}
	for _, d := range sorted(dbDirs) {
		db := &database{name: d, conf: first(ParseConf(b.files["db/"+d+"/"+p+"/db.conf"]))}
		if db.conf == nil {
			db.conf = topDB[d]
		}
		if db.conf == nil {
			b.warn("", "The database %s has no settings in the backup, so it doesn't come over", d)
			continue
		}
		if name := db.conf["DB"]; name != "" && name != d {
			b.warn("", "The settings of the database in db/%s are of %s, so it doesn't come over", d, name)
			continue
		}
		if !databaseName.MatchString(d) {
			b.warn("", "%q isn't a database's name Racksail takes, so it doesn't come over", d)
			continue
		}
		typ := strings.ToLower(db.conf["TYPE"])
		if typ == "" {
			typ = "mysql"
		}
		db.engine = map[string]string{"mysql": "mariadb", "pgsql": "postgresql"}[typ]
		if db.engine == "" {
			b.warn("", "The database %s is of the type %q, which doesn't come over", d, typ)
			continue
		}
		for _, ext := range []string{".sql.zst", ".sql.gz", ".sql"} {
			if n := "db/" + d + "/" + d + "." + typ + ext; b.has(n) {
				db.dump = n
				break
			}
		}
		b.dbs = append(b.dbs, db)
	}
	for _, d := range sorted(dnsDirs) {
		z := &zone{dir: d, conf: first(ParseConf(b.files["dns/"+d+"/"+p+"/dns.conf"]))}
		if z.conf == nil {
			z.conf = topDNS[d]
		}
		if z.domain = b.domainOf(d, z.conf); z.domain == "" {
			continue
		}
		if z.conf == nil {
			z.conf = map[string]string{}
		}
		z.records = ParseConf(b.files["dns/"+d+"/"+p+"/"+d+".conf"])
		if n := "dns/" + d + "/conf/" + d + ".db"; b.files[n] != nil {
			z.file = n
		}
		b.zones = append(b.zones, z)
	}
	if data, ok := b.files["cron/cron.conf"]; ok {
		b.crons = ParseConf(data)
	} else {
		b.crons = ParseConf(b.files[p+"/cron.conf"])
	}
	if !source.ValidUser(b.user) {
		b.user = b.userFromNames()
	}
	if !source.ValidUser(b.user) {
		return nil, ErrNotHestia.New("archive", im.archiveName(), "reason", "the user it is of can't be told: it has no pam/passwd, and its name isn't the user's")
	}
	if b.home == "" {
		b.home = "/home/" + b.user
	}
	b.excludes = parseExclusions(b.files[p+"/backup-excludes.conf"])
	b.sites = b.findSites()
	if full {
		b.readDumps(ctx, a)
		b.readSites(ctx, a)
	}
	return b, nil
}

// readDumps reads the first lines of the dumps small enough to read whole,
// which say the engine and version they came from: a few at a time, each
// let go of once its first lines are read.
func (b *backup) readDumps(ctx context.Context, a archive) {
	var batch []*database
	var held int64
	read := func() bool {
		if len(batch) == 0 {
			return true
		}
		names := make([]string, len(batch))
		for i, db := range batch {
			names[i] = db.dump
		}
		dumps, err := a.ReadFiles(ctx, maxDump, names...)
		if err != nil {
			b.warn("", "The dumps' first lines couldn't be read, so the databases are taken for the engines the panel's settings name: %v", err)
			return false
		}
		for _, db := range batch {
			if data, ok := dumps[db.dump]; ok {
				b.dumpEngine(db, data)
			}
		}
		batch, held = nil, 0
		return true
	}
	for _, db := range b.dbs {
		size := b.sizes[db.dump]
		if db.dump == "" || size > maxDump {
			continue
		}
		if held+size > maxDumps && !read() {
			return
		}
		batch, held = append(batch, db), held+size
	}
	read()
}

// sizeText writes a size in bytes in the largest unit it is a whole number
// of.
func sizeText(n int64) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", n>>20)
	case n >= 1<<10 && n%(1<<10) == 0:
		return fmt.Sprintf("%d KiB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}

// dumpEngine takes a database for the engine and version its dump's first
// lines say it came from.
func (b *backup) dumpEngine(db *database, data []byte) {
	engine, version, ok := DumpEngine(data)
	if !ok {
		return
	}
	if (engine == "postgresql") != (db.engine == "postgresql") {
		b.warn("", "The dump of %s says it came from %s, which isn't what the panel's settings say, so it is taken for that", db.name, engine)
	}
	db.engine, db.version = engine, version
}

// readSites reads the .htaccess files of the sites Apache served out of
// the archives of their domains' files, one archive at a time: those
// within what a scan reads, which says why it didn't read the others.
func (b *backup) readSites(ctx context.Context, a archive) {
	budget := maxSiteArchives
	for _, w := range b.webs {
		if w.data == "" || !slices.ContainsFunc(b.sites, func(s site) bool { return s.from == w && s.web.apache }) {
			continue
		}
		size := b.sizes[w.data]
		switch {
		case size > maxSiteArchive:
			w.unread = fmt.Sprintf("the archive of %s's files is larger than the %s a scan reads of one", w.domain, sizeText(maxSiteArchive))
			continue
		case size > budget:
			w.unread = fmt.Sprintf("the scan had read the %s of the backup's archives of sites' files it reads before it came to %s's", sizeText(maxSiteArchives), w.domain)
			continue
		}
		budget -= size
		got, err := a.ReadFiles(ctx, maxSiteArchive, w.data)
		if err == nil && got[w.data] == nil {
			err = fmt.Errorf("%s isn't in the backup", w.data)
		}
		if err == nil {
			w.htaccess, err = HtaccessFiles(ctx, got[w.data])
		}
		if err != nil {
			w.htaccess, w.unread = nil, fmt.Sprintf("the archive of %s's files couldn't be read: %v", w.domain, err)
		}
	}
}

// domainOf is the domain a directory of the backup is of, by its settings
// or its name, or "" when it is none.
func (b *backup) domainOf(dir string, conf map[string]string) string {
	name := dir
	if conf != nil && conf["DOMAIN"] != "" {
		name = conf["DOMAIN"]
	}
	d := Domain(name)
	switch {
	case d == "":
		b.warn("", "%q in the backup isn't a domain Racksail takes, so it doesn't come over", oneLine(name, 255))
	case Domain(dir) != d:
		b.warn("", "The settings in the backup's directory %s are of %s, so they don't come over", oneLine(dir, 255), d)
		return ""
	}
	return d
}

// exclusions are what the backup's exclusions, backup-excludes.conf in the
// panel's directory, kept out of it, as v-backup-user reads them: a list a
// kind, such as WEB or MAIL, split by commas, where * alone is all of the
// kind, a domain or a database alone is the whole of it, and a web or mail
// domain followed by paths of its files or accounts of it, split by
// colons, keeps those out.
type exclusions map[string][]string

func parseExclusions(data []byte) exclusions {
	ex := exclusions{}
	for _, rec := range ParseConf(data) {
		for k, v := range rec {
			if _, seen := ex[k]; !seen {
				ex[k] = List(Text(v), ",")
			}
		}
	}
	return ex
}

// all reports whether the backup kept out all of a kind.
func (ex exclusions) all(kind string) bool {
	return len(ex[kind]) == 1 && ex[kind][0] == "*"
}

// whole are the domains or databases of a kind the backup kept out whole.
func (ex exclusions) whole(kind string) []string {
	var out []string
	for _, e := range ex[kind] {
		if e != "*" && !strings.Contains(e, ":") {
			out = append(out, e)
		}
	}
	return out
}

// webPaths are the paths of a web domain's files the backup kept out, below
// the domain's directory, by the name of its directory in the backup.
func (ex exclusions) webPaths(dir string) []string {
	var out []string
	for _, e := range ex["WEB"] {
		rest, ok := strings.CutPrefix(e, dir+":")
		if !ok {
			continue
		}
		for _, p := range strings.Split(rest, ":") {
			// The panel leaves out what names the domain, as it does the
			// domain itself.
			if p = strings.TrimSpace(p); p != "" && !strings.Contains(p, dir) {
				out = append(out, p)
			}
		}
	}
	return out
}

// mailKept reports whether the backup kept an account's mail out of the
// archive of its domain's mailboxes. The panel matches as grep does: an
// entry that has the domain and a colon anywhere, any of whose parts is *
// or begins with the account's name.
func (ex exclusions) mailKept(dir, account string) bool {
	if ex.all("MAIL") {
		return true
	}
	for _, e := range ex["MAIL"] {
		if !strings.Contains(e, dir+":") {
			continue
		}
		for _, p := range strings.Split(e, ":") {
			if p = strings.TrimSpace(p); strings.Contains(p, "*") || strings.HasPrefix(p, account) {
				return true
			}
		}
	}
	return false
}

// backupName is how the panels name a backup: user.YYYY-MM-DD_HH-MM-SS.tar.
var backupName = lazyregexp.New(`^([A-Za-z_][A-Za-z0-9_.-]{0,31})\.[0-9]{4}-[0-9]{2}-[0-9]{2}_[0-9]{2}-[0-9]{2}-[0-9]{2}\.tar`)

// userFromName is the user a backup is of by its file's name, as the
// panels name them.
func (im *Importer) userFromName() string {
	if m := backupName.FindStringSubmatch(path.Base(im.archiveName())); m != nil {
		return m[1]
	}
	return ""
}

// userFromNames is the user a backup is of by the names the panels give
// its databases and FTP users, user_name, when they all agree.
func (b *backup) userFromNames() string {
	var names []string
	for _, db := range b.dbs {
		names = append(names, db.name)
	}
	for _, w := range b.webs {
		names = append(names, List(w.conf["FTP_USER"], ":")...)
	}
	user := ""
	for _, n := range names {
		u, _, ok := strings.Cut(n, "_")
		if !ok || u == "" || user != "" && u != user {
			return ""
		}
		user = u
	}
	return user
}

// archiveName is the name of the backup's file, as it was uploaded or
// fetched.
func (im *Importer) archiveName() string {
	s := im.env.Settings
	switch {
	case s.Upload != nil && s.Upload.Name != "":
		return s.Upload.Name
	case s.Download != nil && s.Download.URL != "":
		u := s.Download.URL
		if i := strings.IndexAny(u, "?#"); i >= 0 {
			u = u[:i]
		}
		return path.Base(u)
	}
	return "The archive"
}

func first(recs []map[string]string) map[string]string {
	if len(recs) == 0 {
		return nil
	}
	return recs[0]
}

func sorted(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// someOf names the first maxNamed of names and counts the rest.
func someOf(names []string) string {
	if len(names) <= maxNamed {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:maxNamed], ", "), len(names)-maxNamed)
}
