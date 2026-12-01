package backups

import (
	"archive/tar"
	"bytes"
	"io"
	"net/http"
	"path"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// archiveEntry is a file of an archive the tests take apart and make again.
type archiveEntry struct {
	name string
	body []byte
	dir  bool
}

// unpackEntries reads a tar.zst archive's entries, in order.
func unpackEntries(t *testing.T, data []byte) []archiveEntry {
	t.Helper()
	dr, err := system.Decompress(system.FormatTarZst, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer dr.Close()
	var out []archiveEntry
	tr := tar.NewReader(dr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, archiveEntry{name: h.Name, body: body, dir: h.Typeflag == tar.TypeDir})
	}
}

// packEntries writes entries as a tar.zst archive, in the order given.
func packEntries(t *testing.T, entries []archiveEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0o600, Size: int64(len(e.body)), Typeflag: tar.TypeReg}
		if e.dir {
			h = &tar.Header{Name: e.name, Mode: 0o700, Typeflag: tar.TypeDir}
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(e.body); err != nil {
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

// exportArchive makes an archive of an account with a site, whose files
// are its data, and the extra items given, and answers with its file.
func (te *testEnv) exportArchive(t *testing.T, extra ...capabilities.ArchiveItem) []byte {
	t.Helper()
	te.key(t)
	scope, _ := te.account(t)
	site := te.site(t, scope, "shop", map[string]string{"index.php": "hello"})
	id := store.NewID(Archive.Info().Prefix)
	const files = "data/web/shop.example.com.tar.zst"
	te.archive.Exported(site, capabilities.ArchiveExport{
		Items: append([]capabilities.ArchiveItem{{
			Type: capabilities.ItemSite, Key: "site:shop.example.com", Title: "shop", Resource: site,
			Site: &capabilities.SiteItem{Domain: "shop.example.com", Runtime: "static"},
			Data: []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar}},
		}}, extra...),
		Contents: []capabilities.ArchiveContent{{
			Type: capabilities.ContentFiles, Resource: site, Item: "site:shop.example.com", Name: "files", Path: files, Format: capabilities.FormatTar,
		}},
		Steps: []agent.Step{
			agent.EnsureDir.Step(agent.EnsureDirInput{Path: path.Dir(archiveDir(id) + "/" + files), Mode: 0o700, Parents: true}),
			agent.WriteFile.Step(agent.WriteFileInput{Path: archiveDir(id) + "/" + files, Content: []byte("the shop's files"), Mode: 0o600}),
		},
	})
	te.MustApply(t, changeset.Request{Title: "Archive acme", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Archive.Name(), ID: id, Scope: scope, Spec: modulestest.JSON(t, ArchiveSpec{Secrets: SecretsOmit}),
	}}})
	statusOf(t, te, Archive, id, "the archive in its status", func(st ArchiveStatus) bool { return st.State == StateDone })
	data, err := te.Machine.Backend().Files.ReadFile(ctx, archiveFile(id), 0)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// put writes a file of an account's, such as an archive it uploaded.
func (te *testEnv) put(t *testing.T, p string, data []byte) {
	t.Helper()
	if err := te.Machine.Backend().Files.WriteFile(ctx, p, data, 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
}

// importDirs lists the directories imports unpack into.
func (te *testEnv) importDirs() []string {
	list, err := agent.ListDir.Call(ctx, te.Agent, agent.PathInput{Path: ArchivesDir}, agent.CallOptions{})
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range list.Entries {
		if strings.HasPrefix(path.Base(e.Path), "import-") {
			out = append(out, e.Path)
		}
	}
	return out
}

// importArchive imports an archive into an account through the API and
// answers with the import's job, after it ended.
func (te *testEnv) importArchive(t *testing.T, acct store.ID, archive string, dryRun bool) (int, ImportResult, *jobs.Job) {
	t.Helper()
	srv := te.apiServer(t, te.Admin)
	u := srv.URL + "/api/v1/backups/imports?owner=account:" + string(acct)
	if dryRun {
		u += "&dryRun=true"
	}
	var out ImportResult
	code := call(t, http.MethodPost, u, strings.NewReader(`{"path":"`+archive+`"}`), &out)
	if code >= 300 || out.Job == "" {
		return code, out, nil
	}
	return code, out, te.wait(t, out.Job)
}

// An import reads the archive's manifest and secrets without unpacking
// anything, so a preview writes nothing; its job unpacks the archive no
// further than the manifest says, checks it and puts its data in place.
func TestImportUnpacksInItsJob(t *testing.T) {
	te := newEnv(t)
	data := te.exportArchive(t)
	if entries := unpackEntries(t, data); len(entries) == 0 || entries[0].name != capabilities.ManifestFile {
		t.Fatalf("the archive doesn't start with its manifest: %+v", entries)
	}
	other, slug := te.account(t)
	upload := accountHome(slug) + "/shop.tar.zst"
	te.put(t, upload, data)

	code, out, _ := te.importArchive(t, other.ID, upload, true)
	if code != http.StatusOK || !out.ChangeSet.DryRun || out.Job != "" {
		t.Fatalf("previewing the import = %d %+v", code, out)
	}
	if dirs := te.importDirs(); len(dirs) > 0 {
		t.Fatalf("previewing the import wrote %v", dirs)
	}
	code, out, job := te.importArchive(t, other.ID, upload, false)
	if code >= 300 || job == nil || job.State != jobs.StateSucceeded {
		t.Fatalf("the import = %d %+v, its job %+v", code, out, job)
	}
	from := te.read(t, importedFrom(slug, "shop"))
	if !strings.HasPrefix(from, ArchivesDir+"/import-") || !strings.HasSuffix(from, ".tar.zst") {
		t.Errorf("the site's data was put in place from %q", from)
	}
	if dirs := te.importDirs(); len(dirs) > 0 {
		t.Errorf("the import left %v behind", dirs)
	}
}

// An archive that unpacks to more than its manifest says is stopped there,
// and one that changed after the import was planned is refused; either
// way the import's change set is undone, so nothing of it stays.
func TestImportRefusesAnArchiveThatIsntWhatWasPlanned(t *testing.T) {
	te := newEnv(t)
	data := te.exportArchive(t)
	entries := unpackEntries(t, data)
	for i, e := range entries {
		if strings.HasPrefix(e.name, "data/") && !e.dir {
			// Far more than the manifest says, and next to nothing packed.
			entries[i].body = append(e.body, make([]byte, 8<<20)...)
		}
	}
	bomb := packEntries(t, entries)
	other, slug := te.account(t)
	sites := func() int {
		page, err := te.Store.List(ctx, store.Query{Kind: siteKind.Name(), Scope: &other})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, r := range page.Items {
			if r.DeletedAt == nil {
				n++
			}
		}
		return n
	}

	for _, tc := range []struct {
		name    string
		archive []byte
		swap    []byte
		want    string
	}{
		{name: "bomb", archive: bomb, want: "unpacks to more than"},
		{name: "changed", archive: data, swap: append(append([]byte{}, data...), 0), want: "changed since"},
	} {
		upload := accountHome(slug) + "/" + tc.name + ".tar.zst"
		te.put(t, upload, tc.archive)
		plan, err := te.m.planImport(ctx, te.Services, other, ImportRequest{Path: upload})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if tc.swap != nil {
			te.put(t, upload, tc.swap)
		}
		cs := te.MustApply(t, plan.Request)
		job, err := te.Queue.Enqueue(ctx, jobImport, importArgsOf(plan, upload, cs.ID), jobs.Options{Title: "Import", Scope: other})
		if err != nil {
			t.Fatal(err)
		}
		done := te.wait(t, job.ID)
		if done.State != jobs.StateFailed || done.Error == nil || !strings.Contains(done.Error.Message, tc.want) {
			t.Errorf("%s: the import's job = %s %+v", tc.name, done.State, done.Error)
		}
		eventually(t, tc.name+": the import's site undone", func() bool { return sites() == 0 })
		if te.exists(importedFrom(slug, "shop")) {
			t.Errorf("%s: the import put data in place", tc.name)
		}
		if dirs := te.importDirs(); len(dirs) > 0 {
			t.Errorf("%s: the import left %v behind", tc.name, dirs)
		}
	}
}

// An import is held to the room it has: what the account's plan leaves
// of its disk space, and, reading an archive whose manifest comes after
// its data, no further than that.
func TestImportIsHeldToThePlansDiskSpace(t *testing.T) {
	te := newEnv(t)
	data := te.exportArchive(t)
	other, slug := te.account(t)
	upload := accountHome(slug) + "/shop.tar.zst"
	te.put(t, upload, data)
	te.plans.Put(other.ID, capabilities.AccountPlan{Name: "Small", Limits: map[string]int64{diskMeter: 10 << 20}, Backups: capabilities.PlanBackups{Frequency: capabilities.BackupDaily}})
	if _, err := te.m.planImport(ctx, te.Services, other, ImportRequest{Path: upload}); err != nil {
		t.Fatalf("an import with room: %v", err)
	}
	te.disk.set(other.ID, 10<<20-100)
	_, err := te.m.planImport(ctx, te.Services, other, ImportRequest{Path: upload})
	if !ErrImportTooBig.Is(err) || !strings.Contains(err.Error(), "plan leaves room for 100 bytes") {
		t.Fatalf("an import past the plan's disk space: %v", err)
	}

	// A manifest after 64 KiB of data is past what the plan leaves.
	te.disk.set(other.ID, 10<<20-32<<10)
	entries := unpackEntries(t, data)
	var late []archiveEntry
	for _, e := range entries {
		if e.name != capabilities.ManifestFile {
			late = append(late, e)
		}
	}
	late = append([]archiveEntry{{name: "padding", body: make([]byte, 64<<10)}}, late...)
	late = append(late, entries[0])
	te.put(t, upload, packEntries(t, late))
	_, err = te.m.planImport(ctx, te.Services, other, ImportRequest{Path: upload})
	if !ErrImportTooBig.Is(err) || !strings.Contains(err.Error(), "more than 32 KiB") {
		t.Fatalf("reading through more than the plan leaves: %v", err)
	}
	if dirs := te.importDirs(); len(dirs) > 0 {
		t.Errorf("planning imports wrote %v", dirs)
	}
}

// Reading an archive stays under /srv/racksail and /mnt/racksail, never
// follows a link there, and stops once it has read what it may.
func TestReadArchive(t *testing.T) {
	te := newEnv(t)
	_, slug := te.account(t)
	home := accountHome(slug)
	te.put(t, home+"/a.tar.zst", packEntries(t, []archiveEntry{
		{name: "big", body: make([]byte, 1<<20)}, {name: capabilities.ManifestFile, body: []byte("{}")},
	}))
	read := func(p string, maxBytes int64) (ReadArchiveResult, error) {
		return ReadArchive.Call(ctx, te.Agent, ReadArchiveInput{
			Path: p, Format: system.FormatTarZst, Names: []string{capabilities.ManifestFile}, MaxRead: 1 << 10, MaxBytes: maxBytes, MaxEntries: 10,
		}, agent.CallOptions{})
	}
	if got, err := read(home+"/a.tar.zst", 2<<20); err != nil || string(got.Files[capabilities.ManifestFile]) != "{}" || got.TooBig {
		t.Errorf("reading the manifest = %+v, %v", got, err)
	}
	if got, err := read(home+"/a.tar.zst", 1<<19); err != nil || !got.TooBig || len(got.Files) != 0 {
		t.Errorf("reading past maxBytes = %+v, %v", got, err)
	}
	if err := te.Machine.Backend().Files.Symlink(ctx, "/etc/os-release", home+"/link.tar.zst"); err != nil {
		t.Fatal(err)
	}
	if _, err := read(home+"/link.tar.zst", 2<<20); err == nil {
		t.Error("read an archive through a link")
	}
	if _, err := read("/etc/racksail/a.tar.zst", 2<<20); err == nil {
		t.Error("read an archive outside the accounts' directories")
	}
}
