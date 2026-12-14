package cwp

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io/fs"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote/remotetest"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

const addr = "192.0.2.10"

func open(t *testing.T) (*Importer, *remotetest.Source) {
	t.Helper()
	env := remotetest.New(t)
	src := remotetest.Serve(t, addr, fixtures.CWP(), Queries)
	id := store.NewID("mig")
	s := env.Dial(t, src, id)
	settings := source.Settings{SSH: &source.SSHSettings{Host: addr, User: "root", HostKey: src.Fingerprint, Password: string(id) + "/ssh.password"}}
	imp, err := (func() (hooks.Importer, error) {
		s, _ := source.Lookup(Name)
		return s.Open(context.Background(), source.Env{Migration: id, Settings: settings, Session: env.Dial(t, src, id)})
	})()
	if err != nil {
		t.Fatal(err)
	}
	_ = s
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
	imp, src := open(t)
	inv, err := imp.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := inv.Validate(); err != nil {
		t.Fatalf("the inventory isn't valid: %v", err)
	}
	if inv.Source.Product != "cwp" || inv.Source.Version != "0.9.8.1184" || inv.Source.Hostname != "cwp.example.net" {
		t.Errorf("source = %+v", inv.Source)
	}
	var names []string
	for _, a := range inv.Accounts {
		names = append(names, a.Account.Slug)
	}
	if want := []string{"acme", "bluebird", "Old_User"}; !slices.Equal(names, want) {
		t.Fatalf("accounts = %v", names)
	}
	acme := inv.Accounts[0]
	if acme.Account.Plan != "plan:business" || acme.Account.Email != "jo@example.com" {
		t.Errorf("acme = %+v", acme.Account)
	}
	plan := find(inv.Items, "plan:business")
	if plan == nil || plan.Plan.Limits["mail.mailboxes"] != 50 || plan.Plan.Limits["web.sites"] != 16 || plan.Plan.Limits["web.disk"] != 10240<<20 {
		t.Errorf("plan = %+v", plan)
	}
	wp := find(acme.Items, "site:example.com")
	if wp == nil {
		t.Fatalf("no example.com site in %v", acme.Items)
	}
	if s := wp.Site; s.Runtime != "php" || s.RuntimeVersion != "8.1" || s.Htaccess || !slices.Equal(s.Aliases, []string{"www.example.com"}) ||
		!slices.Equal(s.Databases, []string{"database:acme_wp"}) || s.Certificate != "certificate:example.com" {
		t.Errorf("example.com = %+v", s)
	}
	shop := find(acme.Items, "site:shop.example.com")
	if shop == nil || !shop.Site.Htaccess || shop.Site.RuntimeVersion != "7.4" {
		t.Errorf("shop.example.com = %+v", shop)
	}
	if net := find(acme.Items, "site:example.net"); net == nil || net.Site.Runtime != "static" {
		t.Errorf("example.net = %+v", net)
	}
	if u := find(acme.Items, "database_user:acme_shop"); u == nil || len(u.DatabaseUser.Grants) != 1 ||
		!slices.Equal(u.DatabaseUser.Grants[0].Privileges, []string{"SELECT", "INSERT", "UPDATE", "DELETE"}) {
		t.Errorf("acme_shop's user = %+v", u)
	}
	if u := find(acme.Items, "database_user:acme_wp"); u == nil || !slices.Equal(u.DatabaseUser.Hosts, []string{"localhost", "%"}) ||
		u.DatabaseUser.Grants[0].Privileges[0] != "ALL" {
		t.Errorf("acme_wp's user = %+v", u)
	}
	if d := find(acme.Items, "mail_domain:example.com"); d == nil || d.MailDomain.CatchAll != "jo@example.com" {
		t.Errorf("mail domain = %+v", d)
	}
	if a := find(acme.Items, "mail_alias:billing@example.com"); a == nil || !slices.Equal(a.MailAlias.Destinations, []string{"accounts@outside.example", "jo@example.com"}) {
		t.Errorf("forwarder = %+v", a)
	}
	if find(acme.Items, "mail_alias:jo@example.com") != nil {
		t.Error("a mailbox's alias to itself came over as an alias")
	}
	if r := find(acme.Items, "autoresponder:sales@example.com"); r == nil || !strings.Contains(r.Autoresponder.Body, "\n") || r.Autoresponder.End.Year() != 2030 {
		t.Errorf("automatic reply = %+v", r)
	}
	z := find(acme.Items, "dns_zone:example.com")
	if z == nil || z.DNSZone.TTL == 0 {
		t.Fatalf("zone = %+v", z)
	}
	types := map[string]bool{}
	for _, r := range z.DNSZone.Records {
		types[string(r.Type)] = true
	}
	for _, want := range []string{"A", "CNAME", "MX", "TXT", "SRV", "CAA"} {
		if !types[want] {
			t.Errorf("the zone has no %s record: %+v", want, z.DNSZone.Records)
		}
	}
	if types["NS"] || types["SOA"] {
		t.Errorf("the zone kept the apex's NS or SOA: %+v", z.DNSZone.Records)
	}
	var crons []string
	for _, it := range acme.Items {
		if it.Type == capabilities.ItemCronJob {
			crons = append(crons, it.CronJob.Schedule+"|"+it.CronJob.Site)
		}
	}
	if !slices.Equal(crons, []string{"*/15 * * * *|site:example.com", "0 0 * * *|"}) {
		t.Errorf("cron jobs = %v", crons)
	}
	if u := find(acme.Items, "sftp_user:designer@example.com"); u == nil || u.SFTPUser.Home != "public_html" {
		t.Errorf("FTP user = %+v", u)
	}
	warned := func(part string) bool {
		return slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool { return strings.Contains(w.Message, part) })
	}
	for _, part := range []string{"hello@bluebird.example.org's password hash", "Apache-compatible stack", "upload_max_filesize 64M", "@reboot", "MAILTO", "HINFO", "SFTP"} {
		if !warned(part) {
			t.Errorf("no warning mentions %q: %+v", part, inv.Warnings)
		}
	}
	if rep := imp.Htaccess()["site:shop.example.com"]; !rep.Apache || len(rep.Lines) == 0 {
		t.Errorf("shop's .htaccess = %+v", rep)
	}
	// Reading changed nothing: every command was one that only reads.
	for _, argv := range src.Sim.Ran() {
		if err := checkReadOnly(argv); err != nil {
			t.Errorf("%v: %v", argv, err)
		}
	}
}

func checkReadOnly(argv []string) error {
	_, err := json.Marshal(argv)
	if err != nil {
		return err
	}
	switch argv[0] {
	case "/usr/bin/tee", "/usr/sbin/rndc":
		return errAgainst(argv)
	}
	return nil
}

type writeErr struct{ argv []string }

func (e writeErr) Error() string { return "writes on the source: " + strings.Join(e.argv, " ") }

func errAgainst(argv []string) error { return writeErr{argv} }

func TestTransfersAndSecrets(t *testing.T) {
	imp, _ := open(t)
	ctx := context.Background()
	inv, err := imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	items := inv.Accounts[0].Items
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
	if tr := byItem["site:example.com"]; tr.Path != "/home/acme/public_html" || !slices.Equal(tr.Exclude, []string{"/shop/"}) || tr.As != "acme" {
		t.Errorf("example.com's transfer = %+v", tr)
	}
	if tr := byItem["mailbox:jo@example.com"]; tr.As != "" {
		t.Errorf("jo's mail is read as %q rather than as root, as the mail server keeps it", tr.As)
	}
	if tr := byItem["database:acme_wp"]; tr.Method != hooks.TransferDump || tr.Command[len(tr.Command)-1] != "acme_wp" {
		t.Errorf("acme_wp's transfer = %+v", tr)
	}
	if tr := byItem["mailbox:jo@example.com"]; tr.Path != "/var/vmail/example.com/jo" {
		t.Errorf("jo's transfer = %+v", tr)
	}
	secrets, err := imp.Secrets(ctx, items)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range secrets {
		got[s.Item+" "+s.Name] = s.Value
	}
	if h := got["mailbox:jo@example.com passwordHash"]; !strings.HasPrefix(h, "{SHA512-CRYPT}$6$") {
		t.Errorf("jo's hash = %q", h)
	}
	if h := got["mailbox:sales@example.com passwordHash"]; !strings.HasPrefix(h, "{MD5-CRYPT}$1$") {
		t.Errorf("sales's hash = %q", h)
	}
	if h := got["database_user:acme_wp passwordHash"]; h != "*6C8989366EAF75BB670AD8EA7A7FC1176A95CEF4" {
		t.Errorf("acme_wp's hash = %q", h)
	}
	if h := got["sftp_user:designer@example.com passwordHash"]; !strings.HasPrefix(h, "{SHA512-CRYPT}") {
		t.Errorf("the FTP user's hash = %q", h)
	}
	if k := got["certificate:example.com key"]; !strings.Contains(k, "PRIVATE KEY") {
		t.Errorf("the certificate's key = %q", k)
	}
}

// A scan reads the server once: the transfers it asks for, to say what
// can't be copied, take what it read. Those a copy asks for later, and
// the secrets, read the server as it is then.
func TestScanReadsOnce(t *testing.T) {
	imp, src := open(t)
	ctx := context.Background()
	reads := func() int {
		n := 0
		for _, argv := range src.Sim.Ran() {
			if slices.Contains(argv, Queries["accounts"]) {
				n++
			}
		}
		return n
	}
	inv, err := imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	items := inv.Accounts[0].Items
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

// An account that has its site's directory lead to root's files after the
// source was read, between the transfers and the copy, finds nothing of
// them among its files: the copy reads as the account's own user.
func TestLinkMadeAfterTransfers(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.12", fixtures.CWP(), Queries)
	id := store.ID("mig_01h455vb4pex5vsknk084sn03a")
	settings := source.Settings{SSH: &source.SSHSettings{Host: "192.0.2.12", User: "root", HostKey: src.Fingerprint, Password: string(id) + "/ssh.password"}}
	s := env.Dial(t, src, id)
	imp := &Importer{env: source.Env{Migration: id, Settings: settings, Session: s}, s: s}
	inv, err := imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ts, err := imp.Transfers(ctx, inv.Accounts[0].Items)
	if err != nil {
		t.Fatal(err)
	}
	var site hooks.ImportTransfer
	for _, tr := range ts {
		if tr.Item == "site:example.com" {
			site = tr
		}
	}
	if site.Path != "/home/acme/public_html" || site.As != "acme" {
		t.Fatalf("the site's transfer = %+v", site)
	}
	// acme replaces public_html with a link to root's home, which a copy
	// read as root would follow.
	src.Sim.Links = map[string]string{"/home/acme/public_html": "/root"}
	files := env.Machine.Backend().Files
	for _, dir := range []string{"/srv", "/srv/racksail", remote.StagingRoot} {
		if _, err := files.Stat(ctx, dir); err != nil {
			if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	dest := remote.StagingDir(id) + "/acme/site/files"
	if _, err := s.Pull(ctx, site.As, site.Path, dest, true, site.Exclude, 0, 1<<20); err == nil {
		t.Error("the copy of a site leading to root's home worked")
	}
	if _, err := files.Stat(ctx, dest+"/.my.cnf"); err == nil {
		t.Fatal("root's MySQL password came over among acme's files")
	}
	// So does a subdomain's directory acme replaces on the way.
	src.Sim.Links = map[string]string{"/home/acme/public_html/shop": "/root"}
	if _, err := s.Pull(ctx, site.As, "/home/acme/public_html/shop", dest, true, nil, 0, 1<<20); err == nil {
		t.Error("the copy of a subdomain leading to root's home worked")
	}
	if _, err := files.Stat(ctx, dest+"/.my.cnf"); err == nil {
		t.Fatal("root's MySQL password came over among acme's files")
	}
}

// An FTP user comes over as an SFTP user kept to the folder of the
// account's files it was kept to, and the plan says which, and whether it
// brings its password; one kept outside the account's files stays behind.
func TestFTPUsers(t *testing.T) {
	files := remote.MemFS{}
	err := fs.WalkDir(fixtures.CWP(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files[p], err = fs.ReadFile(fixtures.CWP(), p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	files["files/etc/pure-ftpd/pureftpd.passwd"] = append(files["files/etc/pure-ftpd/pureftpd.passwd"],
		"web@example.com:5f4dcc3b5aa765d61d8327deb882cf99:1001:1001::/home/acme/./::::::::::::\n"+
			"stray@example.com:$6$s$h:1001:1001::/srv/elsewhere/./::::::::::::\n"...)
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.13", files, Queries)
	id := store.NewID("mig")
	s, _ := source.Lookup(Name)
	imp, err := s.Open(context.Background(), source.Env{Migration: id, Session: env.Dial(t, src, id),
		Settings: source.Settings{SSH: &source.SSHSettings{Host: "192.0.2.13", User: "root", HostKey: src.Fingerprint}}})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := imp.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	acme := inv.Accounts[0]
	if u := find(acme.Items, "sftp_user:web@example.com"); u == nil || u.SFTPUser.Home != "" {
		t.Errorf("the user kept to the account's files = %+v", u)
	}
	if find(acme.Items, "sftp_user:stray@example.com") != nil {
		t.Error("the user kept outside the account's files came over")
	}
	for item, want := range map[string]string{
		"sftp_user:designer@example.com": "designer@example.com used FTP, which Racksail doesn't serve, so it comes over as an SFTP user kept to the folder public_html of the account's files, " +
			"with the password it has there; the sites' files are in folders of their own here, so check that it reaches what it should",
		"sftp_user:web@example.com": "web@example.com used FTP, which Racksail doesn't serve, so it comes over as an SFTP user kept to the account's files, " +
			"without a password, as Pure-FTPd keeps its own in a form Racksail can't carry over, so give it one here; the sites' files are in folders of their own here, so check that it reaches what it should",
		"": "The FTP user stray@example.com is kept to /srv/elsewhere, outside acme's files, so it doesn't come over",
	} {
		if !slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool { return w.Item == item && w.Message == want }) {
			t.Errorf("no warning of %q says %q: %+v", item, want, inv.Warnings)
		}
	}
}

// A server without CWP is told apart before anything else is read.
func TestNotCWP(t *testing.T) {
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.11", fixtures.Generic(), nil)
	id := store.NewID("mig")
	s, _ := source.Lookup(Name)
	imp, err := s.Open(context.Background(), source.Env{Migration: id, Settings: source.Settings{SSH: &source.SSHSettings{Host: "192.0.2.11", User: "root"}}, Session: env.Dial(t, src, id)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := imp.Scan(context.Background()); !ErrNotCWP.Is(err) {
		t.Fatalf("scan = %v", err)
	}
	_ = remote.User
}

// A CWP release that keeps no version file is told apart by the script
// its version is checked with, and its plan names no version.
func TestCWPWithoutVersionFile(t *testing.T) {
	files := changed(t, map[string]string{"files" + VersionScript: "#!/bin/sh\n"})
	delete(files, "files"+VersionFile)
	imp, _ := openOn(t, "192.0.2.19", files, Queries)
	inv, err := imp.Scan(context.Background())
	if err != nil {
		t.Fatalf("a scan of CWP without %s = %v", VersionFile, err)
	}
	if inv.Source.Product != Name || inv.Source.Version != "" || len(inv.Accounts) == 0 {
		t.Errorf("the scan found %+v with %d accounts", inv.Source, len(inv.Accounts))
	}
}

// changed is the CWP fixture with some of its files replaced or added, by
// their paths in the fixture.
func changed(t *testing.T, files map[string]string) remote.MemFS {
	t.Helper()
	out := remote.MemFS{}
	err := fs.WalkDir(fixtures.CWP(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		out[p], err = fs.ReadFile(fixtures.CWP(), p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for p, data := range files {
		out[p] = []byte(data)
	}
	return out
}

// openOn opens the importer on a server of files, reached at addr, which
// answers queries.
func openOn(t *testing.T, addr string, files fs.FS, queries map[string]string) (*Importer, *remotetest.Source) {
	t.Helper()
	env := remotetest.New(t)
	src := remotetest.Serve(t, addr, files, queries)
	id := store.NewID("mig")
	s, _ := source.Lookup(Name)
	imp, err := s.Open(context.Background(), source.Env{Migration: id, Session: env.Dial(t, src, id),
		Settings: source.Settings{SSH: &source.SSHSettings{Host: addr, User: "root", HostKey: src.Fingerprint}}})
	if err != nil {
		t.Fatal(err)
	}
	return imp.(*Importer), src
}

// cwpTables are the columns of CWP's own tables the importer reads, as
// CWP's installer creates them from its root_cwp.sql and postfix.sql.
var cwpTables = map[string][]string{
	"root_cwp.user":       {"id", "username", "domain", "ip_address", "email", "setup_date", "package", "backup", "reseller", "last_access", "bandwidth"},
	"root_cwp.domains":    {"id", "domain", "user", "path", "setup_time"},
	"root_cwp.subdomains": {"id", "subdomain", "domain", "user", "path", "setup_time"},
	"root_cwp.packages": {"id", "package_name", "disk_quota", "bandwidth", "ftp_accounts", "email_accounts", "email_lists", "databases", "sub_domains",
		"parked_domains", "addons_domains", "hourly_emails", "reseller", "accounts", "cgroups", "nproc", "apache_nproc", "inode", "nofile"},
	"postfix.domain": {"domain", "description", "aliases", "mailboxes", "maxquota", "quota", "transport", "backupmx", "created", "modified", "active"},
	"postfix.mailbox": {"username", "password", "name", "maildir", "quota", "local_part", "domain", "uid", "gid", "created", "modified", "active",
		"phone", "email_other", "token", "token_validity"},
	"postfix.alias": {"address", "goto", "domain", "created", "modified", "active"},
	"postfix.vacation": {"email", "subject", "body", "cache", "domain", "created", "active", "start_date", "end_date", "send_date_range", "interval",
		"fromname", "charset", "username"},
}

// sqlWords are the words of the queries that name no column.
var sqlWords = []string{"select", "from", "left", "join", "on", "where", "and", "or", "order", "by", "as", "asc", "desc", "is", "not", "null"}

// queryColumns lists the tables a query reads, by the names it calls them,
// and the columns it names, as table.column for those it qualifies.
func queryColumns(q string) (tables map[string]string, cols []string) {
	words := strings.FieldsFunc(q, func(r rune) bool {
		return !(r == '_' || r == '.' || r == '`' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
	})
	tables = map[string]string{}
	for i, w := range words {
		low := strings.ToLower(w)
		if low != "from" && low != "join" || i+1 >= len(words) {
			continue
		}
		table := words[i+1]
		tables[table] = table
		if i+2 < len(words) && !slices.Contains(sqlWords, strings.ToLower(words[i+2])) {
			tables[words[i+2]] = table
		}
	}
	for _, w := range words {
		w = strings.Trim(w, "`")
		if _, ok := tables[w]; ok || w == "" || w[0] >= '0' && w[0] <= '9' || slices.Contains(sqlWords, strings.ToLower(w)) {
			continue
		}
		cols = append(cols, w)
	}
	return tables, cols
}

// Every query of CWP's own tables names columns those tables have, so none
// fails on a CWP server, as one naming postfixadmin's activefrom did: CWP's
// vacation table has start_date and end_date.
func TestQueriesNameCWPColumns(t *testing.T) {
	checked := 0
	for name, q := range Queries {
		tables, cols := queryColumns(q)
		var mine []string
		for _, table := range tables {
			if _, ok := cwpTables[table]; ok {
				mine = append(mine, table)
			}
		}
		if len(mine) == 0 {
			continue
		}
		checked++
		for _, c := range cols {
			table := mine[0]
			if as, col, ok := strings.Cut(c, "."); ok {
				table, c = tables[as], col
			} else if len(slices.Compact(slices.Sorted(slices.Values(mine)))) > 1 {
				t.Errorf("the %s query names %s without saying of which table", name, c)
				continue
			}
			if !slices.Contains(cwpTables[table], c) {
				t.Errorf("the %s query names %s, which CWP's %s doesn't have: %s", name, c, table, q)
			}
		}
	}
	if checked < 8 {
		t.Errorf("only %d queries read CWP's own tables", checked)
	}
}

// An automatic reply comes over with the dates CWP keeps for it only when
// it is set to reply between them; otherwise it replies while it is on,
// and the dates are CWP's defaults.
func TestAutoresponderDates(t *testing.T) {
	files := changed(t, map[string]string{"mysql/autoresponders.tsv": "" +
		"jo@example.com\tAway\tBack on Monday.\t2000-01-01 00:00:00\t2000-01-01 00:00:00\t0\n" +
		"sales@example.com\tThanks for writing\tWe got your message.\\nThe sales team\t2024-01-01 00:00:00\t2030-01-01 00:00:00\t1\n"})
	imp, _ := openOn(t, "192.0.2.14", files, Queries)
	inv, err := imp.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	acme := inv.Accounts[0]
	if r := find(acme.Items, "autoresponder:jo@example.com"); r == nil || !r.Autoresponder.Start.IsZero() || !r.Autoresponder.End.IsZero() ||
		r.Autoresponder.Body != "Back on Monday." {
		t.Errorf("jo's reply = %+v", r)
	}
	if r := find(acme.Items, "autoresponder:sales@example.com"); r == nil || r.Autoresponder.Start.Year() != 2024 || r.Autoresponder.End.Year() != 2030 ||
		r.Autoresponder.Body != "We got your message.\nThe sales team" {
		t.Errorf("sales's reply = %+v", r)
	}
}

// MariaDB before 10.4, as CentOS 7 and AlmaLinux 8 ship it, keeps a
// database user's hash in mysql.user's Password and leaves
// authentication_string empty, so the users come over with the hashes
// from there and keep signing the sites in.
func TestDatabaseHashesOnOlderMariaDB(t *testing.T) {
	files := changed(t, map[string]string{
		"mysql/version.tsv": "10.3.39-MariaDB\n",
		"mysql/databaseUsers.tsv": "acme_shop\tlocalhost\t\nacme_wp\tlocalhost\t\nacme_wp\t%\t\nbluebird_site\tlocalhost\t\n" +
			"root\tlocalhost\t\n",
		"mysql/databaseUsersPassword.tsv": "acme_shop\tlocalhost\t*0F2E8E1B0C6C4A1E3A2C5D6B7A8F9E0D1C2B3A4F\n" +
			"acme_wp\tlocalhost\t*6C8989366EAF75BB670AD8EA7A7FC1176A95CEF4\nacme_wp\t%\t*6C8989366EAF75BB670AD8EA7A7FC1176A95CEF4\n" +
			"bluebird_site\tlocalhost\t\nroot\tlocalhost\t*81F5E21E35407D884A6CD4A731AEBFB6AF209E1B\n",
	})
	imp, _ := openOn(t, "192.0.2.15", files, Queries)
	ctx := context.Background()
	inv, err := imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	secrets, err := imp.Secrets(ctx, inv.Accounts[0].Items)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range secrets {
		got[s.Item+" "+s.Name] = s.Value
	}
	for user, want := range map[string]string{"acme_wp": "*6C8989366EAF75BB670AD8EA7A7FC1176A95CEF4", "acme_shop": "*0F2E8E1B0C6C4A1E3A2C5D6B7A8F9E0D1C2B3A4F"} {
		if h := got["database_user:"+user+" passwordHash"]; h != want {
			t.Errorf("%s's hash = %q, want %q", user, h, want)
		}
	}
	for version, want := range map[string]string{
		"5.5.68-MariaDB": "databaseUsersPassword", "10.3.39-MariaDB": "databaseUsersPassword", "10.4.31-MariaDB": "databaseUsers",
		"10.11.6-MariaDB": "databaseUsers", "5.6.51": "databaseUsersPassword", "5.7.44": "databaseUsers", "8.0.36": "databaseUsers", "": "databaseUsers",
	} {
		if got := usersQuery(version); got != want {
			t.Errorf("on %q the users are read with %s, want %s", version, got, want)
		}
	}
}

// A certificate comes over with the authorities that signed it, which CWP
// keeps in a bundle beside it, as its vhost's SSLCertificateChainFile, so
// the site serves the chain browsers need here too.
func TestCertificateChain(t *testing.T) {
	root := issue(t, "Racksail Test Root", true, nil)
	mid := issue(t, "Racksail Test CA", true, root)
	leaf := issue(t, "example.net", false, mid)
	pkcs8, err := x509.MarshalPKCS8PrivateKey(leaf.key)
	if err != nil {
		t.Fatal(err)
	}
	files := changed(t, map[string]string{
		"files/etc/pki/tls/certs/example.net.cert":   leaf.pem,
		"files/etc/pki/tls/certs/example.net.bundle": mid.pem + root.pem,
		"files/etc/pki/tls/private/example.net.key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})),
	})
	imp, _ := openOn(t, "192.0.2.16", files, Queries)
	ctx := context.Background()
	inv, err := imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	items := inv.Accounts[0].Items
	if find(items, "certificate:example.net") == nil {
		t.Fatal("example.net's certificate isn't in the scan")
	}
	secrets, err := imp.Secrets(ctx, items)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range secrets {
		got[s.Item+" "+s.Name] = s.Value
	}
	if c := got["certificate:example.net chain"]; c != leaf.pem+mid.pem {
		t.Errorf("example.net's chain is\n%s", c)
	}
	if k := got["certificate:example.net key"]; !strings.Contains(k, "PRIVATE KEY") {
		t.Errorf("example.net's key = %q", k)
	}
}

// Queries ask for UTF-8, as the dumps do. The mysql client otherwise talks
// in the character set it was built with or the one of the shell's
// locale, latin1 when SSH runs it without one, and CWP keeps mailboxes'
// names and automatic replies in utf8 columns: a name the server couldn't
// write in latin1 came as question marks, and one it could came as bytes
// that aren't UTF-8, which kept the mailbox with all its mail from coming
// over.
func TestQueriesAskForUTF8(t *testing.T) {
	imp, src := open(t)
	if _, err := imp.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, argv := range src.Sim.Ran() {
		if argv[0] != mysqlBin {
			continue
		}
		n++
		if !slices.Contains(argv, "--default-character-set=utf8mb4") {
			t.Errorf("%q asks for no character set", argv)
		}
	}
	if n == 0 {
		t.Error("the scan ran no query")
	}
}

// Mail domains and mailboxes CWP has turned off come over receiving mail
// with what they keep, and the plan says so, rather than staying behind
// unmentioned with all their mail.
func TestMailTurnedOff(t *testing.T) {
	for name, q := range map[string]string{"mailDomains": Queries["mailDomains"], "mailboxes": Queries["mailboxes"]} {
		if strings.Contains(q, "WHERE") {
			t.Errorf("the %s query leaves rows out: %s", name, q)
		}
	}
	files := changed(t, map[string]string{
		"mysql/mailDomains.tsv": "bluebird.example.org\t0\nexample.com\t1\n",
		"mysql/mailboxes.tsv": "" +
			"hello@bluebird.example.org\tnot-a-hash\tHello\tbluebird.example.org/hello/\t0\tbluebird.example.org\t1\n" +
			"jo@example.com\t$6$cwpsalt1$Pn5vUb62DK5Z69lP994oVV/fxMIqO5U3J6iGtLKk30gbF7/t0v0l1WXkQcRQ.df01Ex3Ejgs2RxM9YU3J/lP80\tJo Example\texample.com/jo/\t1073741824\texample.com\t1\n" +
			"sales@example.com\t$1$cwpsalt2$gGPBA94Hj/TESkhVd7J6g/\tSales team\texample.com/sales/\t0\texample.com\t0\n",
	})
	imp, _ := openOn(t, "192.0.2.17", files, Queries)
	inv, err := imp.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if find(inv.Accounts[0].Items, "mailbox:sales@example.com") == nil || find(inv.Accounts[1].Items, "mail_domain:bluebird.example.org") == nil ||
		find(inv.Accounts[1].Items, "mailbox:hello@bluebird.example.org") == nil {
		t.Errorf("the mail CWP turned off didn't come over: %+v", inv.Accounts[:2])
	}
	for _, key := range []string{"mailbox:sales@example.com", "mail_domain:bluebird.example.org"} {
		if !slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
			return w.Item == key && strings.Contains(w.Message, "turned off") && strings.Contains(w.Message, "receiving mail")
		}) {
			t.Errorf("no warning says %s was turned off: %+v", key, inv.Warnings)
		}
	}
	if slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
		return w.Item == "mailbox:jo@example.com" && strings.Contains(w.Message, "turned off")
	}) {
		t.Error("a mailbox CWP kept on was said to be turned off")
	}
}

// A mailbox whose Maildir isn't there, as before mail first comes to it,
// comes over without mail, and nothing asks to copy what isn't there.
func TestMailboxWithoutMaildir(t *testing.T) {
	boxes, err := fs.ReadFile(fixtures.CWP(), "mysql/mailboxes.tsv")
	if err != nil {
		t.Fatal(err)
	}
	files := changed(t, map[string]string{
		"mysql/mailboxes.tsv": string(boxes) + "noreply@example.com\t$1$cwpsalt3$gGPBA94Hj/TESkhVd7J6g/\tWebsite\texample.com/noreply/\t0\texample.com\t1\n",
	})
	imp, _ := openOn(t, "192.0.2.18", files, Queries)
	ctx := context.Background()
	inv, err := imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	items := inv.Accounts[0].Items
	box := find(items, "mailbox:noreply@example.com")
	if box == nil {
		t.Fatal("noreply@example.com isn't in the scan")
	}
	if _, has := box.DataNamed("mail"); has {
		t.Errorf("noreply@example.com has mail to copy: %+v", box.Data)
	}
	if jo := find(items, "mailbox:jo@example.com"); jo == nil || len(jo.Data) != 1 {
		t.Errorf("jo's mailbox = %+v", jo)
	}
	if !slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
		return w.Item == "mailbox:noreply@example.com" && strings.Contains(w.Message, "/var/vmail/example.com/noreply")
	}) {
		t.Errorf("no warning says noreply@example.com has no Maildir: %+v", inv.Warnings)
	}
	ts, err := imp.Transfers(ctx, items)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(ts, func(tr hooks.ImportTransfer) bool { return tr.Item == "mailbox:noreply@example.com" }) {
		t.Errorf("the transfers copy noreply@example.com's mail: %+v", ts)
	}
}

// What belongs to no account doesn't come over, and the plan says so
// rather than leaving it behind unmentioned: a database root made by
// hand, without an account's name and an underscore before its own, the
// user a site signs in to an account's database with that has no such
// name either, and a mail domain whose web domain is gone. MariaDB's and
// CWP's own databases and users, and databases without tables, go
// unmentioned.
func TestWhatBelongsToNoAccount(t *testing.T) {
	read := func(p string) string {
		data, err := fs.ReadFile(fixtures.CWP(), p)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	all := strings.Repeat("\tY", 19) + "\n"
	files := changed(t, map[string]string{
		"mysql/databases.tsv": read("mysql/databases.tsv") + "wordpress\tutf8mb4\ntest\tlatin1\noauthv2\tutf8\nroundcube\tutf8\nsys\tutf8mb4\n",
		"mysql/databaseSizes.tsv": read("mysql/databaseSizes.tsv") + "wordpress\t2097152\noauthv2\t16384\nroundcube\t425984\nsys\t16384\n" +
			"mysql\t2424832\nroot_cwp\t163840\npostfix\t98304\n",
		"mysql/databaseUsers.tsv": read("mysql/databaseUsers.tsv") + "roundcube\tlocalhost\t*0F2E8E1B0C6C4A1E3A2C5D6B7A8F9E0D1C2B3A4F\n" +
			"wpuser\tlocalhost\t*6C8989366EAF75BB670AD8EA7A7FC1176A95CEF4\n",
		"mysql/databaseGrants.tsv": read("mysql/databaseGrants.tsv") + "roundcube\tlocalhost\troundcube" + all + "wpuser\tlocalhost\tacme\\_wp" + all,
		"mysql/mailDomains.tsv":    read("mysql/mailDomains.tsv") + "gone.racksail.com\t1\n",
		"mysql/mailboxes.tsv": read("mysql/mailboxes.tsv") +
			"info@gone.racksail.com\t$1$cwpsalt4$gGPBA94Hj/TESkhVd7J6g/\tInfo\tgone.racksail.com/info/\t0\tgone.racksail.com\t1\n",
	})
	imp, _ := openOn(t, "192.0.2.19", files, Queries)
	inv, err := imp.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	for _, w := range inv.Warnings {
		if strings.Contains(w.Message, "belongs to no account") {
			said = append(said, w.Message)
		}
	}
	for _, want := range []string{"The database wordpress ", "The database user wpuser has grants on acme_wp ", "The mail domain gone.racksail.com "} {
		if !slices.ContainsFunc(said, func(m string) bool { return strings.HasPrefix(m, want) }) {
			t.Errorf("no warning starts %q: %q", want, said)
		}
	}
	if len(said) != 3 {
		t.Errorf("the warnings of what belongs to no account are %q", said)
	}
}

// A mailbox that forwards its mail, which CWP keeps as an alias of the
// mailbox's own address, has the plan say the forward doesn't come over,
// rather than come over as an alias the import leaves out, since the
// address is a mailbox here. The address postfixadmin's automatic
// replies go through is no forward.
func TestMailboxForwards(t *testing.T) {
	aliases, err := fs.ReadFile(fixtures.CWP(), "mysql/aliases.tsv")
	if err != nil {
		t.Fatal(err)
	}
	files := changed(t, map[string]string{"mysql/aliases.tsv": strings.Replace(string(aliases),
		"jo@example.com\tjo@example.com\texample.com\n", "jo@example.com\tjo@example.com,jo.doe@racksail.com\texample.com\n"+
			"sales@example.com\tsales#example.com@autoreply.racksail.com,sales@example.com\texample.com\n", 1)})
	imp, _ := openOn(t, "192.0.2.20", files, Queries)
	inv, err := imp.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	acme := inv.Accounts[0]
	for _, key := range []string{"mail_alias:jo@example.com", "mail_alias:sales@example.com"} {
		if a := find(acme.Items, key); a != nil {
			t.Errorf("%s came over: %+v", key, a.MailAlias)
		}
	}
	if !slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
		return w.Item == "mailbox:jo@example.com" && strings.Contains(w.Message, "jo.doe@racksail.com") && strings.Contains(w.Message, "doesn't come over")
	}) {
		t.Errorf("no warning says jo's forward doesn't come over: %+v", inv.Warnings)
	}
	if slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool { return strings.Contains(w.Message, "autoreply") }) {
		t.Errorf("a warning names the automatic replies' address: %+v", inv.Warnings)
	}
	if a := find(acme.Items, "mail_alias:billing@example.com"); a == nil {
		t.Error("the forwarder billing@example.com didn't come over")
	}
}

// On a CWP server without Apache's virtual hosts, as one that serves its
// sites with Nginx alone may be, the plan says what the sites come over
// without: the aliases those name, such as www, and the PHP versions of
// their handlers, the server's own PHP taking theirs. It said the PHP
// versions came from CWP's tables, which keep none, and nothing of the
// aliases.
func TestNoApacheVirtualHosts(t *testing.T) {
	files := changed(t, nil)
	for p := range files {
		if strings.HasPrefix(p, "files/usr/local/apache/") {
			delete(files, p)
		}
	}
	imp, _ := openOn(t, "192.0.2.21", files, Queries)
	inv, err := imp.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wp := find(inv.Accounts[0].Items, "site:example.com")
	if wp == nil || len(wp.Site.Aliases) != 0 || wp.Site.RuntimeVersion != "7.4" {
		t.Fatalf("example.com = %+v", wp)
	}
	if !slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
		return strings.Contains(w.Message, "/usr/local/apache/conf.d/vhosts") && strings.Contains(w.Message, "without the aliases") &&
			strings.Contains(w.Message, "the server's own PHP")
	}) {
		t.Errorf("no warning says what the sites come over without: %+v", inv.Warnings)
	}
}

// A du that doesn't finish, as one ended by the time a command has on a
// server with much mail, leaves the Maildirs it didn't get to unsized,
// and those still come over with their mail: only a Maildir du finished
// without finding comes over empty.
func TestMailWhenDuDoesntFinish(t *testing.T) {
	imp, src := openOn(t, "192.0.2.22", fixtures.CWP(), Queries)
	exec := src.Sim.Exec
	src.Sim.Exec = func(argv []string, stdin []byte) (remote.SimOutput, bool) {
		if strings.HasSuffix(argv[0], "/du") {
			// ssh ended by the time limit before du printed a line.
			return remote.SimOutput{Code: -1}, true
		}
		if exec == nil {
			return remote.SimOutput{}, false
		}
		return exec(argv, stdin)
	}
	ctx := context.Background()
	inv, err := imp.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	items := inv.Accounts[0].Items
	jo := find(items, "mailbox:jo@example.com")
	if jo == nil {
		t.Fatal("jo@example.com isn't in the scan")
	}
	if _, has := jo.DataNamed("mail"); !has {
		t.Errorf("jo@example.com has no mail to copy: %+v", jo.Data)
	}
	if slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool { return strings.Contains(w.Message, "comes over empty") }) {
		t.Errorf("a warning says a mailbox comes over empty: %+v", inv.Warnings)
	}
	ts, err := imp.Transfers(ctx, items)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(ts, func(tr hooks.ImportTransfer) bool { return tr.Item == "mailbox:jo@example.com" && tr.Data == "mail" }) {
		t.Errorf("the transfers leave jo@example.com's mail behind: %+v", ts)
	}
}

// An answer that fills what is kept of it fails rather than coming back
// without its last rows, and accounts too many to read are no sign the
// server isn't CWP.
func TestAnswerCutShort(t *testing.T) {
	defer func(n int) { queryOutput = n }(queryOutput)
	queryOutput = 64
	imp, _ := open(t)
	if _, err := imp.Scan(context.Background()); !errors.Is(err, remote.ErrOutputCut) || ErrNotCWP.Is(err) || !strings.Contains(err.Error(), "accounts") {
		t.Errorf("scan = %v", err)
	}
}
