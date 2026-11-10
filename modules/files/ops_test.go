package files

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// The file manager lists, reads and saves an account's files as its user:
// what it writes is the account's, a file that changed since it was opened
// isn't overwritten, and links are never followed.
func TestFilesAsTheAccountsUser(t *testing.T) {
	e := newEnv(t)
	e.mkdir(t, "sites/example.com")
	e.put(t, "sites/example.com/index.php", "<?php echo 'hi';\n")
	b := e.Machine.Backend()
	root := system.AccountDir(e.slug)

	list, err := List.Call(ctx, e.Agent, e.at("sites/example.com"), agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Entries) != 1 || list.Entries[0].Name != "index.php" || list.Entries[0].Type != "file" || !list.Entries[0].Writable {
		t.Fatalf("listing = %+v", list.Entries)
	}
	info, err := b.Files.Stat(ctx, root+"/sites/example.com/index.php")
	if err != nil || info.Owner != e.slug {
		t.Errorf("index.php = %+v, %v", info, err)
	}

	c, err := Read.Call(ctx, e.Agent, ReadInput{PathInput: e.at("sites/example.com/index.php")}, agent.CallOptions{})
	if err != nil || string(c.Content) != "<?php echo 'hi';\n" || c.SHA256 != sum("<?php echo 'hi';\n") || c.Binary {
		t.Fatalf("read = %+v, %v", c, err)
	}
	// Saved from what it held, it changes; saved again from that, it
	// doesn't, since it holds something else now.
	if _, err := Write.Call(ctx, e.Agent, WriteInput{PathInput: e.at("sites/example.com/index.php"), Content: []byte("v2"), Expect: c.SHA256}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Write.Call(ctx, e.Agent, WriteInput{PathInput: e.at("sites/example.com/index.php"), Content: []byte("v3"), Expect: c.SHA256}, agent.CallOptions{}); !ErrFileChanged.Is(err) {
		t.Errorf("saving over a change = %v", err)
	}
	if _, err := Write.Call(ctx, e.Agent, WriteInput{PathInput: e.at("sites/example.com/index.php"), Content: []byte("new"), Create: true}, agent.CallOptions{}); !ErrFileExists.Is(err) {
		t.Errorf("creating over a file = %v", err)
	}

	// A file root keeps from the account, the account's user can't read
	// or change, nor can anyone through the file manager.
	if err := b.Files.WriteFile(ctx, root+"/secret.key", []byte("root's"), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Read.Call(ctx, e.Agent, ReadInput{PathInput: e.at("secret.key")}, agent.CallOptions{}); !ErrFileDenied.Is(err) {
		t.Errorf("reading root's file = %v", err)
	}
	if _, err := Write.Call(ctx, e.Agent, WriteInput{PathInput: e.at("secret.key"), Content: []byte("x")}, agent.CallOptions{}); !ErrFileDenied.Is(err) {
		t.Errorf("writing root's file = %v", err)
	}
	if _, err := Pack.Call(ctx, e.Agent, PackInput{accountInput: accountInput{Account: e.slug}, Dest: "all.zip", Format: system.FormatZip}, agent.CallOptions{}); !ErrFileDenied.Is(err) {
		t.Errorf("packing root's file = %v", err)
	}
	if _, err := Chmod.Call(ctx, e.Agent, ChmodInput{PathInput: e.at("secret.key"), Mode: 0o644}, agent.CallOptions{}); !ErrNotOwner.Is(err) {
		t.Errorf("changing the permissions of root's file = %v", err)
	}
	if err := b.Files.Remove(ctx, root+"/secret.key"); err != nil {
		t.Fatal(err)
	}
	// Nor anything in a folder of root's the account's user may not enter,
	// whatever the file's own permissions.
	if err := b.Files.Mkdir(ctx, root+"/kept", 0o700, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.WriteFile(ctx, root+"/kept/open.txt", []byte("root's"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Read.Call(ctx, e.Agent, ReadInput{PathInput: e.at("kept/open.txt")}, agent.CallOptions{}); !ErrFileDenied.Is(err) {
		t.Errorf("reading in a folder the account may not enter = %v", err)
	}
	if _, err := List.Call(ctx, e.Agent, e.at("kept"), agent.CallOptions{}); !ErrFileDenied.Is(err) {
		t.Errorf("listing a folder the account may not enter = %v", err)
	}
	if _, err := Move.Call(ctx, e.Agent, MoveInput{accountInput: accountInput{Account: e.slug}, From: "kept/open.txt", To: "taken.txt"}, agent.CallOptions{}); !ErrFileDenied.Is(err) {
		t.Errorf("moving out of a folder the account may not enter = %v", err)
	}
	if err := b.Files.RemoveAll(ctx, root+"/kept"); err != nil {
		t.Fatal(err)
	}

	// A link to elsewhere is shown, never followed.
	if err := b.Files.Symlink(ctx, "/etc", root+"/etc"); err != nil {
		t.Fatal(err)
	}
	if _, err := List.Call(ctx, e.Agent, e.at("etc"), agent.CallOptions{}); err == nil {
		t.Error("a link out was listed")
	}
	if _, err := Read.Call(ctx, e.Agent, ReadInput{PathInput: e.at("etc/passwd")}, agent.CallOptions{}); err == nil {
		t.Error("a link out was followed")
	}
	top, err := List.Call(ctx, e.Agent, e.at(""), agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(top.Entries, func(x Entry) bool { return x.Name == "etc" }); i < 0 || top.Entries[i].Type != "link" || top.Entries[i].Link != "/etc" {
		t.Errorf("top = %+v", top.Entries)
	}
}

// Moving, copying, compressing and extracting stay within the account's
// files, and what is copied of links only points within them.
func TestMoveCopyAndArchives(t *testing.T) {
	e := newEnv(t)
	e.mkdir(t, "a/b")
	e.put(t, "a/b/one.txt", "one")
	e.put(t, "a/two.txt", "two")
	b := e.Machine.Backend()
	root := system.AccountDir(e.slug)
	if err := b.Files.Symlink(ctx, "two.txt", root+"/a/inside"); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.Symlink(ctx, "/etc/shadow", root+"/a/outside"); err != nil {
		t.Fatal(err)
	}
	in := accountInput{Account: e.slug}
	res, err := Copy.Call(ctx, e.Agent, CopyInput{accountInput: in, From: "a", To: "copy"}, agent.CallOptions{})
	if err != nil || res.Files != 2 || res.Bytes != 6 {
		t.Fatalf("copy = %+v, %v", res, err)
	}
	if !e.exists(root+"/copy/inside") || e.exists(root+"/copy/outside") || e.file(t, root+"/copy/b/one.txt") != "one" {
		t.Error("the copy isn't what it should be")
	}
	if _, err := Copy.Call(ctx, e.Agent, CopyInput{accountInput: in, From: "a", To: "a/b/a"}, agent.CallOptions{}); !ErrIntoItself.Is(err) {
		t.Errorf("copying into itself = %v", err)
	}
	if _, err := Move.Call(ctx, e.Agent, MoveInput{accountInput: in, From: "copy", To: "copy/inner"}, agent.CallOptions{}); !ErrIntoItself.Is(err) {
		t.Errorf("moving into itself = %v", err)
	}
	if _, err := Move.Call(ctx, e.Agent, MoveInput{accountInput: in, From: "copy/b/one.txt", To: "a/two.txt"}, agent.CallOptions{}); !ErrFileExists.Is(err) {
		t.Errorf("moving onto a file = %v", err)
	}
	if _, err := Move.Call(ctx, e.Agent, MoveInput{accountInput: in, From: "copy/b/one.txt", To: "renamed.txt"}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if e.file(t, root+"/renamed.txt") != "one" {
		t.Error("the rename didn't happen")
	}

	arc, err := Pack.Call(ctx, e.Agent, PackInput{accountInput: in, Dir: "a", Names: []string{"b", "two.txt"}, Dest: "a.zip", Format: system.FormatZip}, agent.CallOptions{})
	if err != nil || arc.Stats.Files != 2 {
		t.Fatalf("pack = %+v, %v", arc, err)
	}
	out, err := Unpack.Call(ctx, e.Agent, UnpackInput{accountInput: in, Archive: "a.zip", Dest: "unpacked"}, agent.CallOptions{})
	if err != nil || out.Stats.Files != 2 {
		t.Fatalf("unpack = %+v, %v", out, err)
	}
	if e.file(t, root+"/unpacked/b/one.txt") != "one" || e.exists(root+"/unpacked/inside") {
		t.Error("the archive held more or less than was asked")
	}
	if info, _ := b.Files.Stat(ctx, root+"/unpacked/two.txt"); info.Owner != e.slug {
		t.Errorf("unpacked files are %s's", info.Owner)
	}
	if _, err := Unpack.Call(ctx, e.Agent, UnpackInput{accountInput: in, Archive: "a.zip", Dest: "unpacked"}, agent.CallOptions{}); err == nil {
		t.Error("unpacked into a folder that isn't empty without merge")
	}

	res2, err := Chmod.Call(ctx, e.Agent, ChmodInput{PathInput: e.at("a"), Mode: 0o750, Recursive: true, FileMode: 0o640, DirMode: 0o750}, agent.CallOptions{})
	if err != nil || res2.Count == 0 {
		t.Fatalf("chmod = %+v, %v", res2, err)
	}
	if info, _ := b.Files.Stat(ctx, root+"/a/b/one.txt"); info.Mode.Perm() != 0o640 {
		t.Errorf("one.txt is %o", info.Mode.Perm())
	}
}

// What is deleted goes into the trash, comes back where it was, and is
// deleted for good when the trash is emptied.
func TestTrash(t *testing.T) {
	e := newEnv(t)
	e.mkdir(t, "docs")
	e.put(t, "docs/a.txt", "a")
	e.put(t, "docs/b.txt", "b")
	in := accountInput{Account: e.slug}
	a, err := Trash.Call(ctx, e.Agent, TrashInput{PathInput: e.at("docs/a.txt"), By: "ada"}, agent.CallOptions{})
	if err != nil || a.Path != "docs/a.txt" || a.DeletedBy != "ada" {
		t.Fatalf("trash = %+v, %v", a, err)
	}
	if _, err := Trash.Call(ctx, e.Agent, TrashInput{PathInput: e.at("docs/b.txt")}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	list, err := ListTrash.Call(ctx, e.Agent, e.at(""), agent.CallOptions{})
	if err != nil || len(list.Items) != 2 {
		t.Fatalf("trash = %+v, %v", list, err)
	}
	// The trash itself isn't listed with the account's files.
	top, _ := List.Call(ctx, e.Agent, e.at(""), agent.CallOptions{})
	if slices.ContainsFunc(top.Entries, func(x Entry) bool { return x.Name == trashDir }) {
		t.Error("the trash is listed")
	}
	if _, err := Restore.Call(ctx, e.Agent, RestoreInput{accountInput: in, Item: a.ID}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if e.file(t, system.AccountDir(e.slug)+"/docs/a.txt") != "a" {
		t.Error("a.txt isn't back")
	}
	e.put(t, "docs/b.txt", "new b")
	b := list.Items[0]
	if b.Path != "docs/b.txt" {
		b = list.Items[1]
	}
	if _, err := Restore.Call(ctx, e.Agent, RestoreInput{accountInput: in, Item: b.ID}, agent.CallOptions{}); !ErrFileExists.Is(err) {
		t.Errorf("restoring over a file = %v", err)
	}
	if _, err := Restore.Call(ctx, e.Agent, RestoreInput{accountInput: in, Item: b.ID, To: "docs/b (old).txt"}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	docs, err := Trash.Call(ctx, e.Agent, TrashInput{PathInput: e.at("docs")}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}

	// What is in the trash comes out with Restore alone, which knows where
	// it was, and goes in with Trash alone, which remembers it.
	e.put(t, "notes.txt", "notes")
	inside := path.Join(trashDir, docs.ID, "item")
	for _, c := range [][2]string{{inside, "docs"}, {inside + "/a.txt", "a.txt"}, {"notes.txt", trashDir + "/notes.txt"}, {"notes.txt", inside + "/notes.txt"}} {
		if _, err := Move.Call(ctx, e.Agent, MoveInput{accountInput: in, From: c[0], To: c[1]}, agent.CallOptions{}); err == nil {
			t.Errorf("moved %s to %s", c[0], c[1])
		}
		if _, err := Copy.Call(ctx, e.Agent, CopyInput{accountInput: in, From: c[0], To: c[1]}, agent.CallOptions{}); err == nil {
			t.Errorf("copied %s to %s", c[0], c[1])
		}
		if err := (&accountFiles{m: e.mod}).Move(ctx, e.scope.ID, c[0], c[1]); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("another module moved %s to %s: %v", c[0], c[1], err)
		}
	}
	root := system.AccountDir(e.slug)
	if list, _ := ListTrash.Call(ctx, e.Agent, e.at(""), agent.CallOptions{}); len(list.Items) != 1 || !e.exists(root+"/"+inside+"/a.txt") || !e.exists(root+"/notes.txt") {
		t.Errorf("after moves to and from it, the trash has %+v", list.Items)
	}

	emptied, err := EmptyTrash.Call(ctx, e.Agent, EmptyTrashInput{accountInput: in}, agent.CallOptions{})
	if err != nil || emptied.Items != 1 {
		t.Fatalf("empty = %+v, %v", emptied, err)
	}
	if list, _ := ListTrash.Call(ctx, e.Agent, e.at(""), agent.CallOptions{}); len(list.Items) != 0 {
		t.Errorf("trash = %+v", list.Items)
	}
}

// A search finds names and text the account's user may read.
func TestSearch(t *testing.T) {
	e := newEnv(t)
	e.mkdir(t, "site/inc")
	e.put(t, "site/index.php", "<?php\ninclude 'inc/db.php';\n")
	e.put(t, "site/inc/db.php", "<?php\n$pass = base64_decode('eA==');\n")
	e.put(t, "site/logo.png", "\x89PNG\x00\x00base64_decode")
	byName, err := Search.Call(ctx, e.Agent, SearchInput{PathInput: e.at("site"), Name: "*.php"}, agent.CallOptions{})
	if err != nil || len(byName.Matches) != 2 {
		t.Fatalf("by name = %+v, %v", byName, err)
	}
	byText, err := Search.Call(ctx, e.Agent, SearchInput{PathInput: e.at(""), Text: "BASE64_DECODE"}, agent.CallOptions{})
	if err != nil || len(byText.Matches) != 1 || byText.Matches[0].Path != "site/inc/db.php" || byText.Matches[0].Lines[0].Line != 2 {
		t.Fatalf("by text = %+v, %v", byText, err)
	}
}

// snapshot puts a snapshot of the accounts' area on the simulated server,
// holding a file of the account, and returns it.
func (e *testEnv) snapshot(t *testing.T, label, rel, content string) string {
	t.Helper()
	b := e.Machine.Backend()
	snap := path.Join(agent.SnapshotDir, label, agent.SnapshotOf("/srv/racksail"))
	var dirs []string
	for d := path.Join(snap, "accounts", e.slug); d != "/"; d = path.Dir(d) {
		dirs = append([]string{d}, dirs...)
	}
	for _, d := range dirs {
		_ = b.Files.Mkdir(ctx, d, 0o755, system.Owner{})
	}
	if err := b.Files.WriteFile(ctx, path.Join(snap, "accounts", e.slug, rel), []byte(content), 0o644, system.Owner{User: e.slug, Group: e.slug}); err != nil {
		t.Fatal(err)
	}
	return snap
}

// A file is compared with how a snapshot of the accounts' area has it,
// and a snapshot of anything else is never read.
func TestVersions(t *testing.T) {
	e := newEnv(t)
	snap := e.snapshot(t, "chg_snap", "notes.txt", "old\n")
	e.put(t, "notes.txt", "new\n")
	versions, err := Versions.Call(ctx, e.Agent, e.at("notes.txt"), agent.CallOptions{})
	if err != nil || len(versions.Versions) != 1 || versions.Versions[0].ID != snap {
		t.Fatalf("versions = %+v, %v", versions, err)
	}
	c, err := Read.Call(ctx, e.Agent, ReadInput{PathInput: e.at("notes.txt"), Version: snap}, agent.CallOptions{})
	if err != nil || !bytes.Equal(c.Content, []byte("old\n")) {
		t.Fatalf("read from the snapshot = %+v, %v", c, err)
	}
	other := path.Join(agent.SnapshotDir, "chg_snap", agent.SnapshotOf("/etc"))
	if _, err := Read.Call(ctx, e.Agent, ReadInput{PathInput: e.at("passwd"), Version: other}, agent.CallOptions{}); err == nil || !strings.Contains(err.Error(), "isn't a snapshot") {
		t.Errorf("reading another snapshot = %v", err)
	}
}
