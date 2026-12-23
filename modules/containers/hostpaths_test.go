package containers

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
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
	// So is the folder a pool keeps the server's own data in, though not the
	// pool, which shows it empty.
	for src, want := range map[string]bool{
		"/mnt/racksail/tank/.racksail": false, "/mnt/racksail/tank/.racksail/var-lib/racksail": false, "/mnt/racksail/tank/.racksail-20261223-051500": false,
		"/mnt/racksail/tank": true, "/mnt/racksail/tank/media/.racksail": true,
	} {
		if err := mounting(docker, "peek", src).Validate(); (err == nil) != want {
			t.Errorf("the server's engine mounting %s: %v", src, err)
		}
		if err := (MoveDataInput{From: src, To: "/mnt/racksail/tank/apps/notes"}).Validate(); (err == nil) != want {
			t.Errorf("moving %s into an app's volume: %v", src, err)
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

// missingAt checks that a change was refused for a path of the server that
// isn't there, at the field that names it.
func missingAt(t *testing.T, err error, p, field string) {
	t.Helper()
	if !has(err, ErrHostPathMissing) {
		t.Fatalf("refused for something else: %v", err)
	}
	fields := i18n.From(err).Fields
	if len(fields) != 1 || fields[0].Path != field || fields[0].Params["path"] != p {
		t.Errorf("refused at %+v, want %s at %s", fields, p, field)
	}
}

// mkdirs makes directories of the simulated server, as a person would
// before mounting them.
func mkdirs(t *testing.T, e *modulestest.Env, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		if err := e.Machine.Backend().Files.Mkdir(context.Background(), dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
}

// Nothing makes a path of the server that an app or a stack mounts as it
// is, and an engine won't make a container whose bind mount's source isn't
// there, so a change that would mount one that isn't is refused when it is
// previewed, at the field that names it, rather than fail once applied.
func TestMountedServerPathsMustBeThere(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	media := "/srv/racksail/media"
	app := AppSpec{Name: "jellyfin", Image: "jellyfin/jellyfin:10.10", Volumes: []AppVolume{
		{Name: "config", Path: "/config"}, {Type: VolumeHost, Source: media, Path: "/media", ReadOnly: true},
		{Type: VolumeHost, Source: "/etc/localtime", Path: "/etc/localtime", ReadOnly: true},
	}}
	_, err := e.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, app),
	}}})
	missingAt(t, err, media, "spec.volumes[1].source")
	if msg := i18n.From(err).Fields[0].Message; msg != media+" isn't on the server, so it can't be mounted into a container. Make it first, or choose a path that is there." {
		t.Errorf("the refusal says %q", msg)
	}
	// A stack's own directory is made for it, wherever its file names it;
	// what it binds of the server isn't.
	logs := path.Join(serverAppsDir, "books", "logs")
	stack := StackSpec{Name: "books", Compose: "services:\n  web:\n    image: nginx:1.27\n    network_mode: none\n    volumes: ['" + media + ":/media:ro', './html:/usr/share/nginx/html', '" + logs + ":/var/log/nginx']\n"}
	missingAt(t, refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: StackKind.Name(), Scope: store.ServerScope(), Spec: spec(t, stack)}), media, "spec.compose")

	// Once it is there, both run. The server's time zone, which every
	// server has and nothing asked about, is mounted as it is.
	mkdirs(t, e, "/srv/racksail", media)
	if err := e.Machine.Backend().Files.WriteFile(context.Background(), "/etc/localtime", []byte("TZif2\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	id := create(t, e, AppKind.Name(), store.ServerScope(), app, nil)
	create(t, e, StackKind.Name(), store.ServerScope(), stack, nil)
	for _, name := range []string{"jellyfin", "books-web"} {
		if c, ok := e.Machine.ContainerState(docker, name); !ok || c.State != "running" {
			t.Errorf("%s: %+v", name, c)
		}
	}

	// A change that adds a path that isn't there is refused too.
	made, err := AppKind.Get(context.Background(), e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	more := made.Spec
	more.Volumes = append(slices.Clone(more.Volumes), AppVolume{Type: VolumeHost, Source: "/srv/racksail/photos", Path: "/photos"})
	missingAt(t, refusal(t, e, changeset.Change{Op: changeset.OpUpdate, Kind: AppKind.Name(), ID: id, Spec: spec(t, more)}), "/srv/racksail/photos", "spec.volumes[3].source")

	// An app whose directory went missing since can still be stopped and
	// removed, but not started again until it is back.
	if err := e.Machine.Backend().Files.RemoveAll(context.Background(), media); err != nil {
		t.Fatal(err)
	}
	action(t, e, AppKind.Name(), id, "stop", nil)
	if c, ok := e.Machine.ContainerState(docker, "jellyfin"); !ok || c.State == "running" {
		t.Errorf("the stopped app: %+v", c)
	}
	missingAt(t, refusal(t, e, changeset.Change{Op: changeset.OpAction, Kind: AppKind.Name(), ID: id, Action: "start"}), media, "spec.volumes[1].source")
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: AppKind.Name(), ID: id}}})
	if _, ok := e.Machine.ContainerState(docker, "jellyfin"); ok {
		t.Error("the app's container is still there")
	}
}

// An account's app mounts directories of the account's own, which the
// account makes, through its files or its shell.
func TestAccountAppsMountTheirOwnDirectoriesOnceMade(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	scope := accountOnServer(t, e, 20001)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	slug := acct.Spec.Slug
	notes := path.Join(system.AccountDir(slug), "notes")
	app := AppSpec{Name: "pad", Image: "ghcr.io/example/notes:2", Volumes: []AppVolume{{Type: VolumeHost, Source: notes, Path: "/notes"}}}
	missingAt(t, refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: scope, Spec: spec(t, app)}), notes, "spec.volumes[0].source")
	if err := e.Machine.Backend().Files.Mkdir(ctx, notes, 0o755, system.Owner{User: slug, Group: slug}); err != nil {
		t.Fatal(err)
	}
	create(t, e, AppKind.Name(), scope, app, nil)
	rootless := system.EngineRef{Runtime: system.RuntimePodman, User: slug, UID: 20001}
	if c, ok := e.Machine.ContainerState(rootless, "pad"); !ok || c.State != "running" {
		t.Errorf("the account's container: %+v", c)
	}
}

// A path of a stack's compose file that takes the value of a secret
// variable is only known once the stack is applied, and isn't judged by
// what the compose file says without the secret.
func TestStackPathsWithSecretsAreFoundWhenApplied(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	mkdirs(t, e, "/srv/racksail", "/srv/racksail/media")
	stack := StackSpec{Name: "books", SecretEnvNames: []string{"LIBRARY"},
		Compose: "services:\n  web:\n    image: nginx:1.27\n    network_mode: none\n    volumes: ['/srv/racksail/${LIBRARY}:/media:ro']\n"}
	create(t, e, StackKind.Name(), store.ServerScope(), stack, map[string]string{"secretEnv": "LIBRARY=media\n"})
	if c, ok := e.Machine.ContainerState(docker, "books-web"); !ok || c.State != "running" {
		t.Errorf("the stack's container: %+v", c)
	}
}

// The agent refuses to make a container whose bind mount's source isn't
// there with the module's own error, naming the path, and leaves the
// container it would have replaced as it was; a preview, which runs
// before the steps that make data directories, finds nothing to refuse.
func TestContainersOfMissingPathsArentMade(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{Name: "web", Image: "nginx:1.27"}, nil)
	library := "/srv/racksail/library"
	mkdirs(t, e, "/srv/racksail", library)
	if _, err := EnsureContainer.Call(ctx, e.Agent, mounting(docker, "books", library), agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	before, _ := e.Machine.ContainerState(docker, "books")
	if err := e.Machine.Backend().Files.RemoveAll(ctx, library); err != nil {
		t.Fatal(err)
	}
	moved := mounting(docker, "books", library)
	moved.Spec.Image = "nginx:1.28"
	if _, err := EnsureContainer.Call(ctx, e.Agent, moved, agent.CallOptions{Check: true}); err != nil {
		t.Errorf("previewing it: %v", err)
	}
	_, err := EnsureContainer.Call(ctx, e.Agent, moved, agent.CallOptions{})
	if !ErrHostPathMissing.Is(err) || !strings.Contains(err.Error(), library) {
		t.Errorf("making it again without %s: %v", library, err)
	}
	if after, ok := e.Machine.ContainerState(docker, "books"); !ok || after.ID != before.ID || after.State != "running" {
		t.Errorf("the container that ran is %+v, was %+v", after, before)
	}
	if _, err := EnsureContainer.Call(ctx, e.Agent, mounting(docker, "fresh", "/srv/racksail/nothing"), agent.CallOptions{}); !ErrHostPathMissing.Is(err) {
		t.Errorf("making a container of a path that was never there: %v", err)
	}
	if _, ok := e.Machine.ContainerState(docker, "fresh"); ok {
		t.Error("a container was made mounting a path that isn't there")
	}
}
