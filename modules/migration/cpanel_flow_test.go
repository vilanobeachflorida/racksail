package migration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/cpanel"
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
			srv := f.server(t, f.Admin)
			base := srv.URL + "/api/v1/migration"
			ctx := context.Background()
			archive := fixtures.CPanelBackup(form.top, form.homeTar)
			sum := sha256.Sum256(archive)
			id := store.NewID("mig")
			spec := MigrationSpec{Name: "Acme's cPanel account", Source: cpanel.Name, Settings: source.Settings{
				Upload: &source.UploadSettings{Name: form.top + ".tar.gz", SizeBytes: int64(len(archive)), SHA256: hex.EncodeToString(sum[:])},
			}}
			f.MustApply(t, changeset.Request{Changes: []changeset.Change{{
				Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
			}}})
			parts := make([]int, remote.PartsOf(int64(len(archive))))
			for i := range parts {
				parts[i] = i
			}
			if st := upload(t, base, id, archive, parts...); !st.Complete {
				t.Fatalf("the upload = %+v", st)
			}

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
			if f.exists(t, remote.StagingDir(id)+"/.nested") {
				t.Error("homedir.tar stayed once its data was copied")
			}

			f.importAll(t, id)
			mig = f.get(t, id)
			if mig.Status.Stage != StageImported || len(mig.Status.Imports) != 1 {
				t.Fatalf("after the import: %s %+v", mig.Status.Stage, mig.Status.Imports)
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
