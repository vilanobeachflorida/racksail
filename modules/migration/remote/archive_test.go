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
	"net/http/httptest"
	"net/netip"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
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
	mod              time.Time
}

func tarOf(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0o644, Typeflag: e.typ, Linkname: e.link, Size: int64(len(e.body)), ModTime: e.mod}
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
	// what the archive has, and nothing else. The room a copy is given
	// on a disk of many TiB holds an extraction to the most one writes.
	if err := files.WriteFile(ctx, site+"/stale.html", []byte("old"), 0o600, system.Owner{User: remote.User}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Extract(ctx, []remote.ExtractMember{{Path: "home/acme/public_html", Dest: site, Directory: true}}, 12<<40); err != nil {
		t.Fatal(err)
	}
	if _, err := files.Stat(ctx, site+"/stale.html"); err == nil {
		t.Error("a file the archive doesn't have stayed")
	}
}

// What a member leaves out is matched as rsync matches its excludes, and
// a directory left out takes everything in it along; what is taken out
// keeps the modification times its entries had, directories' included.
func TestExtractExcludes(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	files := env.Machine.Backend().Files
	old := time.Date(2021, 3, 4, 5, 6, 7, 0, time.UTC)
	older := time.Date(2019, 1, 2, 3, 4, 5, 0, time.UTC)
	archive := stage(t, env, ".download/excludes", gzipped(t, tarOf(t,
		entry{name: "www/", typ: tar.TypeDir, mod: older},
		entry{name: "www/index.html", body: "<h1>Hi</h1>", mod: old},
		entry{name: "www/cache/", typ: tar.TypeDir, mod: old},
		entry{name: "www/cache/page.html", body: "cached", mod: old},
		entry{name: "www/cache/deep/x.html", body: "cached deeper", mod: old},
		entry{name: "www/blog/cache/y.html", body: "a blog's cache", mod: old},
		entry{name: "www/logs/a.txt", body: "a log", mod: old},
		entry{name: "www/notes/logs", body: "a file called logs", mod: old},
		entry{name: "www/shop/tmp/z.txt", body: "the shop's tmp", mod: old},
		entry{name: "www/tmp/w.txt", body: "the top's tmp", mod: old},
	)))
	a, err := remote.OpenArchive(ctx, env.Agent, migID, archive)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		exclude []string
		gone    []string
		kept    []string
	}{
		{[]string{"cache"}, []string{"cache/page.html", "cache/deep/x.html", "blog/cache/y.html"}, []string{"index.html", "logs/a.txt"}},
		{[]string{"/cache"}, []string{"cache/page.html", "cache/deep/x.html"}, []string{"blog/cache/y.html"}},
		{[]string{"logs/"}, []string{"logs/a.txt"}, []string{"notes/logs"}},
		{[]string{"shop/tmp"}, []string{"shop/tmp/z.txt"}, []string{"tmp/w.txt"}},
		{[]string{"/*/y.html", "deep"}, []string{"cache/deep/x.html"}, []string{"blog/cache/y.html", "cache/page.html"}},
	} {
		dest := remote.StagingDir(migID) + "/excludes/" + strings.NewReplacer("/", "_", "*", "_").Replace(strings.Join(c.exclude, "+"))
		if _, err := a.Extract(ctx, []remote.ExtractMember{{Path: "www", Dest: dest, Directory: true, Exclude: c.exclude}}, 1<<20); err != nil {
			t.Fatalf("%v: %v", c.exclude, err)
		}
		for _, p := range c.gone {
			if _, err := files.Stat(ctx, dest+"/"+p); err == nil {
				t.Errorf("%v took out %s", c.exclude, p)
			}
		}
		for _, p := range c.kept {
			if _, err := files.Stat(ctx, dest+"/"+p); err != nil {
				t.Errorf("%v left out %s: %v", c.exclude, p, err)
			}
		}
	}
	dest := remote.StagingDir(migID) + "/excludes/logs_"
	for p, want := range map[string]time.Time{"index.html": old, "cache": old, "cache/page.html": old, "": older} {
		if info, err := files.Stat(ctx, path.Join(dest, p)); err != nil || !info.ModTime.Equal(want) {
			t.Errorf("%s was last modified %v, not %v: %v", path.Join(dest, p), info.ModTime, want, err)
		}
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

// A file kept compressed with gzip or zstd, as panels keep their dumps,
// comes out as what it holds when asked, and any other file as it is; what
// it decompresses to counts against the room, and a zstd stream that asks
// for a window past what the zstd tool decodes is refused rather than
// allocated.
func TestExtractDecompresses(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	files := env.Machine.Backend().Files
	sql := "CREATE TABLE orders (id int);\n"
	// A frame of one raw block whose header asks for a window of 512 MiB:
	// the descriptor's exponent is 19, for 2^(10+19) bytes.
	wide := bytes.NewBuffer([]byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 19 << 3})
	head := 1 | len(sql)<<3
	wide.Write([]byte{byte(head), byte(head >> 8), byte(head >> 16)})
	wide.WriteString(sql)
	archive := stage(t, env, ".download/backup.tar", tarOf(t,
		entry{name: "db/a/a.mysql.sql.gz", body: string(gzipped(t, []byte(sql)))},
		entry{name: "db/b/b.mysql.sql.zst", body: string(zstded(t, []byte(sql)))},
		entry{name: "db/c/c.mysql.sql", body: sql},
		entry{name: "db/d/d.mysql.sql.zst", body: string(zstded(t, make([]byte, 256<<10)))},
		entry{name: "db/e/e.mysql.sql.zst", body: wide.String()},
		entry{name: "web/a/domain_data.tar.gz", body: string(gzipped(t, tarOf(t, entry{name: "public_html/index.html", body: "<h1>A</h1>"})))},
	))
	a, err := remote.OpenArchive(ctx, env.Agent, migID, archive)
	if err != nil {
		t.Fatal(err)
	}
	dir := remote.StagingDir(migID) + "/acme"
	stats, err := a.Extract(ctx, []remote.ExtractMember{
		{Path: "db/a/a.mysql.sql.gz", Dest: dir + "/a.sql", Decompress: true},
		{Path: "db/b/b.mysql.sql.zst", Dest: dir + "/b.sql", Decompress: true},
		{Path: "db/c/c.mysql.sql", Dest: dir + "/c.sql", Decompress: true},
		// An archive kept for others to take data out of stays as it is.
		{Path: "web/a/domain_data.tar.gz", Dest: remote.StagingDir(migID) + "/.nested/web-a"},
	}, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"a", "b", "c"} {
		if got, err := files.ReadFile(ctx, dir+"/"+name+".sql", 1<<20); err != nil || string(got) != sql || stats[i].Bytes != int64(len(sql)) {
			t.Errorf("%s = %q %v %+v", name, got, err, stats[i])
		}
	}
	nested, err := remote.OpenArchive(ctx, env.Agent, migID, remote.StagingDir(migID)+"/.nested/web-a")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := nested.ReadFiles(ctx, 0, "public_html/index.html"); err != nil || string(got["public_html/index.html"]) != "<h1>A</h1>" {
		t.Errorf("the archive kept out of the backup holds %q, %v", got, err)
	}
	if _, err := a.Extract(ctx, []remote.ExtractMember{{Path: "db/d/d.mysql.sql.zst", Dest: dir + "/d.sql", Decompress: true}}, 64<<10); err == nil || !strings.Contains(err.Error(), "room") {
		t.Errorf("a dump that decompresses past the room: %v", err)
	}
	if _, err := a.Extract(ctx, []remote.ExtractMember{{Path: "db/e/e.mysql.sql.zst", Dest: dir + "/e.sql", Decompress: true}}, 1<<20); err == nil || !strings.Contains(err.Error(), "window") {
		t.Errorf("a zstd stream with a window of 512 MiB: %v", err)
	}
	if _, err := a.Extract(ctx, []remote.ExtractMember{{Path: "db", Dest: dir + "/db", Directory: true, Decompress: true}}, 1<<20); err == nil {
		t.Error("a directory was decompressed")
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

// A tar an archive keeps as one of its files, compressed or not, is
// listed, read and taken out of in its place, without being taken out
// itself; one that isn't there, or isn't a tar, says so.
func TestArchiveWithin(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	files := env.Machine.Backend().Files
	home := tarOf(t,
		entry{name: "etc/example.com/shadow", body: "jo:$6$salt$hash:::::::\n"},
		entry{name: "public_html/", typ: tar.TypeDir},
		entry{name: "public_html/index.php", body: "<?php echo 1;"},
		entry{name: "public_html/big.log", body: strings.Repeat("x", 5000)},
	)
	for name, inner := range map[string][]byte{"homedir.tar": home, "homedir.tar.gz": gzipped(t, home), "homedir.tar.zst": zstded(t, home)} {
		a, err := remote.OpenArchive(ctx, env.Agent, migID, stage(t, env, ".download/"+name+".tar.gz", gzipped(t, tarOf(t,
			entry{name: "cpmove-acme/cp/acme", body: "USER=acme\n"},
			entry{name: "cpmove-acme/" + name, body: string(inner)},
			entry{name: "cpmove-acme/version", body: "pkgacct version: 10\n"},
		))))
		if err != nil {
			t.Fatal(err)
		}
		in, err := a.Within("cpmove-acme/" + name)
		if err != nil {
			t.Fatal(err)
		}
		list, _, err := in.List(ctx)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var names []string
		for _, e := range list {
			names = append(names, e.Name)
		}
		if want := []string{"etc/example.com/shadow", "public_html", "public_html/index.php", "public_html/big.log"}; !slices.Equal(names, want) {
			t.Errorf("%s: listed %q", name, names)
		}
		got, err := in.ReadFiles(ctx, 0, "etc/example.com/shadow", "public_html/missing")
		if err != nil || string(got["etc/example.com/shadow"]) != "jo:$6$salt$hash:::::::\n" || len(got) != 1 {
			t.Errorf("%s: read %q %v", name, got, err)
		}
		if _, err := in.ReadFiles(ctx, 1024, "public_html/big.log"); err == nil {
			t.Errorf("%s: a file past the most read was read", name)
		}
		heads, err := in.ReadHeads(ctx, 1024, "public_html/big.log", "etc/example.com/shadow")
		if err != nil || len(heads["public_html/big.log"]) != 1024 || string(heads["etc/example.com/shadow"]) != "jo:$6$salt$hash:::::::\n" {
			t.Errorf("%s: heads %d %v", name, len(heads["public_html/big.log"]), err)
		}
		dest := remote.StagingDir(migID) + "/site-" + strings.ReplaceAll(name, ".", "-")
		stats, err := in.Extract(ctx, []remote.ExtractMember{{Path: "public_html", Dest: dest, Directory: true, Exclude: []string{"*.log"}}}, 1<<20)
		if err != nil || !stats[0].Found || stats[0].Files != 1 {
			t.Fatalf("%s: %+v %v", name, stats, err)
		}
		if data, err := files.ReadFile(ctx, dest+"/index.php", 1<<10); err != nil || string(data) != "<?php echo 1;" {
			t.Errorf("%s: took out %q %v", name, data, err)
		}
		if _, err := in.Within("public_html"); err == nil {
			t.Errorf("%s: a tar was read within one read within another", name)
		}
		if _, _, err := a.List(ctx); err != nil {
			t.Errorf("%s: the archive itself: %v", name, err)
		}
	}
	a, err := remote.OpenArchive(ctx, env.Agent, migID, stage(t, env, ".download/plain.tar", tarOf(t,
		entry{name: "cpmove-acme/version", body: "pkgacct version: 10\n"},
		entry{name: "cpmove-acme/homedir", typ: tar.TypeDir},
	)))
	if err != nil {
		t.Fatal(err)
	}
	for member, want := range map[string]string{
		"cpmove-acme/homedir.tar": "has no cpmove-acme/homedir.tar",
		"cpmove-acme/version":     "isn't a tar",
		"cpmove-acme/homedir":     "isn't a file",
	} {
		in, err := a.Within(member)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := in.List(ctx); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", member, err, want)
		}
	}
	for _, bad := range []string{"../etc", "/etc/shadow", "a/", "./a"} {
		if _, err := a.Within(bad); err == nil {
			t.Errorf("%q was taken as a file in the archive", bad)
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
	if _, err := remote.CheckUpload.Call(ctx, env.Agent, wrong, opts); !remote.ErrUploadMismatch.Is(err) || !strings.Contains(err.Error(), "isn't the one described") {
		t.Errorf("an upload of another archive: %v", err)
	}
	// The agent's answer keeps its code when the agent is reached over
	// HTTP, so the screens say what is wrong rather than that the agent
	// failed.
	ts := httptest.NewServer(agent.NewServer(env.Machine.Backend(), "test", nil).Handler())
	defer ts.Close()
	if _, err := remote.CheckUpload.Call(ctx, agent.NewHTTPClient(ts.URL, ts.Client()), wrong, opts); !remote.ErrUploadMismatch.Is(err) || i18n.CodeOf(err) != remote.ErrUploadMismatch.Code {
		t.Errorf("an upload of another archive, over HTTP: %v (%s)", err, i18n.CodeOf(err))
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
	// What is copied keeps the times it has on the disk, as rsync -a
	// keeps them, the directory copied into included.
	then := time.Date(2022, 6, 7, 8, 9, 10, 0, time.UTC)
	before := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	for p, at := range map[string]time.Time{"www/site/index.html": then, "www/site/old.html": then, "www/site": before} {
		if err := env.Machine.SetModTime(root+"/"+p, at); err != nil {
			t.Fatal(err)
		}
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
	for p, want := range map[string]time.Time{dest + "/index.html": then, dest: before} {
		if info, err := files.Stat(ctx, p); err != nil || !info.ModTime.Equal(want) {
			t.Errorf("%s was last modified %v, not %v: %v", p, info.ModTime, want, err)
		}
	}
	for _, p := range []string{"shadow", "cache/page"} {
		if _, err := files.Stat(ctx, dest+"/"+p); err == nil {
			t.Errorf("%s was copied", p)
		}
	}
	if stats, err = remote.CopyMountedPath(ctx, env.Agent, migID, in); err != nil || stats.Copied != 0 {
		t.Errorf("a copy again of what didn't change: %+v %v", stats, err)
	}
	// A file changed to the same size is told by its time, as rsync's
	// quick check tells it.
	write("www/site/old.html", "gone LATE")
	if err := env.Machine.SetModTime(root+"/www/site/old.html", then.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if stats, err = remote.CopyMountedPath(ctx, env.Agent, migID, in); err != nil || stats.Copied != 1 {
		t.Errorf("a copy again of a change of the same size: %+v %v", stats, err)
	}
	if got, _ := files.ReadFile(ctx, dest+"/old.html", 1<<10); string(got) != "gone LATE" {
		t.Errorf("old.html = %q", got)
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
	norange := &remote.SimDownload{Data: data, NoRanges: true, CutAt: len(data) / 2, ETag: `"n1"`}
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

	// A file fetched whole without a SHA-256 is asked for again on the
	// validators the server sent: unchanged, it stays; changed, the new
	// one replaces it, and a fetch of that cut off carries on.
	served := &remote.SimDownload{Data: data, ETag: `"v1"`, LastModified: "Mon, 02 Nov 2026 10:00:00 GMT"}
	t.Cleanup(remote.SimulateDownload(url+"?served", served))
	fresh := remote.FetchInput{URL: url + "?served", Addr: in.Addr, Dest: dest + "-served", MaxBytes: 1 << 20}
	if out, err := remote.Fetch.Call(ctx, env.Agent, fresh, opts); err != nil || !out.Fetched || out.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("the first fetch: %+v %v", out, err)
	}
	if out, err := remote.Fetch.Call(ctx, env.Agent, fresh, opts); err != nil || out.Fetched || out.SHA256 != hex.EncodeToString(sum[:]) || served.Fetches() != 1 || served.Unchanged() != 1 {
		t.Fatalf("a file unchanged: %+v %v after %d fetches, %d unchanged", out, err, served.Fetches(), served.Unchanged())
	}
	newer := append(slices.Clone(data), "and more"...)
	newerSum := sha256.Sum256(newer)
	served.Replace(newer, `"v2"`, "")
	served.CutAt = len(newer) / 2
	if _, err := remote.Fetch.Call(ctx, env.Agent, fresh, opts); err == nil || !strings.Contains(err.Error(), "curl 18") {
		t.Fatalf("the newer file's fetch cut off: %v", err)
	}
	served.CutAt = 0
	if out, err := remote.Fetch.Call(ctx, env.Agent, fresh, opts); err != nil || !out.Fetched || out.SHA256 != hex.EncodeToString(newerSum[:]) || served.Fetches() != 3 {
		t.Fatalf("the newer file: %+v %v after %d fetches", out, err, served.Fetches())
	}
	if got, err := files.ReadFile(ctx, fresh.Dest, 1<<20); err != nil || !bytes.Equal(got, newer) {
		t.Fatalf("the newer file fetched has %d bytes, %v", len(got), err)
	}
	if out, err := remote.Fetch.Call(ctx, env.Agent, fresh, opts); err != nil || out.Fetched || served.Unchanged() != 2 {
		t.Errorf("the newer file unchanged: %+v %v", out, err)
	}
	// One sent without validators is fetched again whole each time.
	bare := &remote.SimDownload{Data: data}
	t.Cleanup(remote.SimulateDownload(url+"?bare", bare))
	plain := remote.FetchInput{URL: url + "?bare", Addr: in.Addr, Dest: dest + "-bare", MaxBytes: 1 << 20}
	for range 2 {
		if out, err := remote.Fetch.Call(ctx, env.Agent, plain, opts); err != nil || !out.Fetched {
			t.Fatalf("a file without validators: %+v %v", out, err)
		}
	}
	if bare.Fetches() != 2 || bare.Unchanged() != 0 {
		t.Errorf("a file without validators was fetched %d times, %d unchanged", bare.Fetches(), bare.Unchanged())
	}
	// A fetch cut off once the file was all there finds it whole, the
	// server refusing a range from its end, and keeps the validators it
	// began with.
	whole := &remote.SimDownload{Data: data, ETag: `"w1"`, CutAt: len(data)}
	t.Cleanup(remote.SimulateDownload(url+"?whole", whole))
	w := remote.FetchInput{URL: url + "?whole", Addr: in.Addr, Dest: dest + "-whole", MaxBytes: 1 << 20}
	if _, err := remote.Fetch.Call(ctx, env.Agent, w, opts); err == nil || !strings.Contains(err.Error(), "curl 18") {
		t.Fatalf("a fetch cut off at the end: %v", err)
	}
	if out, err := remote.Fetch.Call(ctx, env.Agent, w, opts); err != nil || !out.Fetched || out.SHA256 != hex.EncodeToString(sum[:]) || whole.Fetches() != 1 {
		t.Errorf("a file whole before its fetch ended: %+v %v after %d fetches", out, err, whole.Fetches())
	}
	if out, err := remote.Fetch.Call(ctx, env.Agent, w, opts); err != nil || out.Fetched || whole.Unchanged() != 1 {
		t.Errorf("a file found whole, asked for again: %+v %v", out, err)
	}

	// A file the URL serves changed between a fetch cut off and the next,
	// whose SHA-256 the source didn't give, is fetched again whole rather
	// than spliced onto the start of the one before: the server sends it
	// whole for an If-Range that names the file before; one that carries
	// on whatever If-Range says gives it away by its validators, or by
	// the length it names refusing a range; and a file cut off with no
	// validator to ask with, such as a weak ETag alone, isn't carried on.
	other := make([]byte, len(data))
	if _, err := rand.Read(other); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		d     *remote.SimDownload
		next  []byte
		etag  string
		sends int
	}{
		"if-range":         {&remote.SimDownload{Data: data, ETag: `"c1"`}, other, `"c2"`, 3},
		"ignored if-range": {&remote.SimDownload{Data: data, ETag: `"c1"`, IgnoresIfRange: true}, other, `"c2"`, 3},
		"another length":   {&remote.SimDownload{Data: data, LastModified: "Mon, 02 Nov 2026 10:00:00 GMT", IgnoresIfRange: true}, other[:len(data)/4], "", 2},
		"no validator":     {&remote.SimDownload{Data: data, ETag: `W/"c1"`}, other, `W/"c2"`, 2},
	} {
		at := url + "?" + strings.ReplaceAll(name, " ", "-")
		t.Cleanup(remote.SimulateDownload(at, c.d))
		c.d.CutAt = len(data) / 2
		changed := remote.FetchInput{URL: at, Addr: in.Addr, Dest: dest + "-" + strings.ReplaceAll(name, " ", "-"), MaxBytes: 1 << 20}
		if _, err := remote.Fetch.Call(ctx, env.Agent, changed, opts); err == nil || !strings.Contains(err.Error(), "curl 18") {
			t.Fatalf("%s: the fetch cut off: %v", name, err)
		}
		c.d.Replace(c.next, c.etag, "")
		c.d.CutAt = 0
		want := sha256.Sum256(c.next)
		if out, err := remote.Fetch.Call(ctx, env.Agent, changed, opts); err != nil || !out.Fetched || out.SHA256 != hex.EncodeToString(want[:]) || c.d.Fetches() != c.sends {
			t.Errorf("%s: the file changed: %+v %v after %d fetches", name, out, err, c.d.Fetches())
		}
		if got, err := files.ReadFile(ctx, changed.Dest, 1<<20); err != nil || !bytes.Equal(got, c.next) {
			t.Errorf("%s: the file fetched has %d bytes, %v", name, len(got), err)
		}
		if _, err := files.Stat(ctx, changed.Dest+".resume"); err == nil {
			t.Errorf("%s: the mark of the fetch cut off stayed", name)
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
