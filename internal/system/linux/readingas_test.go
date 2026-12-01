package linux

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A view reading for a user who isn't root reaches, lists and reads only
// what the user could, deciding on what it opened rather than on names, so
// nothing an account swaps in after a check is read for it. The files
// belong to the user running the tests, and the reader is someone else,
// whom only the bits for everyone apply to.
func TestBeneathReadingAsAUser(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	host := func(p string) string { return filepath.Join(root, filepath.FromSlash(p)) }
	chmod := func(p string, mode os.FileMode) {
		t.Helper()
		if err := os.Chmod(host(p), mode); err != nil {
			t.Fatal(err)
		}
	}
	const acct = "/srv/racksail/accounts/a"
	write(t, root, acct+"/www/index.html", "a")
	write(t, root, acct+"/www/secret.txt", "kept")
	write(t, root, acct+"/private/notes.txt", "private")
	chmod(acct+"/www/secret.txt", 0o600)
	chmod(acct+"/private", 0o700)
	who := system.AccountUIDMin + 1

	if _, err := system.ReadingAs(b.Files, who, who); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("reading for a user through files that follow links: %v", err)
	}
	view, err := system.ReadingAs(b.Files.Beneath(acct), who, who)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := view.ReadFile(ctx, acct+"/www/index.html", 0); err != nil || string(data) != "a" {
		t.Errorf("reading what everyone may = %q, %v", data, err)
	}
	if entries, err := view.ReadDir(ctx, acct+"/www"); err != nil || len(entries) != 2 {
		t.Errorf("listing a folder everyone may read = %+v, %v", entries, err)
	}
	if info, err := view.Stat(ctx, acct+"/www/secret.txt"); err != nil || info.Perm() != 0o600 {
		t.Errorf("describing a file it may not read = %+v, %v", info, err)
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
	_, err = view.ReadFile(ctx, acct+"/private/notes.txt", 0)
	refused("reading what is in it", err)

	// The account renames the folder it may not enter to the name of one
	// that was checked: the view goes by the folder it opens.
	if err := os.Rename(host(acct+"/www"), host(acct+"/www.old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(host(acct+"/private"), host(acct+"/www")); err != nil {
		t.Fatal(err)
	}
	_, err = view.ReadFile(ctx, acct+"/www/notes.txt", 0)
	refused("reading through a folder swapped in", err)
	// And a file it may not read under the name of one it may.
	if err := os.Rename(host(acct+"/www.old/secret.txt"), host(acct+"/www.old/index.html")); err != nil {
		t.Fatal(err)
	}
	_, err = view.ReadFile(ctx, acct+"/www.old/index.html", 0)
	refused("reading a file swapped in", err)

	// Trees opened from the view read for the user too.
	tr, err := view.OpenTree(ctx, acct)
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	_, err = tr.Open("www/notes.txt")
	refused("a tree reading through the folder", err)
	_, err = tr.ReadDir("www")
	refused("a tree listing it", err)
	_, err = tr.OpenRandom("www.old/index.html")
	refused("a tree reading the file", err)
	if n, err := tr.Create("www.old/new.txt", strings.NewReader("new"), 0o644, system.Owner{User: "tester", Group: "testers"}); err != nil || n != 3 {
		t.Errorf("a write is the caller's to check = %d, %v", n, err)
	}
	if entries, err := tr.ReadDir("."); err != nil || len(entries) != 2 {
		t.Errorf("a tree listing its own folder = %+v, %v", entries, err)
	}

	// The view's root counts, as the account's own folder; the folders
	// above it, which Racksail resolves, don't.
	chmod("/srv/racksail/accounts", 0o700)
	inner, err := system.ReadingAs(b.Files.Beneath("/srv").Beneath(acct), who, who)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inner.Stat(ctx, acct+"/www.old/new.txt"); err != nil {
		t.Errorf("a folder above the view's root counted: %v", err)
	}
	chmod(acct, 0o700)
	_, err = inner.Stat(ctx, acct+"/www.old/new.txt")
	refused("a root it may not enter", err)
	chmod(acct, 0o755)
	chmod("/srv/racksail/accounts", 0o755)

	// The view it was made from still reads as root.
	if data, err := b.Files.Beneath(acct).ReadFile(ctx, acct+"/www/notes.txt", 0); err != nil || string(data) != "private" {
		t.Errorf("reading as root = %q, %v", data, err)
	}
}
