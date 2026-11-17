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
// its sites with their aliases, document roots, PHP versions and the
// certificate still valid, its databases with their engines read from
// their dumps and their users, its mail with aliases, the catch-all and
// the automatic reply, its zone without what archives don't carry, its
// cron jobs but the suspended and the panel's own, and its FTP user as an
// SFTP user; the plan warns of everything that doesn't come over as it
// was.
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
	if site == nil || !slices.Equal(site.Aliases, []string{"www.example.com"}) || site.Root != "" || site.Runtime != "php" ||
		site.RuntimeVersion != "8.2" || !site.Htaccess || site.Certificate != "certificate:example.com" {
		t.Errorf("example.com = %+v", site)
	}
	blog := items["site:blog.example.net"].Site
	if blog == nil || blog.Root != "public" || blog.RuntimeVersion != "7.4" || blog.Certificate != "" {
		t.Errorf("blog.example.net = %+v", blog)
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
	for _, w := range []struct{ item, text string }{
		{"dns_zone:example.com", "HINFO"},
		{"site:blog.example.net", "expired"},
		{"site:example.com", "Apache"},
		{"site:example.com", "nginx.conf_redirects"},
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
