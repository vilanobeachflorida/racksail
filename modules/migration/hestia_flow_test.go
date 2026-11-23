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
	"github.com/vilanobeachflorida/racksail/modules/migration/hestia"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	fixture "github.com/vilanobeachflorida/racksail/test/fixtures/migration/hestia"
)

// A HestiaCP backup uploaded, and a VestaCP one fetched over HTTPS, come
// over through the importer: scanned from the settings in the backup,
// planned with nothing blocked, each site's files and mailbox's mail taken
// out of the archives the backup holds of them, with only what belongs to
// it, the dumps decompressed, imported with previews and finished without
// a trace in the staging directory.
func TestMigrationFromHestiaBackup(t *testing.T) {
	for i, vesta := range []bool{false, true} {
		t.Run(map[bool]string{false: "hestia upload", true: "vesta download"}[vesta], func(t *testing.T) {
			f := newFlow(t, fmt.Sprintf("192.0.2.%d", 160+i))
			ctx := context.Background()
			backup := fixture.Backup(vesta)
			sum := sha256.Sum256(backup)
			id := store.NewID("mig")
			spec := MigrationSpec{Name: "Acme's backup", Source: hestia.Name}
			if vesta {
				url := "https://198.51.100.30/backups/" + fixture.Name
				t.Cleanup(remote.SimulateDownload(url, &remote.SimDownload{Data: backup}))
				spec.Settings = source.Settings{Reach: source.ReachDownload, Download: &source.DownloadSettings{URL: url, SHA256: hex.EncodeToString(sum[:])}}
			} else {
				spec.Settings = source.Settings{Upload: &source.UploadSettings{Name: fixture.Name, SizeBytes: int64(len(backup)), SHA256: hex.EncodeToString(sum[:])}}
			}
			f.MustApply(t, changeset.Request{Changes: []changeset.Change{{
				Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
			}}})
			if !vesta {
				srv := f.server(t, f.Admin)
				parts := make([]int, remote.PartsOf(int64(len(backup))))
				for i := range parts {
					parts[i] = i
				}
				if st := upload(t, srv.URL+"/api/v1/migration", id, backup, parts...); !st.Complete {
					t.Fatalf("the upload = %+v", st)
				}
			}

			f.act(t, id, ActionScan, nil)
			mig := f.get(t, id)
			inv := mig.Status.Inventory
			if inv == nil || len(inv.Accounts) != 1 || inv.Accounts[0].Account.Slug != fixture.User {
				t.Fatalf("the inventory = %+v (%s)", inv, mig.Status.Failed)
			}
			if want := map[bool]string{false: "hestiacp", true: "vestacp"}[vesta]; inv.Source.Product != want {
				t.Errorf("the source = %+v", inv.Source)
			}
			if len(mig.Status.Unsupported) != 0 || mig.Status.Plan == nil || mig.Status.Plan.Blocked {
				t.Fatalf("the plan = %+v, unsupported %+v", mig.Status.Plan, mig.Status.Unsupported)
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
			info := stagedPath(t, mig, "mailbox:info@example.com", "mail")
			if !strings.Contains(read(info+"/cur/"+map[bool]string{false: "1700000000.M1P1.mail:2,S", true: "1600000000.M1P1.mail:2,S"}[vesta]), "Subject: Hello") {
				t.Error("info's mail didn't come over")
			}
			for _, p := range []string{site + "/private", site + "/public_html", site + "/notes.txt"} {
				if f.exists(t, p) {
					t.Errorf("%s came over", p)
				}
			}
			if vesta {
				if got := read(site + "/index.html"); got != "<h1>Acme</h1>\n" {
					t.Errorf("the site's index = %q", got)
				}
				if got := read(stagedPath(t, mig, "database:acme_wp", "dump")); got != fixture.MySQLDump {
					t.Errorf("the dump came out as %q", got)
				}
			} else {
				if got := read(site + "/index.php"); got != fixture.Index {
					t.Errorf("the site's index = %q", got)
				}
				if !f.exists(t, site+"/assets/logo.svg") || !f.exists(t, site+"/.htaccess") {
					t.Error("the site's files didn't all come over")
				}
				blog := stagedPath(t, mig, "site:blog.example.net", "files")
				if !f.exists(t, blog+"/public/index.php") || !f.exists(t, blog+"/bootstrap.php") {
					t.Error("the blog didn't come over with the app beside its web root")
				}
				if f.exists(t, info+"/cur/1700000200.M3P1.mail:2,") || !f.exists(t, info+"/.Sent/cur/1700000300.M4P1.mail:2,S") {
					t.Error("info's Maildir isn't its own")
				}
				if got := read(stagedPath(t, mig, "database:acme_shop", "dump")); got != fixture.MariaDBDump {
					t.Errorf("the MariaDB dump came out as %q", got)
				}
				if got := read(stagedPath(t, mig, "database:acme_blog", "dump")); got != fixture.PostgresDump {
					t.Errorf("the PostgreSQL dump came out as %q", got)
				}
			}
			if f.exists(t, remote.StagingDir(id)+"/.nested") {
				t.Error("the archives taken out of the backup stayed once their data was copied")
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
				t.Error("finishing left the copies or the backup")
			}
		})
	}
}

// A backup whose exclusions kept a mailbox's mail out of it comes over
// without that mail, and the copies don't look for it in the archive; a
// site served from a folder of another site's files that stays behind
// leaves that folder to the other site's copy.
func TestMigrationFromHestiaBackupWithExclusions(t *testing.T) {
	f := newFlow(t, "192.0.2.170")
	files := fixture.Files(false)
	files["hestia/backup-excludes.conf"] = []byte("WEB=''\nMAIL='example.com:sales'\nDB=''\nUSER=''\n")
	files["mail/example.com/accounts.tar.zst"] = fixture.Compress(fixture.Pack(map[string][]byte{
		"info/cur/1700000000.M1P1.mail:2,S": []byte("From: jo@example.net\r\nSubject: Hello\r\n\r\nHi.\r\n"),
		"info/new/":                         nil,
		"info/tmp/":                         nil,
	}), false)
	files["web/example.com/hestia/web.conf"] = []byte(strings.Replace(string(files["web/example.com/hestia/web.conf"]), "CUSTOM_DOCROOT=''",
		"CUSTOM_DOCROOT='/home/acme/web/blog.example.net/public_html/shop'", 1))
	files["web/blog.example.net/domain_data.tar.zst"] = fixture.Compress(fixture.Pack(map[string][]byte{
		"public_html/public/index.php": []byte("<?php require __DIR__.'/../bootstrap.php';\n"),
		"public_html/bootstrap.php":    []byte("<?php\n"),
		"public_html/shop/index.html":  []byte("<h1>Shop</h1>\n"),
	}), false)
	backup := fixture.Pack(files)
	sum := sha256.Sum256(backup)
	id := store.NewID("mig")
	spec := MigrationSpec{Name: "Acme's backup", Source: hestia.Name,
		Settings: source.Settings{Upload: &source.UploadSettings{Name: fixture.Name, SizeBytes: int64(len(backup)), SHA256: hex.EncodeToString(sum[:])}}}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
	}}})
	srv := f.server(t, f.Admin)
	parts := make([]int, remote.PartsOf(int64(len(backup))))
	for i := range parts {
		parts[i] = i
	}
	if st := upload(t, srv.URL+"/api/v1/migration", id, backup, parts...); !st.Complete {
		t.Fatalf("the upload = %+v", st)
	}
	f.act(t, id, ActionScan, nil)
	mig := f.get(t, id)
	if mig.Status.Plan == nil || mig.Status.Plan.Blocked {
		t.Fatalf("the plan = %+v (%s)", mig.Status.Plan, mig.Status.Failed)
	}

	// example.com, its job and its FTP user stay behind.
	mig.Spec.Selection.Skip = []string{"site:example.com", "certificate:example.com", "cron_job:acme-1", "sftp_user:acme_deploy"}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: KindMigration, ID: id, Spec: modulestest.JSON(t, mig.Spec)}}})
	f.act(t, id, ActionSync, nil)
	mig = f.get(t, id)
	if mig.Status.Stage != StageSynced {
		t.Fatalf("after the copy: %s, %+v", mig.Status.Stage, mig.Status.Transfers)
	}
	for _, tr := range mig.Status.Transfers {
		if tr.Error != "" {
			t.Errorf("%s %s: %s", tr.Item, tr.Data, tr.Error)
		}
		if tr.Item == "mailbox:sales@example.com" {
			t.Errorf("sales's mail is copied: %+v", tr)
		}
	}
	blog := stagedPath(t, mig, "site:blog.example.net", "files")
	for _, p := range []string{blog + "/shop/index.html", blog + "/public/index.php", blog + "/bootstrap.php"} {
		if !f.exists(t, p) {
			t.Errorf("%s didn't come over", p)
		}
	}
	if !f.exists(t, stagedPath(t, mig, "mailbox:info@example.com", "mail")+"/cur/1700000000.M1P1.mail:2,S") {
		t.Error("info's mail didn't come over")
	}
	f.importAll(t, id)
	if mig = f.get(t, id); mig.Status.Stage != StageImported {
		t.Fatalf("after the import: %s %+v", mig.Status.Stage, mig.Status.Imports)
	}
}
