package plesk

import (
	"context"
	"net/netip"
	"path"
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
		names = append(names, a.Account.Slug+"|"+a.Account.Email+"|"+a.Account.Plan)
	}
	if want := []string{"examplecom|jane@example.org|plan:starter", "examplenet|admin@example.net|"}; !slices.Equal(names, want) {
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
	if blog := find(com, "site:blog.example.com"); blog == nil || blog.Site.RuntimeVersion != "8.1" {
		t.Errorf("blog.example.com = %+v", blog)
	}
	if org := find(com, "site:example.org"); org == nil || org.Site.Runtime != "static" {
		t.Errorf("example.org = %+v", org)
	}
	if c := find(com, "certificate:example.com"); c == nil || !slices.Equal(c.Certificate.Hosts, []string{"example.com", "www.example.com"}) ||
		c.Certificate.NotAfter.Year() != 2036 {
		t.Errorf("certificate = %+v", c)
	}
	if find(com, "database:analytics") != nil || find(inv.Accounts[1].Items, "database:remote_db") != nil {
		t.Error("a PostgreSQL database or one on another server came over")
	}
	if u := find(com, "database_user:wp_user"); u == nil || !slices.Equal(u.DatabaseUser.Hosts, []string{"127.0.0.1", "localhost"}) ||
		len(u.DatabaseUser.Grants) != 1 || u.DatabaseUser.Grants[0].Privileges[0] != "ALL" {
		t.Errorf("wp_user = %+v", u)
	}
	if u := find(com, "database_user:blog_user"); u == nil || u.DatabaseUser.Grants[0].Database != "database:blog_example" {
		t.Errorf("blog_user = %+v", u)
	}
	if d := find(com, "mail_domain:example.com"); d == nil || d.MailDomain.CatchAll != "info@example.com" {
		t.Errorf("mail domain = %+v", d)
	}
	if b := find(com, "mailbox:info@example.com"); b == nil || b.Mailbox.QuotaBytes != 1<<30 || len(b.Data) != 1 {
		t.Errorf("info's mailbox = %+v", b)
	}
	if a := find(com, "mail_alias:sales@example.com"); a == nil || !slices.Equal(a.MailAlias.Destinations, []string{"boss@example.org"}) {
		t.Errorf("sales's forwarder = %+v", a)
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
	if !slices.Equal(crons, []string{"*/15 * * * *|site:example.com", "0 3 * * *|"}) {
		t.Errorf("scheduled tasks = %v", crons)
	}
	if u := find(com, "sftp_user:examplecom"); u == nil || u.SFTPUser.Home != "" {
		t.Errorf("the system user = %+v", u)
	}
	if u := find(com, "sftp_user:deploy"); u == nil || u.SFTPUser.Home != "httpdocs" {
		t.Errorf("the FTP user = %+v", u)
	}
	net := inv.Accounts[1].Items
	if s := find(net, "site:example.net"); s == nil || s.Site.Runtime != "static" {
		t.Errorf("example.net = %+v", s)
	}
	if find(net, "site:go.example.net") != nil {
		t.Error("a forwarding domain came over as a site")
	}
	warned := func(part string) bool {
		return slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool { return strings.Contains(w.Message, part) })
	}
	for _, part := range []string{"legacy@example.net's password", "PostgreSQL", "db.example.net", "go.example.net forwards", "secondary",
		"in-addr.arpa", "example.test receives", "/srv/elsewhere", "SFTP", "MAILTO"} {
		if !warned(part) {
			t.Errorf("no warning mentions %q: %+v", part, inv.Warnings)
		}
	}
	if rep, ok := imp.Htaccess()["site:example.com"]; !ok || rep.Apache || rep.User != "examplecom" {
		t.Errorf("example.com's .htaccess = %+v", rep)
	}
	// Reading ran plesk only as it reads and read no secret: no key, no
	// password file, nothing written.
	for _, argv := range src.Sim.Ran() {
		joined := strings.Join(argv, " ")
		if strings.Contains(joined, "secret_key") || strings.Contains(joined, "pvt_key") || strings.Contains(joined, "shadow") {
			t.Errorf("the scan read a secret: %v", argv)
		}
		if p := path.Base(argv[0]); p == "tee" || p == "cp" || p == "mv" || p == "rm" {
			t.Errorf("the scan wrote on the source: %v", argv)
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
	items := slices.Concat(inv.Accounts[0].Items, inv.Accounts[1].Items)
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
	if tr := byItem["database:wp_example"]; tr.Method != hooks.TransferDump || !slices.Equal(tr.Command, []string{"/usr/sbin/plesk", "db", "dump", "wp_example"}) {
		t.Errorf("wp_example's transfer = %+v", tr)
	}
	if tr := byItem["mailbox:info@example.com"]; tr.Path != "/var/qmail/mailnames/example.com/info/Maildir" || tr.As != "" {
		t.Errorf("info's transfer = %+v", tr)
	}
	// Plesk keeps a certificate in a file with its key, so it has nothing
	// to copy, and its key comes only with the secrets.
	if tr, ok := byItem["certificate:example.com"]; ok {
		t.Errorf("the certificate is copied: %+v", tr)
	}
	// A dump doesn't run as a read.
	env := remotetest.New(t)
	s := env.Dial(t, src, store.NewID("mig"))
	if res, err := s.Run(ctx, byItem["database:wp_example"].Command...); err == nil {
		t.Errorf("a dump's command ran as a read: %s", res.Stdout)
	}

	secrets, err := imp.Secrets(ctx, items)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range secrets {
		got[s.Item+" "+s.Name] = s.Value
	}
	if h := got["mailbox:info@example.com passwordHash"]; !strings.HasPrefix(h, "{ARGON2ID}") {
		t.Errorf("info's hash = %q", h)
	}
	if h := got["mailbox:office@example.net passwordHash"]; !strings.HasPrefix(h, "{ARGON2ID}") {
		t.Errorf("office's hash = %q", h)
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
	if h := got["sftp_user:examplecom passwordHash"]; !strings.HasPrefix(h, "{SHA512-CRYPT}$6$subsalt") {
		t.Errorf("the system user's hash = %q", h)
	}
	if h := got["sftp_user:deploy passwordHash"]; !strings.HasPrefix(h, "{SHA512-CRYPT}$6$ftpsalt") {
		t.Errorf("the FTP user's hash = %q", h)
	}
	if _, ok := got["sftp_user:examplenet passwordHash"]; ok {
		t.Error("a locked system user's password came over")
	}
	if k := got["certificate:example.com key"]; !strings.Contains(k, "PRIVATE KEY") {
		t.Errorf("the certificate's key = %q", k)
	}
	for _, s := range secrets {
		if strings.Contains(s.Value, "info-mail-pass") || strings.Contains(s.Value, "office-plain") || strings.Contains(s.Value, "wp-db-pass") {
			t.Errorf("%s's %s is a password as it was typed", s.Item, s.Name)
		}
	}
	// Only the users asked for were read from the shadow file.
	for _, argv := range src.Sim.Ran() {
		if path.Base(argv[0]) == "getent" && slices.Contains(argv, "root") {
			t.Errorf("root's password was read: %v", argv)
		}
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
