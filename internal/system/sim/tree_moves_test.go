package sim

import (
	"context"
	"errors"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The simulated server moves a file from one tree to another where a real one
// would by renaming it: not to another mount, nor to another subvolume, nor
// where copy-on-write is off.
func TestFilesMoveWhereARenameLeads(t *testing.T) {
	ctx := context.Background()
	b := New(Options{}).Backend()
	f := b.Files
	owner := system.Owner{User: "99", Group: "4711"}
	for _, dir := range []string{"/srv/racksail/back", "/srv/racksail/share", "/var/lib/racksail/back", "/var/lib/racksail-db/base"} {
		if err := f.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Btrfs.CreateSubvolume(ctx, "/srv/racksail/home"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/srv/racksail/back/film", "/srv/racksail/back/site", "/srv/racksail/back/dir", "/var/lib/racksail/back/film", "/var/lib/racksail-db/rows"} {
		if err := f.WriteFile(ctx, p, []byte(p), 0o600, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Mkdir(ctx, "/srv/racksail/share/dir", 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Btrfs.SetNoCOW(ctx, "/var/lib/racksail-db/base"); err != nil {
		t.Fatal(err)
	}
	tree := func(dir string) system.Tree {
		t.Helper()
		tr, err := f.OpenTree(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		return tr
	}
	for _, c := range []struct {
		from, name, dir, to string
		want                error
	}{
		{"/srv/racksail/back", "film", "/srv/racksail/share", "film", nil},
		{"/srv/racksail/back", "film", "/srv/racksail/share", "again", system.ErrNotFound},
		{"/srv/racksail/back", "dir", "/srv/racksail/share", "dir", system.ErrExists},
		{"/srv/racksail/back", "site", "/srv/racksail/home", "site", system.ErrOtherFilesystem},
		{"/var/lib/racksail/back", "film", "/srv/racksail/share", "other", system.ErrOtherFilesystem},
		{"/var/lib/racksail-db", "rows", "/var/lib/racksail-db/base", "rows", system.ErrOtherFilesystem},
	} {
		err := tree(c.dir).(system.TreeMoves).MoveFrom(tree(c.from), c.name, c.to, 0o640, owner)
		if !errors.Is(err, c.want) {
			t.Errorf("%s/%s to %s/%s: %v, not %v", c.from, c.name, c.dir, c.to, err, c.want)
			continue
		}
		if c.want != nil {
			if _, err := f.Stat(ctx, c.from+"/"+c.name); c.want != system.ErrNotFound && err != nil {
				t.Errorf("%s/%s didn't stay where it was: %v", c.from, c.name, err)
			}
			continue
		}
		info, err := f.Stat(ctx, c.dir+"/"+c.to)
		if err != nil || info.Perm() != 0o640 || info.UID != 99 || info.GID != 4711 {
			t.Errorf("%s/%s is %+v (%v)", c.dir, c.to, info, err)
		}
	}
}
