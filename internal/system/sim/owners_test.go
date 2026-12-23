package sim

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The simulated server takes back the owner a file shows when nobody has
// its IDs, and refuses a number for a user there is, as a real one does.
func TestOwnersNobodyHas(t *testing.T) {
	ctx := context.Background()
	f := New(Options{}).Backend().Files
	if err := f.WriteFile(ctx, "/srv/racksail/film.mkv", []byte("film"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	tr, err := f.OpenTree(ctx, "/srv/racksail")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	if err := tr.(system.TreeOwners).SetOwnerIDs("film.mkv", 99, 4711); err != nil {
		t.Fatal(err)
	}
	info, err := tr.Lstat("film.mkv")
	if err != nil {
		t.Fatal(err)
	}
	shown := system.Owner{User: info.Owner, Group: info.Group}
	if shown != (system.Owner{User: "99", Group: "4711"}) {
		t.Fatalf("the file shows the owner %+v", shown)
	}
	for name, give := range map[string]func(p string) error{
		"a file": func(p string) error { return f.WriteFile(ctx, "/srv/racksail/"+p, []byte("copy"), 0o644, shown) },
		"a tree's file": func(p string) error {
			_, err := tr.Create(p, strings.NewReader("copy"), 0o644, shown)
			return err
		},
		"a tree's directory": func(p string) error { return tr.Mkdir(p, 0o755, shown) },
		"a tree's link":      func(p string) error { return tr.Symlink("film.mkv", p, shown) },
	} {
		p := strings.ReplaceAll(name, " ", "-")
		if err := give(p); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if info, err := tr.Lstat(p); err != nil || info.UID != 99 || info.GID != 4711 {
			t.Errorf("%s is %d:%d's, %v", name, info.UID, info.GID, err)
		}
	}
	for _, o := range []system.Owner{{User: "99"}, {User: "0", Group: "4711"}, {User: "99", Group: "0"}, {User: "nobody-here", Group: "4711"}} {
		if err := f.WriteFile(ctx, "/srv/racksail/other", nil, 0o644, o); !errors.Is(err, system.ErrNotFound) {
			t.Errorf("a file of %+v: %v", o, err)
		}
	}
}
