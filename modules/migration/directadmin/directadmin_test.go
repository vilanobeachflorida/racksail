package directadmin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote/remotetest"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration/directadmin"
)

// staged is a backup put in a migration's staging directory, as an upload
// leaves it, and the importer opened on it.
type staged struct {
	env     *remotetest.Env
	id      store.ID
	archive *remote.Archive
	imp     *Importer
}

func stage(t *testing.T, name string, data []byte, options map[string]string) *staged {
	t.Helper()
	ctx := context.Background()
	env := remotetest.New(t)
	id := store.NewID("mig")
	files := env.Machine.Backend().Files
	p := remote.StagingDir(id) + "/.download/source"
	for _, dir := range []string{remote.StagingRoot, remote.StagingDir(id), path.Dir(p)} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
			t.Fatal(err)
		}
	}
	if err := files.WriteFile(ctx, p, data, 0o600, system.Owner{User: remote.User}); err != nil {
		t.Fatal(err)
	}
	a, err := remote.OpenArchive(ctx, env.Agent, id, p)
	if err != nil {
		t.Fatal(err)
	}
	src, _ := source.Lookup(Name)
	settings := source.Settings{Reach: source.ReachUpload, Upload: &source.UploadSettings{Name: name, SizeBytes: int64(len(data))}, Options: options}
	imp, err := src.Open(ctx, source.Env{Migration: id, Settings: settings, Reach: source.ReachUpload, Archive: a})
	if err != nil {
		t.Fatal(err)
	}
	return &staged{env: env, id: id, archive: a, imp: imp.(*Importer)}
}

func find(items []capabilities.ArchiveItem, key string) *capabilities.ArchiveItem {
	for i := range items {
		if items[i].Key == key {
			return &items[i]
		}
	}
	return nil
}

func warned(inv *hooks.ImportInventory, item, part string) bool {
	return slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
		return w.Item == item && strings.Contains(w.Message, part)
	})
}

// A user's backup, compressed with gzip or zstd, comes to one account on
// its package's plan with everything it has, and the plan says what
// doesn't come over as it was.
func TestScanUserBackup(t *testing.T) {
	for _, zst := range []bool{false, true} {
		t.Run(map[bool]string{false: "gzip", true: "zstd"}[zst], func(t *testing.T) {
			s := stage(t, "user.resell.acme.tar.gz", fixtures.UserBackup(zst), map[string]string{OptionPHPVersions: "8.3, 8.1"})
			inv, err := s.imp.Scan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if err := inv.Validate(); err != nil {
				t.Fatalf("the inventory isn't valid: %v", err)
			}
			if inv.Source.Product != Name || len(inv.Accounts) != 1 {
				t.Fatalf("source %+v, %d accounts", inv.Source, len(inv.Accounts))
			}
			acct := inv.Accounts[0]
			if a := acct.Account; a.Slug != "acme" || a.Name != "Acme Inc" || a.Email != "owner@example.com" || a.Plan != "plan:bronze" {
				t.Errorf("the account = %+v", a)
			}
			checkPlan(t, inv)
			checkSites(t, inv, acct.Items)
			checkMail(t, inv, acct.Items)
			checkDatabases(t, inv, acct.Items)
			checkRest(t, inv, acct.Items)
			if r, ok := s.imp.Htaccess()["site:shop.example.com"]; !ok || !r.Apache {
				t.Errorf("the shop's .htaccess = %+v", r)
			}
			if r := s.imp.Htaccess()["site:example.com"]; r.Apache || len(r.Lines) == 0 {
				t.Errorf("example.com's .htaccess = %+v", r)
			}
		})
	}
}

func checkPlan(t *testing.T, inv *hooks.ImportInventory) {
	t.Helper()
	plan := find(inv.Items, "plan:bronze")
	if plan == nil {
		t.Fatalf("no plan in %+v", inv.Items)
	}
	want := map[string]int64{"hosting.disk": 2000 << 20, "hosting.bandwidth": 20000 << 20, "hosting.domains": 5, "databases.databases": 5,
		"mail.mailboxes": 50, "mail.aliases": 20, "web.sites": 15}
	for meter, v := range want {
		if plan.Plan.Limits[meter] != v {
			t.Errorf("%s = %d, want %d", meter, plan.Plan.Limits[meter], v)
		}
	}
	if len(plan.Plan.Limits) != len(want) || !slices.Equal(plan.Plan.Features, []string{"hosting.shell"}) {
		t.Errorf("the plan = %+v", plan.Plan)
	}
	if !warned(inv, "plan:bronze", "without its limits of 150000 files (inodes), 3 FTP accounts, 0 mailing lists, 5 domain pointers") {
		t.Errorf("no warning of the limits that don't come over: %+v", inv.Warnings)
	}
	if !warned(inv, "", "created by the reseller resell") {
		t.Errorf("no warning of the reseller: %+v", inv.Warnings)
	}
}

func checkSites(t *testing.T, inv *hooks.ImportInventory, items []capabilities.ArchiveItem) {
	t.Helper()
	main := find(items, "site:example.com")
	if main == nil {
		t.Fatalf("no example.com in %+v", items)
	}
	if s := main.Site; s.Runtime != "php" || s.RuntimeVersion != "8.1" || s.Root != "public_html" || s.Htaccess ||
		!slices.Equal(s.Aliases, []string{"www.example.com", "example.net", "www.example.net", "example.org", "www.example.org"}) ||
		!slices.Equal(s.Databases, []string{"database:acme_wp"}) || s.Certificate != "certificate:example.com" {
		t.Errorf("example.com = %+v", s)
	}
	if d, _ := main.DataNamed("files"); d.SizeBytes != int64(len(fixtures.IndexPHP)+len(fixtures.PrivateFile))+wpConfigAndHtaccess(t) {
		t.Errorf("example.com's files take %d bytes", d.SizeBytes)
	}
	if !warned(inv, "site:example.com", "example.org and www.example.org redirected to example.com on the old server, and answer with the site here; "+
		"add the redirect to the site if they should still redirect") {
		t.Errorf("no warning of the redirecting pointer: %+v", inv.Warnings)
	}
	if !warned(inv, "site:example.com", `sets "upload_max_filesize 64M" for PHP`) {
		t.Errorf("no warning of the PHP setting: %+v", inv.Warnings)
	}
	shop := find(items, "site:shop.example.com")
	if shop == nil || shop.Site.Runtime != "php" || shop.Site.RuntimeVersion != "8.1" || !shop.Site.Htaccess || shop.Site.Root != "" ||
		shop.Site.Certificate != "certificate:example.com" || !slices.Equal(shop.Site.Aliases, []string{"www.shop.example.com"}) {
		t.Errorf("shop.example.com = %+v", shop)
	}
	blog := find(items, "site:blog.example.com")
	if blog == nil || blog.Site.Runtime != "static" {
		t.Errorf("blog.example.com = %+v", blog)
	}
	other := find(items, "site:acme.example")
	if other == nil || other.Site.Runtime != "static" || other.Site.Certificate != "" {
		t.Errorf("acme.example = %+v", other)
	}
	if find(items, "certificate:acme.example") != nil || !warned(inv, "certificate:acme.example", "expired on 2025-01-01") {
		t.Errorf("the expired certificate came over, or wasn't warned of: %+v", inv.Warnings)
	}
	cert := find(items, "certificate:example.com")
	if cert == nil || !slices.Equal(cert.Certificate.Hosts, []string{"example.com", "www.example.com", "*.example.com"}) || cert.Certificate.NotAfter.Before(time.Now()) {
		t.Errorf("the certificate = %+v", cert)
	}
}

// wpConfigAndHtaccess is what the WordPress site's wp-config.php and
// .htaccess take, as the fixture writes them.
func wpConfigAndHtaccess(t *testing.T) int64 {
	t.Helper()
	var n int64
	tr := tar.NewReader(gunzip(t, fixtures.UserBackup(false)))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return n
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Name == "domains/example.com/public_html/wp-config.php" || h.Name == "domains/example.com/public_html/.htaccess" {
			n += h.Size
		}
	}
}

func gunzip(t testing.TB, data []byte) io.Reader {
	t.Helper()
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func checkMail(t *testing.T, inv *hooks.ImportInventory, items []capabilities.ArchiveItem) {
	t.Helper()
	md := find(items, "mail_domain:example.com")
	if md == nil || md.MailDomain.CatchAll != "info@example.com" {
		t.Errorf("the mail domain = %+v", md)
	}
	if find(items, "mail_domain:acme.example") != nil {
		t.Error("a domain without mail has a mail domain")
	}
	if !warned(inv, "mail_domain:example.com", "Mail to example.net and example.org, pointers of example.com, went to example.com's addresses on the old server") {
		t.Errorf("no warning of the pointers' mail: %+v", inv.Warnings)
	}
	info := find(items, "mailbox:info@example.com")
	if info == nil || info.Mailbox.QuotaBytes != 524288000 {
		t.Fatalf("info = %+v", info)
	}
	if d, _ := info.DataNamed("mail"); d.SizeBytes != int64(len(fixtures.InfoMessage)) {
		t.Errorf("info's mail takes %d bytes", d.SizeBytes)
	}
	if legacy := find(items, "mailbox:legacy@example.com"); legacy == nil || len(legacy.Data) != 0 {
		t.Errorf("legacy, without a Maildir = %+v", legacy)
	}
	if !warned(inv, "mailbox:legacy@example.com", "password hash isn't one Racksail knows") {
		t.Errorf("no warning of legacy's hash: %+v", inv.Warnings)
	}
	own := find(items, "mailbox:acme@example.com")
	if own == nil || len(own.Data) != 1 || !warned(inv, "mailbox:acme@example.com", "account's own mailbox") {
		t.Errorf("the account's own mailbox = %+v", own)
	}
	for addr, want := range map[string][]string{
		"mail_alias:support@example.com": {"info@example.com", "jo@example.net"},
		"mail_alias:team@example.com":    {"info@example.com", "bo@example.net"},
	} {
		if a := find(items, addr); a == nil || !slices.Equal(a.MailAlias.Destinations, want) {
			t.Errorf("%s = %+v", addr, a)
		}
	}
	if find(items, "mail_alias:orders@example.com") != nil || !warned(inv, "mail_alias:orders@example.com", "isn't an address") {
		t.Errorf("the pipe came over, or wasn't warned of: %+v", inv.Warnings)
	}
	if ar := find(items, "autoresponder:info@example.com"); ar == nil || ar.Autoresponder.Subject != "Out of the office" ||
		ar.Autoresponder.Body != "Thanks for writing. We reply within a day." || !ar.Autoresponder.Start.IsZero() {
		t.Errorf("info's autoresponder = %+v", ar)
	}
	if v := find(items, "autoresponder:sales@example.com"); v == nil || v.Autoresponder.Subject != "Automatic reply" ||
		!v.Autoresponder.Start.Equal(time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)) || !v.Autoresponder.End.Equal(time.Date(2027, 1, 4, 18, 0, 0, 0, time.UTC)) {
		t.Errorf("sales' vacation message = %+v", v)
	}
}

func checkDatabases(t *testing.T, inv *hooks.ImportInventory, items []capabilities.ArchiveItem) {
	t.Helper()
	for _, name := range []string{"acme_wp", "acme_shop"} {
		db := find(items, "database:"+name)
		if db == nil || db.Database.Engine != "mariadb" || db.Database.Charset != "utf8mb4" {
			t.Errorf("%s = %+v", name, db)
		}
	}
	wp := find(items, "database_user:acme_wp")
	if wp == nil || !slices.Equal(wp.DatabaseUser.Hosts, []string{"localhost"}) || len(wp.DatabaseUser.Grants) != 1 ||
		!slices.Equal(wp.DatabaseUser.Grants[0].Privileges, []string{"ALL"}) {
		t.Errorf("acme_wp's user = %+v", wp)
	}
	ro := find(items, "database_user:acme_ro")
	if ro == nil || !slices.Equal(ro.DatabaseUser.Hosts, []string{"localhost", "192.0.2.%"}) {
		t.Fatalf("acme_ro = %+v", ro)
	}
	grants := map[string][]string{}
	for _, g := range ro.DatabaseUser.Grants {
		grants[g.Database] = g.Privileges
	}
	if len(grants) != 2 || !slices.Equal(grants["database:acme_wp"], []string{"SELECT", "SHOW VIEW"}) || !slices.Equal(grants["database:acme_shop"], []string{"SELECT"}) {
		t.Errorf("acme_ro's grants = %+v", ro.DatabaseUser.Grants)
	}
	if !warned(inv, "database_user:acme_shop", "password hash isn't one Racksail knows") {
		t.Errorf("no warning of acme_shop's hash: %+v", inv.Warnings)
	}
}

func checkRest(t *testing.T, inv *hooks.ImportInventory, items []capabilities.ArchiveItem) {
	t.Helper()
	for _, z := range []string{"dns_zone:example.com", "dns_zone:example.net", "dns_zone:acme.example"} {
		if find(items, z) == nil {
			t.Errorf("no %s", z)
		}
	}
	// Jobs get the site whose files they name, by its directory, the
	// domain's or the home's public_html that leads to it, from the root,
	// ~ or $HOME, or else the site whose address they fetch.
	jobs := map[string]string{"cron_job:acme-1": "site:example.com", "cron_job:acme-2": "site:shop.example.com", "cron_job:acme-3": "",
		"cron_job:acme-4": "site:example.com", "cron_job:acme-5": "site:blog.example.com", "cron_job:acme-6": "site:shop.example.com",
		"cron_job:acme-7": "site:blog.example.com", "cron_job:acme-8": "site:example.com", "cron_job:acme-9": "site:example.com"}
	for key, site := range jobs {
		if j := find(items, key); j == nil || j.CronJob.Site != site {
			t.Errorf("%s = %+v", key, j)
		}
	}
	if !warned(inv, "", "sets MAILTO") {
		t.Errorf("no warnings of the crontab: %+v", inv.Warnings)
	}
	// A job without a site doesn't come over, which the plan says rather
	// than that it is to be checked once imported, and those that name the
	// home's paths, however they name them, are to be checked.
	if !warned(inv, "cron_job:acme-3", "names neither the files nor an address of a site that comes over, so it doesn't come over") ||
		warned(inv, "cron_job:acme-3", "once it is imported") {
		t.Errorf("no warning that acme-3 doesn't come over: %+v", inv.Warnings)
	}
	for key, want := range map[string]bool{"cron_job:acme-1": true, "cron_job:acme-7": true, "cron_job:acme-8": true, "cron_job:acme-6": false, "cron_job:acme-9": false} {
		if got := warned(inv, key, "names paths under /home/acme/, which are laid out differently here"); got != want {
			t.Errorf("%s warned of the home's paths: %v", key, got)
		}
	}
	// FTP users are kept to the folders the files they were kept to are
	// in here: the site's, by the name the site gets, the blog's through
	// the home's public_html, and an empty one for files that stay behind.
	for key, home := range map[string]string{
		"sftp_user:designer@example.com": "sites/example/files/public_html",
		"sftp_user:blogger@example.com":  "sites/blog/files",
		"sftp_user:archive@example.com":  "backups",
	} {
		if u := find(items, key); u == nil || u.SFTPUser.Home != home {
			t.Errorf("%s = %+v", key, u)
		}
	}
	if !warned(inv, "sftp_user:designer@example.com", "comes over as an SFTP user, with the same password, that signs in as acme-designer rather than designer@example.com") ||
		!warned(inv, "sftp_user:designer@example.com", "kept to sites/example/files/public_html, where example.com's files go when the site is imported under the name example") ||
		!warned(inv, "sftp_user:blogger@example.com", "signs in as acme-blogger rather than blogger@example.com") ||
		!warned(inv, "sftp_user:blogger@example.com", "kept to sites/blog/files, where blog.example.com's files go") ||
		!warned(inv, "sftp_user:archive@example.com", "without a password until one is set") ||
		!warned(inv, "sftp_user:archive@example.com", "kept to backups in the account's folder, which starts empty") {
		t.Errorf("no warnings of where the FTP users are kept and what they sign in as: %+v", inv.Warnings)
	}
	if find(items, "sftp_user:acme@example.com") != nil || find(items, "sftp_user:stray@example.com") != nil {
		t.Error("the account's own FTP login, or a user kept outside its files, came over")
	}
	if !warned(inv, "", `"stray@example.com" is kept to "/var/www/elsewhere"`) {
		t.Errorf("no warning of the stray FTP user: %+v", inv.Warnings)
	}
}

// Every item's data is taken out of the backup: the sites' files without
// their logs and the subdomains within them, the dumps, the Maildirs, the
// account's own mailbox out of its home's archive and the certificate.
// The secrets are the hashes and the key the backup keeps.
func TestTransfersAndSecrets(t *testing.T) {
	ctx := context.Background()
	s := stage(t, "user.resell.acme.tar.zst", fixtures.UserBackup(true), nil)
	inv, err := s.imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	items := inv.Accounts[0].Items
	transfers, err := s.imp.Transfers(ctx, items)
	if err != nil {
		t.Fatal(err)
	}
	if err := hooks.ValidateTransfers(transfers); err != nil {
		t.Fatal(err)
	}
	byItem := map[string]hooks.ImportTransfer{}
	for _, tr := range transfers {
		if tr.Method != hooks.TransferArchive {
			t.Errorf("%s is copied by %s", tr.Item, tr.Method)
		}
		if own := tr.Item == "mailbox:acme@example.com"; s.imp.Copies(tr) != own {
			t.Errorf("the importer copies %s %s itself: %v", tr.Item, tr.ID, !own)
		}
		byItem[tr.Item+" "+tr.Data+" "+tr.ID] = tr
	}
	want := map[string]string{
		"site:example.com files ":          "domains/example.com",
		"site:shop.example.com files ":     "domains/example.com/public_html/shop",
		"database:acme_wp dump ":           "backup/acme_wp.sql.zst",
		"database:acme_shop dump ":         "backup/acme_shop.sql",
		"mailbox:info@example.com mail ":   "imap/example.com/info/Maildir",
		"mailbox:acme@example.com mail ":   "Maildir",
		"  home":                           "backup/home.tar.zst",
		"certificate:example.com pem ":     "backup/example.com/domain.cert.combined",
		"site:blog.example.com files ":     "domains/example.com/public_html/blog",
		"site:acme.example files ":         "domains/acme.example",
		"mailbox:sales@example.com mail ":  "imap/example.com/sales/Maildir",
		"mailbox:legacy@example.com mail ": "",
	}
	for k, p := range want {
		tr, ok := byItem[k]
		if p == "" {
			if ok {
				t.Errorf("%s is copied from %s", k, tr.Path)
			}
			continue
		}
		if !ok || tr.Path != p {
			t.Errorf("%s: %+v", k, tr)
		}
	}
	if tr := byItem["mailbox:acme@example.com mail "]; tr.Archive != homeArchive {
		t.Errorf("the account's own mailbox is taken out of %q", tr.Archive)
	}
	// The copy's room counts the archive of the home, which is kept while
	// the mailbox is taken out of it, at the size the listing gives.
	entries, _, err := s.archive.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(entries, func(e remote.ArchiveEntry) bool { return e.Name == "backup/home.tar.zst" })
	if i < 0 || entries[i].Size == 0 || byItem["  home"].SizeBytes != entries[i].Size {
		t.Errorf("the archive of the home needs %d bytes, of %+v", byItem["  home"].SizeBytes, entries)
	}
	if tr := byItem["site:example.com files "]; !slices.Equal(tr.Exclude, []string{"/logs/", "/stats/", "/public_ftp/", "/private_html", "/public_html/blog/", "/public_html/shop/"}) {
		t.Errorf("example.com leaves out %v", tr.Exclude)
	}

	// Taking the site out as the migration does leaves out what it should.
	dest := remote.StagingDir(s.id) + "/acme/site"
	stats, err := s.archive.Extract(ctx, []remote.ExtractMember{{Path: "domains/example.com", Dest: dest, Directory: true, Exclude: byItem["site:example.com files "].Exclude}}, 1<<30)
	if err != nil || !stats[0].Found {
		t.Fatalf("extracting: %+v %v", stats, err)
	}
	files := s.env.Machine.Backend().Files
	if data, err := files.ReadFile(ctx, dest+"/public_html/index.php", 1<<20); err != nil || string(data) != fixtures.IndexPHP {
		t.Errorf("index.php = %q, %v", data, err)
	}
	for _, p := range []string{"/logs", "/stats", "/public_ftp", "/private_html", "/public_html/blog", "/public_html/shop"} {
		if _, err := files.Stat(ctx, dest+p); err == nil {
			t.Errorf("%s came over", p)
		}
	}

	secrets, err := s.imp.Secrets(ctx, items)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, sec := range secrets {
		got[sec.Item+" "+sec.Name] = sec.Value
	}
	if h := got["mailbox:info@example.com passwordHash"]; !strings.HasPrefix(h, "{SHA512-CRYPT}$6$saltsalt$") {
		t.Errorf("info's hash = %q", h)
	}
	if h := got["mailbox:sales@example.com passwordHash"]; !strings.HasPrefix(h, "{SHA512-CRYPT}$6$") {
		t.Errorf("sales' hash = %q", h)
	}
	if h := got["database_user:acme_wp passwordHash"]; h != "*2470C0C06DEE42FD1618BB99005ADCA2EC9D1E19" {
		t.Errorf("acme_wp's hash = %q", h)
	}
	for _, u := range []string{"designer", "blogger"} {
		if h := got["sftp_user:"+u+"@example.com passwordHash"]; h != "{MD5-CRYPT}$1$saltsalt$0123456789abcdefghijkl" {
			t.Errorf("%s's hash = %q", u, h)
		}
	}
	if k := got["certificate:example.com key"]; !strings.Contains(k, "PRIVATE KEY") {
		t.Errorf("the certificate's key = %q", k)
	}
	for _, missing := range []string{"mailbox:legacy@example.com passwordHash", "database_user:acme_shop passwordHash", "mailbox:acme@example.com passwordHash",
		"sftp_user:archive@example.com passwordHash"} {
		if _, ok := got[missing]; ok {
			t.Errorf("%s came over", missing)
		}
	}
}

// A reseller's backup comes to the reseller's own account on its package,
// saying what it sold: the accounts it created and the packages they are
// on come over from their own backups.
func TestScanResellerBackup(t *testing.T) {
	s := stage(t, "reseller.admin.resell.tar.gz", fixtures.ResellerBackup(), nil)
	inv, err := s.imp.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := inv.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(inv.Accounts) != 1 || inv.Accounts[0].Account.Slug != "resell" || inv.Accounts[0].Account.Plan != "plan:gold" {
		t.Fatalf("accounts = %+v", inv.Accounts)
	}
	if plan := find(inv.Items, "plan:gold"); plan == nil || plan.Plan.Limits["hosting.disk"] != 10000<<20 || len(plan.Plan.Features) != 0 {
		t.Errorf("the plan = %+v", plan)
	}
	if !warned(inv, "", "resell was a reseller on the old server") || !warned(inv, "", "20 accounts, 50000 MB of disk, 500000 MB of bandwidth a month") {
		t.Errorf("no warning of the reseller: %+v", inv.Warnings)
	}
	// The packages it sold are no plans of its account, which no account
	// of the migration's is on: their accounts' own backups bring them.
	if len(inv.Items) != 1 {
		t.Errorf("the plans = %+v", inv.Items)
	}
	for _, part := range []string{
		"resell sold the package bronze, with 2000 MB of disk, 20000 MB of bandwidth a month, 5 domains, 10 subdomains, 5 databases, 50 mailboxes, 20 forwarders and shell access",
		"resell sold the package silver, with 10000 MB of disk, 50000 MB of bandwidth a month, 20 domains, 20 databases and 200 mailboxes",
		"The packages resell sold come over as plans with the accounts on them, each migrated from its own backup under the reseller here",
	} {
		if !warned(inv, "", part) {
			t.Errorf("no warning with %q: %+v", part, inv.Warnings)
		}
	}
	if site := find(inv.Accounts[0].Items, "site:resell.example"); site == nil || site.Site.Runtime != "static" || site.Site.RuntimeVersion != "" {
		t.Errorf("the site = %+v", site)
	}
	if !warned(inv, "", "doesn't say which PHP versions") {
		t.Errorf("no warning of the PHP versions: %+v", inv.Warnings)
	}
}

// A backup packed into a directory of another archive is read where it is,
// and an account whose limits were changed from its package's gets a plan
// of its own.
func TestScanRepackedBackup(t *testing.T) {
	data := repack(t, fixtures.UserBackup(false), "copies/acme", func(name string, body []byte) []byte {
		if name == "backup/user.conf" {
			return bytes.Replace(body, []byte("package=bronze"), []byte("package=custom"), 1)
		}
		return body
	})
	s := stage(t, "copies.tar.gz", data, nil)
	ctx := context.Background()
	inv, err := s.imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := inv.Validate(); err != nil {
		t.Fatal(err)
	}
	if plan := find(inv.Items, "plan:acme-custom"); plan == nil || plan.Plan.Name != "acme's own limits" || inv.Accounts[0].Account.Plan != plan.Key {
		t.Errorf("the plan = %+v", plan)
	}
	transfers, err := s.imp.Transfers(ctx, inv.Accounts[0].Items)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(transfers, func(tr hooks.ImportTransfer) bool {
		return tr.Item == "site:example.com" && tr.Path == "copies/acme/domains/example.com"
	}) {
		t.Errorf("transfers = %+v", transfers)
	}
}

// repack is a backup's entries in a directory of a gzipped tar, each
// file's body as change makes it.
func repack(t *testing.T, backup []byte, dir string, change func(string, []byte) []byte) []byte {
	t.Helper()
	tr := tar.NewReader(gunzip(t, backup))
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		body = change(h.Name, body)
		h.Name, h.Size = dir+"/"+h.Name, int64(len(body))
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// An archive that isn't a DirectAdmin backup says so, by its name.
func TestNotDirectAdmin(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := "NAME='acme'\n"
	if err := tw.WriteHeader(&tar.Header{Name: "hestia/user.conf", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(tw, body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	s := stage(t, "acme.2026-10-01.tar", buf.Bytes(), nil)
	_, err := s.imp.Scan(context.Background())
	var e *i18n.Error
	if !errors.As(err, &e) || e.Code != ErrNotDirectAdmin.Code || !strings.Contains(err.Error(), "acme.2026-10-01.tar doesn't look like a DirectAdmin backup") {
		t.Fatalf("scanning = %v", err)
	}
}

// The PHP versions a migration's settings name are checked as the slots'.
func TestValidatePHPVersions(t *testing.T) {
	src, _ := source.Lookup(Name)
	base := source.Settings{Reach: source.ReachUpload, Upload: &source.UploadSettings{Name: "acme.tar.gz", SizeBytes: 10, SHA256: strings.Repeat("a", 64)}}
	ok := base
	ok.Options = map[string]string{OptionPHPVersions: "8.3, 8.1"}
	if errs := src.Check(ok); len(errs) != 0 {
		t.Errorf("8.3, 8.1: %v", errs)
	}
	bad := base
	bad.Options = map[string]string{OptionPHPVersions: "eight"}
	if errs := src.Check(bad); len(errs) != 1 {
		t.Errorf("eight: %v", errs)
	}
}

// A reseller's packages are those packages.list names, then the others
// that have a .pkg, each said with its limits: one without settings says
// so. A user sold none, and its .pkg files aren't read.
func TestResellerPackages(t *testing.T) {
	files := map[string]string{
		"backup/user.conf":             "username=resell\nusertype=reseller\npackage=gold\nquota=10000\n",
		"backup/packages.list":         "gold\nbronze\nlost\n../x\n\nbronze\n",
		"backup/packages/gold.pkg":     "quota=500\n",
		"backup/packages/bronze.pkg":   "quota=100\nssh=ON\n",
		"backup/packages/archived.pkg": "quota=unlimited\n",
		"backup/packages/notes.txt":    "not a package\n",
		"backup/packages/old/x.pkg":    "quota=1\n",
	}
	inv, _ := fromFiles(files).inventory()
	if err := inv.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(inv.Items) != 1 || inv.Items[0].Key != "plan:gold" || inv.Items[0].Plan.Limits["hosting.disk"] != 10000<<20 {
		t.Errorf("the plans = %+v", inv.Items)
	}
	var said []string
	for _, w := range inv.Warnings {
		if strings.HasPrefix(w.Message, "resell sold the package") || strings.Contains(w.Message, "of the package") {
			said = append(said, w.Message)
		}
	}
	if want := []string{
		"resell sold the package gold, with 500 MB of disk", "resell sold the package bronze, with 100 MB of disk and shell access",
		"The backup has no settings of the package lost, so it isn't listed", "resell sold the package archived, without limits",
	}; !slices.Equal(said, want) {
		t.Errorf("the packages said = %q", said)
	}

	files["backup/user.conf"] = "username=acme\nusertype=user\npackage=bronze\n"
	var asked []string
	inv, _ = readFiles(files, &asked).inventory()
	if len(inv.Items) != 1 || inv.Items[0].Key != "plan:bronze" || inv.Items[0].Plan.Limits["hosting.disk"] != 0 || warned(inv, "", "sold the package") {
		t.Errorf("a user's plans = %+v, warnings %+v", inv.Items, inv.Warnings)
	}
	if slices.ContainsFunc(asked, func(p string) bool { return strings.HasSuffix(p, ".pkg") }) {
		t.Errorf("a user's backup read %q", asked)
	}

	// A reseller selling more packages than are listed says so, and the
	// others' settings aren't read.
	many := map[string]string{"backup/user.conf": "username=resell\nusertype=reseller\npackage=gold\n"}
	var list strings.Builder
	for i := range maxPackages + 5 {
		name := "p" + strconv.Itoa(i)
		list.WriteString(name + "\n")
		many["backup/packages/"+name+".pkg"] = "quota=1\n"
	}
	many["backup/packages.list"] = list.String()
	asked = nil
	inv, _ = readFiles(many, &asked).inventory()
	if err := inv.Validate(); err != nil {
		t.Fatal(err)
	}
	if !warned(inv, "", "resell sold the package p199, with 1 MB of disk") || warned(inv, "", "the package p200") ||
		!warned(inv, "", "resell sold more than 200 packages; the first 200 are listed") {
		t.Errorf("warnings %+v", inv.Warnings)
	}
	if slices.Contains(asked, "backup/packages/p200.pkg") || !slices.Contains(asked, "backup/packages/p199.pkg") {
		t.Errorf("read %d files, p200's settings among them: %v", len(asked), slices.Contains(asked, "backup/packages/p200.pkg"))
	}
}

// The account's own mailbox is taken out of the archive of its home by the
// importer itself, which leaves it empty when that archive has no Maildir
// rather than failing the copy.
func TestCopyOwnMailbox(t *testing.T) {
	for name, c := range map[string]struct {
		backup []byte
		files  int64
	}{
		"with mail":    {fixtures.UserBackup(false), 1},
		"without mail": {fixtures.UserBackupWithoutOwnMail(), 0},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := stage(t, "user.resell.acme.tar.gz", c.backup, nil)
			inv, err := s.imp.Scan(ctx)
			if err != nil {
				t.Fatal(err)
			}
			transfers, err := s.imp.Transfers(ctx, inv.Accounts[0].Items)
			if err != nil {
				t.Fatal(err)
			}
			var home, own hooks.ImportTransfer
			for _, tr := range transfers {
				switch {
				case tr.ID == homeArchive:
					home = tr
				case tr.Item == "mailbox:acme@example.com":
					own = tr
				}
			}
			if !s.imp.Copies(own) || s.imp.Copies(home) {
				t.Fatalf("the importer copies the home %v, the mailbox %v", s.imp.Copies(home), s.imp.Copies(own))
			}
			// The migration keeps the archive of the home before the
			// mailbox is taken out of it.
			kept := remote.StagingDir(s.id) + "/.nested/home"
			if stats, err := s.archive.Extract(ctx, []remote.ExtractMember{{Path: home.Path, Dest: kept}}, 1<<30); err != nil || !stats[0].Found {
				t.Fatalf("keeping the home's archive: %+v %v", stats, err)
			}
			ar, err := remote.OpenArchive(ctx, s.env.Agent, s.id, kept)
			if err != nil {
				t.Fatal(err)
			}
			dest := remote.StagingDir(s.id) + "/acme/mailbox"
			stats, err := s.imp.Copy(ctx, own, source.CopyTarget{Dest: dest, Directory: true, MaxBytes: 1 << 30,
				Archive: func(id string) (*remote.Archive, error) {
					if id != homeArchive {
						return nil, errors.New("no archive " + id)
					}
					return ar, nil
				}})
			if err != nil || stats.Files != c.files {
				t.Fatalf("copying = %+v, %v", stats, err)
			}
			files := s.env.Machine.Backend().Files
			if info, err := files.Stat(ctx, dest); err != nil || !info.Mode.IsDir() {
				t.Fatalf("the mailbox's directory = %+v, %v", info, err)
			}
			data, err := files.ReadFile(ctx, dest+"/cur/1700000300.M4P1.da:2,S", 1<<20)
			if c.files == 1 && (err != nil || string(data) != fixtures.OwnMessage) {
				t.Errorf("the message = %q, %v", data, err)
			}
		})
	}
}

// What a backup says goes into warnings, names and titles as one line of
// text, so that odd characters in it cost what holds them, never the
// scan: tabs, control characters and bytes that aren't UTF-8 among them.
func TestScanOddText(t *testing.T) {
	files := fixtureFiles(t)
	files["backup/user.conf"] = strings.Replace(strings.Replace(files["backup/user.conf"], "name=Acme Inc", "name=Acme\u0085Inc\x01", 1),
		"package=bronze", "package=bro\u0085nze\xe9", 1)
	files["domains/example.com/public_html/.htaccess"] += "php_value error_prepend_string \"<!--\tdebug -->\"\n"
	files["backup/example.com/ftp.passwd"] += "de\x01signer=passwd=x&path=/home/acme&type=custom\n" +
		"odd=passwd=x&path=/var/%01www&type=custom\nodder=passwd=x&path=/var/%FFwww&type=custom\n"
	files["backup/acme_wp.conf"] += "ac\x01me=select_priv=Y&passwd=%2A0D3CED9BEC10A777AEC23CCC353A8C08A633045E\n"
	files["backup/acme_shop.conf"] = strings.Replace(files["backup/acme_shop.conf"], "accesshosts=0=localhost&1=192.0.2.%25", "accesshosts=0=localhost&1=%01", 1)
	files["backup/example.com/email/reply/info.msg"] = "Subject: Away\x07 \xff\n\nBack\x00 soon.\tThanks.\n"
	b := fromFiles(files)
	inv, _ := b.inventory()
	if err := inv.Validate(); err != nil {
		t.Fatalf("the inventory isn't valid: %v", err)
	}
	if len(inv.Accounts) != 1 || inv.Accounts[0].Account.Name != "Acme Inc" || inv.Accounts[0].Account.Plan != "plan:bro-nze" {
		t.Fatalf("accounts = %+v", inv.Accounts)
	}
	if plan := find(inv.Items, "plan:bro-nze"); plan == nil || plan.Plan.Name != "bro nzeé" {
		t.Errorf("the plan = %+v", plan)
	}
	items := inv.Accounts[0].Items
	if ar := find(items, "autoresponder:info@example.com"); ar == nil || ar.Autoresponder.Subject != "Away ÿ" || ar.Autoresponder.Body != "Back soon.\tThanks." {
		t.Errorf("the autoresponder = %+v", ar)
	}
	if u := find(items, "database_user:acme_ro"); u == nil || !slices.Equal(u.DatabaseUser.Hosts, []string{"localhost"}) {
		t.Errorf("acme_ro = %+v", u)
	}
	for _, part := range []string{
		`sets "error_prepend_string <!--\tdebug -->" for PHP`, `"odd@example.com" is kept to "/var/\x01www"`, `"odder@example.com" is kept to "/var/\xffwww"`,
		`"de\x01signer@example.com" doesn't come over`, `"ac\x01me" doesn't come over`, `users connected from "\x01"`,
	} {
		if !slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool { return strings.Contains(w.Message, part) }) {
			t.Errorf("no warning with %s: %+v", part, inv.Warnings)
		}
	}
}

// Sites' folders are named as the web module names the sites it imports,
// which its tests check against the same names.
func TestSiteName(t *testing.T) {
	taken := map[string]bool{}
	for _, c := range fixtures.SiteNames {
		if got := siteName(c.Domain, taken); got != c.Name {
			t.Errorf("siteName(%s) = %s, want %s", c.Domain, got, c.Name)
		}
	}
	if got := siteName("WWW.Example.NET", map[string]bool{}); got != "example" {
		t.Errorf("a domain in capitals is named %s", got)
	}
}

// FTP users are said to sign in as the files module names the SFTP users
// it imports, which its tests check against the same names, without the
// account's name in front of a login that has it.
func TestSFTPName(t *testing.T) {
	taken := map[string]bool{}
	for _, c := range fixtures.SFTPNames {
		if got := sftpName("acme", c.Login, taken); got != c.Name {
			t.Errorf("sftpName(%s) = %s, want %s", c.Login, got, c.Name)
		}
	}
	for login, want := range map[string]string{"acme-backup@example.com": "backup", "acme_logs@example.com": "logs", "Acme-Web@example.com": "web"} {
		if got := sftpName("acme", login, map[string]bool{}); got != want {
			t.Errorf("sftpName(%s) = %s, want %s", login, got, want)
		}
	}
}

// An FTP user kept to a directory that held sites' directories, such as
// domains, is kept to the folder that holds their folders, when that holds
// no other site's, rather than to an empty one: the files come over, in
// the sites' folders. One kept to a site's files that held other sites'
// is told where those went.
func TestFTPFoldersOfSites(t *testing.T) {
	files := fixtureFiles(t)
	files["backup/example.com/ftp.passwd"] += "webmaster=passwd=plain&path=/home/acme/domains&type=custom\n"
	inv, _ := fromFiles(files).inventory()
	items := inv.Accounts[0].Items
	if u := find(items, "sftp_user:webmaster@example.com"); u == nil || u.SFTPUser.Home != "sites" {
		t.Errorf("the user kept to domains = %+v", u)
	}
	if !warned(inv, "sftp_user:webmaster@example.com", "kept to sites, which holds the folders the sites whose directories were within /home/acme/domains, "+
		"which it was kept to, bring their files to: sites/example/files for example.com, sites/blog/files for blog.example.com, "+
		"sites/shop/files for shop.example.com and sites/acme/files for acme.example; check the folders once the sites are imported") {
		t.Errorf("no warning of where the user kept to domains is: %+v", inv.Warnings)
	}
	if !warned(inv, "sftp_user:designer@example.com", "kept to sites/example/files/public_html, where example.com's files go when the site is imported "+
		"under the name example, while the sites whose directories were within /home/acme/domains/example.com/public_html, which it was kept to, "+
		"bring their files to folders of their own, which it doesn't reach: sites/blog/files for blog.example.com and sites/shop/files for shop.example.com") {
		t.Errorf("no warning of the subdomains' files the designer doesn't reach: %+v", inv.Warnings)
	}

	// With one site among them, it is kept to that site's folder.
	solo := map[string]string{
		"backup/user.conf":                            "username=solo\ndomain=solo.example\nusertype=user\npackage=bronze\n",
		"backup/solo.example/domain.conf":             "domain=solo.example\nusername=solo\nactive=yes\n",
		"backup/solo.example/ftp.passwd":              "web=passwd=plain&path=/home/solo/domains&type=custom\n",
		"domains/solo.example/public_html/index.html": "<p>Solo</p>\n",
	}
	inv, _ = fromFiles(solo).inventory()
	if len(inv.Accounts) != 1 {
		t.Fatalf("the inventory = %+v", inv)
	}
	if u := find(inv.Accounts[0].Items, "sftp_user:web@solo.example"); u == nil || u.SFTPUser.Home != "sites/solo/files" {
		t.Errorf("the user kept to domains = %+v", u)
	}
	if !warned(inv, "sftp_user:web@solo.example", "kept to sites/solo/files, where solo.example's files go when the site is imported under the name solo, "+
		"as those are what comes over of /home/solo/domains, which it was kept to") {
		t.Errorf("no warning of where the user kept to domains is: %+v", inv.Warnings)
	}

	// Sites among others share no folder that holds theirs alone, which
	// would let the user reach the others' files too.
	shop, blog, other := &site{key: "site:shop.example.com"}, &site{key: "site:blog.example.com"}, &site{key: "site:acme.example"}
	folders := map[string]string{shop.key: "sites/shop/files", blog.key: "sites/blog/files", other.key: "sites/acme/files"}
	for _, c := range []struct {
		sites []*site
		want  string
	}{
		{[]*site{shop}, "sites/shop/files"},
		{[]*site{shop, blog, other}, "sites"},
		{[]*site{shop, blog}, ""},
	} {
		if got, ok := holding(c.sites, folders); got != c.want || ok != (c.want != "") {
			t.Errorf("the folder holding %d sites = %q, %v", len(c.sites), got, ok)
		}
	}
}
