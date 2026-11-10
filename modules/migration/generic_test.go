package migration

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/generic"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

// A server that is no panel: the scan finds what could come over, people
// map it, and what they mapped comes over, its mail from the server's IMAP
// with the password they typed, checked against the certificate the
// server shows for its name.
func TestMigrationFromAnyServer(t *testing.T) {
	const addr = "192.0.2.120"
	f := newFlowOf(t, addr, fixtures.Generic(), generic.Queries)
	f.m.resolve = func(_ context.Context, host string) ([]netip.Addr, error) {
		if host == "mail.example.org" {
			return []netip.Addr{netip.MustParseAddr(addr)}, nil
		}
		return nil, fmt.Errorf("%s isn't known", host)
	}
	ctx := context.Background()
	id := store.NewID("mig")
	spec := MigrationSpec{Name: "Old web server", Source: generic.Name, Settings: source.Settings{
		SSH:  &source.SSHSettings{Host: addr, User: "root", HostKey: f.src.Fingerprint},
		Mail: &source.MailSettings{Host: "mail.example.org"},
	}}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
		Secrets: map[string]string{
			"settings.ssh.password":   f.src.Info.Passwords["root"],
			"settings.mail.passwords": `{"jo@example.org":"` + f.src.Info.Mail["jo@example.org"].Password + `"}`,
		},
	}}})

	f.act(t, id, ActionScan, nil)
	mig := f.get(t, id)
	disc := mig.Status.Discovery
	if disc == nil {
		t.Fatal("the scan found nothing to map")
	}
	var dirs []string
	for _, d := range disc.Directories {
		dirs = append(dirs, d.Path+" "+d.Domain+" "+d.Root+" "+d.Runtime)
	}
	want := []string{"/var/www/blog.example.org blog.example.org  static", "/var/www/example.org example.org public php", "/var/www/html   static"}
	if !slices.Equal(dirs, want) {
		t.Errorf("directories = %q", dirs)
	}
	if len(disc.Directories) == 3 && (disc.Directories[1].ReadAs != "deploy" || disc.Directories[0].ReadAs != "root") {
		t.Errorf("read as = %+v", disc.Directories)
	}
	if len(disc.Databases) != 3 || disc.Databases[0].Engine != "mariadb" || disc.Databases[1].Name != "shop" ||
		disc.Databases[2].Engine != "postgresql" || disc.Databases[2].Name != "analytics" {
		t.Errorf("databases = %+v", disc.Databases)
	}
	if len(mig.Status.Inventory.Accounts) != 0 || mig.Status.Plan == nil || !mig.Status.Plan.Blocked {
		t.Errorf("before mapping, the plan = %+v", mig.Status.Plan)
	}
	if _, err := f.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: KindMigration, ID: id, Action: ActionSync}}}); !ErrBlocked.Is(err) {
		t.Errorf("copying with nothing mapped = %v", err)
	}

	mig.Spec.Mapping = &source.Mapping{
		Account: "example", Email: "owner@example.org",
		Sites: []source.SiteMapping{
			{Path: "/var/www/example.org", Domain: "example.org", Aliases: []string{"www.example.org"}, Root: "public", Runtime: "php", Databases: []string{"shop"}, Exclude: []string{"/storage/logs/"}},
			{Path: "/var/www/blog.example.org", Domain: "blog.example.org", Runtime: "static"},
		},
		Databases: []source.DatabaseMapping{{Engine: "mariadb", Name: "shop"}, {Engine: "postgresql", Name: "analytics"}},
		Mailboxes: []source.MailboxMapping{{Address: "jo@example.org", Name: "Jo"}},
	}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: KindMigration, ID: id, Spec: modulestest.JSON(t, mig.Spec)}}})
	f.act(t, id, ActionScan, nil)
	mig = f.get(t, id)
	if len(mig.Status.Inventory.Accounts) != 1 {
		t.Fatalf("inventory = %+v", mig.Status.Inventory)
	}
	items := mig.Status.Inventory.Accounts[0].Items
	var keys []string
	for _, it := range items {
		keys = append(keys, it.Key)
	}
	for _, k := range []string{"database:shop", "database_user:shop", "database:analytics", "database_user:metrics", "database_user:report",
		"mail_domain:example.org", "mailbox:jo@example.org", "site:example.org", "site:blog.example.org"} {
		if !slices.Contains(keys, k) {
			t.Errorf("no %s among %v", k, keys)
		}
	}
	if slices.Contains(keys, "database_user:stranger") {
		t.Error("a role of a database that isn't mapped came over")
	}
	// The PostgreSQL dumps leave grants out, so the roles bring them: the
	// owner may do anything, and a role granted SELECT reads.
	for user, want := range map[string]string{"database_user:metrics": "database:analytics ALL", "database_user:report": "database:analytics SELECT"} {
		u := find(items, user)
		if u == nil || u.DatabaseUser.Engine != "postgresql" || len(u.DatabaseUser.Grants) != 1 ||
			u.DatabaseUser.Grants[0].Database+" "+strings.Join(u.DatabaseUser.Grants[0].Privileges, ",") != want {
			t.Errorf("%s = %+v", user, u)
		}
	}
	if s := find(items, "site:example.org"); s == nil || s.Site.Htaccess || s.Site.RuntimeVersion != "8.2" || !slices.Equal(s.Site.Databases, []string{"database:shop"}) {
		t.Errorf("example.org = %+v", s)
	}

	f.act(t, id, ActionSync, nil)
	mig = f.get(t, id)
	for _, tr := range mig.Status.Transfers {
		if tr.Error != "" {
			t.Errorf("%s %s: %s", tr.Item, tr.Data, tr.Error)
		}
		// example.org is deploy's, which can't read the storage that is
		// www-data's alone, so that stays behind; the blog is root's.
		switch tr.Item {
		case "site:example.org":
			if tr.ReadAs != "deploy" || tr.Unreadable != 1 {
				t.Errorf("example.org was read as %q, %d unreadable", tr.ReadAs, tr.Unreadable)
			}
		case "site:blog.example.org":
			if tr.ReadAs != "" || tr.Unreadable != 0 {
				t.Errorf("the blog was read as %q, %d unreadable", tr.ReadAs, tr.Unreadable)
			}
		}
	}
	site := stagedPath(t, mig, "site:example.org", "files")
	if !f.exists(t, site+"/public/index.php") || f.exists(t, site+"/storage/logs/laravel.log") {
		t.Error("example.org's files weren't copied as mapped")
	}
	if mail := stagedPath(t, mig, "mailbox:jo@example.org", "mail"); !f.exists(t, mail+"/.Archive/cur") {
		t.Error("jo's mail wasn't copied over IMAP")
	}
	secrets := f.m.sourceSecrets(ctx, id)
	for item, prefix := range map[string]string{
		"mailbox:jo@example.org": "{ARGON2ID}$argon2id$", "database_user:metrics": "SCRAM-SHA-256$4096:", "database_user:report": "md5",
	} {
		if !slices.ContainsFunc(secrets, func(s capabilities.ArchiveSecret) bool { return s.Item == item && strings.HasPrefix(s.Value, prefix) }) {
			t.Errorf("%s's password didn't come with it: %+v", item, secrets)
		}
	}

	f.importAll(t, id)
	mig = f.get(t, id)
	if len(mig.Status.Imports) != 1 || mig.Status.Imports[0].State != "loaded" || mig.Status.Imports[0].Accounts["example"] == "" {
		t.Fatalf("imports = %+v", mig.Status.Imports)
	}
}

// A site whose way leads through a directory of root's that others may
// change isn't read as root, who would read wherever they had it lead,
// until people choose who reads it.
func TestSharedDirectoryNotReadAsRoot(t *testing.T) {
	const addr = "192.0.2.121"
	f := newFlowOf(t, addr, fixtures.Generic(), generic.Queries)
	f.src.Sim.Modes["/var/www"] = "777"
	id := store.NewID("mig")
	spec := MigrationSpec{Name: "Old web server", Source: generic.Name, Settings: source.Settings{
		SSH: &source.SSHSettings{Host: addr, User: "root", HostKey: f.src.Fingerprint},
	}, Mapping: &source.Mapping{Account: "example", Sites: []source.SiteMapping{
		{Path: "/var/www/blog.example.org", Domain: "blog.example.org", Runtime: "static"},
	}}}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
		Secrets: map[string]string{"settings.ssh.password": f.src.Info.Passwords["root"]},
	}}})
	f.act(t, id, ActionScan, nil)
	mig := f.get(t, id)
	if d := mig.Status.Discovery; d == nil || !slices.ContainsFunc(d.Directories, func(d source.FoundDirectory) bool {
		return d.Path == "/var/www/blog.example.org" && d.Shared == "/var/www" && d.ReadAs == ""
	}) {
		t.Errorf("the scan didn't find the blog shared: %+v", mig.Status.Discovery)
	}
	if acc := mig.Status.Inventory.Accounts; len(acc) != 1 || find(acc[0].Items, "site:blog.example.org") != nil {
		t.Fatalf("inventory = %+v", mig.Status.Inventory)
	}
	if mig.Status.Plan == nil || !slices.ContainsFunc(mig.Status.Plan.Warnings, func(w Warning) bool {
		return strings.Contains(w.Message, "blog.example.org doesn't come over: /var/www on the old server")
	}) {
		t.Errorf("the plan doesn't say why the blog stays: %+v", mig.Status.Plan)
	}

	mig.Spec.Mapping.Sites[0].User = "www-data"
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: KindMigration, ID: id, Spec: modulestest.JSON(t, mig.Spec)}}})
	f.act(t, id, ActionScan, nil)
	f.act(t, id, ActionSync, nil)
	mig = f.get(t, id)
	if len(mig.Status.Transfers) != 1 || mig.Status.Transfers[0].ReadAs != "www-data" || mig.Status.Transfers[0].Error != "" {
		t.Fatalf("transfers = %+v", mig.Status.Transfers)
	}
	if !f.exists(t, stagedPath(t, mig, "site:blog.example.org", "files")+"/index.html") {
		t.Error("the blog's files weren't copied as www-data")
	}
}

// A site that is root's all the way, with nothing below it anyone else
// owns, is read as root, its password files too; once a directory below
// it is another user's, that user reads it all.
func TestRootSitesReadAsWhoOwnsBelow(t *testing.T) {
	const addr = "192.0.2.122"
	fixture := withFiles(t, fixtures.Generic(), fstest.MapFS{
		"files/var/www/blog.example.org/.htaccess": {Data: []byte("AuthType Basic\nAuthName \"Staff\"\nAuthUserFile /var/www/blog.example.org/.htpasswd\nRequire valid-user\n")},
		"files/var/www/blog.example.org/.htpasswd": {Data: []byte("staff:$apr1$x$y\n")},
		"files/var/www/blog.example.org/uploads/a": {Data: []byte("a\n")},
	})
	f := newFlowOf(t, addr, fixture, generic.Queries)
	id := store.NewID("mig")
	spec := MigrationSpec{Name: "Old web server", Source: generic.Name, Settings: source.Settings{
		SSH: &source.SSHSettings{Host: addr, User: "root", HostKey: f.src.Fingerprint},
	}, Mapping: &source.Mapping{Account: "example", Sites: []source.SiteMapping{
		{Path: "/var/www/blog.example.org", Domain: "blog.example.org", Runtime: "php"},
	}}}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
		Secrets: map[string]string{"settings.ssh.password": f.src.Info.Passwords["root"]},
	}}})
	readAs := func() map[string]string {
		t.Helper()
		f.act(t, id, ActionScan, nil)
		f.act(t, id, ActionSync, nil)
		got := map[string]string{}
		for _, tr := range f.get(t, id).Status.Transfers {
			if tr.Error != "" {
				t.Errorf("%s %s: %s", tr.Item, tr.Data, tr.Error)
			}
			got[tr.Data] = tr.ReadAs
		}
		return got
	}
	if got := readAs(); len(got) != 2 || got["files"] != "" || got["htpasswd-1"] != "" {
		t.Errorf("read as %q", got)
	}
	f.src.Sim.Owners["/var/www/blog.example.org/uploads"] = "www-data"
	if got := readAs(); len(got) != 2 || got["files"] != "www-data" || got["htpasswd-1"] != "www-data" {
		t.Errorf("with uploads www-data's, read as %q", got)
	}
}

// withFiles is a fixture with files added, which its directories list, as
// walks of the source find them.
func withFiles(t *testing.T, base fs.FS, added fstest.MapFS) fstest.MapFS {
	t.Helper()
	out := fstest.MapFS{}
	err := fs.WalkDir(base, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(base, p)
		out[p] = &fstest.MapFile{Data: data}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	maps.Copy(out, added)
	return out
}

func find(items []capabilities.ArchiveItem, key string) *capabilities.ArchiveItem {
	for i := range items {
		if items[i].Key == key {
			return &items[i]
		}
	}
	return nil
}
