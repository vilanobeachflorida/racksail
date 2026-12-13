package migration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/cpanel"
	"github.com/vilanobeachflorida/racksail/modules/migration/cwp"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

// A live cPanel transfer copies the archives over SSH from its scan on, so
// rsync, and sshpass for a password, are there from the scan on.
func TestCPanelSoftware(t *testing.T) {
	live := func(opts map[string]string) MigrationSpec {
		return MigrationSpec{Source: cpanel.Name, Settings: source.Settings{Reach: source.ReachAPI,
			API: &source.APISettings{URL: "https://cpanel.example.net:2087"}, Options: opts}}
	}
	withPassword := live(map[string]string{"hostKey": "SHA256:x", "password": "mig/options.password"})
	if got := scanSoftware(withPassword); !slices.Contains(got, "rsync") || !slices.Contains(got, "sshpass") {
		t.Errorf("a scan with a password takes %v", got)
	}
	if got := syncSoftware(withPassword, MigrationStatus{}); !slices.Contains(got, "sshpass") || !slices.Contains(got, "curl") {
		t.Errorf("copies with a password take %v", got)
	}
	withKey := live(map[string]string{"hostKey": "SHA256:x", "key": "mig/options.key"})
	if got := scanSoftware(withKey); !slices.Contains(got, "rsync") || slices.Contains(got, "sshpass") {
		t.Errorf("a scan with a key takes %v", got)
	}
	uploaded := MigrationSpec{Source: cpanel.Name, Settings: source.Settings{Upload: &source.UploadSettings{Name: "cpmove-acme.tar.gz"}}}
	if got := scanSoftware(uploaded); len(got) != 0 {
		t.Errorf("a scan of an upload takes %v", got)
	}
}

// A cPanel account's archive, uploaded, is scanned, copied, imported and
// finished like any other source's, both as pkgacct packs it, with the
// home directory in homedir.tar, and as cPanel's own backups lay it out.
func TestMigrationFromCPanelArchive(t *testing.T) {
	for i, form := range []struct {
		name, top string
		homeTar   bool
	}{
		{"pkgacct", "cpmove-acme", true},
		{"backup", "backup-11.17.2026_01-00-00_acme", false},
	} {
		t.Run(form.name, func(t *testing.T) {
			f := newFlow(t, fmt.Sprintf("192.0.2.%d", 160+i))
			ctx := context.Background()
			id := uploadCPanel(t, f, fixtures.CPanelBackup(form.top, form.homeTar), form.top+".tar.gz")

			f.act(t, id, ActionScan, nil)
			mig := f.get(t, id)
			if inv := mig.Status.Inventory; inv == nil || len(inv.Accounts) != 1 || inv.Accounts[0].Account.Slug != "acme" {
				t.Fatalf("the inventory = %+v", inv)
			}
			if mig.Status.Plan == nil || mig.Status.Plan.Blocked {
				t.Fatalf("the plan = %+v, unsupported %+v", mig.Status.Plan, mig.Status.Unsupported)
			}

			f.act(t, id, ActionSync, nil)
			mig = f.get(t, id)
			if len(mig.Status.Transfers) == 0 {
				t.Fatal("nothing was copied")
			}
			for _, tr := range mig.Status.Transfers {
				if tr.Error != "" || tr.Method != "archive" {
					t.Errorf("%s %s: %s, %d files, %s", tr.Item, tr.Data, tr.Method, tr.Files, tr.Error)
				}
			}
			files := f.Machine.Backend().Files
			read := func(p string) string {
				t.Helper()
				data, err := files.ReadFile(ctx, p, 1<<20)
				if err != nil {
					t.Errorf("%s: %v", p, err)
				}
				return string(data)
			}
			site := stagedPath(t, mig, "site:example.com", "files")
			if got := read(site + "/wp-config.php"); !strings.Contains(got, "acme_wp") {
				t.Errorf("example.com's settings = %q", got)
			}
			if f.exists(t, site+"/shop/index.php") {
				t.Error("the shop's files came over with example.com's")
			}
			if got := read(stagedPath(t, mig, "site:shop.example.com", "files") + "/index.php"); !strings.Contains(got, "The shop") {
				t.Errorf("the shop's index = %q", got)
			}
			// example.net's document root is public in its directory, which
			// comes over whole, its app beside the root included.
			net := stagedPath(t, mig, "site:example.net", "files")
			if got := read(net + "/public/index.html"); !strings.Contains(got, "Example net") {
				t.Errorf("example.net's index = %q", got)
			}
			if got := read(net + "/app/config.php"); !strings.Contains(got, "debug") {
				t.Errorf("example.net's app = %q", got)
			}
			jo := stagedPath(t, mig, "mailbox:jo@example.com", "mail")
			if got := read(jo + "/cur/1700000000.M1P1.cpanel,S=120:2,S"); !strings.Contains(got, "Subject: Hello") {
				t.Errorf("jo's message = %q", got)
			}
			if got := read(stagedPath(t, mig, "database:acme_wp", "dump")); !strings.Contains(got, "Hello from cPanel") {
				t.Errorf("acme_wp's dump = %q", got)
			}
			// example.com's certificate stays behind, as nothing here
			// imports certificates, so its chain isn't written.
			if f.exists(t, stagedPath(t, mig, "certificate:example.com", "pem")) || slices.ContainsFunc(mig.Status.Transfers, func(tr TransferState) bool { return tr.Item == "certificate:example.com" }) {
				t.Error("example.com's certificate was copied, though nothing here imports it")
			}
			if f.exists(t, remote.StagingDir(id)+"/.nested") {
				t.Error("homedir.tar stayed once its data was copied")
			}

			f.importAll(t, id)
			mig = f.get(t, id)
			if mig.Status.Stage != StageImported || len(mig.Status.Imports) != 1 {
				t.Fatalf("after the import: %s %+v", mig.Status.Stage, mig.Status.Imports)
			}
			if h := mailHash(t, f, mig.Status.Imports[0], "mailbox:jo@example.com"); h != "{SHA512-CRYPT}$6$saltsalt$bZNX9GgH0f4X/muOi1U0zD/PMonkGEUgUI5z44812G9vqiCTS8/mx4Waq8Tl2Qzd7V1d65kc3fLZMKYBN8STY/" {
				t.Errorf("jo's mailbox came with the hash %q", h)
			}
			if !slices.ContainsFunc(mig.Status.Previews, func(p PreviewLink) bool { return p.Item == "site:example.com" }) {
				t.Errorf("previews = %+v", mig.Status.Previews)
			}
			f.act(t, id, ActionFinish, nil)
			if f.exists(t, remote.StagingDir(id)) {
				t.Error("finishing left the copies or the upload")
			}
		})
	}
}

// uploadCPanel makes a migration from a cPanel archive and uploads the
// archive, as the migration's screen does.
func uploadCPanel(t *testing.T, f *flow, archive []byte, name string) store.ID {
	t.Helper()
	srv := f.server(t, f.Admin)
	sum := sha256.Sum256(archive)
	id := store.NewID("mig")
	spec := MigrationSpec{Name: "Acme's cPanel account", Source: cpanel.Name, Settings: source.Settings{
		Upload: &source.UploadSettings{Name: name, SizeBytes: int64(len(archive)), SHA256: hex.EncodeToString(sum[:])},
	}}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
	}}})
	parts := make([]int, remote.PartsOf(int64(len(archive))))
	for i := range parts {
		parts[i] = i
	}
	if st := upload(t, srv.URL+"/api/v1/migration", id, archive, parts...); !st.Complete {
		t.Fatalf("the upload = %+v", st)
	}
	return id
}

// The password files of the directories cPanel's Directory Privacy
// protects come over out of homedir.tar into the account's .htpasswds
// directory, and the site's copied .htaccess names them there.
func TestCPanelDirectoryPrivacy(t *testing.T) {
	files := capabilitiestest.NewFiles()
	f := newFlowWith(t, "192.0.2.163", fixtures.CWP(), cwp.Queries, modulestest.StandIn("files", capabilities.Files.Provide(files)))
	f.TurnOn(t, "files")
	ctx := context.Background()
	id := uploadCPanel(t, f, fixtures.CPanelBackup("cpmove-acme", true), "cpmove-acme.tar.gz")
	f.act(t, id, ActionScan, nil)
	mig := f.get(t, id)
	if !slices.ContainsFunc(mig.Status.Plan.Warnings, func(w Warning) bool {
		return w.Code == "htaccess_passwords" && w.Params["files"] == "/home/acme/.htpasswds/public_html/designer/passwd"
	}) {
		t.Errorf("the plan doesn't say the designer directory's password file comes over: %+v", mig.Status.Plan.Warnings)
	}
	f.act(t, id, ActionSync, nil)
	mig = f.get(t, id)
	if staged := stagedPath(t, mig, "site:example.com", "htpasswd-1"); !f.exists(t, staged) {
		t.Fatalf("the password file wasn't copied to %s", staged)
	}
	f.importAll(t, id)
	mig = f.get(t, id)
	if len(mig.Status.Imports) != 1 {
		t.Fatalf("imports = %+v", mig.Status.Imports)
	}
	acct := mig.Status.Imports[0].Accounts["acme"]
	r, err := files.Open(ctx, acct, ".htpasswds/example.com/htpasswd-1")
	if err != nil {
		t.Fatalf("the password file isn't in the account's files: %v", err)
	}
	data, _ := io.ReadAll(r)
	_ = r.Close()
	if !strings.HasPrefix(string(data), "designer:$apr1$") {
		t.Errorf("the password file holds %q", data)
	}
	root, _ := files.Root(ctx, f.Store, acct)
	ht, err := f.Machine.Backend().Files.ReadFile(ctx, stagedPath(t, mig, "site:example.com", "files")+"/designer/.htaccess", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if want := root + "/.htpasswds/example.com/htpasswd-1"; !strings.Contains(string(ht), want) || strings.Contains(string(ht), "/home/acme/.htpasswds") {
		t.Errorf("the designer directory's copied .htaccess doesn't name %s:\n%s", want, ht)
	}
}

// mailHash is the password hash the mail module was given for a mailbox
// of the account acme an import made.
func mailHash(t *testing.T, f *flow, rec ImportRecord, mailbox string) string {
	t.Helper()
	for _, req := range f.mail.imports() {
		if req.Scope.ID == rec.Accounts["acme"] {
			h, _ := req.Secret(mailbox, "passwordHash")
			return h
		}
	}
	t.Fatal("the mail module wasn't asked to import acme's mail")
	return ""
}

// A cPanel server reached live, through WHM's API with root's token and
// over SSH as root with its password: the scan has pkgacct pack each
// account's settings and reads the rest on the server, an account whose
// settings can't be had left out with why; the sync has the account's
// archive made whole and takes each item's data out of it, homedir.tar's
// only while it is copied from; the import brings the mailboxes' hashes
// as the server has them after the copy.
func TestMigrationFromCPanelLive(t *testing.T) {
	sim := fixtures.NewCPanelServer("whm-token", nil)
	sim.Polls = 1
	f := newFlowOf(t, "192.0.2.170", sim, cpanel.Queries)
	whm := httptest.NewUnstartedServer(sim)
	whm.Config.ErrorLog = log.New(io.Discard, "", 0)
	whm.StartTLS()
	t.Cleanup(whm.Close)
	f.m.dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, whm.Listener.Addr().String())
	}
	ctx := context.Background()
	sum := sha256.Sum256(whm.Certificate().Raw)
	id := store.NewID("mig")
	spec := MigrationSpec{Name: "Old cPanel server", Source: cpanel.Name, Settings: source.Settings{
		Reach:   source.ReachAPI,
		API:     &source.APISettings{URL: "https://192.0.2.170:2087", CertSHA256: hex.EncodeToString(sum[:])},
		Options: map[string]string{"hostKey": f.src.Fingerprint},
	}}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
		Secrets: map[string]string{"settings.api.token": "whm-token", "settings.options.password": fixtures.CPanelRootPassword},
	}}})

	f.act(t, id, ActionScan, nil)
	mig := f.get(t, id)
	inv := mig.Status.Inventory
	if inv == nil || len(inv.Accounts) != 1 || inv.Accounts[0].Account.Slug != "acme" {
		t.Fatalf("the inventory = %+v", inv)
	}
	if inv.Source.Version != "11.124.0.5" || inv.Source.Hostname != "cpanel.example.net" {
		t.Errorf("the source = %+v", inv.Source)
	}
	if !slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool { return strings.Contains(w.Message, "broken doesn't come over") }) {
		t.Errorf("nothing says broken doesn't come over: %+v", inv.Warnings)
	}
	if mig.Status.Plan == nil || mig.Status.Plan.Blocked {
		t.Fatalf("the plan = %+v, unsupported %+v", mig.Status.Plan, mig.Status.Unsupported)
	}
	if rep := mig.Status.Htaccess["site:example.com"]; !rep.Apache {
		t.Errorf("example.com's .htaccess = %+v", rep)
	}
	if sim.Made() != 1 {
		t.Fatalf("the scan had %d archives made", sim.Made())
	}

	// jo changes the password after the scan.
	sim.Change(map[string]string{
		"homedir/etc/example.com/shadow": "jo:$6$renewedsalt$zyxwvutsrqponmlkjihgfedcbaZYXWVUTSRQPONMLKJIHGFEDCBA9876543210zyxwvutsrqpon:19700:0:99999:7:::\n",
	})
	f.act(t, id, ActionSync, nil)
	mig = f.get(t, id)
	if sim.Made() != 2 {
		t.Fatalf("the sync had %d archives made in all", sim.Made())
	}
	if len(mig.Status.Transfers) == 0 {
		t.Fatal("nothing was copied")
	}
	for _, tr := range mig.Status.Transfers {
		if tr.Error != "" || tr.Method != "archive" {
			t.Errorf("%s %s: %s, %d files, %s", tr.Item, tr.Data, tr.Method, tr.Files, tr.Error)
		}
	}
	files := f.Machine.Backend().Files
	read := func(p string) string {
		t.Helper()
		data, err := files.ReadFile(ctx, p, 1<<20)
		if err != nil {
			t.Errorf("%s: %v", p, err)
		}
		return string(data)
	}
	if got := read(stagedPath(t, mig, "site:example.com", "files") + "/wp-config.php"); !strings.Contains(got, "acme_wp") {
		t.Errorf("example.com's settings = %q", got)
	}
	if got := read(stagedPath(t, mig, "mailbox:jo@example.com", "mail") + "/cur/1700000000.M1P1.cpanel,S=120:2,S"); !strings.Contains(got, "Subject: Hello") {
		t.Errorf("jo's message = %q", got)
	}
	if got := read(stagedPath(t, mig, "database:acme_wp", "dump")); !strings.Contains(got, "Hello from cPanel") {
		t.Errorf("acme_wp's dump = %q", got)
	}
	if f.exists(t, remote.StagingDir(id)+"/.nested") {
		t.Error("homedir.tar stayed once its data was copied")
	}

	f.importAll(t, id)
	mig = f.get(t, id)
	if mig.Status.Stage != StageImported || len(mig.Status.Imports) != 1 {
		t.Fatalf("after the import: %s %+v", mig.Status.Stage, mig.Status.Imports)
	}
	if h := mailHash(t, f, mig.Status.Imports[0], "mailbox:jo@example.com"); !strings.HasPrefix(h, "{SHA512-CRYPT}$6$renewedsalt$") {
		t.Errorf("jo's mailbox came without the hash jo has now: %q", h)
	}
	for _, a := range sim.Auth() {
		if a != "whm root:whm-token" {
			t.Fatalf("WHM was asked with %q", a)
		}
	}
	f.act(t, id, ActionFinish, nil)
	if f.exists(t, remote.StagingDir(id)) {
		t.Error("finishing left the archives")
	}
}
