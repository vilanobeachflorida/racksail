package migration

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"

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
	if len(disc.Databases) != 2 || disc.Databases[0].Engine != "mariadb" || disc.Databases[1].Name != "shop" {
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
		Databases: []source.DatabaseMapping{{Engine: "mariadb", Name: "shop"}},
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
	for _, k := range []string{"database:shop", "database_user:shop", "mail_domain:example.org", "mailbox:jo@example.org", "site:example.org", "site:blog.example.org"} {
		if !slices.Contains(keys, k) {
			t.Errorf("no %s among %v", k, keys)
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
	}
	site := stagedPath(t, mig, "site:example.org", "files")
	if !f.exists(t, site+"/public/index.php") || f.exists(t, site+"/storage/logs/laravel.log") {
		t.Error("example.org's files weren't copied as mapped")
	}
	if mail := stagedPath(t, mig, "mailbox:jo@example.org", "mail"); !f.exists(t, mail+"/.Archive/cur") {
		t.Error("jo's mail wasn't copied over IMAP")
	}
	secrets := f.m.sourceSecrets(ctx, id)
	if !slices.ContainsFunc(secrets, func(s capabilities.ArchiveSecret) bool {
		return s.Item == "mailbox:jo@example.org" && strings.HasPrefix(s.Value, "{SSHA512}")
	}) {
		t.Errorf("the mailbox's password didn't come with it: %+v", secrets)
	}

	f.importAll(t, id)
	mig = f.get(t, id)
	if len(mig.Status.Imports) != 1 || mig.Status.Imports[0].State != "loaded" || mig.Status.Imports[0].Accounts["example"] == "" {
		t.Fatalf("imports = %+v", mig.Status.Imports)
	}
}

func find(items []capabilities.ArchiveItem, key string) *capabilities.ArchiveItem {
	for i := range items {
		if items[i].Key == key {
			return &items[i]
		}
	}
	return nil
}
