package cpanel

import (
	"context"
	"errors"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/modules/migration/htaccess"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// account is what one account's archive holds. Its settings are read
// first, which is all that says where each item's data is; a scan reads
// the rest, from the home among them, and a copy what it needs of that.
type account struct {
	pack           *pack
	user, home     string
	version        string
	hostname       string
	file           UserFile
	main           Main
	vhosts         map[string]Vhost
	quota          int64
	zones          map[string][]byte
	valiases       map[string]Valiases
	domainForwards map[string][]string
	filtered       []string
	dbUsers        []MySQLUser
	grants         []Grant
	databases      []database
	cron           []byte
	ftp            []FTPAccount
	certs          []namedCert
	unmatchedCerts int
	sites          []site
	postgres       []string
	grantWarnings  []string
	// What the scan reads besides: each mail domain's mailboxes, hashes
	// and quotas, the mailboxes with filters of their own, the automatic
	// replies, the mail the account's own mailbox holds and what each
	// site's .htaccess files come to.
	scanned        bool
	mailboxes      map[string][]string
	shadows        map[string]map[string]string
	quotas         map[string]map[string]int64
	mailSizes      map[string]int64
	boxFilters     []string
	autoresponders map[string]Autoresponder
	ownMail        int64
	htaccess       map[string]htaccess.Result
	htaccessRead   bool
	// dbUserNames are a live account's database users, as WHM says them,
	// whatever their names.
	dbUserNames map[string]bool
	// unlisted are the databases a listing that stopped short didn't
	// have, found by their settings in mysql/.
	unlisted []string
	// w is what the reads found that the plan says.
	w *warnings
}

// namedCert is a certificate with the file of sslcerts/ it is in.
type namedCert struct {
	Certificate
	file string
}

type database struct {
	name, charset, engine, version string
	size                           int64
}

// site is a site of the account, with where its files are below the
// home.
type site struct {
	key, domain string
	aliases     []string
	docroot     string
	php         string
	// dir is what is copied, below the home, and root the document root
	// within it.
	dir, root string
	exclude   []string
	outside   bool
	size      int64
}

// readAccount reads an account's settings out of its archive: the files
// below the top directory, besides the home and the dumps, in one read.
func readAccount(ctx context.Context, p *pack) (*account, error) {
	a := &account{user: p.user, pack: p, vhosts: map[string]Vhost{}, zones: map[string][]byte{}, valiases: map[string]Valiases{},
		domainForwards: map[string][]string{}, mailboxes: map[string][]string{}, shadows: map[string]map[string]string{},
		quotas: map[string]map[string]int64{}, mailSizes: map[string]int64{}, autoresponders: map[string]Autoresponder{},
		htaccess: map[string]htaccess.Result{}, w: &warnings{}}
	names := []string{"cp/" + p.user, "userdata/main", "version", "quota", "mysql.sql", "cron/" + p.user, "proftpdpasswd",
		"meta/hostname", "homedir_paths"}
	userdata := slices.DeleteFunc(p.names("userdata"), func(n string) bool {
		return n == "main" || n == "cache" || strings.HasSuffix(n, "_SSL") || strings.HasSuffix(n, ".cache") || strings.Contains(n, ".json") || strings.HasSuffix(n, ".yaml")
	})
	dirs := map[string][]string{}
	for _, dir := range []string{"dnszones", "va", "vad", "vf", "sslcerts", "sslkeys"} {
		dirs[dir] = p.names(dir)
		for _, n := range dirs[dir] {
			names = append(names, dir+"/"+n)
		}
	}
	for _, n := range userdata {
		names = append(names, "userdata/"+n)
	}
	for _, n := range p.names("mysql") {
		if strings.HasSuffix(n, ".create") {
			names = append(names, "mysql/"+n)
		}
	}
	files, cut, err := p.read(ctx, maxSettings, names...)
	if err != nil {
		return nil, err
	}
	for _, n := range cut {
		a.w.add("", "%s's %s is larger than %d MiB, so only its first %d MiB are read and what is past them doesn't come over", p.user, n, maxSettings>>20, maxSettings>>20)
	}
	cp, ok := files["cp/"+p.user]
	if !ok {
		return nil, ErrNotCPanel.New("reason", "its cp/"+p.user+" file can't be read")
	}
	a.file = ParseUserFile(cp)
	if a.file.User != "" && a.file.User != p.user {
		a.w.add("", "%s's archive names the account %s in cp/%s, so it comes over as %s", p.user, a.file.User, p.user, p.user)
	}
	if v := ParseArchiveVersion(files["version"]); v != "" {
		a.version = "pkgacct " + v
	}
	a.hostname = strings.TrimSpace(string(files["meta/hostname"]))
	a.quota = ParseQuotaFile(files["quota"])
	if data, ok := files["userdata/main"]; ok {
		if a.main, err = ParseMain(data); err != nil {
			a.w.add("", "%s: %v, so its domains come from cp/%s alone", p.user, err, p.user)
		}
	}
	if a.main.MainDomain == "" {
		a.main.MainDomain = a.file.Domain
	}
	if p.truncated {
		if err := a.readUnlisted(ctx, files, dirs, &userdata); err != nil {
			return nil, err
		}
	}
	for _, n := range userdata {
		v, err := ParseVhost(files["userdata/"+n])
		if err != nil {
			a.w.add("", "%s: the settings of %s don't come over: %v", p.user, n, err)
			continue
		}
		if v.ServerName == "" {
			v.ServerName = strings.ToLower(n)
		}
		a.vhosts[v.ServerName] = v
		if a.home == "" && v.Home != "" {
			a.home = v.Home
		}
	}
	if a.home == "" {
		a.home = ParseHomedirPaths(files["homedir_paths"])
	}
	if a.home == "" {
		a.home = "/home/" + p.user
	}
	for _, z := range dirs["dnszones"] {
		a.zones[strings.ToLower(strings.TrimSuffix(z, ".db"))] = files["dnszones/"+z]
	}
	for _, v := range dirs["va"] {
		d := strings.ToLower(v)
		a.valiases[d] = ParseValiases(d, files["va/"+v])
	}
	for _, v := range dirs["vad"] {
		if to := ParseDomainForwards(files["vad/"+v]); len(to) > 0 {
			a.domainForwards[strings.ToLower(v)] = to
		}
	}
	for _, v := range dirs["vf"] {
		if HasFilters(files["vf/"+v]) {
			a.filtered = append(a.filtered, strings.ToLower(v))
		}
	}
	a.dbUsers, a.grants, a.grantWarnings = ParseGrants(files["mysql.sql"])
	a.cron = files["cron/"+p.user]
	a.ftp = ParseFTPPasswd(p.user, files["proftpdpasswd"])
	a.readCerts(files, dirs["sslcerts"], dirs["sslkeys"])
	for _, n := range p.names("mysql") {
		if name, ok := strings.CutSuffix(n, ".sql"); ok {
			e, _ := p.file("mysql/" + n)
			a.databases = append(a.databases, database{name: name, charset: CreateCharset(files["mysql/"+name+".create"]), engine: "mysql", size: e.Size})
		}
	}
	for _, name := range a.unlisted {
		a.databases = append(a.databases, database{name: name, charset: CreateCharset(files["mysql/"+name+".create"]), engine: "mysql"})
	}
	for _, n := range p.names("psql") {
		a.postgres = append(a.postgres, strings.TrimSuffix(strings.TrimSuffix(n, ".tar"), ".sql"))
	}
	a.sites = a.findSites()
	return a, nil
}

// readUnlisted reads, by their names, the settings a listing that
// stopped short may have left out: the userdata of the main domain and
// each subdomain, the zone, forwarders, domain forwarders and filters of
// each domain, and the settings of each database mysql.sql grants on,
// whose dump is then read by its name too. Certificates and keys are
// named for what they hold, so those past the listing aren't found.
func (a *account) readUnlisted(ctx context.Context, files map[string][]byte, dirs map[string][]string, userdata *[]string) error {
	var names []string
	want := func(dir, name string, listed []string) {
		if name != "" && !strings.Contains(name, "/") && !slices.Contains(listed, name) && !slices.Contains(names, dir+"/"+name) {
			names = append(names, dir+"/"+name)
		}
	}
	for _, v := range slices.Concat([]string{a.main.MainDomain}, a.main.Subdomains) {
		want("userdata", strings.ToLower(v), *userdata)
	}
	for _, d := range a.domains() {
		want("dnszones", d+".db", dirs["dnszones"])
		for _, dir := range []string{"va", "vad", "vf"} {
			want(dir, d, dirs[dir])
		}
	}
	listed := a.pack.names("mysql")
	_, grants, _ := ParseGrants(files["mysql.sql"])
	for _, g := range grants {
		switch db := g.Database; {
		case slices.Contains(listed, db+".sql") || slices.Contains(a.unlisted, db):
		case slices.Contains(listed, db+".create"):
			a.unlisted = append(a.unlisted, db)
		default:
			want("mysql", db+".create", listed)
		}
	}
	got, _, err := a.pack.read(ctx, maxSettings, names...)
	if err != nil {
		return err
	}
	for _, n := range names {
		data, ok := got[n]
		if !ok {
			continue
		}
		files[n] = data
		dir, name := path.Dir(n), path.Base(n)
		switch dir {
		case "userdata":
			*userdata = append(*userdata, name)
		case "mysql":
			a.unlisted = append(a.unlisted, strings.TrimSuffix(name, ".create"))
		default:
			dirs[dir] = append(dirs[dir], name)
		}
	}
	return nil
}

// scan reads what the inventory says besides the settings: the start of
// each dump, for the engine that made it, and the home's listing with
// the mail settings, automatic replies and .htaccess files in it. A live
// account's dumps aren't in the archive of its settings, and MySQL said
// what runs them; its home is read and sized on the server.
func (a *account) scan(ctx context.Context) error {
	if a.scanned {
		return nil
	}
	live := a.pack.session != nil
	if !live {
		if err := a.readDumps(ctx); err != nil {
			return err
		}
	}
	if err := a.listHome(ctx); err != nil {
		return err
	}
	if live {
		if err := a.sizeLiveHome(ctx); err != nil {
			return err
		}
	}
	// The mail settings and the .htaccess files come out of the home in
	// one read, which a large homedir.tar is read through once for.
	mail := a.mailNames()
	names := slices.Clone(mail)
	var found map[string][]string
	if !a.htaccessRead {
		var ht []string
		found, ht = a.htaccessNames()
		names = append(names, ht...)
	}
	files, err := a.pack.readHome(ctx, maxSettings, names...)
	if errors.Is(err, errHomeOutput) {
		a.w.add("", "%s: %v, so what is past that isn't read, and the plan may be missing some of its mailboxes, their settings or what its .htaccess files say", a.user, err)
	} else if err != nil {
		return err
	}
	a.applyMail(files)
	if a.pack.homeShort() {
		if err := a.readMailUnlisted(ctx, files); err != nil {
			return err
		}
	}
	if !a.htaccessRead {
		a.applyHtaccess(found, files)
		if err := a.livePasswordFiles(ctx); err != nil {
			return err
		}
	}
	a.sizeSites()
	a.scanned = true
	return nil
}

// readMailUnlisted reads, by their names, what a home listed short may
// have left out of the mailboxes found: their own filters and their
// automatic replies.
func (a *account) readMailUnlisted(ctx context.Context, files map[string][]byte) error {
	var names []string
	for d, boxes := range a.mailboxes {
		for _, b := range boxes {
			for _, n := range []string{"etc/" + d + "/" + b + "/filter", ".autorespond/" + b + "@" + d, ".autorespond/" + b + "@" + d + ".json"} {
				if _, read := files[n]; !read {
					names = append(names, n)
				}
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	slices.Sort(names)
	more, err := a.pack.readHome(ctx, maxSettings, names...)
	if err != nil {
		return err
	}
	if len(more) == 0 {
		return nil
	}
	for n, data := range more {
		files[n] = data
	}
	a.applyMail(files)
	return nil
}

// bundleExt ends the name of the CA bundle cPanel keeps in sslcerts/
// beside the certificate of the same name, its chain.
const bundleExt = ".cabundle"

// readCerts pairs the certificates of sslcerts/ with the keys of
// sslkeys/ by their public keys, each with the CA bundle of its name
// after it in its chain, and keeps the one that lasts longest of those
// with the same first name: a renewal leaves the certificate it replaces
// beside it.
func (a *account) readCerts(files map[string][]byte, certs, keys []string) {
	type key struct{ pem, public []byte }
	var found []key
	for _, k := range keys {
		if pemKey, public, ok := ParseKey(files["sslkeys/"+k]); ok {
			found = append(found, key{pemKey, public})
		}
	}
	byHost := map[string]int{}
	for _, c := range certs {
		// A bundle holds the authorities that signed a certificate, whose
		// keys no account has.
		if strings.HasSuffix(c, bundleExt) {
			continue
		}
		for _, cert := range ParseCertificates(files["sslcerts/"+c]) {
			base := strings.TrimSuffix(c, path.Ext(c))
			if bundle, ok := files["sslcerts/"+base+bundleExt]; ok {
				cert.Chain = WithBundle(cert.Chain, bundle)
			}
			for _, k := range found {
				if string(k.public) == string(cert.public) {
					cert.Key = k.pem
				}
			}
			if cert.Key == nil {
				a.unmatchedCerts++
				continue
			}
			if len(cert.Hosts) == 0 {
				continue
			}
			nc := namedCert{Certificate: cert, file: c}
			i, seen := byHost[cert.Hosts[0]]
			switch {
			case !seen:
				byHost[cert.Hosts[0]] = len(a.certs)
				a.certs = append(a.certs, nc)
			case cert.NotAfter.After(a.certs[i].NotAfter):
				a.certs[i] = nc
			}
		}
	}
}

// cert is the certificate kept for a first name.
func (a *account) cert(host string) (namedCert, bool) {
	i := slices.IndexFunc(a.certs, func(c namedCert) bool { return c.Hosts[0] == host })
	if i < 0 {
		return namedCert{}, false
	}
	return a.certs[i], true
}

// readDumps reads the start of each database's dump for the engine and
// version that made it.
func (a *account) readDumps(ctx context.Context) error {
	var names []string
	for _, db := range a.databases {
		names = append(names, "mysql/"+db.name+".sql")
	}
	heads, _, err := a.pack.read(ctx, maxHead, names...)
	if err != nil {
		return err
	}
	for i := range a.databases {
		db := &a.databases[i]
		db.engine, db.version = DumpEngine(heads["mysql/"+db.name+".sql"])
	}
	return nil
}

// mailDirs are the mail domains the home has, by their etc/<domain>/
// directories, and, for a home listed short, every domain of the
// account, whose directory is looked for by its name.
func (a *account) mailDirs() []string {
	var out []string
	for _, d := range a.pack.homeNames("etc", remote.EntryDir) {
		if capabilities.ValidDNSName(strings.ToLower(d)) {
			out = append(out, d)
		}
	}
	if a.pack.homeShort() {
		for _, d := range a.domains() {
			if !slices.ContainsFunc(out, func(o string) bool { return strings.ToLower(o) == d }) {
				out = append(out, d)
			}
		}
		slices.Sort(out)
	}
	return out
}

// mailNames are the files of the listed home the mail comes from: each
// mail domain's passwd, shadow and quota in etc/<domain>/, the
// mailboxes' own filters and the automatic replies of .autorespond/.
func (a *account) mailNames() []string {
	p := a.pack
	var names []string
	for _, d := range a.mailDirs() {
		names = append(names, "etc/"+d+"/passwd", "etc/"+d+"/shadow", "etc/"+d+"/quota")
		for _, box := range p.homeNames("etc/"+d, remote.EntryDir) {
			names = append(names, "etc/"+d+"/"+box+"/filter")
		}
	}
	for _, r := range p.homeNames(".autorespond", remote.EntryFile) {
		names = append(names, ".autorespond/"+r)
	}
	return names
}

// applyMail reads each mail domain's mailboxes, hashes and quotas, the
// mailboxes' own filters and the automatic replies out of the files
// mailNames names, and the size of each Maildir and of the account's
// own mail out of the home's listing.
func (a *account) applyMail(files map[string][]byte) {
	p := a.pack
	a.boxFilters, a.ownMail = nil, 0
	for _, d := range a.mailDirs() {
		domain := strings.ToLower(d)
		boxes := ParseMailPasswd(files["etc/"+d+"/passwd"])
		if len(boxes) == 0 {
			continue
		}
		a.mailboxes[domain] = boxes
		a.shadows[domain] = ParseShadow(files["etc/"+d+"/shadow"])
		a.quotas[domain] = ParseQuota(files["etc/"+d+"/quota"])
		for _, b := range boxes {
			a.mailSizes[b+"@"+domain] = p.homeSize("mail/" + d + "/" + b)
			if HasFilters(files["etc/"+d+"/"+b+"/filter"]) {
				a.boxFilters = append(a.boxFilters, b+"@"+domain)
			}
		}
	}
	// In order, so of two files of one address in another case the same
	// one is taken every time.
	for _, n := range slices.Sorted(maps.Keys(files)) {
		r, ok := strings.CutPrefix(n, ".autorespond/")
		if !ok || strings.Contains(r, "/") || strings.HasSuffix(r, ".json") || !strings.Contains(r, "@") {
			continue
		}
		reply, err := ParseAutoresponder(files[n], files[n+".json"])
		if err != nil {
			continue
		}
		a.autoresponders[strings.ToLower(r)] = reply
	}
	// The account's own mailbox is mail/ itself, beside the domains'
	// directories: its messages are in cur/ and new/, and in those of
	// its folders, which start with a dot. du sized those of a live
	// home.
	if p.session != nil {
		a.ownMail = p.ownMail
		return
	}
	p.homeEntriesBelow(func(rel string, e remote.ArchiveEntry) {
		rest, ok := strings.CutPrefix(rel, "mail/")
		if !ok || e.Type != remote.EntryFile {
			return
		}
		parts := strings.Split(rest, "/")
		switch {
		case len(parts) == 2 && (parts[0] == "cur" || parts[0] == "new"):
		case len(parts) == 3 && strings.HasPrefix(parts[0], ".") && (parts[1] == "cur" || parts[1] == "new"):
		default:
			return
		}
		a.ownMail += e.Size
	})
}

// readShadows reads the hashes of the mail domains given that the scan
// hasn't read, from the home, in one read.
func (a *account) readShadows(ctx context.Context, domains []string) error {
	var names []string
	for _, d := range domains {
		if _, ok := a.shadows[d]; !ok && capabilities.ValidDNSName(d) {
			names = append(names, "etc/"+d+"/shadow")
		}
	}
	if len(names) == 0 {
		return nil
	}
	// A live home is read by what its listing has.
	if a.pack.session != nil {
		if err := a.listHome(ctx); err != nil {
			return err
		}
	}
	files, err := a.pack.readHome(ctx, maxSettings, names...)
	if err != nil {
		return err
	}
	for _, n := range names {
		a.shadows[strings.TrimSuffix(strings.TrimPrefix(n, "etc/"), "/shadow")] = ParseShadow(files[n])
	}
	return nil
}

// readHtaccess reads the .htaccess files of each site with its files in
// the home, within four directories of its document root and those of
// the sites inside it left out, as the other sources find them, and
// what they come to: whether the site needs the Apache-compatible stack,
// and the password files its protected directories read, which come
// over from within the home.
func (a *account) readHtaccess(ctx context.Context) error {
	if a.htaccessRead {
		return nil
	}
	if err := a.listHome(ctx); err != nil {
		return err
	}
	found, names := a.htaccessNames()
	files, err := a.pack.readHome(ctx, maxHtaccess, names...)
	// A live read cut short leaves out what the scan's left out while the
	// home stays as it was, which the plan says.
	if err != nil && !errors.Is(err, errHomeOutput) {
		return err
	}
	a.applyHtaccess(found, files)
	return a.livePasswordFiles(ctx)
}

// htaccessNames are the .htaccess files of the listed home that are read,
// each site's and all of them.
func (a *account) htaccessNames() (map[string][]string, []string) {
	found := map[string][]string{}
	var names []string
	a.pack.homeEntriesBelow(func(rel string, e remote.ArchiveEntry) {
		if path.Base(rel) != ".htaccess" || e.Type != remote.EntryFile || e.Size > maxHtaccess {
			return
		}
		for _, s := range a.sites {
			root := a.homeRel(s.docroot)
			below, ok := strings.CutPrefix(rel, root+"/")
			if s.outside || !ok || strings.Count(below, "/") > 3 || a.inOtherSite(s, rel) {
				continue
			}
			found[s.key] = append(found[s.key], rel)
			names = append(names, rel)
		}
	})
	// A home listed short has each site's own .htaccess looked for by its
	// name.
	if a.pack.homeShort() {
		for _, s := range a.sites {
			rel := a.homeRel(s.docroot) + "/.htaccess"
			if !s.outside && !slices.Contains(found[s.key], rel) {
				found[s.key] = append(found[s.key], rel)
				names = append(names, rel)
			}
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	if len(names) > 1000 {
		a.w.add("", "%s's sites have more than 1000 .htaccess files, so the first 1000 are read", a.user)
		names = names[:1000]
	}
	return found, names
}

// applyHtaccess translates each site's .htaccess files that were read.
func (a *account) applyHtaccess(found map[string][]string, files map[string][]byte) {
	for _, s := range a.sites {
		root := a.homeRel(s.docroot)
		var list []htaccess.File
		for _, rel := range found[s.key] {
			if data, ok := files[rel]; ok {
				list = append(list, htaccess.File{Path: strings.TrimPrefix(rel, root+"/"), Data: data})
			}
		}
		if len(list) == 0 {
			continue
		}
		slices.SortFunc(list, func(x, y htaccess.File) int { return strings.Compare(x.Path, y.Path) })
		res := htaccess.Translate(list)
		res.Home, res.User = a.home, a.user
		a.htaccess[s.key] = res
	}
	a.htaccessRead = true
}

// homeRel is a path in the home, as an absolute path on the server
// names it.
func (a *account) homeRel(p string) string { return strings.TrimPrefix(p, a.home+"/") }

// inOtherSite reports whether a path of the home is within the document
// root of another site inside s's, which is copied as a site of its own.
func (a *account) inOtherSite(s site, rel string) bool {
	for _, o := range a.sites {
		if o.key != s.key && !o.outside && len(o.docroot) > len(s.docroot) && strings.HasPrefix(rel, a.homeRel(o.docroot)+"/") {
			return true
		}
	}
	return false
}

// passwordFiles are the password files a site's .htaccess files name
// that come over, in the order the migration numbers their data in:
// sorted, those within the home alone, twenty at most.
func (a *account) passwordFiles(key string) []string {
	res, ok := a.htaccess[key]
	if !ok {
		return nil
	}
	var out []string
	for _, p := range res.PasswordFiles {
		if path.IsAbs(p) && path.Clean(p) == p && strings.HasPrefix(p, a.home+"/") && !strings.ContainsAny(p, "\x00\r\n") {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	out = slices.Compact(out)
	return out[:min(len(out), maxPasswordFiles)]
}

// maxPasswordFiles is how many password files of one site come over, as
// the migration takes them.
const maxPasswordFiles = 20

// mailDomains are the domains with mailboxes, forwarders or a catch-all,
// sorted.
func (a *account) mailDomains() []string {
	var out []string
	for d := range a.mailboxes {
		out = append(out, d)
	}
	for d, v := range a.valiases {
		if (len(v.Forwarders) > 0 || v.CatchAll != "") && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	slices.Sort(out)
	return out
}

// webRootNames are document roots whose parent holds the rest of an app,
// such as Laravel's public, so the parent is copied.
var webRootNames = []string{"public", "web", "htdocs", "webroot"}

// findSites lists the account's sites: its main domain with the parked
// domains as aliases, its addon domains and its subdomains that aren't
// an addon domain's, each with its document root.
func (a *account) findSites() []site {
	var out []site
	addonSubs := map[string]string{}
	for addon, sub := range a.main.Addons {
		addonSubs[sub] = addon
	}
	add := func(domain, vhostName string, extra []string) {
		v, ok := a.vhosts[vhostName]
		if !ok || domain == "" {
			if domain != "" {
				a.w.add(source.Key(capabilities.ItemSite, domain), "%s has no settings in the archive's userdata, so it doesn't come over", domain)
			}
			return
		}
		s := site{key: source.Key(capabilities.ItemSite, domain), domain: domain, docroot: v.DocumentRoot, php: v.PHP}
		for _, al := range slices.Concat([]string{vhostName}, v.Aliases, extra) {
			al = strings.ToLower(al)
			if al != domain && !strings.HasPrefix(al, "*.") && capabilities.ValidDNSName(al) && !slices.Contains(s.aliases, al) {
				s.aliases = append(s.aliases, al)
			}
		}
		out = append(out, s)
	}
	main := a.main.MainDomain
	if main != "" {
		var parked []string
		for _, p := range a.main.Parked {
			parked = append(parked, p, "www."+p)
		}
		add(main, main, parked)
	}
	addons := make([]string, 0, len(a.main.Addons))
	for addon := range a.main.Addons {
		addons = append(addons, addon)
	}
	slices.Sort(addons)
	for _, addon := range addons {
		add(addon, a.main.Addons[addon], nil)
	}
	for _, sub := range a.main.Subdomains {
		if _, isAddon := addonSubs[sub]; isAddon {
			continue
		}
		add(sub, sub, nil)
	}
	home := a.home
	for i := range out {
		s := &out[i]
		if s.docroot == "" || !strings.HasPrefix(s.docroot, home+"/") || path.Clean(s.docroot) != s.docroot {
			s.outside = true
			continue
		}
		rel := strings.TrimPrefix(s.docroot, home+"/")
		s.dir = rel
		if base := path.Base(rel); slices.Contains(webRootNames, base) && path.Dir(rel) != "." && !isDocroot(path.Dir(s.docroot), out) {
			s.dir, s.root = path.Dir(rel), base
		}
	}
	for i := range out {
		s := &out[i]
		if s.outside {
			continue
		}
		for _, o := range out {
			if o.key != s.key && !o.outside && strings.HasPrefix(o.docroot, home+"/"+s.dir+"/") {
				s.exclude = append(s.exclude, "/"+strings.TrimPrefix(o.docroot, home+"/"+s.dir+"/")+"/")
			}
		}
	}
	return out
}

// sizeSites sizes each site's copy from the home's listing, the sites
// inside it left out.
func (a *account) sizeSites() {
	home := a.home
	for i := range a.sites {
		s := &a.sites[i]
		if s.outside {
			continue
		}
		s.size = a.pack.homeSize(s.dir)
		for _, o := range a.sites {
			if o.key != s.key && !o.outside && strings.HasPrefix(o.docroot, home+"/"+s.dir+"/") {
				s.size -= a.pack.homeSize(strings.TrimPrefix(o.docroot, home+"/"))
			}
		}
		s.size = max(s.size, 0)
	}
}

func isDocroot(p string, sites []site) bool {
	return slices.ContainsFunc(sites, func(s site) bool { return s.docroot == p })
}
