package plesk

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/netip"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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

// tree is the Plesk fixture as files a test can change, without those of
// drop.
func tree(t *testing.T, drop ...string) remote.MemFS {
	t.Helper()
	out := remote.MemFS{}
	err := fs.WalkDir(fixtures.Plesk(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || slices.Contains(drop, p) {
			return err
		}
		out[p], err = fs.ReadFile(fixtures.Plesk(), p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// openTree opens the Plesk source on a simulated server made from files,
// reachable at addr.
func openTree(t *testing.T, addr string, files fs.FS) (*Importer, *remotetest.Source) {
	t.Helper()
	sim, info, err := LoadSim(files)
	if err != nil {
		t.Fatal(err)
	}
	a := netip.MustParseAddr(addr)
	t.Cleanup(remote.SimulateSource(a, sim))
	key, fp := remote.HostKeyFor(info.HostKeySeed)
	src := &remotetest.Source{Addr: a, Sim: sim, Info: info, HostKey: key, Fingerprint: fp}
	env := remotetest.New(t)
	id := store.NewID("mig")
	s, _ := source.Lookup(Name)
	opened, err := s.Open(context.Background(), source.Env{Migration: id, Session: env.Dial(t, src, id),
		Settings: source.Settings{SSH: &source.SSHSettings{Host: addr, User: "root", HostKey: fp}}})
	if err != nil {
		t.Fatal(err)
	}
	return opened.(*Importer), src
}

// logTo has an importer log to a buffer, and returns a function that reads
// what it logged so far, a record at a time, with its message as msg.
func logTo(imp *Importer) func() []map[string]any {
	var buf bytes.Buffer
	imp.logger = slog.New(slog.NewJSONHandler(&buf, nil))
	return func() []map[string]any {
		var out []map[string]any
		for _, line := range bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n")) {
			var rec map[string]any
			if json.Unmarshal(line, &rec) == nil {
				out = append(out, rec)
			}
		}
		return out
	}
}

// logged counts the records whose message has part, about item when it
// isn't empty.
func logged(records []map[string]any, part, item string) int {
	n := 0
	for _, r := range records {
		msg, _ := r["msg"].(string)
		if strings.Contains(msg, part) && (item == "" || r["item"] == item) {
			n++
		}
	}
	return n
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

// A scan reads the server once: the transfers it asks for, to say what
// can't be copied, take what it read. Those a copy asks for later, and
// the secrets, read the server as it is then.
func TestScanReadsOnce(t *testing.T) {
	imp, src := open(t, "192.0.2.46")
	ctx := context.Background()
	reads := func() int {
		n := 0
		for _, argv := range src.Sim.Ran() {
			if slices.Equal(argv, []string{pleskBin, "version"}) {
				n++
			}
		}
		return n
	}
	inv, err := imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var items []capabilities.ArchiveItem
	for _, a := range inv.Accounts {
		items = append(items, a.Items...)
	}
	scanned, err := imp.Transfers(ctx, items)
	if err != nil {
		t.Fatal(err)
	}
	if n := reads(); n != 1 {
		t.Fatalf("a scan and its transfers read the server %d times", n)
	}
	again, err := imp.Transfers(ctx, items)
	if err != nil {
		t.Fatal(err)
	}
	if n := reads(); n != 2 {
		t.Errorf("transfers asked for after the scan's read the server %d times in all", n)
	}
	if len(scanned) == 0 || !reflect.DeepEqual(scanned, again) {
		t.Errorf("the transfers differ:\n%+v from the scan's read\n%+v from the server", scanned, again)
	}
	if _, err := imp.Secrets(ctx, items); err != nil {
		t.Fatal(err)
	}
	if n := reads(); n != 3 {
		t.Errorf("the secrets didn't read the server as it is now: %d reads in all", n)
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
	// events, mysqldump's options after the database's name as Plesk's
	// reference has them; PostgreSQL's is pg_dump's as postgres, without
	// the owners and grants, which are the users'.
	mysqlDump := slices.Concat([]string{"/usr/sbin/plesk", "db", "dump", "wp_example"}, dumpOptions)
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
		key := got["certificate:"+c+" key"]
		if !strings.Contains(key, "PRIVATE KEY") {
			t.Errorf("%s's certificate's key = %q", c, key)
		}
		// Its chain comes beside it, the certificate first, and is the
		// key's own.
		chain := got["certificate:"+c+" chain"]
		if cert, ok := ParseCertificate([]byte(chain)); !ok || !slices.Contains(cert.Hosts, c) || strings.Contains(chain, "PRIVATE KEY") {
			t.Errorf("%s's certificate's chain = %q", c, chain)
		} else if _, err := tls.X509KeyPair([]byte(chain), []byte(key)); err != nil {
			t.Errorf("%s's chain and key don't go together: %v", c, err)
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
// their users behind, and the plan says why of each.
func TestPostgresUnreadable(t *testing.T) {
	imp, _ := openTree(t, "192.0.2.36", tree(t, "mysql/pgVersion.tsv"))
	inv, err := imp.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	com := inv.Accounts[0].Items
	if find(com, "database:analytics") != nil || find(com, "database_user:pg_user") != nil || find(com, "database_user:pg_reader") != nil ||
		find(com, "database:wp_example") == nil {
		t.Errorf("items = %+v", com)
	}
	for _, part := range []string{
		"The PostgreSQL database analytics doesn't come over: PostgreSQL on the Plesk server can't be read as its postgres user",
		"The database user pg_user uses only the database analytics on Plesk, which doesn't come over, so neither does it",
		"The database user pg_reader uses only the database analytics on Plesk, which doesn't come over, so neither does it",
	} {
		if !slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool { return strings.Contains(w.Message, part) }) {
			t.Errorf("no warning says %q: %+v", part, inv.Warnings)
		}
	}
}

// Secrets reads as many SFTP users' hashes as are wanted, a batch to a
// command, well short of the arguments the agent lets one have.
func TestSecretsOfManyUsers(t *testing.T) {
	imp, src := open(t, "192.0.2.38")
	logs := logTo(imp)
	var items []capabilities.ArchiveItem
	users := []string{"examplecom", "deploy"}
	for i := range 300 {
		users = append(users, fmt.Sprintf("web%03d", i))
	}
	for _, u := range users {
		items = append(items, capabilities.ArchiveItem{Type: capabilities.ItemSFTPUser, Key: "sftp_user:" + u, Title: u, SFTPUser: &capabilities.SFTPUserItem{Username: u}})
	}
	secrets, err := imp.Secrets(context.Background(), items)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range secrets {
		got = append(got, s.Item)
	}
	if slices.Sort(got); !slices.Equal(got, []string{"sftp_user:deploy", "sftp_user:examplecom"}) {
		t.Errorf("secrets of %v", got)
	}
	var calls []int
	for _, argv := range src.Sim.Ran() {
		if path.Base(argv[0]) == "getent" {
			calls = append(calls, len(argv)-2)
		}
	}
	if !slices.Equal(calls, []int{200, 102}) {
		t.Errorf("getent was given %v users at a time", calls)
	}
	if n := logged(logs(), "an SFTP user's password is locked on the Plesk server", ""); n != 300 {
		t.Errorf("%d users' passwords were logged as missing", n)
	}
}

// What copying couldn't bring beyond what the plan says is logged, by the
// item it is of, and never with a secret: Plesk's secret key missing,
// unusable or unreadable, a password that doesn't decrypt with it, an MD5
// hash that comes over in its place, and every secret that wasn't found.
func TestCopyLogs(t *testing.T) {
	ctx := context.Background()
	whole, err := func() (*hooks.ImportInventory, error) {
		imp, _ := open(t, "192.0.2.40")
		return imp.Scan(ctx)
	}()
	if err != nil {
		t.Fatal(err)
	}
	var items []capabilities.ArchiveItem
	for _, a := range whole.Accounts {
		items = append(items, a.Items...)
	}
	copyLogs := func(t *testing.T, addr string, files remote.MemFS, change func(*remotetest.Source)) []map[string]any {
		t.Helper()
		imp, src := openTree(t, addr, files)
		if change != nil {
			change(src)
		}
		logs := logTo(imp)
		secrets, err := imp.Secrets(ctx, items)
		if err != nil {
			t.Fatal(err)
		}
		records := logs()
		for _, r := range records {
			line, _ := json.Marshal(r)
			for _, s := range secrets {
				if strings.Contains(string(line), s.Value) {
					t.Errorf("%s's %s is logged: %s", s.Item, s.Name, line)
				}
			}
			for _, typed := range []string{"info-mail-pass", "wp-db-pass", "reader-pass", "news-mail-pass", "racksail-sim-key"} {
				if strings.Contains(string(line), typed) {
					t.Errorf("a password or the key is logged: %s", line)
				}
			}
		}
		return records
	}
	missing := map[string]string{
		"mailbox:legacy@example.net": "a mailbox's password doesn't come over",
		"database_user:legacy_user":  "a database user's password doesn't come over",
		"sftp_user:examplenet":       "an SFTP user's password is locked on the Plesk server",
	}

	t.Run("as it is", func(t *testing.T) {
		records := copyLogs(t, "192.0.2.41", tree(t), nil)
		for item, part := range missing {
			if logged(records, part, item) != 1 {
				t.Errorf("%s isn't logged as missing: %v", item, records)
			}
		}
		if n := logged(records, "secret key", "") + logged(records, "doesn't decrypt", "") + logged(records, "MD5", ""); n != 0 || len(records) != len(missing) {
			t.Errorf("records = %v", records)
		}
	})

	t.Run("without the secret key", func(t *testing.T) {
		records := copyLogs(t, "192.0.2.42", tree(t, "files"+SecretKeyFile), nil)
		if logged(records, "Plesk's secret key isn't there, so the passwords it encrypts don't come over", "") != 1 {
			t.Errorf("the missing key isn't logged once: %v", records)
		}
		// The passwords Plesk keeps encrypted don't come over, unless the
		// database server keeps a hash of its own: pg_reader's PostgreSQL
		// keeps MD5, which comes over in place of a SCRAM verifier.
		for _, item := range []string{"mailbox:info@example.com", "mailbox:news@example.info", "database_user:blog_user"} {
			if logged(records, "doesn't come over", item) != 1 {
				t.Errorf("%s isn't logged as missing: %v", item, records)
			}
		}
		if logged(records, "comes over as an MD5 hash, which is salted with its name", "database_user:pg_reader") != 1 {
			t.Errorf("pg_reader's MD5 hash isn't logged: %v", records)
		}
		for _, item := range []string{"database_user:wp_user", "database_user:example_all", "database_user:pg_user", "mailbox:office@example.net"} {
			if logged(records, "", item) != 0 {
				t.Errorf("%s, whose password doesn't need the key, is logged: %v", item, records)
			}
		}
	})

	t.Run("with a key that can't be used", func(t *testing.T) {
		files := tree(t)
		files["files"+SecretKeyFile] = []byte("too short\n")
		records := copyLogs(t, "192.0.2.43", files, nil)
		if logged(records, "Plesk's secret key can't be used, so the passwords it encrypts don't come over", "") != 1 ||
			logged(records, "doesn't come over", "mailbox:info@example.com") != 1 {
			t.Errorf("records = %v", records)
		}
	})

	t.Run("when the key can't be read", func(t *testing.T) {
		records := copyLogs(t, "192.0.2.44", tree(t), func(src *remotetest.Source) {
			inner := src.Sim.Exec
			src.Sim.Exec = func(argv []string, stdin []byte) (remote.SimOutput, bool) {
				if path.Base(argv[0]) == "grep" && slices.Contains(argv, SecretKeyFile) {
					return remote.SimOutput{Code: 255, Stderr: []byte("Connection to the source closed.\n")}, true
				}
				return inner(argv, stdin)
			}
		})
		if logged(records, "Plesk's secret key couldn't be read, so the passwords it encrypts don't come over", "") != 1 ||
			logged(records, "doesn't come over", "database_user:blog_user") != 1 {
			t.Errorf("records = %v", records)
		}
	})

	t.Run("with a password that doesn't decrypt", func(t *testing.T) {
		files := tree(t)
		// info's password, written as encrypted with a key of 256 bits,
		// which the server's of 128 doesn't decrypt.
		files["mysql/mail.tsv"] = []byte(strings.Replace(string(files["mysql/mail.tsv"]), "$AES-128-CBC$Dw4NDAsKCQgHBgUEAwIBAA==$2Of/QTGG59g0R3nMsFesBQ==",
			"$AES-256-CBC$Dw4NDAsKCQgHBgUEAwIBAA==$2Of/QTGG59g0R3nMsFesBQ==", 1))
		records := copyLogs(t, "192.0.2.45", files, nil)
		if logged(records, "a password Plesk keeps doesn't decrypt with its secret key, so it doesn't come over", "mailbox:info@example.com") != 1 ||
			logged(records, "a mailbox's password doesn't come over", "mailbox:info@example.com") != 1 {
			t.Errorf("records = %v", records)
		}
		if logged(records, "doesn't decrypt", "") != 1 {
			t.Errorf("a password that decrypts is logged: %v", records)
		}
	})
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
	unread := func(inv *hooks.ImportInventory) bool {
		return slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
			return strings.HasPrefix(w.Message, "Plesk's automatic replies couldn't be read, and what depends on that may not come over: ")
		})
	}
	// A Plesk whose automatic replies have no end date has them read
	// without one.
	Queries["autoresponders"] = "SELECT r.mn_id, r.subject, r.text, r.end_date FROM mail_resp_old r"
	inv, err := imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ar := find(inv.Accounts[0].Items, "autoresponder:info@example.com"); ar == nil || ar.Autoresponder.Subject != "Out of office" || !ar.Autoresponder.End.IsZero() || unread(inv) {
		t.Errorf("the reply without its end date = %+v, warnings %+v", ar, inv.Warnings)
	}
	Queries["autorespondersWithoutEnd"] = "SELECT r.mn_id, r.subject, r.text, NULL FROM mail_resp_old r"
	if inv, err = imp.Scan(ctx); err != nil {
		t.Fatal(err)
	}
	if find(inv.Accounts[0].Items, "autoresponder:info@example.com") != nil || !unread(inv) {
		t.Errorf("warnings = %+v", inv.Warnings)
	}
	Queries["domains"] = "SELECT d.id FROM domains_old d"
	if _, err := imp.Scan(ctx); err == nil || !strings.Contains(err.Error(), "reading Plesk's domains") {
		t.Errorf("a scan without the domains = %v", err)
	}
}

// A scheduled task comes over with the site whose copied directory it
// names, told apart as a whole word: a Laravel site's document root is its
// public directory, and its tasks change to the directory above it, or run
// artisan there, which is what is copied of it.
func TestCronSites(t *testing.T) {
	home := "/var/www/vhosts/example.com"
	srv := &server{dbEngine: "mariadb",
		subs: []subscription{{id: 1, domain: "example.com", htype: "vrt_hst", login: "examplecom", home: home, customer: "jdoe", contact: "Jane Doe"}},
		domains: []domain{
			{id: 1, name: "example.com", htype: "vrt_hst", root: home + "/httpdocs/public", php: true},
			{id: 2, name: "blog.example.com", parent: 1, htype: "vrt_hst", root: home + "/httpdocs/blog", php: true},
		},
		crons: map[string][]byte{"examplecom": []byte("* * * * * cd " + home + "/httpdocs && php artisan schedule:run >> /dev/null 2>&1\n" +
			"0 * * * * php " + home + "/httpdocs/artisan queue:work --stop-when-empty\n" +
			"5 * * * * php -q " + home + "/httpdocs/blog/wp-cron.php\n" +
			"10 * * * * " + home + "/httpdocs2/run.sh\n" +
			"15 * * * * php '" + home + "/httpdocs.old/cron.php'\n")},
	}
	srv.byID = map[int64]domain{1: srv.domains[0], 2: srv.domains[1]}
	inv, _ := srv.inventory()
	if err := inv.Validate(); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, it := range inv.Accounts[0].Items {
		if it.Type == capabilities.ItemCronJob {
			got = append(got, it.Key+"|"+it.CronJob.Site)
		}
	}
	if want := []string{"cron_job:examplecom-1|site:example.com", "cron_job:examplecom-2|site:example.com", "cron_job:examplecom-3|site:blog.example.com",
		"cron_job:examplecom-4|", "cron_job:examplecom-5|"}; !slices.Equal(got, want) {
		t.Errorf("tasks = %v", got)
	}
	if s := find(inv.Accounts[0].Items, "site:example.com"); s == nil || s.Site.Root != "public" {
		t.Errorf("example.com = %+v", s)
	}
	for i, alone := range []bool{false, false, false, true, true} {
		key := "cron_job:examplecom-" + strconv.Itoa(i+1)
		said := slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
			return w.Item == key && strings.Contains(w.Message, "none of the sites' files")
		})
		if said != alone {
			t.Errorf("%s: the plan says it runs no site's files: %v, %+v", key, said, inv.Warnings)
		}
	}
}

// A Plesk whose db_users has neither the subscription's domain nor the
// database server, from before a user could use every database of a
// subscription, is read by its users' databases instead; only when that
// fails too does the plan say its users couldn't be read.
func TestOlderDatabaseUsers(t *testing.T) {
	ctx := context.Background()
	imp, _ := open(t, "192.0.2.39")
	saved := maps.Clone(Queries)
	t.Cleanup(func() { Queries = saved })
	Queries = maps.Clone(saved)
	Queries["databaseUsers"] = "SELECT u.login, u.db_id, a.type, a.password, u.dom_id, u.db_server_id, s.type FROM db_users_of_another_plesk u"
	inv, err := imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	com := inv.Accounts[0].Items
	for _, login := range []string{"wp_user", "blog_user", "legacy_user", "pg_user", "pg_reader"} {
		if find(com, "database_user:"+login) == nil {
			t.Errorf("%s didn't come over: %+v", login, com)
		}
	}
	if u := find(com, "database_user:blog_user"); u == nil || u.DatabaseUser.Grants[0].Database != "database:blog_example" {
		t.Errorf("blog_user = %+v", u)
	}
	unread := func(inv *hooks.ImportInventory) bool {
		return slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
			return strings.HasPrefix(w.Message, "Plesk's database users couldn't be read")
		})
	}
	if unread(inv) {
		t.Errorf("warnings = %+v", inv.Warnings)
	}
	// A user of every database of a subscription has neither its database
	// nor its subscription there, so it stays behind, and the plan says so.
	if find(com, "database_user:example_all") != nil || !slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
		return strings.HasPrefix(w.Message, "The database user example_all may use every database of a subscription on Plesk, and Plesk doesn't say whose, so it doesn't come over")
	}) {
		t.Errorf("the user of every database = %+v, warnings %+v", find(com, "database_user:example_all"), inv.Warnings)
	}
	Queries["databaseUsersByDatabase"] = "SELECT u.login FROM db_users_of_yet_another_plesk u"
	if inv, err = imp.Scan(ctx); err != nil || !unread(inv) || find(inv.Accounts[0].Items, "database_user:wp_user") != nil {
		t.Errorf("without either = %v, %+v", err, inv)
	}
}

// A database user of no subscription Plesk lists stays behind, and the
// plan says so; the users of the subscriptions it lists say nothing.
func TestStrayDatabaseUsers(t *testing.T) {
	stray := func(inv *hooks.ImportInventory) []string {
		var out []string
		for _, w := range inv.Warnings {
			if strings.HasPrefix(w.Message, "The database user ") && strings.Contains(w.Message, "doesn't come over") && !strings.Contains(w.Message, "uses only the database") {
				out = append(out, w.Message)
			}
		}
		return out
	}
	imp, _ := open(t, "192.0.2.47")
	inv, err := imp.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s := stray(inv); len(s) != 0 || find(inv.Accounts[0].Items, "database_user:example_all") == nil {
		t.Errorf("the fixture's users = %q", s)
	}
	files := tree(t)
	files["mysql/databaseUsers.tsv"] = append(files["mysql/databaseUsers.tsv"],
		"orphan_user\t99\tplain\tx\t1\t1\tmysql\nelsewhere_all\t0\tplain\tx\t77\t1\tmysql\nnobodys_all\t0\tplain\tx\tNULL\tNULL\tNULL\n"...)
	imp, _ = openTree(t, "192.0.2.48", files)
	if inv, err = imp.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"The database user orphan_user uses a database of none of Plesk's subscriptions, so it doesn't come over",
		"The database user elsewhere_all may use every database of a subscription Plesk doesn't list, so it doesn't come over",
		"The database user nobodys_all may use every database of a subscription on Plesk, and Plesk doesn't say whose, so it doesn't come over; make it again here",
	}
	if got := stray(inv); !slices.Equal(got, want) {
		t.Errorf("warnings = %q, want %q", got, want)
	}
}

// A Plesk that keeps a domain's catch-all as its mail service's parameters
// has it read from there, over what the domain's own parameters say. One
// whose address can't be read is in the plan, which says the catch-alls
// couldn't be read only when neither place can be.
func TestCatchAllOfMailService(t *testing.T) {
	ctx := context.Background()
	files := tree(t)
	files["mysql/catchAllService.tsv"] = []byte("1\tcatch_addr\tSales@Example.com\n1\tnonexist_mail\tcatch\n4\tnonexist_mail\tcatch:office@example.net\n6\tnonexist_mail\tcatch\n")
	imp, _ := openTree(t, "192.0.2.49", files)
	saved := maps.Clone(Queries)
	t.Cleanup(func() { Queries = saved })
	Queries = maps.Clone(saved)
	catchAlls := func(inv *hooks.ImportInventory) map[string]string {
		out := map[string]string{}
		for _, a := range inv.Accounts {
			for _, it := range a.Items {
				if it.MailDomain != nil {
					out[it.MailDomain.Domain] = it.MailDomain.CatchAll
				}
			}
		}
		return out
	}
	lost := func(inv *hooks.ImportInventory) bool {
		return slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
			return w.Item == "mail_domain:example.info" &&
				w.Message == "Plesk forwards example.info's mail to addresses nobody has there to an address that can't be read, so that catch-all doesn't come over; set it again in the mail domain's settings here"
		})
	}
	unread := func(inv *hooks.ImportInventory) bool {
		return slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
			return strings.HasPrefix(w.Message, "Plesk's catch-all addresses couldn't be read")
		})
	}
	inv, err := imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := catchAlls(inv), map[string]string{"example.com": "sales@example.com", "example.net": "office@example.net", "example.info": ""}; !maps.Equal(got, want) {
		t.Errorf("catch-alls = %v, want %v", got, want)
	}
	if !lost(inv) || unread(inv) {
		t.Errorf("warnings = %+v", inv.Warnings)
	}
	// A Plesk without the domains' table has its mail service's alone.
	Queries["catchAll"] = "SELECT p.dom_id, p.param, p.val FROM dom_param_of_another_plesk p"
	if inv, err = imp.Scan(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := catchAlls(inv), map[string]string{"example.com": "sales@example.com", "example.net": "office@example.net", "example.info": ""}; !maps.Equal(got, want) {
		t.Errorf("the mail service's catch-alls alone = %v, want %v", got, want)
	}
	if !lost(inv) || unread(inv) {
		t.Errorf("warnings = %+v", inv.Warnings)
	}
	Queries["catchAll"] = saved["catchAll"]
	// A Plesk without those tables has its domains' own.
	Queries["catchAllService"] = "SELECT s.dom_id, p.parameter, p.value FROM DomainServices_of_another_plesk s"
	if inv, err = imp.Scan(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := catchAlls(inv), map[string]string{"example.com": "info@example.com", "example.net": "", "example.info": ""}; !maps.Equal(got, want) {
		t.Errorf("the domains' own catch-alls = %v, want %v", got, want)
	}
	if lost(inv) || unread(inv) {
		t.Errorf("warnings = %+v", inv.Warnings)
	}
	Queries["catchAll"] = "SELECT p.dom_id, p.param, p.val FROM dom_param_of_another_plesk p"
	if inv, err = imp.Scan(ctx); err != nil {
		t.Fatal(err)
	}
	if catchAlls(inv)["example.com"] != "" || !unread(inv) {
		t.Errorf("without either = %v, warnings %+v", catchAlls(inv), inv.Warnings)
	}
}

// An automatic reply of a mail account that only forwards its mail, which
// comes over as an alias, is in the plan, as an automatic reply here is a
// mailbox's.
func TestReplyWithoutMailbox(t *testing.T) {
	files := tree(t)
	files["mysql/autoresponders.tsv"] = append(files["mysql/autoresponders.tsv"], "3\tAway\tBack soon.\tNULL\n"...)
	imp, _ := openTree(t, "192.0.2.50", files)
	inv, err := imp.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	com := inv.Accounts[0].Items
	if find(com, "autoresponder:contact@example.com") != nil || find(com, "mail_alias:contact@example.com") == nil || find(com, "autoresponder:info@example.com") == nil {
		t.Errorf("items = %+v", com)
	}
	if !slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
		return w.Item == "mail_alias:contact@example.com" && strings.HasPrefix(w.Message, "contact@example.com answers mail with an automatic reply on Plesk, though it has no mailbox there")
	}) {
		t.Errorf("warnings = %+v", inv.Warnings)
	}
}

// Sites that share a document root each have its .htaccess files, and so
// each runs on the stack they need.
func TestSharedDocumentRoot(t *testing.T) {
	files := tree(t)
	files["mysql/domains.tsv"] = bytes.Replace(files["mysql/domains.tsv"], []byte("/var/www/vhosts/example.com/example.org"), []byte("/var/www/vhosts/example.com/httpdocs"), 1)
	files["files/var/www/vhosts/example.com/httpdocs/.htaccess"] = []byte("RewriteEngine On\nRewriteRule ^shop/(.*)$ /store.php?item=$1 [L]\n")
	imp, _ := openTree(t, "192.0.2.51", files)
	inv, err := imp.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"site:example.com", "site:example.org"} {
		rep := imp.Htaccess()[key]
		it := find(inv.Accounts[0].Items, key)
		if !rep.Apache || len(rep.Lines) == 0 || it == nil || !it.Site.Htaccess {
			t.Errorf("%s = %+v, its .htaccess %+v", key, it, rep)
		}
	}
}

// PostgreSQL that says its version but not its databases' sizes, or which
// hashes it keeps, has its databases come over, and the plan says what it
// couldn't read.
func TestPostgresPartlyUnreadable(t *testing.T) {
	saved := maps.Clone(PostgresQueries)
	t.Cleanup(func() { PostgresQueries = saved })
	imp, _ := open(t, "192.0.2.52")
	PostgresQueries = maps.Clone(saved)
	PostgresQueries["pgDatabases"] = "SELECT datname FROM pg_database_of_another_server"
	PostgresQueries["pgPasswords"] = "SELECT rolname FROM pg_authid_of_another_server"
	inv, err := imp.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	com := inv.Accounts[0].Items
	if it := find(com, "database:analytics"); it == nil || it.Data[0].SizeBytes != 0 || find(com, "database_user:pg_user") == nil {
		t.Errorf("items = %+v", com)
	}
	for _, part := range []string{
		"PostgreSQL's databases' sizes couldn't be read, so the room the copy is checked to have leaves them out: ",
		"Which hashes PostgreSQL keeps of its users' passwords couldn't be read, so the plan goes by the passwords Plesk keeps alone",
	} {
		if !slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool { return strings.HasPrefix(w.Message, part) }) {
			t.Errorf("no warning says %q: %+v", part, inv.Warnings)
		}
	}
}

// A PostgreSQL user whose password comes over only as an MD5 hash, salted
// with its name, is in the plan: its password stops working if the import
// names it otherwise.
func TestPostgresMD5(t *testing.T) {
	d := domain{id: 1, name: "example.com", htype: "none"}
	srv := &server{dbEngine: "mariadb", pgVersion: "16.2",
		subs:      []subscription{{id: 1, domain: "example.com", htype: "none", customer: "jdoe"}},
		domains:   []domain{d},
		byID:      map[int64]domain{1: d},
		databases: []database{{id: 1, name: "data", engine: "postgresql", domain: 1, server: 2, host: "localhost"}},
		dbUsers: []dbUser{
			{login: "kept_scram", db: 1},
			{login: "kept_md5", db: 1},
			{login: "plain_ascii", db: 1, pwType: "plain", password: "s3cret!"},
			{login: "plain_beyond", db: 1, pwType: "plain", password: "contraseña"},
			{login: "encrypted", db: 1, pwType: "sym", password: "$AES-128-CBC$Dw4NDAsKCQgHBgUEAwIBAA==$UJSt6hyYqu+jl5CmXKrh4s+ctW7fOeuCLG1gecfzs64="},
			{login: "crypt_only", db: 1, pwType: "crypt", password: "$6$salt$hash"},
			{login: "none", db: 1},
		},
		pgPasswords: map[string]string{"kept_scram": hashSCRAM, "kept_md5": hashMD5, "plain_beyond": hashMD5},
	}
	inv, _ := srv.inventory()
	if err := inv.Validate(); err != nil {
		t.Fatal(err)
	}
	said := map[string]string{}
	for _, w := range inv.Warnings {
		switch {
		case strings.Contains(w.Message, "comes over as an MD5 hash"):
			said[w.Item] = "md5"
		case strings.Contains(w.Message, "isn't kept in a form Racksail can carry over"):
			said[w.Item] = "new"
		}
	}
	want := map[string]string{"database_user:kept_md5": "md5", "database_user:plain_beyond": "md5", "database_user:crypt_only": "new", "database_user:none": "new"}
	if !maps.Equal(said, want) {
		t.Errorf("the plan says %v, want %v: %+v", said, want, inv.Warnings)
	}
}

// bigServer is a Plesk server with n subscriptions, each with a site and a
// subdomain, two databases with a user of each and one of both, mailboxes,
// a zone and an FTP user.
func bigServer(n int) *server {
	srv := &server{dbEngine: "mariadb", dbVersion: "10.11.6-MariaDB", byID: map[int64]domain{}, crons: map[string][]byte{}}
	for i := range n {
		id := int64(i*2 + 1)
		name := fmt.Sprintf("site%04d.example", i)
		login := fmt.Sprintf("site%04d", i)
		home := "/var/www/vhosts/" + name
		srv.subs = append(srv.subs, subscription{id: id, domain: name, htype: "vrt_hst", login: login, home: home, customer: "c" + login, contact: "Customer " + login})
		for _, d := range []domain{{id: id, name: name, htype: "vrt_hst", root: home + "/httpdocs", php: true},
			{id: id + 1, name: "blog." + name, parent: id, htype: "vrt_hst", root: home + "/blog." + name}} {
			srv.domains = append(srv.domains, d)
			srv.byID[d.id] = d
		}
		for j := range 2 {
			db := int64(i*2 + j + 1)
			dbName := fmt.Sprintf("%s_db%d", login, j)
			srv.databases = append(srv.databases, database{id: db, name: dbName, engine: "mysql", domain: id, server: 1, host: "localhost"})
			srv.dbUsers = append(srv.dbUsers, dbUser{login: dbName, db: db, pwType: "plain", password: "x"})
		}
		srv.dbUsers = append(srv.dbUsers, dbUser{login: login + "_all", domain: id, server: 1, serverType: "mysql", pwType: "plain", password: "x"})
		for j := range 3 {
			srv.mail = append(srv.mail, mailAccount{id: int64(i*3 + j + 1), name: fmt.Sprintf("box%d", j), domain: id, postbox: true, pwType: "plain", password: "x"})
		}
		srv.zones = append(srv.zones, zone{id: id, name: name, typ: "master", ttl: 86400})
		srv.ftp = append(srv.ftp, ftpUser{login: login + "_ftp", home: home + "/httpdocs", domain: id})
		srv.crons[login] = []byte("*/5 * * * * php " + home + "/httpdocs/cron.php\n")
	}
	return srv
}

// Making the inventory takes time in proportion to the server's size, not
// to its subscriptions times their databases and users: a server of 3000
// subscriptions, which that would take minutes, takes moments.
func TestLargeInventory(t *testing.T) {
	const n = 3000
	srv := bigServer(n)
	start := time.Now()
	inv, _ := srv.inventory()
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("the inventory took %s", took)
	}
	if len(inv.Accounts) != n {
		t.Fatalf("%d accounts", len(inv.Accounts))
	}
	for _, i := range []int{0, n / 2, n - 1} {
		a := inv.Accounts[i]
		login := fmt.Sprintf("site%04d", i)
		// Two sites, two databases, three users, a mail domain with three
		// mailboxes, a zone, a scheduled task and two SFTP users.
		if len(a.Items) != 15 || a.Account.Slug != login {
			t.Errorf("%s has %d items: %+v", a.Account.Slug, len(a.Items), a.Items)
		}
		if u := find(a.Items, "database_user:"+login+"_all"); u == nil || len(u.DatabaseUser.Grants) != 2 {
			t.Errorf("the user of both databases = %+v", u)
		}
		if c := find(a.Items, "cron_job:"+login+"-1"); c == nil || c.CronJob.Site != "site:site"+login[4:]+".example" {
			t.Errorf("the task = %+v", c)
		}
	}
	// The plan says only what it says of every subscription: check the
	// task's command, and the FTP user's folder.
	for _, w := range inv.Warnings {
		if !strings.Contains(w.Message, "check its command once it is imported") && !strings.Contains(w.Message, "used FTP, which Racksail doesn't serve") {
			t.Errorf("warning = %+v", w)
		}
	}
}

func BenchmarkInventory(b *testing.B) {
	for b.Loop() {
		srv := bigServer(2000)
		srv.inventory()
	}
}

// MariaDB before 10.4 and MySQL before 5.7 keep a database user's hash in
// Password, where it is read rather than made from the password Plesk
// keeps.
func TestHashesInPassword(t *testing.T) {
	const hash = "*0F2E8E1B0C6C4A1E3A2C5D6B7A8F9E0D1C2B3A4F"
	files := tree(t)
	var blank, kept strings.Builder
	for _, r := range source.ParseTSV(files["mysql/mysqlUsers.tsv"], 3) {
		h := r[2]
		if r[0] == "blog_user" {
			h = hash
		}
		blank.WriteString(r[0] + "\t" + r[1] + "\t\n")
		kept.WriteString(r[0] + "\t" + r[1] + "\t" + h + "\n")
	}
	files["mysql/version.tsv"] = []byte("10.3.39-MariaDB\n")
	files["mysql/mysqlUsers.tsv"] = []byte(blank.String())
	files["mysql/mysqlUsersPassword.tsv"] = []byte(kept.String())
	imp, _ := openTree(t, "192.0.2.53", files)
	ctx := context.Background()
	inv, err := imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var items []capabilities.ArchiveItem
	for _, a := range inv.Accounts {
		items = append(items, a.Items...)
	}
	if u := find(items, "database_user:wp_user"); u == nil || !slices.Equal(u.DatabaseUser.Hosts, []string{"127.0.0.1", "localhost"}) {
		t.Errorf("wp_user = %+v", u)
	}
	secrets, err := imp.Secrets(ctx, items)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range secrets {
		got[s.Item+" "+s.Name] = s.Value
	}
	if h := got["database_user:blog_user passwordHash"]; h != hash {
		t.Errorf("blog_user's hash = %q", h)
	}
	if h := got["database_user:wp_user passwordHash"]; h != "*B7B772FFE48A3D94B394E0F00371FFCD9B67D5E6" {
		t.Errorf("wp_user's hash = %q", h)
	}
}
