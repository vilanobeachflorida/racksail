package cpanel

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote/remotetest"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

// stage writes a file into the migration's staging directory, as an
// upload leaves one there.
func stage(t *testing.T, env *remotetest.Env, id store.ID, rel string, data []byte) string {
	t.Helper()
	ctx := context.Background()
	files := env.Machine.Backend().Files
	p := remote.StagingDir(id) + "/" + rel
	var dirs []string
	for d := path.Dir(p); d != "/" && d != "."; d = path.Dir(d) {
		dirs = append([]string{d}, dirs...)
	}
	for _, dir := range dirs {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
			t.Fatal(err)
		}
	}
	if err := files.WriteFile(ctx, p, data, 0o600, system.Owner{User: remote.User}); err != nil {
		t.Fatal(err)
	}
	return p
}

// openUploaded opens the importer on the synthetic account's archive,
// uploaded to a migration.
func openUploaded(t *testing.T, top string, homeTar bool) *Importer {
	t.Helper()
	ctx := context.Background()
	env := remotetest.New(t)
	id := store.NewID("mig")
	p := stage(t, env, id, "upload/"+top+".tar.gz", fixtures.CPanelBackup(top, homeTar))
	ar, err := remote.OpenArchive(ctx, env.Agent, id, p)
	if err != nil {
		t.Fatal(err)
	}
	s, ok := source.Lookup(Name)
	if !ok {
		t.Fatal("the cPanel source isn't registered")
	}
	imp, err := s.Open(ctx, source.Env{Migration: id, Reach: source.ReachUpload, Archive: ar})
	if err != nil {
		t.Fatal(err)
	}
	return imp.(*Importer)
}

func find(items []capabilities.ArchiveItem, key string) *capabilities.ArchiveItem {
	for i := range items {
		if items[i].Key == key {
			return &items[i]
		}
	}
	return nil
}

func warned(inv *hooks.ImportInventory, part string) bool {
	return slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool { return strings.Contains(w.Message, part) })
}

func TestScanUploaded(t *testing.T) {
	defer func(old func() time.Time) { now = old }(now)
	now = func() time.Time { return time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC) }
	for _, form := range []struct {
		name, top string
		homeTar   bool
	}{
		{"pkgacct", "cpmove-acme", true},
		{"cPanel backup", "backup-11.17.2026_01-00-00_acme", false},
	} {
		t.Run(form.name, func(t *testing.T) {
			imp := openUploaded(t, form.top, form.homeTar)
			ctx := context.Background()
			inv, err := imp.Scan(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := inv.Validate(); err != nil {
				t.Fatal(err)
			}
			if len(inv.Accounts) != 1 || inv.Accounts[0].Account.Slug != "acme" || inv.Accounts[0].Account.Email != "owner@example.com" {
				t.Fatalf("accounts: %+v", inv.Accounts)
			}
			items := inv.Accounts[0].Items
			var keys []string
			for _, it := range items {
				keys = append(keys, it.Key)
			}
			for _, key := range []string{
				"site:example.com", "site:example.net", "site:shop.example.com",
				"database:acme_wp", "database:acme_shop", "database_user:acme_wp", "database_user:acme_shop",
				"mail_domain:example.com", "mailbox:jo@example.com", "mailbox:sales@example.com",
				"dns_zone:example.com", "dns_zone:example.net", "certificate:example.com",
				"sftp_user:designer@example.com",
			} {
				if find(items, key) == nil {
					t.Errorf("no %s among %v", key, keys)
				}
			}
			if site := find(items, "site:example.com"); site != nil {
				if site.Site.RuntimeVersion != "8.1" || !slices.Contains(site.Site.Aliases, "www.example.com") || site.Site.Certificate != "certificate:example.com" {
					t.Errorf("example.com: %+v", site.Site)
				}
			}
			if site := find(items, "site:example.net"); site != nil && site.Site.RuntimeVersion != "7.4" {
				t.Errorf("example.net: %+v", site.Site)
			}
			if d := find(items, "mail_domain:example.com"); d != nil && d.MailDomain.CatchAll != "jo@example.com" {
				t.Errorf("catch-all: %+v", d.MailDomain)
			}
			for _, w := range []string{"PostgreSQL", "handler.php", "without their keys", "shop.example.com", "gone@example.com", "HINFO", "@reboot", "/srv/shared"} {
				if !warned(inv, w) {
					t.Errorf("no warning of %s among %+v", w, inv.Warnings)
				}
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
			home := form.top + "/homedir/"
			if form.homeTar {
				home = ""
				if tr := byItem["site:example.com"]; tr.Archive != homeID("acme") {
					t.Errorf("example.com isn't read from homedir.tar: %+v", tr)
				}
			}
			if tr := byItem["site:example.com"]; tr.Path != home+"public_html" || !slices.Contains(tr.Exclude, "/shop/") {
				t.Errorf("example.com's transfer: %+v", tr)
			}
			if tr := byItem["mailbox:jo@example.com"]; tr.Path != home+"mail/example.com/jo" {
				t.Errorf("jo's transfer: %+v", tr)
			}
			if tr := byItem["database:acme_wp"]; tr.Path != form.top+"/mysql/acme_wp.sql" {
				t.Errorf("acme_wp's transfer: %+v", tr)
			}
			secrets, err := imp.Secrets(ctx, items)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, s := range secrets {
				got[s.Item+" "+s.Name] = s.Value
			}
			if h := got["mailbox:jo@example.com passwordHash"]; !strings.HasPrefix(h, "{SHA512-CRYPT}$6$saltsalt$") {
				t.Errorf("jo's hash: %q", h)
			}
			if h, ok := got["mailbox:sales@example.com passwordHash"]; ok {
				t.Errorf("sales's locked password came over as %q", h)
			}
			if h := got["database_user:acme_wp passwordHash"]; h != "*02C9A294B198A7CA52D0A0069FC975EB6A1AB7B7" {
				t.Errorf("acme_wp's hash: %q", h)
			}
			if k := got["certificate:example.com key"]; !strings.Contains(k, "PRIVATE KEY") {
				t.Errorf("the certificate's key: %q", k)
			}
		})
	}
}

func TestNotCPanel(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	id := store.NewID("mig")
	p := stage(t, env, id, "upload/other.tar.gz", fixtures.HestiaBackup(true))
	ar, err := remote.OpenArchive(ctx, env.Agent, id, p)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := source.Lookup(Name)
	imp, err := s.Open(ctx, source.Env{Migration: id, Reach: source.ReachUpload, Archive: ar})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := imp.Scan(ctx); !errors.Is(err, ErrNotCPanel) {
		t.Fatalf("scan of another panel's backup: %v", err)
	}
}
