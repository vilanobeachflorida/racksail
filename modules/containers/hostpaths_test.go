package containers

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// mounting is a container of an engine that mounts one path of the server.
func mounting(e system.EngineRef, name, src string) EnsureContainerInput {
	return EnsureContainerInput{Engine: e, Name: name, Running: true, Spec: system.ContainerSpec{
		Name: name, Image: "nginx:1.27", Network: "none",
		Mounts: []system.ContainerMount{{Type: "bind", Source: src, Target: "/data"}},
	}}
}

// The server's apps run in an engine running as root, which mounts what
// it finds where a volume says: nothing in an account's directory, where
// the account could put a link to anywhere, is theirs to mount.
func TestServerAppsMountNoAccountsData(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	scope := accountOnServer(t, e, 20001)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	home := system.AccountDir(acct.Spec.Slug)
	for _, src := range []string{system.AccountsDir, home, path.Join(home, "public")} {
		err := refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, AppSpec{
			Name: "peek", Image: "alpine:3.20", Volumes: []AppVolume{{Type: VolumeHost, Source: src, Path: "/x"}},
		})})
		if !has(err, ErrPathInAccount) {
			t.Errorf("a server app mounting %s: %v", src, err)
		}
	}
	err = refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: StackKind.Name(), Scope: store.ServerScope(), Spec: spec(t, StackSpec{
		Name: "peek", Compose: "services:\n  web:\n    image: alpine:3.20\n    volumes: ['" + home + "/public:/x']\n",
	})})
	if !has(err, ErrPathInAccount) {
		t.Errorf("a server stack mounting the account's directory: %v", err)
	}
	// The agent refuses them too, whoever asks; an account's own engine
	// mounts its directory.
	for _, src := range []string{system.AccountsDir, home, path.Join(home, "public")} {
		if err := mounting(docker, "peek", src).Validate(); err == nil {
			t.Errorf("the server's engine was let mount %s", src)
		}
	}
	if err := mounting(system.EngineRef{Runtime: system.RuntimePodman, User: acct.Spec.Slug}, "notes", path.Join(home, "public")).Validate(); err != nil {
		t.Errorf("the account's engine mounting its own directory: %v", err)
	}

	// Nor does a server app mount an account's share.
	notes := create(t, e, shareKind, scope, shareSpec{Name: "notes"}, nil)
	err = refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, AppSpec{
		Name: "reader", Image: "alpine:3.20", Volumes: []AppVolume{{Type: VolumeShare, Share: notes, Path: "/notes"}},
	})})
	if !has(err, ErrNotAShare) {
		t.Errorf("a server app mounting an account's share: %v", err)
	}
}

// An engine mounts a path as it finds it each time the container starts,
// so the agent refuses one that is a link or passes through one, and, for
// the server's engine, one in a directory an account or its containers
// may change, where a link could take its place later.
func TestContainersMountNoLinks(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	b := e.Machine.Backend()
	// The server's engine runs, as an app has it.
	create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{Name: "web", Image: "nginx:1.27"}, nil)
	for _, u := range []system.User{
		{Name: "acme", UID: 20001, Home: system.AccountDir("acme")},
		// An ID the account's rootless containers run as.
		{Name: "acmesub", UID: system.AccountSubIDs(20001).Start + 33, Home: "/nonexistent"},
		// The user a server app's container runs as.
		{Name: "app", UID: 1000, Home: "/nonexistent"},
	} {
		u.Shell = "/usr/sbin/nologin"
		if err := b.Users.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{"/srv/racksail", serverAppsDir} {
		if err := b.Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	tools := path.Join(serverAppsDir, "tools")
	for _, d := range []struct {
		path  string
		perm  fs.FileMode
		owner system.Owner
	}{
		{tools, 0o755, system.Owner{}},
		{path.Join(tools, "data"), 0o755, system.Owner{}},
		{path.Join(tools, "acme"), 0o755, system.Owner{User: "acme"}},
		{path.Join(tools, "acme", "data"), 0o755, system.Owner{}},
		{path.Join(tools, "made"), 0o755, system.Owner{User: "acmesub"}},
		{path.Join(tools, "made", "data"), 0o755, system.Owner{}},
		{path.Join(tools, "shared"), 0o775, system.Owner{Group: "acme"}},
		{path.Join(tools, "shared", "data"), 0o755, system.Owner{}},
		{path.Join(tools, "app"), 0o755, system.Owner{User: "app"}},
		{path.Join(tools, "app", "data"), 0o755, system.Owner{User: "app"}},
	} {
		if err := b.Files.Mkdir(ctx, d.path, d.perm, d.owner); err != nil {
			t.Fatal(err)
		}
		if err := b.Files.Chmod(ctx, d.path, d.perm); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Files.Symlink(ctx, "/etc", path.Join(tools, "etc")); err != nil {
		t.Fatal(err)
	}
	for src, want := range map[string]string{
		path.Join(tools, "etc"):                 "symbolic link",
		path.Join(tools, "etc", "shadow"):       "symbolic link",
		path.Join(tools, "acme", "data"):        "may be changed by an account",
		path.Join(tools, "acme", "data", "x"):   "may be changed by an account",
		path.Join(tools, "made", "data"):        "may be changed by an account",
		path.Join(tools, "shared", "data"):      "may be changed by an account",
		path.Join(tools, "acme", "not-there"):   "may be changed by an account",
		path.Join(tools, "shared", "data", "y"): "may be changed by an account",
	} {
		_, err := EnsureContainer.Call(ctx, e.Agent, mounting(docker, "tools", src), agent.CallOptions{})
		if !errors.Is(err, system.ErrInvalid) || !strings.Contains(err.Error(), want) {
			t.Errorf("mounting %s: %v, want %q", src, err, want)
		}
		if _, ok := e.Machine.ContainerState(docker, "tools"); ok {
			t.Fatalf("a container was made mounting %s", src)
		}
	}
	// What root or a container's own user keeps is mounted.
	for _, src := range []string{path.Join(tools, "data"), path.Join(tools, "app", "data")} {
		if _, err := EnsureContainer.Call(ctx, e.Agent, mounting(docker, "tools", src), agent.CallOptions{}); err != nil {
			t.Errorf("mounting %s: %v", src, err)
		}
	}

	// An account's engine runs as its user, who may change its own
	// directory; still, nothing is mounted through a link.
	scope := accountOnServer(t, e, 20002)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	slug := acct.Spec.Slug
	create(t, e, AppKind.Name(), scope, AppSpec{Name: "notes", Image: "ghcr.io/example/notes:2", Volumes: []AppVolume{{Name: "data", Path: "/data"}}}, nil)
	home := system.AccountDir(slug)
	if err := b.Files.Symlink(ctx, "/srv/racksail/apps", path.Join(home, "apps", "notes", "peek")); err != nil {
		t.Fatal(err)
	}
	rootless := system.EngineRef{Runtime: system.RuntimePodman, User: slug}
	_, err = EnsureContainer.Call(ctx, e.Agent, mounting(rootless, "peek", path.Join(home, "apps", "notes", "peek")), agent.CallOptions{})
	if !errors.Is(err, system.ErrInvalid) || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("an account's container mounting a link: %v", err)
	}
	if _, err := EnsureContainer.Call(ctx, e.Agent, mounting(rootless, "peek", path.Join(home, "apps", "notes", "data")), agent.CallOptions{}); err != nil {
		t.Errorf("an account's container mounting its own data: %v", err)
	}
}

// Data a migration takes over where it is, on a data disk, was checked to
// be no link when the migration was; the agent checks again each time it
// makes the container, so a link put in its place since isn't mounted.
func TestDataDiskLinksSwappedInArentMounted(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	b := e.Machine.Backend()
	create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{Name: "web", Image: "nginx:1.27"}, nil)
	disk := path.Join(system.DataDisksDir, "disk1")
	appdata := path.Join(disk, "appdata")
	for _, dir := range []string{system.DataDisksDir, disk, appdata, path.Join(appdata, "plex"), path.Join(appdata, "photos")} {
		if err := b.Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	if _, err := EnsureContainer.Call(ctx, e.Agent, mounting(docker, "plex", path.Join(appdata, "plex")), agent.CallOptions{}); err != nil {
		t.Fatalf("mounting the disk's own directory: %v", err)
	}
	if err := b.Files.RemoveAll(ctx, path.Join(appdata, "photos")); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.Symlink(ctx, "/etc", path.Join(appdata, "photos")); err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{path.Join(appdata, "photos"), path.Join(appdata, "photos", "ssh")} {
		_, err := EnsureContainer.Call(ctx, e.Agent, mounting(docker, "photos", src), agent.CallOptions{})
		if !errors.Is(err, system.ErrInvalid) || !strings.Contains(err.Error(), "symbolic link") {
			t.Errorf("mounting %s: %v", src, err)
		}
		if _, ok := e.Machine.ContainerState(docker, "photos"); ok {
			t.Fatalf("a container was made mounting %s", src)
		}
	}
}
