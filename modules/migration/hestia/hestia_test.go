package hestia

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/migration/htaccess"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote/remotetest"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	fixture "github.com/vilanobeachflorida/racksail/test/fixtures/migration/hestia"
)

const migID = store.ID("mig_01h455vb4pex5vsknk084sn02q")

// memArchive is a backup held in memory, read as the agent reads one:
// files larger than a read's limit fail it, and those it lacks are left
// out.
type memArchive map[string][]byte

func (m memArchive) List(context.Context) ([]remote.ArchiveEntry, bool, error) {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []remote.ArchiveEntry
	for _, n := range names {
		if strings.HasSuffix(n, "/") {
			out = append(out, remote.ArchiveEntry{Name: strings.TrimSuffix(n, "/"), Type: remote.EntryDir})
			continue
		}
		out = append(out, remote.ArchiveEntry{Name: n, Type: remote.EntryFile, Size: int64(len(m[n]))})
	}
	return out, false, nil
}

func (m memArchive) ReadFiles(_ context.Context, limit int64, names ...string) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, n := range names {
		data, ok := m[n]
		if !ok {
			continue
		}
		if int64(len(data)) > limit {
			return nil, fmt.Errorf("%s in the archive is larger than %d bytes", n, limit)
		}
		out[n] = data
	}
	return out, nil
}

func importer(files map[string][]byte, name string) *Importer {
	env := source.Env{Migration: migID, Reach: source.ReachUpload, Settings: source.Settings{Upload: &source.UploadSettings{Name: name}}}
	return &Importer{env: env, arc: memArchive(files)}
}

func byKey(t *testing.T, inv *hooks.ImportInventory) map[string]capabilities.ArchiveItem {
	t.Helper()
	out := map[string]capabilities.ArchiveItem{}
	for _, it := range inv.Items {
		out[it.Key] = it
	}
	for _, a := range inv.Accounts {
		for _, it := range a.Items {
			out[it.Key] = it
		}
	}
	return out
}

func warned(inv *hooks.ImportInventory, item, text string) bool {
	return slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
		return (item == "*" || w.Item == item) && strings.Contains(w.Message, text)
	})
}

// A HestiaCP backup comes over whole: the user with its package as a plan,
// its sites with their aliases, a wildcard among them, document roots, PHP
// versions and the certificate still valid, the one whose .htaccess file
// says what only Apache does on the Apache-compatible stack, its databases
// with their engines read from their dumps and their users, its mail with
// aliases, the catch-all and the automatic reply, its zone without what
// archives don't carry, its cron jobs but the suspended and the panel's
// own, and its FTP user as an SFTP user with its password; the plan warns
// of everything that doesn't come over as it was.
func TestScanHestiaBackup(t *testing.T) {
	ctx := context.Background()
	im := importer(fixture.Files(false), fixture.Name)
	inv, err := im.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := inv.Validate(); err != nil {
		t.Fatalf("the inventory isn't valid: %v", err)
	}
	if inv.Source.Product != "hestiacp" || len(inv.Accounts) != 1 {
		t.Fatalf("source %+v, %d accounts", inv.Source, len(inv.Accounts))
	}
	acct := inv.Accounts[0].Account
	if acct.Slug != "acme" || acct.Name != "Acme Inc" || acct.Email != "owner@acme.example" || acct.Plan != "plan:business" {
		t.Errorf("the account = %+v", acct)
	}
	items := byKey(t, inv)
	plan := items["plan:business"].Plan
	want := map[string]int64{"web.sites": 10, "mail.domains": 5, "mail.mailboxes": 100, "databases.databases": 10, "databases.users": 10,
		"hosting.disk": 10240 << 20, "hosting.bandwidth": 102400 << 20}
	if plan == nil || fmt.Sprint(plan.Limits) != fmt.Sprint(want) || !slices.Equal(plan.Features, []string{"hosting.shell"}) {
		t.Errorf("the plan = %+v", plan)
	}

	site := items["site:example.com"].Site
	if site == nil || !slices.Equal(site.Aliases, []string{"www.example.com", "*.example.com"}) || site.Root != "" || site.Runtime != "php" ||
		site.RuntimeVersion != "8.2" || !site.Htaccess || site.Certificate != "certificate:example.com" {
		t.Errorf("example.com = %+v", site)
	}
	// Apache served the blog too, but its files have no .htaccess file, so
	// it runs on the native stack.
	blog := items["site:blog.example.net"].Site
	if blog == nil || blog.Root != "public" || blog.RuntimeVersion != "7.4" || blog.Certificate != "" || blog.Htaccess {
		t.Errorf("blog.example.net = %+v", blog)
	}
	reports := im.Htaccess()
	if rep := reports["site:example.com"]; !rep.Apache || len(rep.Lines) != 2 || rep.Lines[1].Outcome != htaccess.Apache || rep.Lines[1].File != ".htaccess" {
		t.Errorf("example.com's .htaccess files came to %+v", rep)
	}
	if _, ok := reports["site:blog.example.net"]; ok || len(reports) != 1 {
		t.Errorf("the reports = %+v", reports)
	}
	if c := items["certificate:example.com"].Certificate; c == nil || !slices.Equal(c.Hosts, []string{"example.com", "www.example.com"}) {
		t.Errorf("the certificate = %+v", c)
	}
	shop := items["database:acme_shop"]
	if d := shop.Database; d == nil || d.Engine != "mariadb" || d.Version != "10.11" || d.Charset != "utf8mb4" || len(shop.Data) != 1 || shop.Data[0].Engine != "mariadb 10.11" {
		t.Errorf("acme_shop = %+v %+v", shop.Database, shop.Data)
	}
	if d := items["database:acme_blog"].Database; d == nil || d.Engine != "postgresql" || d.Version != "15" || d.Charset != "" {
		t.Errorf("acme_blog = %+v", d)
	}
	if u := items["database_user:acme_shop"].DatabaseUser; u == nil || len(u.Grants) != 1 || u.Grants[0].Database != "database:acme_shop" || u.Engine != "mariadb" {
		t.Errorf("acme_shop's user = %+v", u)
	}
	if u := items["database_user:acme_blog"].DatabaseUser; u == nil || u.Engine != "postgresql" {
		t.Errorf("acme_blog's user = %+v", u)
	}
	if d := items["mail_domain:example.com"].MailDomain; d == nil || d.CatchAll != "info@example.com" {
		t.Errorf("the mail domain = %+v", d)
	}
	if m := items["mailbox:sales@example.com"]; m.Mailbox == nil || m.Mailbox.QuotaBytes != 1024<<20 || len(m.Data) != 1 {
		t.Errorf("sales = %+v", m)
	}
	for _, a := range []string{"hello@example.com", "contact@example.com"} {
		if al := items["mail_alias:"+a].MailAlias; al == nil || !slices.Equal(al.Destinations, []string{"info@example.com"}) {
			t.Errorf("%s = %+v", a, al)
		}
	}
	if ar := items["autoresponder:info@example.com"].Autoresponder; ar == nil || ar.Body != "Thanks for writing to Acme.\nWe answer within a day." {
		t.Errorf("the automatic reply = %+v", ar)
	}
	zone := items["dns_zone:example.com"].DNSZone
	if zone == nil {
		t.Fatal("the zone didn't come over")
	}
	var records []string
	for _, r := range zone.Records {
		records = append(records, fmt.Sprintf("%s %s %s", r.Name, r.Type, r.Value))
	}
	for _, r := range []string{"example.com A 192.0.2.10", "www.example.com A 192.0.2.10", "example.com MX 10 mail.example.com",
		"example.com TXT v=spf1 a mx ip4:192.0.2.10 -all", "_dmarc.example.com TXT v=DMARC1; p=quarantine; rua=mailto:dmarc@example.com",
		`example.com CAA 0 issue "letsencrypt.org"`, "_sip._tcp.example.com SRV 10 5 5060 sip.example.com", "shop.example.com CNAME example.com"} {
		if !slices.Contains(records, r) {
			t.Errorf("the zone lacks %q: %q", r, records)
		}
	}
	for _, r := range records {
		if strings.Contains(r, " NS ") || strings.HasPrefix(r, "old.") || strings.Contains(r, "HINFO") {
			t.Errorf("the zone has %q", r)
		}
	}
	if j := items["cron_job:acme-1"].CronJob; j == nil || j.Schedule != "*/15 * * * *" || j.Site != "site:example.com" {
		t.Errorf("job 1 = %+v", j)
	}
	if j := items["cron_job:acme-2"].CronJob; j == nil || j.Command != "wget -q -O /dev/null 'https://blog.example.net/wp-cron.php'" || j.Site != "site:blog.example.net" {
		t.Errorf("job 2 = %+v", j)
	}
	for _, k := range []string{"cron_job:acme-3", "cron_job:acme-4", "certificate:blog.example.net", "mail_alias:info@example.com"} {
		if _, ok := items[k]; ok {
			t.Errorf("%s came over", k)
		}
	}
	if u := items["sftp_user:acme_deploy"].SFTPUser; u == nil || u.Home != "sites/example/assets" {
		t.Errorf("the FTP user = %+v", u)
	}
	if warned(inv, "site:blog.example.net", "Apache") {
		t.Error("the blog is said to need Apache")
	}
	for _, w := range []struct{ item, text string }{
		{"dns_zone:example.com", "HINFO"},
		{"site:blog.example.net", "expired"},
		{"site:example.com", `line 2 of .htaccess, "RewriteRule ^old$ /new [R=301,L]", is something only Apache does`},
		{"site:example.com", "nginx.conf_redirects"},
		{"sftp_user:acme_deploy", "with the same password"},
		{"mail_domain:example.com", "DKIM"},
		{"mailbox:sales@example.com", "boss@example.net"},
		{"sftp_user:acme_deploy", "SFTP"},
		{"", "suspended"},
		{"", "panel's own"},
		{"", "user_dir (.composer.tar.zst, .ssh.tar.zst)"},
		{"", "private, cgi-bin"},
		{"cron_job:acme-1", "/home/acme/"},
	} {
		if !warned(inv, w.item, w.text) {
			t.Errorf("no warning of %q on %q: %+v", w.text, w.item, inv.Warnings)
		}
	}

	picked := inv.Accounts[0].Items
	transfers, err := im.Transfers(ctx, picked)
	if err != nil {
		t.Fatal(err)
	}
	if err := hooks.ValidateTransfers(transfers); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, tr := range transfers {
		if tr.Method != hooks.TransferArchive {
			t.Errorf("%+v isn't an archive transfer", tr)
		}
		k := tr.ID
		if k == "" {
			k = tr.Item + "/" + tr.Data
		}
		got[k] = tr.Archive + ":" + tr.Path + ":" + strings.Join(tr.Exclude, ",")
	}
	for k, v := range map[string]string{
		"web-example-com":                ":web/example.com/domain_data.tar.zst:",
		"web-blog-example-net":           ":web/blog.example.net/domain_data.tar.zst:",
		"mail-example-com":               ":mail/example.com/accounts.tar.zst:",
		"site:example.com/files":         "web-example-com:public_html:",
		"site:blog.example.net/files":    "web-blog-example-net:public_html:",
		"mailbox:info@example.com/mail":  "mail-example-com:info:",
		"mailbox:sales@example.com/mail": "mail-example-com:sales:",
		"database:acme_shop/dump":        ":db/acme_shop/acme_shop.mysql.sql.zst:",
		"database:acme_blog/dump":        ":db/acme_blog/acme_blog.pgsql.sql.zst:",
		"certificate:example.com/pem":    ":web/example.com/hestia/example.com.pem:",
	} {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if len(got) != 10 {
		t.Errorf("transfers = %+v", got)
	}

	secrets, err := im.Secrets(ctx, picked)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]string{}
	for _, s := range secrets {
		have[s.Item+"/"+s.Name] = s.Value
	}
	for k, prefix := range map[string]string{
		"mailbox:info@example.com/passwordHash":  "{SHA512-CRYPT}$6$",
		"mailbox:sales@example.com/passwordHash": "{MD5}$1$",
		"database_user:acme_shop/passwordHash":   "*6BB4837EB74329105EE4568DDA7DC67ED2CA2AD9",
		"database_user:acme_blog/passwordHash":   "md5c4ca4238a0b923820dcc509a6f75849b",
		"sftp_user:acme_deploy/passwordHash":     "{SHA512-CRYPT}$6$saltsalt$",
		"certificate:example.com/key":            "-----BEGIN EC PRIVATE KEY-----",
	} {
		if !strings.HasPrefix(have[k], prefix) {
			t.Errorf("%s = %q", k, have[k])
		}
	}
	if len(have) != 6 {
		t.Errorf("secrets = %v", have)
	}
}

// A VestaCP backup, laid out as its older releases write one, comes over
// as a HestiaCP one does: nginx alone needs no Apache, the PHP version is
// read from its PHP-FPM socket, and a MySQL dump says it is MySQL's.
func TestScanVestaBackup(t *testing.T) {
	ctx := context.Background()
	im := importer(fixture.Files(true), "")
	inv, err := im.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := inv.Validate(); err != nil {
		t.Fatalf("the inventory isn't valid: %v", err)
	}
	if inv.Source.Product != "vestacp" || inv.Accounts[0].Account.Slug != "acme" || inv.Accounts[0].Account.Name != "Acme Inc" {
		t.Fatalf("source %+v, account %+v", inv.Source, inv.Accounts[0].Account)
	}
	items := byKey(t, inv)
	if p := items["plan:default"].Plan; p == nil || p.Limits["web.sites"] != 100 || p.Limits["hosting.disk"] != 0 || len(p.Features) != 0 {
		t.Errorf("the plan = %+v", p)
	}
	if s := items["site:example.com"].Site; s == nil || s.Htaccess || s.Runtime != "php" || s.RuntimeVersion != "7.4" || s.Certificate != "" {
		t.Errorf("the site = %+v", s)
	}
	if d := items["database:acme_wp"].Database; d == nil || d.Engine != "mysql" || d.Version != "5.7" || d.Charset != "utf8" {
		t.Errorf("the database = %+v", d)
	}
	if z := items["dns_zone:example.com"].DNSZone; z == nil || len(z.Records) != 3 || z.TTL != 14400 {
		t.Errorf("the zone = %+v", z)
	}
	if j := items["cron_job:acme-1"].CronJob; j == nil || j.Site != "site:example.com" {
		t.Errorf("the job = %+v", j)
	}
	if warned(inv, "site:example.com", "Apache") {
		t.Error("a site nginx served alone is said to need Apache")
	}
	transfers, err := im.Transfers(ctx, inv.Accounts[0].Items)
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]string{}
	for _, tr := range transfers {
		paths[tr.ID+tr.Item] = tr.Path
	}
	if paths["web-example-com"] != "web/example.com/domain_data.tar.gz" || paths["mail-example-com"] != "mail/example.com/accounts.tar.gz" ||
		paths["database:acme_wp"] != "db/acme_wp/acme_wp.mysql.sql.gz" || paths["site:example.com"] != "public_html" {
		t.Errorf("transfers = %+v", paths)
	}
}

// The backup's own files are read by the agent as it reads any archive:
// their ./ comes off, and the nested archives are only listed.
func TestScanThroughTheAgent(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	files := env.Machine.Backend().Files
	p := remote.StagingDir(migID) + "/.upload/backup.tar"
	for _, dir := range []string{remote.StagingRoot, remote.StagingDir(migID), path.Dir(p)} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
			t.Fatal(err)
		}
	}
	if err := files.WriteFile(ctx, p, fixture.Backup(false), 0o600, system.Owner{User: remote.User}); err != nil {
		t.Fatal(err)
	}
	a, err := remote.OpenArchive(ctx, env.Agent, migID, p)
	if err != nil {
		t.Fatal(err)
	}
	src, ok := source.Lookup(Name)
	if !ok || !src.Takes(source.ReachUpload) || !src.Takes(source.ReachDownload) {
		t.Fatalf("the source = %+v", src)
	}
	opened, err := src.Open(ctx, source.Env{Migration: migID, Archive: a, Reach: source.ReachUpload})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := opened.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if items := byKey(t, inv); items["site:example.com"].Site == nil || items["database:acme_shop"].Database.Version != "10.11" {
		t.Fatalf("the inventory = %+v", inv)
	}
	if _, err := src.Open(ctx, source.Env{Migration: migID}); err == nil {
		t.Error("a source without an archive opened")
	}
}

// An archive that isn't a backup of a user is refused, saying why; the
// user of a backup without pam/passwd is the one its file is named after.
func TestNotABackup(t *testing.T) {
	ctx := context.Background()
	_, err := importer(map[string][]byte{"home/acme/public_html/index.html": []byte("hi")}, "site.tar").Scan(ctx)
	if i18n.CodeOf(err) != ErrNotHestia.Code || !strings.Contains(err.Error(), "site.tar") {
		t.Fatalf("a site's archive: %v", err)
	}
	files := fixture.Files(false)
	delete(files, "pam/passwd")
	inv, err := importer(files, "jo.2026-01-02_03-04-05.tar").Scan(ctx)
	if err != nil || inv.Accounts[0].Account.Slug != "jo" {
		t.Fatalf("named after jo: %v", err)
	}
	// Without its name either, the user is told by its databases' and FTP
	// users' names, which the panels make from it.
	if inv, err := importer(files, "backup.tar").Scan(ctx); err != nil || inv.Accounts[0].Account.Slug != "acme" {
		t.Fatalf("told by its databases: %v", err)
	}
	delete(files, "hestia/user.conf")
	files["hestia/user.conf"] = []byte("# nothing\n")
	if _, err := importer(files, "backup.tar").Scan(ctx); i18n.CodeOf(err) != ErrNotHestia.Code {
		t.Fatalf("an empty user.conf: %v", err)
	}
}

// A backup whose settings files are too large to read, whose documents
// roots lead elsewhere and whose records can't all be read still comes
// over, with what couldn't left out and said.
func TestOddBackups(t *testing.T) {
	ctx := context.Background()
	files := fixture.Files(false)
	files["web/example.com/hestia/web.conf"] = []byte(strings.Replace(string(files["web/example.com/hestia/web.conf"]), "CUSTOM_DOCROOT=''",
		"CUSTOM_DOCROOT='/home/acme/web/blog.example.net/public_html/shop'", 1))
	files["dns/example.com/hestia/example.com.conf"] = append(files["dns/example.com/hestia/example.com.conf"],
		[]byte("ID='14' RECORD='bad' TYPE='A' PRIORITY='' VALUE='not-an-address' SUSPENDED='no'\nID='15' RECORD='bad name' TYPE='A' VALUE='192.0.2.1' SUSPENDED='no'\n")...)
	files["db/acme_shop/hestia/db.conf"] = []byte("DB='acme_shop' DBUSER='acme_shop' MD5='$A$005$caching' TYPE='mysql' CHARSET='UTF8MB4'\n")
	files["mail/example.com/hestia/huge.conf"] = make([]byte, maxConf+1)
	files["mail/example.com/hestia/mail.conf"] = make([]byte, maxConf+1)
	im := importer(files, fixture.Name)
	inv, err := im.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := inv.Validate(); err != nil {
		t.Fatal(err)
	}
	items := byKey(t, inv)
	if s := items["site:example.com"].Site; s == nil || s.Root != "" {
		t.Fatalf("example.com = %+v", s)
	}
	transfers, err := im.Transfers(ctx, inv.Accounts[0].Items)
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range transfers {
		switch tr.Item {
		case "site:example.com":
			if tr.Archive != "web-blog-example-net" || tr.Path != "public_html/shop" {
				t.Errorf("example.com's files from %+v", tr)
			}
		case "site:blog.example.net":
			if !slices.Equal(tr.Exclude, []string{"/shop/"}) {
				t.Errorf("blog.example.net's files keep out %q", tr.Exclude)
			}
		}
	}
	for _, w := range []string{"bad", "mail.conf in the backup is larger than 4 MiB", "acme_shop's password hash"} {
		if !warned(inv, "*", w) {
			t.Errorf("no warning of %q: %+v", w, inv.Warnings)
		}
	}
	if z := items["dns_zone:example.com"].DNSZone; z == nil || len(z.Records) < 8 {
		t.Errorf("the zone = %+v", z)
	}
}

// Two domains whose names differ only where an archive's name can't, such
// as my-site.com and my.site.com, each get their files out of their own
// archive.
func TestArchivesOfLikeNames(t *testing.T) {
	ctx := context.Background()
	files := fixture.Files(false)
	for _, d := range []string{"my-site.com", "my.site.com"} {
		files["web/"+d+"/hestia/web.conf"] = []byte("DOMAIN='" + d + "' ALIAS='' BACKEND='PHP-8_3' SSL='no'\n")
		files["web/"+d+"/conf/nginx.conf"] = []byte("server {\n    root /home/acme/web/" + d + "/public_html;\n}\n")
		files["web/"+d+"/domain_data.tar.zst"] = fixture.Compress(fixture.Pack(map[string][]byte{"public_html/index.html": []byte(d)}), false)
	}
	im := importer(files, fixture.Name)
	inv, err := im.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	transfers, err := im.Transfers(ctx, inv.Accounts[0].Items)
	if err != nil {
		t.Fatal(err)
	}
	if err := hooks.ValidateTransfers(transfers); err != nil {
		t.Fatal(err)
	}
	members := map[string]string{}
	for _, tr := range transfers {
		if tr.ID != "" {
			members[tr.ID] = tr.Path
		}
	}
	for _, d := range []string{"my-site.com", "my.site.com"} {
		i := slices.IndexFunc(transfers, func(tr hooks.ImportTransfer) bool { return tr.Item == "site:"+d })
		if i < 0 || members[transfers[i].Archive] != "web/"+d+"/domain_data.tar.zst" {
			t.Errorf("%s's files don't come out of its own archive: %+v", d, transfers)
		}
	}
}

// transfersOf are the transfers of the items with the keys given, by the
// item and data each copies, or by the archive one keeps.
func transfersOf(t *testing.T, im *Importer, inv *hooks.ImportInventory, keys ...string) map[string]hooks.ImportTransfer {
	t.Helper()
	var picked []capabilities.ArchiveItem
	for _, it := range inv.Accounts[0].Items {
		if slices.Contains(keys, it.Key) {
			picked = append(picked, it)
		}
	}
	transfers, err := im.Transfers(context.Background(), picked)
	if err != nil {
		t.Fatal(err)
	}
	if err := hooks.ValidateTransfers(transfers); err != nil {
		t.Fatal(err)
	}
	out := map[string]hooks.ImportTransfer{}
	for _, tr := range transfers {
		k := tr.ID
		if k == "" {
			k = tr.Item + "/" + tr.Data
		}
		out[k] = tr
	}
	return out
}

// A site whose document root is in another site's files comes over with
// that folder, which the other site's copy leaves out while both come
// over, and keeps when the site isn't chosen, so the folder comes over
// with one of them either way; the plan says so on both.
func TestTransfersOfChosenSites(t *testing.T) {
	ctx := context.Background()
	files := fixture.Files(false)
	files["web/example.com/hestia/web.conf"] = []byte(strings.Replace(string(files["web/example.com/hestia/web.conf"]), "CUSTOM_DOCROOT=''",
		"CUSTOM_DOCROOT='/home/acme/web/blog.example.net/public_html/shop[1]'", 1))
	im := importer(files, fixture.Name)
	inv, err := im.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []struct{ item, text string }{
		{"site:blog.example.net", "blog.example.net's files hold public_html/shop[1], which example.com served"},
		{"site:example.com", "in blog.example.net's files, so its files come out of the backup's archive of those"},
	} {
		if !warned(inv, w.item, w.text) {
			t.Errorf("no warning of %q on %s: %+v", w.text, w.item, inv.Warnings)
		}
	}
	both := transfersOf(t, im, inv, "site:example.com", "site:blog.example.net")
	if tr := both["site:blog.example.net/files"]; !slices.Equal(tr.Exclude, []string{`/shop\[1]/`}) || tr.Path != "public_html" {
		t.Errorf("the blog's copy with example.com's = %+v", tr)
	}
	if tr := both["site:example.com/files"]; tr.Archive != "web-blog-example-net" || tr.Path != "public_html/shop[1]" || len(tr.Exclude) != 0 {
		t.Errorf("example.com's copy = %+v", tr)
	}
	alone := transfersOf(t, im, inv, "site:blog.example.net")
	if tr := alone["site:blog.example.net/files"]; tr.Path != "public_html" || len(tr.Exclude) != 0 {
		t.Errorf("the blog's copy alone = %+v", tr)
	}
	if len(alone) != 2 {
		t.Errorf("the blog alone takes %+v", alone)
	}
}

// FTP users keep their passwords when the panel kept a hash the system's
// logins read, yescrypt among them, as chpasswd writes them on Debian 11
// and later; one whose hash can't be read comes over without a password,
// and the plan says so.
func TestFTPPasswordHashes(t *testing.T) {
	ctx := context.Background()
	const yescrypt = "$y$j9T$F5Jx5fExrKuPp53xLKQ..1$X3DX6M94c7o.9agCG9G317fhZg9SqC.5i5rd.RhAtQ7"
	files := fixture.Files(false)
	conf := string(files["web/example.com/hestia/web.conf"])
	conf = strings.Replace(conf, "FTP_USER='acme_deploy'", "FTP_USER='acme_deploy:acme_new:acme_old:acme_bare'", 1)
	conf = strings.Replace(conf, "FTP_MD5='$6$saltsalt$Jb0K7Sz9Bt0jsYhUgVFwUY1E0'", "FTP_MD5='$6$saltsalt$Jb0K7Sz9Bt0jsYhUgVFwUY1E0:"+yescrypt+":abJnggxhB/yWI'", 1)
	conf = strings.Replace(conf, "FTP_PATH='public_html/assets'", "FTP_PATH='public_html/assets::public_html/shop'", 1)
	files["web/example.com/hestia/web.conf"] = []byte(conf)
	im := importer(files, fixture.Name)
	inv, err := im.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	items := byKey(t, inv)
	for login, home := range map[string]string{"acme_deploy": "sites/example/assets", "acme_new": "sites/example", "acme_old": "sites/example/shop", "acme_bare": "sites/example"} {
		if u := items["sftp_user:"+login].SFTPUser; u == nil || u.Home != home {
			t.Errorf("%s = %+v", login, u)
		}
	}
	for login, same := range map[string]bool{"acme_deploy": true, "acme_new": true, "acme_old": false, "acme_bare": false} {
		if warned(inv, "sftp_user:"+login, "with the same password") != same || warned(inv, "sftp_user:"+login, "without a password") == same {
			t.Errorf("%s's warnings: %+v", login, inv.Warnings)
		}
	}
	secrets, err := im.Secrets(ctx, inv.Accounts[0].Items)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]string{}
	for _, s := range secrets {
		have[s.Item] = s.Value
	}
	if v := have["sftp_user:acme_new"]; v != "{CRYPT}"+yescrypt || !system.ValidCryptHash(strings.TrimPrefix(v, "{CRYPT}")) {
		t.Errorf("acme_new's hash = %q", v)
	}
	if !strings.HasPrefix(have["sftp_user:acme_deploy"], "{SHA512-CRYPT}$6$") {
		t.Errorf("acme_deploy's hash = %q", have["sftp_user:acme_deploy"])
	}
	for _, login := range []string{"acme_old", "acme_bare"} {
		if v, ok := have["sftp_user:"+login]; ok {
			t.Errorf("%s has the hash %q", login, v)
		}
	}
}

// What the backup's exclusions kept out of it doesn't come over, and the
// plan says what: whole domains and databases the backup doesn't have,
// paths of a site's files, and mailboxes' mail, which a copy would find
// missing from the archive, so those mailboxes come over without it.
func TestBackupExclusions(t *testing.T) {
	ctx := context.Background()
	files := fixture.Files(false)
	files["hestia/backup-excludes.conf"] = []byte("WEB='example.com:public_html/cache:private/tmp:example.com,old.example.org'\n" +
		"MAIL='example.com:sales,gone.example.org'\nDB='acme_old,acme_shop'\nUSER='.cache'\n")
	im := importer(files, fixture.Name)
	inv, err := im.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	items := byKey(t, inv)
	if m := items["mailbox:sales@example.com"]; m.Mailbox == nil || len(m.Data) != 0 {
		t.Errorf("sales = %+v", m)
	}
	if m := items["mailbox:info@example.com"]; len(m.Data) != 1 {
		t.Errorf("info = %+v", m)
	}
	for _, w := range []struct{ item, text string }{
		{"mailbox:sales@example.com", "The backup's exclusions kept sales@example.com's mail out of it"},
		{"site:example.com", "kept public_html/cache of example.com's files out of it"},
		{"", "kept the web domain old.example.org out of it"},
		{"", "kept the mail domain gone.example.org out of it"},
		{"", "kept the database acme_old out of it"},
	} {
		if !warned(inv, w.item, w.text) {
			t.Errorf("no warning of %q on %q: %+v", w.text, w.item, inv.Warnings)
		}
	}
	// What is outside the site's folder stays behind anyway, and what the
	// backup has all the same wasn't kept out.
	for _, text := range []string{"private/tmp", "acme_shop out of it", "web domain example.com"} {
		if warned(inv, "*", text) {
			t.Errorf("a warning of %q: %+v", text, inv.Warnings)
		}
	}
	transfers := transfersOf(t, im, inv, "mailbox:sales@example.com", "mailbox:info@example.com")
	if _, ok := transfers["mailbox:sales@example.com/mail"]; ok {
		t.Errorf("sales's mail is copied: %+v", transfers)
	}
	if tr := transfers["mailbox:info@example.com/mail"]; tr.Path != "info" {
		t.Errorf("info's mail = %+v", tr)
	}

	// The whole of a kind, and every account of a mail domain.
	files["hestia/backup-excludes.conf"] = []byte("WEB='*'\nMAIL='example.com:*'\nDB='*'\n")
	inv, err = importer(files, fixture.Name).Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"kept all of acme's web domains out of it", "kept all of acme's databases out of it"} {
		if !warned(inv, "", text) {
			t.Errorf("no warning of %q: %+v", text, inv.Warnings)
		}
	}
	for _, box := range []string{"info", "sales"} {
		if it := byKey(t, inv)["mailbox:"+box+"@example.com"]; len(it.Data) != 0 || !warned(inv, it.Key, "exclusions kept") {
			t.Errorf("%s = %+v", box, it)
		}
	}
}

// A mail domain whose mailboxes have no archive in the backup still comes
// over, its mailboxes without their mail, and the plan says so.
func TestMailWithoutArchive(t *testing.T) {
	ctx := context.Background()
	files := fixture.Files(false)
	delete(files, "mail/example.com/accounts.tar.zst")
	im := importer(files, fixture.Name)
	inv, err := im.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, box := range []string{"info@example.com", "sales@example.com"} {
		it := byKey(t, inv)["mailbox:"+box]
		if it.Mailbox == nil || len(it.Data) != 0 || !warned(inv, it.Key, "The backup has no archive of example.com's mailboxes, so "+box+" comes over without its mail") {
			t.Errorf("%s = %+v: %+v", box, it, inv.Warnings)
		}
	}
	if transfers := transfersOf(t, im, inv, "mailbox:info@example.com"); len(transfers) != 0 {
		t.Errorf("transfers = %+v", transfers)
	}
}

// recording is a backup that records the files each read of it reads.
type recording struct {
	memArchive
	reads [][]string
}

func (r *recording) ReadFiles(ctx context.Context, limit int64, names ...string) (map[string][]byte, error) {
	r.reads = append(r.reads, names)
	return r.memArchive.ReadFiles(ctx, limit, names...)
}

// The dumps' first lines are read a few dumps at a time, so a backup of
// many databases never has them all in memory at once.
func TestDumpsReadAFewAtATime(t *testing.T) {
	defer func(n int64) { maxDumps = n }(maxDumps)
	maxDumps = 300 << 10
	ctx := context.Background()
	files := fixture.Files(false)
	pad := "-- " + strings.Repeat("x", 1000) + "\n"
	for i := range 7 {
		name := fmt.Sprintf("acme_db%d", i)
		files["db/"+name+"/hestia/db.conf"] = []byte("DB='" + name + "' DBUSER='" + name + "' MD5='*6BB4837EB74329105EE4568DDA7DC67ED2CA2AD9' TYPE='mysql' CHARSET='utf8mb4'\n")
		files["db/"+name+"/"+name+".mysql.sql"] = []byte(fixture.MariaDBDump + strings.Repeat(pad, 120))
	}
	rec := &recording{memArchive: files}
	im := &Importer{env: importer(nil, fixture.Name).env, arc: rec}
	inv, err := im.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	items := byKey(t, inv)
	for i := range 7 {
		if d := items[fmt.Sprintf("database:acme_db%d", i)].Database; d == nil || d.Engine != "mariadb" || d.Version != "10.11" {
			t.Errorf("acme_db%d = %+v", i, d)
		}
	}
	dumps := 0
	for _, names := range rec.reads {
		var held int64
		for _, n := range names {
			if strings.HasPrefix(n, "db/") {
				held += int64(len(files[n]))
			}
		}
		if held > 0 {
			dumps++
		}
		if held > maxDumps {
			t.Errorf("one read held %d bytes of dumps: %q", held, names)
		}
	}
	if dumps < 4 {
		t.Errorf("the dumps were read in %d reads", dumps)
	}
}

// What a read holds of the backup's settings is bounded in all, so a small
// backup of large settings files that compress to little can't have the
// panel hold more: past it, what matters least is left unread, the plan
// lists it, and the user comes over with what was read.
func TestSettingsBudget(t *testing.T) {
	ctx := context.Background()
	files := fixture.Files(false)
	scan := func() (*hooks.ImportInventory, []string) {
		t.Helper()
		rec := &recording{memArchive: files}
		im := &Importer{env: importer(nil, fixture.Name).env, arc: rec}
		inv, err := im.Scan(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := inv.Validate(); err != nil {
			t.Fatal(err)
		}
		if len(inv.Accounts) != 1 || byKey(t, inv)["site:example.com"].Site == nil {
			t.Fatalf("the inventory = %+v", inv)
		}
		// The settings are read first, in one read.
		return inv, rec.reads[0]
	}
	_, settings := scan()
	// What makes the items, rather than what the sites' servers, the zone
	// file, the certificates and the automatic reply add to them.
	var all, items int64
	for _, n := range settings {
		all += int64(len(files[n]))
		if !slices.ContainsFunc([]string{"nginx.conf", "apache2.conf", ".db", ".crt", ".pem", ".msg"}, func(s string) bool { return strings.HasSuffix(n, s) }) {
			items += int64(len(files[n]))
		}
	}
	defer func(n int64) { maxSettings = n }(maxSettings)

	// The automatic reply is wanted last.
	maxSettings = all - 1
	inv, read := scan()
	const reply = "mail/example.com/hestia/info@example.com.msg"
	if slices.Contains(read, reply) || len(read) != len(settings)-1 {
		t.Errorf("read %v", read)
	}
	if !warned(inv, "", "these weren't read and what they say doesn't come over: "+reply) ||
		!warned(inv, "mailbox:info@example.com", "info@example.com replied to mail automatically, but the text of the reply wasn't read") {
		t.Errorf("no warnings of the reply that wasn't read: %+v", inv.Warnings)
	}
	if _, ok := byKey(t, inv)["autoresponder:info@example.com"]; ok {
		t.Error("the reply came over without its text")
	}

	// With room for what makes the items alone, the rest is listed.
	maxSettings = items
	inv, read = scan()
	var held int64
	for _, n := range read {
		held += int64(len(files[n]))
	}
	if held != items {
		t.Errorf("read %d bytes of %d: %v", held, items, read)
	}
	if !warned(inv, "", "come to more than the "+sizeText(items)+" a scan reads of them, so these weren't read and what they say doesn't come over: "+
		"web/blog.example.net/conf/apache2.conf, web/example.com/conf/nginx.conf, web/example.com/conf/apache2.conf, dns/example.com/conf/example.com.db, "+
		"web/blog.example.net/hestia/blog.example.net.crt, web/example.com/hestia/example.com.crt, web/example.com/hestia/example.com.pem, "+reply) ||
		!warned(inv, "site:example.com", "example.com's certificate wasn't read") {
		t.Errorf("no warnings of what wasn't read: %+v", inv.Warnings)
	}
	if _, ok := byKey(t, inv)["database:acme_shop"]; !ok {
		t.Errorf("the databases didn't come over: %+v", inv)
	}

	// The copy reads certificates' keys within it too, with the settings.
	maxSettings = all
	im := importer(files, fixture.Name)
	inv, err := im.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cert := byKey(t, inv)["certificate:example.com"]
	hasKey := func() bool {
		t.Helper()
		list, err := im.Secrets(ctx, []capabilities.ArchiveItem{cert})
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(list, func(s capabilities.ArchiveSecret) bool { return s.Name == "key" })
	}
	if hasKey() {
		t.Error("the key was read past what a read holds")
	}
	maxSettings = all + int64(len(files["web/example.com/hestia/example.com.key"]))
	if !hasKey() {
		t.Error("the key wasn't read")
	}
}

// Aliases come over as the site's other names, a wildcard among them; one
// that is no name, and those past the most a site has, don't, and the
// plan says so.
func TestAliases(t *testing.T) {
	ctx := context.Background()
	files := fixture.Files(false)
	aliases := []string{"www.example.com", "*.example.com", "Shop.Example.com", "bad alias", "*.", "example.com", "www.example.com"}
	// More names than a site answers on, and more that aren't domain
	// names than the plan names.
	for i := range 700 {
		aliases = append(aliases, fmt.Sprintf("a%d.example.com", i))
	}
	for i := range 15 {
		aliases = append(aliases, fmt.Sprintf("bad %d", i))
	}
	files["web/example.com/hestia/web.conf"] = []byte(strings.Replace(string(files["web/example.com/hestia/web.conf"]), "ALIAS='www.example.com,*.example.com'",
		"ALIAS='"+strings.Join(aliases, ",")+"'", 1))
	inv, err := importer(files, fixture.Name).Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s := byKey(t, inv)["site:example.com"].Site
	if s == nil || len(s.Aliases) != maxAliases || !slices.Equal(s.Aliases[:4], []string{"www.example.com", "*.example.com", "shop.example.com", "a0.example.com"}) {
		t.Fatalf("the site = %+v", s)
	}
	for _, text := range []string{`alias "bad alias" isn't a domain name`, `alias "*." isn't a domain name`, "more than 100 other names, so a97.example.com and those after it don't come over",
		"example.com has 7 more aliases that aren't domain names"} {
		if !warned(inv, "site:example.com", text) {
			t.Errorf("no warning of %q: %+v", text, inv.Warnings)
		}
	}
	// Each is said once, and the warnings after them are kept.
	count := func(text string) int {
		n := 0
		for _, w := range inv.Warnings {
			if strings.Contains(w.Message, text) {
				n++
			}
		}
		return n
	}
	if n, bad := count("other names, so"), count("isn't a domain name"); n != 1 || bad != maxNamed {
		t.Errorf("%d warnings of the names past the site's, %d of those that aren't domain names: %+v", n, bad, inv.Warnings)
	}
	if !warned(inv, "*", "DKIM") {
		t.Errorf("the warnings after the site's were pushed out: %+v", inv.Warnings)
	}
}

// The .htaccess files of a site Apache served are read out of the archive
// of its files when the scan reads it: a front controller's alone keeps it
// on the native stack. A site whose archive is larger than a scan reads
// runs on the native stack too, and the plan says to check its .htaccess
// files; so does one past what a scan reads of all of them.
func TestHtaccessOfSites(t *testing.T) {
	ctx := context.Background()
	files := fixture.Files(false)
	wordpress := "# BEGIN WordPress\n<IfModule mod_rewrite.c>\nRewriteEngine On\nRewriteBase /\nRewriteRule ^index\\.php$ - [L]\n" +
		"RewriteCond %{REQUEST_FILENAME} !-f\nRewriteCond %{REQUEST_FILENAME} !-d\nRewriteRule . /index.php [L]\n</IfModule>\n# END WordPress\n"
	files["web/blog.example.net/domain_data.tar.zst"] = fixture.Compress(fixture.Pack(map[string][]byte{
		"public_html/public/index.php": []byte("<?php\n"),
		"public_html/public/.htaccess": []byte(wordpress),
		"public_html/.htaccess":        []byte("Deny from all\n"),
	}), false)
	im := importer(files, fixture.Name)
	inv, err := im.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s := byKey(t, inv)["site:blog.example.net"].Site; s == nil || s.Htaccess {
		t.Errorf("the blog = %+v", s)
	}
	rep, ok := im.Htaccess()["site:blog.example.net"]
	if !ok || rep.Apache || len(rep.Lines) == 0 || rep.Lines[0].File != ".htaccess" {
		t.Errorf("the blog's .htaccess files came to %+v", rep)
	}

	defer func(one, all int64) { maxSiteArchive, maxSiteArchives = one, all }(maxSiteArchive, maxSiteArchives)
	maxSiteArchive = int64(len(files["web/blog.example.net/domain_data.tar.zst"]))
	im = importer(files, fixture.Name)
	if inv, err = im.Scan(ctx); err != nil {
		t.Fatal(err)
	}
	if s := byKey(t, inv)["site:example.com"].Site; s == nil || s.Htaccess || s.Runtime != "php" {
		t.Errorf("example.com = %+v", s)
	}
	if !warned(inv, "site:example.com", fmt.Sprintf("example.com ran on Apache, but the archive of example.com's files is larger than the %d bytes a scan reads of one, so its .htaccess files weren't read and it runs on the native stack", maxSiteArchive)) {
		t.Errorf("no warning of the unread .htaccess files: %+v", inv.Warnings)
	}
	if _, ok := im.Htaccess()["site:example.com"]; ok {
		t.Error("example.com's .htaccess files are reported")
	}

	// The blog's archive comes first, and takes all a scan reads.
	maxSiteArchive, maxSiteArchives = 32<<20, int64(len(files["web/blog.example.net/domain_data.tar.zst"]))
	if inv, err = importer(files, fixture.Name).Scan(ctx); err != nil {
		t.Fatal(err)
	}
	if !warned(inv, "site:example.com", fmt.Sprintf("the scan had read the %d bytes of the backup's archives of sites' files it reads before it came to example.com's", maxSiteArchives)) ||
		warned(inv, "site:blog.example.net", "weren't read") {
		t.Errorf("no warning of what the scan read: %+v", inv.Warnings)
	}
}
