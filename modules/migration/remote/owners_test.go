package remote_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"testing/fstest"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/linux"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote/remotetest"
)

// ownersOf reads the numeric owners of what is at p, a link itself.
func ownersOf(t *testing.T, env *remotetest.Env, p string) [2]int {
	t.Helper()
	info, err := env.Machine.Backend().Files.Stat(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	return [2]int{info.UID, info.GID}
}

// migrationUser is the migration's own user's IDs.
func migrationUser(t *testing.T, env *remotetest.Env) [2]int {
	t.Helper()
	u, err := env.Machine.Backend().Users.LookupUser(context.Background(), remote.User)
	if err != nil {
		t.Fatal(err)
	}
	return [2]int{u.UID, u.GID}
}

// mkdirs makes a directory of this server's with those it is in.
func mkdirs(t *testing.T, env *remotetest.Env, dir string) {
	t.Helper()
	for _, d := range parents(dir) {
		if err := env.Machine.Backend().Files.Mkdir(context.Background(), d, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
			t.Fatal(err)
		}
	}
}

// An app's data copied over SSH gets the owners find lists on the source,
// root's included, never through a link the copy has where the source has
// a directory: the link is given them itself, and what is behind it, out
// of the staging directory, stays as it was. Given back to the migration's
// user, the copy can be copied again.
func TestKeepOwnersOverSSH(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	// The simulated source numbers its owners other than root from 1000,
	// in the order of their names: nobody is 1000 and plex 1001.
	fixture := fstest.MapFS{
		"source.json": {Data: []byte(`{"hostname": "tower", "hostKeySeed": "owners host key", "passwords": {"root": "pw"},
			"owners": {"/mnt/user/appdata/plex": "nobody", "/mnt/user/appdata/plex/Library": "plex", "/mnt/user/appdata/plex/Library/plex.pid": "root"}}`)},
		"files/mnt/user/appdata/plex/Preferences.xml":     {Data: []byte("<Preferences/>")},
		"files/mnt/user/appdata/plex/Library/db/plex.db":  {Data: []byte("rows")},
		"files/mnt/user/appdata/plex/Library/plex.pid":    {Data: []byte("42")},
		"files/mnt/user/appdata/plex/Cache/thumbs/a.jpg":  {Data: []byte("jpeg")},
		"files/mnt/user/appdata/plex/Cache/thumbs/b.jpg":  {Data: []byte("jpeg")},
		"files/mnt/user/appdata/plex/Cache/transcode.log": {Data: []byte("log")},
	}
	src := remotetest.Serve(t, "192.0.2.164", fixture, nil)
	mkdirs(t, env, remote.StagingRoot)
	s := env.Dial(t, src, migID)
	dest := remote.StagingDir(migID) + "/server/app/plex/config"
	if _, err := s.Pull(ctx, "", "/mnt/user/appdata/plex", dest, true, []string{"Cache"}, 0, 1<<20); err != nil {
		t.Fatal(err)
	}
	mig := migrationUser(t, env)
	if got := ownersOf(t, env, dest+"/Library/db/plex.db"); got != mig {
		t.Fatalf("the copy is %v's, not the migration user's", got)
	}
	// Where the source has Cache the copy has a link to a directory of
	// root's, which the source's listing of what is below Cache would
	// otherwise give to nobody.
	outside := "/root/outside"
	mkdirs(t, env, outside+"/thumbs")
	files := env.Machine.Backend().Files
	if err := files.WriteFile(ctx, outside+"/thumbs/a.jpg", []byte("root's"), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := files.Symlink(ctx, outside, dest+"/Cache"); err != nil {
		t.Fatal(err)
	}
	stats, err := s.KeepOwners(ctx, "/mnt/user/appdata/plex", dest)
	if err != nil {
		t.Fatal(err)
	}
	// The directory, Preferences.xml, Library, db, plex.db, plex.pid and
	// the link Cache are given owners; thumbs and the three files below
	// Cache are reached only through the link.
	if stats.Set != 7 || stats.Skipped != 4 || stats.Refused != 0 || stats.Missing != 0 {
		t.Errorf("stats = %+v", stats)
	}
	for p, want := range map[string][2]int{
		"": {1000, 1000}, "/Preferences.xml": {1000, 1000}, "/Library": {1001, 1001}, "/Library/db": {1001, 1001},
		"/Library/db/plex.db": {1001, 1001}, "/Library/plex.pid": {0, 0}, "/Cache": {1000, 1000},
	} {
		if got := ownersOf(t, env, dest+p); got != want {
			t.Errorf("%s is %v's, not %v's", dest+p, got, want)
		}
	}
	for _, p := range []string{outside, outside + "/thumbs", outside + "/thumbs/a.jpg"} {
		if got := ownersOf(t, env, p); got != [2]int{0, 0} {
			t.Errorf("%s, behind the link, became %v's", p, got)
		}
	}

	// The database changed on the server: a copy again is refused where
	// the owners kept keep the migration's user out, as rsync is, until
	// the copy is given back to it.
	fixture["files/mnt/user/appdata/plex/Library/db/plex.db-wal"] = &fstest.MapFile{Data: []byte("more rows")}
	if _, err := s.Pull(ctx, "", "/mnt/user/appdata/plex", dest, true, []string{"Cache"}, 0, 1<<20); err == nil {
		t.Error("rsync wrote into a directory of plex's")
	}
	stats, err = remote.Reclaim(ctx, env.Agent, migID, dest)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Set != 7 {
		t.Errorf("given back %+v", stats)
	}
	for _, p := range []string{"", "/Library", "/Library/db/plex.db", "/Library/plex.pid", "/Cache"} {
		if got := ownersOf(t, env, dest+p); got != mig {
			t.Errorf("%s is %v's once given back", dest+p, got)
		}
	}
	if got := ownersOf(t, env, outside+"/thumbs/a.jpg"); got != [2]int{0, 0} {
		t.Errorf("giving the copy back followed its link to %v", got)
	}
	if _, err := s.Pull(ctx, "", "/mnt/user/appdata/plex", dest, true, []string{"Cache"}, 0, 1<<20); err != nil {
		t.Errorf("a copy again of what was given back: %v", err)
	}
	if got, err := files.ReadFile(ctx, dest+"/Library/db/plex.db-wal", 1<<10); err != nil || string(got) != "more rows" {
		t.Errorf("the change came over as %q: %v", got, err)
	}
	// A copy not made yet is nothing to give back.
	if stats, err := remote.Reclaim(ctx, env.Agent, migID, remote.StagingDir(migID)+"/server/app/pihole/config"); err != nil || stats.Set != 0 {
		t.Errorf("giving back a copy not made: %+v %v", stats, err)
	}

	// A file copied alone is given its own owners.
	file := remote.StagingDir(migID) + "/server/app/plex/pid"
	if _, err := s.PullFile(ctx, "", "/mnt/user/appdata/plex/Library/db/plex.db", file, 0, 1<<20); err != nil {
		t.Fatal(err)
	}
	if stats, err := s.KeepOwners(ctx, "/mnt/user/appdata/plex/Library/db/plex.db", file); err != nil || stats.Set != 1 || ownersOf(t, env, file) != [2]int{1001, 1001} {
		t.Errorf("the file alone: %+v %v, %v's", stats, err, ownersOf(t, env, file))
	}
	// find lists a directory from its path with a slash after it, as rsync
	// copies it, through a link to it too, and a file from its own path.
	for _, from := range []string{"/mnt/user/appdata/plex/", "/mnt/user/appdata/plex/Library/db/plex.db"} {
		if !slices.ContainsFunc(src.Sim.Ran(), func(argv []string) bool {
			return slices.Equal(argv, []string{"/usr/bin/find", from, "-printf", `%U %G %P\0`})
		}) {
			t.Errorf("no find listed %s: %q", from, src.Sim.Ran())
		}
	}
}

// Data copied from a disk mounted here gets the owners its files have on
// the disk, a link's own included, but those this server keeps for itself,
// which stay the migration user's and are named.
func TestKeepOwnersFromMounted(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	b := env.Machine.Backend()
	files := b.Files
	// A system user and a group with a name the system keeps, above 1000,
	// and a person's own user.
	for _, u := range []system.User{{Name: "backupd", UID: 1500, System: true}, {Name: "alice", UID: 1600}} {
		if err := b.Users.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Users.CreateGroup(ctx, system.Group{Name: "docker", GID: 1700}); err != nil {
		t.Fatal(err)
	}
	root := "/mnt/olddisk"
	data := root + "/appdata/plex"
	mkdirs(t, env, data+"/Library/db")
	mkdirs(t, env, data+"/run")
	for _, p := range []string{"Preferences.xml", "Library/db/plex.db", "Library/plex.pid", "run/a", "run/b", "run/c", "run/d", "run/e", "run/f", "run/g", "run/h"} {
		if err := files.WriteFile(ctx, data+"/"+p, []byte(p), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := files.Symlink(ctx, "Library/db", data+"/current"); err != nil {
		t.Fatal(err)
	}
	disk, err := files.OpenTree(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()
	owners := disk.(system.TreeOwners)
	racksail, err := b.Users.LookupUser(ctx, "racksail")
	if err != nil {
		t.Fatal(err)
	}
	onDisk := map[string][2]int{
		"": {99, 100}, "Preferences.xml": {99, 100}, "Library": {99, 100}, "Library/db": {1600, 1600}, "Library/db/plex.db": {1600, 1600},
		"Library/plex.pid": {0, 0}, "current": {1600, 100}, "run": {99, 100}, "run/g": {1900, 1600},
		// Owners this server keeps for itself.
		"run/a": {racksail.UID, racksail.GID}, "run/b": {99, 27}, "run/c": {20001, 20001}, "run/d": {65534, 65534},
		"run/e": {60001, 100}, "run/f": {1500, 100}, "run/h": {99, 1700},
	}
	for p, ids := range onDisk {
		if err := owners.SetOwnerIDs(path.Join("appdata/plex", p), ids[0], ids[1]); err != nil {
			t.Fatal(err)
		}
	}
	stage(t, env, ".keep", nil)
	dest := remote.StagingDir(migID) + "/server/app/plex/config"
	if _, err := remote.CopyMountedPath(ctx, env.Agent, migID, remote.CopyMountedInput{Root: root, Path: "appdata/plex", Dest: dest, Directory: true, MaxBytes: 1 << 20}); err != nil {
		t.Fatal(err)
	}
	mig := migrationUser(t, env)
	if got := ownersOf(t, env, dest+"/Library/db/plex.db"); got != mig {
		t.Fatalf("the copy is %v's, not the migration user's", got)
	}
	stats, err := remote.KeepMountedOwners(ctx, env.Agent, migID, root, "appdata/plex", dest)
	if err != nil {
		t.Fatal(err)
	}
	refused := []string{"run/a", "run/b", "run/c", "run/d", "run/e", "run/f", "run/h"}
	if stats.Set != int64(len(onDisk)-len(refused)) || stats.Refused != int64(len(refused)) || stats.Skipped != 0 || stats.Missing != 0 {
		t.Errorf("stats = %+v", stats)
	}
	for p, ids := range onDisk {
		want := ids
		if slices.Contains(refused, p) {
			want = mig
		}
		if got := ownersOf(t, env, path.Join(dest, p)); got != want {
			t.Errorf("%s is %v's, not %v's", path.Join(dest, p), got, want)
		}
	}
	for _, owner := range []string{"990:990", "99:27", "20001:20001", "65534:65534", "60001:100", "1500:100", "99:1700"} {
		if !slices.Contains(stats.RefusedOwners, owner) {
			t.Errorf("the owners refused %v don't name %s", stats.RefusedOwners, owner)
		}
	}
	// The link's owners are its own: what it points at keeps alice's.
	if got := ownersOf(t, env, dest+"/Library/db"); got != [2]int{1600, 1600} {
		t.Errorf("the link's target became %v's", got)
	}

	// On the disk Preferences.xml became an account's user's, unchanged
	// otherwise, and a cache came that a copy again leaves out. The copy
	// left Preferences.xml as it was, with the owners the first kept,
	// which it now has the migration user's in place of, and the cache
	// isn't counted refused.
	if err := owners.SetOwnerIDs("appdata/plex/Preferences.xml", 20002, 20002); err != nil {
		t.Fatal(err)
	}
	mkdirs(t, env, data+"/cache")
	if err := files.WriteFile(ctx, data+"/cache/thumb.jpg", []byte("jpeg"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"cache", "cache/thumb.jpg"} {
		if err := owners.SetOwnerIDs(path.Join("appdata/plex", p), 20003, 20003); err != nil {
			t.Fatal(err)
		}
	}
	copied, err := remote.CopyMountedPath(ctx, env.Agent, migID, remote.CopyMountedInput{
		Root: root, Path: "appdata/plex", Dest: dest, Directory: true, Exclude: []string{"cache"}, MaxBytes: 1 << 20,
	})
	if err != nil || copied.Copied != 0 {
		t.Fatalf("copied again %+v: %v", copied, err)
	}
	if got := ownersOf(t, env, dest+"/Preferences.xml"); got != [2]int{99, 100} {
		t.Fatalf("the copy again rewrote Preferences.xml, now %v's", got)
	}
	stats, err = remote.KeepMountedOwners(ctx, env.Agent, migID, root, "appdata/plex", dest)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Set != int64(len(onDisk)-len(refused)-1) || stats.Refused != int64(len(refused)+1) || stats.Missing != 2 || stats.Skipped != 0 {
		t.Errorf("copied again: stats = %+v", stats)
	}
	if got := ownersOf(t, env, dest+"/Preferences.xml"); got != mig {
		t.Errorf("Preferences.xml, an account user's on the disk, is %v's", got)
	}
	if !slices.Contains(stats.RefusedOwners, "20002:20002") || slices.Contains(stats.RefusedOwners, "20003:20003") {
		t.Errorf("the owners refused are %v", stats.RefusedOwners)
	}
}

// The owners are read over SSH or from a mounted disk, of what a copy
// wrote into a migration's staging directory.
func TestKeepOwnersInputs(t *testing.T) {
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.165", fstest.MapFS{
		"source.json": {Data: []byte(`{"hostname": "tower", "hostKeySeed": "owners inputs host key", "passwords": {"root": "pw"}}`)},
	}, nil)
	conn := &remote.Conn{Addr: src.Addr, User: "root", HostKey: src.HostKey, Fingerprint: src.Fingerprint, Password: "pw"}
	dest := remote.StagingDir(migID) + "/server/app/plex/config"
	if err := (remote.KeepOwnersInput{Dest: dest, Conn: conn, Source: "/mnt/user/appdata/plex"}).Validate(); err != nil {
		t.Errorf("a directory on the source: %v", err)
	}
	for _, in := range []remote.KeepOwnersInput{
		{Dest: "/etc", Conn: conn, Source: "/mnt/user/appdata/plex"},
		{Dest: dest, Conn: conn, Source: "mnt/user/appdata/plex"},
		{Dest: dest, Conn: conn, Source: "/mnt/user/../../etc"},
		{Dest: dest, Conn: conn, Source: "/mnt/user/app\ndata"},
		{Dest: dest, Conn: conn, Source: "/mnt/user/appdata", Root: "/mnt/olddisk"},
		{Dest: dest, Root: "/etc", Path: "shadow"},
		{Dest: dest, Root: "/mnt/olddisk", Path: "../../etc"},
		{Dest: dest, Root: "/mnt/olddisk", Path: "/etc"},
		{Dest: dest},
	} {
		if err := in.Validate(); err == nil {
			t.Errorf("%+v was valid", in)
		}
	}
	if err := (remote.ReclaimInput{Dest: "/srv/racksail"}).Validate(); err == nil {
		t.Error("a directory out of the staging directories may be given back")
	}
	if err := (remote.KeepOwnersInput{Dest: dest, Root: "/mnt/olddisk", Path: "appdata/plex"}).Validate(); err != nil {
		t.Errorf("a mounted disk's path: %v", err)
	}
	// Checked, nothing is read or given owners.
	if _, err := remote.KeepOwners.Call(context.Background(), env.Agent, remote.KeepOwnersInput{Dest: dest, Root: "/mnt/olddisk", Path: "appdata/plex"},
		agent.CallOptions{Owner: migID, Check: true}); err != nil {
		t.Errorf("checking what giving owners would do: %v", err)
	}
}

// The same holds on the Linux adapters, over a machine root in a temporary
// directory: the copy's directory, file and link get the owners the disk's
// files have, and where the copy has a link to a directory out of the
// staging directories in place of the disk's directory, nothing behind it
// is given owners.
func TestKeepOwnersOnLinux(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	host := func(p string) string { return filepath.Join(root, filepath.FromSlash(p)) }
	gidOf := func(p string) int {
		t.Helper()
		info, err := os.Lstat(host(p))
		if err != nil {
			t.Fatal(err)
		}
		return int(info.Sys().(*syscall.Stat_t).Gid)
	}
	dest := remote.StagingDir(migID) + "/server/app/plex/config"
	for p, body := range map[string]string{
		"/etc/passwd": "root:x:0:0:root:/root:/bin/bash\n", "/etc/group": "root:x:0:\nusers:x:100:\n",
		"/mnt/olddisk/appdata/plex/Preferences.xml": "<Preferences/>", "/mnt/olddisk/appdata/plex/Library/db/plex.db": "rows",
		dest + "/Preferences.xml": "<Preferences/>", "/etc/outside/db/plex.db": "root's",
	} {
		if err := os.MkdirAll(filepath.Dir(host(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(host(p), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := filepath.Rel(filepath.Dir(host(dest+"/Library")), host("/etc/outside"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, host(dest+"/Library")); err != nil {
		t.Fatal(err)
	}
	// The disk's files are in a group the copy isn't in, which a copy may
	// keep and the tests' user can give: any as root, otherwise one it is
	// in.
	uid, had := os.Getuid(), gidOf(dest+"/Preferences.xml")
	keepable := func(g int) bool { return g > 0 && g <= 100 || g >= 1000 && g < system.AccountUIDMin }
	gid := -1
	if uid == 0 {
		gid = 4242
	} else if groups, err := os.Getgroups(); err == nil {
		for _, g := range groups {
			if g != had && g != gidOf("/etc/outside/db/plex.db") && keepable(g) {
				gid = g
				break
			}
		}
	}
	if gid < 0 {
		t.Skip("the tests' user is in no group but its own that a copy may keep")
	}
	// A user ID from 100 to 999, as a workstation may give the tests' user,
	// is one packages are given here, which the copy refuses whoever has
	// it: what has it is given the migration's user, the tests' own then,
	// which needs no root.
	refused := uid >= 100 && uid < 1000 || uid >= system.AccountUIDMin
	mine := [2]int{4243, 4243}
	if refused {
		mine = [2]int{uid, had}
	}
	passwd := fmt.Sprintf("root:x:0:0:root:/root:/bin/bash\n%s:x:%d:%d::/nonexistent:/usr/sbin/nologin\n", remote.User, mine[0], mine[1])
	if err := os.WriteFile(host("/etc/passwd"), []byte(passwd), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"", "/Preferences.xml", "/Library", "/Library/db", "/Library/db/plex.db"} {
		if err := os.Lchown(host("/mnt/olddisk/appdata/plex"+p), uid, gid); err != nil {
			t.Fatal(err)
		}
	}
	client := agent.NewLocal(linux.NewWith(linux.Options{Root: root}), nil)
	stats, err := remote.KeepMountedOwners(ctx, client, migID, "/mnt/olddisk", "appdata/plex", dest)
	if err != nil {
		t.Fatal(err)
	}
	// The copy's directory, file and link are refused then, and what the
	// disk has below Library the copy reaches only through its link.
	switch {
	case refused && (stats.Set != 0 || stats.Refused != 3 || stats.Skipped != 2):
		t.Errorf("stats with the user ID %d refused = %+v", uid, stats)
	case !refused && (stats.Set != 3 || stats.Skipped != 2 || stats.Refused != 0):
		t.Errorf("stats = %+v", stats)
	}
	for _, p := range []string{dest, dest + "/Preferences.xml", dest + "/Library"} {
		if got := gidOf(p); (got == gid) == refused {
			t.Errorf("%s is in the group %d, with %d:%d refused: %v", p, got, uid, gid, refused)
		}
	}
	for _, p := range []string{"/etc/outside", "/etc/outside/db", "/etc/outside/db/plex.db"} {
		if got := gidOf(p); got == gid {
			t.Errorf("%s, behind the link, was given the owners", p)
		}
	}
}
