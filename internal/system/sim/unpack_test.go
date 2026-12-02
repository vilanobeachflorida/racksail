package sim

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// tarWith is a tar archive of files, folders, whose names end in a slash,
// and hard links, written "name>earlier".
func tarWith(t *testing.T, entries map[string]string, order ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, name := range order {
		hdr := &tar.Header{Name: name, Mode: 0o644, Typeflag: tar.TypeReg, Size: int64(len(entries[name]))}
		if strings.HasSuffix(name, "/") {
			hdr.Typeflag, hdr.Mode, hdr.Size = tar.TypeDir, 0o755, 0
		} else if link, ok := strings.CutPrefix(entries[name], ">"); ok {
			hdr.Typeflag, hdr.Linkname, hdr.Size = tar.TypeLink, link, 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(entries[name])); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// An unpack asks before it changes what was there before it, an entry of
// a directory it didn't make, saying what the entry replaces, and leaves
// what it made itself alone; a refusal stops it. A hard link copies only a
// file the archive unpacked, never one that was there.
func TestUnpackAsksBeforeChangingWhatWasThere(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	f := m.Backend().Files
	for _, dir := range []string{"/srv/racksail", "/srv/racksail/box", "/srv/racksail/box/old"} {
		if err := f.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	if err := f.WriteFile(ctx, "/srv/racksail/box/old/kept.txt", []byte("kept"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	put := func(name string, entries map[string]string, order ...string) {
		t.Helper()
		if err := f.WriteFile(ctx, "/srv/racksail/box/"+name, tarWith(t, entries, order...), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	tr, err := f.OpenTree(ctx, "/srv/racksail/box")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	var asked []string
	allow := func(dir system.FileInfo, name string, replaced *system.FileInfo) error {
		if !dir.IsDir() {
			t.Errorf("asked about %s in %+v", name, dir)
		}
		if replaced != nil {
			name += " over " + replaced.Mode.String()
		}
		asked = append(asked, name)
		return nil
	}
	unpack := func(archive string, allow func(system.FileInfo, string, *system.FileInfo) error) error {
		_, err := system.Unpack(ctx, tr, system.UnpackSpec{Archive: archive, Dest: ".", Format: system.FormatTar, Merge: true, Allow: allow})
		return err
	}

	put("merge.tar", map[string]string{"old/kept.txt": "new", "old/added.txt": "added", "fresh/": "", "fresh/a.txt": "a", "fresh/b.txt": ">fresh/a.txt"},
		"old/kept.txt", "old/added.txt", "fresh/", "fresh/a.txt", "fresh/b.txt")
	if err := unpack("merge.tar", allow); err != nil {
		t.Fatal(err)
	}
	if want := []string{"old/kept.txt over -rw-r--r--", "old/added.txt", "fresh"}; !slices.Equal(asked, want) {
		t.Errorf("asked about %q, want %q", asked, want)
	}
	for p, want := range map[string]string{"old/kept.txt": "new", "fresh/b.txt": "a"} {
		if data, err := f.ReadFile(ctx, "/srv/racksail/box/"+p, 0); err != nil || string(data) != want {
			t.Errorf("%s = %q, %v", p, data, err)
		}
	}

	// A hard link to a file the archive didn't unpack is refused.
	put("link.tar", map[string]string{"copy.txt": ">old/added.txt"}, "copy.txt")
	if err := unpack("link.tar", nil); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a hard link to a file that was there: %v", err)
	}
	// What Allow refuses isn't written, and nothing after it.
	no := errors.New("no")
	put("refused.tar", map[string]string{"old/more.txt": "more", "later.txt": "later"}, "old/more.txt", "later.txt")
	if err := unpack("refused.tar", func(system.FileInfo, string, *system.FileInfo) error { return no }); !errors.Is(err, no) {
		t.Errorf("a refused unpack: %v", err)
	}
	for _, p := range []string{"copy.txt", "old/more.txt", "later.txt"} {
		if _, err := f.Stat(ctx, "/srv/racksail/box/"+p); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("%s was written: %v", p, err)
		}
	}
}

// An unpack gives each file the time the archive recorded for it, so a
// build from unpacked sources can tell which files were generated from
// which.
func TestUnpackKeepsFilesTimes(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	f := m.Backend().Files
	for _, dir := range []string{"/srv/racksail", "/srv/racksail/box", "/srv/racksail/box/out"} {
		if err := f.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	made := time.Date(2025, 3, 4, 5, 6, 7, 0, time.UTC)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "src/id.h", Mode: 0o644, Typeflag: tar.TypeReg, Size: 2, ModTime: made}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("id")); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.WriteFile(ctx, "/srv/racksail/box/src.tar", buf.Bytes(), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	tr, err := f.OpenTree(ctx, "/srv/racksail/box")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	if _, err := system.Unpack(ctx, tr, system.UnpackSpec{Archive: "src.tar", Dest: "out", Format: system.FormatTar}); err != nil {
		t.Fatal(err)
	}
	info, err := tr.Lstat("out/src/id.h")
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime.Equal(made) {
		t.Errorf("id.h was unpacked with the time %v, not the archive's %v", info.ModTime, made)
	}
}
