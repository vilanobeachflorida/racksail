package remote_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io/fs"
	"net/netip"
	"path"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote/remotetest"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

const migID = store.ID("mig_01h455vb4pex5vsknk084sn02q")

type entry struct {
	name, body, link string
	typ              byte
}

func tarOf(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0o644, Typeflag: e.typ, Linkname: e.link, Size: int64(len(e.body))}
		switch e.typ {
		case 0:
			h.Typeflag = tar.TypeReg
		case tar.TypeDir:
			h.Mode, h.Size = 0o755, 0
		default:
			h.Size = 0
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
	return buf.Bytes()
}

func gzipped(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zstded(t *testing.T, data []byte) []byte {
	t.Helper()
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	return enc.EncodeAll(data, nil)
}

// stage writes a file into the migration's staging directory, as an
// upload or a fetch leaves one there.
func stage(t *testing.T, env *remotetest.Env, rel string, data []byte) string {
	t.Helper()
	ctx := context.Background()
	files := env.Machine.Backend().Files
	p := remote.StagingDir(migID) + "/" + rel
	for _, dir := range parents(path.Dir(p)) {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
			t.Fatal(err)
		}
	}
	if err := files.WriteFile(ctx, p, data, 0o600, system.Owner{User: remote.User}); err != nil {
		t.Fatal(err)
	}
	return p
}

func parents(dir string) []string {
	var out []string
	for d := dir; d != "/" && d != "."; d = path.Dir(d) {
		out = append([]string{d}, out...)
	}
	return out
}

// Taking data out of an archive keeps each member's files and the links
// that stay inside it, copies hard links, and leaves out links that lead
// out, devices and what is excluded, all in one pass over the archive.
func TestExtract(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	files := env.Machine.Backend().Files
	archive := stage(t, env, ".download/backup", gzipped(t, tarOf(t,
		entry{name: "home/acme/public_html/", typ: tar.TypeDir},
		entry{name: "home/acme/public_html/index.html", body: "<h1>Acme</h1>"},
		entry{name: "home/acme/public_html/css/site.css", body: "h1{}"},
		entry{name: "home/acme/public_html/error.log", body: "left out"},
		entry{name: "home/acme/public_html/home", typ: tar.TypeSymlink, link: "index.html"},
		entry{name: "home/acme/public_html/up", typ: tar.TypeSymlink, link: "../../../etc/shadow"},
		entry{name: "home/acme/public_html/abs", typ: tar.TypeSymlink, link: "/etc/shadow"},
		entry{name: "home/acme/public_html/copy.html", typ: tar.TypeLink, link: "home/acme/public_html/index.html"},
		entry{name: "home/acme/public_html/tty", typ: tar.TypeChar},
		entry{name: "home/acme/other.txt", body: "not asked for"},
		entry{name: "backup/mysql/shop.sql", body: "CREATE TABLE t (id int);"},
	)))
	a, err := remote.OpenArchive(ctx, env.Agent, migID, archive)
	if err != nil {
		t.Fatal(err)
	}
	list, more, err := a.List(ctx)
	if err != nil || more || len(list) != 11 {
		t.Fatalf("the listing = %d entries, %v, %v", len(list), more, err)
	}
	site := remote.StagingDir(migID) + "/acme/site/files"
	dump := remote.StagingDir(migID) + "/acme/database/dump"
	stats, err := a.Extract(ctx, []remote.ExtractMember{
		{Path: "home/acme/public_html", Dest: site, Directory: true, Exclude: []string{"*.log"}},
		{Path: "backup/mysql/shop.sql", Dest: dump},
		{Path: "backup/mysql/gone.sql", Dest: dump + "-gone"},
	}, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if s := stats[0]; !s.Found || s.Files != 3 || s.Links != 1 || s.Skipped != 3 {
		t.Errorf("the site: %+v", s)
	}
	if !stats[1].Found || stats[1].Files != 1 || stats[2].Found {
		t.Errorf("the dumps: %+v %+v", stats[1], stats[2])
	}
	for p, want := range map[string]string{site + "/index.html": "<h1>Acme</h1>", site + "/css/site.css": "h1{}", site + "/copy.html": "<h1>Acme</h1>", dump: "CREATE TABLE t (id int);"} {
		if got, err := files.ReadFile(ctx, p, 1<<20); err != nil || string(got) != want {
			t.Errorf("%s = %q %v", p, got, err)
		}
	}
	if info, err := files.Stat(ctx, site+"/home"); err != nil || info.Target != "index.html" {
		t.Errorf("the link inside = %+v %v", info, err)
	}
	for _, p := range []string{"up", "abs", "tty", "error.log"} {
		if _, err := files.Stat(ctx, site+"/"+p); err == nil {
			t.Errorf("%s was taken out", p)
		}
	}
	if _, err := files.Stat(ctx, site+"/../other.txt"); err == nil {
		t.Error("what wasn't asked for was taken out")
	}

	// Again, into a directory holding what an earlier copy left: it is
	// what the archive has, and nothing else.
	if err := files.WriteFile(ctx, site+"/stale.html", []byte("old"), 0o600, system.Owner{User: remote.User}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Extract(ctx, []remote.ExtractMember{{Path: "home/acme/public_html", Dest: site, Directory: true}}, 1<<20); err != nil {
		t.Fatal(err)
	}
	if _, err := files.Stat(ctx, site+"/stale.html"); err == nil {
		t.Error("a file the archive doesn't have stayed")
	}
}

// An entry whose name leaves where it goes stops the extraction, and an
// archive that expands past the room given stops it too.
func TestExtractRefuses(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	files := env.Machine.Backend().Files
	dest := remote.StagingDir(migID) + "/acme/site/files"
	var zipped bytes.Buffer
	zw := zip.NewWriter(&zipped)
	w, _ := zw.Create("www/../../../escape.txt")
	_, _ = w.Write([]byte("out"))
	_ = zw.Close()
	big := make([]byte, 256<<10)
	for name, c := range map[string]struct {
		data []byte
		max  int64
		want string
	}{
		"parent":    {gzipped(t, tarOf(t, entry{name: "www/index.html", body: "in"}, entry{name: "www/../../escape.txt", body: "out"})), 1 << 20, "escape.txt"},
		"absolute":  {tarOf(t, entry{name: "/etc/cron.d/evil", body: "* * * * * root sh"}), 1 << 20, "/etc/cron.d/evil"},
		"zip":       {zipped.Bytes(), 1 << 20, "escape.txt"},
		"expansion": {gzipped(t, tarOf(t, entry{name: "www/zeros", body: string(big)})), 64 << 10, "room"},
	} {
		archive := stage(t, env, ".download/"+name, c.data)
		a, err := remote.OpenArchive(ctx, env.Agent, migID, archive)
		if err != nil {
			t.Fatal(err)
		}
		_, err = a.Extract(ctx, []remote.ExtractMember{{Path: "www", Dest: dest, Directory: true}}, c.max)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, p := range []string{remote.StagingDir(migID) + "/escape.txt", remote.StagingRoot + "/escape.txt", "/srv/racksail/escape.txt", "/etc/cron.d/evil"} {
		if _, err := files.Stat(ctx, p); err == nil {
			t.Errorf("%s was written", p)
		}
	}
}

// Zip archives and tar archives compressed with zstd are read as gzip's
// are, a zip's links leading out left out the same way.
func TestArchiveFormats(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	files := env.Machine.Backend().Files
	var zipped bytes.Buffer
	zw := zip.NewWriter(&zipped)
	w, _ := zw.Create("site/index.html")
	_, _ = w.Write([]byte("zip"))
	h := &zip.FileHeader{Name: "site/out"}
	h.SetMode(fs.ModeSymlink | 0o777)
	w, _ = zw.CreateHeader(h)
	_, _ = w.Write([]byte("../../etc/shadow"))
	h = &zip.FileHeader{Name: "site/home"}
	h.SetMode(fs.ModeSymlink | 0o777)
	w, _ = zw.CreateHeader(h)
	_, _ = w.Write([]byte("index.html"))
	_ = zw.Close()
	for name, data := range map[string][]byte{
		"backup.zip":     zipped.Bytes(),
		"backup.tar.zst": zstded(t, tarOf(t, entry{name: "site/index.html", body: "zip"}, entry{name: "site/home", typ: tar.TypeSymlink, link: "index.html"})),
	} {
		a, err := remote.OpenArchive(ctx, env.Agent, migID, stage(t, env, ".download/"+name, data))
		if err != nil {
			t.Fatal(err)
		}
		dest := remote.StagingDir(migID) + "/" + strings.ReplaceAll(name, ".", "-")
		stats, err := a.Extract(ctx, []remote.ExtractMember{{Path: "site", Dest: dest, Directory: true}}, 1<<20)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got, err := files.ReadFile(ctx, dest+"/index.html", 1<<10); err != nil || string(got) != "zip" || stats[0].Links != 1 {
			t.Errorf("%s: %q %v %+v", name, got, err, stats[0])
		}
		if _, err := files.Stat(ctx, dest+"/out"); err == nil {
			t.Errorf("%s: a link leading out was taken out", name)
		}
	}
}

// An upload's pieces are kept as they come, in any order, and read as the
// one archive they make once every piece is there, an entry spanning two
// pieces included; the check says when they don't make the archive
// described.
func TestUploadPieces(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	big := make([]byte, remote.UploadChunkBytes)
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	archive := tarOf(t, entry{name: "manifest.json", body: `{"account":"acme"}`}, entry{name: "blob.bin", body: string(big)})
	stage(t, env, ".keep", nil)
	dir := remote.UploadDir(migID)
	opts := agent.CallOptions{Owner: migID}
	n := remote.PartsOf(int64(len(archive)))
	if n != 2 || remote.PartSize(int64(len(archive)), 1) != int64(len(archive)-remote.UploadChunkBytes) {
		t.Fatalf("%d bytes come in %d pieces", len(archive), n)
	}
	prog, err := remote.UploadPart.Call(ctx, env.Agent, remote.UploadPartInput{Dir: dir, Index: 1, Data: archive[remote.UploadChunkBytes:]}, opts)
	if err != nil || len(prog.Parts) != 1 || prog.Parts[0] != 1 {
		t.Fatalf("after the second piece: %+v %v", prog, err)
	}
	sum := sha256.Sum256(archive)
	check := remote.CheckUploadInput{Dir: dir, SizeBytes: int64(len(archive)), SHA256: hex.EncodeToString(sum[:])}
	if _, err := remote.CheckUpload.Call(ctx, env.Agent, check, opts); err == nil {
		t.Fatal("half an upload was found whole")
	}
	if _, err := remote.UploadPart.Call(ctx, env.Agent, remote.UploadPartInput{Dir: dir, Index: 0, Data: archive[:remote.UploadChunkBytes]}, opts); err != nil {
		t.Fatal(err)
	}
	prog, err = remote.UploadStatus.Call(ctx, env.Agent, remote.UploadStatusInput{Dir: dir}, opts)
	if err != nil || len(prog.Parts) != 2 || prog.Bytes != int64(len(archive)) {
		t.Fatalf("the upload = %+v %v", prog, err)
	}
	if out, err := remote.CheckUpload.Call(ctx, env.Agent, check, opts); err != nil || out.SHA256 != check.SHA256 {
		t.Fatalf("the whole upload: %+v %v", out, err)
	}
	wrong := check
	wrong.SHA256 = strings.Repeat("0", 64)
	if _, err := remote.CheckUpload.Call(ctx, env.Agent, wrong, opts); err == nil || !strings.Contains(err.Error(), "isn't the one described") {
		t.Errorf("an upload of another archive: %v", err)
	}
	a, err := remote.OpenArchive(ctx, env.Agent, migID, dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.ReadFiles(ctx, 0, "manifest.json")
	if err != nil || string(got["manifest.json"]) != `{"account":"acme"}` {
		t.Fatalf("the manifest = %q %v", got, err)
	}
	dest := remote.StagingDir(migID) + "/acme/blob"
	stats, err := a.Extract(ctx, []remote.ExtractMember{{Path: "blob.bin", Dest: dest}}, 1<<30)
	if err != nil || stats[0].Bytes != int64(len(big)) {
		t.Fatalf("the blob: %+v %v", stats, err)
	}
	if data, err := env.Machine.Backend().Files.ReadFile(ctx, dest, 1<<30); err != nil || !bytes.Equal(data, big) {
		t.Errorf("the blob spanning both pieces came out as %d bytes, %v", len(data), err)
	}
	// Pieces go only into a migration's upload directory.
	if _, err := remote.UploadPart.Call(ctx, env.Agent, remote.UploadPartInput{Dir: remote.StagingDir(migID) + "/acme", Index: 0, Data: []byte("x")}, opts); err == nil {
		t.Error("a piece went outside the upload directory")
	}
}

// A mounted directory is copied without following a link out of it, a
// copy again brings only what changed and drops what is gone, and only
// directories below /mnt and /media are read.
func TestCopyMounted(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	files := env.Machine.Backend().Files
	root := "/mnt/olddisk"
	write := func(p, body string) {
		t.Helper()
		for _, dir := range parents(path.Dir(root + "/" + p)) {
			if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
				t.Fatal(err)
			}
		}
		if err := files.WriteFile(ctx, root+"/"+p, []byte(body), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	write("www/site/index.html", "<h1>Old</h1>")
	write("www/site/cache/page", "cached")
	write("www/site/old.html", "gone soon")
	write("etc/shadow", "root:x")
	if err := files.Symlink(ctx, "../../etc/shadow", root+"/www/site/shadow"); err != nil {
		t.Fatal(err)
	}
	if err := files.Symlink(ctx, "index.html", root+"/www/site/home"); err != nil {
		t.Fatal(err)
	}
	stage(t, env, ".keep", nil)
	dest := remote.StagingDir(migID) + "/old/site/files"
	in := remote.CopyMountedInput{Root: root, Path: "www/site", Dest: dest, Directory: true, Exclude: []string{"cache"}, MaxBytes: 1 << 20}
	stats, err := remote.CopyMountedPath(ctx, env.Agent, migID, in)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Files != 2 || stats.Copied != 2 || stats.Links != 1 || stats.Skipped != 1 {
		t.Errorf("the first copy: %+v", stats)
	}
	for _, p := range []string{"shadow", "cache/page"} {
		if _, err := files.Stat(ctx, dest+"/"+p); err == nil {
			t.Errorf("%s was copied", p)
		}
	}
	if stats, err = remote.CopyMountedPath(ctx, env.Agent, migID, in); err != nil || stats.Copied != 0 {
		t.Errorf("a copy again of what didn't change: %+v %v", stats, err)
	}
	if err := files.Remove(ctx, root+"/www/site/old.html"); err != nil {
		t.Fatal(err)
	}
	write("www/site/index.html", "<h1>New and longer</h1>")
	if stats, err = remote.CopyMountedPath(ctx, env.Agent, migID, in); err != nil || stats.Copied != 1 {
		t.Errorf("a copy again of one change: %+v %v", stats, err)
	}
	if got, _ := files.ReadFile(ctx, dest+"/index.html", 1<<10); string(got) != "<h1>New and longer</h1>" {
		t.Errorf("index.html = %q", got)
	}
	if _, err := files.Stat(ctx, dest+"/old.html"); err == nil {
		t.Error("what the disk no longer has stayed")
	}
	for _, bad := range []string{"/etc", "/mnt", "mnt/olddisk", "/mnt/olddisk/../../etc", "/media"} {
		if remote.CheckMounted(bad) == nil {
			t.Errorf("%s may be read as a mounted source", bad)
		}
	}
	write("www/site/new.html", "more than four bytes")
	in.MaxBytes = 4
	if _, err := remote.CopyMountedPath(ctx, env.Agent, migID, in); err == nil {
		t.Error("a copy past the room given went on")
	}
}

// A fetch sends its header from a file, carries on where a cut-off fetch
// stopped, starts again when the server can't carry on, checks the
// SHA-256 and the room given, compares a pinned certificate before
// anything is sent, and doesn't fetch again a file it fetched whole.
func TestFetch(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	files := env.Machine.Backend().Files
	src := remotetest.Serve(t, "192.0.2.160", fixtures.Generic(), nil)
	data := make([]byte, 96<<10)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	stage(t, env, ".keep", nil)
	url := "https://backups.example.net/acme.tar.gz"
	d := &remote.SimDownload{Data: data, Header: "X-Api-Key", Value: "k3y", CutAt: len(data) / 3}
	t.Cleanup(remote.SimulateDownload(url, d))
	dest := remote.StagingDir(migID) + "/.download/acme"
	in := remote.FetchInput{URL: url, Addr: netip.MustParseAddr("198.51.100.30"), Header: "X-Api-Key", Value: "k3y", SHA256: hex.EncodeToString(sum[:]), Dest: dest, MaxBytes: 1 << 20}
	opts := agent.CallOptions{Owner: migID}

	if _, err := remote.Fetch.Call(ctx, env.Agent, in, opts); err == nil || !strings.Contains(err.Error(), "curl 18") {
		t.Fatalf("a fetch cut off: %v", err)
	}
	out, err := remote.Fetch.Call(ctx, env.Agent, in, opts)
	if err != nil || !out.Fetched || out.SizeBytes != int64(len(data)) || d.Fetches() != 2 {
		t.Fatalf("the fetch carrying on: %+v %v after %d fetches", out, err, d.Fetches())
	}
	if got, err := files.ReadFile(ctx, dest, 1<<20); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("the file fetched has %d bytes, %v", len(got), err)
	}
	if out, err = remote.Fetch.Call(ctx, env.Agent, in, opts); err != nil || out.Fetched || d.Fetches() != 2 {
		t.Errorf("a file fetched whole was fetched again: %+v %v", out, err)
	}

	// A server that can't carry on has the fetch start again.
	norange := &remote.SimDownload{Data: data, NoRanges: true, CutAt: len(data) / 2}
	t.Cleanup(remote.SimulateDownload(url+"?again", norange))
	again := remote.FetchInput{URL: url + "?again", Addr: in.Addr, Dest: dest + "-again", MaxBytes: 1 << 20}
	_, _ = remote.Fetch.Call(ctx, env.Agent, again, opts)
	if out, err := remote.Fetch.Call(ctx, env.Agent, again, opts); err != nil || out.SizeBytes != int64(len(data)) || norange.Fetches() != 3 {
		t.Errorf("starting again: %+v %v after %d fetches", out, err, norange.Fetches())
	}

	for name, c := range map[string]struct {
		change func(*remote.FetchInput)
		want   string
	}{
		"wrong key":    {func(in *remote.FetchInput) { in.Value = "wrong" }, "401"},
		"another file": {func(in *remote.FetchInput) { in.SHA256 = strings.Repeat("a", 64) }, "isn't the file the source described"},
		"too large":    {func(in *remote.FetchInput) { in.MaxBytes = 1 << 10 }, "larger than"},
		"pinned elsewhere": {func(in *remote.FetchInput) {
			in.Addr, in.CertSHA256 = src.Addr, strings.Repeat("b", 64)
		}, "certificate"},
	} {
		bad := in
		bad.Dest = dest + "-" + strings.ReplaceAll(name, " ", "-")
		c.change(&bad)
		if _, err := remote.Fetch.Call(ctx, env.Agent, bad, opts); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := files.Stat(ctx, bad.Dest); err == nil {
			t.Errorf("%s left the file", name)
		}
	}

	// A self-signed certificate is taken only pinned, at the address
	// the panel checked.
	pinned := &remote.SimDownload{Data: data, SelfSigned: true}
	t.Cleanup(remote.SimulateDownload(url+"?pinned", pinned))
	block, _ := pem.Decode(src.Sim.Certificate)
	certSum := sha256.Sum256(block.Bytes)
	p := remote.FetchInput{URL: url + "?pinned", Addr: src.Addr, Dest: dest + "-pinned", MaxBytes: 1 << 20}
	if _, err := remote.Fetch.Call(ctx, env.Agent, p, opts); err == nil || !strings.Contains(err.Error(), "self-signed") {
		t.Errorf("a self-signed certificate unpinned: %v", err)
	}
	p.CertSHA256 = hex.EncodeToString(certSum[:])
	if out, err := remote.Fetch.Call(ctx, env.Agent, p, opts); err != nil || out.SizeBytes != int64(len(data)) {
		t.Errorf("a pinned certificate: %+v %v", out, err)
	}
	if entries, _ := files.ReadDir(ctx, "/run/racksail/migration"); len(entries) != 0 {
		t.Errorf("the calls left %+v", entries)
	}
}
