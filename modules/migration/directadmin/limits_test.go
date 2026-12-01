package directadmin

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration/directadmin"
)

// A scan reads only the files whose settings it uses, each once: the zones
// of the domains and their pointers, the messages of the automatic replies
// of mailboxes that come over, a reseller's packages and the sites'
// WordPress settings and .htaccess files.
func TestReadsOnlyWhatItUses(t *testing.T) {
	files := fixtureFiles(t)
	unused := map[string]string{
		// The zone of a domain the account no longer points here.
		"backup/example.com/old.example.db": "$TTL 3600\n",
		// A message with no autoresponder, and one whose mailbox is gone.
		"backup/example.com/email/reply/gone.msg":  "Subject: Gone\n\nGone.\n",
		"backup/example.com/email/reply/ghost.msg": "Subject: Away\n\nAway.\n",
		// The settings of a database without a dump.
		"backup/acme_old.conf": "accesshosts=0=localhost\n",
		// A package, which a user doesn't sell.
		"backup/packages/bronze.pkg": "quota=1\n",
		// An .htaccess deeper than a translation reads.
		"domains/example.com/public_html/a/b/c/d/.htaccess": "Options -Indexes\n",
	}
	for p, body := range unused {
		files[p] = body
	}
	files["backup/example.com/email/autoresponder.conf"] += "ghost:cc=\n"
	var asked []string
	b := readFiles(files, &asked)
	for p := range unused {
		if slices.Contains(asked, p) {
			t.Errorf("%s was read", p)
		}
	}
	for _, p := range []string{
		userConf, crontabConf, "backup/example.com/domain.conf", "backup/acme_wp.conf", "backup/example.com/domain.cert.combined",
		"backup/example.com/example.com.db", "backup/example.com/example.net.db", "backup/acme.example/acme.example.db",
		"backup/example.com/email/reply/info.msg", "backup/example.com/email/reply/sales.msg",
		"domains/example.com/public_html/wp-config.php", "domains/example.com/public_html/.htaccess", "domains/example.com/public_html/shop/.htaccess",
	} {
		if n := countOf(asked, p); n != 1 {
			t.Errorf("%s was read %d times", p, n)
		}
	}
	// Keys are read for the secrets alone.
	if slices.Contains(asked, "backup/example.com/domain.key") {
		t.Error("the scan read the certificate's key")
	}
	inv, _ := b.inventory()
	if !warned(inv, "autoresponder:ghost@example.com", "ghost@example.com replies automatically, and has no mailbox that comes over") {
		t.Errorf("no warning of the reply without a mailbox: %+v", inv.Warnings)
	}
	if b.used > maxRead || len(b.unread) != 0 {
		t.Errorf("read %d bytes, and not %v", b.used, b.unread)
	}
}

func countOf(list []string, s string) int {
	n := 0
	for _, v := range list {
		if v == s {
			n++
		}
	}
	return n
}

// A scan reads no more of a backup than it reads in all, the settings the
// copies need first, and says which files it left unread: the account
// still comes over with what was read.
func TestReadBudget(t *testing.T) {
	files := fixtureFiles(t)
	// What the copies need: the account's settings, its domains' and its
	// databases'.
	need := int64(len(files[userConf]) + len(files[crontabConf]))
	for _, d := range []string{"example.com", "acme.example"} {
		for _, f := range domainFiles {
			need += int64(len(files["backup/"+d+"/"+f]))
		}
	}
	need += int64(len(files["backup/acme_wp.conf"]) + len(files["backup/acme_shop.conf"]))
	defer func(old int64) { maxRead = old }(maxRead)
	// Room for the first of the certificates too, and nothing else.
	maxRead = need + int64(len(files["backup/example.com/domain.cert.combined"]))

	var asked []string
	b := readFiles(files, &asked)
	if b.used != maxRead {
		t.Errorf("read %d bytes of %d", b.used, maxRead)
	}
	inv, _ := b.inventory()
	if err := inv.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(inv.Accounts) != 1 || inv.Accounts[0].Account.Plan != "plan:bronze" {
		t.Fatalf("accounts = %+v", inv.Accounts)
	}
	items := inv.Accounts[0].Items
	if find(items, "certificate:example.com") == nil || find(items, "dns_zone:example.com") != nil || find(items, "autoresponder:info@example.com") != nil {
		t.Errorf("items = %+v", items)
	}
	if site := find(items, "site:example.com"); site == nil || len(site.Site.Aliases) != 5 || len(site.Site.Databases) != 0 {
		t.Errorf("example.com = %+v", site)
	}
	if !warned(inv, "", "so these weren't read and what they say doesn't come over: backup/acme.example/domain.cert, backup/example.com/example.com.db, backup/example.com/example.net.db") ||
		!warned(inv, "autoresponder:info@example.com", "info@example.com's automatic reply wasn't read, as the scan had read all it reads of the backup") {
		t.Errorf("no warnings of what wasn't read: %+v", inv.Warnings)
	}
	if slices.Contains(asked, "backup/example.com/example.com.db") {
		t.Error("the zone was read past what a scan reads")
	}

	// With room for less than the settings, the account comes over with
	// the domains' defaults.
	maxRead = int64(len(files[userConf]) + len(files[crontabConf]))
	b = fromFiles(files)
	inv, _ = b.inventory()
	if err := inv.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(inv.Accounts) != 1 || find(inv.Accounts[0].Items, "site:example.com") == nil ||
		!warned(inv, "", "weren't read and what they say doesn't come over: backup/example.com/domain.conf") {
		t.Errorf("the inventory = %+v", inv)
	}
}

// What a scan leaves unread past its budget is listed once, however often
// it is asked for, and finding what was asked for already takes moments
// for a backup that lists 100,000 files, where searching the lists took
// seconds of the panel's time.
func TestLeftUnreadOnce(t *testing.T) {
	const n = 100_000
	b := &backup{entries: map[string]remote.ArchiveEntry{}, files: map[string][]byte{}}
	var files []toRead
	for i := range n {
		name := fmt.Sprintf("domains/example.com/public_html/d%06d/.htaccess", i)
		b.entries[name] = remote.ArchiveEntry{Name: name, Type: remote.EntryFile, Size: 1}
		files = append(files, toRead{name, maxHtaccess})
	}
	b.src = func(context.Context, int64, ...string) (map[string][]byte, error) {
		t.Error("a file past the budget was read")
		return map[string][]byte{}, nil
	}
	defer func(old int64) { maxRead = old }(maxRead)
	maxRead = 0
	start := time.Now()
	for range 3 {
		if err := b.read(context.Background(), append(files, files[:100]...)); err != nil {
			t.Fatal(err)
		}
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("leaving %d files unread took %s", n, took)
	}
	if len(b.unread) != n || b.unread[0] != files[0].name || b.unread[n-1] != files[n-1].name || b.used != 0 {
		t.Errorf("%d files left unread, the first %s, after reading %d bytes", len(b.unread), b.unread[0], b.used)
	}
}

// A domain with more subdomains than its copy can leave out the
// directories of brings that many as sites of their own, and the others
// among its files, so that the scan and the copies go on.
func TestManySubdomains(t *testing.T) {
	b := fromFiles(filesOf(t, fixtures.CrowdedBackup()))
	inv, _ := b.inventory()
	if err := inv.Validate(); err != nil {
		t.Fatal(err)
	}
	items := inv.Accounts[0].Items
	subs := 0
	for _, it := range items {
		if it.Type == capabilities.ItemSite && strings.HasSuffix(it.Site.Domain, ".example.com") {
			subs++
		}
	}
	if subs != maxSubdomainSites || find(items, "site:s250.example.com") == nil || find(items, "site:s251.example.com") != nil {
		t.Errorf("%d subdomains are sites", subs)
	}
	total := fixtures.CrowdedSubdomains + 2
	if !warned(inv, "site:example.com", fmt.Sprintf("example.com has %d subdomains, and a domain's copy leaves out the directories of 252 at most, "+
		"so these come over among its files in public_html rather than as sites of their own: s251.example.com, s252.example.com", total)) ||
		!warned(inv, "site:example.com", fmt.Sprintf("and %d more", total-maxSubdomainSites-maxNamed)) {
		t.Errorf("no warning of the subdomains: %+v", inv.Warnings)
	}
	transfers := b.transfers(items)
	if err := hooks.ValidateTransfers(transfers); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(transfers, func(tr hooks.ImportTransfer) bool { return tr.Item == "site:example.com" })
	if i < 0 || len(transfers[i].Exclude) != 256 || !slices.Contains(transfers[i].Exclude, "/public_html/s250/") || slices.Contains(transfers[i].Exclude, "/public_html/s251/") {
		t.Fatalf("example.com's copy = %+v", transfers)
	}
	// The domain's files are its own and those of the subdomains that
	// aren't sites.
	want := int64(len(fixtures.IndexPHP)+len(fixtures.PrivateFile)) + wpConfigAndHtaccess(t)
	for n := maxSubdomainSites - 1; n <= fixtures.CrowdedSubdomains; n++ {
		want += int64(len(fmt.Sprintf("<h1>s%03d</h1>\n", n)))
	}
	if d, _ := find(items, "site:example.com").DataNamed("files"); d.SizeBytes != want {
		t.Errorf("example.com's files take %d bytes, want %d", d.SizeBytes, want)
	}
}

// A domain with more names than a site here answers on keeps the first,
// its own www first, and says which it leaves out; the site and the cron
// jobs that run in its files come over.
func TestManyPointers(t *testing.T) {
	b := fromFiles(filesOf(t, fixtures.CrowdedBackup()))
	inv, _ := b.inventory()
	if err := inv.Validate(); err != nil {
		t.Fatal(err)
	}
	items := inv.Accounts[0].Items
	main := find(items, "site:example.com")
	if main == nil {
		t.Fatalf("example.com didn't come over: %+v", inv.Warnings)
	}
	aliases := main.Site.Aliases
	if len(aliases) != maxSiteNames-1 || !slices.Equal(aliases[:5], []string{"www.example.com", "example.net", "www.example.net", "example.org", "www.example.org"}) ||
		aliases[len(aliases)-1] != "www.p47.example" || slices.Contains(aliases, "p48.example") {
		t.Errorf("example.com answers on %d names: %v", len(aliases), aliases)
	}
	names := 1 + 2*(fixtures.CrowdedPointers+2)
	if !warned(inv, "site:example.com", fmt.Sprintf("example.com answered on %d other names on the old server, and a site here answers on 100 at most, "+
		"its own among them, so these don't come over with it: p48.example, www.p48.example", names)) {
		t.Errorf("no warning of the names left out: %+v", inv.Warnings)
	}
	for _, key := range []string{"cron_job:acme-1", "cron_job:acme-4"} {
		if j := find(items, key); j == nil || j.CronJob.Site != main.Key {
			t.Errorf("%s = %+v", key, j)
		}
	}
	if !warned(inv, "mail_domain:example.com", "Mail to example.net, example.org, p01.example") ||
		!warned(inv, "mail_domain:example.com", fmt.Sprintf("and %d more, pointers of example.com", fixtures.CrowdedPointers+2-maxNamed)) {
		t.Errorf("no warning of the pointers' mail: %+v", inv.Warnings)
	}
}

// A pointer that redirected answers alone when the site has no room left
// for its www. name too, and the plan says so of the one name.
func TestRedirectAlone(t *testing.T) {
	files := fixtureFiles(t)
	// www.example.com, 48 alias pointers with their www. names and one
	// more name leave room for one name of the pointer that redirected.
	var pointers strings.Builder
	for i := range 48 {
		fmt.Fprintf(&pointers, "p%02d.example=type=alias\n", i)
	}
	pointers.WriteString("www.p00.example=type=alias\nexample.org=type=pointer\n")
	files["backup/example.com/domain.pointers"] = pointers.String()
	inv, _ := fromFiles(files).inventory()
	site := find(inv.Accounts[0].Items, "site:example.com")
	if site == nil || len(site.Site.Aliases) != maxSiteNames-1 || site.Site.Aliases[len(site.Site.Aliases)-1] != "example.org" {
		t.Fatalf("example.com = %+v", site)
	}
	if !warned(inv, "site:example.com", "example.org redirected to example.com on the old server, and answers with the site here; "+
		"add the redirect to the site if it should still redirect") {
		t.Errorf("no warning of the redirect: %+v", inv.Warnings)
	}
}

// What a catch-all did besides sending mail to an address is said, but
// for refusing it, which it does here too.
func TestCatchAllWarnings(t *testing.T) {
	for aliases, c := range map[string]struct{ catchAll, part string }{
		"*: info,|/usr/bin/procmail\n": {"info@example.com", `example.com's catch-all went on to "|/usr/bin/procmail", which isn't an address`},
		"*: info,sales\n":              {"info@example.com", "example.com's catch-all went on to sales@example.com too; here it goes to info@example.com alone"},
		"*: /var/spool/catchall\n":     {"", `example.com's catch-all went on to "/var/spool/catchall", which isn't an address`},
		"*: :blackhole:\n":             {"", "example.com dropped mail to addresses it has no mailbox for; here that mail is refused"},
		"*: :fail:\n":                  {"", ""},
	} {
		files := fixtureFiles(t)
		files["backup/example.com/email/aliases"] = aliases
		inv, _ := fromFiles(files).inventory()
		md := find(inv.Accounts[0].Items, "mail_domain:example.com")
		if md == nil || md.MailDomain.CatchAll != c.catchAll {
			t.Errorf("%q: the mail domain = %+v", aliases, md)
		}
		var said []string
		for _, w := range inv.Warnings {
			if w.Item == "mail_domain:example.com" && !strings.HasPrefix(w.Message, "Mail to") {
				said = append(said, w.Message)
			}
		}
		if c.part == "" && len(said) != 0 || c.part != "" && (len(said) != 1 || !strings.Contains(said[0], c.part)) {
			t.Errorf("%q: warnings %q", aliases, said)
		}
	}
}

// The backup is the one closest to the archive's top, the first listed of
// those as close, and the others it holds are named, but for those among
// its own sites' files and mail.
func TestFindRoot(t *testing.T) {
	for _, c := range []struct {
		names        []string
		root         string
		others       []string
		dirUserConfs bool
	}{
		{names: []string{"backup/user.conf"}},
		{names: []string{"b/backup/user.conf", "a/backup/user.conf"}, root: "b", others: []string{"a"}},
		{names: []string{"x/y/backup/user.conf", "z/backup/user.conf"}, root: "z", others: []string{"x/y"}},
		{names: []string{"z/backup/user.conf", "z/domains/example.com/public_html/old/backup/user.conf", "z/imap/example.com/info/backup/user.conf"}, root: "z"},
		{names: []string{"a/backup/user.conf"}, root: "a", dirUserConfs: true},
	} {
		var entries []remote.ArchiveEntry
		for _, n := range c.names {
			entries = append(entries, remote.ArchiveEntry{Name: n, Type: remote.EntryFile})
		}
		if c.dirUserConfs {
			entries = append(entries, remote.ArchiveEntry{Name: "backup/user.conf", Type: remote.EntryDir})
		}
		root, others, ok := findRoot(entries)
		if !ok || root != c.root || !slices.Equal(others, c.others) {
			t.Errorf("%v: %q, %q, %v", c.names, root, others, ok)
		}
	}
	if _, _, ok := findRoot([]remote.ArchiveEntry{{Name: "backup/user.conf", Type: remote.EntryDir}, {Name: "user.conf", Type: remote.EntryFile}}); ok {
		t.Error("an archive without the file backup/user.conf holds a backup")
	}
}

// An archive of several backups says which it reads and which it doesn't.
func TestSeveralBackups(t *testing.T) {
	files := fixtureFiles(t)
	files["old/backup/user.conf"] = "username=old\n"
	files["copies/x/backup/user.conf"] = "username=x\n"
	files["domains/example.com/public_html/restore/backup/user.conf"] = "username=y\n"
	inv, _ := fromFiles(files).inventory()
	if len(inv.Accounts) != 1 || inv.Accounts[0].Account.Slug != "acme" {
		t.Fatalf("accounts = %+v", inv.Accounts)
	}
	if !warned(inv, "", "The archive holds more than one DirectAdmin backup: this migration reads acme's, at the archive's top, and not those in copies/x and old; "+
		"migrate each of those in a migration of its own") {
		t.Errorf("no warning of the other backups: %+v", inv.Warnings)
	}
}

// A cron job names a site's files by a path, not one that only starts
// with the same letters.
func TestNamesPath(t *testing.T) {
	const p = "/home/acme/domains/example.com"
	for cmd, want := range map[string]bool{
		"cd /home/acme/domains/example.com && php artisan schedule:run":      true,
		"php /home/acme/domains/example.com/public_html/cron.php":            true,
		"php '/home/acme/domains/example.com/public_html/cron.php'":          true,
		"cd /home/acme/domains/example.com;php x":                            true,
		"/home/acme/domains/example.com":                                     true,
		"php /home/acme/domains/example.community/cron.php":                  false,
		"php /home/acme/domains/example.com.bak/cron.php":                    false,
		"php /old/home/acme/domains/example.com/cron.php":                    false,
		"tar czf x.tgz /home/acme/domains/example.co":                        false,
		"php /home/acme/domains/example.co /home/acme/domains/example.com/x": true,
	} {
		if got := namesPath(cmd, p); got != want {
			t.Errorf("namesPath(%q) = %v", cmd, got)
		}
	}
}
