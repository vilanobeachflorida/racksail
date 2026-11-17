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
		!slices.Equal(s.Aliases, []string{"www.example.com", "example.net", "www.example.net", "example.org"}) ||
		!slices.Equal(s.Databases, []string{"database:acme_wp"}) || s.Certificate != "certificate:example.com" {
		t.Errorf("example.com = %+v", s)
	}
	if d, _ := main.DataNamed("files"); d.SizeBytes != int64(len(fixtures.IndexPHP)+len(fixtures.PrivateFile))+wpConfigAndHtaccess(t) {
		t.Errorf("example.com's files take %d bytes", d.SizeBytes)
	}
	if !warned(inv, "site:example.com", "example.org redirected to example.com") {
		t.Errorf("no warning of the redirecting pointer: %+v", inv.Warnings)
	}
	if !warned(inv, "site:example.com", "sets upload_max_filesize 64M for PHP") {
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
	jobs := map[string]string{"cron_job:acme-1": "site:example.com", "cron_job:acme-2": "site:shop.example.com", "cron_job:acme-3": ""}
	for key, site := range jobs {
		if j := find(items, key); j == nil || j.CronJob.Site != site {
			t.Errorf("%s = %+v", key, j)
		}
	}
	if !warned(inv, "cron_job:acme-3", "/home/acme/") || !warned(inv, "", "sets MAILTO") {
		t.Errorf("no warnings of the crontab: %+v", inv.Warnings)
	}
	if u := find(items, "sftp_user:designer@example.com"); u == nil || u.SFTPUser.Home != "domains/example.com/public_html" {
		t.Errorf("the designer = %+v", u)
	}
	if find(items, "sftp_user:acme@example.com") != nil || find(items, "sftp_user:stray@example.com") != nil {
		t.Error("the account's own FTP login, or a user kept outside its files, came over")
	}
	if !warned(inv, "", "stray@example.com is kept to /var/www/elsewhere") {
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
	if h := got["sftp_user:designer@example.com passwordHash"]; h != "{MD5-CRYPT}$1$saltsalt$0123456789abcdefghijkl" {
		t.Errorf("the designer's hash = %q", h)
	}
	if k := got["certificate:example.com key"]; !strings.Contains(k, "PRIVATE KEY") {
		t.Errorf("the certificate's key = %q", k)
	}
	for _, missing := range []string{"mailbox:legacy@example.com passwordHash", "database_user:acme_shop passwordHash", "mailbox:acme@example.com passwordHash"} {
		if _, ok := got[missing]; ok {
			t.Errorf("%s came over", missing)
		}
	}
}

// A reseller's backup comes to the reseller's own account on its package,
// saying that what it sold comes over otherwise.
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
