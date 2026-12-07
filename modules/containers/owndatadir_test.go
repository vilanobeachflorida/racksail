package containers

import (
	"context"
	"path"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Deleting an app or a stack deletes its data directory with everything in
// it, so a new one gets a directory of its own: never a pool, a share's
// data, Racksail's own places, the app data location itself, another
// app's or stack's directory or one around or inside it, and for an
// account never its apps or sites as a whole.
func TestDataDirectoriesAreTheirOwn(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	server := store.ServerScope()
	create(t, e, AppKind.Name(), server, AppSpec{Name: "lib", Image: "nginx:1.27"}, nil)
	newApp := func(scope store.Scope, name, dir string) changeset.Change {
		return changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: scope, Spec: spec(t, AppSpec{Name: name, Image: "nginx:1.27", DataDir: dir})}
	}
	for dir, want := range map[string]*i18n.Def{
		"/mnt/racksail/tank":                           ErrDataDirPlace,
		"/mnt/racksail/tank/shares/share_1/data":       ErrDataDirPlace,
		serverAppsDir:                                  ErrDataDirPlace,
		"/srv/racksail/backups":                        ErrDataDirPlace,
		"/srv/racksail/vms":                            ErrDataDirPlace,
		"/srv/racksail/replicas":                       ErrDataDirPlace,
		path.Join(serverAppsDir, "lib"):                ErrDataDirInUse,
		path.Join(serverAppsDir, "lib", "media"):       ErrDataDirInUse,
		path.Join(serverAppsDir, "lib", "media", "tv"): ErrDataDirInUse,
	} {
		err := refusal(t, e, newApp(server, "other", dir))
		if !has(err, want) {
			t.Errorf("an app keeping its data in %s: %v", dir, err)
		}
	}
	err := refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: StackKind.Name(), Scope: server, Spec: spec(t, StackSpec{
		Name: "media", Compose: "services:\n  web:\n    image: nginx\n", DataDir: path.Join(serverAppsDir, "lib"),
	})})
	if !has(err, ErrDataDirInUse) {
		t.Errorf("a stack keeping its data where an app does: %v", err)
	}
	create(t, e, AppKind.Name(), server, AppSpec{Name: "lib2", Image: "nginx:1.27", DataDir: path.Join(serverAppsDir, "lib2")}, nil)

	scope := e.Account(t)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	home := system.AccountDir(acct.Spec.Slug)
	for _, dir := range []string{path.Join(home, accountAppsDir), path.Join(home, "sites"), path.Join(home, "sites", "blog"), path.Join(home, ".trash"), path.Join(home, "notes", "deeper")} {
		err := refusal(t, e, newApp(scope, "mine", dir))
		if !has(err, ErrDataDirPlace) {
			t.Errorf("an account's app keeping its data in %s: %v", dir, err)
		}
	}

	// A data directory accepted before any of this was checked stays when
	// its app is deleted, unless it is the app's own.
	if removableDataDir(ctx, e.Store, server, "app_other", serverAppsDir) {
		t.Error("deleting an app would remove the app data location")
	}
	if removableDataDir(ctx, e.Store, server, "app_other", path.Join(serverAppsDir, "lib", "media")) {
		t.Error("deleting an app would remove what another app keeps")
	}
	if removableDataDir(ctx, e.Store, server, "app_other", "/mnt/racksail/tank") {
		t.Error("deleting an app would remove a pool")
	}
	if !removableDataDir(ctx, e.Store, server, "app_other", path.Join(serverAppsDir, "gone")) {
		t.Error("deleting an app would keep its own data")
	}
}
