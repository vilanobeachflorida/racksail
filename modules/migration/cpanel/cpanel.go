// Package cpanel imports cPanel accounts: from cpmove archives, which
// pkgacct writes and WHM's backups and transfers make, uploaded to the
// migration or fetched over HTTPS, and live from a cPanel server through
// a WHM API token, which lists its accounts and has pkgacct package each
// one, the packages then fetched over SSH. Either way each account's
// archive is read the same: its domains with their document roots and PHP
// versions, databases with their users, grants and hashes, mail domains,
// mailboxes with their hashes and Maildirs, forwarders, catch-alls and
// automatic replies, DNS zones, certificates with their keys, its crontab
// and its FTP accounts, which become SFTP users.
package cpanel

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
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// Name is the source's name in a migration's settings.
const Name = "cpanel"

// ErrNotCPanel is what a scan of an archive that holds no cPanel account
// answers.
var ErrNotCPanel = i18n.Define("migration.not_cpanel", http.StatusUnprocessableEntity,
	"The archive doesn't look like a cPanel backup: {reason}. Upload the cpmove or backup file pkgacct or WHM made, or choose another kind of source.")

// Fields of the live transfer, which fetches the archives pkgacct makes
// over SSH.
const (
	fieldHostKey = "hostKey"
	fieldPort    = "sshPort"
	fieldUser    = "sshUser"
	fieldPass    = "password"
	fieldKey     = "key"
)

func init() {
	api := []source.Reach{source.ReachAPI}
	source.Register(source.Source{
		Name: Name, Title: "cPanel",
		Description: "Accounts with their sites, databases, mail, DNS zones, certificates, cron jobs and FTP users, from cpmove archives or live through a WHM API token.",
		Reaches:     []source.Reach{source.ReachUpload, source.ReachDownload, source.ReachAPI},
		Fields: []source.Field{
			{Name: fieldHostKey, Title: "SSH host key", Reaches: api, Required: true,
				Description: "The SHA256 fingerprint of the server's SSH host key, as ssh-keygen -l prints it: the accounts' archives are copied over SSH."},
			{Name: fieldPort, Title: "SSH port", Reaches: api, Description: "The server's SSH port; 22 when left out."},
			{Name: fieldUser, Title: "SSH user", Reaches: api, Description: "The user the archives are copied as; root when left out."},
			{Name: fieldPass, Title: "SSH password", Reaches: api, Secret: true, Description: "The password the SSH user signs in with."},
			{Name: fieldKey, Title: "SSH private key", Reaches: api, Secret: true, Multiline: true, Description: "The private key the SSH user signs in with, without a passphrase."},
		},
		Validate: validate,
		Connect:  connect,
		Software: software,
		Open: func(ctx context.Context, env source.Env) (hooks.Importer, error) {
			switch env.Reach {
			case source.ReachAPI:
				if env.API == nil || env.Session == nil {
					return nil, fmt.Errorf("a live cPanel transfer needs the WHM API and SSH")
				}
			default:
				if env.Archive == nil {
					return nil, fmt.Errorf("a cPanel archive is read from an upload or a download")
				}
			}
			return &Importer{env: env}, nil
		},
	})
}

// software is what a live transfer's copies over SSH take on this server,
// from the scan on: rsync, with sshpass to sign in with a password.
func software(s source.Settings) []string {
	if s.Reach != source.ReachAPI {
		return nil
	}
	if s.Options[fieldKey] == "" && s.Options[fieldPass] != "" {
		return []string{"rsync", "sshpass"}
	}
	return []string{"rsync"}
}

// validate checks the live transfer's SSH settings.
func validate(s source.Settings) []i18n.FieldError {
	if s.Reach != source.ReachAPI {
		return nil
	}
	var out []i18n.FieldError
	bad := func(field, reason string) {
		out = append(out, i18n.Field("spec.settings.options."+field, i18n.ErrBadValue, "reason", reason))
	}
	if !hooks.ValidHostKey(s.Options[fieldHostKey]) {
		bad(fieldHostKey, "use the SHA256 fingerprint ssh-keygen -l prints")
	}
	if p := s.Options[fieldPort]; p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			bad(fieldPort, "use a port from 1 to 65535")
		}
	}
	if u := s.Options[fieldUser]; u != "" && !source.ValidUser(u) {
		bad(fieldUser, "use a user's name: letters, digits, _, . and -")
	}
	if s.Options[fieldPass] == "" && s.Options[fieldKey] == "" {
		bad(fieldPass, "give the SSH user's password or private key")
	}
	return out
}

// Importer reads cPanel accounts from their archives.
type Importer struct {
	env  source.Env
	live *live
	// packs are the accounts' archives, read once per opening.
	packs  []*pack
	read   bool
	server serverInfo
}

var (
	_ hooks.Importer      = (*Importer)(nil)
	_ source.SecretReader = (*Importer)(nil)
	_ source.Copier       = (*Importer)(nil)
)

// serverInfo is what the source says of itself.
type serverInfo struct {
	version, hostname string
	// plans are the server's packages, which a live transfer lists; an
	// archive's plan is made from its account's limits.
	plans []planInfo
}

type planInfo struct {
	name   string
	limits map[string]int64
}

func (im *Importer) staging() string { return remote.StagingDir(im.env.Migration) }

// scratch is where a scan keeps what it takes out of archives to read
// them, in the staging directory, apart from the copies, whose
// directories never start with a dot.
func (im *Importer) scratch() string { return im.staging() + "/.cpanel" }

// load finds the accounts' archives: those of the archive uploaded or
// fetched, or, live, those pkgacct makes for the accounts the WHM API
// lists, fetched over SSH. scan also takes each homedir.tar out to read
// what the home holds.
func (im *Importer) load(ctx context.Context, scan bool) error {
	if im.read {
		return nil
	}
	if im.env.Reach == source.ReachAPI {
		if err := im.loadLive(ctx, scan); err != nil {
			return err
		}
	} else {
		entries, truncated, err := im.env.Archive.List(ctx)
		if err != nil {
			return ErrNotCPanel.New("reason", "it can't be read as an archive: "+err.Error())
		}
		im.packs = findPacks(entries)
		if len(im.packs) == 0 {
			return ErrNotCPanel.New("reason", "it holds no cp/<user> file of an account")
		}
		for _, p := range im.packs {
			p.ar, p.truncated = im.env.Archive, truncated
		}
	}
	if scan {
		for _, p := range im.packs {
			if err := p.openHome(ctx, im.scratch()); err != nil {
				return err
			}
		}
	}
	im.read = true
	return nil
}

// Scan implements hooks.Importer.
func (im *Importer) Scan(ctx context.Context) (*hooks.ImportInventory, error) {
	if err := im.load(ctx, true); err != nil {
		return nil, err
	}
	inv := &hooks.ImportInventory{Source: capabilities.ArchiveSource{Product: Name}}
	w := &warnings{}
	var accounts []*account
	for _, p := range im.packs {
		a, err := readAccount(ctx, p, w)
		if err != nil {
			return nil, err
		}
		accounts = append(accounts, a)
		if inv.Source.Version == "" {
			inv.Source.Version = a.version
		}
		if inv.Source.Hostname == "" {
			inv.Source.Hostname = a.hostname
		}
	}
	if im.server.version != "" {
		inv.Source.Version = im.server.version
	}
	if h := hostname(im.server.hostname); h != "" {
		inv.Source.Hostname = h
	}
	inv.Source.Hostname = hostname(inv.Source.Hostname)
	if !versionText.MatchString(inv.Source.Version) {
		inv.Source.Version = ""
	}
	build(inv, accounts, im.server.plans, w)
	inv.Warnings = w.list
	if len(inv.Warnings) > 500 {
		inv.Warnings = inv.Warnings[:500]
	}
	return inv, nil
}

func hostname(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	if h == "" || len(h) > 253 || !capabilities.ValidDNSName(h) {
		return ""
	}
	return h
}

// warnings are what the plan says won't come over as it is.
type warnings struct{ list []hooks.ImportWarning }

func (w *warnings) add(item, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	msg = strings.Join(strings.FieldsFunc(msg, func(r rune) bool { return r < ' ' || r == 0x7f }), " ")
	if r := []rune(msg); len(r) > 900 {
		msg = string(r[:900]) + "…"
	}
	if item != "" && !capabilities.ValidItemKey(item) {
		item = ""
	}
	w.list = append(w.list, hooks.ImportWarning{Item: item, Message: msg})
}

// Transfers implements hooks.Importer: everything comes out of the
// accounts' archives, the home directory out of homedir.tar, which is
// taken out first, when the archive keeps one. Live, each account's
// archive is had first, made by pkgacct and fetched over SSH by the
// importer itself (Copy).
func (im *Importer) Transfers(ctx context.Context, items []capabilities.ArchiveItem) ([]hooks.ImportTransfer, error) {
	if err := im.load(ctx, false); err != nil {
		return nil, err
	}
	byUser := map[string]*pack{}
	for _, p := range im.packs {
		byUser[p.user] = p
	}
	at, err := im.locations(ctx)
	if err != nil {
		return nil, err
	}
	var out []hooks.ImportTransfer
	kept := map[string]bool{}
	keep := func(t hooks.ImportTransfer) {
		if !kept[t.ID] {
			kept[t.ID] = true
			out = append(out, t)
		}
	}
	for _, it := range items {
		rel, ok := locate(at, it)
		if !ok || dataOf(it.Type) == "" {
			continue
		}
		p := byUser[rel.user]
		if p == nil {
			continue
		}
		if p.from != "" {
			keep(hooks.ImportTransfer{ID: p.from, Method: hooks.TransferArchive, Path: p.user + ".tar.gz"})
		}
		size := int64(0)
		if len(it.Data) > 0 {
			size = it.Data[0].SizeBytes
		}
		switch it.Type {
		case capabilities.ItemSite, capabilities.ItemMailbox:
			t := hooks.ImportTransfer{Item: it.Key, Data: dataOf(it.Type), Method: hooks.TransferArchive, Archive: p.from, Path: p.homeMember(rel.path), Exclude: rel.exclude, SizeBytes: size}
			if p.homeTar {
				id := homeID(p.user)
				keep(hooks.ImportTransfer{ID: id, Method: hooks.TransferArchive, Archive: p.from, Path: p.member("homedir.tar")})
				t.Archive = id
			}
			out = append(out, t)
		case capabilities.ItemDatabase, capabilities.ItemCertificate:
			out = append(out, hooks.ImportTransfer{Item: it.Key, Data: dataOf(it.Type), Method: hooks.TransferArchive, Archive: p.from, Path: p.member(rel.path), SizeBytes: size})
		}
	}
	return out, nil
}

func dataOf(t capabilities.ItemType) string {
	switch t {
	case capabilities.ItemSite:
		return "files"
	case capabilities.ItemMailbox:
		return "mail"
	case capabilities.ItemDatabase:
		return "dump"
	case capabilities.ItemCertificate:
		return "pem"
	}
	return ""
}

// homeID names the archive transfer that takes an account's homedir.tar
// out of its archive.
func homeID(user string) string { return "home-" + user }

// Secrets implements source.SecretReader: mailboxes' hashes from each
// mail domain's shadow file, database users' from mysql.sql, FTP
// accounts' from proftpdpasswd and certificates' keys from sslkeys/.
func (im *Importer) Secrets(ctx context.Context, items []capabilities.ArchiveItem) ([]capabilities.ArchiveSecret, error) {
	if err := im.load(ctx, true); err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, it := range items {
		want[it.Key] = true
	}
	var out []capabilities.ArchiveSecret
	add := func(key, name, value string) {
		if want[key] && value != "" {
			out = append(out, capabilities.ArchiveSecret{Item: key, Name: name, Value: value})
			want[key] = false
		}
	}
	for _, p := range im.packs {
		a, err := readAccount(ctx, p, &warnings{})
		if err != nil {
			return nil, err
		}
		for _, d := range a.mailDomains() {
			for _, box := range a.mailboxes[d] {
				if h, err := source.PasswordHash(a.shadows[d][box]); err == nil {
					add(source.Key(capabilities.ItemMailbox, box+"@"+d), "passwordHash", h)
				}
			}
		}
		for _, u := range a.dbUsers {
			if h, ok := source.DatabaseHash(u.Hash); ok {
				add(source.Key(capabilities.ItemDatabaseUser, u.User), "passwordHash", h)
			}
		}
		for _, f := range a.ftp {
			if h, err := source.PasswordHash(f.Hash); err == nil {
				add(source.Key(capabilities.ItemSFTPUser, f.Login), "passwordHash", h)
			}
		}
		for _, c := range a.certs {
			if len(c.Key) > 0 && len(c.Hosts) > 0 {
				add(source.Key(capabilities.ItemCertificate, c.Hosts[0]), "key", string(c.Key))
			}
		}
	}
	return out, nil
}

// located is where an item's data is in its account's archive: the path
// below the home for sites and mailboxes, below the top directory for
// dumps and certificates, and what a site's copy leaves out.
type located struct {
	user    string
	path    string
	exclude []string
}

// locations finds where the data of every item the accounts' archives
// hold is, by the items' keys.
func (im *Importer) locations(ctx context.Context) (map[string]located, error) {
	out := map[string]located{}
	for _, p := range im.packs {
		a, err := readAccount(ctx, p, &warnings{})
		if err != nil {
			return nil, err
		}
		for _, s := range a.sites {
			if !s.outside {
				out[s.key] = located{user: p.user, path: s.dir, exclude: s.exclude}
			}
		}
		for _, db := range a.databases {
			out[source.Key(capabilities.ItemDatabase, db.name)] = located{user: p.user, path: "mysql/" + db.name + ".sql"}
		}
		for _, c := range a.certs {
			if len(c.Hosts) > 0 {
				out[source.Key(capabilities.ItemCertificate, c.Hosts[0])] = located{user: p.user, path: "sslcerts/" + c.file}
			}
		}
		for _, d := range a.domains() {
			out["domain:"+d] = located{user: p.user}
		}
	}
	return out, nil
}

// locate says where an item's data is.
func locate(at map[string]located, it capabilities.ArchiveItem) (located, bool) {
	if it.Type == capabilities.ItemMailbox && it.Mailbox != nil {
		box, domain, ok := strings.Cut(it.Mailbox.Address, "@")
		owner, found := at["domain:"+domain]
		if !ok || !found || !mailboxName.MatchString(box) {
			return located{}, false
		}
		return located{user: owner.user, path: "mail/" + domain + "/" + box}, true
	}
	l, ok := at[it.Key]
	return l, ok
}

// Copies implements source.Copier: live, the importer has each account's
// archive made and fetches it itself.
func (im *Importer) Copies(t hooks.ImportTransfer) bool {
	return im.env.Reach == source.ReachAPI && t.Method == hooks.TransferArchive && t.KeepsArchive() && strings.HasPrefix(t.ID, liveID(""))
}

// Copy implements source.Copier: it has pkgacct make the account's
// archive anew through the WHM API and fetches it over SSH into the
// staging directory, so each copy, the last before the switch among them,
// brings what the account has then.
func (im *Importer) Copy(ctx context.Context, t hooks.ImportTransfer, to source.CopyTarget) (source.CopyStats, error) {
	if im.live == nil {
		im.live = newLive(im.env)
	}
	user := strings.TrimPrefix(t.ID, liveID(""))
	if !validUser(user) {
		return source.CopyStats{}, fmt.Errorf("%s isn't an account's archive", t.ID)
	}
	file, err := im.live.backup(ctx, user)
	if err != nil {
		return source.CopyStats{}, err
	}
	stats, err := im.live.fetch(ctx, user, file, to.Dest)
	if err != nil {
		return source.CopyStats{}, err
	}
	return source.CopyStats{Files: 1, Bytes: stats.Bytes}, nil
}

// liveID names the archive transfer of an account's archive made live.
func liveID(user string) string { return "cpmove-" + user }

// account is what one account's archive holds.
type account struct {
	user, home      string
	version         string
	hostname        string
	file            UserFile
	main            Main
	vhosts          map[string]Vhost
	quota           int64
	zones           map[string][]byte
	valiases        map[string]Valiases
	mailboxes       map[string][]string
	shadows         map[string]map[string]string
	quotas          map[string]map[string]int64
	mailSizes       map[string]int64
	autoresponders  map[string]Autoresponder
	dbUsers         []MySQLUser
	grants          []Grant
	databases       []database
	cron            []byte
	ftp             []FTPAccount
	certs           []namedCert
	pack            *pack
	sites           []site
	postgres        []string
	unmatchedCerts  int
	grantWarnings   []string
	valiasesSkipped []string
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

// readAccount reads what an account's archive holds.
func readAccount(ctx context.Context, p *pack, w *warnings) (*account, error) {
	a := &account{user: p.user, pack: p, vhosts: map[string]Vhost{}, zones: map[string][]byte{}, valiases: map[string]Valiases{},
		mailboxes: map[string][]string{}, shadows: map[string]map[string]string{}, quotas: map[string]map[string]int64{},
		mailSizes: map[string]int64{}, autoresponders: map[string]Autoresponder{}}
	names := []string{"cp/" + p.user, "userdata/main", "version", "quota", "mysql.sql", "cron/" + p.user, "proftpdpasswd", "meta/hostname"}
	userdata := slices.DeleteFunc(p.names("userdata"), func(n string) bool {
		return n == "main" || n == "cache" || strings.HasSuffix(n, "_SSL") || strings.HasSuffix(n, ".cache") || strings.Contains(n, ".json") || strings.HasSuffix(n, ".yaml")
	})
	for _, n := range userdata {
		names = append(names, "userdata/"+n)
	}
	zones := p.names("dnszones")
	for _, z := range zones {
		names = append(names, "dnszones/"+z)
	}
	vas := p.names("va")
	for _, v := range vas {
		names = append(names, "va/"+v)
	}
	certs, keys := p.names("sslcerts"), p.names("sslkeys")
	for _, c := range certs {
		names = append(names, "sslcerts/"+c)
	}
	for _, k := range keys {
		names = append(names, "sslkeys/"+k)
	}
	creates := []string{}
	for _, n := range p.names("mysql") {
		if strings.HasSuffix(n, ".create") {
			creates = append(creates, "mysql/"+n)
		}
	}
	names = append(names, creates...)
	files, err := p.read(ctx, maxReadSmall, names...)
	if err != nil {
		return nil, err
	}
	cp, ok := files["cp/"+p.user]
	if !ok {
		return nil, ErrNotCPanel.New("reason", "its cp/"+p.user+" file can't be read")
	}
	a.file = ParseUserFile(cp)
	if a.file.User != "" && a.file.User != p.user {
		w.add("", "%s's archive names the account %s in cp/%s, so it comes over as %s", p.user, a.file.User, p.user, p.user)
	}
	a.version = ParseArchiveVersion(files["version"])
	if a.version != "" {
		a.version = "pkgacct " + a.version
	}
	a.hostname = strings.TrimSpace(string(files["meta/hostname"]))
	a.quota = ParseQuotaFile(files["quota"])
	if data, ok := files["userdata/main"]; ok {
		if a.main, err = ParseMain(data); err != nil {
			w.add("", "%s: %v, so its domains come from cp/%s alone", p.user, err, p.user)
		}
	}
	if a.main.MainDomain == "" {
		a.main.MainDomain = a.file.Domain
	}
	for _, n := range userdata {
		v, err := ParseVhost(files["userdata/"+n])
		if err != nil {
			w.add("", "%s: the settings of %s don't come over: %v", p.user, n, err)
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
		a.home = "/home/" + p.user
	}
	for _, z := range zones {
		a.zones[strings.ToLower(strings.TrimSuffix(z, ".db"))] = files["dnszones/"+z]
	}
	for _, v := range vas {
		d := strings.ToLower(v)
		va := ParseValiases(d, files["va/"+v])
		a.valiases[d] = va
		a.valiasesSkipped = append(a.valiasesSkipped, va.Skipped...)
	}
	a.dbUsers, a.grants, a.grantWarnings = ParseGrants(files["mysql.sql"])
	a.cron = files["cron/"+p.user]
	a.ftp = ParseFTPPasswd(p.user, files["proftpdpasswd"])
	a.readCerts(files, certs, keys)
	if err := a.readDatabases(ctx, files); err != nil {
		return nil, err
	}
	for _, n := range p.names("psql") {
		a.postgres = append(a.postgres, strings.TrimSuffix(strings.TrimSuffix(n, ".tar"), ".sql"))
	}
	if err := a.readMail(ctx); err != nil {
		return nil, err
	}
	a.sites = a.findSites(w)
	return a, nil
}

// readCerts pairs the certificates of sslcerts/ with the keys of
// sslkeys/ by their public keys.
func (a *account) readCerts(files map[string][]byte, certs, keys []string) {
	type key struct{ pem, public []byte }
	var found []key
	for _, k := range keys {
		if pemKey, public, ok := ParseKey(files["sslkeys/"+k]); ok {
			found = append(found, key{pemKey, public})
		}
	}
	for _, c := range certs {
		for _, cert := range ParseCertificates(files["sslcerts/"+c]) {
			for _, k := range found {
				if string(k.public) == string(cert.public) {
					cert.Key = k.pem
				}
			}
			if cert.Key == nil {
				a.unmatchedCerts++
				continue
			}
			a.certs = append(a.certs, namedCert{Certificate: cert, file: c})
		}
	}
}

// readDatabases finds the account's databases by their dumps, reading
// each dump's first line for the engine that made it.
func (a *account) readDatabases(ctx context.Context, files map[string][]byte) error {
	var dumps []string
	for _, n := range a.pack.names("mysql") {
		if strings.HasSuffix(n, ".sql") {
			dumps = append(dumps, "mysql/"+n)
		}
	}
	heads, err := a.pack.read(ctx, maxReadHead, dumps...)
	if err != nil {
		return err
	}
	for _, d := range dumps {
		name := strings.TrimSuffix(path.Base(d), ".sql")
		db := database{name: name, charset: CreateCharset(files["mysql/"+name+".create"]), size: a.pack.entries[d].Size}
		db.engine, db.version = DumpEngine(heads[d])
		a.databases = append(a.databases, db)
	}
	return nil
}

// readMail reads each mail domain's mailboxes, hashes and quotas from the
// home's etc/<domain>/, the automatic replies of .autorespond/, and the
// size of each Maildir.
func (a *account) readMail(ctx context.Context) error {
	p := a.pack
	domains := p.homeNames("etc", remote.EntryDir)
	var names []string
	for _, d := range domains {
		names = append(names, "etc/"+d+"/passwd", "etc/"+d+"/shadow", "etc/"+d+"/quota")
	}
	replies := p.homeNames(".autorespond", remote.EntryFile)
	for _, r := range replies {
		names = append(names, ".autorespond/"+r)
	}
	files, err := p.readHome(ctx, names...)
	if err != nil {
		return err
	}
	for _, d := range domains {
		domain := strings.ToLower(d)
		if !capabilities.ValidDNSName(domain) {
			continue
		}
		boxes := ParseMailPasswd(files["etc/"+d+"/passwd"])
		if len(boxes) == 0 {
			continue
		}
		a.mailboxes[domain] = boxes
		a.shadows[domain] = ParseShadow(files["etc/"+d+"/shadow"])
		a.quotas[domain] = ParseQuota(files["etc/"+d+"/quota"])
		for _, b := range boxes {
			a.mailSizes[b+"@"+domain] = p.homeSize("mail/" + d + "/" + b)
		}
	}
	for _, r := range replies {
		if strings.HasSuffix(r, ".json") || !strings.Contains(r, "@") {
			continue
		}
		reply, err := ParseAutoresponder(files[".autorespond/"+r], files[".autorespond/"+r+".json"])
		if err != nil {
			continue
		}
		a.autoresponders[strings.ToLower(r)] = reply
	}
	return nil
}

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
func (a *account) findSites(w *warnings) []site {
	var out []site
	addonSubs := map[string]string{}
	for addon, sub := range a.main.Addons {
		addonSubs[sub] = addon
	}
	add := func(domain, vhostName string, extra []string) {
		v, ok := a.vhosts[vhostName]
		if !ok || domain == "" {
			if domain != "" {
				w.add(source.Key(capabilities.ItemSite, domain), "%s has no settings in the archive's userdata, so it doesn't come over", domain)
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
		if s.docroot == "" || !strings.HasPrefix(s.docroot, home+"/") {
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
		s.size = a.pack.homeSize(s.dir)
		for _, o := range out {
			if o.key != s.key && !o.outside && strings.HasPrefix(o.docroot, home+"/"+s.dir+"/") {
				s.size -= a.pack.homeSize(strings.TrimPrefix(o.docroot, home+"/"))
			}
		}
		s.size = max(s.size, 0)
	}
	return out
}

func isDocroot(p string, sites []site) bool {
	return slices.ContainsFunc(sites, func(s site) bool { return s.docroot == p })
}

// now is the time certificates are checked against; tests set it.
var now = time.Now
