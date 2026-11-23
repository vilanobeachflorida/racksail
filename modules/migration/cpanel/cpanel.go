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
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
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

// Fields of the live transfer, which copies the archives pkgacct makes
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
			{Name: fieldUser, Title: "SSH user", Reaches: api, Description: "The user the archives are copied as, who reads what pkgacct leaves in /home; root when left out."},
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
			return &Importer{env: env, accounts: map[*pack]*account{}, fresh: map[string]*account{}}, nil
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
	// accounts what each holds, read once too.
	packs    []*pack
	loaded   bool
	scanned  bool
	accounts map[*pack]*account
	// fresh are the accounts read from the archives the copies made, by
	// name, whose secrets are those of the copy.
	fresh  map[string]*account
	server serverInfo
	// notes are what finding the archives told the plan, such as the
	// accounts a live scan couldn't read.
	notes warnings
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
		im.packs, im.accounts, im.notes = nil, map[*pack]*account{}, warnings{}
		if err := im.loadLive(ctx, scan); err != nil {
			return err
		}
		im.scanned = scan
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
	im.loaded = true
	return nil
}

// account is what an archive holds, read once.
func (im *Importer) account(ctx context.Context, p *pack) (*account, error) {
	if a, ok := im.accounts[p]; ok {
		return a, nil
	}
	a, err := readAccount(ctx, p)
	if err != nil {
		return nil, err
	}
	im.accounts[p] = a
	return a, nil
}

// Scan implements hooks.Importer.
func (im *Importer) Scan(ctx context.Context) (*hooks.ImportInventory, error) {
	if err := im.load(ctx, true); err != nil {
		return nil, err
	}
	inv := &hooks.ImportInventory{Source: capabilities.ArchiveSource{Product: Name}}
	w := &warnings{list: slices.Clone(im.notes.list)}
	var accounts []*account
	for _, p := range im.packs {
		a, err := im.account(ctx, p)
		if err != nil {
			return nil, err
		}
		if err := a.scan(ctx); err != nil {
			return nil, fmt.Errorf("reading %s's archive: %w", p.user, err)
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
	msg = strings.Join(strings.FieldsFunc(msg, func(r rune) bool { return r < ' ' || r == 0x7f }), " ")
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
type owners struct {
	items   map[string]*account
	domains map[string]*account
}

// ownersOf reads the accounts' settings for whose each item is, the
// first account that has one taking it, as the inventory does.
func (im *Importer) ownersOf(ctx context.Context) (owners, error) {
	o := owners{items: map[string]*account{}, domains: map[string]*account{}}
	take := func(m map[string]*account, key string, a *account) {
		if _, ok := m[key]; !ok {
			m[key] = a
		}
	}
	for _, p := range im.packs {
		a, err := im.account(ctx, p)
		if err != nil {
			return o, err
		}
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
	return o, nil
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
// taken out first, when the archive keeps one. Live, each account's
// archive is had first, made by pkgacct anew and copied over SSH by the
// importer itself (Copy).
func (im *Importer) Transfers(ctx context.Context, items []capabilities.ArchiveItem) ([]hooks.ImportTransfer, error) {
	if err := im.load(ctx, false); err != nil {
		return nil, err
	}
	own, err := im.ownersOf(ctx)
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
		a := own.of(it)
		if a == nil || len(it.Data) == 0 {
			continue
		}
		ts, err := im.itemTransfers(ctx, a, it)
		if err != nil {
			return nil, err
		}
		if len(ts) == 0 {
			continue
		}
		p := a.pack
		if p.from != "" {
			keep(hooks.ImportTransfer{ID: p.from, Method: hooks.TransferArchive, Path: p.user + ".tar.gz", SizeBytes: p.size})
		}
		if p.homeTar && slices.ContainsFunc(ts, func(t hooks.ImportTransfer) bool { return t.Archive == homeID(p.user) }) {
			e, _ := p.file("homedir.tar")
			keep(hooks.ImportTransfer{ID: homeID(p.user), Method: hooks.TransferArchive, Archive: p.from, Path: p.member("homedir.tar"), SizeBytes: e.Size})
		}
		out = append(out, ts...)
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
			if !ok {
				// A file the home doesn't have stays as the plan says, to
				// be set by hand once its copy isn't there.
				continue
			}
			t.Archive, t.Path, t.SizeBytes = home, p.homeMember(rel), e.Size
		case it.Type == capabilities.ItemMailbox && d.Name == "mail" && it.Mailbox != nil:
			box, domain, _ := strings.Cut(it.Mailbox.Address, "@")
			if !mailboxName.MatchString(box) || !capabilities.ValidDNSName(domain) {
				continue
			}
			t.Archive, t.Path = home, p.homeMember("mail/"+domain+"/"+box)
		case it.Type == capabilities.ItemDatabase && d.Name == "dump" && it.Database != nil:
			t.Path = p.member("mysql/" + it.Database.Name + ".sql")
		case it.Type == capabilities.ItemCertificate && d.Name == "pem" && it.Certificate != nil && len(it.Certificate.Hosts) > 0:
			c, ok := a.cert(it.Certificate.Hosts[0])
			if !ok {
				continue
			}
			t.Path = p.member("sslcerts/" + c.file)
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
// Live, they come from the archives the copies made, when they did.
func (im *Importer) Secrets(ctx context.Context, items []capabilities.ArchiveItem) ([]capabilities.ArchiveSecret, error) {
	if err := im.load(ctx, false); err != nil {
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
	for _, p := range im.packs {
		a, ok := im.fresh[p.user]
		if !ok {
			var err error
			if a, err = im.account(ctx, p); err != nil {
				return nil, err
			}
		}
		var domains []string
		for _, d := range a.domains() {
			if len(boxes[d]) > 0 {
				domains = append(domains, d)
			}
		}
		if err := a.readShadows(ctx, domains); err != nil {
			return nil, fmt.Errorf("reading %s's mail passwords: %w", p.user, err)
		}
		for _, d := range domains {
			for _, box := range boxes[d] {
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
			add(source.Key(capabilities.ItemCertificate, c.Hosts[0]), "key", string(c.Key))
		}
	}
	return out, nil
}

// Copies implements source.Copier: live, the importer has each account's
// archive made and copies it itself.
func (im *Importer) Copies(t hooks.ImportTransfer) bool {
	return im.env.Reach == source.ReachAPI && t.Method == hooks.TransferArchive && t.KeepsArchive() && strings.HasPrefix(t.ID, liveID(""))
}

// Copy implements source.Copier: it has pkgacct make the account's
// archive anew through the WHM API and copies it over SSH into the
// staging directory, so each copy, the last before the switch among them,
// brings what the account has then. What comes out of it is where the
// scan found it, so an archive laid out otherwise is refused, and the
// secrets the migration keeps are read from it while it is there.
func (im *Importer) Copy(ctx context.Context, t hooks.ImportTransfer, to source.CopyTarget) (source.CopyStats, error) {
	user := strings.TrimPrefix(t.ID, liveID(""))
	if !validUser(user) {
		return source.CopyStats{}, fmt.Errorf("%s isn't an account's archive", t.ID)
	}
	if im.live == nil {
		im.live = newLive(im.env)
	}
	size, err := im.live.pkgacct(ctx, user)
	if err != nil {
		return source.CopyStats{}, err
	}
	if to.MaxBytes > 0 && size > to.MaxBytes {
		return source.CopyStats{}, fmt.Errorf("%s's archive takes %s, and the staging directory's disk has room for %s; free some space and copy again",
			user, sizeText(size), sizeText(to.MaxBytes))
	}
	stats, err := im.live.fetch(ctx, user, to.Dest, to.BandwidthKiB)
	if err != nil {
		return source.CopyStats{}, err
	}
	if to.Open == nil {
		return source.CopyStats{Files: 1, Bytes: stats.Bytes}, nil
	}
	ar, err := to.Open(ctx, to.Dest)
	if err != nil {
		return source.CopyStats{}, err
	}
	p, err := livePack(ctx, ar, user)
	if err != nil {
		return source.CopyStats{}, err
	}
	if scanned := im.packOf(user); scanned != nil && (scanned.top != p.top || scanned.homeTar != p.homeTar) {
		return source.CopyStats{}, fmt.Errorf("the archive pkgacct made of %s now isn't laid out as the one the scan read, so its data can't be found in it; scan again", user)
	}
	p.from = t.ID
	a, err := readAccount(ctx, p)
	if err != nil {
		return source.CopyStats{}, fmt.Errorf("reading %s's archive: %w", user, err)
	}
	if err := a.readShadows(ctx, a.domains()); err != nil {
		return source.CopyStats{}, fmt.Errorf("reading %s's mail passwords: %w", user, err)
	}
	im.fresh[user] = a
	return source.CopyStats{Files: 1, Bytes: stats.Bytes}, nil
}

// packOf is the archive of an account found, by its name.
func (im *Importer) packOf(user string) *pack {
	for _, p := range im.packs {
		if p.user == user {
			return p
		}
	}
	return nil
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
