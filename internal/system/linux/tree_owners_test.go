package linux

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// lstatIDs reads the numeric owners and mode of a path, a link itself.
func lstatIDs(t *testing.T, p string) (int, int, uint32) {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Lstat(p, &st); err != nil {
		t.Fatal(err)
	}
	return int(st.Uid), int(st.Gid), uint32(st.Mode)
}

// Owners are given through the directory held open, never following a
// link: a link is given them itself and what it points at keeps its own,
// a name through a link is refused, as are a file with other names, which
// may be outside the tree, and what is neither a file, a directory nor a
// link. A file given new owners loses its set-ID bits.
func TestTreeOwnersFollowNoLink(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	host := func(p string) string { return filepath.Join(root, filepath.FromSlash(p)) }
	write(t, root, "/srv/copy/data/db", "rows")
	write(t, root, "/srv/copy/data/tool", "#!/bin/sh")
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
	if err := os.Chmod(host("/srv/copy/data/tool"), 0o755|os.ModeSetuid|os.ModeSetgid); err != nil {
		t.Fatal(err)
	}
	// Owners a test can give: as root any; otherwise its own user and a
	// group it is in that the files don't have yet.
	uid := os.Getuid()
	_, had, _ := lstatIDs(t, host("/srv/copy/data/current"))
	gid := -1
	if uid == 0 {
		gid = 4242
	} else {
		groups, err := os.Getgroups()
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(groups)
		for _, g := range groups {
			if g != had {
				gid = g
				break
			}
		}
	}
	if gid < 0 {
		t.Skip("the tests' user is in no group but its own")
	}
	tr, err := b.Files.OpenTree(ctx, "/srv/copy")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	owners, ok := tr.(system.TreeOwners)
	if !ok {
		t.Fatal("a tree can't be given owners")
	}
	unchanged := func(p string) {
		t.Helper()
		if _, g, _ := lstatIDs(t, host(p)); g == gid {
			t.Errorf("%s was given the owners", p)
		}
	}

	if err := owners.SetOwnerIDs("data/current", uid, gid); err != nil {
		t.Fatal(err)
	}
	if u, g, _ := lstatIDs(t, host("/srv/copy/data/current")); u != uid || g != gid {
		t.Errorf("the link is %d:%d's", u, g)
	}
	unchanged("/srv/copy/data/db")
	if err := owners.SetOwnerIDs("out", uid, gid); err != nil {
		t.Errorf("a link out of the tree, itself: %v", err)
	}
	unchanged("/etc/outside")
	for name, want := range map[string]error{
		"out/secret":            system.ErrInvalid,
		"../etc/outside/secret": system.ErrInvalid,
		"data/also":             system.ErrInvalid,
		"shared":                system.ErrInvalid,
		"pipe":                  system.ErrInvalid,
		"missing":               system.ErrNotFound,
	} {
		if err := owners.SetOwnerIDs(name, uid, gid); !errors.Is(err, want) {
			t.Errorf("%s: %v, not %v", name, err, want)
		}
	}
	for _, p := range []string{"/etc/outside/secret", "/srv/copy/shared", "/srv/copy/pipe"} {
		unchanged(p)
	}
	if err := owners.SetOwnerIDs("data/db", -1, gid); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a negative ID: %v", err)
	}
	for _, name := range []string{".", "data", "data/db", "data/tool"} {
		if err := owners.SetOwnerIDs(name, uid, gid); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if u, g, _ := lstatIDs(t, host(filepath.Join("/srv/copy", name))); u != uid || g != gid {
			t.Errorf("%s is %d:%d's", name, u, g)
		}
	}
	if _, _, mode := lstatIDs(t, host("/srv/copy/data/tool")); mode&(unix.S_ISUID|unix.S_ISGID) != 0 || mode&0o777 != 0o755 {
		t.Errorf("the file given owners has the mode %o", mode&0o7777)
	}
	// Given the owners it has, nothing changes.
	if err := owners.SetOwnerIDs("data/db", uid, gid); err != nil {
		t.Errorf("owners it has: %v", err)
	}
}
