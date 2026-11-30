package cluster

import (
	"context"
	"path"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// databaseKind stands in for the databases module's databases, whose dumps
// standby pairs copy and load.
var databaseKind = store.Define[databaseStandInSpec, store.Status](store.KindInfo{
	Name: "databases.database", Prefix: "tdb", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeAccount},
	Title: "Database", Plural: "databases", Description: "A database, for the cluster's tests.",
})

// restoredDir is where the stand-in's restore notes which dump it loaded.
const restoredDir = "/srv/racksail/restored"

type databasesModule struct{ modules.Base }

func (databasesModule) Kinds() []store.Kind { return []store.Kind{databaseKind} }

func (databasesModule) Reconcilers() []reconcile.Reconciler {
	return []reconcile.Reconciler{reconcile.Typed(databaseKind, readyStandIn[databaseStandInSpec]{})}
}

// Backups dumps a database as a file holding its name, and loads one by
// noting the directory it loaded from.
func (databasesModule) Backups() []modules.Backup {
	return []modules.Backup{{
		Kind: databaseKind.Name(),
		Paths: func(ctx context.Context, r *store.Resource) ([]string, error) {
			return nil, nil
		},
		Dump: func(ctx context.Context, r *store.Resource, dir string) ([]agent.Step, error) {
			obj, err := databaseKind.Decode(r)
			if err != nil {
				return nil, err
			}
			return []agent.Step{agent.WriteFile.Titled("Dump the database", agent.WriteFileInput{Path: path.Join(dir, "dump.sql"), Content: []byte(obj.Spec.Name), Mode: 0o600})}, nil
		},
		Restore: func(ctx context.Context, r *store.Resource, dir string) ([]agent.Step, error) {
			return []agent.Step{
				agent.EnsureDir.Titled("Make the loaded databases' directory", agent.EnsureDirInput{Path: restoredDir, Mode: 0o700}),
				agent.WriteFile.Titled("Load the database", agent.WriteFileInput{Path: path.Join(restoredDir, string(r.ID)), Content: []byte(dir), Mode: 0o600}),
			}, nil
		},
	}}
}

func newDatabasesModule() databasesModule {
	return databasesModule{modules.NewBase([]byte(`id: databases
name: Databases
description: Databases, for the cluster's tests.
version: 0.1.0
license: AGPL-3.0-or-later
category: hosting
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 1, activeMemoryMB: 4, diskMB: 1}
upstream: []
`))}
}

// Each copy of a pair dumps the primary's databases into what it sends;
// failing over loads the last copy's dumps on the standby, and failing
// back dumps them there and loads them on the primary again.
func TestStandbyDatabases(t *testing.T) {
	ctx := t.Context()
	e, m, web2, machine := clusterOfTwoWith(t, nil, nil, newDatabasesModule())
	e.TurnOn(t, "databases")
	accountWithPage(t, e, "# v1\n")
	db := store.NewID(databaseKind.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: db, Kind: databaseKind.Name(), Scope: store.ServerScope()}, Spec: modulestest.JSON(t, pageSpec{Name: "shop"})})
	}); err != nil {
		t.Fatal(err)
	}
	panelFiles, standbyFiles := e.Machine.Backend().Files, machine.Backend().Files
	id := pairOf(t, e, m, web2, FailoverSpec{})
	pair, err := Standby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(pair.Status.Databases) != 1 || pair.Status.Databases[0] != db {
		t.Fatalf("the copy holds the dumps of %v, want %s", pair.Status.Databases, db)
	}
	dump := path.Join(dumpDir(id, db), "dump.sql")
	if got := read(t, panelFiles, dump); got != "shop" {
		t.Errorf("the dump on the panel's server holds %q", got)
	}
	inStandby := inCopy(pair.Status.Subvolumes, dumpDir(id, db))
	if got := read(t, standbyFiles, path.Join(inStandby, "dump.sql")); got != "shop" {
		t.Errorf("the dump in the standby's copy holds %q", got)
	}

	if err := m.failover(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if got := read(t, standbyFiles, path.Join(restoredDir, string(db))); got != inStandby {
		t.Errorf("the standby loaded the dump from %q, want the last copy's %q", got, inStandby)
	}
	if r, err := e.Store.Get(ctx, db); err != nil || r.Server != web2 {
		t.Errorf("the database runs on %q after failing over, %v", r.Server, err)
	}

	if err := m.failback(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	loaded := read(t, panelFiles, path.Join(restoredDir, string(db)))
	if !strings.HasPrefix(loaded, "/") {
		t.Fatalf("the panel's server loaded no dump: %q", loaded)
	}
	if got := read(t, panelFiles, path.Join(loaded, "dump.sql")); got != "shop" {
		t.Errorf("the dump the panel's server loaded holds %q", got)
	}
	if r, err := e.Store.Get(ctx, db); err != nil || r.Server != "" {
		t.Errorf("the database runs on %q after failing back, %v", r.Server, err)
	}
}
