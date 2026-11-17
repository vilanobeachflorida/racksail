package files

import (
	"io/fs"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The agent deletes and moves as root, but only what the account's user
// could delete or move itself: not a folder it can't empty, whoever owns
// it, nor what others own in a folder with the sticky bit, and a folder
// that moves to another folder only when it may write it. The trash takes
// only what could be deleted, since emptying it deletes for good.
func TestDeletingAsTheAccountsUser(t *testing.T) {
	e := newEnv(t)
	b := e.Machine.Backend()
	root := system.AccountDir(e.slug)
	in := accountInput{Account: e.slug}
	asRoot := func(rel string, dir bool, mode fs.FileMode) {
		t.Helper()
		var err error
		if dir {
			err = b.Files.Mkdir(ctx, root+"/"+rel, mode, system.Owner{})
		} else {
			err = b.Files.WriteFile(ctx, root+"/"+rel, []byte(rel), mode, system.Owner{})
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	denied := func(err error, path string) {
		t.Helper()
		if !ErrFileDenied.Is(err) {
			t.Errorf("%s: %v", path, err)
		} else if got := i18n.From(err).Params["path"]; got != path {
			t.Errorf("refused for %v, not %s", got, path)
		}
	}
	remove := func(rel string) error {
		_, err := Remove.Call(ctx, e.Agent, e.at(rel), agent.CallOptions{})
		return err
	}
	trash := func(rel string) error {
		_, err := Trash.Call(ctx, e.Agent, TrashInput{PathInput: e.at(rel)}, agent.CallOptions{})
		return err
	}
	move := func(from, to string, replace bool) error {
		_, err := Move.Call(ctx, e.Agent, MoveInput{accountInput: in, From: from, To: to, Replace: replace}, agent.CallOptions{})
		return err
	}

	// A folder of the account's holding a folder root keeps, as deploys
	// leave, which the user can't empty.
	e.mkdir(t, "site")
	e.put(t, "site/index.html", "hi")
	asRoot("site/deploy", true, 0o755)
	asRoot("site/deploy/commit.json", false, 0o644)
	asRoot("site/empty", true, 0o755)
	denied(remove("site"), "site/deploy")
	denied(trash("site"), "site/deploy")
	denied(remove("site/deploy"), "site/deploy")
	if !e.exists(root+"/site/deploy/commit.json") || !e.exists(root+"/site/index.html") {
		t.Fatal("what the user can't delete was deleted")
	}
	// An empty one goes, as the kernel lets it go.
	if err := remove("site/empty"); err != nil || e.exists(root+"/site/empty") {
		t.Errorf("removing an empty folder of root's = %v", err)
	}

	// A folder of its own it made read-only is emptied once it may write
	// it again.
	e.mkdir(t, "kept")
	e.put(t, "kept/a.txt", "a")
	if err := b.Files.Chmod(ctx, root+"/kept", 0o555); err != nil {
		t.Fatal(err)
	}
	denied(remove("kept"), "kept")
	// Nor does it move to another folder while it can't be written.
	denied(move("kept", "site/kept", false), "kept")
	if err := move("kept", "kept2", false); err != nil {
		t.Errorf("renaming a read-only folder in place = %v", err)
	}
	if err := b.Files.Chmod(ctx, root+"/kept2", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := trash("kept2"); err != nil {
		t.Errorf("trashing a folder it may write = %v", err)
	}

	// In a folder with the sticky bit, what others own stays, however
	// open it is; what the user owns goes.
	asRoot("shared", true, 0o777|fs.ModeSticky)
	asRoot("shared/theirs.txt", false, 0o666)
	e.put(t, "shared/mine.txt", "mine")
	e.put(t, "note.txt", "note")
	denied(remove("shared/theirs.txt"), "shared/theirs.txt")
	denied(trash("shared/theirs.txt"), "shared/theirs.txt")
	denied(move("shared/theirs.txt", "theirs.txt", false), "shared/theirs.txt")
	denied(move("note.txt", "shared/theirs.txt", true), "shared/theirs.txt")
	if _, err := Write.Call(ctx, e.Agent, WriteInput{PathInput: e.at("shared/theirs.txt"), Content: []byte("x")}, agent.CallOptions{}); !ErrFileDenied.Is(err) {
		t.Errorf("replacing another's file in a sticky folder = %v", err)
	}
	if e.file(t, root+"/shared/theirs.txt") != "shared/theirs.txt" {
		t.Error("another's file in a sticky folder changed")
	}
	if err := move("shared/mine.txt", "mine.txt", false); err != nil {
		t.Errorf("moving its own file out of a sticky folder = %v", err)
	}
	if err := remove("mine.txt"); err != nil {
		t.Errorf("removing its own file = %v", err)
	}
}

// Emptying the trash deletes only what the account's user could delete:
// the trash can be reached over SFTP and the account's shell, so what is
// in it may not be what Trash put there.
func TestEmptyTrashKeepsWhatTheUserCantDelete(t *testing.T) {
	e := newEnv(t)
	b := e.Machine.Backend()
	root := system.AccountDir(e.slug)
	in := accountInput{Account: e.slug}
	e.mkdir(t, "box")
	e.put(t, "gone.txt", "gone")
	box, err := Trash.Call(ctx, e.Agent, TrashInput{PathInput: e.at("box")}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Trash.Call(ctx, e.Agent, TrashInput{PathInput: e.at("gone.txt")}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	sealed := root + "/" + trashItemDir(box.ID) + "/item/sealed"
	if err := b.Files.Mkdir(ctx, sealed, 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.WriteFile(ctx, sealed+"/root.txt", []byte("root's"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	out, err := EmptyTrash.Call(ctx, e.Agent, EmptyTrashInput{accountInput: in}, agent.CallOptions{})
	if err != nil || out.Items != 1 || out.Kept != 1 {
		t.Fatalf("empty = %+v, %v", out, err)
	}
	list, err := ListTrash.Call(ctx, e.Agent, e.at(""), agent.CallOptions{})
	if err != nil || len(list.Items) != 1 || list.Items[0].ID != box.ID || !e.exists(sealed+"/root.txt") {
		t.Errorf("the trash has %+v, %v", list.Items, err)
	}
}
