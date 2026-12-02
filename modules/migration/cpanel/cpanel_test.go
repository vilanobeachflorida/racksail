package cpanel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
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
	return uploaded(t, top, homeTar, nil).open()
}

// upload is an archive uploaded to a migration, which each job opens an
// importer on anew.
type upload struct {
	t   *testing.T
	env *remotetest.Env
	id  store.ID
	p   string
}

// uploaded uploads the synthetic account's archive, with the files
// changes gives, to a migration.
func uploaded(t *testing.T, top string, homeTar bool, changes map[string]string) *upload {
	t.Helper()
	env := remotetest.New(t)
	id := store.NewID("mig")
	return &upload{t: t, env: env, id: id, p: stage(t, env, id, "upload/"+top+".tar.gz", fixtures.CPanelBackupWith(top, homeTar, changes))}
}

func (u *upload) open() *Importer {
	u.t.Helper()
	ctx := context.Background()
	ar, err := remote.OpenArchive(ctx, u.env.Agent, u.id, u.p)
	if err != nil {
		u.t.Fatal(err)
	}
	s, ok := source.Lookup(Name)
	if !ok {
		u.t.Fatal("the cPanel source isn't registered")
	}
	imp, err := s.Open(ctx, source.Env{Migration: u.id, Reach: source.ReachUpload, Archive: ar})
	if err != nil {
		u.t.Fatal(err)
	}
	return imp.(*Importer)
}

// scan scans the archive with an importer of its own, as the scan job
// does.
func (u *upload) scan() *hooks.ImportInventory {
	u.t.Helper()
	inv, err := u.open().Scan(context.Background())
	if err != nil {
		u.t.Fatal(err)
	}
	if err := inv.Validate(); err != nil {
		u.t.Fatal(err)
	}
	return inv
}

func secretsOf(t *testing.T, imp *Importer, items []capabilities.ArchiveItem) map[string]string {
	t.Helper()
	secrets, err := imp.Secrets(context.Background(), items)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range secrets {
		got[s.Item+" "+s.Name] = s.Value
	}
	return got
}

func transfersOf(t *testing.T, imp *Importer, items []capabilities.ArchiveItem) map[string]hooks.ImportTransfer {
	t.Helper()
	ts, err := imp.Transfers(context.Background(), items)
	if err != nil {
		t.Fatal(err)
	}
	if err := hooks.ValidateTransfers(ts); err != nil {
		t.Fatal(err)
	}
	out := map[string]hooks.ImportTransfer{}
	for _, tr := range ts {
		if tr.KeepsArchive() {
			out["#"+tr.ID] = tr
			continue
		}
		out[tr.Item+" "+tr.Data] = tr
	}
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
			// wordpress was made with database prefixing off, and comes over
			// as mysql.sql has it all the same.
			if u := find(items, "database_user:wordpress"); u == nil || len(u.DatabaseUser.Grants) != 1 ||
				u.DatabaseUser.Grants[0].Database != "database:acme_wp" || !slices.Equal(u.DatabaseUser.Grants[0].Privileges, []string{"SELECT"}) {
				t.Errorf("wordpress: %+v", u)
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
			// old.example.org's certificate has no key, and the CA bundle
			// beside example.com's is no certificate of the account's.
			for _, w := range []string{"PostgreSQL", "handler.php", "acme has a certificate in sslcerts/ without its key in sslkeys/", "shop.example.com",
				"gone@example.com", "HINFO", "@reboot", "/srv/shared"} {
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
			if h := got["database_user:wordpress passwordHash"]; h != "*9B500343BC52E2911172EB52AE5CF4847604C6E5" {
				t.Errorf("wordpress's hash: %q", h)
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

// A copy reads the archive with an importer opened for it, as the sync
// job does: where each item's data is and the secrets kept come from the
// account's settings and the home, read within homedir.tar, whatever was
// read before, and the scan takes nothing out of the archive to read it.
func TestCopyOnItsOwn(t *testing.T) {
	for _, form := range []struct {
		name, top string
		homeTar   bool
	}{
		{"pkgacct", "cpmove-acme", true},
		{"cPanel backup", "backup-11.17.2026_01-00-00_acme", false},
	} {
		t.Run(form.name, func(t *testing.T) {
			u := uploaded(t, form.top, form.homeTar, nil)
			inv := u.scan()
			if inv.Source.Version != "pkgacct 10" || inv.Source.Hostname != "cpanel.example.net" {
				t.Errorf("the source: %+v", inv.Source)
			}
			if _, err := u.env.Machine.Backend().Files.Stat(context.Background(), remote.StagingDir(u.id)+"/.cpanel"); err == nil {
				t.Error("the scan took something out of the archive to read it")
			}
			items := inv.Accounts[0].Items
			if db := find(items, "database:acme_shop"); db == nil || db.Database.Engine != "mariadb" || db.Database.Version != "10.6" {
				t.Errorf("acme_shop, whose dump is larger than its start: %+v", db)
			}
			imp := u.open()
			ts := transfersOf(t, imp, items)
			home := form.top + "/homedir/"
			if form.homeTar {
				home = ""
				if tr := ts["#"+homeID("acme")]; tr.Path != "cpmove-acme/homedir.tar" || tr.SizeBytes == 0 {
					t.Errorf("homedir.tar's transfer: %+v", tr)
				}
			}
			if tr := ts["mailbox:jo@example.com mail"]; tr.Path != home+"mail/example.com/jo" {
				t.Errorf("jo's transfer: %+v", tr)
			}
			got := secretsOf(t, imp, items)
			if h := got["mailbox:jo@example.com passwordHash"]; !strings.HasPrefix(h, "{SHA512-CRYPT}$6$saltsalt$") {
				t.Errorf("jo's hash, read for a copy: %q", h)
			}
			// Secrets alone, with nothing read before them.
			if h := secretsOf(t, u.open(), items)["mailbox:jo@example.com passwordHash"]; !strings.HasPrefix(h, "{SHA512-CRYPT}$6$saltsalt$") {
				t.Errorf("jo's hash, read alone: %q", h)
			}
		})
	}
}

// A renewal leaves the certificate it replaces beside it, with a key of
// its own: the inventory, the copy and the key kept are all the newer
// one's.
// A certificate's chain is its certificate with those of the CA bundle
// cPanel keeps beside it, which the importer writes itself where the
// certificate's pem data goes, in PEM and without a key.
func TestCertificateChain(t *testing.T) {
	defer func(old func() time.Time) { now = old }(now)
	now = func() time.Time { return time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC) }
	ctx := context.Background()
	for _, form := range []struct {
		top     string
		homeTar bool
	}{{"cpmove-acme", true}, {"backup-11.17.2026_01-00-00_acme", false}} {
		u := uploaded(t, form.top, form.homeTar, nil)
		imp := u.open()
		inv, err := imp.Scan(ctx)
		if err != nil {
			t.Fatal(err)
		}
		cert := find(inv.Accounts[0].Items, "certificate:example.com")
		if cert == nil {
			t.Fatal("no certificate:example.com")
		}
		tr := transfersOf(t, imp, []capabilities.ArchiveItem{*cert})["certificate:example.com pem"]
		if !imp.Copies(tr) {
			t.Fatalf("%s: the importer doesn't write the chain itself: %+v", form.top, tr)
		}
		dest := remote.StagingDir(u.id) + "/acme/certificate/example.com.pem"
		target := source.CopyTarget{Dest: dest, MaxBytes: 1 << 20, Write: func(ctx context.Context, data []byte) error {
			return remote.WriteFile(ctx, u.env.Agent, u.id, dest, data)
		}}
		stats, err := u.open().Copy(ctx, tr, target)
		if err != nil {
			t.Fatal(err)
		}
		got, err := u.env.Machine.Backend().Files.ReadFile(ctx, dest, 1<<20)
		if err != nil || stats.Files != 1 || stats.Bytes != int64(len(got)) {
			t.Fatalf("%s: the chain written: %+v, %d bytes, %v", form.top, stats, len(got), err)
		}
		var names []string
		for rest := got; ; {
			var b *pem.Block
			if b, rest = pem.Decode(rest); b == nil {
				break
			}
			c, err := x509.ParseCertificate(b.Bytes)
			if b.Type != "CERTIFICATE" || err != nil {
				t.Fatalf("%s: the chain holds a %s", form.top, b.Type)
			}
			names = append(names, c.Subject.CommonName)
		}
		if !slices.Equal(names, []string{"example.com", "Example Intermediate CA"}) {
			t.Errorf("%s: the chain: %v", form.top, names)
		}
		target.MaxBytes = 100
		if _, err := imp.Copy(ctx, tr, target); err == nil || !strings.Contains(err.Error(), "room") {
			t.Errorf("%s: a chain with no room for it: %v", form.top, err)
		}
	}
}

func TestRenewedCertificate(t *testing.T) {
	defer func(old func() time.Time) { now = old }(now)
	now = func() time.Time { return time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC) }
	cert, key := fixtures.CPanelCertificate("example.com", []string{"example.com", "www.example.com"}, time.Date(2037, 1, 1, 0, 0, 0, 0, time.UTC), 3)
	u := uploaded(t, "cpmove-acme", true, map[string]string{
		"sslcerts/example_com_99999_88888_1830297599_fedcba9876543210.crt": cert,
		"sslkeys/99999_88888_fedcba9876543210.key":                         key,
	})
	inv := u.scan()
	items := inv.Accounts[0].Items
	c := find(items, "certificate:example.com")
	if c == nil || !c.Certificate.NotAfter.Equal(time.Date(2037, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("the certificate: %+v", c)
	}
	if warned(inv, "more than one account") {
		t.Errorf("the renewal reads as a certificate of another account: %+v", inv.Warnings)
	}
	imp := u.open()
	if tr := transfersOf(t, imp, items)["certificate:example.com pem"]; tr.Path != "cpmove-acme/sslcerts/example_com_99999_88888_1830297599_fedcba9876543210.crt" {
		t.Errorf("the certificate's transfer: %+v", tr)
	}
	if k := secretsOf(t, imp, items)["certificate:example.com key"]; k != key {
		t.Errorf("the key kept isn't the renewal's: %q", k)
	}
}

// A directory protected with cPanel's Directory Privacy has the site run
// where .htaccess files are read, and its password file come over from
// the home, as the site's data the migration places.
func TestDirectoryPrivacy(t *testing.T) {
	for _, form := range []struct {
		name, top string
		homeTar   bool
	}{
		{"pkgacct", "cpmove-acme", true},
		{"cPanel backup", "backup-11.17.2026_01-00-00_acme", false},
	} {
		t.Run(form.name, func(t *testing.T) {
			u := uploaded(t, form.top, form.homeTar, nil)
			imp := u.open()
			inv, err := imp.Scan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			res := imp.Htaccess()["site:example.com"]
			if !res.Apache || res.Home != "/home/acme" || res.User != "acme" || !slices.Equal(res.PasswordFiles, []string{"/home/acme/.htpasswds/public_html/designer/passwd"}) {
				t.Fatalf("example.com's .htaccess files: %+v", res)
			}
			if _, ok := imp.Htaccess()["site:shop.example.com"]; ok {
				t.Error("the shop has the .htaccess files of the site it is inside")
			}
			items := inv.Accounts[0].Items
			site := find(items, "site:example.com")
			if site == nil || !site.Site.Htaccess {
				t.Fatalf("example.com doesn't read its .htaccess files: %+v", site)
			}
			// The migration adds the password file to the site's data, as
			// it does after every scan.
			site.Data = append(site.Data, capabilities.ItemData{Name: "htpasswd-1", Type: capabilities.ContentFiles, Format: capabilities.FormatRaw})
			home := form.top + "/homedir/"
			if form.homeTar {
				home = ""
			}
			for name, imp := range map[string]*Importer{"after the scan": imp, "on its own": u.open()} {
				tr := transfersOf(t, imp, []capabilities.ArchiveItem{*site})["site:example.com htpasswd-1"]
				if tr.Path != home+".htpasswds/public_html/designer/passwd" || tr.SizeBytes == 0 {
					t.Errorf("%s, the password file's transfer: %+v", name, tr)
				}
			}
		})
	}
}

// What cPanel's mail does that doesn't come over is in the plan: domain
// forwarders, filters, copies a mailbox forwards, mail to the account's
// own mailbox and what that mailbox holds, and pipes; the pipe of an
// automatic reply that comes over isn't.
func TestMailLeftBehind(t *testing.T) {
	inv := uploaded(t, "cpmove-acme", true, map[string]string{
		"vad/example.com":                   "example.com: example.org\n",
		"vf/example.com":                    "# Exim filter - auto-generated by cPanel.\nif $header_subject: contains \"SPAM\" then save \"/dev/null\" endif\n",
		"homedir/etc/example.com/jo/filter": "# Exim filter\nif $header_from: contains \"boss\" then deliver \"jo@outside.example\" endif\n",
		"va/example.com": "jo@example.com: jo@example.com, boss@outside.example\nowner@example.com: acme\n" +
			"sales@example.com: sales@example.com,\"|/usr/local/cpanel/bin/autorespond sales@example.com /home/acme/.autorespond\"\n" +
			"pipe@example.com: \"|/home/acme/bin/handler.php\"\n*: acme\n",
	}).scan()
	items := inv.Accounts[0].Items
	for _, w := range []string{
		"forwards all its mail to the same addresses at example.org",
		"example.com has mail filters",
		"jo@example.com has mail filters of its own",
		"forwards a copy to boss@outside.example",
		"Mail to owner@example.com goes to acme's own mailbox",
		"Mail to addresses example.com doesn't have goes to acme's own mailbox",
		"own mailbox, mail/ in its home, holds",
		"piped to the program |/home/acme/bin/handler.php",
	} {
		if !warned(inv, w) {
			t.Errorf("no warning that %s among %+v", w, inv.Warnings)
		}
	}
	if warned(inv, "autorespond") {
		t.Errorf("the automatic reply's pipe is warned of: %+v", inv.Warnings)
	}
	if find(items, "mail_alias:jo@example.com") != nil {
		t.Error("a mailbox's forward came over as an alias of its address")
	}
	if find(items, "autoresponder:sales@example.com") == nil {
		t.Error("sales's automatic reply didn't come over")
	}
}

// The new-migration screen names cPanel and its fields from its catalog,
// in the words the source gives in English.
func TestCatalogWords(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "ui", "src", "modules", "migration", "screens", "messages", "en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var catalog map[string]string
	if err := json.Unmarshal(raw, &catalog); err != nil {
		t.Fatal(err)
	}
	s, _ := source.Lookup(Name)
	words := map[string]string{"migration.source.cpanel.title": s.Title, "migration.source.cpanel.description": s.Description}
	for _, f := range s.Fields {
		words["migration.source.cpanel.field."+f.Name+".title"] = f.Title
		words["migration.source.cpanel.field."+f.Name+".description"] = f.Description
	}
	for id, want := range words {
		if got := catalog[id]; got != want {
			t.Errorf("the screens' catalog says %q as %s, which the source says as %q", got, id, want)
		}
	}
}

// repack is an archive with files added beside those it has, by their
// paths in it; with no archive, one of those files alone.
func repack(t *testing.T, archive []byte, extra map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	if archive != nil {
		zr, err := gzip.NewReader(bytes.NewReader(archive))
		if err != nil {
			t.Fatal(err)
		}
		tr := tar.NewReader(zr)
		for {
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := tw.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
			if _, err := io.Copy(tw, tr); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(extra)) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(extra[name])), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, extra[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// An account whose archive can't be read is left out of the plan with
// why, and the others come over all the same; an archive whose only
// account can't be read fails the scan.
func TestUnreadableAccount(t *testing.T) {
	ctx := context.Background()
	bad := map[string]string{"cpmove-bad/cp/bad": "USER=bad\nDNS=bad.example\n", "cpmove-bad/homedir.tar": "this isn't a tar"}
	env := remotetest.New(t)
	id := store.NewID("mig")
	u := &upload{t: t, env: env, id: id, p: stage(t, env, id, "upload/two.tar.gz", repack(t, fixtures.CPanelBackup("cpmove-acme", true), bad))}
	inv := u.scan()
	if len(inv.Accounts) != 1 || inv.Accounts[0].Account.Slug != "acme" {
		t.Fatalf("accounts: %+v", inv.Accounts)
	}
	if !warned(inv, "bad doesn't come over, as its archive can't be read") {
		t.Errorf("nothing says why bad doesn't come over: %+v", inv.Warnings)
	}
	items := inv.Accounts[0].Items
	if tr := transfersOf(t, u.open(), items)["mailbox:jo@example.com mail"]; tr.Archive != homeID("acme") {
		t.Errorf("jo's mail: %+v", tr)
	}
	if h := secretsOf(t, u.open(), items)["mailbox:jo@example.com passwordHash"]; !strings.HasPrefix(h, "{SHA512-CRYPT}$6$saltsalt$") {
		t.Errorf("jo's hash: %q", h)
	}

	only := &upload{t: t, env: env, id: id, p: stage(t, env, id, "upload/bad.tar.gz", repack(t, nil, bad))}
	if _, err := only.open().Scan(ctx); err == nil || !strings.Contains(err.Error(), "reading bad's archive") {
		t.Errorf("a scan of an archive whose only account can't be read: %v", err)
	}
}

// A mailbox of a domain the account no longer has, whose mail its home
// keeps, comes over with its mail and hash; and what is chosen that no
// archive has, as from a plan older than the archive, isn't copied.
func TestMailOfDomainGone(t *testing.T) {
	u := uploaded(t, "cpmove-acme", false, map[string]string{
		"homedir/etc/gone.example/passwd":                                   "old:x:1001:1001::/home/acme/mail/gone.example/old:/home/acme\n",
		"homedir/etc/gone.example/shadow":                                   "old:$6$gonesalt$abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcdefghijklmnopqrstu:19700::::::\n",
		"homedir/mail/gone.example/old/cur/1700000400.M5P1.cpanel,S=90:2,S": "Subject: Still here\n\nOld mail.\n",
	})
	items := u.scan().Accounts[0].Items
	box := find(items, "mailbox:old@gone.example")
	if box == nil {
		t.Fatal("old@gone.example isn't listed")
	}
	if tr := transfersOf(t, u.open(), items)["mailbox:old@gone.example mail"]; tr.Path != "cpmove-acme/homedir/mail/gone.example/old" {
		t.Errorf("old@gone.example's mail: %+v", tr)
	}
	if h := secretsOf(t, u.open(), []capabilities.ArchiveItem{*box})["mailbox:old@gone.example passwordHash"]; !strings.HasPrefix(h, "{SHA512-CRYPT}$6$gonesalt$") {
		t.Errorf("old@gone.example's hash: %q", h)
	}

	stale := capabilities.ArchiveItem{Type: capabilities.ItemSite, Key: "site:elsewhere.example", Title: "elsewhere.example",
		Site: &capabilities.SiteItem{Domain: "elsewhere.example"}, Data: []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}}}
	if _, err := u.open().Transfers(context.Background(), append(items, stale)); err == nil || !strings.Contains(err.Error(), "scan again") {
		t.Errorf("a site no archive has: %v", err)
	}
}

// counting is an agent that counts the operations it is asked for.
type counting struct {
	agent.Client
	mu  sync.Mutex
	ops map[string]int
}

func (c *counting) Call(ctx context.Context, op string, input json.RawMessage, opts agent.CallOptions) (json.RawMessage, error) {
	c.mu.Lock()
	c.ops[op]++
	c.mu.Unlock()
	return c.Client.Call(ctx, op, input, opts)
}

// A scan reads an archive the same few times however much the account
// has: once to list it, once for the settings and once for the dumps'
// starts, and for the home once more to list homedir.tar and once for the
// mail settings and the .htaccess files together.
func TestScanReads(t *testing.T) {
	ctx := context.Background()
	for _, form := range []struct {
		top          string
		homeTar      bool
		lists, reads int
	}{
		{"cpmove-acme", true, 2, 3},
		{"backup-11.17.2026_01-00-00_acme", false, 1, 3},
	} {
		u := uploaded(t, form.top, form.homeTar, nil)
		c := &counting{Client: u.env.Agent, ops: map[string]int{}}
		ar, err := remote.OpenArchive(ctx, c, u.id, u.p)
		if err != nil {
			t.Fatal(err)
		}
		s, _ := source.Lookup(Name)
		imp, err := s.Open(ctx, source.Env{Migration: u.id, Reach: source.ReachUpload, Archive: ar})
		if err != nil {
			t.Fatal(err)
		}
		inv, err := imp.Scan(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if rep := imp.(source.HtaccessReporter).Htaccess()["site:example.com"]; !rep.Apache || len(inv.Accounts) != 1 {
			t.Fatalf("%s: the scan read %d accounts, example.com's .htaccess %+v", form.top, len(inv.Accounts), rep)
		}
		if c.ops["migration.ListArchive"] != form.lists || c.ops["migration.ReadArchive"] != form.reads {
			t.Errorf("%s: the scan asked for %v", form.top, c.ops)
		}
	}
}
