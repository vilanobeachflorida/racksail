package linux

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A mode is set through the directory held open, on what was opened and
// checked, never following a link: a name through a link is refused, as
// are a link itself, which has no mode of its own, a file with other names,
// which may be outside the tree, and what is neither a file nor a
// directory. The sticky bit is set as asked, set-ID bits never on a file,
// and on a directory only the one that gives what is made in it its group.
func TestTreeModesFollowNoLink(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	host := func(p string) string { return filepath.Join(root, filepath.FromSlash(p)) }
	write(t, root, "/srv/copy/data/db", "rows")
	write(t, root, "/srv/copy/shared", "both")
	write(t, root, "/etc/outside/secret", "root's")
	for link, target := range map[string]string{"/srv/copy/data/current": "db", "/srv/copy/out": "../../etc/outside"} {
		if err := os.Symlink(target, host(link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(host("/srv/copy/shared"), host("/srv/copy/data/also")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(host("/srv/copy/pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	tr, err := b.Files.OpenTree(ctx, "/srv/copy")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	modes, ok := tr.(system.TreeModes)
	if !ok {
		t.Fatal("a tree's modes can't be set")
	}
	mode := func(p string) uint32 {
		t.Helper()
		_, _, m := lstatIDs(t, host(p))
		return m & 0o7777
	}
	before := map[string]uint32{}
	for _, p := range []string{"/etc/outside", "/etc/outside/secret", "/srv/copy/shared", "/srv/copy/data/db", "/srv/copy/pipe"} {
		before[p] = mode(p)
	}

	for name, want := range map[string]error{
		"out/secret":            system.ErrInvalid,
		"../etc/outside/secret": system.ErrInvalid,
		"out":                   system.ErrInvalid,
		"data/current":          system.ErrInvalid,
		"data/also":             system.ErrInvalid,
		"shared":                system.ErrInvalid,
		"pipe":                  system.ErrInvalid,
		"missing":               system.ErrNotFound,
	} {
		if err := modes.SetMode(name, 0o777); !errors.Is(err, want) {
			t.Errorf("%s: %v, not %v", name, err, want)
		}
	}
	for p, m := range before {
		if got := mode(p); got != m {
			t.Errorf("%s was given the mode %o", p, got)
		}
	}

	for name, c := range map[string]struct {
		perm fs.FileMode
		want uint32
	}{
		".":       {0o750, 0o750},
		"data":    {0o711 | fs.ModeSticky | fs.ModeSetuid | fs.ModeSetgid, 0o711 | unix.S_ISVTX | unix.S_ISGID},
		"data/db": {0o640 | fs.ModeSetuid | fs.ModeSetgid, 0o640},
	} {
		if err := modes.SetMode(name, c.perm); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if got := mode(filepath.Join("/srv/copy", name)); got != c.want {
			t.Errorf("%s has the mode %o, want %o", name, got, c.want)
		}
		// Given the mode it has, nothing changes.
		if err := modes.SetMode(name, c.perm); err != nil {
			t.Errorf("%s again: %v", name, err)
		}
	}
}
