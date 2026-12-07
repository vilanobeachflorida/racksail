package remote_test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/linux"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote/remotetest"
)

// A mounted disk is the old server's, whose links point where its owner
// chose: none on the way from where disks are mounted to the directory a
// source is read from is followed, so a link to /etc doesn't have the
// agent list, read or copy it as root. The simulated files follow links on
// the way to a tree, as opening one does on a server.
func TestMountedSourcesFollowNoLinkToTheirDirectory(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	files := env.Machine.Backend().Files
	for _, dir := range []string{"/mnt", "/mnt/olddisk", "/mnt/olddisk/www", "/etc", "/etc/ssh"} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
			t.Fatal(err)
		}
	}
	for p, body := range map[string]string{"/etc/shadow": "root:$6$secret", "/etc/ssh/ssh_host_ed25519_key": "PRIVATE", "/mnt/olddisk/www/index.html": "<h1>Old</h1>"} {
		if err := files.WriteFile(ctx, p, []byte(body), 0o600, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"/mnt/olddisk/home": "/etc", "/mnt/olddisk/up": "../../etc", "/mnt/linked": "/etc"} {
		if err := files.Symlink(ctx, target, link); err != nil {
			t.Fatal(err)
		}
	}
	stage(t, env, ".keep", nil)
	opts := agent.CallOptions{Owner: migID}
	for _, root := range []string{"/mnt/olddisk/home", "/mnt/olddisk/up", "/mnt/olddisk/home/ssh", "/mnt/linked"} {
		if out, err := remote.ListMounted.Call(ctx, env.Agent, remote.ListMountedInput{Root: root}, opts); err == nil {
			t.Errorf("listing %s followed a link: %+v", root, out.Entries)
		}
		if out, err := remote.ReadMounted.Call(ctx, env.Agent, remote.ReadMountedInput{Root: root, Names: []string{"shadow", "ssh_host_ed25519_key"}}, opts); err == nil {
			t.Errorf("reading %s followed a link: %q", root, out.Files)
		}
		dest := remote.StagingDir(migID) + "/old" + path.Base(root)
		in := remote.CopyMountedInput{Root: root, Dest: dest, Directory: true, MaxBytes: 1 << 20}
		if _, err := remote.CopyMountedPath(ctx, env.Agent, migID, in); err == nil {
			t.Errorf("copying %s followed a link", root)
		}
		if _, err := files.Stat(ctx, dest+"/shadow"); err == nil {
			t.Errorf("copying %s brought /etc/shadow", root)
		}
	}
	// The disk's own directories are read as before.
	out, err := remote.ListMounted.Call(ctx, env.Agent, remote.ListMountedInput{Root: "/mnt/olddisk/www"}, opts)
	if err != nil || len(out.Entries) != 1 || out.Entries[0].Name != "index.html" {
		t.Errorf("listing the disk's own directory = %+v %v", out.Entries, err)
	}
}

// The same holds on the Linux adapters, over a machine root in a temporary
// directory, where opening a path follows the links on it unless each part
// is opened on its own.
func TestMountedSourcesFollowNoLinkOnLinux(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	host := func(p string) string { return filepath.Join(root, filepath.FromSlash(p)) }
	for p, body := range map[string]string{"/etc/shadow": "root:$6$secret", "/mnt/olddisk/www/index.html": "<h1>Old</h1>"} {
		if err := os.MkdirAll(filepath.Dir(host(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(host(p), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Relative targets stay inside the temporary root, as /etc would be on
	// a server.
	for link, target := range map[string]string{"/mnt/olddisk/home": "../../etc", "/mnt/linked": "../etc"} {
		if err := os.Symlink(target, host(link)); err != nil {
			t.Fatal(err)
		}
	}
	client := agent.NewLocal(linux.NewWith(linux.Options{Root: root}), nil)
	opts := agent.CallOptions{Owner: migID}
	for _, dir := range []string{"/mnt/olddisk/home", "/mnt/linked"} {
		if out, err := remote.ListMounted.Call(ctx, client, remote.ListMountedInput{Root: dir}, opts); err == nil {
			t.Errorf("listing %s followed a link: %+v", dir, out.Entries)
		}
		if out, err := remote.ReadMounted.Call(ctx, client, remote.ReadMountedInput{Root: dir, Names: []string{"shadow"}}, opts); err == nil || len(out.Files) > 0 {
			t.Errorf("reading %s followed a link: %q %v", dir, out.Files, err)
		}
		in := remote.CopyMountedInput{Root: dir, Dest: remote.StagingDir(migID) + "/old/home", Directory: true, MaxBytes: 1 << 20}
		if _, err := remote.CopyMountedPath(ctx, client, migID, in); err == nil {
			t.Errorf("copying %s followed a link", dir)
		}
	}
	out, err := remote.ReadMounted.Call(ctx, client, remote.ReadMountedInput{Root: "/mnt/olddisk/www", Names: []string{"index.html"}}, opts)
	if err != nil || string(out.Files["index.html"]) != "<h1>Old</h1>" {
		t.Errorf("reading the disk's own file = %q %v", out.Files, err)
	}
}

// A migration's staging directory is opened following no link below where
// every migration's is, as everything else in it is: one replaced by a
// link to /root has the agent list, check or take out nothing there.
func TestStagingDirectoriesFollowNoLink(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	files := env.Machine.Backend().Files
	elsewhere := "/root/elsewhere"
	for _, dir := range append(parents(remote.StagingRoot), "/root", elsewhere, elsewhere+"/.upload") {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
			t.Fatal(err)
		}
	}
	archive := tarOf(t, entry{name: "manifest.json", body: `{"account":"acme"}`})
	for p, body := range map[string][]byte{elsewhere + "/backup.tar": archive, elsewhere + "/.upload/" + remote.PartName(0): archive} {
		if err := files.WriteFile(ctx, p, body, 0o600, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := files.Symlink(ctx, elsewhere, remote.StagingDir(migID)); err != nil {
		t.Fatal(err)
	}
	opts := agent.CallOptions{Owner: migID}
	ref := remote.ArchiveRef{Path: remote.StagingDir(migID) + "/backup.tar"}
	if out, err := remote.ListArchive.Call(ctx, env.Agent, remote.ListArchiveInput{Archive: ref}, opts); err == nil {
		t.Errorf("listing an archive followed the link: %+v", out.Entries)
	}
	extract := remote.ExtractInput{Archive: ref, MaxBytes: 1 << 20, Members: []remote.ExtractMember{{Path: "manifest.json", Dest: remote.StagingDir(migID) + "/manifest.json"}}}
	if _, err := remote.Extract.Call(ctx, env.Agent, extract, opts); err == nil {
		t.Error("taking out of an archive followed the link")
	}
	if _, err := files.Stat(ctx, elsewhere+"/manifest.json"); err == nil {
		t.Error("taking out of an archive wrote through the link")
	}
	check := remote.CheckUploadInput{Dir: remote.UploadDir(migID), SizeBytes: int64(len(archive))}
	if out, err := remote.CheckUpload.Call(ctx, env.Agent, check, opts); err == nil {
		t.Errorf("checking an upload followed the link: %+v", out)
	}
	if err := remote.WriteFile(ctx, env.Agent, migID, remote.StagingDir(migID)+"/acme/chain.pem", []byte("chain")); err == nil {
		t.Error("writing a file followed the link")
	}
	if _, err := files.Stat(ctx, elsewhere+"/acme"); err == nil {
		t.Error("writing a file wrote through the link")
	}
}

// A file a source worked out is written whole into the staging directory
// as the migration's user, with the directories above it, replacing what
// was there; a file elsewhere, or larger than such a file is, isn't.
func TestWriteStaged(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	files := env.Machine.Backend().Files
	for _, dir := range parents(remote.StagingRoot) {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
			t.Fatal(err)
		}
	}
	dest := remote.StagingDir(migID) + "/acme/certificate/example.com.pem"
	for _, data := range []string{"first", "second"} {
		if err := remote.WriteFile(ctx, env.Agent, migID, dest, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := files.ReadFile(ctx, dest, 1<<20)
	if err != nil || string(got) != "second" {
		t.Fatalf("the file written: %q %v", got, err)
	}
	for _, p := range []string{dest, path.Dir(dest), remote.StagingDir(migID)} {
		info, err := files.Stat(ctx, p)
		if err != nil || info.Owner != remote.User || info.Mode.Perm()&0o077 != 0 {
			t.Errorf("%s: %+v %v", p, info, err)
		}
	}
	for name, in := range map[string]remote.WriteStagedInput{
		"outside the staging directory":   {Dest: "/etc/racksail.pem", Data: []byte("x")},
		"in place of a staging directory": {Dest: remote.StagingDir(migID), Data: []byte("x")},
		"larger than a written file is":   {Dest: dest, Data: make([]byte, remote.MaxWriteBytes+1)},
	} {
		if _, err := remote.WriteStaged.Call(ctx, env.Agent, in, agent.CallOptions{Owner: migID}); err == nil {
			t.Errorf("a file %s was written", name)
		}
	}
}

// A copy gives what it makes the permissions the disk has, as rsync's
// copies keep them, so an app whose user doesn't own a directory, as one
// Docker made root's holding files of 99:100, can still enter it once the
// owners are kept: without set-ID and sticky bits, and always open to its
// owner, the migration's user until then, who copies again. A copy again
// brings the permissions of what an earlier copy made, and of what didn't
// change, up to the disk's.
func TestCopyMountedKeepsPermissions(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	files := env.Machine.Backend().Files
	root := "/mnt/olddisk"
	for _, d := range []struct {
		path string
		perm fs.FileMode
	}{
		{"/mnt", 0o755}, {root, 0o755}, {root + "/appdata", 0o777}, {root + "/appdata/plex", 0o755},
		{root + "/appdata/plex/Library", 0o750}, {root + "/appdata/plex/keys", 0o500}, {root + "/appdata/plex/tmp", 0o777 | fs.ModeSticky},
	} {
		if err := files.Mkdir(ctx, d.path, d.perm, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
			t.Fatal(err)
		}
	}
	for p, perm := range map[string]fs.FileMode{"plex/Preferences.xml": 0o644, "plex/Library/db": 0o664, "plex/keys/server.key": 0o400} {
		if err := files.WriteFile(ctx, root+"/appdata/"+p, []byte("data"), perm, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	stage(t, env, ".keep", nil)
	dest := remote.StagingDir(migID) + "/plex/files"
	// What a copy before kept no permissions of was made 0700.
	for _, d := range []string{path.Dir(dest), dest, dest + "/Library"} {
		if err := files.Mkdir(ctx, d, 0o700, system.Owner{User: remote.User}); err != nil {
			t.Fatal(err)
		}
	}
	modes := func(want map[string]fs.FileMode) {
		t.Helper()
		for p, perm := range want {
			info, err := files.Stat(ctx, path.Join(dest, p))
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode &^ fs.ModeType; got != perm {
				t.Errorf("%s has the mode %v, want %v", p, got, perm)
			}
		}
	}
	in := remote.CopyMountedInput{Root: root, Path: "appdata/plex", Dest: dest, Directory: true, MaxBytes: 1 << 20}
	if _, err := remote.CopyMountedPath(ctx, env.Agent, migID, in); err != nil {
		t.Fatal(err)
	}
	modes(map[string]fs.FileMode{".": 0o755, "Library": 0o750, "keys": 0o700, "tmp": 0o777, "Preferences.xml": 0o644, "Library/db": 0o664, "keys/server.key": 0o600})

	for p, perm := range map[string]fs.FileMode{"appdata/plex": 0o711, "appdata/plex/Library": 0o770, "appdata/plex/Preferences.xml": 0o640} {
		if err := files.Chmod(ctx, root+"/"+p, perm); err != nil {
			t.Fatal(err)
		}
	}
	stats, err := remote.CopyMountedPath(ctx, env.Agent, migID, in)
	if err != nil || stats.Copied != 0 {
		t.Fatalf("a copy again of what only changed permissions: %+v %v", stats, err)
	}
	modes(map[string]fs.FileMode{".": 0o711, "Library": 0o770, "Preferences.xml": 0o640, "Library/db": 0o664})
}

// A copy from a disk is held to the room it has, however large: a room of
// many TiB holds it to that alone, a copy again of files that changed
// counts the copies they replace and the files it removes as given back,
// and files that really add to the disk stop the copy once the room is
// used, before the file that would take it past.
func TestCopyMountedHoldsToTheRoom(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	files := env.Machine.Backend().Files
	root := "/mnt/olddisk"
	for _, d := range []string{"/mnt", root, root + "/media"} {
		if err := files.Mkdir(ctx, d, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
			t.Fatal(err)
		}
	}
	fill := func(name string, c byte, size int) {
		t.Helper()
		if err := files.WriteFile(ctx, root+"/media/"+name, bytes.Repeat([]byte{c}, size), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"a.mkv", "b.mkv", "c.mkv", "d.mkv"} {
		fill(name, 'a', 4000)
	}
	stage(t, env, ".keep", nil)
	dest := remote.StagingDir(migID) + "/media/files"
	in := remote.CopyMountedInput{Root: root, Path: "media", Dest: dest, Directory: true, MaxBytes: 12 << 40}
	if st, err := remote.CopyMountedPath(ctx, env.Agent, migID, in); err != nil || st.Copied != 4 {
		t.Fatalf("a copy with 12 TiB of room: %+v %v", st, err)
	}
	for _, name := range []string{"a.mkv", "b.mkv", "c.mkv", "d.mkv"} {
		fill(name, 'b', 3900)
	}
	if err := files.Remove(ctx, root+"/media/d.mkv"); err != nil {
		t.Fatal(err)
	}
	in.MaxBytes = 5000
	if st, err := remote.CopyMountedPath(ctx, env.Agent, migID, in); err != nil || st.Copied != 3 {
		t.Fatalf("a copy again of three changed files in the room of one: %+v %v", st, err)
	}
	if _, err := files.Stat(ctx, dest+"/d.mkv"); err == nil {
		t.Error("the file the disk no longer has stayed")
	}
	fill("e.mkv", 'e', 3000)
	fill("f.mkv", 'f', 3000)
	if _, err := remote.CopyMountedPath(ctx, env.Agent, migID, in); err == nil || !strings.Contains(err.Error(), "more than the room") {
		t.Errorf("two new files past the room: %v", err)
	}
	in.MaxBytes = remote.MaxCopyBytes + 1
	if err := in.Validate(); err == nil {
		t.Error("a copy with more room than any disk has was valid")
	}
}

// A listing says whether a filesystem is mounted at the directory listed,
// which an empty folder where a disk didn't mount isn't.
func TestListMountedSaysWhatIsMounted(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	files := env.Machine.Backend().Files
	for _, d := range []string{"/mnt", "/mnt/racksail", "/mnt/racksail/disk1", "/mnt/racksail/disk2", "/mnt/racksail/disk2/media"} {
		if err := files.Mkdir(ctx, d, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) && !errors.Is(err, fs.ErrExist) {
			t.Fatal(err)
		}
	}
	if err := env.Machine.Backend().Mounts.Mount(ctx, system.Mount{Source: "disk2", Target: "/mnt/racksail/disk2", FSType: "xfs"}); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]bool{"/mnt/racksail/disk1": false, "/mnt/racksail/disk2": true} {
		mnt, err := remote.OpenMounted(ctx, env.Agent, migID, dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, mounted, err := mnt.ListTop(ctx); err != nil || mounted != want {
			t.Errorf("%s: mounted %v, %v", dir, mounted, err)
		}
	}
	out, err := remote.ListMounted.Call(ctx, env.Agent, remote.ListMountedInput{Root: "/mnt/racksail/disk2", Path: "media"}, agent.CallOptions{Owner: migID})
	if err != nil || out.MountPoint {
		t.Errorf("a folder of what is mounted: %+v %v", out, err)
	}
}
