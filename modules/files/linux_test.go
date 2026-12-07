package files

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/linux"
)

// The file manager's operations run in the agent as root, so what keeps
// them to an account's files is how the Linux adapters reach paths. These
// tests run them on the real adapters, over a machine root in a temporary
// directory.

// linuxAgent returns an agent on the Linux adapters over a machine root
// with the users of two accounts, acme and other. The files the tests make
// belong to the user running them, so the accounts' users get what the
// permission bits give everyone else.
func linuxAgent(t *testing.T) (*agent.Local, string) {
	t.Helper()
	b, root := linuxMachine(t)
	return agent.NewLocal(b, nil), root
}

// linuxMachine is the Linux adapters linuxAgent runs on, and their root.
func linuxMachine(t *testing.T) (*system.Backend, string) {
	t.Helper()
	root := t.TempDir()
	uid, gid := os.Getuid(), os.Getgid()
	acme, other := system.AccountUIDMin+1, system.AccountUIDMin+2
	linuxFile(t, root, "/etc/passwd", fmt.Sprintf("root:x:%d:%d:root:/root:/bin/bash\n"+
		"acme:x:%d:%d::/srv/racksail/accounts/acme:/usr/sbin/nologin\nother:x:%d:%d::/srv/racksail/accounts/other:/usr/sbin/nologin\n",
		uid, gid, acme, acme, other, other), 0o644)
	linuxFile(t, root, "/etc/group", fmt.Sprintf("root:x:%d:\nacme:x:%d:\nother:x:%d:\n", gid, acme, other), 0o644)
	return linux.NewWith(linux.Options{Root: root}), root
}

// linuxFile writes a file of the machine root, making the folders on the
// way.
func linuxFile(t *testing.T, root, p, content string, mode os.FileMode) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// acmeAt names a path of acme's files.
func acmeAt(rel string) PathInput {
	return PathInput{accountInput: accountInput{Account: "acme"}, Path: rel}
}

// A file is read from a snapshot only when the snapshot is where
// snapshots of the account's files are kept, and nothing on the way to it
// is a link: not one the account makes in its own files to look like a
// snapshot, nor one in a snapshot's own place.
func TestSnapshotReadsStayInTheAccountsSnapshots(t *testing.T) {
	c, root := linuxAgent(t)
	host := func(p string) string { return filepath.Join(root, filepath.FromSlash(p)) }
	linuxFile(t, root, "/srv/racksail/accounts/acme/notes.txt", "new\n", 0o644)
	linuxFile(t, root, "/srv/racksail/accounts/other/secret.txt", "other's secret\n", 0o644)
	snap := path.Join(agent.SnapshotDir, "chg_before", agent.SnapshotOf("/srv/racksail"))
	linuxFile(t, root, snap+"/accounts/acme/notes.txt", "old\n", 0o644)

	versions, err := Versions.Call(ctx, c, acmeAt("notes.txt"), agent.CallOptions{})
	if err != nil || len(versions.Versions) != 1 || versions.Versions[0].ID != snap {
		t.Fatalf("versions = %+v, %v", versions, err)
	}
	got, err := Read.Call(ctx, c, ReadInput{PathInput: acmeAt("notes.txt"), Version: snap}, agent.CallOptions{})
	if err != nil || string(got.Content) != "old\n" {
		t.Fatalf("reading the snapshot = %q, %v", got.Content, err)
	}

	// The account makes what looks like a snapshot's directory in its own
	// files, with a link to another account's files where the snapshot
	// would be.
	planted := "/srv/racksail/accounts/acme/x/.snapshots/racksail/chg_before/" + agent.SnapshotOf("/srv/racksail/accounts/acme")
	if err := os.MkdirAll(host(path.Dir(planted)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(host("/srv/racksail/accounts/other"), host(planted)); err != nil {
		t.Fatal(err)
	}
	if out, err := Read.Call(ctx, c, ReadInput{PathInput: acmeAt("secret.txt"), Version: planted}, agent.CallOptions{}); err == nil {
		t.Errorf("read through the account's own link = %q", out.Content)
	}

	// A link in a snapshot's own place isn't followed either.
	linked := path.Join(agent.SnapshotDir, "chg_linked", agent.SnapshotOf("/srv/racksail/accounts/acme"))
	if err := os.MkdirAll(host(path.Dir(linked)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(host("/srv/racksail/accounts/other"), host(linked)); err != nil {
		t.Fatal(err)
	}
	if out, err := Read.Call(ctx, c, ReadInput{PathInput: acmeAt("secret.txt"), Version: linked}, agent.CallOptions{}); err == nil {
		t.Errorf("read through a snapshot that is a link = %q", out.Content)
	}
	if versions, err := Versions.Call(ctx, c, acmeAt("secret.txt"), agent.CallOptions{}); err != nil || len(versions.Versions) != 0 {
		t.Errorf("versions of the other account's file = %+v, %v", versions, err)
	}

	// Nor is a link inside a snapshot.
	if err := os.Symlink(host("/srv/racksail/accounts/other"), host(snap+"/accounts/acme/out")); err != nil {
		t.Fatal(err)
	}
	if out, err := Read.Call(ctx, c, ReadInput{PathInput: acmeAt("out/secret.txt"), Version: snap}, agent.CallOptions{}); err == nil {
		t.Errorf("read through a link in the snapshot = %q", out.Content)
	}
}

// A data disk's snapshots are where SnapshotPaths keeps them, at the mount
// point of the filesystem the account's directory is on.
func TestSnapshotsOfADataDisk(t *testing.T) {
	c, root := linuxAgent(t)
	linuxFile(t, root, "/proc/self/mountinfo", "22 1 0:21 / / rw,relatime shared:1 - btrfs /dev/vda2 rw\n"+
		"40 22 0:40 / /srv/racksail rw,relatime shared:20 - btrfs /dev/vdb rw\n", 0o444)
	linuxFile(t, root, "/srv/racksail/accounts/acme/notes.txt", "new\n", 0o644)
	snap := path.Join("/srv/racksail/.snapshots/racksail/chg_before", agent.SnapshotOf("/srv/racksail"))
	linuxFile(t, root, snap+"/accounts/acme/notes.txt", "old\n", 0o644)
	versions, err := Versions.Call(ctx, c, acmeAt("notes.txt"), agent.CallOptions{})
	if err != nil || len(versions.Versions) != 1 || versions.Versions[0].ID != snap {
		t.Fatalf("versions = %+v, %v", versions, err)
	}
	if got, err := Read.Call(ctx, c, ReadInput{PathInput: acmeAt("notes.txt"), Version: snap}, agent.CallOptions{}); err != nil || string(got.Content) != "old\n" {
		t.Fatalf("reading the snapshot = %q, %v", got.Content, err)
	}
	// The same name under another mount's directory isn't one.
	elsewhere := path.Join("/mnt/racksail/disk1/.snapshots/racksail/chg_before", agent.SnapshotOf("/srv/racksail"))
	linuxFile(t, root, elsewhere+"/accounts/acme/notes.txt", "planted\n", 0o644)
	if out, err := Read.Call(ctx, c, ReadInput{PathInput: acmeAt("notes.txt"), Version: elsewhere}, agent.CallOptions{}); err == nil {
		t.Errorf("read from a directory no snapshot of the account is in = %q", out.Content)
	}
}

// The account's user reaches nothing in a folder it may not enter, so
// neither does the file manager, whatever the file's own bits say.
func TestFoldersTheAccountMayNotEnter(t *testing.T) {
	c, root := linuxAgent(t)
	linuxFile(t, root, "/srv/racksail/accounts/acme/private/notes.txt", "kept\n", 0o644)
	if err := os.Chmod(filepath.Join(root, "srv/racksail/accounts/acme/private"), 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := Read.Call(ctx, c, ReadInput{PathInput: acmeAt("private/notes.txt")}, agent.CallOptions{}); !ErrFileDenied.Is(err) {
		t.Errorf("reading through a folder the account may not enter = %q, %v", out.Content, err)
	}
	if _, err := Stat.Call(ctx, c, acmeAt("private/notes.txt"), agent.CallOptions{}); !ErrFileDenied.Is(err) {
		t.Errorf("describing it = %v", err)
	}
	if _, err := Copy.Call(ctx, c, CopyInput{accountInput: accountInput{Account: "acme"}, From: "private/notes.txt", To: "copy.txt"}, agent.CallOptions{}); !ErrFileDenied.Is(err) {
		t.Errorf("copying it = %v", err)
	}
	// The folder itself is listed, as one the account's user can't open.
	top, err := List.Call(ctx, c, acmeAt(""), agent.CallOptions{})
	if err != nil || len(top.Entries) != 1 || top.Entries[0].Readable {
		t.Errorf("listing = %+v, %v", top.Entries, err)
	}
}
