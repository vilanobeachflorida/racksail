package linux

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A tree says what room its files take on their disk, which isn't their size
// when one has holes, and which the names of one file share.
func TestTheRoomFilesTake(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	data := make([]byte, 256<<10)
	_, _ = rand.Read(data)
	write(t, root, "/srv/share/film", string(data))
	write(t, root, "/srv/share/twice", string(data))
	write(t, root, "/srv/share/holes", "")
	host := func(name string) string { return filepath.Join(root, "srv/share", name) }
	if err := os.Link(host("twice"), host("again")); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(host("holes"), 1<<30); err != nil {
		t.Fatal(err)
	}
	// Some file systems only say once a file is on the disk.
	for _, name := range []string{"film", "twice", "holes"} {
		f, err := os.Open(host(name))
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(f.Sync(), f.Close()); err != nil {
			t.Fatal(err)
		}
	}
	tr, err := b.Files.OpenTree(ctx, "/srv/share")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	size := int64(len(data))
	for name, room := range map[string][2]int64{"film": {size, 2 * size}, "twice": {size / 2, size}, "again": {size / 2, size}, "holes": {0, size}} {
		info, err := tr.Lstat(name)
		if err != nil {
			t.Fatal(err)
		}
		if info.Taken < room[0] || info.Taken > room[1] {
			t.Errorf("%s of %d bytes takes %d, not %d to %d", name, info.Size, info.Taken, room[0], room[1])
		}
	}
}

// A file moves from one tree to another by being renamed, with the mode and
// owner given, its times and everything else it has. It takes the place of a
// file or a link, never of a directory, and no link leads it elsewhere or
// brings another one along.
func TestFilesMoveBetweenTrees(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	host := func(p string) string { return filepath.Join(root, filepath.FromSlash(p)) }
	for p, content := range map[string]string{
		"/srv/back/film.mkv": "film", "/srv/back/tool": "#!/bin/sh", "/srv/back/twice": "both", "/srv/back/over": "new", "/srv/back/dir/in": "in", "/srv/back/stays": "stays",
		"/srv/share/over": "old", "/srv/share/dir/there": "there", "/etc/outside/secret": "root's",
	} {
		write(t, root, p, content)
	}
	for link, target := range map[string]string{
		"/srv/back/link": "film.mkv", "/srv/back/out": "../../etc/outside", "/srv/share/out": "../../etc/outside", "/srv/share/current": "over",
	} {
		if err := os.Symlink(target, host(link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(host("/srv/back/twice"), host("/srv/back/dir/again")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(host("/srv/back/tool"), 0o700|os.ModeSetuid); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(host("/srv/back/pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	from, err := b.Files.OpenTree(ctx, "/srv/back")
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	to, err := b.Files.OpenTree(ctx, "/srv/share")
	if err != nil {
		t.Fatal(err)
	}
	defer to.Close()
	moves, ok := to.(system.TreeMoves)
	if !ok {
		t.Fatal("a tree takes no files from another")
	}
	if err := from.(system.TreeMoves).Flush(); err != nil {
		t.Fatal(err)
	}
	owner := system.Owner{User: "tester", Group: "testers"}
	file := func(p string) os.FileInfo {
		t.Helper()
		fi, err := os.Lstat(host(p))
		if err != nil {
			t.Fatal(err)
		}
		return fi
	}
	content := func(p, want string) {
		t.Helper()
		if got, err := os.ReadFile(host(p)); err != nil || string(got) != want {
			t.Errorf("%s holds %q (%v), not %q", p, got, err, want)
		}
	}

	for name, c := range map[string]struct {
		to   string
		want error
	}{
		"link":       {"link", system.ErrInvalid},
		"pipe":       {"pipe", system.ErrInvalid},
		"dir":        {"dir2", system.ErrInvalid},
		"missing":    {"missing", system.ErrNotFound},
		"out/secret": {"secret", system.ErrInvalid},
		"stays":      {"dir", system.ErrExists},
		"dir/in":     {"out/in", system.ErrInvalid},
		"film.mkv":   {"new/film.mkv", system.ErrNotFound},
		".":          {"all", system.ErrInvalid},
	} {
		if err := moves.MoveFrom(from, name, c.to, 0o644, owner); !errors.Is(err, c.want) {
			t.Errorf("%s to %s: %v, not %v", name, c.to, err, c.want)
		}
	}
	content("/srv/back/stays", "stays")
	content("/srv/share/dir/there", "there")
	content("/etc/outside/secret", "root's")
	if _, err := os.Lstat(host("/etc/outside/in")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a file moved through a link: %v", err)
	}

	film := file("/srv/back/film.mkv")
	for name, to := range map[string]string{"film.mkv": "film.mkv", "tool": "dir/tool", "over": "over", "twice": "twice", "dir/again": "again", "dir/in": "current"} {
		if err := moves.MoveFrom(from, name, to, 0o4640, owner); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Lstat(host("/srv/back/" + name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is still where it was: %v", name, err)
		}
		uid, gid, mode := lstatIDs(t, host("/srv/share/"+to))
		if mode != unix.S_IFREG|0o640 || uid != os.Getuid() || gid != os.Getgid() {
			t.Errorf("%s has the mode %o and is %d:%d's", to, mode, uid, gid)
		}
	}
	if moved := file("/srv/share/film.mkv"); !os.SameFile(film, moved) || !moved.ModTime().Equal(film.ModTime()) {
		t.Error("the film was copied, or lost its time")
	}
	if !os.SameFile(file("/srv/share/twice"), file("/srv/share/again")) {
		t.Error("a file lost its other name")
	}
	content("/srv/share/over", "new")
	content("/srv/share/current", "in")
}

// A copy is given the extended attributes people and programs put on what it
// is a copy of, itself and never through a link, and a file whose other names
// may be outside the tree is given none.
func TestCopiesKeepAttributes(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	host := func(p string) string { return filepath.Join(root, filepath.FromSlash(p)) }
	for _, p := range []string{"/srv/back/dir/song", "/srv/back/plain", "/srv/share/dir/song", "/srv/share/plain", "/srv/share/twice", "/etc/outside/secret"} {
		write(t, root, p, p)
	}
	for link, target := range map[string]string{"/srv/back/link": "plain", "/srv/share/link": "../../etc/outside/secret", "/srv/share/out": "../../etc/outside"} {
		if err := os.Symlink(target, host(link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(host("/srv/share/twice"), host("/etc/outside/twice")); err != nil {
		t.Fatal(err)
	}
	set := func(p, name, value string) {
		t.Helper()
		if err := unix.Setxattr(host(p), name, []byte(value), 0); errors.Is(err, unix.ENOTSUP) {
			t.Skip("the tests' files have no extended attributes")
		} else if err != nil {
			t.Fatal(err)
		}
	}
	get := func(p, name string) string {
		t.Helper()
		buf := make([]byte, 8192)
		n, err := unix.Getxattr(host(p), name, buf)
		if errors.Is(err, noAttr) {
			return ""
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(buf[:n])
	}
	long := strings.Repeat("long", 700)
	set("/srv/back/dir/song", "user.artist", "Racksail")
	set("/srv/back/dir/song", "user.cover", long)
	set("/srv/back/dir/song", "user.empty", "")
	set("/srv/back/dir", "user.album", "Harbor")
	set("/srv/back", "user.shelf", "music")
	set("/srv/share/dir/song", "user.artist", "someone")
	set("/srv/share/dir/song", "user.rating", "5")
	from, err := b.Files.OpenTree(ctx, "/srv/back")
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	to, err := b.Files.OpenTree(ctx, "/srv/share")
	if err != nil {
		t.Fatal(err)
	}
	defer to.Close()
	attrs, ok := to.(system.TreeAttrs)
	if !ok {
		t.Fatal("a tree copies no attributes")
	}
	for _, name := range []string{".", "dir", "dir/song", "plain"} {
		if err := attrs.CopyAttrs(from, name, name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, c := range []struct{ p, name, want string }{
		{"/srv/share", "user.shelf", "music"}, {"/srv/share/dir", "user.album", "Harbor"},
		{"/srv/share/dir/song", "user.artist", "Racksail"}, {"/srv/share/dir/song", "user.cover", long}, {"/srv/share/dir/song", "user.rating", "5"},
	} {
		if got := get(c.p, c.name); got != c.want {
			t.Errorf("%s has %s = %.40q, not %.40q", c.p, c.name, got, c.want)
		}
	}
	for _, c := range []struct {
		name, to string
		want     error
	}{
		{"link", "plain", system.ErrInvalid}, {"dir/song", "link", system.ErrInvalid}, {"dir/song", "out/secret", system.ErrInvalid},
		{"dir/song", "twice", system.ErrInvalid}, {"missing", "plain", system.ErrNotFound}, {"dir/song", "missing", system.ErrNotFound},
	} {
		if err := attrs.CopyAttrs(from, c.name, c.to); !errors.Is(err, c.want) {
			t.Errorf("%s to %s: %v, not %v", c.name, c.to, err, c.want)
		}
	}
	for _, p := range []string{"/etc/outside/secret", "/etc/outside/twice"} {
		if got := get(p, "user.artist"); got != "" {
			t.Errorf("%s was given %q", p, got)
		}
	}
}
