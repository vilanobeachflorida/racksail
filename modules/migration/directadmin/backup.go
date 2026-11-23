package directadmin

import (
	"context"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/modules/migration/htaccess"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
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
	maxHtaccess  = 256 << 10
	maxConfig    = 1 << 20
	htaccessDeep = 4
	maxWarnings  = 500
	maxPackages  = 200
)

// The files of a domain's directory of backup/ the importer reads, below
// it.
var domainFiles = []string{
	"domain.conf", "domain.pointers", "subdomain.list", "ftp.passwd",
	"email/passwd", "email/quota", "email/aliases", "email/autoresponder.conf", "email/vacation.conf",
}

// backup is what the importer read of a DirectAdmin backup. Paths are
// below the backup's top, which at gives within the archive.
type backup struct {
	// root is the directory of the archive the backup is in: none when it
	// is the archive's top, as DirectAdmin writes it.
	root    string
	entries map[string]remote.ArchiveEntry
	// names are the entries' paths, in order.
	names []string
	// truncated says the archive has more entries than were listed.
	truncated bool
	// full says what only a scan needs was read too.
	full     bool
	files    map[string][]byte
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
	// cert and key are the certificate's chain and its private key.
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

// read reads files of the backup by their paths below its top, those the
// listing has as files of up to max bytes, keeping what they hold.
func (b *backup) read(ctx context.Context, a *remote.Archive, max int64, names []string) error {
	var want []string
	for _, n := range names {
		if e, ok := b.entries[n]; ok && e.Type == remote.EntryFile && e.Size <= max {
			if _, done := b.files[n]; !done {
				want = append(want, b.at(n))
			}
		}
	}
	if len(want) == 0 {
		return nil
	}
	slices.Sort(want)
	files, err := a.ReadFiles(ctx, max, slices.Compact(want)...)
	if err != nil {
		return err
	}
	for p, data := range files {
		if b.root != "" {
			p = strings.TrimPrefix(p, b.root+"/")
		}
		b.files[p] = data
	}
	return nil
}

// findRoot finds where the backup is in the archive: at its top, as
// DirectAdmin writes it, or in the directory it was packed into again,
// the one closest to the top that has backup/user.conf.
func findRoot(entries []remote.ArchiveEntry) (string, bool) {
	root, found := "", false
	for _, e := range entries {
		if e.Type != remote.EntryFile {
			continue
		}
		r, ok := "", e.Name == userConf
		if !ok {
			r, ok = strings.CutSuffix(e.Name, "/"+userConf)
		}
		if ok && (!found || len(r) < len(root)) {
			root, found = r, true
		}
	}
	return root, found
}

// read reads what the importer needs of the backup; full adds what only a
// scan needs: the sites' .htaccess files and WordPress's settings.
func (im *Importer) read(ctx context.Context, full bool) (*backup, error) {
	if im.b != nil && (im.b.full || !full) {
		return im.b, nil
	}
	entries, truncated, err := im.env.Archive.List(ctx)
	if err != nil {
		return nil, err
	}
	root, ok := findRoot(entries)
	if !ok {
		return nil, ErrNotDirectAdmin.New("archive", im.archiveName(), "reason", "it has no backup/user.conf")
	}
	b := &backup{root: root, entries: map[string]remote.ArchiveEntry{}, truncated: truncated, full: full, files: map[string][]byte{}}
	for _, e := range entries {
		rel := e.Name
		if root != "" {
			if rel, ok = strings.CutPrefix(e.Name, root+"/"); !ok {
				continue
			}
		}
		b.entries[rel] = e
	}
	b.names = slices.Sorted(maps.Keys(b.entries))
	b.php, _ = ParsePHPVersions(im.env.Settings.Options[OptionPHPVersions])
	if err := b.readSettings(ctx, im.env.Archive); err != nil {
		return nil, err
	}
	if !source.ValidUser(b.username()) {
		return nil, ErrNotDirectAdmin.New("archive", im.archiveName(), "reason", "its user.conf names no user")
	}
	if full {
		if err := b.readSites(ctx, im.env.Archive); err != nil {
			return nil, err
		}
	}
	im.b = b
	return b, nil
}

// readSettings reads the account's, its domains' and its databases'
// settings out of backup/.
func (b *backup) readSettings(ctx context.Context, a *remote.Archive) error {
	if err := b.read(ctx, a, maxConf, b.discover()); err != nil {
		return err
	}
	b.parse()
	return nil
}

// discover finds the account's domains, databases and home archive in the
// listing, and returns the settings files to read.
func (b *backup) discover() []string {
	dumps := map[string]bool{}
	for _, n := range b.names {
		rest, ok := strings.CutPrefix(n, "backup/")
		if !ok {
			continue
		}
		// DirectAdmin writes domains in lowercase, as everything here
		// names them.
		if d, ok := strings.CutSuffix(rest, "/domain.conf"); ok && !strings.Contains(d, "/") && validDomain(d) && d == strings.ToLower(d) {
			b.domains = append(b.domains, &domain{name: d})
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
	want := []string{userConf, resellerConf, crontabConf, packagesList}
	b.below(packagesDir, func(rel string, e remote.ArchiveEntry) {
		if e.Type == remote.EntryFile && strings.HasSuffix(rel, ".pkg") && !strings.Contains(rel, "/") {
			want = append(want, packagesDir+"/"+rel)
		}
	})
	for _, d := range b.domains {
		dir := "backup/" + d.name + "/"
		for _, f := range domainFiles {
			want = append(want, dir+f)
		}
		for _, c := range []string{"domain.cert.combined", d.name + ".cert.combined", "domain.cert", d.name + ".cert"} {
			if b.file(dir + c) {
				d.cert = dir + c
				break
			}
		}
		for _, k := range []string{"domain.key", d.name + ".key"} {
			if b.file(dir + k) {
				d.key = dir + k
				break
			}
		}
		if d.cert != "" {
			want = append(want, d.cert)
		}
		b.below("backup/"+d.name, func(rel string, e remote.ArchiveEntry) {
			// Zones, one for the domain and one for each pointer, and the
			// messages of automatic replies.
			if (!strings.Contains(rel, "/") && strings.HasSuffix(rel, ".db")) ||
				(strings.HasPrefix(rel, "email/reply/") && strings.HasSuffix(rel, ".msg") && strings.Count(rel, "/") == 2) {
				want = append(want, dir+rel)
			}
		})
	}
	for _, db := range b.databases {
		want = append(want, "backup/"+db.name+".conf")
	}
	return want
}

// parse reads the settings files read.
func (b *backup) parse() {
	b.user = ParseConf(b.files[userConf])
	if _, ok := b.files[resellerConf]; ok {
		b.reseller = ParseConf(b.files[resellerConf])
	}
	b.parsePackages()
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
	// The main domain first, as DirectAdmin lists it, then the others by
	// name.
	main := strings.ToLower(b.user["domain"])
	sort.SliceStable(b.domains, func(i, j int) bool {
		if (b.domains[i].name == main) != (b.domains[j].name == main) {
			return b.domains[i].name == main
		}
		return b.domains[i].name < b.domains[j].name
	})
	var collations []string
	for _, db := range b.databases {
		db.conf = ParseDatabaseConf(b.files["backup/"+db.name+".conf"])
		collations = append(collations, db.conf.Collation)
	}
	b.engine = EngineOf(collations)
}

// parsePackages reads the packages a reseller sells: those packages.list
// names, then those it doesn't that have a .pkg, by name.
func (b *backup) parsePackages() {
	names := ParsePackages(b.files[packagesList], maxPackages+1)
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
	b.morePackages = len(names) > maxPackages
	b.packages = nil
	for _, name := range names[:min(len(names), maxPackages)] {
		p := &packageConf{name: name}
		if data, ok := b.files[packagesDir+"/"+name+".pkg"]; ok {
			p.conf = ParseConf(data)
		}
		b.packages = append(b.packages, p)
	}
}

// databaseName is a database's name as engines take it.
var databaseName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_$-]{0,63}$`)

// zone is the zone file of a domain or one of its pointers, which the
// domain's directory of backup/ keeps.
func (b *backup) zone(d *domain, name string) ([]byte, bool) {
	data, ok := b.files["backup/"+d.name+"/"+name+".db"]
	return data, ok
}

// readSites reads what a scan needs of the sites' files: their .htaccess
// files and WordPress's settings.
func (b *backup) readSites(ctx context.Context, a *remote.Archive) error {
	sites := b.sites()
	var want []string
	for _, s := range sites {
		want = append(want, s.docroot+"/wp-config.php")
	}
	if err := b.read(ctx, a, maxConfig, want); err != nil {
		return err
	}
	want = want[:0]
	for _, s := range sites {
		for _, rel := range b.htaccessFiles(s, sites) {
			want = append(want, s.docroot+"/"+rel)
		}
	}
	return b.read(ctx, a, maxHtaccess, want)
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
// end of a listing cut short, it is where newer versions keep it.
func (b *backup) maildir(domain, user string) string {
	for _, p := range []string{"imap/" + domain + "/" + user + "/Maildir", "backup/" + domain + "/email/data/imap/" + user + "/Maildir"} {
		if e, ok := b.entries[p]; (ok && e.Type == remote.EntryDir) || b.hasUnder(p) {
			return p
		}
	}
	if b.truncated {
		return "imap/" + domain + "/" + user + "/Maildir"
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
