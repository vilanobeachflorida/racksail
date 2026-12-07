package migration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

// panelSource reads a HestiaCP or VestaCP backup the way their importer
// does, with the framework alone: the backup's archive holds an archive of
// each site's files, one of each mail domain's mailboxes and a compressed
// dump of each database, which archive transfers with an ID take out for
// the archive transfers that read them, and the dumps come out
// decompressed.
const panelSource = "test-panel"

func init() {
	source.Register(source.Source{
		Name: panelSource, Title: "A panel's backup", Description: "An account from a HestiaCP or VestaCP backup.",
		Reaches: []source.Reach{source.ReachUpload},
		Open: func(_ context.Context, env source.Env) (hooks.Importer, error) {
			return &panelImporter{env: env}, nil
		},
	})
}

type panelImporter struct {
	env source.Env
	// panel is the directory the backup keeps its settings in, hestia or
	// vesta, and ext how it compresses what it holds.
	panel, ext string
}

var confPair = regexp.MustCompile(`([A-Z_]+)='([^']*)'`)

// panelConf reads the KEY='value' lines a panel keeps its settings in.
func panelConf(data []byte) []map[string]string {
	var out []map[string]string
	for line := range strings.SplitSeq(string(data), "\n") {
		rec := map[string]string{}
		for _, m := range confPair.FindAllStringSubmatch(line, -1) {
			rec[m[1]] = m[2]
		}
		if len(rec) > 0 {
			out = append(out, rec)
		}
	}
	return out
}

// conf reads settings files of the backup by their paths below the
// panel's directory.
func (p *panelImporter) conf(ctx context.Context, names ...string) (map[string][]map[string]string, error) {
	if p.panel == "" {
		entries, _, err := p.env.Archive.List(ctx)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			switch {
			case e.Name == "hestia/user.conf" || e.Name == "vesta/user.conf":
				p.panel, _, _ = strings.Cut(e.Name, "/")
			case strings.HasSuffix(e.Name, "/domain_data.tar.gz"):
				p.ext = ".gz"
			case strings.HasSuffix(e.Name, "/domain_data.tar.zst"):
				p.ext = ".zst"
			}
		}
		if p.panel == "" {
			return nil, fmt.Errorf("the archive isn't a HestiaCP or VestaCP backup")
		}
	}
	paths := make([]string, len(names))
	for i, n := range names {
		paths[i] = strings.ReplaceAll(n, "{panel}", p.panel)
	}
	files, err := p.env.Archive.ReadFiles(ctx, 0, paths...)
	if err != nil {
		return nil, err
	}
	out := map[string][]map[string]string{}
	for i, n := range names {
		out[n] = panelConf(files[paths[i]])
	}
	return out, nil
}

func (p *panelImporter) Scan(ctx context.Context) (*hooks.ImportInventory, error) {
	c, err := p.conf(ctx, "{panel}/user.conf", "{panel}/web.conf", "{panel}/mail.conf", "{panel}/db.conf")
	if err != nil {
		return nil, err
	}
	user := c["{panel}/user.conf"]
	if len(user) == 0 {
		return nil, fmt.Errorf("the backup has no user.conf")
	}
	acct := hooks.ImportAccount{Account: capabilities.ArchivedAccount{Slug: "acme", Name: user[0]["NAME"], Email: user[0]["CONTACT"]}}
	add := func(it capabilities.ArchiveItem) { acct.Items = append(acct.Items, it) }
	for _, w := range c["{panel}/web.conf"] {
		d := w["DOMAIN"]
		add(capabilities.ArchiveItem{Type: capabilities.ItemSite, Key: source.Key(capabilities.ItemSite, d), Title: d,
			Site: &capabilities.SiteItem{Domain: d, Aliases: strings.Fields(w["ALIAS"]), Runtime: "static"},
			Data: []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}}})
	}
	for _, md := range c["{panel}/mail.conf"] {
		d := md["DOMAIN"]
		add(capabilities.ArchiveItem{Type: capabilities.ItemMailDomain, Key: source.Key(capabilities.ItemMailDomain, d), Title: d,
			MailDomain: &capabilities.MailDomainItem{Domain: d}})
		accounts, err := p.conf(ctx, "mail/"+d+"/{panel}/"+d+".conf")
		if err != nil {
			return nil, err
		}
		for _, a := range accounts["mail/"+d+"/{panel}/"+d+".conf"] {
			addr := a["ACCOUNT"] + "@" + d
			add(capabilities.ArchiveItem{Type: capabilities.ItemMailbox, Key: source.Key(capabilities.ItemMailbox, addr), Title: addr,
				Mailbox: &capabilities.MailboxItem{Address: addr},
				Data:    []capabilities.ItemData{{Name: "mail", Type: capabilities.ContentMailbox, Format: capabilities.FormatMaildir}}})
		}
	}
	for _, db := range c["{panel}/db.conf"] {
		add(capabilities.ArchiveItem{Type: capabilities.ItemDatabase, Key: source.Key(capabilities.ItemDatabase, db["DB"]), Title: db["DB"],
			Database: &capabilities.DatabaseItem{Engine: "mariadb", Name: db["DB"]},
			Data:     []capabilities.ItemData{{Name: "dump", Type: capabilities.ContentDatabase, Format: capabilities.FormatSQL, Engine: "mariadb"}}})
	}
	return &hooks.ImportInventory{Source: capabilities.ArchiveSource{Product: panelSource}, Accounts: []hooks.ImportAccount{acct}}, nil
}

func (p *panelImporter) Transfers(ctx context.Context, items []capabilities.ArchiveItem) ([]hooks.ImportTransfer, error) {
	if _, err := p.conf(ctx, "{panel}/user.conf"); err != nil {
		return nil, err
	}
	var out []hooks.ImportTransfer
	kept := map[string]bool{}
	keep := func(id, member string) string {
		if !kept[id] {
			kept[id] = true
			out = append(out, hooks.ImportTransfer{ID: id, Method: hooks.TransferArchive, Path: member})
		}
		return id
	}
	name := func(prefix, domain string) string { return prefix + "-" + strings.ReplaceAll(domain, ".", "-") }
	for _, it := range items {
		switch it.Type {
		case capabilities.ItemSite:
			d := it.Site.Domain
			from := keep(name("web", d), "web/"+d+"/domain_data.tar"+p.ext)
			out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "files", Method: hooks.TransferArchive, Archive: from, Path: "public_html", Exclude: []string{"cache/"}})
		case capabilities.ItemMailbox:
			box, d, _ := strings.Cut(it.Mailbox.Address, "@")
			from := keep(name("mail", d), "mail/"+d+"/accounts.tar"+p.ext)
			out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "mail", Method: hooks.TransferArchive, Archive: from, Path: box})
		case capabilities.ItemDatabase:
			db := it.Database.Name
			out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "dump", Method: hooks.TransferArchive, Path: "db/" + db + "/" + db + ".mysql.sql" + p.ext})
		}
	}
	return out, nil
}

// A HestiaCP backup, and a VestaCP one, come over with nothing but the
// framework: scanned from the settings in the backup, planned with nothing
// it can't copy, the sites' and mailboxes' archives taken out of the
// backup and their data out of them, the dumps decompressed, the archives
// taken out gone once their data is copied, imported with previews, and
// finished without a trace in the staging directory.
func TestMigrationFromPanelBackup(t *testing.T) {
	for i, vesta := range []bool{false, true} {
		t.Run(map[bool]string{false: "hestia", true: "vesta"}[vesta], func(t *testing.T) {
			f := newFlow(t, fmt.Sprintf("192.0.2.%d", 150+i))
			srv := f.server(t, f.Admin)
			base := srv.URL + "/api/v1/migration"
			ctx := context.Background()
			backup := fixtures.HestiaBackup(vesta)
			sum := sha256.Sum256(backup)
			id := store.NewID("mig")
			spec := MigrationSpec{Name: "Acme's backup", Source: panelSource, Settings: source.Settings{
				Upload: &source.UploadSettings{Name: "acme.2026-10-01_12-00-00.tar", SizeBytes: int64(len(backup)), SHA256: hex.EncodeToString(sum[:])},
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
			if inv := mig.Status.Inventory; inv == nil || len(inv.Accounts) != 1 || len(inv.Accounts[0].Items) != 5 {
				t.Fatalf("the inventory = %+v", inv)
			}
			if len(mig.Status.Unsupported) != 0 || mig.Status.Plan == nil || mig.Status.Plan.Blocked {
				t.Fatalf("the plan = %+v, unsupported %+v", mig.Status.Plan, mig.Status.Unsupported)
			}

			f.act(t, id, ActionSync, nil)
			mig = f.get(t, id)
			if len(mig.Status.Transfers) != 4 {
				t.Fatalf("transfers = %+v", mig.Status.Transfers)
			}
			for _, tr := range mig.Status.Transfers {
				if tr.Error != "" || tr.Method != "archive" || tr.Files == 0 {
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
			if got := read(site + "/index.html"); got != "<h1>Acme</h1>\n" {
				t.Errorf("the site's index = %q", got)
			}
			if got := read(site + "/css/site.css"); !strings.Contains(got, "#b00") {
				t.Errorf("the site's style = %q", got)
			}
			for _, p := range []string{site + "/cache", site + "/notes.txt", site + "/private"} {
				if f.exists(t, p) {
					t.Errorf("%s came over", p)
				}
			}
			info := stagedPath(t, mig, "mailbox:info@example.com", "mail")
			if got := read(info + "/cur/1700000000.M1P1.mail:2,S"); !strings.Contains(got, "Subject: Hello") {
				t.Errorf("info's message = %q", got)
			}
			if !f.exists(t, info+"/tmp") || f.exists(t, info+"/cur/1700000200.M3P1.mail:2,") {
				t.Error("info's Maildir isn't its own")
			}
			if got := read(stagedPath(t, mig, "mailbox:sales@example.com", "mail") + "/cur/1700000200.M3P1.mail:2,"); !strings.Contains(got, "Quote") {
				t.Errorf("sales' message = %q", got)
			}
			if got := read(stagedPath(t, mig, "database:acme_shop", "dump")); got != "CREATE TABLE orders (id int);\nINSERT INTO orders VALUES (1);\n" {
				t.Errorf("the dump came out as %q", got)
			}
			if f.exists(t, remote.StagingDir(id)+"/.nested") {
				t.Error("the archives taken out of the backup stayed once their data was copied")
			}

			// Copying again takes the archives out anew.
			f.act(t, id, ActionSync, nil)
			if mig = f.get(t, id); slices.ContainsFunc(mig.Status.Transfers, func(tr TransferState) bool { return tr.Error != "" }) {
				t.Fatalf("copying again: %+v", mig.Status.Transfers)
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

// What is taken out of an archive kept by another transfer can be copied
// only when that archive can be had: the plan warns of the rest, saying
// which archive is missing.
func TestUnsupportedNestedArchives(t *testing.T) {
	site := capabilities.ArchiveItem{Type: capabilities.ItemSite, Key: "site:example.com", Title: "example.com",
		Site: &capabilities.SiteItem{Domain: "example.com"},
		Data: []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}}}
	db := capabilities.ArchiveItem{Type: capabilities.ItemDatabase, Key: "database:shop", Title: "shop",
		Database: &capabilities.DatabaseItem{Engine: "mariadb", Name: "shop"},
		Data:     []capabilities.ItemData{{Name: "dump", Type: capabilities.ContentDatabase, Format: capabilities.FormatSQL}}}
	transfers := []hooks.ImportTransfer{
		{ID: "web", Method: hooks.TransferArchive, Path: "web/example.com/domain_data.tar.zst"},
		{ID: "inner", Method: hooks.TransferArchive, Archive: "web", Path: "inner.tar"},
		{Item: site.Key, Data: "files", Method: hooks.TransferArchive, Archive: "inner", Path: "public_html"},
		{ID: "fetched", Method: hooks.TransferDownload, HTTP: &hooks.HTTPEndpoint{URL: "https://old.example.com/db.tar"}},
		{Item: db.Key, Data: "dump", Method: hooks.TransferArchive, Archive: "fetched", Path: "shop.sql.gz"},
	}
	if err := hooks.ValidateTransfers(transfers); err != nil {
		t.Fatal(err)
	}
	items := []capabilities.ArchiveItem{site, db}
	// Reached without an archive, the site's files, two archives down from
	// the one the source would have been reached by, can't be had; the dump,
	// out of a download, can.
	o := &opened{m: New(), mig: &store.Object[MigrationSpec, MigrationStatus]{}}
	got := o.unsupported(transfers, items)
	if len(got) != 1 || got[0].Item != site.Key || got[0].Why != whyNoArchive {
		t.Fatalf("without an archive: %+v", got)
	}
	// With one, everything can.
	o.env.Archive = &remote.Archive{}
	if got := o.unsupported(transfers, items); len(got) != 0 {
		t.Fatalf("with an archive: %+v", got)
	}
	// An archive no transfer keeps, as an importer that leaves one out
	// would name, is said to be missing by its name.
	lone := []hooks.ImportTransfer{{Item: site.Key, Data: "files", Method: hooks.TransferArchive, Archive: "gone", Path: "public_html"}}
	if got := o.unsupported(lone, items); len(got) != 1 || got[0].Why != whyNoDownload || got[0].Params["download"] != "gone" {
		t.Fatalf("an archive no transfer keeps: %+v", got)
	}
}

// sealedSource stands in for a source whose backup is in a format of its
// own: a download fetches the backup, and the importer copies the archive
// of the sites out of it itself, listing that copy before the download it
// reads.
const sealedSource = "test-sealed"

// sealedURL is where the sealed backup is fetched from.
const sealedURL = "https://198.51.100.22/backups/acme.sealed"

func init() {
	source.Register(source.Source{
		Name: sealedSource, Title: "A sealed backup", Description: "Sites from a backup in a format of its own, fetched over HTTPS.",
		Reaches: []source.Reach{source.ReachMounted},
		Open: func(context.Context, source.Env) (hooks.Importer, error) {
			return sealedImporter{}, nil
		},
	})
}

type sealedImporter struct{}

func (sealedImporter) Scan(context.Context) (*hooks.ImportInventory, error) {
	site := capabilities.ArchiveItem{
		Type: capabilities.ItemSite, Key: source.Key(capabilities.ItemSite, "example.com"), Title: "example.com",
		Site: &capabilities.SiteItem{Domain: "example.com", Runtime: "static"},
		Data: []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}},
	}
	return &hooks.ImportInventory{Source: capabilities.ArchiveSource{Product: sealedSource}, Accounts: []hooks.ImportAccount{{
		Account: capabilities.ArchivedAccount{Slug: "acme", Name: "Acme"}, Items: []capabilities.ArchiveItem{site},
	}}}, nil
}

func (sealedImporter) Transfers(_ context.Context, items []capabilities.ArchiveItem) ([]hooks.ImportTransfer, error) {
	out := []hooks.ImportTransfer{
		{ID: "sites", Method: hooks.TransferArchive, Archive: "backup", Path: "sites.tar"},
		{ID: "backup", Method: hooks.TransferDownload, HTTP: &hooks.HTTPEndpoint{URL: sealedURL}},
	}
	for _, it := range items {
		out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "files", Method: hooks.TransferArchive, Archive: "sites", Path: it.Site.Domain})
	}
	return out, nil
}

// Copies implements source.Copier: the archive of the sites, which only
// the importer reads out of the backup.
func (sealedImporter) Copies(t hooks.ImportTransfer) bool { return t.ID == "sites" }

// Copy implements source.Copier.
func (sealedImporter) Copy(ctx context.Context, t hooks.ImportTransfer, to source.CopyTarget) (source.CopyStats, error) {
	backup, err := to.Archive(t.Archive)
	if err != nil {
		return source.CopyStats{}, err
	}
	stats, err := backup.Extract(ctx, []remote.ExtractMember{{Path: t.Path, Dest: to.Dest}}, to.MaxBytes)
	if err != nil {
		return source.CopyStats{}, err
	}
	if !stats[0].Found {
		return source.CopyStats{}, fmt.Errorf("the backup has no %s", t.Path)
	}
	return source.CopyStats{Files: 1, Bytes: stats[0].Bytes}, nil
}

// The archives a source copies itself are had once every download is,
// whatever order its transfers come in, so one it reads out of a download
// listed after it is there for what is taken out of it.
func TestSourceCopiesAfterDownloads(t *testing.T) {
	f := newFlow(t, "192.0.2.175")
	ctx := context.Background()
	sites := makeArchive(t, []tarEntry{{name: "example.com/index.html", body: "<h1>Sealed</h1>"}})
	dl := &remote.SimDownload{Data: makeArchive(t, []tarEntry{{name: "sites.tar", body: string(sites)}})}
	t.Cleanup(remote.SimulateDownload(sealedURL, dl))
	files := f.Machine.Backend().Files
	for _, dir := range ancestorsOf("/mnt/sealed") {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !isExist(err) {
			t.Fatal(err)
		}
	}
	id := store.NewID("mig")
	spec := MigrationSpec{Name: "Acme's sealed backup", Source: sealedSource, Settings: source.Settings{Mounted: &source.MountedSettings{Path: "/mnt/sealed"}}}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
	}}})

	f.act(t, id, ActionScan, nil)
	mig := f.get(t, id)
	if len(mig.Status.Unsupported) != 0 || mig.Status.Plan == nil || mig.Status.Plan.Blocked {
		t.Fatalf("the plan = %+v, unsupported %+v", mig.Status.Plan, mig.Status.Unsupported)
	}
	f.act(t, id, ActionSync, nil)
	mig = f.get(t, id)
	if tr := transferOf(mig, "site:example.com"); tr.Error != "" || tr.Files == 0 {
		t.Fatalf("the site's files: %+v", tr)
	}
	if got, err := files.ReadFile(ctx, stagedPath(t, mig, "site:example.com", "files")+"/index.html", 1<<20); err != nil || string(got) != "<h1>Sealed</h1>" {
		t.Errorf("index.html = %q %v", got, err)
	}
	if dl.Fetches() != 1 {
		t.Errorf("the backup was fetched %d times", dl.Fetches())
	}
}
