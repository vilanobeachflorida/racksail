package plesk

import (
	"context"
	"encoding/base64"
	"errors"
	"io/fs"
	"maps"
	"net/netip"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote/remotetest"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

// serve makes the Plesk fixture reachable at addr.
func serve(t *testing.T, addr string) *remotetest.Source {
	t.Helper()
	src, info, err := LoadSim(fixtures.Plesk())
	if err != nil {
		t.Fatal(err)
	}
	a := netip.MustParseAddr(addr)
	t.Cleanup(remote.SimulateSource(a, src))
	key, fp := remote.HostKeyFor(info.HostKeySeed)
	return &remotetest.Source{Addr: a, Sim: src, Info: info, HostKey: key, Fingerprint: fp}
}

func open(t *testing.T, addr string) (*Importer, *remotetest.Source) {
	t.Helper()
	env := remotetest.New(t)
	src := serve(t, addr)
	id := store.NewID("mig")
	settings := source.Settings{SSH: &source.SSHSettings{Host: addr, User: "root", HostKey: src.Fingerprint, Password: string(id) + "/ssh.password"}}
	s, ok := source.Lookup(Name)
	if !ok {
		t.Fatal("the plesk source isn't registered")
	}
	imp, err := s.Open(context.Background(), source.Env{Migration: id, Settings: settings, Session: env.Dial(t, src, id)})
	if err != nil {
		t.Fatal(err)
	}
	return imp.(*Importer), src
}

func find(items []capabilities.ArchiveItem, key string) *capabilities.ArchiveItem {
	for i := range items {
		if items[i].Key == key {
			return &items[i]
		}
	}
	return nil
}

func TestScan(t *testing.T) {
	imp, src := open(t, "192.0.2.30")
	inv, err := imp.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := inv.Validate(); err != nil {
		t.Fatalf("the inventory isn't valid: %v", err)
	}
	if inv.Source.Product != "plesk" || inv.Source.Version != "18.0.61.5" || inv.Source.Hostname != "plesk.example.net" {
		t.Errorf("source = %+v", inv.Source)
	}
	var names []string
	for _, a := range inv.Accounts {
		names = append(names, a.Account.Slug+"|"+a.Account.Name+"|"+a.Account.Email+"|"+a.Account.Plan)
	}
	// example.info has no hosting, so no system user to name its account
	// after: it is named after its customer.
	if want := []string{"examplecom|Jane Doe|jane@example.org|plan:starter", "jdoe|Jane Doe|jane@example.org|",
		"examplenet|example.net|admin@example.net|"}; !slices.Equal(names, want) {
		t.Fatalf("accounts = %v", names)
	}
	plan := find(inv.Items, "plan:starter")
	if plan == nil || plan.Plan.Limits["web.disk"] != 5<<30 || plan.Plan.Limits["web.sites"] != 13 || plan.Plan.Limits["mail.mailboxes"] != 25 ||
		plan.Plan.Limits["databases.databases"] != 5 {
		t.Errorf("plan = %+v", plan)
	}
	com := inv.Accounts[0].Items
	wp := find(com, "site:example.com")
	if wp == nil {
		t.Fatalf("no example.com site in %v", com)
	}
	if s := wp.Site; s.Runtime != "php" || s.RuntimeVersion != "8.2" || !slices.Equal(s.Aliases, []string{"example.test"}) ||
		!slices.Equal(s.Databases, []string{"database:wp_example"}) || s.Certificate != "certificate:example.com" || s.Root != "" {
		t.Errorf("example.com = %+v", s)
	}
	if blog := find(com, "site:blog.example.com"); blog == nil || blog.Site.RuntimeVersion != "8.1" || blog.Site.Certificate != "certificate:blog.example.com" {
		t.Errorf("blog.example.com = %+v", blog)
	}
	if org := find(com, "site:example.org"); org == nil || org.Site.Runtime != "static" {
		t.Errorf("example.org = %+v", org)
	}
	if c := find(com, "certificate:example.com"); c == nil || !slices.Equal(c.Certificate.Hosts, []string{"example.com", "www.example.com"}) ||
		c.Certificate.NotAfter.Year() != 2036 {
		t.Errorf("certificate = %+v", c)
	}
	if find(inv.Accounts[2].Items, "database:remote_db") != nil {
		t.Error("a database on another server came over")
	}
	if d := find(com, "database:wp_example"); d == nil || d.Database.Engine != "mariadb" || d.Database.Version != "10.6" || d.Data[0].SizeBytes != 2097152 {
		t.Errorf("wp_example = %+v", d)
	}
	if d := find(com, "database:analytics"); d == nil || d.Database.Engine != "postgresql" || d.Database.Version != "14" ||
		d.Data[0].Engine != "postgresql 14" || d.Data[0].SizeBytes != 8388608 {
		t.Errorf("the PostgreSQL database = %+v", d)
	}
	if u := find(com, "database_user:wp_user"); u == nil || !slices.Equal(u.DatabaseUser.Hosts, []string{"127.0.0.1", "localhost"}) ||
		len(u.DatabaseUser.Grants) != 1 || u.DatabaseUser.Grants[0].Privileges[0] != "ALL" {
		t.Errorf("wp_user = %+v", u)
	}
	if u := find(com, "database_user:blog_user"); u == nil || u.DatabaseUser.Grants[0].Database != "database:blog_example" {
		t.Errorf("blog_user = %+v", u)
	}
	grants := func(u *capabilities.ArchiveItem) []string {
		var out []string
		for _, g := range u.DatabaseUser.Grants {
			out = append(out, g.Database+"|"+strings.Join(g.Privileges, ","))
		}
		return out
	}
	// A user of every database of the subscription on its server gets
	// each of them that comes over, and none of the other engine's.
	if u := find(com, "database_user:example_all"); u == nil || u.DatabaseUser.Engine != "mariadb" ||
		!slices.Equal(grants(u), []string{"database:blog_example|ALL", "database:wp_example|ALL"}) {
		t.Errorf("the user of every database = %+v", u)
	}
	for _, login := range []string{"pg_user", "pg_reader"} {
		if u := find(com, "database_user:"+login); u == nil || u.DatabaseUser.Engine != "postgresql" || len(u.DatabaseUser.Hosts) != 0 ||
			!slices.Equal(grants(u), []string{"database:analytics|ALL"}) {
			t.Errorf("%s = %+v", login, u)
		}
	}
	if find(com, "database_user:legacy_user") == nil {
		t.Error("the user whose password Plesk doesn't keep didn't come over")
	}
	if d := find(com, "mail_domain:example.com"); d == nil || d.MailDomain.CatchAll != "info@example.com" {
		t.Errorf("mail domain = %+v", d)
	}
	if b := find(com, "mailbox:info@example.com"); b == nil || b.Mailbox.QuotaBytes != 1<<30 || len(b.Data) != 1 {
		t.Errorf("info's mailbox = %+v", b)
	}
	// sales keeps its mail and forwards it: an address is a mailbox or an
	// alias here, so it comes over as its mailbox, and the plan says to
	// set its forwarding again.
	if find(com, "mailbox:sales@example.com") == nil || find(com, "mail_alias:sales@example.com") != nil {
		t.Errorf("sales = %+v", find(com, "mail_alias:sales@example.com"))
	}
	if a := find(com, "mail_alias:contact@example.com"); a == nil || !slices.Equal(a.MailAlias.Destinations, []string{"info@example.com", "jane@example.org"}) {
		t.Errorf("contact's forwarder = %+v", a)
	}
	if find(com, "mailbox:contact@example.com") != nil {
		t.Error("a mail account without a mailbox came over as one")
	}
	if a := find(com, "mail_alias:hello@example.com"); a == nil || !slices.Equal(a.MailAlias.Destinations, []string{"info@example.com"}) {
		t.Errorf("info's alias = %+v", a)
	}
	if r := find(com, "autoresponder:info@example.com"); r == nil || !strings.Contains(r.Autoresponder.Body, "\n") || r.Autoresponder.End.Year() != 2026 {
		t.Errorf("automatic reply = %+v", r)
	}
	z := find(com, "dns_zone:example.com")
	if z == nil {
		t.Fatalf("no zone of example.com in %v", com)
	}
	types := map[string]bool{}
	for _, r := range z.DNSZone.Records {
		types[string(r.Type)] = true
	}
	for _, want := range []string{"A", "AAAA", "CNAME", "MX", "TXT", "SRV", "CAA"} {
		if !types[want] {
			t.Errorf("the zone has no %s record: %+v", want, z.DNSZone.Records)
		}
	}
	if types["NS"] || z.DNSZone.TTL != 86400 {
		t.Errorf("zone = %+v", z.DNSZone)
	}
	if find(com, "dns_zone:example.org") == nil || find(com, "dns_zone:example.test") != nil {
		t.Error("example.org's zone didn't come over, or example.test's, which Plesk is a secondary for, did")
	}
	var crons []string
	for _, it := range com {
		if it.Type == capabilities.ItemCronJob {
			crons = append(crons, it.CronJob.Schedule+"|"+it.CronJob.Site)
		}
	}
	if !slices.Equal(crons, []string{"*/15 * * * *|site:example.com", "0 3 * * *|", "30 4 * * *|"}) {
		t.Errorf("scheduled tasks = %v", crons)
	}
	if u := find(com, "sftp_user:examplecom"); u == nil || u.SFTPUser.Home != "" {
		t.Errorf("the system user = %+v", u)
	}
	if u := find(com, "sftp_user:deploy"); u == nil || u.SFTPUser.Home != "httpdocs" {
		t.Errorf("the FTP user = %+v", u)
	}
	info := inv.Accounts[1].Items
	if b := find(info, "mailbox:news@example.info"); b == nil || len(b.Data) != 1 || b.Data[0].SizeBytes == 0 {
		t.Errorf("the mail-only subscription's mailbox = %+v", b)
	}
	if find(info, "mail_domain:example.info") == nil || find(info, "dns_zone:example.info") == nil {
		t.Errorf("the mail-only subscription = %+v", info)
	}
	if slices.ContainsFunc(info, func(it capabilities.ArchiveItem) bool {
		return it.Type == capabilities.ItemSite || it.Type == capabilities.ItemSFTPUser || it.Type == capabilities.ItemCronJob
	}) {
		t.Errorf("a subscription without hosting has hosting: %+v", info)
	}
	net := inv.Accounts[2].Items
	if s := find(net, "site:example.net"); s == nil || s.Site.Runtime != "static" {
		t.Errorf("example.net = %+v", s)
	}
	if find(net, "site:go.example.net") != nil {
		t.Error("a forwarding domain came over as a site")
	}
	warned := func(item, part string) bool {
		return slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
			return (item == "" || w.Item == item) && strings.Contains(w.Message, part)
		})
	}
	for _, w := range [][2]string{
		{"mailbox:legacy@example.net", "legacy@example.net's password"},
		{"database_user:legacy_user", "legacy_user's password"},
		{"mailbox:sales@example.com", "sales@example.com keeps its mail and also forwards it to boss@example.org"},
		{"", "db.example.net"}, {"", "go.example.net forwards"}, {"", "secondary"}, {"dns_zone:example.com", "in-addr.arpa"},
		{"", "example.test receives"}, {"", "/srv/elsewhere"}, {"sftp_user:deploy", "kept to the folder httpdocs of the account's files, with the password"},
		{"sftp_user:examplenet", "examplenet's password is locked"}, {"", "MAILTO"},
		{"cron_job:examplecom-2", "/var/www/vhosts/example.com/bin/backup.sh, which isn't copied"},
		{"cron_job:examplecom-3", "/var/www/vhosts/example.com/bin/rotate.sh, /var/www/vhosts/example.com/logs/app.log, which aren't copied"},
		{"cron_job:examplecom-1", "names paths under /var/www/vhosts/example.com"},
	} {
		if !warned(w[0], w[1]) {
			t.Errorf("no warning about %s mentions %q: %+v", w[0], w[1], inv.Warnings)
		}
	}
	for _, part := range []string{"wp_user's password", "blog_user's password", "example_all's password", "pg_user's password", "pg_reader's password",
		"PostgreSQL database", "examplecom's password", "deploy's password"} {
		if warned("", part) {
			t.Errorf("a warning mentions %q: %+v", part, inv.Warnings)
		}
	}
	if rep, ok := imp.Htaccess()["site:example.com"]; !ok || rep.Apache || rep.User != "examplecom" {
		t.Errorf("example.com's .htaccess = %+v", rep)
	}
	// Reading ran plesk only as it reads and read no secret: no key, no
	// hash PostgreSQL keeps, of the shadow file only whose passwords are
	// locked, and nothing written.
	for _, argv := range src.Sim.Ran() {
		joined := strings.Join(argv, " ")
		if strings.Contains(joined, "secret_key") || strings.Contains(joined, "pvt_key") || strings.Contains(joined, PostgresQueries["pgRoleHashes"]) ||
			strings.Contains(joined, "shadow") && (len(argv) != 6 || argv[0] != "/usr/bin/grep" || argv[1] != "-o" || !strings.HasSuffix(argv[3], "):([!*]|:)")) {
			t.Errorf("the scan read a secret: %v", argv)
		}
		if p := path.Base(argv[0]); p == "tee" || p == "cp" || p == "mv" || p == "rm" || p == "pg_dump" || slices.Contains(argv, "dump") {
			t.Errorf("the scan wrote on the source or dumped: %v", argv)
		}
	}
}

func TestTransfersAndSecrets(t *testing.T) {
	imp, src := open(t, "192.0.2.31")
	ctx := context.Background()
	inv, err := imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var items []capabilities.ArchiveItem
	for _, a := range inv.Accounts {
		items = append(items, a.Items...)
	}
	ts, err := imp.Transfers(ctx, items)
	if err != nil {
		t.Fatal(err)
	}
	if err := hooks.ValidateTransfers(ts); err != nil {
		t.Fatal(err)
	}
	byItem := map[string]hooks.ImportTransfer{}
	for _, tr := range ts {
		byItem[tr.Item] = tr
	}
	if tr := byItem["site:example.com"]; tr.Path != "/var/www/vhosts/example.com/httpdocs" || tr.As != "examplecom" || tr.Method != hooks.TransferRsync {
		t.Errorf("example.com's transfer = %+v", tr)
	}
	if tr := byItem["site:example.net"]; tr.As != "examplenet" {
		t.Errorf("example.net's transfer = %+v", tr)
	}
	// MySQL's dump is in one transaction, with the routines, triggers and
	// events; PostgreSQL's is pg_dump's as postgres, without the owners
	// and grants, which are the users'.
	mysqlDump := slices.Concat([]string{"/usr/sbin/plesk", "db", "dump"}, dumpOptions, []string{"wp_example"})
	if tr := byItem["database:wp_example"]; tr.Method != hooks.TransferDump || !slices.Equal(tr.Command, mysqlDump) || tr.SizeBytes != 2097152 {
		t.Errorf("wp_example's transfer = %+v", tr)
	}
	pgDump := []string{"/usr/sbin/runuser", "-u", "postgres", "--", "/usr/bin/pg_dump", "--no-owner", "--no-privileges", "analytics"}
	if tr := byItem["database:analytics"]; tr.Method != hooks.TransferDump || !slices.Equal(tr.Command, pgDump) {
		t.Errorf("analytics's transfer = %+v", tr)
	}
	if tr := byItem["mailbox:info@example.com"]; tr.Path != "/var/qmail/mailnames/example.com/info/Maildir" || tr.As != "" {
		t.Errorf("info's transfer = %+v", tr)
	}
	if tr := byItem["mailbox:news@example.info"]; tr.Path != "/var/qmail/mailnames/example.info/news/Maildir" {
		t.Errorf("news's transfer = %+v", tr)
	}
	// Plesk keeps a certificate in a file with its key, so it has nothing
	// to copy, and its key comes only with the secrets.
	if tr, ok := byItem["certificate:example.com"]; ok {
		t.Errorf("the certificate is copied: %+v", tr)
	}
	// A dump doesn't run as a read.
	env := remotetest.New(t)
	s := env.Dial(t, src, store.NewID("mig"))
	for _, cmd := range [][]string{mysqlDump, pgDump} {
		if res, err := s.Run(ctx, cmd...); err == nil {
			t.Errorf("a dump's command ran as a read: %s", res.Stdout)
		}
	}
	// A database that isn't on the Plesk server isn't dumped, whatever
	// the items say.
	remote := capabilities.ArchiveItem{Type: capabilities.ItemDatabase, Key: "database:remote_db", Title: "remote_db",
		Database: &capabilities.DatabaseItem{Engine: "mariadb", Name: "remote_db"}}
	if ts, err := imp.Transfers(ctx, []capabilities.ArchiveItem{remote}); err != nil || len(ts) != 0 {
		t.Errorf("the database on another server = %+v, %v", ts, err)
	}

	secrets, err := imp.Secrets(ctx, items)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range secrets {
		if _, ok := got[s.Item+" "+s.Name]; ok {
			t.Errorf("%s's %s came twice", s.Item, s.Name)
		}
		got[s.Item+" "+s.Name] = s.Value
	}
	for _, box := range []string{"info@example.com", "office@example.net", "news@example.info"} {
		if h := got["mailbox:"+box+" passwordHash"]; !strings.HasPrefix(h, "{ARGON2ID}") {
			t.Errorf("%s's hash = %q", box, h)
		}
	}
	if h := got["mailbox:sales@example.com passwordHash"]; !strings.HasPrefix(h, "{SHA512-CRYPT}$6$") {
		t.Errorf("sales's hash = %q", h)
	}
	if _, ok := got["mailbox:legacy@example.net passwordHash"]; ok {
		t.Error("a password hash Racksail doesn't know came over")
	}
	if h := got["database_user:wp_user passwordHash"]; h != "*B7B772FFE48A3D94B394E0F00371FFCD9B67D5E6" {
		t.Errorf("wp_user's hash = %q", h)
	}
	// blog_user's MySQL keeps a caching_sha2_password hash, so its hash is
	// made from the password Plesk keeps encrypted.
	if h := got["database_user:blog_user passwordHash"]; h != NativeHash("wp-db-pass-2026") {
		t.Errorf("blog_user's hash = %q", h)
	}
	if h := got["database_user:example_all passwordHash"]; h != NativeHash("all-db-pass-2026") {
		t.Errorf("example_all's hash = %q", h)
	}
	if h, ok := got["database_user:legacy_user passwordHash"]; ok {
		t.Errorf("legacy_user's hash = %q", h)
	}
	// pg_user's PostgreSQL keeps a SCRAM verifier, which comes over as it
	// is; pg_reader's keeps MD5, salted with its name, so its verifier is
	// made from the password Plesk keeps.
	if h := got["database_user:pg_user passwordHash"]; !strings.HasPrefix(h, "SCRAM-SHA-256$4096:cGctdXNlci1zYWx0LTE2Yg==$") {
		t.Errorf("pg_user's hash = %q", h)
	}
	if h := got["database_user:pg_reader passwordHash"]; !scramOf(t, h, "reader-pass-2026") {
		t.Errorf("pg_reader's hash = %q", h)
	}
	if h := got["sftp_user:examplecom passwordHash"]; !strings.HasPrefix(h, "{SHA512-CRYPT}$6$subsalt") {
		t.Errorf("the system user's hash = %q", h)
	}
	if h := got["sftp_user:deploy passwordHash"]; !strings.HasPrefix(h, "{SHA512-CRYPT}$6$ftpsalt") {
		t.Errorf("the FTP user's hash = %q", h)
	}
	if _, ok := got["sftp_user:examplenet passwordHash"]; ok {
		t.Error("a locked system user's password came over")
	}
	for _, c := range []string{"example.com", "blog.example.com"} {
		if k := got["certificate:"+c+" key"]; !strings.Contains(k, "PRIVATE KEY") {
			t.Errorf("%s's certificate's key = %q", c, k)
		}
	}
	for _, s := range secrets {
		for _, typed := range []string{"info-mail-pass", "office-plain", "wp-db-pass", "all-db-pass", "analytics-pass", "reader-pass", "news-mail-pass"} {
			if strings.Contains(s.Value, typed) {
				t.Errorf("%s's %s is a password as it was typed", s.Item, s.Name)
			}
		}
	}
	// Only the users asked for were read from the shadow file.
	for _, argv := range src.Sim.Ran() {
		if path.Base(argv[0]) == "getent" && slices.Contains(argv, "root") {
			t.Errorf("root's password was read: %v", argv)
		}
	}
}

// scramOf reports whether a SCRAM-SHA-256 verifier is of a password.
func scramOf(t *testing.T, verifier, password string) bool {
	t.Helper()
	rest, ok := strings.CutPrefix(verifier, "SCRAM-SHA-256$4096:")
	salt64, _, _ := strings.Cut(rest, "$")
	salt, err := base64.StdEncoding.DecodeString(salt64)
	if !ok || err != nil || len(salt) != 16 {
		return false
	}
	want, err := ScramHash(password, salt, 4096)
	return err == nil && want == verifier
}

// An answer too long for one read is asked for a page at a time, and
// comes back whole.
func TestPages(t *testing.T) {
	ctx := context.Background()
	imp, _ := open(t, "192.0.2.33")
	whole, err := imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	saved := maps.Clone(pageRows)
	t.Cleanup(func() { pageRows = saved })
	pageRows = map[string]int{"records": 4, "certificates": 1, "certificateKeys": 1}
	imp, src := open(t, "192.0.2.34")
	paged, err := imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(whole.Accounts, paged.Accounts) {
		t.Errorf("the accounts read a page at a time differ:\n%+v\n%+v", whole.Accounts, paged.Accounts)
	}
	pages := 0
	for _, argv := range src.Sim.Ran() {
		if strings.Contains(strings.Join(argv, " "), "FROM dns_recs r WHERE r.id > ") {
			pages++
		}
	}
	// 18 records, 4 to a page: 5 pages, the last one short.
	if pages != 5 {
		t.Errorf("the records were read in %d pages", pages)
	}
	secrets, err := imp.Secrets(ctx, whole.Accounts[0].Items)
	if err != nil {
		t.Fatal(err)
	}
	keys := 0
	for _, s := range secrets {
		if s.Name == "key" {
			keys++
		}
	}
	if keys != 2 {
		t.Errorf("%d certificates' keys came over a page at a time", keys)
	}
}

// An answer that fills what is kept of one fails the scan, rather than
// coming back without its last rows.
func TestAnswerCutShort(t *testing.T) {
	saved := queryOutput
	t.Cleanup(func() { queryOutput = saved })
	queryOutput = 128
	imp, _ := open(t, "192.0.2.35")
	if _, err := imp.Scan(context.Background()); !errors.Is(err, remote.ErrOutputCut) || !strings.Contains(err.Error(), "subscriptions") {
		t.Errorf("scan = %v", err)
	}
}

// PostgreSQL that can't be read as postgres leaves its databases and
// their users behind, and the plan says why.
func TestPostgresUnreadable(t *testing.T) {
	tree := remote.MemFS{}
	err := fs.WalkDir(fixtures.Plesk(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || p == "mysql/pgVersion.tsv" {
			return err
		}
		tree[p], err = fs.ReadFile(fixtures.Plesk(), p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	sim, info, err := LoadSim(tree)
	if err != nil {
		t.Fatal(err)
	}
	addr := netip.MustParseAddr("192.0.2.36")
	t.Cleanup(remote.SimulateSource(addr, sim))
	key, fp := remote.HostKeyFor(info.HostKeySeed)
	src := &remotetest.Source{Addr: addr, Sim: sim, Info: info, HostKey: key, Fingerprint: fp}
	env := remotetest.New(t)
	id := store.NewID("mig")
	s, _ := source.Lookup(Name)
	opened, err := s.Open(context.Background(), source.Env{Migration: id, Session: env.Dial(t, src, id),
		Settings: source.Settings{SSH: &source.SSHSettings{Host: addr.String(), User: "root", HostKey: fp}}})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := opened.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	com := inv.Accounts[0].Items
	if find(com, "database:analytics") != nil || find(com, "database_user:pg_user") != nil || find(com, "database:wp_example") == nil {
		t.Errorf("items = %+v", com)
	}
	if !slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
		return strings.Contains(w.Message, "The PostgreSQL database analytics doesn't come over") && strings.Contains(w.Message, "postgres user")
	}) {
		t.Errorf("warnings = %+v", inv.Warnings)
	}
}

// A server without Plesk is told apart before anything else is read.
func TestNotPlesk(t *testing.T) {
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.32", fixtures.Generic(), nil)
	id := store.NewID("mig")
	s, _ := source.Lookup(Name)
	imp, err := s.Open(context.Background(), source.Env{Migration: id, Settings: source.Settings{SSH: &source.SSHSettings{Host: "192.0.2.32", User: "root"}}, Session: env.Dial(t, src, id)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := imp.Scan(context.Background()); !ErrNotPlesk.Is(err) {
		t.Fatalf("scan = %v", err)
	}
	if len(src.Sim.Ran()) != 1 {
		t.Errorf("more than plesk version ran: %v", src.Sim.Ran())
	}
}

// Opening needs a session over SSH.
func TestOpenNeedsSSH(t *testing.T) {
	s, _ := source.Lookup(Name)
	if _, err := s.Open(context.Background(), source.Env{}); err == nil {
		t.Error("a Plesk source opened without SSH")
	}
}

// A subscription without a system user is named after its customer, or
// after its domain when the customer's name is the administrator's or
// already taken.
func TestAccountName(t *testing.T) {
	taken := map[string]bool{"examplecom": true, "sam": true, "exampleinfo": true}
	for _, c := range []struct {
		sub  subscription
		want string
	}{
		{subscription{id: 6, domain: "example.info", customer: "jdoe"}, "jdoe"},
		{subscription{id: 6, domain: "example.info", customer: "sam"}, "exampleinfo2"},
		{subscription{id: 6, domain: "example.org", customer: "admin"}, "exampleorg"},
		{subscription{id: 6, domain: "example.org", customer: "-x"}, "exampleorg"},
		{subscription{id: 6, domain: "a-very-long-domain-name.example", customer: ""}, "averylongdomainn"},
		{subscription{id: 7, domain: "", customer: ""}, "subscription7"},
	} {
		if got := accountName(c.sub, taken); got != c.want {
			t.Errorf("accountName(%+v) = %q, want %q", c.sub, got, c.want)
		}
	}
	if got := displayName(subscription{domain: "example.net", customer: "admin", contact: "Administrator"}); got != "example.net" {
		t.Errorf("the administrator's subscription is called %q", got)
	}
	if got := displayName(subscription{domain: "example.com", customer: "jdoe", contact: "Jane Doe"}); got != "Jane Doe" {
		t.Errorf("a customer's subscription is called %q", got)
	}
}

// A warning is one line of up to what an inventory takes, whatever the
// source put in it, and names an item only by a key.
func TestWarn(t *testing.T) {
	srv := &server{}
	srv.warn("site:example.com", "a %s line", "two\nline\x1b[31m")
	srv.warn("not a key", "%s", strings.Repeat("ß", 3000))
	srv.warn("", "  ")
	if len(srv.warnings) != 2 {
		t.Fatalf("warnings = %+v", srv.warnings)
	}
	inv := hooks.ImportInventory{Source: capabilities.ArchiveSource{Product: Name}, Warnings: srv.warnings}
	if err := inv.Validate(); err != nil {
		t.Errorf("the warnings aren't valid: %v", err)
	}
	if w := srv.warnings[0]; w.Item != "site:example.com" || w.Message != "a two line [31m line" {
		t.Errorf("warning = %+v", w)
	}
	if srv.warnings[1].Item != "" {
		t.Errorf("a warning names %q", srv.warnings[1].Item)
	}
}

// A MySQL database or user and a PostgreSQL one of the same name: items go
// by name, so MySQL's comes over, and the plan says what stays behind.
func TestEngineClash(t *testing.T) {
	srv := &server{dbEngine: "mariadb", dbVersion: "10.11.6-MariaDB", pgVersion: "16.2",
		subs:    []subscription{{id: 1, domain: "example.com", htype: "none", customer: "jdoe"}},
		domains: []domain{{id: 1, name: "example.com", htype: "none"}},
		byID:    map[int64]domain{1: {id: 1, name: "example.com", htype: "none"}},
		databases: []database{
			{id: 1, name: "data", engine: "mysql", domain: 1, server: 1, host: "localhost"},
			{id: 2, name: "data", engine: "postgresql", domain: 1, server: 2, host: "localhost"},
			{id: 3, name: "shop", engine: "mysql", domain: 1, server: 1, host: "localhost"},
			{id: 4, name: "shop_pg", engine: "postgresql", domain: 1, server: 2, host: "localhost"},
		},
		dbUsers: []dbUser{
			{login: "shop", db: 3, serverType: "mysql", pwType: "plain", password: "x"},
			{login: "shop", db: 4, serverType: "postgresql", pwType: "plain", password: "y"},
		},
	}
	inv, _ := srv.inventory()
	if err := inv.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(inv.Accounts) != 1 {
		t.Fatalf("accounts = %+v", inv.Accounts)
	}
	items := inv.Accounts[0].Items
	if d := find(items, "database:data"); d == nil || d.Database.Engine != "mariadb" {
		t.Errorf("data = %+v", d)
	}
	if d := find(items, "database:shop_pg"); d == nil || d.Database.Engine != "postgresql" || d.Database.Version != "16" {
		t.Errorf("shop_pg = %+v", d)
	}
	if u := find(items, "database_user:shop"); u == nil || u.DatabaseUser.Engine != "mariadb" || u.DatabaseUser.Grants[0].Database != "database:shop" {
		t.Errorf("shop = %+v", u)
	}
	for _, part := range []string{"The PostgreSQL database data has the name of a MySQL database", "The PostgreSQL user shop has the name of a MySQL user"} {
		if !slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool { return strings.Contains(w.Message, part) }) {
			t.Errorf("no warning says %q: %+v", part, inv.Warnings)
		}
	}
}

// What grep prints of the shadow file with the pattern is a user's name
// and the mark of a locked password, or of none, and never a hash.
func TestLockedPattern(t *testing.T) {
	re := regexp.MustCompile(lockedPattern([]string{"web1", regexp.QuoteMeta("a.b")}))
	for line, want := range map[string]string{
		"web1:!:19700:0:99999:7:::":             "web1:!",
		"web1:!$6$salt$hash:19700:0:99999:7:::": "web1:!",
		"web1:*:19700::::::":                    "web1:*",
		"web1::19700::::::":                     "web1::",
		"web1:$6$salt$hash:19700::::::":         "",
		"axb:!:1::::::":                         "",
		"a.b:!:1::::::":                         "a.b:!",
		"web10:!:1::::::":                       "",
	} {
		if got := re.FindString(line); got != want {
			t.Errorf("%q matches %q, want %q", line, got, want)
		}
	}
}

// A query Plesk's database can't answer, such as of a table an older
// Plesk doesn't have, leaves out what it reads, and the plan says so;
// without the domains nothing can be told apart, so the scan fails.
func TestQueryFails(t *testing.T) {
	ctx := context.Background()
	imp, _ := open(t, "192.0.2.37")
	saved := maps.Clone(Queries)
	t.Cleanup(func() { Queries = saved })
	Queries = maps.Clone(saved)
	Queries["autoresponders"] = "SELECT r.mn_id, r.subject, r.text, r.end_date FROM mail_resp_old r"
	inv, err := imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if find(inv.Accounts[0].Items, "autoresponder:info@example.com") != nil || !slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
		return strings.HasPrefix(w.Message, "Plesk's automatic replies couldn't be read, and what depends on that may not come over: ")
	}) {
		t.Errorf("warnings = %+v", inv.Warnings)
	}
	Queries["domains"] = "SELECT d.id FROM domains_old d"
	if _, err := imp.Scan(ctx); err == nil || !strings.Contains(err.Error(), "reading Plesk's domains") {
		t.Errorf("a scan without the domains = %v", err)
	}
}
