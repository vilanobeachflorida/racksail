package sim

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A view reading for a user who isn't root reaches, lists and reads only
// what the user could, as on a server: here the files are root's and the
// reader is someone else, whom only the bits for everyone apply to.
func TestBeneathReadingAsAUser(t *testing.T) {
	ctx := context.Background()
	m := New(Options{})
	f := m.Backend().Files
	const acct = "/srv/racksail/accounts/a"
	for _, dir := range []string{"/srv", "/srv/racksail", "/srv/racksail/accounts", acct, acct + "/www", acct + "/private"} {
		if err := f.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	for p, mode := range map[string]fs.FileMode{acct + "/www/index.html": 0o644, acct + "/www/secret.txt": 0o600, acct + "/private/notes.txt": 0o644} {
		if err := f.WriteFile(ctx, p, []byte(p), mode, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Chmod(ctx, acct+"/private", 0o700); err != nil {
		t.Fatal(err)
	}
	who := system.AccountUIDMin + 1

	if _, err := system.ReadingAs(f, who, who); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("reading for a user through files that follow links: %v", err)
	}
	view, err := system.ReadingAs(f.Beneath(acct), who, who)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := view.ReadFile(ctx, acct+"/www/index.html", 0); err != nil {
		t.Errorf("reading what everyone may: %v", err)
	}
	if entries, err := view.ReadDir(ctx, acct+"/www"); err != nil || len(entries) != 2 {
		t.Errorf("listing a folder everyone may read = %+v, %v", entries, err)
	}
	if _, err := view.Stat(ctx, acct+"/www/secret.txt"); err != nil {
		t.Errorf("describing a file it may not read: %v", err)
	}
	refused := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, system.ErrDenied) {
			t.Errorf("%s: %v", what, err)
		}
	}
	_, err = view.ReadFile(ctx, acct+"/www/secret.txt", 0)
	refused("reading a file only its owner may", err)
	_, err = view.Open(ctx, acct+"/www/secret.txt")
	refused("opening it", err)
	_, err = view.OpenRandom(ctx, acct+"/www/secret.txt")
	refused("opening it at any offset", err)
	_, err = view.ReadDir(ctx, acct+"/private")
	refused("listing a folder it may not read", err)
	_, err = view.Stat(ctx, acct+"/private/notes.txt")
	refused("describing what is in a folder it may not enter", err)

	tr, err := view.OpenTree(ctx, acct)
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	_, err = tr.Open("private/notes.txt")
	refused("a tree reading in the folder", err)
	_, err = tr.ReadDir("private")
	refused("a tree listing it", err)
	_, err = tr.OpenRandom("www/secret.txt")
	refused("a tree reading the file", err)
	if _, err := tr.Create("www/new.txt", strings.NewReader("new"), 0o644, system.Owner{}); err != nil {
		t.Errorf("a write is the caller's to check: %v", err)
	}

	// The view's root counts, as the account's own folder; the folders
	// above it, which Racksail resolves, don't.
	if err := f.Chmod(ctx, "/srv/racksail/accounts", 0o700); err != nil {
		t.Fatal(err)
	}
	inner, err := system.ReadingAs(f.Beneath("/srv").Beneath(acct), who, who)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inner.ReadFile(ctx, acct+"/www/index.html", 0); err != nil {
		t.Errorf("a folder above the view's root counted: %v", err)
	}
	if err := f.Chmod(ctx, acct, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err = inner.ReadFile(ctx, acct+"/www/index.html", 0)
	refused("a root it may not enter", err)

	// The view it was made from still reads as root.
	if _, err := f.Beneath(acct).ReadFile(ctx, acct+"/private/notes.txt", 0); err != nil {
		t.Errorf("reading as root: %v", err)
	}
}
