package migration

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

// Two sources only the tests have, which read what comes over from an
// archive uploaded or fetched, and from a directory mounted here, the way
// a panel's backup and an old server's disk are read: the framework
// connects their reach, copies their transfers and takes the rest through
// as it does for any source.
const (
	archiveSource = "test-archive"
	mountedSource = "test-mounted"
)

func init() {
	source.Register(source.Source{
		Name: archiveSource, Title: "A backup archive", Description: "An account's sites and databases from a backup archive.",
		Reaches: []source.Reach{source.ReachUpload, source.ReachDownload},
		Fields: []source.Field{
			{Name: "account", Title: "Account", Required: true},
			{Name: "passphrase", Title: "Passphrase", Secret: true},
		},
		Validate: func(s source.Settings) []i18n.FieldError {
			if strings.ToLower(s.Options["account"]) != s.Options["account"] {
				return []i18n.FieldError{i18n.Field("spec.settings.options.account", i18n.ErrBadValue, "reason", "use lowercase")}
			}
			return nil
		},
		Open: func(_ context.Context, env source.Env) (hooks.Importer, error) {
			if env.Archive == nil {
				return nil, fmt.Errorf("a backup is read from its archive")
			}
			return &archiveImporter{env: env}, nil
		},
	})
	source.Register(source.Source{
		Name: mountedSource, Title: "An old server's disk", Description: "Sites from the web root of an old server's disk mounted here.",
		Reaches: []source.Reach{source.ReachMounted},
		Open: func(_ context.Context, env source.Env) (hooks.Importer, error) {
			if env.Mounted == nil {
				return nil, fmt.Errorf("the disk is read where it is mounted")
			}
			return &mountedImporter{env: env}, nil
		},
	})
}

// archiveManifest is what the test backups describe themselves with.
type archiveManifest struct {
	Account   string   `json:"account"`
	Sites     []string `json:"sites"`
	Databases []string `json:"databases"`
	Elsewhere string   `json:"elsewhere,omitempty"`
}

type archiveImporter struct {
	env source.Env
	man *archiveManifest
}

// manifest reads the backup's manifest once; an importer is opened anew
// for each job, so the copies read it again.
func (a *archiveImporter) manifest(ctx context.Context) (*archiveManifest, error) {
	if a.man != nil {
		return a.man, nil
	}
	files, err := a.env.Archive.ReadFiles(ctx, 0, "manifest.json")
	if err != nil {
		return nil, err
	}
	var man archiveManifest
	if err := json.Unmarshal(files["manifest.json"], &man); err != nil {
		return nil, fmt.Errorf("the backup has no manifest: %w", err)
	}
	a.man = &man
	return a.man, nil
}

func (a *archiveImporter) Scan(ctx context.Context) (*hooks.ImportInventory, error) {
	if pass, err := a.env.Secret(ctx, source.OptionSecret("passphrase")); err != nil || pass != "open sesame" {
		return nil, fmt.Errorf("the backup's passphrase is %q: %v", pass, err)
	}
	if _, err := a.manifest(ctx); err != nil {
		return nil, err
	}
	acct := hooks.ImportAccount{Account: capabilities.ArchivedAccount{Slug: a.env.Settings.Options["account"], Name: a.man.Account}}
	for _, d := range a.man.Sites {
		acct.Items = append(acct.Items, capabilities.ArchiveItem{
			Type: capabilities.ItemSite, Key: source.Key(capabilities.ItemSite, d), Title: d,
			Site: &capabilities.SiteItem{Domain: d, Runtime: "static"},
			Data: []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}},
		})
	}
	for _, db := range a.man.Databases {
		acct.Items = append(acct.Items, capabilities.ArchiveItem{
			Type: capabilities.ItemDatabase, Key: source.Key(capabilities.ItemDatabase, db), Title: db,
			Database: &capabilities.DatabaseItem{Engine: "mariadb", Name: db},
			Data:     []capabilities.ItemData{{Name: "dump", Type: capabilities.ContentDatabase, Format: capabilities.FormatSQL, Engine: "mariadb"}},
		})
	}
	return &hooks.ImportInventory{Source: capabilities.ArchiveSource{Product: archiveSource}, Accounts: []hooks.ImportAccount{acct}}, nil
}

func (a *archiveImporter) Transfers(ctx context.Context, items []capabilities.ArchiveItem) ([]hooks.ImportTransfer, error) {
	man, err := a.manifest(ctx)
	if err != nil {
		return nil, err
	}
	var out []hooks.ImportTransfer
	for _, it := range items {
		switch it.Type {
		case capabilities.ItemSite:
			t := hooks.ImportTransfer{Item: it.Key, Data: "files", Method: hooks.TransferArchive, Path: "sites/" + it.Site.Domain, Exclude: []string{"*.tmp"}}
			// One site's files are on a disk the backup doesn't have, which
			// the plan says before anything is copied.
			if it.Site.Domain == man.Elsewhere {
				t.Method, t.Path, t.Exclude = hooks.TransferMounted, "disk1/www/"+it.Site.Domain, nil
			}
			out = append(out, t)
		case capabilities.ItemDatabase:
			out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "dump", Method: hooks.TransferArchive, Path: "db/" + it.Database.Name + ".sql"})
		}
	}
	return out, nil
}

type mountedImporter struct{ env source.Env }

func (mi *mountedImporter) Scan(ctx context.Context) (*hooks.ImportInventory, error) {
	entries, _, err := mi.env.Mounted.List(ctx, "www", 0)
	if err != nil {
		return nil, err
	}
	acct := hooks.ImportAccount{Account: capabilities.ArchivedAccount{Slug: "olddisk", Name: "Old disk"}}
	for _, e := range entries {
		if e.Type != remote.EntryDir {
			continue
		}
		d := path.Base(e.Name)
		acct.Items = append(acct.Items, capabilities.ArchiveItem{
			Type: capabilities.ItemSite, Key: source.Key(capabilities.ItemSite, d), Title: d,
			Site: &capabilities.SiteItem{Domain: d, Runtime: "static"},
			Data: []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}},
		})
	}
	return &hooks.ImportInventory{Source: capabilities.ArchiveSource{Product: mountedSource}, Accounts: []hooks.ImportAccount{acct}}, nil
}

func (mi *mountedImporter) Transfers(_ context.Context, items []capabilities.ArchiveItem) ([]hooks.ImportTransfer, error) {
	var out []hooks.ImportTransfer
	for _, it := range items {
		out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "files", Method: hooks.TransferMounted, Path: source.MountedPlace + "/www/" + it.Site.Domain, Exclude: []string{"cache"}})
	}
	return out, nil
}

// tarEntry is an entry of a test archive.
type tarEntry struct {
	name, body, link string
	typ              byte
}

func makeArchive(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0o644, Typeflag: e.typ, Linkname: e.link, Size: int64(len(e.body))}
		switch e.typ {
		case tar.TypeDir:
			h.Mode, h.Size = 0o755, 0
		case tar.TypeSymlink, tar.TypeLink, tar.TypeChar:
			h.Size = 0
		case 0:
			h.Typeflag = tar.TypeReg
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// upload sends the pieces of an archive through the API, in the order
// given.
func upload(t *testing.T, base string, id store.ID, data []byte, order ...int) UploadState {
	t.Helper()
	var st UploadState
	for _, i := range order {
		end := min((i+1)*remote.UploadChunkBytes, len(data))
		req, err := http.NewRequest(http.MethodPut, fmt.Sprintf("%s/migrations/%s/upload/chunks/%d", base, id, i), bytes.NewReader(data[i*remote.UploadChunkBytes:end]))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/octet-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("piece %d: %d %s", i, resp.StatusCode, buf.String())
		}
		if err := json.Unmarshal(buf.Bytes(), &st); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

// A migration from a backup uploaded to it: the archive comes in pieces,
// out of order and one cut off, and nothing is read until it is all
// there and checked; the sites and databases are taken out of it in one
// pass, keeping what stays inside and leaving out links that lead out and
// devices, and what the backup doesn't have is warned of in the plan
// rather than failing when it comes to be copied. Finishing removes the
// upload with the copies.
func TestMigrationFromUploadedArchive(t *testing.T) {
	f := newFlow(t, "192.0.2.140")
	srv := f.server(t, f.Admin)
	base := srv.URL + "/api/v1/migration"
	ctx := context.Background()

	big := make([]byte, remote.UploadChunkBytes+(1<<20))
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	man, _ := json.Marshal(archiveManifest{Account: "Acme Inc", Sites: []string{"example.org", "assets.example.org", "far.example.org"}, Databases: []string{"shop"}, Elsewhere: "far.example.org"})
	archive := makeArchive(t, []tarEntry{
		{name: "./manifest.json", body: string(man)},
		{name: "sites/example.org/", typ: tar.TypeDir},
		{name: "sites/example.org/index.html", body: "<h1>Example</h1>"},
		{name: "sites/example.org/css/site.css", body: "h1{color:red}"},
		{name: "sites/example.org/draft.tmp", body: "left out"},
		{name: "sites/example.org/home", typ: tar.TypeSymlink, link: "index.html"},
		{name: "sites/example.org/escape", typ: tar.TypeSymlink, link: "../../../etc/passwd"},
		{name: "sites/example.org/copy.html", typ: tar.TypeLink, link: "sites/example.org/index.html"},
		{name: "sites/example.org/console", typ: tar.TypeChar},
		{name: "sites/assets.example.org/blob.bin", body: string(big)},
		{name: "db/shop.sql", body: "CREATE TABLE t (id int);\n"},
	})
	sum := sha256.Sum256(archive)
	id := store.NewID("mig")
	spec := MigrationSpec{Name: "Acme's backup", Source: archiveSource, Settings: source.Settings{
		Upload:  &source.UploadSettings{Name: "acme-backup.tar.gz", SizeBytes: int64(len(archive)), SHA256: hex.EncodeToString(sum[:])},
		Options: map[string]string{"account": "acme"},
	}}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
		Secrets: map[string]string{"settings.options.passphrase": "open sesame"},
	}}})
	// The passphrase is kept as a secret, its reference in the settings.
	if got := f.get(t, id).Spec.Settings.Options["passphrase"]; got == "" || strings.Contains(got, "sesame") {
		t.Fatalf("the passphrase is kept as %q", got)
	}

	// The second piece first: the upload isn't whole, so the scan waits.
	if st := upload(t, base, id, archive, 1); st.Complete || len(st.Parts) != 1 || st.Parts[0] != 1 {
		t.Fatalf("after the second piece: %+v", st)
	}
	ch := changeset.Change{Op: changeset.OpAction, Kind: KindMigration, ID: id, Action: ActionScan}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{ch}})
	f.Settle(t)
	if mig := waitFor(t, f, id, func(st MigrationStatus) bool { return st.Failed != "" }); !strings.Contains(mig.Status.Failed, "isn't all uploaded") {
		t.Fatalf("a scan of half an upload: %q", mig.Status.Failed)
	}
	// A piece of the wrong size is refused.
	req, _ := http.NewRequest(http.MethodPut, base+"/migrations/"+string(id)+"/upload/chunks/0", strings.NewReader("short"))
	req.Header.Set("Content-Type", "application/octet-stream")
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("a short piece: %v %v", resp, err)
	}
	// So is one past the last, which says how many there are.
	req, _ = http.NewRequest(http.MethodPut, base+"/migrations/"+string(id)+"/upload/chunks/2", strings.NewReader("past"))
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var problem struct{ Code, Detail string }
	err = json.NewDecoder(resp.Body).Decode(&problem)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusUnprocessableEntity || problem.Code != "migration.upload_past_end" ||
		problem.Detail != "The archive has no piece 2: it goes up in 2 pieces of up to 8 MiB, numbered from 0." {
		t.Fatalf("a piece past the last: %d %+v %v", resp.StatusCode, problem, err)
	}
	if st := upload(t, base, id, archive, 0); !st.Complete || st.Bytes != int64(len(archive)) {
		t.Fatalf("after every piece: %+v", st)
	}
	var progress UploadState
	if code := call(t, http.MethodGet, base+"/migrations/"+string(id)+"/upload", nil, &progress); code != http.StatusOK || !progress.Complete {
		t.Fatalf("the upload's progress = %d %+v", code, progress)
	}

	f.act(t, id, ActionScan, nil)
	mig := f.get(t, id)
	if mig.Status.Upload == nil || mig.Status.Upload.SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("the upload wasn't checked: %+v", mig.Status.Upload)
	}
	inv := mig.Status.Inventory
	if inv == nil || len(inv.Accounts) != 1 || len(inv.Accounts[0].Items) != 4 {
		t.Fatalf("the inventory = %+v", inv)
	}
	plan := mig.Status.Plan
	if plan == nil || plan.Blocked || len(plan.Accounts) != 1 || plan.Accounts[0].Slug != "acme" {
		t.Fatalf("plan = %+v", plan)
	}
	if !slices.ContainsFunc(plan.Warnings, func(w Warning) bool {
		return w.Code == "transfer_unsupported" && w.Item == "site:far.example.org" && w.Params["method"] == "mounted"
	}) {
		t.Errorf("the plan doesn't warn of the site the backup doesn't have: %+v", plan.Warnings)
	}

	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: KindMigration, ID: id, Action: ActionSync}}})
	f.Settle(t)
	mig = f.get(t, id)
	if mig.Status.Failed != "" {
		t.Fatalf("sync failed: %s %+v", mig.Status.Failed, mig.Status.Transfers)
	}
	if len(mig.Status.Transfers) != 3 {
		t.Fatalf("transfers = %+v", mig.Status.Transfers)
	}
	for _, tr := range mig.Status.Transfers {
		if tr.Error != "" || tr.Method != "archive" {
			t.Errorf("%s %s: %s %s", tr.Item, tr.Data, tr.Method, tr.Error)
		}
	}
	site := stagedPath(t, mig, "site:example.org", "files")
	files := f.Machine.Backend().Files
	for p, want := range map[string]string{"index.html": "<h1>Example</h1>", "css/site.css": "h1{color:red}", "copy.html": "<h1>Example</h1>"} {
		if got, err := files.ReadFile(ctx, site+"/"+p, 1<<20); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", p, got, err)
		}
	}
	if info, err := files.Stat(ctx, site+"/home"); err != nil || !info.IsSymlink() || info.Target != "index.html" {
		t.Errorf("the link inside = %+v %v", info, err)
	}
	for _, p := range []string{"escape", "console", "draft.tmp"} {
		if f.exists(t, site+"/"+p) {
			t.Errorf("%s was taken out", p)
		}
	}
	if info, err := files.Stat(ctx, stagedPath(t, mig, "site:assets.example.org", "files")+"/blob.bin"); err != nil || info.Size != int64(len(big)) {
		t.Errorf("the large file = %+v %v", info, err)
	}
	if dump, err := files.ReadFile(ctx, stagedPath(t, mig, "database:shop", "dump"), 1<<20); err != nil || !strings.HasPrefix(string(dump), "CREATE TABLE") {
		t.Errorf("the dump = %q %v", dump, err)
	}

	f.importAll(t, id)
	mig = f.get(t, id)
	if mig.Status.Stage != StageImported || len(mig.Status.Imports) != 1 || mig.Status.Imports[0].State != "loaded" {
		t.Fatalf("after the import: %s %+v", mig.Status.Stage, mig.Status.Imports)
	}
	if !f.exists(t, site+".loaded") {
		t.Error("the load didn't put the site's files in place")
	}
	if !slices.ContainsFunc(mig.Status.Previews, func(p PreviewLink) bool { return p.Item == "site:example.org" }) {
		t.Errorf("previews = %+v", mig.Status.Previews)
	}

	f.act(t, id, ActionFinish, nil)
	if f.exists(t, remote.UploadDir(id)) || f.exists(t, remote.StagingDir(id)) {
		t.Error("finishing left the upload or the copies")
	}
	var after UploadState
	if code := call(t, http.MethodGet, base+"/migrations/"+string(id)+"/upload", nil, &after); code != http.StatusConflict {
		t.Errorf("the upload of a finished migration = %d", code)
	}
}

// sendPiece sends one piece of an archive through the API, as the screen
// sends several at once.
func sendPiece(base string, id store.ID, i int, data []byte) (UploadState, error) {
	end := min((i+1)*remote.UploadChunkBytes, len(data))
	req, err := http.NewRequest(http.MethodPut, fmt.Sprintf("%s/migrations/%s/upload/chunks/%d", base, id, i), bytes.NewReader(data[i*remote.UploadChunkBytes:end]))
	if err != nil {
		return UploadState{}, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return UploadState{}, err
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return UploadState{}, fmt.Errorf("piece %d: %d %s", i, resp.StatusCode, buf.String())
	}
	var st UploadState
	return st, json.Unmarshal(buf.Bytes(), &st)
}

// Pieces sent at once never lose one another: once they are all there,
// the status says so, whichever answer came last. A piece sent again has
// the archive checked again before it is read, and settings that describe
// another archive, even one of the same size, start its upload over.
func TestUploadPiecesAtOnce(t *testing.T) {
	f := newFlow(t, "192.0.2.141")
	srv := f.server(t, f.Admin)
	base := srv.URL + "/api/v1/migration"
	big := make([]byte, 2*remote.UploadChunkBytes)
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	man, _ := json.Marshal(archiveManifest{Account: "Acme", Sites: []string{"example.org"}})
	archive := makeArchive(t, []tarEntry{
		{name: "manifest.json", body: string(man)},
		{name: "sites/example.org/index.html", body: "<h1>Example</h1>"},
		{name: "sites/example.org/blob.bin", body: string(big)},
	})
	n := remote.PartsOf(int64(len(archive)))
	sum := sha256.Sum256(archive)
	id := store.NewID("mig")
	spec := MigrationSpec{Name: "Acme's backup", Source: archiveSource, Settings: source.Settings{
		Upload:  &source.UploadSettings{Name: "acme.tar.gz", SizeBytes: int64(len(archive)), SHA256: hex.EncodeToString(sum[:])},
		Options: map[string]string{"account": "acme"},
	}}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
		Secrets: map[string]string{"settings.options.passphrase": "open sesame"},
	}}})
	all := func(data []byte) {
		t.Helper()
		var wg sync.WaitGroup
		for i := range n {
			wg.Go(func() {
				if _, err := sendPiece(base, id, i, data); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
	}
	whole := func(st *UploadState) bool {
		return st != nil && st.Complete && st.Bytes == int64(len(archive)) && slices.Equal(st.Parts, []int{0, 1, 2})
	}
	for round := range 3 {
		all(archive)
		if st := f.get(t, id).Status.Upload; !whole(st) {
			t.Fatalf("round %d: every piece is there, and the status says %+v", round, st)
		}
	}
	if n != 3 {
		t.Fatalf("the archive comes in %d pieces", n)
	}
	f.act(t, id, ActionScan, nil)
	if st := f.get(t, id).Status.Upload; st.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("the upload checked: %+v", st)
	}

	// A piece sent again with something else in it: the archive is
	// checked again, and refused.
	changed := slices.Clone(archive)
	changed[len(changed)-100] ^= 0xff
	if st, err := sendPiece(base, id, 2, changed); err != nil || st.SHA256 != "" || !st.Complete {
		t.Fatalf("a piece sent again: %+v %v", st, err)
	}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: KindMigration, ID: id, Action: ActionScan}}})
	f.Settle(t)
	if mig := waitFor(t, f, id, func(st MigrationStatus) bool { return st.Failed != "" }); !strings.Contains(mig.Status.Failed, "isn't the one described") {
		t.Fatalf("a scan of a changed archive: %q", mig.Status.Failed)
	}
	if _, err := sendPiece(base, id, 2, archive); err != nil {
		t.Fatal(err)
	}
	f.act(t, id, ActionScan, nil)

	// Another archive of the same size: the pieces there are the first
	// archive's, so none counts, and the first piece sent removes them.
	other := slices.Clone(archive)
	other[4] ^= 0xff // the gzip header's time, which readers pass over
	otherSum := sha256.Sum256(other)
	mig := f.get(t, id)
	mig.Spec.Settings.Upload = &source.UploadSettings{Name: "acme-again.tar.gz", SizeBytes: int64(len(other)), SHA256: hex.EncodeToString(otherSum[:])}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: KindMigration, ID: id, Spec: modulestest.JSON(t, mig.Spec)}}})
	var progress UploadState
	if code := call(t, http.MethodGet, base+"/migrations/"+string(id)+"/upload", nil, &progress); code != http.StatusOK || progress.Complete || len(progress.Parts) != 0 {
		t.Fatalf("the upload of another archive before a piece = %d %+v", code, progress)
	}
	if st, err := sendPiece(base, id, 1, other); err != nil || st.Complete || !slices.Equal(st.Parts, []int{1}) {
		t.Fatalf("the first piece of another archive: %+v %v", st, err)
	}
	if f.exists(t, remote.UploadDir(id)+"/"+remote.PartName(0)) {
		t.Error("a piece of the first archive stayed")
	}
	all(other)
	if st := f.get(t, id).Status.Upload; st == nil || !st.Complete || len(st.Parts) != 3 {
		t.Fatalf("the other archive, every piece there: %+v", st)
	}
	f.act(t, id, ActionScan, nil)
	if st := f.get(t, id).Status.Upload; st.SHA256 != hex.EncodeToString(otherSum[:]) {
		t.Errorf("the other archive checked: %+v", st)
	}
}

// A migration from a backup fetched over HTTPS: its token is kept as a
// secret that only the fetch carries, a fetch cut off carries on where it
// stopped at the next scan, and the copies read the archive fetched then
// rather than fetching it again.
func TestMigrationFromDownloadedArchive(t *testing.T) {
	f := newFlow(t, "192.0.2.143")
	ctx := context.Background()
	man, _ := json.Marshal(archiveManifest{Account: "Acme Inc", Sites: []string{"example.org"}, Databases: []string{"shop"}})
	pad := make([]byte, 64<<10)
	if _, err := rand.Read(pad); err != nil {
		t.Fatal(err)
	}
	archive := makeArchive(t, []tarEntry{
		{name: "manifest.json", body: string(man)},
		{name: "sites/example.org/index.html", body: "<h1>Example</h1>"},
		{name: "sites/example.org/pad.bin", body: string(pad)},
		{name: "db/shop.sql", body: "CREATE TABLE t (id int);\n"},
	})
	sum := sha256.Sum256(archive)
	backup := "https://198.51.100.20/backups/acme.tar.gz"
	dl := &remote.SimDownload{Data: archive, Header: "Authorization", Value: "Bearer s3cret-token", CutAt: len(archive) / 2}
	t.Cleanup(remote.SimulateDownload(backup, dl))

	id := store.NewID("mig")
	spec := MigrationSpec{Name: "Acme's backup", Source: archiveSource, Settings: source.Settings{
		Reach:    source.ReachDownload,
		Download: &source.DownloadSettings{URL: backup, SHA256: hex.EncodeToString(sum[:])},
		Options:  map[string]string{"account": "acme"},
	}}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
		Secrets: map[string]string{"settings.download.token": "s3cret-token", "settings.options.passphrase": "open sesame"},
	}}})
	if d := f.get(t, id).Spec.Settings.Download; d == nil || d.Token == "" || strings.Contains(d.Token, "s3cret") || d.Header != "Authorization" || d.Prefix != "Bearer " {
		t.Fatalf("the download's settings are kept as %+v", d)
	}

	// The first fetch is cut off half way, so the scan fails; the next
	// carries on from there.
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: KindMigration, ID: id, Action: ActionScan}}})
	f.Settle(t)
	if mig := waitFor(t, f, id, func(st MigrationStatus) bool { return st.Failed != "" }); !strings.Contains(mig.Status.Failed, backup) {
		t.Fatalf("a scan whose fetch was cut off: %q", mig.Status.Failed)
	}
	f.act(t, id, ActionScan, nil)
	mig := f.get(t, id)
	if dl.Fetches() != 2 || mig.Status.Fetched == nil || mig.Status.Fetched.SHA256 != hex.EncodeToString(sum[:]) || mig.Status.Fetched.SizeBytes != int64(len(archive)) {
		t.Fatalf("after %d fetches: %+v", dl.Fetches(), mig.Status.Fetched)
	}
	if inv := mig.Status.Inventory; inv == nil || len(inv.Accounts) != 1 || len(inv.Accounts[0].Items) != 2 {
		t.Fatalf("the inventory = %+v", mig.Status.Inventory)
	}

	f.act(t, id, ActionSync, nil)
	mig = f.get(t, id)
	if dl.Fetches() != 2 {
		t.Errorf("the copy fetched the archive again: %d fetches", dl.Fetches())
	}
	files := f.Machine.Backend().Files
	site := stagedPath(t, mig, "site:example.org", "files")
	if got, err := files.ReadFile(ctx, site+"/index.html", 1<<20); err != nil || string(got) != "<h1>Example</h1>" {
		t.Errorf("index.html = %q %v", got, err)
	}
	if info, err := files.Stat(ctx, site+"/pad.bin"); err != nil || info.Size != int64(len(pad)) {
		t.Errorf("pad.bin = %+v %v", info, err)
	}
	f.importAll(t, id)
	f.act(t, id, ActionFinish, nil)
	if f.exists(t, remote.StagingDir(id)) {
		t.Error("finishing left the archive fetched or the copies")
	}
}

// apiSource lists an old panel's sites through its HTTPS API, the way a
// panel with an API is read.
const apiSource = "test-api"

func init() {
	source.Register(source.Source{
		Name: apiSource, Title: "An old panel", Description: "An account's sites, as an old panel's HTTPS API lists them.",
		Reaches: []source.Reach{source.ReachAPI},
		Open: func(_ context.Context, env source.Env) (hooks.Importer, error) {
			if env.API == nil {
				return nil, fmt.Errorf("the panel is asked through its API")
			}
			return &apiImporter{env: env}, nil
		},
	})
}

type apiImporter struct{ env source.Env }

func (a *apiImporter) Scan(ctx context.Context) (*hooks.ImportInventory, error) {
	var sites []string
	if err := a.env.API.GetJSON(ctx, "sites", nil, &sites); err != nil {
		return nil, err
	}
	acct := hooks.ImportAccount{Account: capabilities.ArchivedAccount{Slug: "panel", Name: "Old panel"}}
	for _, d := range sites {
		acct.Items = append(acct.Items, capabilities.ArchiveItem{
			Type: capabilities.ItemSite, Key: source.Key(capabilities.ItemSite, d), Title: d,
			Site: &capabilities.SiteItem{Domain: d, Runtime: "static"},
		})
	}
	return &hooks.ImportInventory{Source: capabilities.ArchiveSource{Product: apiSource}, Accounts: []hooks.ImportAccount{acct}}, nil
}

func (a *apiImporter) Transfers(context.Context, []capabilities.ArchiveItem) ([]hooks.ImportTransfer, error) {
	return nil, nil
}

// A migration from a panel asked through its API: the token is kept as a
// secret whose value only the requests carry, the API's host name is
// dialed at the address it resolves to that isn't this server's own, and
// the server is taken only with the certificate pinned. A name that only
// resolves to this server is never dialed.
func TestMigrationThroughAnAPI(t *testing.T) {
	f := newFlow(t, "192.0.2.174")
	var (
		mu     sync.Mutex
		dialed []string
		signed []string
	)
	panel := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		signed = append(signed, r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer panel-token" {
			http.Error(w, "sign in first", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/api/sites" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode([]string{"example.org", "shop.example.org"})
	}))
	// A client that refuses the certificate leaves a handshake error the
	// server would log.
	panel.Config.ErrorLog = log.New(io.Discard, "", 0)
	panel.StartTLS()
	t.Cleanup(panel.Close)
	f.m.resolve = func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "panel.example.net":
			// The first is this server's own address.
			return []netip.Addr{netip.MustParseAddr("203.0.113.10"), netip.MustParseAddr("198.51.100.30")}, nil
		case "self.example.net":
			return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("203.0.113.10")}, nil
		}
		return nil, fmt.Errorf("%s isn't known", host)
	}
	f.m.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		mu.Lock()
		dialed = append(dialed, addr)
		mu.Unlock()
		var d net.Dialer
		return d.DialContext(ctx, network, panel.Listener.Addr().String())
	}
	sum := sha256.Sum256(panel.Certificate().Raw)
	pin := hex.EncodeToString(sum[:])
	create := func(name, url, pin string) store.ID {
		t.Helper()
		id := store.NewID("mig")
		spec := MigrationSpec{Name: name, Source: apiSource, Settings: source.Settings{
			Reach: source.ReachAPI, API: &source.APISettings{URL: url, CertSHA256: pin},
		}}
		f.MustApply(t, changeset.Request{Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
			Secrets: map[string]string{"settings.api.token": "panel-token"},
		}}})
		return id
	}
	// failed has a scan fail, and says why: the job shows a summary of an
	// error it doesn't describe to people, so the reach is opened and
	// asked as the scan asks it, for the error itself.
	failed := func(id store.ID) string {
		t.Helper()
		f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: KindMigration, ID: id, Action: ActionScan}}})
		f.Settle(t)
		waitFor(t, f, id, func(st MigrationStatus) bool { return st.Failed != "" })
		o, err := f.m.open(context.Background(), f.get(t, id))
		if err == nil {
			_, err = o.importer.Scan(context.Background())
		}
		if err == nil {
			t.Fatal("the scan failed, but the source answers when asked again")
		}
		return err.Error()
	}

	id := create("Old panel", "https://panel.example.net:8443/api/", pin)
	if api := f.get(t, id).Spec.Settings.API; api == nil || api.Token == "" || strings.Contains(api.Token, "panel-token") {
		t.Fatalf("the API's settings are kept as %+v", api)
	}
	f.act(t, id, ActionScan, nil)
	inv := f.get(t, id).Status.Inventory
	if inv == nil || len(inv.Accounts) != 1 || len(inv.Accounts[0].Items) != 2 || inv.Accounts[0].Items[1].Title != "shop.example.org" {
		t.Fatalf("the inventory = %+v", inv)
	}
	mu.Lock()
	if len(dialed) == 0 || slices.ContainsFunc(dialed, func(a string) bool { return a != "198.51.100.30:8443" }) {
		t.Errorf("the API was dialed at %v, want 198.51.100.30:8443 alone", dialed)
	}
	if len(signed) == 0 || slices.ContainsFunc(signed, func(v string) bool { return v != "Bearer panel-token" }) {
		t.Errorf("the requests were signed in with %q", signed)
	}
	mu.Unlock()

	// A server with another certificate than the one pinned is left
	// before anything is asked of it.
	mu.Lock()
	asked := len(signed)
	mu.Unlock()
	other := create("Someone else's panel", "https://panel.example.net:8443/api/", strings.Repeat("ab", 32))
	if msg := failed(other); !strings.Contains(msg, "isn't the one pinned") {
		t.Errorf("a scan of a server whose certificate isn't the one pinned: %q", msg)
	}
	mu.Lock()
	if len(signed) != asked {
		t.Errorf("the token was sent to a server whose certificate isn't the one pinned")
	}
	reached := len(dialed)
	mu.Unlock()

	// A name that resolves to nothing but this server is never dialed.
	self := create("This server", "https://self.example.net:8443/api/", pin)
	if msg := failed(self); !strings.Contains(msg, "this server's own addresses") {
		t.Errorf("a scan of an API at this server's own address: %q", msg)
	}
	mu.Lock()
	if len(dialed) != reached {
		t.Errorf("an address of this server's own was dialed: %v", dialed[reached:])
	}
	mu.Unlock()
}

// A migration from an old server's disk mounted here: the sites are
// copied from where the disk is, never following a link out of it, again
// only bringing what changed, and finishing removes the copies while the
// disk stays as it was.
func TestMigrationFromMountedPath(t *testing.T) {
	f := newFlow(t, "192.0.2.141")
	ctx := context.Background()
	files := f.Machine.Backend().Files
	root := "/mnt/olddisk"
	write := func(p, body string) {
		t.Helper()
		full := path.Join(root, p)
		for _, dir := range ancestorsOf(path.Dir(full)) {
			if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !isExist(err) {
				t.Fatal(err)
			}
		}
		if err := files.WriteFile(ctx, full, []byte(body), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	write("www/example.net/index.html", "<h1>Net</h1>")
	write("www/example.net/cache/page.html", "cached")
	write("www/blog.example.net/post.html", "<p>post</p>")
	write("etc/shadow", "secret")
	if err := files.Symlink(ctx, "../../etc/shadow", root+"/www/example.net/shadow"); err != nil {
		t.Fatal(err)
	}
	if err := files.Symlink(ctx, "index.html", root+"/www/example.net/home"); err != nil {
		t.Fatal(err)
	}

	id := store.NewID("mig")
	bad := MigrationSpec{Name: "Old disk", Source: mountedSource, Settings: source.Settings{Mounted: &source.MountedSettings{Path: "/etc"}}}
	if _, err := f.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, bad)}}}); err == nil {
		t.Fatal("a mounted source outside /mnt and /media was taken")
	}
	spec := MigrationSpec{Name: "Old disk", Source: mountedSource, Settings: source.Settings{Mounted: &source.MountedSettings{Path: root}}}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec)}}})

	f.act(t, id, ActionScan, nil)
	mig := f.get(t, id)
	if inv := mig.Status.Inventory; inv == nil || len(inv.Accounts) != 1 || len(inv.Accounts[0].Items) != 2 {
		t.Fatalf("the inventory = %+v", mig.Status.Inventory)
	}
	if plan := mig.Status.Plan; plan == nil || plan.Blocked || slices.ContainsFunc(plan.Warnings, func(w Warning) bool { return w.Code == "transfer_unsupported" }) {
		t.Fatalf("plan = %+v", plan)
	}

	f.act(t, id, ActionSync, nil)
	mig = f.get(t, id)
	for _, tr := range mig.Status.Transfers {
		if tr.Error != "" || tr.Method != "mounted" {
			t.Errorf("%s: %s %s", tr.Item, tr.Method, tr.Error)
		}
	}
	site := stagedPath(t, mig, "site:example.net", "files")
	if got, err := files.ReadFile(ctx, site+"/index.html", 1<<20); err != nil || string(got) != "<h1>Net</h1>" {
		t.Errorf("index.html = %q %v", got, err)
	}
	if f.exists(t, site+"/shadow") || f.exists(t, site+"/cache") {
		t.Error("a link leading out of the disk, or what is left out, was copied")
	}
	if info, err := files.Stat(ctx, site+"/home"); err != nil || !info.IsSymlink() {
		t.Errorf("the link inside = %+v %v", info, err)
	}
	first := transferOf(mig, "site:example.net")

	// Again: nothing changed, so nothing is copied; a file gone goes.
	if err := files.Remove(ctx, root+"/www/example.net/home"); err != nil {
		t.Fatal(err)
	}
	f.act(t, id, ActionSync, nil)
	mig = f.get(t, id)
	if again := transferOf(mig, "site:example.net"); again.Copied != 0 || first.Copied == 0 {
		t.Errorf("copied %d, then %d again", first.Copied, again.Copied)
	}
	if f.exists(t, site+"/home") {
		t.Error("what the disk no longer has stayed in the copy")
	}

	f.importAll(t, id)
	mig = f.get(t, id)
	if mig.Status.Stage != StageImported || len(mig.Status.Previews) != 2 {
		t.Fatalf("after the import: %s, previews %+v", mig.Status.Stage, mig.Status.Previews)
	}
	f.act(t, id, ActionFinish, nil)
	if f.exists(t, remote.StagingDir(id)) || !f.exists(t, root+"/www/example.net/index.html") {
		t.Error("finishing didn't remove the copies, or touched the disk")
	}
}

func transferOf(mig *store.Object[MigrationSpec, MigrationStatus], item string) TransferState {
	for _, tr := range mig.Status.Transfers {
		if tr.Item == item {
			return tr
		}
	}
	return TransferState{}
}

func ancestorsOf(dir string) []string {
	var out []string
	for d := dir; d != "/" && d != "."; d = path.Dir(d) {
		out = append([]string{d}, out...)
	}
	return out
}

func isExist(err error) bool { return errors.Is(err, system.ErrExists) || errors.Is(err, fs.ErrExist) }

// The sources the tests register come with the migration's sources list,
// with their reaches and fields, and the settings are checked as each
// source declares them.
func TestSourceDeclarations(t *testing.T) {
	f := newFlowOf(t, "192.0.2.142", fixtures.CWP(), nil)
	srv := f.server(t, f.Admin)
	var sources struct {
		Sources []SourceInfo `json:"sources"`
	}
	if code := call(t, http.MethodGet, srv.URL+"/api/v1/migration/sources", nil, &sources); code != http.StatusOK {
		t.Fatalf("sources = %d", code)
	}
	i := slices.IndexFunc(sources.Sources, func(s SourceInfo) bool { return s.Name == archiveSource })
	if i < 0 {
		t.Fatalf("sources = %+v", sources.Sources)
	}
	got := sources.Sources[i]
	if got.Reach != "upload" || !slices.Equal(got.Reaches, []string{"upload", "download"}) || len(got.Fields) != 2 || !got.Fields[1].Secret {
		t.Errorf("the archive source = %+v", got)
	}
	cwpInfo := sources.Sources[slices.IndexFunc(sources.Sources, func(s SourceInfo) bool { return s.Name == "cwp" })]
	if !slices.Equal(cwpInfo.Reaches, []string{"ssh"}) {
		t.Errorf("cwp = %+v", cwpInfo)
	}

	for name, c := range map[string]struct {
		settings source.Settings
		field    string
	}{
		"reach it doesn't take":  {source.Settings{Reach: source.ReachSSH, SSH: &source.SSHSettings{Host: "old.example.com"}, Options: map[string]string{"account": "a"}}, "spec.settings.reach"},
		"no upload":              {source.Settings{Options: map[string]string{"account": "a"}}, "spec.settings.upload.name"},
		"archive of no format":   {source.Settings{Upload: &source.UploadSettings{Name: "backup.rar", SizeBytes: 10}, Options: map[string]string{"account": "a"}}, "spec.settings.upload.name"},
		"required option":        {source.Settings{Upload: &source.UploadSettings{Name: "b.tar", SizeBytes: 10}}, "spec.settings.options.account"},
		"option it doesn't have": {source.Settings{Upload: &source.UploadSettings{Name: "b.tar", SizeBytes: 10}, Options: map[string]string{"account": "a", "colour": "red"}}, "spec.settings.options.colour"},
		"source's own check":     {source.Settings{Upload: &source.UploadSettings{Name: "b.tar", SizeBytes: 10}, Options: map[string]string{"account": "Acme"}}, "spec.settings.options.account"},
		"download over http":     {source.Settings{Reach: source.ReachDownload, Download: &source.DownloadSettings{URL: "http://old.example.com/b.tar"}, Options: map[string]string{"account": "a"}}, "spec.settings.download.url"},
		"two reaches' settings":  {source.Settings{Upload: &source.UploadSettings{Name: "b.tar", SizeBytes: 10}, Mounted: &source.MountedSettings{Path: "/mnt/x"}, Options: map[string]string{"account": "a"}}, "spec.settings.mounted"},
	} {
		id := store.NewID("mig")
		spec := MigrationSpec{Name: name, Source: archiveSource, Settings: c.settings}
		_, err := f.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec)}}})
		var paths []string
		for _, fe := range i18n.From(err).Fields {
			paths = append(paths, fe.Path)
		}
		if err == nil || !slices.Contains(paths, c.field) {
			t.Errorf("%s: %v at %v, want an error at %s", name, err, paths, c.field)
		}
	}
	// A plain value in a secret field never reaches the store.
	id := store.NewID("mig")
	spec := MigrationSpec{Name: "plain", Source: archiveSource, Settings: source.Settings{Upload: &source.UploadSettings{Name: "b.tar", SizeBytes: 10}, Options: map[string]string{"account": "a", "passphrase": "plain"}}}
	if _, err := f.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec)}}}); err == nil {
		t.Error("a passphrase was kept in the settings")
	}
}

// poolsSource reads an old server's pools from its boot drive mounted
// here, as Unraid keeps its disks' assignments on its flash drive: the
// sites on the array stay where they are once its disks are moved in,
// and those on a data disk of it are copied.
const poolsSource = "test-pools"

func init() {
	source.Register(source.Source{
		Name: poolsSource, Title: "An old server's pools", Description: "Sites on the pools of an old server whose disks are moved in.",
		Reaches: []source.Reach{source.ReachMounted},
		Open: func(_ context.Context, env source.Env) (hooks.Importer, error) {
			return &poolsImporter{env: env}, nil
		},
	})
}

type poolsLayout struct {
	Pool  capabilities.PoolItem `json:"pool"`
	Sites map[string]string     `json:"sites"`
}

type poolsImporter struct{ env source.Env }

func (p *poolsImporter) layout(ctx context.Context) (poolsLayout, error) {
	var l poolsLayout
	files, err := p.env.Mounted.ReadFiles(ctx, 0, "config/pools.json")
	if err != nil {
		return l, err
	}
	return l, json.Unmarshal(files["config/pools.json"], &l)
}

func (p *poolsImporter) Scan(ctx context.Context) (*hooks.ImportInventory, error) {
	l, err := p.layout(ctx)
	if err != nil {
		return nil, err
	}
	inv := &hooks.ImportInventory{Source: capabilities.ArchiveSource{Product: poolsSource},
		Items: []capabilities.ArchiveItem{{Type: capabilities.ItemPool, Key: source.Key(capabilities.ItemPool, l.Pool.Name), Title: "the " + l.Pool.Name, Pool: &l.Pool}}}
	acct := hooks.ImportAccount{Account: capabilities.ArchivedAccount{Slug: "tower", Name: "Tower"}}
	for _, d := range slices.Sorted(maps.Keys(l.Sites)) {
		acct.Items = append(acct.Items, capabilities.ArchiveItem{
			Type: capabilities.ItemSite, Key: source.Key(capabilities.ItemSite, d), Title: d,
			Site: &capabilities.SiteItem{Domain: d, Runtime: "static"},
			Data: []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}},
		})
	}
	inv.Accounts = []hooks.ImportAccount{acct}
	return inv, nil
}

func (p *poolsImporter) Transfers(ctx context.Context, items []capabilities.ArchiveItem) ([]hooks.ImportTransfer, error) {
	l, err := p.layout(ctx)
	if err != nil {
		return nil, err
	}
	var out []hooks.ImportTransfer
	for _, it := range items {
		place := l.Sites[it.Site.Domain]
		method := hooks.TransferMounted
		if place == l.Pool.Name {
			method = hooks.TransferAdopt
		}
		out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "files", Method: method, Path: place + "/www/" + it.Site.Domain})
	}
	return out, nil
}

// fakeStorage takes pools in as the storage module would, mounting their
// places where the test put their files.
type fakeStorage struct {
	mounts   map[string]string
	mu       sync.Mutex
	adopted  []capabilities.AdoptRequest
	released []store.ID
	// refuse is the name of a pool it can't take in.
	refuse string
}

func (s *fakeStorage) Pools(context.Context, store.Reader) ([]capabilities.StoragePool, error) {
	return nil, nil
}

func (s *fakeStorage) Allocate(context.Context, store.Reader, capabilities.VolumeRequest) (capabilities.VolumePlan, error) {
	return capabilities.VolumePlan{}, errors.New("the test makes no volumes")
}

func (s *fakeStorage) Release(_ context.Context, _ store.Reader, owner store.ID, keepData bool) ([]changeset.Change, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !keepData {
		s.released = append(s.released, owner)
	}
	return nil, nil
}

func (s *fakeStorage) Volumes(context.Context, store.Reader, store.ID) ([]capabilities.StorageVolume, error) {
	return nil, nil
}

func (s *fakeStorage) Adopt(_ context.Context, _ store.Reader, req capabilities.AdoptRequest) (capabilities.AdoptPlan, error) {
	if err := req.Validate(); err != nil {
		return capabilities.AdoptPlan{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refuse != "" && req.Pool.Name == s.refuse {
		return capabilities.AdoptPlan{}, errors.New("the disk is away")
	}
	s.adopted = append(s.adopted, req)
	plan := capabilities.AdoptPlan{Mounts: map[string]string{}}
	for _, p := range req.Pool.Places() {
		plan.Mounts[p] = s.mounts[p]
	}
	if req.Keep {
		plan.Pool = capabilities.StoragePool{ID: "pool_01j9x3k4m5n6p7q8r9s0t1u2v3", Name: req.Pool.Name, Type: req.Pool.Type, ReadOnly: true}
	}
	return plan, nil
}

// seedPool writes the old server's flash drive, which lays out a pool of
// an array and a data disk, and a site on each.
func seedPool(t *testing.T, f *flow) {
	t.Helper()
	ctx := context.Background()
	layout, _ := json.Marshal(poolsLayout{
		Pool: capabilities.PoolItem{Name: "array", Type: "parity", Disks: []capabilities.PoolDisk{
			{Slot: "parity", Role: "parity", Serial: "WD-PARITY1", SizeBytes: 4 << 40},
			{Slot: "disk1", Role: "data", Serial: "WD-DATA1", SizeBytes: 4 << 40, FileSystem: "xfs"},
		}},
		Sites: map[string]string{"media.example": "array", "app.example": "disk1"},
	})
	files := f.Machine.Backend().Files
	for p, body := range map[string]string{
		"/mnt/flash/config/pools.json":                     string(layout),
		"/mnt/racksail/array/www/media.example/index.html": "<h1>Media</h1>",
		"/mnt/racksail/disk1/www/app.example/index.html":   "<h1>App</h1>",
	} {
		for _, dir := range ancestorsOf(path.Dir(p)) {
			if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !isExist(err) {
				t.Fatal(err)
			}
		}
		if err := files.WriteFile(ctx, p, []byte(body), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
}

// createPoolMigration creates a migration from the flash drive seedPool
// wrote.
func createPoolMigration(t *testing.T, f *flow) store.ID {
	t.Helper()
	id := store.NewID("mig")
	spec := MigrationSpec{Name: "Tower", Source: poolsSource, Settings: source.Settings{Mounted: &source.MountedSettings{Path: "/mnt/flash"}}}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec)}}})
	return id
}

// Deleting a migration that never finished lets go of what it holds: the
// source's disks the storage module mounted for it alone, and the copies
// in its staging directory, with an upload whole or half sent.
func TestDeleteUnfinishedMigration(t *testing.T) {
	storage := &fakeStorage{mounts: map[string]string{"array": "/mnt/racksail/array", "disk1": "/mnt/racksail/disk1"}}
	f := newFlowWith(t, "192.0.2.146", fixtures.CWP(), nil, modulestest.StandIn("storage", capabilities.Storage.Provide(storage)))
	f.TurnOn(t, "storage")
	seedPool(t, f)
	id := createPoolMigration(t, f)
	f.act(t, id, ActionScan, nil)
	f.act(t, id, ActionSync, nil)
	if len(storage.adopted) != 1 || len(storage.released) != 0 || !f.exists(t, remote.StagingDir(id)) {
		t.Fatalf("the pool was taken in as %+v and let go for %v", storage.adopted, storage.released)
	}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: KindMigration, ID: id}}})
	if !slices.Equal(storage.released, []store.ID{id}) {
		t.Errorf("deleting the migration let go of the disks of %v", storage.released)
	}
	if f.exists(t, remote.StagingDir(id)) {
		t.Error("deleting the migration left its copies")
	}
	if !f.exists(t, "/mnt/racksail/array/www/media.example/index.html") {
		t.Error("deleting the migration touched the adopted pool")
	}

	srv := f.server(t, f.Admin)
	base := srv.URL + "/api/v1/migration"
	archive := make([]byte, remote.UploadChunkBytes+(1<<10))
	if _, err := rand.Read(archive); err != nil {
		t.Fatal(err)
	}
	for name, pieces := range map[string][]int{"half sent": {1}, "whole": {0, 1}} {
		up := store.NewID("mig")
		spec := MigrationSpec{Name: "Acme's backup", Source: archiveSource, Settings: source.Settings{
			Upload:  &source.UploadSettings{Name: "acme.tar.gz", SizeBytes: int64(len(archive))},
			Options: map[string]string{"account": "acme"},
		}}
		f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: KindMigration, ID: up, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec)}}})
		if st := upload(t, base, up, archive, pieces...); len(st.Parts) != len(pieces) {
			t.Fatalf("%s: the upload is %+v", name, st)
		}
		if !f.exists(t, remote.StagingDir(up)) {
			t.Fatalf("%s: the upload isn't in the staging directory", name)
		}
		f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: KindMigration, ID: up}}})
		if f.exists(t, remote.StagingDir(up)) {
			t.Errorf("%s: deleting the migration left the upload", name)
		}
	}
	if f.exists(t, remote.StagingRoot) {
		t.Error("deleting the last migration left the staging root")
	}
}

// A migration from an old server whose disks are moved in: the storage
// module takes its pool in once, read-only, before anything is read from
// it; the site on the array stays where it is and is imported there,
// while the one on a data disk is copied; the pool can't be made writable
// until the migration finishes, which lets go of the disks it mounted for
// itself alone. Without the storage module the plan says neither site's
// files can come over.
func TestMigrationFromAdoptedPool(t *testing.T) {
	ctx := context.Background()
	seed := func(f *flow) { seedPool(t, f) }
	create := func(f *flow) store.ID { return createPoolMigration(t, f) }

	// Without the storage module nothing reads the pool.
	off := newFlow(t, "192.0.2.144")
	seed(off)
	id := create(off)
	off.act(t, id, ActionScan, nil)
	var warned []string
	for _, w := range off.get(t, id).Status.Plan.Warnings {
		if w.Code == "transfer_unsupported" && strings.Contains(w.Message, "storage module") {
			warned = append(warned, w.Item)
		}
	}
	if slices.Sort(warned); !slices.Equal(warned, []string{"site:app.example", "site:media.example"}) {
		t.Errorf("without the storage module the plan warns of %v", warned)
	}

	storage := &fakeStorage{mounts: map[string]string{"array": "/mnt/racksail/array", "disk1": "/mnt/racksail/disk1"}}
	f := newFlowWith(t, "192.0.2.145", fixtures.CWP(), nil, modulestest.StandIn("storage", capabilities.Storage.Provide(storage)))
	f.TurnOn(t, "storage")
	seed(f)
	id = create(f)
	f.act(t, id, ActionScan, nil)
	if plan := f.get(t, id).Status.Plan; slices.ContainsFunc(plan.Warnings, func(w Warning) bool { return w.Code == "transfer_unsupported" }) {
		t.Fatalf("plan = %+v", plan.Warnings)
	}
	f.act(t, id, ActionSync, nil)
	mig := f.get(t, id)
	if len(storage.adopted) != 1 || !storage.adopted[0].Keep || storage.adopted[0].Pool.Name != "array" || storage.adopted[0].Owner.ID != id {
		t.Fatalf("the pool was taken in as %+v", storage.adopted)
	}
	if mig.Status.Mounts["disk1"] != "/mnt/racksail/disk1" || len(mig.Status.Adopted) != 1 || mig.Status.Adopted[0].Name != "array" {
		t.Fatalf("mounts %v, adopted %+v", mig.Status.Mounts, mig.Status.Adopted)
	}
	media, app := transferOf(mig, "site:media.example"), transferOf(mig, "site:app.example")
	if media.Error != "" || media.Method != "adopt" || media.InPlace != "/mnt/racksail/array/www/media.example" {
		t.Errorf("the adopted site: %+v", media)
	}
	if app.Error != "" || app.Method != "mounted" || app.Copied != 1 {
		t.Errorf("the copied site: %+v", app)
	}
	files := f.Machine.Backend().Files
	if got, err := files.ReadFile(ctx, stagedPath(t, mig, "site:app.example", "files")+"/index.html", 1<<20); err != nil || string(got) != "<h1>App</h1>" {
		t.Errorf("the copy of app.example = %q %v", got, err)
	}
	// Copying again takes nothing in again.
	f.act(t, id, ActionSync, nil)
	if len(storage.adopted) != 1 {
		t.Errorf("the pool was taken in %d times", len(storage.adopted))
	}

	writable := &hooks.Context{Change: &changeset.ResourceChange{Op: changeset.OpAction, Action: "make_writable", Kind: poolKind, ID: mig.Status.Adopted[0].Pool}}
	if err := f.m.checkWritable(ctx, writable); err == nil || !strings.Contains(err.Error(), "Tower") {
		t.Errorf("making the pool writable while the migration reads it: %v", err)
	}

	f.importAll(t, id)
	var inPlace []capabilities.ImportData
	for _, req := range f.web.imports() {
		for _, d := range req.Data {
			if d.InPlace {
				inPlace = append(inPlace, d)
			}
		}
	}
	if len(inPlace) != 1 || inPlace[0].Item != "site:media.example" || inPlace[0].Path != "/mnt/racksail/array/www/media.example" {
		t.Errorf("the import read in place %+v", inPlace)
	}
	f.act(t, id, ActionFinish, nil)
	if !slices.Equal(storage.released, []store.ID{id}) {
		t.Errorf("finishing let go of the disks of %v", storage.released)
	}
	if err := f.m.checkWritable(ctx, writable); err != nil {
		t.Errorf("making the pool writable once the migration finished: %v", err)
	}
	if !f.exists(t, "/mnt/racksail/array/www/media.example/index.html") {
		t.Error("finishing touched the adopted pool")
	}
}

// Data taken over where it is must be a directory or a file on the
// source's disks: the import reads it in place, so a link the old
// server's owner left there, which could lead it to /etc, is refused.
func TestAdoptedDataIsNoLink(t *testing.T) {
	ctx := context.Background()
	storage := &fakeStorage{mounts: map[string]string{"array": "/mnt/racksail/array", "disk1": "/mnt/racksail/disk1"}}
	f := newFlowWith(t, "192.0.2.147", fixtures.CWP(), nil, modulestest.StandIn("storage", capabilities.Storage.Provide(storage)))
	f.TurnOn(t, "storage")
	seedPool(t, f)
	files := f.Machine.Backend().Files
	site := "/mnt/racksail/array/www/media.example"
	if err := files.RemoveAll(ctx, site); err != nil {
		t.Fatal(err)
	}
	if err := files.Symlink(ctx, "/etc", site); err != nil {
		t.Fatal(err)
	}
	id := createPoolMigration(t, f)
	f.act(t, id, ActionScan, nil)
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: KindMigration, ID: id, Action: ActionSync}}})
	f.Settle(t)
	mig := waitFor(t, f, id, func(st MigrationStatus) bool { return st.Failed != "" })
	media, app := transferOf(mig, "site:media.example"), transferOf(mig, "site:app.example")
	if media.Method != "adopt" || media.InPlace != "" || !strings.Contains(media.Error, "is a link on the source's disks") {
		t.Errorf("a link taken over where it is: %+v", media)
	}
	if app.Error != "" || app.Copied != 1 {
		t.Errorf("the copied site: %+v", app)
	}
	if !strings.Contains(mig.Status.Failed, "1 of 2 copies failed") {
		t.Errorf("the sync ended with %q", mig.Status.Failed)
	}
}

// towerLayout is an old server's pool of a parity disk and a data disk,
// with a site on the array and one on the data disk.
func towerLayout(t *testing.T, serial string) []byte {
	t.Helper()
	layout, err := json.Marshal(poolsLayout{
		Pool: capabilities.PoolItem{Name: "array", Type: "parity", Disks: []capabilities.PoolDisk{
			{Slot: "parity", Role: "parity", Serial: "WD-PARITY" + serial, SizeBytes: 4 << 40},
			{Slot: "disk1", Role: "data", Serial: "WD-DATA" + serial, SizeBytes: 4 << 40, FileSystem: "xfs"},
		}},
		Sites: map[string]string{"media.example": "array", "app.example": "disk1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return layout
}

// seedTower puts the old server's flash drive and disks where the storage
// module mounts them.
func seedTower(t *testing.T, f *flow, layout []byte) {
	t.Helper()
	ctx := context.Background()
	files := f.Machine.Backend().Files
	for p, body := range map[string]string{
		"/mnt/flash/config/pools.json":                     string(layout),
		"/mnt/racksail/array/www/media.example/index.html": "<h1>Media</h1>",
		"/mnt/racksail/disk1/www/app.example/index.html":   "<h1>App</h1>",
	} {
		for _, dir := range ancestorsOf(path.Dir(p)) {
			if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !isExist(err) {
				t.Fatal(err)
			}
		}
		if err := files.WriteFile(ctx, p, []byte(body), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
}

// A pool mounted for a copy alone, as for a site on one of its disks, is
// let go and taken in again to stay before a site on it is taken over
// where it is: the pool is then kept, read-only until the migration
// finishes, rather than let go at the end under the site that lives on it.
func TestAdoptAfterMountedCopy(t *testing.T) {
	ctx := context.Background()
	storage := &fakeStorage{mounts: map[string]string{"array": "/mnt/racksail/array", "disk1": "/mnt/racksail/disk1"}}
	f := newFlowWith(t, "192.0.2.146", fixtures.CWP(), nil, modulestest.StandIn("storage", capabilities.Storage.Provide(storage)))
	f.TurnOn(t, "storage")
	seedTower(t, f, towerLayout(t, "2"))
	id := store.NewID("mig")
	spec := MigrationSpec{Name: "Tower", Source: poolsSource, Settings: source.Settings{Mounted: &source.MountedSettings{Path: "/mnt/flash"}},
		Selection: Selection{Skip: []string{"site:media.example"}}}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec)}}})
	f.act(t, id, ActionScan, nil)
	f.act(t, id, ActionSync, nil)
	mig := f.get(t, id)
	if len(storage.adopted) != 1 || storage.adopted[0].Keep || len(mig.Status.Adopted) != 0 || mig.Status.Mounts["array"] == "" {
		t.Fatalf("the copy alone took the pool in as %+v: adopted %+v, mounts %v", storage.adopted, mig.Status.Adopted, mig.Status.Mounts)
	}

	mig.Spec.Selection.Skip = nil
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: KindMigration, ID: id, Spec: modulestest.JSON(t, mig.Spec)}}})
	f.act(t, id, ActionScan, nil)
	f.act(t, id, ActionSync, nil)
	mig = f.get(t, id)
	if len(storage.adopted) != 2 || !storage.adopted[1].Keep || !slices.Equal(storage.released, []store.ID{id}) {
		t.Fatalf("the pool was taken in as %+v and let go for %v", storage.adopted, storage.released)
	}
	if len(mig.Status.Adopted) != 1 || mig.Status.Adopted[0].Name != "array" || mig.Status.Mounts["disk1"] != "/mnt/racksail/disk1" {
		t.Fatalf("adopted %+v, mounts %v", mig.Status.Adopted, mig.Status.Mounts)
	}
	if media := transferOf(mig, "site:media.example"); media.Error != "" || media.Method != "adopt" || media.InPlace != "/mnt/racksail/array/www/media.example" {
		t.Errorf("the adopted site: %+v", media)
	}
	if app := transferOf(mig, "site:app.example"); app.Error != "" || app.Method != "mounted" {
		t.Errorf("the copied site: %+v", app)
	}
	writable := &hooks.Context{Change: &changeset.ResourceChange{Op: changeset.OpAction, Action: "make_writable", Kind: poolKind, ID: mig.Status.Adopted[0].Pool}}
	if err := f.m.checkWritable(ctx, writable); err == nil {
		t.Error("the pool a site was taken over on may be made writable while the migration reads it")
	}
	// Copying again takes nothing in again.
	f.act(t, id, ActionSync, nil)
	if len(storage.adopted) != 2 || len(storage.released) != 1 {
		t.Errorf("copying again took the pool in %d times and let it go %d", len(storage.adopted), len(storage.released))
	}
}

// A directory a person mounted stays theirs: a source can copy from it,
// but nothing on it is taken over where it is.
func TestAdoptRefusesMountedDirectory(t *testing.T) {
	o := &opened{mig: &store.Object[MigrationSpec, MigrationStatus]{Status: MigrationStatus{Inventory: &hooks.ImportInventory{}}}}
	o.env.Mounted = &remote.Mounted{}
	err := o.supported(hooks.ImportTransfer{Item: "site:x", Data: "files", Method: hooks.TransferAdopt, Path: source.MountedPlace + "/www/x"}, nil, nil)
	var why *unsupportedError
	if !errors.As(err, &why) || why.why != whyMountedByHand {
		t.Errorf("an adopt transfer on a directory mounted by hand: %v", err)
	}
}

// Transfers that can't be copied when the copy runs, as once the storage
// module was turned off after the scan, are kept as the scan keeps those
// it finds, so the plan warns of them rather than the import refusing
// their items as never copied; they go once they can be copied again.
func TestSyncKeepsUnsupported(t *testing.T) {
	storage := &fakeStorage{mounts: map[string]string{"array": "/mnt/racksail/array", "disk1": "/mnt/racksail/disk1"}}
	f := newFlowWith(t, "192.0.2.147", fixtures.CWP(), nil, modulestest.StandIn("storage", capabilities.Storage.Provide(storage)))
	f.TurnOn(t, "storage")
	seedTower(t, f, towerLayout(t, "3"))
	id := store.NewID("mig")
	spec := MigrationSpec{Name: "Tower", Source: poolsSource, Settings: source.Settings{Mounted: &source.MountedSettings{Path: "/mnt/flash"}}}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec)}}})
	f.act(t, id, ActionScan, nil)
	warned := func() []string {
		t.Helper()
		var out []string
		for _, w := range f.get(t, id).Status.Plan.Warnings {
			if w.Code == "transfer_unsupported" && w.Params["why"] == "storage_off" && w.Params["data"] == "files" {
				out = append(out, w.Item)
			}
		}
		slices.Sort(out)
		return out
	}
	if got := warned(); len(got) != 0 {
		t.Fatalf("the plan warns of %v with the storage module on", got)
	}
	f.TurnOff(t, "storage")
	f.act(t, id, ActionSync, nil)
	mig := f.get(t, id)
	if len(mig.Status.Unsupported) != 2 || mig.Status.Unsupported[0].Why != "storage_off" {
		t.Fatalf("unsupported = %+v", mig.Status.Unsupported)
	}
	if got := warned(); !slices.Equal(got, []string{"site:app.example", "site:media.example"}) {
		t.Errorf("once the storage module is off the plan warns of %v", got)
	}
	f.TurnOn(t, "storage")
	f.act(t, id, ActionSync, nil)
	if mig := f.get(t, id); len(mig.Status.Unsupported) != 0 || len(warned()) != 0 {
		t.Errorf("with the storage module on again: unsupported %+v, warnings for %v", mig.Status.Unsupported, warned())
	}
}

// addonImporter is an add-on's importer: it reads the settings it was
// opened with, and copies its one site's files out of an archive, which
// add-ons' importers aren't given.
type addonImporter struct{}

func (addonImporter) Scan(context.Context) (*hooks.ImportInventory, error) {
	acct := hooks.ImportAccount{Account: capabilities.ArchivedAccount{Slug: "acme", Name: "Acme"}}
	acct.Items = []capabilities.ArchiveItem{{
		Type: capabilities.ItemSite, Key: source.Key(capabilities.ItemSite, "addon.example"), Title: "addon.example",
		Site: &capabilities.SiteItem{Domain: "addon.example", Runtime: "static"},
		Data: []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}},
	}}
	return &hooks.ImportInventory{Source: capabilities.ArchiveSource{Product: "hosting-panel"}, Accounts: []hooks.ImportAccount{acct}}, nil
}

func (addonImporter) Transfers(_ context.Context, items []capabilities.ArchiveItem) ([]hooks.ImportTransfer, error) {
	var out []hooks.ImportTransfer
	for _, it := range items {
		out = append(out, hooks.ImportTransfer{Item: it.Key, Data: "files", Method: hooks.TransferArchive, Path: "sites/" + it.Site.Domain})
	}
	return out, nil
}

// An add-on's importer is opened through provide.importer with its
// settings, the values of its secret options in place of their
// references, as add-ons get them; its options are checked as text, and
// the plan warns of what it would copy by a means this server doesn't have
// for it, as for the sources the module comes with.
func TestAddonImporter(t *testing.T) {
	f := newFlow(t, "192.0.2.148")
	var mu sync.Mutex
	var opened []source.Settings
	if err := f.Hooks.Registry.Register(hooks.Registration{
		Point: hooks.ProvideImporter, Kind: hooks.Provide, Owner: "addon:hosting-panel",
		Provider: &hooks.Provider{Name: "hosting-panel", Title: "Hosting panel", Settings: map[string]any{},
			Open: func(_ context.Context, raw json.RawMessage) (any, error) {
				var s source.Settings
				if err := json.Unmarshal(raw, &s); err != nil {
					return nil, err
				}
				mu.Lock()
				opened = append(opened, s)
				mu.Unlock()
				return addonImporter{}, nil
			}},
	}); err != nil {
		t.Fatal(err)
	}
	id := store.NewID("mig")
	spec := MigrationSpec{Name: "From the panel", Source: "hosting-panel", Settings: source.Settings{Options: map[string]string{"account": "acme"}}}
	bad := spec
	bad.Settings.Options = map[string]string{"Not-A-Name": "x"}
	if cs, err := f.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: KindMigration, ID: store.NewID("mig"), Scope: store.ServerScope(), Spec: modulestest.JSON(t, bad)}}}); err == nil && cs.State == changeset.StateApplied {
		t.Error("an add-on importer's option with a name no setting has was taken")
	}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec),
		Secrets: map[string]string{"settings.options.token": "panel-t0ken"},
	}}})
	if got := f.get(t, id).Spec.Settings.Options["token"]; got == "" || strings.Contains(got, "t0ken") {
		t.Fatalf("the token is kept as %q", got)
	}
	f.act(t, id, ActionScan, nil)
	mu.Lock()
	got := slices.Clone(opened)
	mu.Unlock()
	if len(got) == 0 || got[0].Options["token"] != "panel-t0ken" || got[0].Options["account"] != "acme" {
		t.Fatalf("the importer was opened with %+v", got)
	}
	mig := f.get(t, id)
	if !slices.ContainsFunc(mig.Status.Plan.Warnings, func(w Warning) bool {
		return w.Code == "transfer_unsupported" && w.Item == "site:addon.example" && w.Params["why"] == "no_archive" && w.Params["method"] == "archive"
	}) {
		t.Errorf("the plan doesn't warn of what the importer can't copy: %+v", mig.Status.Plan.Warnings)
	}
	if len(mig.Status.Unsupported) != 1 || mig.Status.Unsupported[0].Why != "no_archive" {
		t.Errorf("unsupported = %+v", mig.Status.Unsupported)
	}
}
