package containers

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// stat reads a path on the simulated server.
func stat(t *testing.T, files system.Files, p string) system.FileInfo {
	t.Helper()
	info, err := files.Stat(context.Background(), p)
	if err != nil {
		t.Fatalf("%s: %v", p, err)
	}
	return info
}

func TestTheServersAppDataIsForRootAlone(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	files := e.Machine.Backend().Files
	// An earlier version left the app data location open to everyone.
	for _, dir := range []string{"/srv/racksail", serverAppsDir} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	if err := files.Chmod(ctx, serverAppsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	id := create(t, e, StackKind.Name(), store.ServerScope(), StackSpec{
		Name: "pg", Compose: "services:\n  db:\n    image: postgres:17\n    volumes: [data:/var/lib/postgresql/data]\n" +
			"    secrets: [db]\nvolumes:\n  data: {}\nsecrets:\n  db:\n    environment: DB_PASSWORD\n",
		SecretEnvNames: []string{"DB_PASSWORD"},
	}, map[string]string{"secretEnv": "DB_PASSWORD=hunter2"})
	st, err := StackKind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if st.Status.Phase != store.PhaseReady {
		t.Fatalf("status %+v", st.Status)
	}
	if got := stat(t, files, serverAppsDir).Perm(); got != appsRootMode {
		t.Errorf("%s has mode %o, want %o", serverAppsDir, got, appsRootMode)
	}
	if got := stat(t, files, st.Spec.DataDir).Perm(); got != dataDirMode {
		t.Errorf("the stack's data directory has mode %o", got)
	}
	volume := path.Join(st.Spec.DataDir, "volumes", "data")
	if info := stat(t, files, volume); info.Perm() != volumeMode || info.UID != 0 {
		t.Errorf("the volume is made as %+v", info)
	}
	// The database gives its directory to its own user, which reconciling
	// the stack again leaves as it is.
	if err := e.Machine.Backend().Users.CreateUser(ctx, system.User{Name: "postgres", UID: 999, Home: "/var/lib/postgresql", Shell: "/usr/sbin/nologin"}); err != nil {
		t.Fatal(err)
	}
	if err := files.Chown(ctx, volume, system.Owner{User: "postgres", Group: "postgres"}); err != nil {
		t.Fatal(err)
	}
	if err := files.Chmod(ctx, volume, 0o700); err != nil {
		t.Fatal(err)
	}
	next := st.Spec
	next.Description = "Postgres"
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: StackKind.Name(), ID: id, Spec: spec(t, next)}}})
	if info := stat(t, files, volume); info.Perm() != 0o700 || info.Owner != "postgres" {
		t.Errorf("the volume became %+v", info)
	}
}

func TestAccountsDataStaysInTheirDirectories(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	scope := e.Account(t)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	slug := acct.Spec.Slug
	home := system.AccountDir(slug)
	b := e.Machine.Backend()
	if err := b.Users.CreateUser(ctx, system.User{Name: slug, UID: 20001, Home: home, Shell: "/usr/sbin/nologin"}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"/srv/racksail", system.AccountsDir, home} {
		if err := b.Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	if err := b.Files.Chmod(ctx, home, 0o750); err != nil {
		t.Fatal(err)
	}
	// An app whose data is right in the account's directory leaves the
	// directory as the account has it.
	id := create(t, e, AppKind.Name(), scope, AppSpec{
		Name: "notes", Image: "ghcr.io/example/notes:2", DataDir: path.Join(home, "notes"),
		Volumes: []AppVolume{{Name: "data", Path: "/data"}},
	}, nil)
	app, _ := AppKind.Get(ctx, e.Store, id)
	if app.Status.Phase != store.PhaseReady {
		t.Fatalf("status %+v", app.Status)
	}
	if got := stat(t, b.Files, home).Perm(); got != 0o750 {
		t.Errorf("the account's directory became %o", got)
	}
	data := stat(t, b.Files, app.Spec.DataDir)
	if data.Perm() != dataDirMode || data.Owner != slug {
		t.Errorf("the app's data directory is %+v", data)
	}
	if v := stat(t, b.Files, path.Join(app.Spec.DataDir, "data")); v.Owner != slug || v.Perm() != volumeMode {
		t.Errorf("the volume is %+v", v)
	}
}

func TestDataDirectoriesAreMadeBeneathTheirBase(t *testing.T) {
	rootless := system.EngineRef{Runtime: system.RuntimePodman, User: "acme"}
	for _, c := range []struct {
		in DataDirsInput
		ok bool
	}{
		{DataDirsInput{Engine: docker, DataDir: "/srv/racksail/apps/web", Dirs: []string{"/srv/racksail/apps/web/html"}}, true},
		{DataDirsInput{Engine: docker, DataDir: "/mnt/racksail/tank/appdata/web"}, true},
		{DataDirsInput{Engine: rootless, DataDir: "/srv/racksail/accounts/acme/apps/web", Dirs: []string{"/srv/racksail/accounts/acme/apps/web/a/b"}}, true},
		{DataDirsInput{Engine: docker, DataDir: "/srv/racksail/accounts/acme/apps/web"}, false},
		{DataDirsInput{Engine: docker, DataDir: "/etc/web"}, false},
		{DataDirsInput{Engine: docker, DataDir: "/srv/racksail/apps/web", Dirs: []string{"/srv/racksail/apps/other"}}, false},
		{DataDirsInput{Engine: docker, DataDir: "/srv/racksail/apps/web", Dirs: []string{"/srv/racksail/apps/web/../other"}}, false},
		{DataDirsInput{Engine: rootless, DataDir: "/srv/racksail/accounts/other/apps/web"}, false},
		{DataDirsInput{Engine: rootless, DataDir: "/srv/racksail/apps/web"}, false},
		{DataDirsInput{Engine: docker, DataDir: "/srv/racksail/apps/web", Root: serverAppsDir}, true},
		{DataDirsInput{Engine: docker, DataDir: "/srv/racksail/apps/web", Root: "/srv/racksail/apps/web"}, false},
		{DataDirsInput{Engine: docker, DataDir: "/srv/racksail/apps/web", Root: "/srv/racksail/other"}, false},
		{DataDirsInput{Engine: docker, DataDir: "/srv/racksail/apps/web", Root: "/srv/racksail/apps/"}, false},
	} {
		if err := c.in.Validate(); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.in, err)
		}
	}
}

// The preview of a server's first app says the app data location is made
// once, by the step that keeps it for root alone, beside the app's own
// directories; applied, the location is root's alone and the app's
// directories are below it.
func TestAFirstAppsPreviewMakesTheAppDataLocationOnce(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	files := e.Machine.Backend().Files
	if err := files.Mkdir(ctx, "/srv/racksail", 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		t.Fatal(err)
	}
	if _, err := files.Stat(ctx, serverAppsDir); err == nil {
		t.Fatalf("%s is there before the first app", serverAppsDir)
	}
	app := changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, AppSpec{
		Name: "notes", Image: "ghcr.io/example/notes:2", Volumes: []AppVolume{{Name: "data", Path: "/data"}},
	})}
	preview, err := e.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{app}})
	if err != nil {
		t.Fatal(err)
	}
	made := map[string]int{}
	for _, eff := range preview.Effects {
		if eff.Type == system.EffectFile && eff.Action == "mkdir" {
			made[eff.Target]++
		}
	}
	dataDir := path.Join(serverAppsDir, "notes")
	if made[serverAppsDir] != 1 || made[dataDir] != 1 || made[path.Join(dataDir, "data")] != 1 {
		t.Errorf("the preview makes %v", made)
	}
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{app}})
	if got := stat(t, files, serverAppsDir).Perm(); got != appsRootMode {
		t.Errorf("%s has mode %o, want %o", serverAppsDir, got, appsRootMode)
	}
	if got := stat(t, files, dataDir).Perm(); got != dataDirMode {
		t.Errorf("the app's data directory has mode %o", got)
	}
}

func TestDataDirectoriesFollowNoLinks(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	b := e.Machine.Backend()
	if err := b.Users.CreateUser(ctx, system.User{Name: "acme", UID: 20001, Home: system.AccountDir("acme"), Shell: "/usr/sbin/nologin"}); err != nil {
		t.Fatal(err)
	}
	home := system.AccountDir("acme")
	for _, dir := range []string{"/srv/racksail", system.AccountsDir, home, path.Join(home, "apps"), path.Join(home, "apps", "web")} {
		if err := b.Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	// The account swaps a volume's directory for a link to somewhere else.
	if err := b.Files.Symlink(ctx, "/etc", path.Join(home, "apps", "web", "data")); err != nil {
		t.Fatal(err)
	}
	in := DataDirsInput{Engine: system.EngineRef{Runtime: system.RuntimePodman, User: "acme"}, DataDir: path.Join(home, "apps", "web"), Dirs: []string{path.Join(home, "apps", "web", "data", "x")}}
	if _, err := MakeDataDirs.Call(ctx, e.Agent, in, agent.CallOptions{}); err == nil {
		t.Fatal("a directory was made through a link")
	}
	if _, err := b.Files.Stat(ctx, "/etc/x"); err == nil {
		t.Error("the link was followed")
	}
	// A directory that is there is left alone, and nothing is changed.
	ok := DataDirsInput{Engine: in.Engine, DataDir: in.DataDir}
	res, err := MakeDataDirs.Call(ctx, e.Agent, ok, agent.CallOptions{})
	if err != nil || res.Changed {
		t.Errorf("an existing directory: %+v, %v", res, err)
	}
	if got := stat(t, b.Files, in.DataDir).Perm(); got != fs.FileMode(0o755) {
		t.Errorf("an existing data directory became %o", got)
	}
}
