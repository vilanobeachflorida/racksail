package files

import (
	"archive/tar"
	"bytes"
	"io/fs"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// tarEntry is what a test's archive holds: a folder when its name ends in
// a slash, a hard link to an earlier name when it has a link, and a file
// with its contents otherwise.
type tarEntry struct {
	name, content, link string
}

// tarOf writes a tar archive of entries.
func tarOf(t *testing.T, entries ...tarEntry) string {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, en := range entries {
		hdr := &tar.Header{Name: en.name, Mode: 0o644, Typeflag: tar.TypeReg, Size: int64(len(en.content))}
		switch {
		case strings.HasSuffix(en.name, "/"):
			hdr.Typeflag, hdr.Mode, hdr.Size = tar.TypeDir, 0o755, 0
		case en.link != "":
			hdr.Typeflag, hdr.Linkname, hdr.Size = tar.TypeLink, en.link, 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(en.content)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// Extracting into a folder that holds files already, the agent, which
// unpacks as root, changes only what the account's user could change
// itself: it writes only in folders the user may reach and write, replaces
// only files the user may write and remove from their folder, and a hard
// link copies only a file the archive itself unpacked, never one that was
// there, which the user may not even read.
func TestMergingAnArchiveAsTheAccountsUser(t *testing.T) {
	e := newEnv(t)
	b := e.Machine.Backend()
	root := system.AccountDir(e.slug)
	in := accountInput{Account: e.slug}
	unpack := func(name string, entries ...tarEntry) error {
		t.Helper()
		e.put(t, name, tarOf(t, entries...))
		_, err := Unpack.Call(ctx, e.Agent, UnpackInput{accountInput: in, Archive: name, Dest: "site", Merge: true}, agent.CallOptions{})
		return err
	}
	denied := func(err error, path string) {
		t.Helper()
		if !ErrFileDenied.Is(err) {
			t.Errorf("%s: %v", path, err)
		} else if got := i18n.From(err).Params["path"]; got != path {
			t.Errorf("refused for %v, not %s", got, path)
		}
	}

	// What is the user's is merged: its files are replaced, folders are
	// made in its folders, and a hard link copies what the archive holds.
	e.mkdir(t, "site/uploads")
	e.put(t, "site/index.php", "old")
	if err := unpack("good.tar",
		tarEntry{name: "index.php", content: "new"},
		tarEntry{name: "uploads/2026/a.txt", content: "a"},
		tarEntry{name: "uploads/2026/b.txt", link: "uploads/2026/a.txt"},
	); err != nil {
		t.Fatal(err)
	}
	if e.file(t, root+"/site/index.php") != "new" || e.file(t, root+"/site/uploads/2026/b.txt") != "a" {
		t.Error("the archive wasn't merged")
	}

	// A folder the user made read-only isn't written in, nor is one it
	// can't reach.
	e.mkdir(t, "site/locked")
	if err := b.Files.Chmod(ctx, root+"/site/locked", 0o555); err != nil {
		t.Fatal(err)
	}
	denied(unpack("locked.tar", tarEntry{name: "locked/x.txt", content: "x"}), "site/locked")
	denied(unpack("locked-dir.tar", tarEntry{name: "locked/sub/"}), "site/locked")
	e.mkdir(t, "site/closed/open")
	if err := b.Files.Chmod(ctx, root+"/site/closed/open", 0o777); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.Chmod(ctx, root+"/site/closed", 0o600); err != nil {
		t.Fatal(err)
	}
	if err := unpack("closed.tar", tarEntry{name: "closed/open/x.txt", content: "x"}); !ErrFileDenied.Is(err) {
		t.Errorf("writing in a folder the user can't reach = %v", err)
	}
	if err := b.Files.Chmod(ctx, root+"/site/closed", 0o755); err != nil {
		t.Fatal(err)
	}
	if e.exists(root+"/site/locked/x.txt") || e.exists(root+"/site/locked/sub") || e.exists(root+"/site/closed/open/x.txt") {
		t.Error("what the user can't write in was written in")
	}

	// Nor is a folder another user owns, such as what an app's container
	// wrote as a user of its own.
	acct, err := b.Users.LookupUser(ctx, e.slug)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Users.CreateUser(ctx, system.User{Name: "appdata", UID: system.AccountSubIDs(acct.UID).Start + 999, Home: "/nonexistent", Shell: "/usr/sbin/nologin"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.Mkdir(ctx, root+"/site/data", 0o755, system.Owner{User: "appdata"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.WriteFile(ctx, root+"/site/data/app.db", []byte("db"), 0o644, system.Owner{User: "appdata"}); err != nil {
		t.Fatal(err)
	}
	denied(unpack("data.tar", tarEntry{name: "data/app.db", content: "gone"}), "site/data")
	if e.file(t, root+"/site/data/app.db") != "db" {
		t.Error("another user's file was replaced")
	}

	// A file the user may not write isn't replaced, nor, in a folder with
	// the sticky bit, one another user owns, however open it is.
	e.put(t, "site/config.php", "kept")
	if err := b.Files.Chmod(ctx, root+"/site/config.php", 0o444); err != nil {
		t.Fatal(err)
	}
	denied(unpack("config.tar", tarEntry{name: "config.php", content: "changed"}), "site/config.php")
	if err := b.Files.Mkdir(ctx, root+"/site/tmp", 0o777|fs.ModeSticky, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.WriteFile(ctx, root+"/site/tmp/theirs.txt", []byte("theirs"), 0o666, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	denied(unpack("tmp.tar", tarEntry{name: "tmp/theirs.txt", content: "mine"}), "site/tmp/theirs.txt")
	if e.file(t, root+"/site/config.php") != "kept" || e.file(t, root+"/site/tmp/theirs.txt") != "theirs" {
		t.Error("a file the user may not replace was replaced")
	}
	if err := unpack("tmp-new.tar", tarEntry{name: "tmp/mine.txt", content: "mine"}); err != nil {
		t.Errorf("adding a file to a sticky folder anyone may write = %v", err)
	}

	// A hard link to a file that was there before isn't copied.
	if err := b.Files.WriteFile(ctx, root+"/site/secret.key", []byte("root's"), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := unpack("link.tar", tarEntry{name: "copy.txt", link: "secret.key"}); !ErrArchive.Is(err) {
		t.Errorf("copying a file that was there through a hard link = %v", err)
	}
	if err := unpack("link-own.tar", tarEntry{name: "copy.txt", link: "index.php"}); !ErrArchive.Is(err) {
		t.Errorf("copying the user's own file through a hard link = %v", err)
	}
	if e.exists(root + "/site/copy.txt") {
		t.Error("a hard link copied a file the archive didn't hold")
	}
}
