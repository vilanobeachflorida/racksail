// Package directadmin imports from DirectAdmin's backups, uploaded to a
// migration or fetched for it: the archive DirectAdmin's backup tool makes
// of one user or reseller, a tar compressed with gzip or zstd. It brings
// the account on a plan made of its package; its domains, subdomains and
// pointers as sites with their document roots and PHP versions; mailboxes
// with their password hashes, forwarders, catch-alls and automatic
// replies; databases with their users and grants; DNS zones; cron jobs;
// FTP users, who become SFTP users; and certificates with their keys.
// Each item's data is taken out of the backup where it is, the account's
// own mailbox out of the archive of its home the backup holds.
package directadmin

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/modules/migration/htaccess"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// Name is the source's name in a migration's settings.
const Name = "directadmin"

// OptionPHPVersions is the field that names the PHP versions of the old
// server's slots, which a backup doesn't say.
const OptionPHPVersions = "phpVersions"

// ErrNotDirectAdmin is what a scan of an archive that isn't a DirectAdmin
// backup answers.
var ErrNotDirectAdmin = i18n.Define("migration.not_directadmin", http.StatusUnprocessableEntity,
	"{archive} doesn't look like a DirectAdmin backup: {reason}. Use the archive DirectAdmin's backup tool makes of one user or reseller, such as user.admin.acme.tar.gz.")

func init() {
	source.Register(source.Source{
		Name: Name, Title: "DirectAdmin",
		Description: "An account from a DirectAdmin backup of one user or reseller, uploaded or fetched: sites, databases, mail, DNS zones, certificates, cron jobs and FTP users, with its package as a plan.",
		Reaches:     []source.Reach{source.ReachUpload, source.ReachDownload},
		Fields: []source.Field{{
			Name: OptionPHPVersions, Title: "PHP versions",
			Description: "The PHP versions of the old server's slots, in order, as php1_release, php2_release and on in DirectAdmin's options.conf, such as 8.3, 8.1. Each site runs its slot's version; this server's default when left out.",
		}},
		Validate: func(s source.Settings) []i18n.FieldError {
			if _, ok := ParsePHPVersions(s.Options[OptionPHPVersions]); !ok {
				return []i18n.FieldError{i18n.Field("spec.settings.options."+OptionPHPVersions, i18n.ErrBadValue,
					"reason", "list up to 10 versions such as 8.3, 8.1, in the order of the old server's slots")}
			}
			return nil
		},
		Open: func(_ context.Context, env source.Env) (hooks.Importer, error) {
			if env.Archive == nil {
				return nil, fmt.Errorf("a DirectAdmin backup is read from an archive uploaded or fetched")
			}
			return &Importer{env: env}, nil
		},
	})
}

// Importer reads a DirectAdmin backup.
type Importer struct {
	env source.Env
	// b is what was read of the backup, which doesn't change while the
	// importer is open.
	b        *backup
	htaccess map[string]htaccess.Result
}

var (
	_ hooks.Importer          = (*Importer)(nil)
	_ source.SecretReader     = (*Importer)(nil)
	_ source.HtaccessReporter = (*Importer)(nil)
	_ source.Copier           = (*Importer)(nil)
)

// Htaccess implements source.HtaccessReporter. A backup holds the password
// files protected directories read among the sites' files, where their
// .htaccess files don't look for them here, so they are set by hand.
func (im *Importer) Htaccess() map[string]htaccess.Result { return im.htaccess }

// archiveName is what the backup is called in what people read: the
// uploaded file's name, or the name at the end of the address it is
// fetched from.
func (im *Importer) archiveName() string {
	s := im.env.Settings
	switch {
	case s.Upload != nil && s.Upload.Name != "":
		return s.Upload.Name
	case s.Download != nil:
		if u, err := url.Parse(s.Download.URL); err == nil && path.Base(u.Path) != "/" && path.Base(u.Path) != "." {
			return path.Base(u.Path)
		}
	}
	return "The archive"
}

// read reads what the importer needs of the backup, and with full what
// only a scan needs too: the account's settings, then, once they name a
// user, its domains' and databases'.
func (im *Importer) read(ctx context.Context, full bool) (*backup, error) {
	if im.b == nil {
		entries, truncated, err := im.env.Archive.List(ctx)
		if err != nil {
			return nil, err
		}
		b, ok := newBackup(entries, truncated, im.env.Archive.ReadFiles)
		if !ok {
			return nil, ErrNotDirectAdmin.New("archive", im.archiveName(), "reason", "it has no backup/user.conf")
		}
		b.php, _ = ParsePHPVersions(im.env.Settings.Options[OptionPHPVersions])
		if err := b.readAccount(ctx); err != nil {
			return nil, err
		}
		if !source.ValidUser(b.username()) {
			return nil, ErrNotDirectAdmin.New("archive", im.archiveName(), "reason", "its user.conf names no user")
		}
		if err := b.readSettings(ctx); err != nil {
			return nil, err
		}
		im.b = b
	}
	if full && !im.b.full {
		if err := im.b.readScan(ctx); err != nil {
			return nil, err
		}
	}
	return im.b, nil
}

// Scan implements hooks.Importer.
func (im *Importer) Scan(ctx context.Context) (*hooks.ImportInventory, error) {
	b, err := im.read(ctx, true)
	if err != nil {
		return nil, err
	}
	inv, reports := b.inventory()
	im.htaccess = reports
	return inv, nil
}

// homeArchive is the ID of the transfer that takes the archive of the
// account's home out of the backup, for the account's own mailbox.
const homeArchive = "home"

// Transfers implements hooks.Importer.
func (im *Importer) Transfers(ctx context.Context, items []capabilities.ArchiveItem) ([]hooks.ImportTransfer, error) {
	b, err := im.read(ctx, false)
	if err != nil {
		return nil, err
	}
	return b.transfers(items), nil
}

// transfers take every item's data out of the backup: the sites' files
// with the logs, statistics and FTP directories DirectAdmin keeps beside
// them left out, and the account's own mailbox out of the archive of its
// home, which is taken out first.
func (b *backup) transfers(items []capabilities.ArchiveItem) []hooks.ImportTransfer {
	sites := map[string]site{}
	for _, s := range b.sites() {
		sites[s.key] = s
	}
	dumps := map[string]string{}
	for _, db := range b.databases {
		dumps[source.Key(capabilities.ItemDatabase, db.name)] = db.dump
	}
	boxes, certs := map[string]string{}, map[string]string{}
	for _, d := range b.domains {
		for _, u := range d.mailboxes {
			boxes[source.Key(capabilities.ItemMailbox, u.User+"@"+d.name)] = b.maildir(d.name, u.User)
		}
		if d.cert != "" {
			certs[source.Key(capabilities.ItemCertificate, d.name)] = d.cert
		}
	}
	system := ""
	if addr, ok := b.systemMailbox(); ok {
		system = source.Key(capabilities.ItemMailbox, addr)
	}
	var out []hooks.ImportTransfer
	homeKept := false
	for _, it := range items {
		switch it.Type {
		case capabilities.ItemSite:
			s, ok := sites[it.Key]
			if _, has := it.DataNamed("files"); !ok || !has {
				continue
			}
			out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "files", Method: hooks.TransferArchive, Path: b.at(s.dir), Exclude: s.exclude,
				SizeBytes: sizeOf(it, "files")})
		case capabilities.ItemDatabase:
			if dump, ok := dumps[it.Key]; ok {
				out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "dump", Method: hooks.TransferArchive, Path: b.at(dump), SizeBytes: sizeOf(it, "dump")})
			}
		case capabilities.ItemMailbox:
			if _, has := it.DataNamed("mail"); !has {
				continue
			}
			if it.Key == system {
				if !homeKept {
					homeKept = true
					// The archive is kept whole while the mailbox is taken
					// out of it, so the copy needs room for its listed size.
					out = append(out, hooks.ImportTransfer{ID: homeArchive, Method: hooks.TransferArchive, Path: b.at(b.home),
						SizeBytes: max(b.entries[b.home].Size, 0)})
				}
				out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "mail", Method: hooks.TransferArchive, Archive: homeArchive, Path: "Maildir",
					SizeBytes: sizeOf(it, "mail")})
				continue
			}
			if dir := boxes[it.Key]; dir != "" {
				out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "mail", Method: hooks.TransferArchive, Path: b.at(dir), SizeBytes: sizeOf(it, "mail")})
			}
		case capabilities.ItemCertificate:
			if p, ok := certs[it.Key]; ok {
				out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "pem", Method: hooks.TransferArchive, Path: b.at(p)})
			}
		}
	}
	return out
}

// Copies implements source.Copier: the importer takes the account's own
// mailbox out of the archive of its home itself, since that archive may
// have no Maildir, and the mailbox then comes over empty rather than
// failing the copy.
func (im *Importer) Copies(t hooks.ImportTransfer) bool {
	return t.Method == hooks.TransferArchive && t.ID == "" && t.Archive == homeArchive && t.Data == "mail"
}

// Copy implements source.Copier.
func (im *Importer) Copy(ctx context.Context, t hooks.ImportTransfer, to source.CopyTarget) (source.CopyStats, error) {
	if !im.Copies(t) || !to.Directory {
		return source.CopyStats{}, fmt.Errorf("the DirectAdmin importer copies only the account's own mailbox, into a directory")
	}
	home, err := to.Archive(t.Archive)
	if err != nil {
		return source.CopyStats{}, err
	}
	// Extracting makes the directory before it looks for the Maildir, so
	// a home without one leaves the mailbox empty.
	stats, err := home.Extract(ctx, []remote.ExtractMember{{Path: t.Path, Dest: to.Dest, Directory: true, Exclude: t.Exclude}}, to.MaxBytes)
	if err != nil {
		return source.CopyStats{}, err
	}
	return source.CopyStats{Files: stats[0].Files, Bytes: stats[0].Bytes}, nil
}

func sizeOf(it capabilities.ArchiveItem, name string) int64 {
	d, _ := it.DataNamed(name)
	return d.SizeBytes
}

// Secrets implements source.SecretReader: mailboxes', database users' and
// FTP users' password hashes, and certificates' keys, as the backup keeps
// them.
func (im *Importer) Secrets(ctx context.Context, items []capabilities.ArchiveItem) ([]capabilities.ArchiveSecret, error) {
	b, err := im.read(ctx, false)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, it := range items {
		want[it.Key] = true
	}
	var out []capabilities.ArchiveSecret
	add := func(key, name, value string) {
		if want[key] && value != "" {
			want[key] = false
			out = append(out, capabilities.ArchiveSecret{Item: key, Name: name, Value: value})
		}
	}
	var keys []toRead
	for _, d := range b.domains {
		for _, u := range d.mailboxes {
			if h, err := source.PasswordHash(u.Hash); err == nil {
				add(source.Key(capabilities.ItemMailbox, u.User+"@"+d.name), "passwordHash", h)
			}
		}
		for _, u := range d.ftp {
			if h, err := source.PasswordHash(u.Hash); err == nil {
				add(source.Key(capabilities.ItemSFTPUser, u.Login), "passwordHash", h)
			}
		}
		if d.key != "" && want[source.Key(capabilities.ItemCertificate, d.name)] {
			keys = append(keys, toRead{d.key, maxPEM})
		}
	}
	for _, db := range b.databases {
		for _, u := range db.conf.Users {
			if h, ok := source.DatabaseHash(u.Hash); ok {
				add(source.Key(capabilities.ItemDatabaseUser, u.Name), "passwordHash", h)
			}
		}
	}
	if err := b.read(ctx, keys); err != nil {
		return nil, err
	}
	for _, d := range b.domains {
		if d.key != "" && strings.Contains(string(b.files[d.key]), "PRIVATE KEY") {
			add(source.Key(capabilities.ItemCertificate, d.name), "key", string(b.files[d.key]))
		}
	}
	return out, nil
}
