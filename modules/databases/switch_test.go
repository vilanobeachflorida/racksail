package databases

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// TestSwitchEngine moves servers to another engine: MariaDB to MySQL and
// PostgreSQL to a newer version, with their databases, data, users and
// grants, keeping the old data aside.
func TestSwitchEngine(t *testing.T) {
	for _, c := range []struct{ from, fromVersion, to, toVersion string }{
		{engineMariaDB, "11.8", engineMySQL, "8.4"},
		{engineMySQL, "8.0", enginePercona, "8.4"},
		{enginePostgreSQL, "16", enginePostgreSQL, "17"},
	} {
		t.Run(c.from+"-"+c.to, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, c.from, c.fromVersion)
			f.writeFile(t, system.AccountDir(f.slug)+"/app.sql", sqlFile(map[string]int{"posts": 6}), system.Owner{User: f.slug, Group: f.slug})
			f.apply(t, "Import", action(f.db, Database.Name(), "import", ImportInput{Path: "app.sql"}))

			preview, err := f.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{
				action(f.srv, Server.Name(), "switch_engine", SwitchEngineInput{Engine: c.to, Version: c.toVersion}),
			}})
			if err != nil {
				t.Fatal(err)
			}
			if preview.Changes[0].Diff == nil {
				t.Error("the preview doesn't show the new engine")
			}
			f.apply(t, "Switch", action(f.srv, Server.Name(), "switch_engine", SwitchEngineInput{Engine: c.to, Version: c.toVersion}))
			s := f.serverObj(t, f.srv)
			if s.Spec.Engine != c.to || s.Status.Engine != c.to || s.Status.Version != c.toVersion || s.Status.Phase != store.PhaseReady {
				t.Fatalf("after the switch the server is %+v, %+v", s.Spec, s.Status)
			}
			st := f.state(t, f.name)
			if st.Engine != c.to || st.Version != c.toVersion {
				t.Errorf("the data was made by %s %s", st.Engine, st.Version)
			}
			if tables := st.Databases[f.dbName()].Tables; tables["posts"] == nil || tables["posts"].Rows != 6 {
				t.Errorf("after the switch the database has %v", tables)
			}
			if f.password(t, f.userName()) != "first-password-1" || f.access(t, f.userName(), f.dbName()) != accessAll {
				t.Error("the user didn't come along")
			}
			list, err := f.Machine.Backend().Files.ReadDir(context.Background(), "/var/lib/racksail-db/"+f.name)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(list, func(i system.FileInfo) bool { return strings.Contains(i.Path, "/data-"+c.from+"-"+c.fromVersion+"-") }) {
				t.Errorf("the old data isn't kept aside: %+v", list)
			}
		})
	}
}

// TestSwitchBlocked refuses switches the databases can't make, before
// anything of them is done.
func TestSwitchBlocked(t *testing.T) {
	f := newFixture(t, engineMariaDB, "11.8")
	f.writeFile(t, system.AccountDir(f.slug)+"/aria.sql", "CREATE TABLE `old` (`id` int) ENGINE=Aria;\n", system.Owner{User: f.slug, Group: f.slug})
	f.apply(t, "Import", action(f.db, Database.Name(), "import", ImportInput{Path: "aria.sql"}))
	ref, err := refFor(context.Background(), f.Store, f.serverObj(t, f.srv), true)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := InspectServer.Call(context.Background(), f.Agent, ServerInput{Server: ref}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if c := compatibility(engineMariaDB, "11.8", engineMySQL, "8.4", facts, "amd64"); !c.Blocked() || !strings.Contains(c.Summary(true), "Aria") {
		t.Fatalf("the compatibility check: %+v", c)
	}
	// The check is the switch's first step, so nothing of it is done.
	cs, err := f.Submit(t, changeset.Request{Changes: []changeset.Change{
		action(f.srv, Server.Name(), "switch_engine", SwitchEngineInput{Engine: engineMySQL, Version: "8.4"}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if cs.State != changeset.StateFailed || !strings.Contains(cs.Error, "Aria") {
		t.Fatalf("the blocked switch ended %s: %+v", cs.State, cs.Error)
	}
	if s := f.serverObj(t, f.srv); s.Status.Engine != engineMariaDB {
		t.Errorf("the blocked switch changed the server: %+v", s.Status)
	}
	f.RequireUnit(t, "racksail-db-"+f.name+".service", "active")
	if _, ok := f.state(t, f.name).Databases[f.dbName()]; !ok {
		t.Error("the blocked switch touched the data")
	}
	if _, err := f.Submit(t, changeset.Request{Changes: []changeset.Change{
		action(f.srv, Server.Name(), "switch_engine", SwitchEngineInput{Engine: enginePostgreSQL, Version: "17"}),
	}}); !refused(err, ErrSwitchFamily) {
		t.Errorf("a switch to another family: %v", err)
	}
	s := f.serverObj(t, f.srv)
	spec := s.Spec
	spec.Engine, spec.Version = enginePostgreSQL, "17"
	if _, err := f.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Server.Name(), ID: f.srv, Spec: modulestest.JSON(t, spec)}}}); !refused(err, ErrSwitchFamily) {
		t.Errorf("an update to another family: %v", err)
	}
}

// TestDedicatedServer runs a MySQL server of an account's own, as the
// account, in the account's slice and sandbox.
func TestDedicatedServer(t *testing.T) {
	te := newEnv(t)
	scope, slug := te.account(t)
	srv := store.NewID(Server.Info().Prefix)
	te.apply(t, "A server of the account's own", create(t, Server.Name(), srv, scope, ServerSpec{Name: slug + "-sql", Engine: engineMySQL, Version: "8.4"}, nil))
	unit := te.readFile(t, "/etc/systemd/system/racksail-db-"+slug+"-sql.service")
	for _, want := range []string{"User=" + slug, "Slice=racksail-accounts-" + slug + ".slice", "BindPaths=/var/lib/racksail-db/" + slug + "-sql", "SocketBindAllow=tcp:23306", "--defaults-file=/etc/racksail/databases/" + slug + "-sql/my.cnf"} {
		if !strings.Contains(unit, want) {
			t.Errorf("the unit lacks %s:\n%s", want, unit)
		}
	}
	release := releaseOf(engineMySQL, "8.4").Version
	if !te.exists("/opt/racksail/runtimes/mysql/" + release) {
		t.Error("MySQL 8.4's release isn't installed")
	}
	// Its port keeps to the accounts' range, away from Racksail's own.
	for _, port := range []int{8443, 3307} {
		if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{
			create(t, Server.Name(), "", scope, ServerSpec{Name: slug + "-other", Engine: engineMariaDB, Port: port}, nil),
		}}); !refusedAt(err, "spec.port") {
			t.Errorf("an account's server on port %d: %v", port, err)
		}
	}
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{
		create(t, Server.Name(), "", store.ServerScope(), ServerSpec{Name: "panel", Engine: engineMariaDB, Port: 8444}, nil),
	}}); !refusedAt(err, "spec.port") {
		t.Errorf("a server on the hub's port: %v", err)
	}
	if info, err := te.Machine.Backend().Files.Stat(context.Background(), "/opt/racksail/runtimes/mysql/8.4"); err != nil || info.Target != release {
		t.Errorf("the version's link: %+v %v", info, err)
	}
	// On its own server, a database needs no prefix, and another account's
	// can't be put there.
	db := store.NewID("db")
	te.apply(t, "A database", create(t, Database.Name(), db, scope, DatabaseSpec{Server: srv, Name: "shop"}, nil))
	other, _ := te.account(t)
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{create(t, Database.Name(), "", other, DatabaseSpec{Server: srv, Name: "intruder"}, nil)}}); !refused(err, ErrOtherAccount) {
		t.Errorf("another account's database on a dedicated server: %v", err)
	}
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{create(t, Server.Name(), "", scope, ServerSpec{Name: slug + "-dflt", Engine: engineMariaDB, Default: true}, nil)}}); err == nil {
		t.Error("a dedicated server became a default")
	}
}
