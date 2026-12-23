package linux

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A file's owner may be an ID nobody here has, as on a disk from another
// server or in a rootless container's data. FileInfo shows it as its
// number, and handed back as an owner that is the ID again, while a number
// is never another way to name a user or a group there is.
func TestOwnersNobodyHas(t *testing.T) {
	root := testRoot(t)
	h := &host{root: root}
	db, err := h.accounts()
	if err != nil {
		t.Fatal(err)
	}
	for _, ids := range [][2]int{{99, 98}, {99, 100}, {20001, 98}, {1065636, 1065637}, {20001, 20001}} {
		shown := system.Owner{User: db.userName(ids[0]), Group: db.groupName(ids[1])}
		if uid, gid, err := h.lookupIDs(shown); err != nil || uid != ids[0] || gid != ids[1] {
			t.Errorf("the owner %+v is %d:%d, %v, not %d:%d", shown, uid, gid, err, ids[0], ids[1])
		}
	}
	if uid, gid, err := h.lookupIDs(system.Owner{Group: "98"}); err != nil || uid != os.Getuid() || gid != 98 {
		t.Errorf("root's with a group nobody has: %d:%d, %v", uid, gid, err)
	}
	for _, o := range []system.Owner{
		{User: "99"}, {User: "20001", Group: "98"}, {User: "20001"}, {User: "blog", Group: "100"}, {User: "blog", Group: "20001"},
		{User: "099", Group: "98"}, {User: "nobody", Group: "98"}, {User: "4294967295", Group: "98"}, {User: "99", Group: "-1"}, {User: "99", Group: "staff"},
	} {
		if uid, gid, err := h.lookupIDs(o); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("the owner %+v is %d:%d, %v", o, uid, gid, err)
		}
	}
	// No command runs as a number.
	if uid, gid, err := AccountIDs(root)("99"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("a command as 99 runs as %d:%d, %v", uid, gid, err)
	}
}

// A backslash is a character like any other in a file's name: what holds
// one is listed, read, written, linked and removed, and a tar brings it
// back, while a name somebody gives and an entry of a zip have none.
func TestTreesTakeBackslashes(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	write(t, root, `/srv/site/wp-content\uploads\logo.png`, "logo")
	write(t, root, `/srv/site/old\stuff/note.txt`, "note")
	tr, err := b.Files.OpenTree(ctx, "/srv")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	me := system.Owner{User: "tester"}
	names := func(dir string) []string {
		t.Helper()
		entries, err := tr.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range entries {
			out = append(out, e.Path[strings.LastIndex(e.Path, "/")+1:])
		}
		slices.Sort(out)
		return out
	}
	content := func(name string) string {
		t.Helper()
		r, err := tr.Open(name)
		if err != nil {
			t.Error(err)
			return ""
		}
		defer r.Close()
		data, err := io.ReadAll(r)
		if err != nil {
			t.Error(err)
		}
		return string(data)
	}
	if got := content(`site/wp-content\uploads\logo.png`); got != "logo" {
		t.Errorf("the file holds %q", got)
	}
	if _, err := tr.Create(`site/a\b`, strings.NewReader("new"), 0o644, me); err != nil {
		t.Error(err)
	}
	if err := tr.Symlink(`a\b`, `site/to\it`, me); err != nil {
		t.Error(err)
	}
	if _, err := system.Pack(ctx, tr, system.PackSpec{Source: "site", Dest: "site.tar.gz", Format: system.FormatTarGz}); err != nil {
		t.Fatal(err)
	}
	if _, err := system.Unpack(ctx, tr, system.UnpackSpec{Archive: "site.tar.gz", Dest: "copy", Format: system.FormatTarGz, Owner: me}); err != nil {
		t.Fatal(err)
	}
	if got, want := names("copy"), names("site"); !slices.Equal(got, want) || len(want) != 4 {
		t.Errorf("the tar brought back %q of %q", got, want)
	}
	for name, want := range map[string]string{`copy/wp-content\uploads\logo.png`: "logo", `copy/old\stuff/note.txt`: "note", `copy/a\b`: "new"} {
		if got := content(name); got != want {
			t.Errorf("%s came back as %q", name, got)
		}
	}
	if err := tr.Remove(`site/a\b`); err != nil {
		t.Error(err)
	}

	if _, err := system.Pack(ctx, tr, system.PackSpec{Source: "copy", Dest: "copy.zip", Format: system.FormatZip}); err != nil {
		t.Fatal(err)
	}
	if _, err := system.Unpack(ctx, tr, system.UnpackSpec{Archive: "copy.zip", Dest: "other", Format: system.FormatZip, Owner: me}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("unpacking a zip whose entries hold backslashes: %v", err)
	}
	if _, err := system.Pack(ctx, tr, system.PackSpec{Source: `copy/old\stuff`, Dest: "x.tar", Format: system.FormatTar}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("packing a directory given with a backslash: %v", err)
	}
}
