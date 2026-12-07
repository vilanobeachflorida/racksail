package directadmin

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/modules/migration/htaccess"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
)

// Where a DirectAdmin backup keeps its settings, below its top. Beside
// backup/, domains/ holds each domain's files and imap/ each mailbox's
// Maildir, by domain and user; older versions keep mail in the domain's
// directory of backup/ instead.
const (
	userConf     = "backup/user.conf"
	resellerConf = "backup/reseller.conf"
	crontabConf  = "backup/crontab.conf"
	// A reseller's backup lists the packages it sells in packages.list,
	// each one's settings in packages/<name>.pkg.
	packagesList = "backup/packages.list"
	packagesDir  = "backup/packages"
)

// Limits of what is read of a backup.
const (
	maxConf      = 8 << 20
	maxPEM       = 1 << 20
	maxReply     = 256 << 10
	maxHtaccess  = 256 << 10
	maxConfig    = 1 << 20
	htaccessDeep = 4
	maxWarnings  = 500
	maxPackages  = 200
	// A site here answers on 100 names at most, its domain among them.
	maxSiteNames = 100
	// A domain's copy leaves out the directory of each subdomain that is a
	// site of its own, and a transfer leaves out 256 patterns at most, four
	// of them the directories DirectAdmin keeps beside public_html.
	maxSubdomainSites = 252
	// maxNamed is how many names a warning lists before it counts the rest.
	maxNamed = 10
)

// maxRead bounds what the importer reads of a backup in all, so that a
// backup of many large files can't have it hold more than that. Files are
// counted at the sizes the listing gives, which are as much as the archive
// can hold of each. Tests make it small.
var maxRead int64 = 32 << 20

// The files of a domain's directory of backup/ the importer reads, below
// it.
var domainFiles = []string{
	"domain.conf", "domain.pointers", "subdomain.list", "ftp.passwd",
	"email/passwd", "email/quota", "email/aliases", "email/autoresponder.conf", "email/vacation.conf",
}

// readFunc reads files out of the archive a backup is in, by their paths
// within it, each up to max bytes; those it doesn't have are left out.
type readFunc func(ctx context.Context, max int64, names ...string) (map[string][]byte, error)

// backup is what the importer read of a DirectAdmin backup. Paths are
// below the backup's top, which at gives within the archive.
type backup struct {
	// root is the directory of the archive the backup is in: none when it
	// is the archive's top, as DirectAdmin writes it. others are those of
	// the other backups the archive holds, which aren't read.
	root    string
	others  []string
	entries map[string]remote.ArchiveEntry
	// names are the entries' paths, in order.
	names []string
	// truncated says the archive has more entries than were listed.
	truncated bool
	src       readFunc
	// full says what only a scan needs was read too.
	full  bool
	files map[string][]byte
	// used is what was read of the backup, and unread are the files that
	// would have taken it past maxRead, in the order they were wanted,
	// which left holds too, to look them up.
	used     int64
	unread   []string
	left     map[string]bool
	user     map[string]string
	reseller map[string]string
	domains  []*domain
	// databases have a dump in the backup, and the users and grants their
	// .conf beside it gives.
	databases []*database
	engine    string
	// home is the archive of the account's home, which keeps the
	// account's own mailbox in its Maildir.
	home string
	// packages are those a reseller sells, in the order packages.list
	// gives, and morePackages says it sells more than are read.
	packages     []*packageConf
	morePackages bool
	php          []string
	warnings     []hooks.ImportWarning
}

// packageConf is a package a reseller sells, with the settings its .pkg
// gives, which are none when the backup has no .pkg of it.
type packageConf struct {
	name string
	conf map[string]string
}

// domain is a domain of the account, as its directory of backup/ says.
type domain struct {
	name       string
	conf       map[string]string
	pointers   []Pointer
	subs       []string
	ftp        []FTPUser
	mailboxes  []MailUser
	quota      map[string]int64
	aliases    []Alias
	responders []UserValues
	vacations  []UserValues
	// cert and key are the files of the certificate's chain and its private
	// key.
	cert, key string
}

type database struct {
	name, dump string
	size       int64
	conf       DatabaseConf
}

// warn adds a warning about an item, or about the account when item is
// none or isn't a key. What a warning quotes comes from the backup, so it
// is made one line of plain text, as a warning has to be.
func (b *backup) warn(item, format string, args ...any) {
	msg := strings.TrimSpace(plain(fmt.Sprintf(format, args...)))
	if r := []rune(msg); len(r) > 900 {
		msg = strings.TrimSpace(string(r[:900])) + "…"
	}
	if !capabilities.ValidItemKey(item) {
		item = ""
	}
	b.warnings = append(b.warnings, hooks.ImportWarning{Item: item, Message: msg})
}

// someOf lists names as a sentence does, the first few of them and how
// many more there are.
func someOf(names []string) string {
	if len(names) <= maxNamed {
		return andList(names)
	}
	return strings.Join(names[:maxNamed], ", ") + " and " + strconv.Itoa(len(names)-maxNamed) + " more"
}

// isReseller reports whether the account was a reseller.
func (b *backup) isReseller() bool {
	return b.reseller != nil || strings.EqualFold(b.user["usertype"], "reseller")
}

// at is a path below the backup's top within the archive.
func (b *backup) at(rel string) string {
	if b.root == "" {
		return rel
	}
	return b.root + "/" + rel
}

// username is the account's name on the old server.
func (b *backup) username() string { return b.user["username"] }

// file reports whether the backup has a file at rel.
func (b *backup) file(rel string) bool {
	e, ok := b.entries[rel]
	return ok && e.Type == remote.EntryFile
}

// hasUnder reports whether the backup has anything below dir.
func (b *backup) hasUnder(dir string) bool {
	i := sort.SearchStrings(b.names, dir+"/")
	return i < len(b.names) && strings.HasPrefix(b.names[i], dir+"/")
}

// below calls fn with each entry below dir, by its path below dir.
func (b *backup) below(dir string, fn func(rel string, e remote.ArchiveEntry)) {
	for i := sort.SearchStrings(b.names, dir+"/"); i < len(b.names) && strings.HasPrefix(b.names[i], dir+"/"); i++ {
		fn(strings.TrimPrefix(b.names[i], dir+"/"), b.entries[b.names[i]])
	}
}

// sizeBelow is what the files below dir take, but for those below the
// paths skip names within it.
func (b *backup) sizeBelow(dir string, skip []string) int64 {
	var n int64
	b.below(dir, func(rel string, e remote.ArchiveEntry) {
		for _, s := range skip {
			if rel == s || strings.HasPrefix(rel, s+"/") {
				return
			}
		}
		if e.Type == remote.EntryFile {
			n += e.Size
		}
	})
	return n
}

// toRead is a file of the backup to read, by its path below the top, if it
// is no larger than max.
type toRead struct {
	name string
	max  int64
}

// read reads files of the backup, those the listing has as files within
// their limits, in one pass over the archive, keeping what they hold. A
// file that would take what was read in all past maxRead is left unread,
// so what matters most is asked for first.
func (b *backup) read(ctx context.Context, files []toRead) error {
	var want, unread []string
	limit, used := int64(0), b.used
	// A backup lists up to 100,000 files, so those already wanted or left
	// unread are looked up rather than searched for. What was read only
	// grows, so a file left unread once never fits later.
	asked := map[string]bool{}
	for _, f := range files {
		e, ok := b.entries[f.name]
		if _, done := b.files[f.name]; done || asked[f.name] || b.left[f.name] || !ok || e.Type != remote.EntryFile || e.Size < 0 || e.Size > f.max {
			continue
		}
		asked[f.name] = true
		if used+e.Size > maxRead {
			unread = append(unread, f.name)
			continue
		}
		used += e.Size
		want = append(want, b.at(f.name))
		limit = max(limit, f.max)
	}
	// What was read counts once it was, so a read that failed can be
	// tried again.
	if len(want) > 0 {
		slices.Sort(want)
		got, err := b.src(ctx, limit, want...)
		if err != nil {
			return err
		}
		b.store(got)
	}
	b.used = used
	if len(unread) > 0 && b.left == nil {
		b.left = map[string]bool{}
	}
	for _, name := range unread {
		b.left[name] = true
	}
	b.unread = append(b.unread, unread...)
	return nil
}

// store keeps the files read out of the archive, by their paths below the
// backup's top.
func (b *backup) store(got map[string][]byte) {
	for p, data := range got {
		if b.root != "" {
			p = strings.TrimPrefix(p, b.root+"/")
		}
		b.files[p] = data
	}
}

// depth is how many directories down a directory of the archive is.
func depth(dir string) int {
	if dir == "" {
		return 0
	}
	return strings.Count(dir, "/") + 1
}

// findRoot finds where the backup is in the archive: at its top, as
// DirectAdmin writes it, or in the directory it was packed into again, the
// one closest to the top that has backup/user.conf, the first listed of
// those as close. others are the directories of the other backups, but
// for those among the chosen backup's sites' files and mail, which are
// theirs.
func findRoot(entries []remote.ArchiveEntry) (root string, others []string, ok bool) {
	var roots []string
	seen := map[string]bool{}
	for _, e := range entries {
		if e.Type != remote.EntryFile {
			continue
		}
		r, found := "", e.Name == userConf
		if !found {
			r, found = strings.CutSuffix(e.Name, "/"+userConf)
		}
		if found && !seen[r] {
			seen[r] = true
			roots = append(roots, r)
		}
	}
	if len(roots) == 0 {
		return "", nil, false
	}
	root = roots[0]
	for _, r := range roots[1:] {
		if depth(r) < depth(root) {
			root = r
		}
	}
	prefix := ""
	if root != "" {
		prefix = root + "/"
	}
	for _, r := range roots {
		if r != root && !strings.HasPrefix(r, prefix+"domains/") && !strings.HasPrefix(r, prefix+"imap/") {
			others = append(others, r)
		}
	}
	return root, others, true
}

// newBackup is the backup an archive's listing holds, whose files src
// reads, or false when the archive holds none.
func newBackup(entries []remote.ArchiveEntry, truncated bool, src readFunc) (*backup, bool) {
	root, others, ok := findRoot(entries)
	if !ok {
		return nil, false
	}
	b := &backup{root: root, others: others, entries: map[string]remote.ArchiveEntry{}, truncated: truncated, src: src, files: map[string][]byte{}}
	for _, e := range entries {
		rel := e.Name
		if root != "" {
			var in bool
			if rel, in = strings.CutPrefix(e.Name, root+"/"); !in {
				continue
			}
		}
		b.entries[rel] = e
	}
	b.names = slices.Sorted(maps.Keys(b.entries))
	b.discover()
	return b, true
}

// discover finds the account's domains with their certificates, its
// databases and the archive of its home in the listing.
func (b *backup) discover() {
	dumps := map[string]bool{}
	for _, n := range b.names {
		rest, ok := strings.CutPrefix(n, "backup/")
		if !ok {
			continue
		}
		// DirectAdmin writes domains in lowercase, as everything here
		// names them.
		if d, ok := strings.CutSuffix(rest, "/domain.conf"); ok && !strings.Contains(d, "/") && validDomain(d) && d == strings.ToLower(d) {
			b.domains = append(b.domains, b.newDomain(d))
			continue
		}
		if strings.Contains(rest, "/") {
			continue
		}
		switch {
		case rest == "home.tar.gz" || rest == "home.tar.zst" || rest == "home.tar":
			if b.home == "" || rest == "home.tar.gz" {
				b.home = n
			}
		case strings.HasSuffix(rest, ".sql") || strings.HasSuffix(rest, ".sql.gz") || strings.HasSuffix(rest, ".sql.zst"):
			name := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(rest, ".gz"), ".zst"), ".sql")
			if b.file(n) && !dumps[name] && databaseName.MatchString(name) {
				dumps[name] = true
				b.databases = append(b.databases, &database{name: name, dump: n, size: b.entries[n].Size})
			}
		}
	}
}

// newDomain is a domain of the backup, with the files its certificate
// and key are in, of those DirectAdmin's versions write.
func (b *backup) newDomain(name string) *domain {
	d := &domain{name: name}
	dir := "backup/" + name + "/"
	for _, c := range []string{"domain.cert.combined", name + ".cert.combined", "domain.cert", name + ".cert"} {
		if b.file(dir + c) {
			d.cert = dir + c
			break
		}
	}
	for _, k := range []string{"domain.key", name + ".key"} {
		if b.file(dir + k) {
			d.key = dir + k
			break
		}
	}
	return d
}

// readAccount reads the account's own settings, and puts its main domain
// first among its domains, as DirectAdmin lists it, the others by name.
func (b *backup) readAccount(ctx context.Context) error {
	if err := b.read(ctx, []toRead{{userConf, maxConf}, {resellerConf, maxConf}, {crontabConf, maxConf}, {packagesList, maxConf}}); err != nil {
		return err
	}
	b.user = ParseConf(b.files[userConf])
	if _, ok := b.files[resellerConf]; ok {
		b.reseller = ParseConf(b.files[resellerConf])
	}
	main := strings.ToLower(b.user["domain"])
	sort.SliceStable(b.domains, func(i, j int) bool {
		if (b.domains[i].name == main) != (b.domains[j].name == main) {
			return b.domains[i].name == main
		}
		return b.domains[i].name < b.domains[j].name
	})
	return nil
}

// readSettings reads the settings of the account's domains, the main
// domain's first, and of its databases: all the copies need.
func (b *backup) readSettings(ctx context.Context) error {
	var want []toRead
	for _, d := range b.domains {
		for _, f := range domainFiles {
			want = append(want, toRead{"backup/" + d.name + "/" + f, maxConf})
		}
	}
	for _, db := range b.databases {
		want = append(want, toRead{"backup/" + db.name + ".conf", maxConf})
	}
	if err := b.read(ctx, want); err != nil {
		return err
	}
	for _, d := range b.domains {
		dir := "backup/" + d.name + "/"
		d.conf = ParseConf(b.files[dir+"domain.conf"])
		d.pointers = ParsePointers(b.files[dir+"domain.pointers"])
		d.subs = ParseSubdomains(b.files[dir+"subdomain.list"], d.name)
		d.ftp = ParseFTP(b.files[dir+"ftp.passwd"], d.name)
		d.mailboxes = ParseMailPasswd(b.files[dir+"email/passwd"])
		d.quota = ParseQuota(b.files[dir+"email/quota"])
		d.aliases = ParseAliases(b.files[dir+"email/aliases"])
		d.responders = ParseUserValues(b.files[dir+"email/autoresponder.conf"])
		d.vacations = ParseUserValues(b.files[dir+"email/vacation.conf"])
	}
	var collations []string
	for _, db := range b.databases {
		db.conf = ParseDatabaseConf(b.files["backup/"+db.name+".conf"])
		collations = append(collations, db.conf.Collation)
	}
	b.engine = EngineOf(collations)
	return nil
}

// readScan reads what only a scan needs, in the order it matters in: the
// domains' certificates, the zones of the domains and their pointers, the
// messages of the mailboxes' automatic replies, the packages a reseller
// sold, and the sites' WordPress settings and .htaccess files.
func (b *backup) readScan(ctx context.Context) error {
	var want []toRead
	for _, d := range b.domains {
		if d.cert != "" {
			want = append(want, toRead{d.cert, maxPEM})
		}
	}
	for _, d := range b.domains {
		want = append(want, toRead{zoneFile(d, d.name), maxConf})
		for _, p := range d.pointers {
			want = append(want, toRead{zoneFile(d, p.Domain), maxConf})
		}
	}
	for _, d := range b.domains {
		for _, u := range slices.Concat(d.responders, d.vacations) {
			if b.hasMailbox(d, u.User) {
				want = append(want, toRead{replyFile(d, u.User), maxReply})
			}
		}
	}
	packages, more := b.packageNames()
	for _, name := range packages {
		want = append(want, toRead{packagesDir + "/" + name + ".pkg", maxConf})
	}
	sites := b.sites()
	for _, s := range sites {
		want = append(want, toRead{s.docroot + "/wp-config.php", maxConfig})
	}
	for _, s := range sites {
		for _, rel := range b.htaccessFiles(s, sites) {
			want = append(want, toRead{s.docroot + "/" + rel, maxHtaccess})
		}
	}
	if err := b.read(ctx, want); err != nil {
		return err
	}
	b.packages, b.morePackages = nil, more
	for _, name := range packages {
		p := &packageConf{name: name}
		if data, ok := b.files[packagesDir+"/"+name+".pkg"]; ok {
			p.conf = ParseConf(data)
		}
		b.packages = append(b.packages, p)
	}
	b.full = true
	return nil
}

// packageNames are the packages a reseller sold: those packages.list
// names, then those it doesn't that have a .pkg, by name, up to
// maxPackages of them; more says it sold more. A user sold none.
func (b *backup) packageNames() (names []string, more bool) {
	if !b.isReseller() {
		return nil, false
	}
	names = ParsePackages(b.files[packagesList], maxPackages+1)
	seen := map[string]bool{}
	for _, n := range names {
		seen[n] = true
	}
	b.below(packagesDir, func(rel string, e remote.ArchiveEntry) {
		name, ok := strings.CutSuffix(rel, ".pkg")
		if ok && len(names) <= maxPackages && e.Type == remote.EntryFile && name != "" && !strings.Contains(name, "/") && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	})
	if len(names) > maxPackages {
		return names[:maxPackages], true
	}
	return names, false
}

// hasMailbox reports whether a domain has a mailbox of a user: one of its
// own, or the account's, which DirectAdmin keeps at its main domain.
func (b *backup) hasMailbox(d *domain, user string) bool {
	if slices.ContainsFunc(d.mailboxes, func(u MailUser) bool { return u.User == user }) {
		return true
	}
	addr, ok := b.systemMailbox()
	return ok && addr == user+"@"+d.name
}

// databaseName is a database's name as engines take it.
var databaseName = lazyregexp.New(`^[A-Za-z0-9_][A-Za-z0-9_$-]{0,63}$`)

// zoneFile is the zone file of a domain or one of its pointers, which the
// domain's directory of backup/ keeps.
func zoneFile(d *domain, name string) string { return "backup/" + d.name + "/" + name + ".db" }

// replyFile is the message of a mailbox's automatic reply.
func replyFile(d *domain, user string) string {
	return "backup/" + d.name + "/email/reply/" + user + ".msg"
}

// htaccessFiles are the .htaccess files of a site's document root, by
// their paths within it: up to four directories down, as big as the
// translation reads, and not in another site's document root within it.
func (b *backup) htaccessFiles(s site, sites []site) []string {
	var out []string
	b.below(s.docroot, func(rel string, e remote.ArchiveEntry) {
		if path.Base(rel) != ".htaccess" || e.Type != remote.EntryFile || e.Size > maxHtaccess || strings.Count(rel, "/") >= htaccessDeep ||
			nestedIn(s.docroot+"/"+rel, s, sites) {
			return
		}
		out = append(out, rel)
	})
	return out
}

// nestedIn reports whether p belongs to another site whose document root
// is within s's, as a subdomain's is within its domain's.
func nestedIn(p string, s site, sites []site) bool {
	for _, o := range sites {
		if o.key != s.key && strings.HasPrefix(o.docroot, s.docroot+"/") && strings.HasPrefix(p, o.docroot+"/") {
			return true
		}
	}
	return false
}

// hasPHP reports whether a site's document root has PHP files, three
// directories down at most, outside the sites within it.
func (b *backup) hasPHP(s site, sites []site) bool {
	found := false
	b.below(s.docroot, func(rel string, e remote.ArchiveEntry) {
		if !found && e.Type == remote.EntryFile && strings.HasSuffix(strings.ToLower(rel), ".php") && strings.Count(rel, "/") < 3 &&
			!nestedIn(s.docroot+"/"+rel, s, sites) {
			found = true
		}
	})
	return found
}

// maildir is where a mailbox's Maildir is in the backup: in imap/, or in
// its domain's directory of backup/ as older versions keep it. Past the
// end of a listing cut short, it is where newer versions keep it, when
// the mailbox's name makes that a path.
func (b *backup) maildir(domain, user string) string {
	for _, p := range []string{"imap/" + domain + "/" + user + "/Maildir", "backup/" + domain + "/email/data/imap/" + user + "/Maildir"} {
		if e, ok := b.entries[p]; (ok && e.Type == remote.EntryDir) || b.hasUnder(p) {
			return p
		}
	}
	if p := "imap/" + domain + "/" + user + "/Maildir"; b.truncated && path.Clean(p) == p {
		return p
	}
	return ""
}

// systemMailbox is the address of the account's own mailbox, which
// DirectAdmin keeps in its home's Maildir rather than among its domain's:
// at its main domain, when the backup has the archive of its home and no
// mailbox of that name.
func (b *backup) systemMailbox() (string, bool) {
	main := b.mainDomain()
	if b.home == "" || main == nil || slices.ContainsFunc(main.mailboxes, func(u MailUser) bool { return u.User == b.username() }) {
		return "", false
	}
	return b.username() + "@" + main.name, true
}

// mainDomain is the account's main domain, the one user.conf names.
func (b *backup) mainDomain() *domain {
	main := strings.ToLower(b.user["domain"])
	for _, d := range b.domains {
		if d.name == main {
			return d
		}
	}
	return nil
}

// slot is the PHP slot a domain chose, from 1.
func slot(conf map[string]string) int {
	n, err := strconv.Atoi(strings.TrimSpace(conf["php1_select"]))
	if err != nil || n < 1 {
		return 1
	}
	return n
}

// phpVersion is the version of a PHP slot, as the migration's settings
// name them, or none.
func (b *backup) phpVersion(slot int) string {
	if slot >= 1 && slot <= len(b.php) {
		return b.php[slot-1]
	}
	return ""
}

// htaccessOf reads the .htaccess files of a site that a scan read.
func (b *backup) htaccessOf(s site, sites []site) []htaccess.File {
	var out []htaccess.File
	for _, rel := range b.htaccessFiles(s, sites) {
		if data, ok := b.files[s.docroot+"/"+rel]; ok {
			out = append(out, htaccess.File{Path: rel, Data: data})
		}
	}
	return out
}
