package remote

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"path"
	"strings"
	"testing"
	"unicode"

	"github.com/klauspost/compress/zstd"
)

// Archives come from outside, uploaded by a person or served by a source,
// so walking one never panics, whatever it holds, and every name it gives
// is clean and stays below where it is taken out. The names of an upload's
// pieces and the patterns of what a copy leaves out are read the same way.

// bytesSource reads an archive held in memory, as a staged file is read.
type bytesSource struct{ *bytes.Reader }

func (bytesSource) Close() error { return nil }

func fuzzTar(f *testing.F, entries map[string]string) []byte {
	f.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range entries {
		h := &tar.Header{Name: name, Mode: 0o644, Typeflag: tar.TypeReg, Size: int64(len(body))}
		if strings.HasSuffix(name, "/") {
			h.Typeflag, h.Size = tar.TypeDir, 0
		}
		if err := tw.WriteHeader(h); err != nil {
			f.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil && h.Size > 0 {
			f.Fatal(err)
		}
	}
	if err := tw.WriteHeader(&tar.Header{Name: "www/home", Typeflag: tar.TypeSymlink, Linkname: "../index.html"}); err != nil {
		f.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "www/copy", Typeflag: tar.TypeLink, Linkname: "www/index.html"}); err != nil {
		f.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		f.Fatal(err)
	}
	return buf.Bytes()
}

func FuzzWalkArchive(f *testing.F) {
	plain := fuzzTar(f, map[string]string{"www/": "", "www/index.html": "<h1>Hi</h1>", "./db/../db/shop.sql": "CREATE TABLE t (id int);"})
	f.Add(plain)
	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	_, _ = gw.Write(plain)
	_ = gw.Close()
	f.Add(gz.Bytes())
	zw, err := zstd.NewWriter(nil)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(zw.EncodeAll(plain, nil))
	_ = zw.Close()
	var zipped bytes.Buffer
	z := zip.NewWriter(&zipped)
	w, _ := z.Create("site/index.html")
	_, _ = w.Write([]byte("zip"))
	h := &zip.FileHeader{Name: "site/link"}
	h.SetMode(0o777 | 1<<27)
	w, _ = z.CreateHeader(h)
	_, _ = w.Write([]byte("index.html"))
	_, _ = z.Create("site/dir/")
	_ = z.Close()
	f.Add(zipped.Bytes())
	f.Add(fuzzTar(f, map[string]string{"../escape": "out"}))
	f.Add([]byte("PK\x05\x06" + strings.Repeat("\x00", 18)))
	f.Add([]byte{0x1f, 0x8b})
	f.Add([]byte{0x28, 0xb5, 0x2f, 0xfd})
	f.Add([]byte("not an archive"))
	f.Fuzz(func(t *testing.T, data []byte) {
		entries, read := 0, int64(0)
		_ = walkSource(context.Background(), bytesSource{bytes.NewReader(data)}, func(e archiveItem) error {
			if !cleanName(e.entry.Name) {
				t.Fatalf("the walk gave the entry %q", e.entry.Name)
			}
			if e.hardLink != "" && !cleanName(e.hardLink) {
				t.Fatalf("the walk gave a hard link to %q", e.hardLink)
			}
			switch e.entry.Type {
			case EntryFile, EntryDir, EntryLink, EntryOther:
			default:
				t.Fatalf("the walk gave %q the type %q", e.entry.Name, e.entry.Type)
			}
			// What an entry holds is read as extraction reads it, a bounded
			// amount, however large the archive says it is.
			n, _ := io.Copy(io.Discard, io.LimitReader(e.open(), 1<<20))
			entries, read = entries+1, read+n
			if entries > 10_000 || read > 64<<20 {
				return errStop
			}
			return nil
		})
	})
}

// A tar read within an archive is read as one on its own is, whatever the
// file of the archive holds.
func FuzzWalkWithin(f *testing.F) {
	plain := fuzzTar(f, map[string]string{"mail/": "", "etc/example.com/shadow": "jo:$6$s$h:::::::", "./a/../b": "b"})
	f.Add(plain)
	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	_, _ = gw.Write(plain)
	_ = gw.Close()
	f.Add(gz.Bytes())
	f.Add(fuzzTar(f, map[string]string{"../escape": "out"}))
	f.Add([]byte{0x28, 0xb5, 0x2f, 0xfd})
	f.Add([]byte("PK\x03\x04 not a tar"))
	f.Fuzz(func(t *testing.T, inner []byte) {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		_ = tw.WriteHeader(&tar.Header{Name: "cpmove-acme/homedir.tar", Mode: 0o600, Typeflag: tar.TypeReg, Size: int64(len(inner))})
		_, _ = tw.Write(inner)
		_ = tw.Close()
		entries := 0
		_ = walkWithin(context.Background(), bytesSource{bytes.NewReader(buf.Bytes())}, "cpmove-acme/homedir.tar", func(e archiveItem) error {
			if !cleanName(e.entry.Name) {
				t.Fatalf("the walk gave the entry %q", e.entry.Name)
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(e.open(), 1<<20))
			if entries++; entries > 10_000 {
				return errStop
			}
			return nil
		})
	})
}

// cleanName reports whether an entry's name is relative, clean, and below
// where it is taken out.
func cleanName(n string) bool {
	return n != "" && !path.IsAbs(n) && path.Clean(n) == n && n != ".." && !strings.HasPrefix(n, "../") &&
		!strings.ContainsFunc(n, unicode.IsControl) && !strings.Contains(n, "\\")
}

func FuzzCleanEntry(f *testing.F) {
	for _, s := range []string{"www/index.html", "./www/", "././a", "../a", "a/../../b", "/etc/shadow", "a\\b", "a/./b//c/", ".", "", "a\x00b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		c, err := cleanEntry(name)
		if err != nil || c == "" {
			return
		}
		if !cleanName(c) {
			t.Fatalf("%q was cleaned to %q", name, c)
		}
		if again, err := cleanEntry(c); err != nil || again != c {
			t.Fatalf("%q cleaned again is %q, %v", c, again, err)
		}
	})
}

func FuzzPartIndex(f *testing.F) {
	for _, s := range []string{"000000.part", "000017.part", "17.part", "-00002.part", "+00001.part", "000001.part.tmp", "1000000.part", ".part"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		i := PartIndex(name)
		if i < -1 || (i >= 0 && PartName(i) != name) {
			t.Fatalf("%q is piece %d", name, i)
		}
	})
}

func FuzzExcluded(f *testing.F) {
	f.Add("cache", "www/cache/page.html", false)
	f.Add("/cache/", "cache", true)
	f.Add("sub/*.log", "a/sub/x.log", false)
	f.Add("[", "x", false)
	f.Fuzz(func(t *testing.T, pattern, rel string, dir bool) {
		patterns := []string{pattern}
		if checkExcludes(patterns) != nil {
			return
		}
		// A path matched is left out, and so is everything below it.
		if excludedPath(patterns, rel, dir) && !excludedBelow(patterns, rel, dir) {
			t.Fatalf("%q matches %q but isn't left out", pattern, rel)
		}
		if excludedPath(patterns, rel, true) && !excludedBelow(patterns, rel+"/below", false) {
			t.Fatalf("%q leaves out the directory %q but not what is in it", pattern, rel)
		}
	})
}
