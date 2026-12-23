package cluster

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/linux"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// copyRoot is where a standby keeps the last copy of a primary's
// accounts in these tests.
const copyRoot = DataDir + "/standby/web1-standby/accounts"

func TestPlaceCopyInputValidate(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   PlaceCopyInput
		ok   bool
	}{
		{"a copy into an account's files", PlaceCopyInput{From: copyRoot + "/acme", To: "/srv/racksail/accounts/acme"}, true},
		{"from outside the copies", PlaceCopyInput{From: "/etc", To: "/srv/racksail/accounts/acme"}, false},
		{"a move's copy", PlaceCopyInput{From: DataDir + "/moves/move_1/snapshots/20261116T230000000/acme", To: "/srv/racksail/accounts/acme"}, true},
		{"from the cluster's other files", PlaceCopyInput{From: DataDir + "/panel/replica", To: "/srv/racksail/accounts/acme"}, false},
		{"from an unclean path", PlaceCopyInput{From: copyRoot + "/../../panel", To: "/srv/racksail/accounts/acme"}, false},
		{"into the root", PlaceCopyInput{From: copyRoot + "/acme", To: "/"}, false},
		{"into the copies themselves", PlaceCopyInput{From: copyRoot + "/acme", To: DataDir + "/standby/other"}, false},
		{"into a relative path", PlaceCopyInput{From: copyRoot + "/acme", To: "accounts/acme"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.in.Validate(); (err == nil) != tc.ok {
				t.Errorf("Validate() = %v, want ok %v", err, tc.ok)
			}
		})
	}
}

// A failover puts the last copy of an account's files in place: files keep
// their modes and owners, what the copy replaces is replaced, links that
// stay inside come along and those that would point out are left out.
func TestPlaceCopyOnTheSimulatedServer(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: "web1-standby"})
	c := agent.NewLocal(m.Backend(), nil)
	files := m.Backend().Files
	uid := system.AccountUIDMin + 1
	if err := m.Backend().Users.CreateGroup(ctx, system.Group{Name: "acme", GID: uid}); err != nil {
		t.Fatal(err)
	}
	if err := m.Backend().Users.CreateUser(ctx, system.User{Name: "acme", UID: uid, GID: uid, Home: "/srv/racksail/accounts/acme", Shell: "/usr/sbin/nologin"}); err != nil {
		t.Fatal(err)
	}
	acme := system.Owner{User: "acme", Group: "acme"}
	mkdirs(t, files, copyRoot+"/acme/site/assets", acme)
	write(t, files, copyRoot+"/acme/site/index.php", "<?php echo 'copy';\n", 0o640, acme)
	write(t, files, copyRoot+"/acme/site/assets/app.css", "body{}\n", 0o644, acme)
	if err := files.Symlink(ctx, "site", copyRoot+"/acme/current"); err != nil {
		t.Fatal(err)
	}
	if err := files.Symlink(ctx, "/etc/shadow", copyRoot+"/acme/shadow"); err != nil {
		t.Fatal(err)
	}
	// Names and owners as rootless containers and archives from elsewhere
	// leave them: a backslash, and IDs nobody on the server has.
	const upload, volume = `wp-content\uploads\logo.png`, "volume of an app"
	write(t, files, copyRoot+"/acme/"+upload, "logo", 0o644, acme)
	mkdirs(t, files, copyRoot+"/acme/"+volume, acme)
	write(t, files, copyRoot+"/acme/"+volume+"/rows.db", "rows", 0o600, acme)
	tree, err := files.OpenTree(ctx, copyRoot+"/acme")
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	for _, name := range []string{volume, volume + "/rows.db"} {
		if err := tree.(system.TreeOwners).SetOwnerIDs(name, 1065536, 1065637); err != nil {
			t.Fatal(err)
		}
	}
	dest := "/srv/racksail/accounts/acme"
	mkdirs(t, files, dest+"/site", acme)
	write(t, files, dest+"/site/index.php", "<?php echo 'stale';\n", 0o600, acme)

	in := PlaceCopyInput{From: copyRoot + "/acme", To: dest}
	checked, err := PlaceCopy.Call(ctx, c, in, agent.CallOptions{Check: true})
	if err != nil {
		t.Fatal(err)
	}
	if !checked.Changed {
		t.Errorf("checking = %+v, want a change reported", checked)
	}
	if got := read(t, files, dest+"/site/index.php"); got != "<?php echo 'stale';\n" {
		t.Fatalf("checking wrote %q", got)
	}

	res, err := PlaceCopy.Call(ctx, c, in, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Files != 5 || res.Skipped != 1 || res.Bytes != int64(len("<?php echo 'copy';\n")+len("body{}\n")+len("logorows")) {
		t.Errorf("placed = %+v, want 4 files and a link, one link left out", res)
	}
	if got := read(t, files, dest+"/"+upload); got != "logo" {
		t.Errorf("%s = %q", upload, got)
	}
	for _, name := range []string{volume, volume + "/rows.db"} {
		if info, err := files.Stat(ctx, dest+"/"+name); err != nil || info.UID != 1065536 || info.GID != 1065637 {
			t.Errorf("%s = %+v, %v; want 1065536:1065637's", name, info, err)
		}
	}
	if got := read(t, files, dest+"/site/index.php"); got != "<?php echo 'copy';\n" {
		t.Errorf("index.php = %q", got)
	}
	info, err := files.Stat(ctx, dest+"/site/index.php")
	if err != nil || info.Owner != "acme" || info.Perm() != 0o640 {
		t.Errorf("index.php = %+v, %v; want acme's with mode 0640", info, err)
	}
	if got := read(t, files, dest+"/site/assets/app.css"); got != "body{}\n" {
		t.Errorf("app.css = %q", got)
	}
	link, err := files.Stat(ctx, dest+"/current")
	if err != nil || !link.IsSymlink() || link.Target != "site" {
		t.Errorf("current = %+v, %v; want a link to site", link, err)
	}
	if _, err := files.Stat(ctx, dest+"/shadow"); err == nil {
		t.Error("the link pointing out of the copy was placed")
	}

	// A copy that isn't there fails rather than placing nothing.
	if _, err := PlaceCopy.Call(ctx, c, PlaceCopyInput{From: copyRoot + "/gone", To: dest}, agent.CallOptions{}); err == nil {
		t.Error("placing a missing copy succeeded")
	}
}

// The same on the Linux adapters, over a machine root in a temporary
// directory: the files belong to the user running the test, whom the
// machine's /etc/passwd calls root.
func TestPlaceCopyOnLinux(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	uid, gid := os.Getuid(), os.Getgid()
	hostFile(t, root, "/etc/passwd", fmt.Sprintf("root:x:%d:%d:root:/root:/bin/bash\n", uid, gid), 0o644)
	hostFile(t, root, "/etc/group", fmt.Sprintf("root:x:%d:\n", gid), 0o644)
	hostFile(t, root, copyRoot+"/acme/site/index.php", "<?php echo 'copy';\n", 0o640)
	hostFile(t, root, copyRoot+"/acme/site/assets/app.css", "body{}\n", 0o644)
	if err := os.Symlink("site", filepath.Join(root, copyRoot, "acme/current")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../../../../../etc/passwd", filepath.Join(root, copyRoot, "acme/passwd")); err != nil {
		t.Fatal(err)
	}
	dest := "/srv/racksail/accounts/acme"
	hostFile(t, root, dest+"/site/index.php", "stale", 0o600)
	c := agent.NewLocal(linux.NewWith(linux.Options{Root: root}), nil)

	res, err := PlaceCopy.Call(ctx, c, PlaceCopyInput{From: copyRoot + "/acme", To: dest}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Files != 3 || res.Skipped != 1 {
		t.Errorf("placed = %+v, want 2 files and a link, one link left out", res)
	}
	host := func(p string) string { return filepath.Join(root, filepath.FromSlash(p)) }
	got, err := os.ReadFile(host(dest + "/site/index.php"))
	if err != nil || string(got) != "<?php echo 'copy';\n" {
		t.Errorf("index.php = %q, %v", got, err)
	}
	if info, err := os.Stat(host(dest + "/site/index.php")); err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("index.php = %v, %v; want mode 0640", info, err)
	}
	if target, err := os.Readlink(host(dest + "/current")); err != nil || target != "site" {
		t.Errorf("current = %q, %v", target, err)
	}
	if _, err := os.Lstat(host(dest + "/passwd")); err == nil {
		t.Error("the link pointing out of the copy was placed")
	}
	// What is placed comes from the copy, never through a link in it.
	if err := os.Symlink("/etc", filepath.Join(root, copyRoot, "etc")); err != nil {
		t.Fatal(err)
	}
	if _, err := PlaceCopy.Call(ctx, c, PlaceCopyInput{From: copyRoot + "/etc", To: "/srv/racksail/accounts/etc"}, agent.CallOptions{}); err == nil {
		t.Error("placing through a link in the copies succeeded")
	}
}

func mkdirs(t *testing.T, files system.Files, dir string, owner system.Owner) {
	t.Helper()
	if err := ensureDirs(context.Background(), files, filepath.Dir(dir)); err != nil {
		t.Fatal(err)
	}
	if err := files.Mkdir(context.Background(), dir, 0o755, owner); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, files system.Files, p, content string, perm fs.FileMode, owner system.Owner) {
	t.Helper()
	if err := files.WriteFile(context.Background(), p, []byte(content), perm, owner); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, files system.Files, p string) string {
	t.Helper()
	b, err := files.ReadFile(context.Background(), p, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// hostFile writes a file of a machine root, making the folders on the way.
func hostFile(t *testing.T, root, p, content string, mode os.FileMode) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(full, mode); err != nil {
		t.Fatal(err)
	}
}
