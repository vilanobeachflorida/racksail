package cluster

import (
	"context"
	"path"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// simServer is a simulated server with an account's user, and its agent.
func simServer(t *testing.T, name string) (*sim.Machine, *agent.Local) {
	t.Helper()
	ctx := context.Background()
	m := sim.New(sim.Options{Hostname: name})
	uid := system.AccountUIDMin + 1
	if err := m.Backend().Users.CreateGroup(ctx, system.Group{Name: "acme", GID: uid}); err != nil {
		t.Fatal(err)
	}
	if err := m.Backend().Users.CreateUser(ctx, system.User{Name: "acme", UID: uid, GID: uid, Home: "/srv/racksail/accounts/acme", Shell: "/usr/sbin/nologin"}); err != nil {
		t.Fatal(err)
	}
	return m, agent.NewLocal(m.Backend(), nil)
}

// A move copies an account's directories to the new server as archives,
// as often as asked, and the cutover unpacks the last copy where the
// account's files go, owned by the account, over what the earlier copy
// put there.
func TestCopyAndPlacePaths(t *testing.T) {
	ctx := context.Background()
	fromMachine, from := simServer(t, "web1")
	toMachine, to := simServer(t, "web2")
	files := fromMachine.Backend().Files
	acme := system.Owner{User: "acme", Group: "acme"}
	site := "/srv/racksail/accounts/acme"
	mkdirs(t, files, site, acme)
	if err := files.Mkdir(ctx, site+"/public", 0o755, acme); err != nil {
		t.Fatal(err)
	}
	write(t, files, site+"/public/index.php", "<?php echo 'v1';\n", 0o640, acme)
	paths := []string{site, "/srv/racksail/accounts/missing"}
	move := store.ID("move_01k70000000000000000000001")
	staging := path.Join(DataDir, "moves", string(move))

	sent, err := copyPaths(ctx, from, to, paths, staging, move)
	if err != nil {
		t.Fatal(err)
	}
	if sent == 0 {
		t.Error("the first copy sent nothing")
	}
	dest := toMachine.Backend().Files
	if _, err := dest.Stat(ctx, path.Join(staging, archiveName(0))); err != nil {
		t.Fatalf("the archive isn't on the new server: %v", err)
	}
	if _, err := dest.Stat(ctx, path.Join(staging, archiveName(1))); err == nil {
		t.Error("a path that isn't there was copied")
	}
	// The archive made on the old server for the copy doesn't stay there.
	left, err := files.ReadDir(ctx, "/srv/racksail/accounts")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range left {
		if path.Base(f.Path) != "acme" {
			t.Errorf("%s was left on the old server", f.Path)
		}
	}

	// The account keeps changing until the cutover, which copies again.
	write(t, files, site+"/public/index.php", "<?php echo 'v2';\n", 0o640, acme)
	write(t, files, site+"/public/new.txt", "added\n", 0o644, acme)
	if _, err := copyPaths(ctx, from, to, paths, staging, move); err != nil {
		t.Fatal(err)
	}
	if err := placePaths(ctx, from, to, paths, staging, move); err != nil {
		t.Fatal(err)
	}
	if got := read(t, dest, site+"/public/index.php"); got != "<?php echo 'v2';\n" {
		t.Errorf("index.php on the new server = %q", got)
	}
	if got := read(t, dest, site+"/public/new.txt"); got != "added\n" {
		t.Errorf("new.txt on the new server = %q", got)
	}
	info, err := dest.Stat(ctx, site+"/public/index.php")
	if err != nil || info.Owner != "acme" {
		t.Errorf("index.php on the new server = %+v, %v; want acme's", info, err)
	}
}

// Only a path that is a subvolume of its own, with none inside it, goes as
// a snapshot: a snapshot of anything else would leave out what nested
// subvolumes hold, or take along what isn't the account's.
func TestOwnSubvolumes(t *testing.T) {
	ctx := context.Background()
	machine, client := simServer(t, "web1")
	b := machine.Backend()
	accounts := "/srv/racksail/accounts"
	for _, p := range []string{accounts + "/own", accounts + "/nested", accounts + "/nested/apps"} {
		if err := b.Btrfs.CreateSubvolume(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	mkdirs(t, b.Files, accounts+"/plain", system.Owner{})
	got := ownSubvolumes(ctx, client, []string{accounts + "/own", accounts + "/nested", accounts + "/plain", accounts + "/missing"})
	if len(got) != 1 || got[0] != accounts+"/own" {
		t.Errorf("ownSubvolumes = %q, want only %s", got, accounts+"/own")
	}
}

// What runs beside an account's files follows it to its server, its
// hosting among them; what the panel serves for every account stays, as do
// the archives and restores backups make there.
func TestFollowsAccount(t *testing.T) {
	for kind, want := range map[string]bool{
		"web.site": true, "apps.app": true, "containers.app": true, "hosting.customer": true, "monitoring.site_analytics": true,
		"files.sftp_user": true, "files.shell": true, "core.installation": true,
		"core.server_installation": false, "hosting.plan": false, "dns.zone": false, "mail.domain": false, "databases.database": false, "core.account": false,
		"backups.archive": false, "backups.restore": false,
	} {
		if got := followsAccount(kind); got != want {
			t.Errorf("followsAccount(%q) = %v", kind, got)
		}
	}
}
