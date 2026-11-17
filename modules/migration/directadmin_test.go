package migration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/directadmin"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	dafixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration/directadmin"
)

// A DirectAdmin backup, uploaded, comes over whole: scanned into the
// account on its package's plan, every item's data taken out of the
// backup, the dumps decompressed, the account's own mailbox out of the
// archive of its home within, the sites without their logs or the
// subdomains within them, imported with previews, and finished without a
// trace in the staging directory.
func TestMigrationFromDirectAdminBackup(t *testing.T) {
	for i, zst := range []bool{false, true} {
		t.Run(map[bool]string{false: "gzip", true: "zstd"}[zst], func(t *testing.T) {
			f := newFlow(t, []string{"192.0.2.170", "192.0.2.171"}[i])
			srv := f.server(t, f.Admin)
			base := srv.URL + "/api/v1/migration"
			ctx := context.Background()
			backup := dafixtures.UserBackup(zst)
			sum := sha256.Sum256(backup)
			id := store.NewID("mig")
			name := map[bool]string{false: "user.resell.acme.tar.gz", true: "user.resell.acme.tar.zst"}[zst]
			spec := MigrationSpec{Name: "Acme from DirectAdmin", Source: directadmin.Name, Settings: source.Settings{
				Reach:   source.ReachUpload,
				Upload:  &source.UploadSettings{Name: name, SizeBytes: int64(len(backup)), SHA256: hex.EncodeToString(sum[:])},
				Options: map[string]string{directadmin.OptionPHPVersions: "8.3, 8.1"},
			}}
			f.MustApply(t, changeset.Request{Changes: []changeset.Change{{
				Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
			}}})
			parts := make([]int, remote.PartsOf(int64(len(backup))))
			for i := range parts {
				parts[i] = i
			}
			if st := upload(t, base, id, backup, parts...); !st.Complete {
				t.Fatalf("the upload = %+v", st)
			}

			f.act(t, id, ActionScan, nil)
			mig := f.get(t, id)
			inv := mig.Status.Inventory
			if inv == nil || len(inv.Accounts) != 1 || inv.Accounts[0].Account.Plan != "plan:bronze" {
				t.Fatalf("the inventory = %+v", inv)
			}
			if len(mig.Status.Unsupported) != 0 || mig.Status.Plan == nil || mig.Status.Plan.Blocked {
				t.Fatalf("the plan = %+v, unsupported %+v", mig.Status.Plan, mig.Status.Unsupported)
			}
			if _, ok := mig.Status.Htaccess["site:shop.example.com"]; !ok {
				t.Errorf("the shop's .htaccess isn't reported: %+v", mig.Status.Htaccess)
			}

			f.act(t, id, ActionSync, nil)
			mig = f.get(t, id)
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
			if got := read(site + "/public_html/index.php"); got != dafixtures.IndexPHP {
				t.Errorf("the site's index = %q", got)
			}
			if got := read(site + "/private/settings.ini"); got != dafixtures.PrivateFile {
				t.Errorf("the site's private file = %q", got)
			}
			for _, p := range []string{"/logs", "/stats", "/public_ftp", "/private_html", "/public_html/blog", "/public_html/shop"} {
				if f.exists(t, site+p) {
					t.Errorf("%s came over with example.com", p)
				}
			}
			if got := read(stagedPath(t, mig, "site:blog.example.com", "files") + "/index.html"); got != dafixtures.BlogIndex {
				t.Errorf("the blog's index = %q", got)
			}
			if got := read(stagedPath(t, mig, "database:acme_wp", "dump")); got != dafixtures.WordPressSQL {
				t.Errorf("the compressed dump came out as %q", got)
			}
			if got := read(stagedPath(t, mig, "database:acme_shop", "dump")); got != dafixtures.ShopSQL {
				t.Errorf("the plain dump came out as %q", got)
			}
			if got := read(stagedPath(t, mig, "mailbox:info@example.com", "mail") + "/cur/1700000000.M1P1.da:2,S"); got != dafixtures.InfoMessage {
				t.Errorf("info's message = %q", got)
			}
			if got := read(stagedPath(t, mig, "mailbox:acme@example.com", "mail") + "/cur/1700000300.M4P1.da:2,S"); got != dafixtures.OwnMessage {
				t.Errorf("the account's own message = %q", got)
			}
			if got := read(stagedPath(t, mig, "certificate:example.com", "pem")); !strings.HasPrefix(got, "-----BEGIN CERTIFICATE-----") {
				t.Errorf("the certificate = %q", got)
			}
			if f.exists(t, remote.StagingDir(id)+"/.nested") {
				t.Error("the home's archive stayed once its mailbox was copied")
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
