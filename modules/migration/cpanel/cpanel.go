// Package cpanel imports cPanel accounts: from cpmove archives, which
// pkgacct writes and WHM's backups and transfers make, uploaded to the
// migration or fetched over HTTPS, and live from a cPanel server through
// a WHM API token, which lists its accounts and has pkgacct package each
// one, the packages then copied over SSH. Either way each account's
// archive is read the same: its domains with their document roots, PHP
// versions and .htaccess files, databases with their users, grants and
// hashes, mail domains, mailboxes with their hashes and Maildirs,
// forwarders, catch-alls and automatic replies, DNS zones, certificates
// with their keys, its crontab and its FTP accounts, which become SFTP
// users.
package cpanel

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/modules/migration/htaccess"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// Name is the source's name in a migration's settings.
const Name = "cpanel"

// ErrNotCPanel is what a scan of an archive that holds no cPanel account
// answers.
var ErrNotCPanel = i18n.Define("migration.not_cpanel", http.StatusUnprocessableEntity,
	"The archive doesn't look like a cPanel backup: {reason}. Upload the cpmove or backup file pkgacct or WHM made, or choose another kind of source.")

// Fields of the live transfer, which reads the server and copies the
// archives pkgacct makes over SSH.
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
		Description: "Accounts with their sites, databases, mail, DNS zones, certificates, cron jobs and FTP users, from cpmove archives or live through a WHM API token and SSH.",
		Reaches:     []source.Reach{source.ReachUpload, source.ReachDownload, source.ReachAPI},
		Fields: []source.Field{
			{Name: fieldHostKey, Title: "SSH host key", Reaches: api, Required: true,
				Description: "The SHA256 fingerprint of the server's SSH host key, as ssh-keygen -l prints it: the accounts' homes and databases are read and their archives copied over SSH."},
			{Name: fieldPort, Title: "SSH port", Reaches: api, Description: "The server's SSH port; 22 when left out."},
			{Name: fieldUser, Title: "SSH user", Reaches: api, Description: "The user the server is read as over SSH, root when left out: reading the accounts' homes, their databases and what pkgacct leaves in /home takes root."},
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
			return &Importer{env: env, accounts: map[*pack]*account{}, unread: map[*pack]error{}, packing: map[string]packing{}}, nil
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
	// packs are the accounts' archives, found once per opening, and
	// accounts what each holds, read once too; unread are the accounts a
	// live scan couldn't read, with why, which aren't read again.
	packs    []*pack
	loaded   bool
	scanned  bool
	accounts map[*pack]*account
	unread   map[*pack]error
	server   serverInfo
	// notes are what finding the archives told the plan, such as the
	// accounts a live scan couldn't read.
	notes warnings
	// db is what a live server's MySQL holds, read once, under dbMu as
	// the scan reads accounts at once; packing is what each account's
	// archive is made with, by what the transfers asked for last.
	db      *mysqlServer
	dbMu    sync.Mutex
	packing map[string]packing
}

var (
	_ hooks.Importer          = (*Importer)(nil)
	_ source.SecretReader     = (*Importer)(nil)
	_ source.Copier           = (*Importer)(nil)
	_ source.HtaccessReporter = (*Importer)(nil)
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

// scratch is where a live scan keeps the archives it copied to read, in
// the staging directory, apart from the copies, whose directories never
// start with a dot.
func (im *Importer) scratch() string { return remote.StagingDir(im.env.Migration) + "/.cpanel" }

// load finds the accounts' archives: those of the archive uploaded or
// fetched, or, live, those pkgacct makes for the accounts the WHM API
// lists, which a scan has made and copied and the rest read as the scan
// left them.
func (im *Importer) load(ctx context.Context, scan bool) error {
	if im.loaded && (!scan || im.scanned || im.env.Reach != source.ReachAPI) {
		return nil
	}
	if im.env.Reach == source.ReachAPI {
		im.packs, im.accounts, im.unread, im.notes = nil, map[*pack]*account{}, map[*pack]error{}, warnings{}
		if err := im.loadLive(ctx, scan); err != nil {
			return err
		}
		im.scanned = scan
	} else {
		entries, truncated, err := im.env.Archive.List(ctx)
		if err != nil {
			return ErrNotCPanel.New("reason", "it can't be read as an archive: "+err.Error())
		}
		im.packs = findPacks(entries, truncated)
		if len(im.packs) == 0 {
			return ErrNotCPanel.New("reason", "it holds no cp/<user> file of an account")
		}
		for _, p := range im.packs {
			p.ar, p.truncated = im.env.Archive, truncated
		}
	}
	im.loaded = true
	return nil
}

// account is what an archive holds, read once (readPack), for a scan when
// the archives were found for one.
func (im *Importer) account(ctx context.Context, p *pack) (*account, error) {
	if a, ok := im.accounts[p]; ok {
		return a, nil
	}
	if err, ok := im.unread[p]; ok {
		return nil, err
	}
	a, err := im.readPack(ctx, p, im.scanned)
	if err != nil {
		return nil, err
	}
	im.accounts[p] = a
	return a, nil
}

// readPack reads what an archive holds, with a live account's databases
// as the server has them, for a scan or for a copy (liveDatabases).
func (im *Importer) readPack(ctx context.Context, p *pack, scan bool) (*account, error) {
	a, err := readAccount(ctx, p)
	if err != nil {
		return nil, err
	}
	if p.session != nil {
		if err := im.liveDatabases(ctx, a, scan); err != nil {
			return nil, err
		}
	}
	return a, nil
}

// scanAll reads and scans each account the scan found, keeping those
// read, with the error that left each out. A live scan has read its
// accounts as it found them (scanLive).
func (im *Importer) scanAll(ctx context.Context) ([]*account, []error) {
	read := make([]*account, len(im.packs))
	errs := make([]error, len(im.packs))
	for i, p := range im.packs {
		a, err := im.account(ctx, p)
		if err == nil {
			err = a.scan(ctx)
		}
		read[i], errs[i] = a, err
	}
	return read, errs
}

// Scan implements hooks.Importer.
func (im *Importer) Scan(ctx context.Context) (*hooks.ImportInventory, error) {
	if err := im.load(ctx, true); err != nil {
		return nil, err
	}
	inv := &hooks.ImportInventory{Source: capabilities.ArchiveSource{Product: Name}}
	w := &warnings{list: slices.Clone(im.notes.list)}
	var accounts []*account
	var failed error
	read, errs := im.scanAll(ctx)
	for i, p := range im.packs {
		a, err := read[i], errs[i]
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// An account whose archive can't be read is left out, as
			// one pkgacct couldn't make is, and live, one whose home
			// can't be read on the server.
			what, of := "its archive", p.user+"'s archive"
			if p.session != nil {
				what, of = "it", p.user
			}
			w.add("", "%s doesn't come over, as %s can't be read: %v; scan again once that is seen to", p.user, what, err)
			if failed == nil {
				failed = fmt.Errorf("reading %s: %w", of, err)
			}
			continue
		}
		accounts = append(accounts, a)
		w.list = append(w.list, a.w.list...)
		if inv.Source.Version == "" {
			inv.Source.Version = a.version
		}
		if inv.Source.Hostname == "" {
			inv.Source.Hostname = a.hostname
		}
	}
	if len(accounts) == 0 {
		return nil, failed
	}
	if versionText.MatchString(im.server.version) {
		inv.Source.Version = im.server.version
	}
	if h := hostname(im.server.hostname); h != "" {
		inv.Source.Hostname = h
	}
	inv.Source.Hostname = hostname(inv.Source.Hostname)
	inv.Source.Version = versionLine(inv.Source.Version)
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

// versionLine is a version as the inventory keeps one: a line of up to
// 64 characters, or nothing.
func versionLine(v string) string {
	v = strings.TrimSpace(v)
	if !utf8.ValidString(v) || utf8.RuneCountInString(v) > 64 || strings.ContainsFunc(v, unicode.IsControl) {
		return ""
	}
	return v
}

// Htaccess implements source.HtaccessReporter: what the .htaccess files
// of each site the scan read came to.
func (im *Importer) Htaccess() map[string]htaccess.Result {
	out := map[string]htaccess.Result{}
	for _, p := range im.packs {
		a, ok := im.accounts[p]
		if !ok {
			continue
		}
		for key, res := range a.htaccess {
			if _, taken := out[key]; !taken {
				out[key] = res
			}
		}
	}
	return out
}

// warnings are what the plan says won't come over as it is.
type warnings struct{ list []hooks.ImportWarning }

func (w *warnings) add(item, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	msg = strings.Join(strings.FieldsFunc(msg, unicode.IsControl), " ")
	if r := []rune(msg); len(r) > 900 {
		msg = string(r[:900]) + "…"
	}
	if item != "" && !capabilities.ValidItemKey(item) {
		item = ""
	}
	w.list = append(w.list, hooks.ImportWarning{Item: item, Message: msg})
}

// owners says which account each item that has data is of: sites,
// databases and certificates by their keys, mailboxes by their domains.
// failed is why the first archive that can't be read can't, whose
// account the scan left out.
type owners struct {
	items   map[string]*account
	domains map[string]*account
	failed  error
}

// readable are the accounts whose archives can be read, and why the
// first that can't be read can't: the scan left its account out, so
// nothing of it is copied, but whatever is chosen and in no account read
// may be in it.
func (im *Importer) readable(ctx context.Context) ([]*account, error) {
	var out []*account
	var failed error
	for _, p := range im.packs {
		a, err := im.account(ctx, p)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if failed == nil {
				failed = fmt.Errorf("%s's archive can't be read: %w", p.user, err)
			}
			continue
		}
		out = append(out, a)
	}
	return out, failed
}

// ownersOf reads the accounts' settings for whose each item is, the
// first account that has one taking it, as the inventory does. A mailbox
// of a domain no account has any more, whose mail its home still keeps
// in etc/<domain>/, is that account's, which takes listing the home.
func (im *Importer) ownersOf(ctx context.Context, items []capabilities.ArchiveItem) (owners, error) {
	o := owners{items: map[string]*account{}, domains: map[string]*account{}}
	take := func(m map[string]*account, key string, a *account) {
		if _, ok := m[key]; !ok {
			m[key] = a
		}
	}
	accounts, failed := im.readable(ctx)
	if err := ctx.Err(); err != nil {
		return o, err
	}
	o.failed = failed
	for _, a := range accounts {
		for _, s := range a.sites {
			take(o.items, s.key, a)
		}
		for _, db := range a.databases {
			take(o.items, source.Key(capabilities.ItemDatabase, db.name), a)
		}
		for _, c := range a.certs {
			take(o.items, source.Key(capabilities.ItemCertificate, c.Hosts[0]), a)
		}
		for _, d := range a.domains() {
			take(o.domains, d, a)
		}
	}
	looked := map[string]bool{}
	for _, it := range items {
		if it.Type != capabilities.ItemMailbox || it.Mailbox == nil {
			continue
		}
		_, d, _ := strings.Cut(it.Mailbox.Address, "@")
		if _, ok := o.domains[d]; ok || looked[d] {
			continue
		}
		looked[d] = true
		for _, a := range accounts {
			if err := a.listHome(ctx); err != nil {
				if ctx.Err() != nil {
					return o, ctx.Err()
				}
				if o.failed == nil {
					o.failed = fmt.Errorf("%s's home can't be read: %w", a.user, err)
				}
				continue
			}
			if slices.ContainsFunc(a.mailDirs(), func(m string) bool { return strings.ToLower(m) == d }) {
				take(o.domains, d, a)
				break
			}
		}
	}
	return o, nil
}

// missing says why an item with data is in no account's archive: one
// that can't be read, or a plan older than the archives the scan read.
func (o owners) missing(it capabilities.ArchiveItem) error {
	if o.failed != nil {
		return fmt.Errorf("%s is in no account's archive that could be read: %w", it.Title, o.failed)
	}
	return fmt.Errorf("%s is in no account's archive the scan read; scan again", it.Title)
}

// of is the account an item is of.
func (o owners) of(it capabilities.ArchiveItem) *account {
	if it.Type == capabilities.ItemMailbox && it.Mailbox != nil {
		_, domain, _ := strings.Cut(it.Mailbox.Address, "@")
		return o.domains[domain]
	}
	return o.items[it.Key]
}

// Transfers implements hooks.Importer: everything comes out of the
// accounts' archives, the home directory out of homedir.tar, which is
// taken out first, when the archive keeps one, but for certificates'
// chains, which the importer writes from the settings it read (Copy).
// Live, each account's archive is had first, made by pkgacct anew and
// copied over SSH by the importer itself, with the home and the databases
// only when what is chosen of the account needs them, and none is made of
// an account only certificates are chosen of; what it takes is worked out
// from the data, as the archive isn't made yet.
func (im *Importer) Transfers(ctx context.Context, items []capabilities.ArchiveItem) ([]hooks.ImportTransfer, error) {
	if err := im.load(ctx, false); err != nil {
		return nil, err
	}
	own, err := im.ownersOf(ctx, items)
	if err != nil {
		return nil, err
	}
	var out []hooks.ImportTransfer
	at := map[string]int{}
	keep := func(t hooks.ImportTransfer) {
		if _, ok := at[t.ID]; !ok {
			at[t.ID] = len(out)
			out = append(out, t)
		}
	}
	needs := map[*account]packing{}
	homeData, otherData := map[*account]int64{}, map[*account]int64{}
	for _, it := range items {
		if len(it.Data) == 0 {
			continue
		}
		a := own.of(it)
		if a == nil {
			return nil, own.missing(it)
		}
		ts, err := im.itemTransfers(ctx, a, it)
		if err != nil {
			return nil, err
		}
		if len(ts) == 0 {
			continue
		}
		p := a.pack
		need := needs[a]
		for _, t := range ts {
			switch {
			case t.Archive == homeID(p.user) || !p.homeTar && strings.HasPrefix(t.Path, p.member("homedir/")):
				need.home = true
				homeData[a] += t.SizeBytes
			case strings.HasPrefix(t.Path, p.member("mysql/")):
				need.databases = true
			default:
				otherData[a] += t.SizeBytes
			}
		}
		needs[a] = need
		if p.from != "" && slices.ContainsFunc(ts, func(t hooks.ImportTransfer) bool { return !chainOf(t) }) {
			keep(hooks.ImportTransfer{ID: p.from, Method: hooks.TransferArchive, Path: p.user + ".tar.gz"})
		}
		if p.homeTar && need.home {
			keep(hooks.ImportTransfer{ID: homeID(p.user), Method: hooks.TransferArchive, Archive: p.from, Path: p.member("homedir.tar")})
		}
		out = append(out, ts...)
	}
	for a, need := range needs {
		p := a.pack
		home := homeData[a]
		if e, ok := p.file("homedir.tar"); ok {
			home = e.Size
		}
		if i, ok := at[homeID(p.user)]; ok {
			out[i].SizeBytes = home
		}
		if i, ok := at[p.from]; ok && p.from != "" {
			// pkgacct packs every database of the account, or none.
			size := otherData[a]
			if need.home {
				size += home
			}
			if need.databases {
				for _, d := range a.databases {
					size += d.size
				}
			}
			out[i].SizeBytes = size
		}
		if p.session != nil {
			im.packing[p.user] = need
		}
	}
	return out, nil
}

// itemTransfers are the transfers of an item's data out of its account's
// archive, or out of the homedir.tar taken out of it for what is in the
// home directory.
func (im *Importer) itemTransfers(ctx context.Context, a *account, it capabilities.ArchiveItem) ([]hooks.ImportTransfer, error) {
	p := a.pack
	home := p.from
	if p.homeTar {
		home = homeID(p.user)
	}
	var out []hooks.ImportTransfer
	for _, d := range it.Data {
		t := hooks.ImportTransfer{Item: it.Key, Data: d.Name, Method: hooks.TransferArchive, Archive: p.from, SizeBytes: d.SizeBytes}
		switch {
		case it.Type == capabilities.ItemSite && d.Name == "files":
			i := slices.IndexFunc(a.sites, func(s site) bool { return s.key == it.Key })
			if i < 0 || a.sites[i].outside {
				continue
			}
			t.Archive, t.Path, t.Exclude = home, p.homeMember(a.sites[i].dir), a.sites[i].exclude
		case it.Type == capabilities.ItemSite && strings.HasPrefix(d.Name, "htpasswd-"):
			n, err := strconv.Atoi(strings.TrimPrefix(d.Name, "htpasswd-"))
			if err != nil {
				continue
			}
			if err := a.readHtaccess(ctx); err != nil {
				return nil, fmt.Errorf("reading %s's .htaccess files: %w", a.user, err)
			}
			files := a.passwordFiles(it.Key)
			if n < 1 || n > len(files) {
				continue
			}
			rel := a.homeRel(files[n-1])
			e, ok := p.homeFile(rel)
			if !ok && !p.homeShort() {
				// A file the home doesn't have stays as the plan says, to
				// be set by hand once its copy isn't there.
				continue
			}
			t.Archive, t.Path, t.SizeBytes = home, p.homeMember(rel), e.Size
		case it.Type == capabilities.ItemMailbox && d.Name == "mail" && it.Mailbox != nil:
			box, domain, _ := strings.Cut(it.Mailbox.Address, "@")
			rel := "mail/" + domain + "/" + box
			if !mailboxName.MatchString(box) || !capabilities.ValidDNSName(domain) || path.Clean(rel) != rel {
				// Its mail isn't where cPanel keeps a mailbox's, so it stays
				// behind, as the plan says, rather than stopping the rest.
				continue
			}
			t.Archive, t.Path = home, p.homeMember(rel)
		case it.Type == capabilities.ItemDatabase && d.Name == "dump" && it.Database != nil:
			t.Path = p.member("mysql/" + it.Database.Name + ".sql")
		case it.Type == capabilities.ItemCertificate && d.Name == "pem" && it.Certificate != nil && len(it.Certificate.Hosts) > 0:
			c, ok := a.cert(it.Certificate.Hosts[0])
			if !ok {
				continue
			}
			// Its chain is written from the settings, taken out of no
			// archive (copyChain).
			t.Archive, t.Path = "", p.member("sslcerts/"+c.file)
		default:
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

// homeID names the archive transfer that takes an account's homedir.tar
// out of its archive.
func homeID(user string) string { return "home-" + user }

// Secrets implements source.SecretReader: mailboxes' hashes from each
// mail domain's shadow file in the home, database users' from mysql.sql,
// FTP accounts' from proftpdpasswd and certificates' keys from sslkeys/.
// Live, they are read on the server as they are after the copies: the
// shadow files in the home, the database users' hashes from MySQL and
// the FTP accounts' from where cPanel keeps them (liveFTP).
func (im *Importer) Secrets(ctx context.Context, items []capabilities.ArchiveItem) ([]capabilities.ArchiveSecret, error) {
	if err := im.load(ctx, false); err != nil {
		return nil, err
	}
	own, err := im.ownersOf(ctx, items)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	boxes := map[string][]string{}
	for _, it := range items {
		want[it.Key] = true
		if it.Type == capabilities.ItemMailbox && it.Mailbox != nil {
			if box, domain, ok := strings.Cut(it.Mailbox.Address, "@"); ok {
				boxes[domain] = append(boxes[domain], box)
			}
		}
	}
	var out []capabilities.ArchiveSecret
	add := func(key, name, value string) {
		if want[key] && value != "" {
			out = append(out, capabilities.ArchiveSecret{Item: key, Name: name, Value: value})
			want[key] = false
		}
	}
	users := im.liveUsers(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ftp, err := im.liveFTP(ctx, want)
	if err != nil {
		return nil, err
	}
	var read []*account
	for _, p := range im.packs {
		// An archive that can't be read is in own.failed.
		a, ok := im.accounts[p]
		if !ok {
			continue
		}
		read = append(read, a)
		var domains []string
		for d := range boxes {
			if own.domains[d] == a {
				domains = append(domains, d)
			}
		}
		slices.Sort(domains)
		if err := a.readShadows(ctx, domains); err != nil {
			return nil, fmt.Errorf("reading %s's mail passwords: %w", p.user, err)
		}
		for _, d := range domains {
			shadow := a.shadows[d]
			for _, box := range boxes[d] {
				if h, err := source.PasswordHash(shadow[box]); err == nil {
					add(source.Key(capabilities.ItemMailbox, box+"@"+d), "passwordHash", h)
				}
			}
		}
		dbUsers := a.dbUsers
		if users != nil && a.dbUserNames != nil {
			dbUsers = nil
			for _, u := range users {
				if a.dbUserNames[u.User] {
					dbUsers = append(dbUsers, u)
				}
			}
		}
		for _, u := range dbUsers {
			if h, ok := source.DatabaseHash(u.Hash); ok {
				add(source.Key(capabilities.ItemDatabaseUser, u.User), "passwordHash", h)
			}
		}
		ftpAccounts := a.ftp
		if now, ok := ftp[p.user]; ok {
			ftpAccounts = now
		}
		for _, f := range ftpAccounts {
			if h, err := source.PasswordHash(f.Hash); err == nil {
				add(source.Key(capabilities.ItemSFTPUser, f.Login), "passwordHash", h)
			}
		}
		for _, c := range a.certs {
			add(source.Key(capabilities.ItemCertificate, c.Hosts[0]), "key", string(c.Key))
		}
	}
	// What is chosen is in the accounts the scan read, unless an archive
	// read then can't be now.
	if own.failed != nil {
		for _, it := range items {
			if !own.holds(read, it) {
				return nil, own.failed
			}
		}
	}
	return out, nil
}

// liveFTP reads the FTP accounts of the live accounts with one of those
// wanted from /etc/proftpd/<account>, where cPanel keeps them and pkgacct
// copies them from, by account. An account whose file isn't there has
// those of the settings the scan read.
func (im *Importer) liveFTP(ctx context.Context, want map[string]bool) (map[string][]FTPAccount, error) {
	if im.env.Reach != source.ReachAPI || im.live == nil {
		return nil, nil
	}
	byPath := map[string]string{}
	for _, p := range im.packs {
		a, ok := im.accounts[p]
		if ok && p.session != nil && slices.ContainsFunc(a.ftp, func(f FTPAccount) bool { return want[source.Key(capabilities.ItemSFTPUser, f.Login)] }) {
			byPath[ftpPasswd(p.user)] = p.user
		}
	}
	if len(byPath) == 0 {
		return nil, nil
	}
	files, err := im.live.session.ReadFiles(ctx, slices.Sorted(maps.Keys(byPath)))
	if err != nil {
		return nil, fmt.Errorf("reading the FTP accounts' passwords: %w", err)
	}
	out := map[string][]FTPAccount{}
	for p, data := range files {
		out[byPath[p]] = ParseFTPPasswd(byPath[p], data)
	}
	return out, nil
}

// ftpPasswd is where cPanel keeps an account's FTP accounts, root's
// alone to change.
func ftpPasswd(user string) string { return "/etc/proftpd/" + user }

// holds reports whether an item with secrets is in one of the accounts
// read: a mailbox of a domain of one, or one's database user, FTP
// account or certificate. Every other item is taken to be in any.
func (o owners) holds(accounts []*account, it capabilities.ArchiveItem) bool {
	if it.Type == capabilities.ItemMailbox {
		return o.of(it) != nil
	}
	return slices.ContainsFunc(accounts, func(a *account) bool {
		switch it.Type {
		case capabilities.ItemDatabaseUser:
			return slices.ContainsFunc(a.dbUsers, func(u MySQLUser) bool { return source.Key(it.Type, u.User) == it.Key })
		case capabilities.ItemSFTPUser:
			return slices.ContainsFunc(a.ftp, func(f FTPAccount) bool { return source.Key(it.Type, f.Login) == it.Key })
		case capabilities.ItemCertificate:
			return slices.ContainsFunc(a.certs, func(c namedCert) bool { return source.Key(it.Type, c.Hosts[0]) == it.Key })
		}
		return true
	})
}

// Copies implements source.Copier: the importer writes each
// certificate's chain itself, which it joins from the certificate and the
// CA bundle cPanel keeps beside it, and, live, has each account's archive
// made and copies it.
func (im *Importer) Copies(t hooks.ImportTransfer) bool {
	return chainOf(t) || im.env.Reach == source.ReachAPI && t.Method == hooks.TransferArchive && t.KeepsArchive() && strings.HasPrefix(t.ID, liveID(""))
}

// chainOf reports whether a transfer is a certificate's chain.
func chainOf(t hooks.ImportTransfer) bool {
	return t.Method == hooks.TransferArchive && !t.KeepsArchive() && t.Data == "pem" && strings.HasPrefix(t.Item, string(capabilities.ItemCertificate)+":")
}

// Copy implements source.Copier. A certificate's chain is written as the
// account's settings have it, its certificate with the CA bundle of its
// name after it (copyChain). An account's archive is made anew by pkgacct
// through the WHM API, with the home and the databases only when what the
// transfers take of the account needs them, and copied over SSH into the
// staging directory, so each copy, the last before the switch among them,
// brings what the account has then, but for its certificates, which come
// as the scan read them. The data comes out of it where pkgacct puts it,
// which the scan's transfers name, and the secrets are read on the
// server, so the archive isn't read here.
func (im *Importer) Copy(ctx context.Context, t hooks.ImportTransfer, to source.CopyTarget) (source.CopyStats, error) {
	if chainOf(t) {
		return im.copyChain(ctx, t, to)
	}
	user := strings.TrimPrefix(t.ID, liveID(""))
	if !validUser(user) {
		return source.CopyStats{}, fmt.Errorf("%s isn't an account's archive", t.ID)
	}
	if im.live == nil {
		im.live = newLive(im.env)
	}
	what, ok := im.packing[user]
	if !ok {
		what = whole
	}
	size, err := im.live.pkgacct(ctx, user, what)
	if err != nil {
		return source.CopyStats{}, err
	}
	if to.MaxBytes > 0 && size > to.MaxBytes {
		return source.CopyStats{}, fmt.Errorf("%s's archive takes %s, and the staging directory's disk has room for %s; free some space and copy again",
			user, sizeText(size), sizeText(to.MaxBytes))
	}
	limit := to.MaxBytes
	if limit <= 0 {
		limit = remote.MaxCopyBytes
	}
	stats, err := im.live.fetch(ctx, user, to.Dest, to.BandwidthKiB, limit)
	if err != nil {
		return source.CopyStats{}, err
	}
	return source.CopyStats{Files: 1, Bytes: stats.Bytes}, nil
}

// copyChain writes the chain of the certificate a transfer takes, as the
// settings of its account read it: the certificate, then those of the CA
// bundle of its name it doesn't have, in PEM, whatever else the file of
// either holds left out. Live, those are the settings the scan copied, as
// the key kept with the chain is read from, so the two always match and a
// certificate renewed since comes over once a scan has read it. Each
// account's files are below a top directory of its own, so the path
// alone says whose settings to read.
func (im *Importer) copyChain(ctx context.Context, t hooks.ImportTransfer, to source.CopyTarget) (source.CopyStats, error) {
	if err := im.load(ctx, false); err != nil {
		return source.CopyStats{}, err
	}
	for _, p := range im.packs {
		if !strings.HasPrefix(t.Path, p.member("sslcerts/")) {
			continue
		}
		a, err := im.account(ctx, p)
		if err != nil {
			return source.CopyStats{}, fmt.Errorf("%s's archive can't be read: %w", p.user, err)
		}
		i := slices.IndexFunc(a.certs, func(c namedCert) bool { return p.member("sslcerts/"+c.file) == t.Path })
		if i < 0 {
			continue
		}
		chain := a.certs[i].Chain
		switch {
		case to.Write == nil:
			return source.CopyStats{}, errors.New("the migration gives no way to write a certificate's chain")
		case to.MaxBytes > 0 && int64(len(chain)) > to.MaxBytes:
			return source.CopyStats{}, fmt.Errorf("%s's chain takes %s, and the staging directory's disk has room for %s; free some space and copy again",
				a.certs[i].Hosts[0], sizeText(int64(len(chain))), sizeText(to.MaxBytes))
		}
		if err := to.Write(ctx, chain); err != nil {
			return source.CopyStats{}, err
		}
		return source.CopyStats{Files: 1, Bytes: int64(len(chain))}, nil
	}
	return source.CopyStats{}, fmt.Errorf("no account's settings have the certificate %s", t.Path)
}

// liveID names the archive transfer of an account's archive made live.
func liveID(user string) string { return "cpmove-" + user }

// sizeText is a number of bytes as people read it.
func sizeText(n int64) string {
	if n < 1024 {
		return strconv.FormatInt(n, 10) + " bytes"
	}
	v, unit := float64(n)/1024, 0
	for v >= 1024 && unit < 4 {
		v /= 1024
		unit++
	}
	return strings.TrimSuffix(strconv.FormatFloat(v, 'f', 1, 64), ".0") + " " + []string{"KiB", "MiB", "GiB", "TiB", "PiB"}[unit]
}

// now is the time certificates are checked against; tests set it.
var now = time.Now
