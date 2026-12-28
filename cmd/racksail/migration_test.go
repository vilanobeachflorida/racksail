package main

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/containers"
	"github.com/vilanobeachflorida/racksail/modules/migration"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// An app that comes over from another server starts with the data it had
// there. Started before that is in place, it would set itself up anew, and
// find its own data left out.
func TestAnAppComesOverWithItsData(t *testing.T) {
	ctx := t.Context()
	s := newServerOn(t, devMachine{})
	s.turnOn("containers")
	s.turnOn("migration")
	host := migration.DemoUnraid.String()
	var found struct {
		Keys []struct {
			Fingerprint string `json:"fingerprint"`
		} `json:"keys"`
	}
	s.post("/migration/host-keys", map[string]string{"host": host}, &found)
	if len(found.Keys) != 1 {
		t.Fatalf("the old server's host keys are %+v", found)
	}
	id := s.create(migration.KindMigration, "mig", migration.MigrationSpec{Name: "Tower", Source: "unraid",
		Settings: source.Settings{Reach: source.ReachSSH, SSH: &source.SSHSettings{Host: host, User: "root", HostKey: found.Keys[0].Fingerprint}},
	}, map[string]string{"settings.ssh.password": "demo-unraid-password"})
	status := func() migration.MigrationStatus {
		t.Helper()
		mig, err := migration.Migration.Get(ctx, s.core.services.Store, id)
		if err != nil {
			t.Fatal(err)
		}
		return mig.Status
	}
	act := func(action string) {
		t.Helper()
		s.must(changeset.Change{Op: changeset.OpAction, Kind: migration.KindMigration, ID: id, Action: action})
		s.wait("the migration's "+action, func() bool { return status().Job == "" })
		if st := status(); st.Failed != "" {
			t.Fatalf("the migration's %s failed: %s", action, st.Failed)
		}
	}
	act(migration.ActionScan)
	// Only the app comes over.
	mig, err := migration.Migration.Get(ctx, s.core.services.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range mig.Status.Inventory.Items {
		if it.Key != "app:uptime-kuma" {
			mig.Spec.Selection.Skip = append(mig.Spec.Selection.Skip, it.Key)
		}
	}
	spec, err := json.Marshal(mig.Spec)
	if err != nil {
		t.Fatal(err)
	}
	s.must(changeset.Change{Op: changeset.OpUpdate, Kind: migration.KindMigration, ID: id, Spec: spec})
	act(migration.ActionSync)

	s.machine.ResetCalls()
	var cs changeset.ChangeSet
	s.post("/migration/migrations/"+string(id)+"/import", struct{}{}, &cs)
	s.done(cs.Job)
	s.wait("the import", func() bool {
		st := status()
		return len(st.Imports) == 1 && st.Imports[0].State != "loading"
	})
	if rec := status().Imports[0]; rec.State != "loaded" {
		t.Fatalf("the import = %+v", rec)
	}
	app := func() *store.Object[containers.AppSpec, containers.AppStatus] {
		t.Helper()
		list, _, err := containers.AppKind.List(ctx, s.core.services.Store, store.Query{})
		if err != nil || len(list) != 1 {
			t.Fatalf("there are %d apps (%v)", len(list), err)
		}
		return list[0]
	}
	s.wait("the app", func() bool { return app().Status.Phase == store.PhaseReady })
	calls := s.machine.Calls()
	moved := slices.IndexFunc(calls, func(c sim.Call) bool { return c.Area == "files" && c.Op == "rename" })
	started := slices.IndexFunc(calls, func(c sim.Call) bool { return c.Area == "containers" && c.Op == "start" })
	if moved < 0 || started < moved {
		t.Errorf("the app's data was put in place as %d, and it started as %d", moved, started)
	}
	dir := app().Spec.DataDir + "/" + app().Spec.Volumes[0].Name
	if data, err := s.machine.Backend().Files.ReadFile(ctx, dir+"/kuma.db", 0); err != nil || string(data) != "the demo monitors\n" {
		t.Errorf("the app's data is %q (%v)", data, err)
	}
}
