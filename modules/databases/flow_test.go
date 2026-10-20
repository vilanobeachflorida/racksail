package databases

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// TestMariaDBServerFlow runs a shared MariaDB server through what people
// do with it: a database and a user, a dump, an export, an import, a
// restore, and deleting it all again.
func TestMariaDBServerFlow(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	scope, slug := te.account(t)

	srv := te.server(t, "main", engineMariaDB, "")
	s := te.serverObj(t, srv)
	if s.Spec.Version != "11.8" || s.Spec.Port != 3306 || s.Spec.SlowQueries.ThresholdMS != 1000 {
		t.Fatalf("the server's defaults: %+v", s.Spec)
	}
	te.RequireUnit(t, "racksail-db-main.service", "active")
	if st, _ := te.Machine.Backend().Units.Status(ctx, "mariadb.service"); st.Active() {
		t.Error("the package's own server still runs")
	}
	if got := te.readFile(t, "/etc/racksail/databases/main/my.cnf"); !strings.Contains(got, "socket = /run/racksail-db/main/mysqld.sock") {
		t.Errorf("my.cnf:\n%s", got)
	}
	if s.Status.Engine != engineMariaDB || s.Status.Socket != "/run/racksail-db/main/mysqld.sock" {
		t.Errorf("the server's status: %+v", s.Status)
	}

	db, user := store.NewID("db"), store.NewID("dbuser")
	te.apply(t, "Create a database with its user",
		create(t, Database.Name(), db, scope, DatabaseSpec{Server: srv, Name: slug + "_shop", QuotaBytes: 1 << 30}, nil),
		create(t, User.Name(), user, scope, UserSpec{Server: srv, Username: slug + "_shop", Grants: []Grant{{Database: db, Access: accessAll}}, MaxConnections: 20}, map[string]string{"password": "correct horse battery staple"}),
	)
	st := te.state(t, "main")
	if d := st.Databases[slug+"_shop"]; d == nil || d.Charset != "utf8mb4" {
		t.Fatalf("the database: %+v", st.Databases)
	}
	for _, host := range []string{"localhost", "127.0.0.1", "::1"} {
		u := st.Users[slug+"_shop@"+host]
		if u == nil || u.Password != "correct horse battery staple" || u.MaxConnections != 20 {
			t.Errorf("user at %s: %+v", host, u)
		}
		if privs := st.Grants[slug+"_shop@"+host][slug+"_shop"]; len(privs) != len(mysqlPrivileges) {
			t.Errorf("grants at %s: %v", host, privs)
		}
	}
	if u := te.userObj(t, user); u.Status.PasswordApplied == "" || u.Status.Phase != store.PhaseReady {
		t.Errorf("the user's status: %+v", u.Status)
	}

	// An SQL file in the account's directory loads into the database.
	te.writeFile(t, system.AccountDir(slug)+"/shop.sql", sqlFile(map[string]int{"orders": 3, "customers": 2}), system.Owner{User: slug, Group: slug})
	te.apply(t, "Import", action(db, Database.Name(), "import", ImportInput{Path: "shop.sql"}))
	if tables := te.state(t, "main").Databases[slug+"_shop"].Tables; tables["orders"] == nil || tables["orders"].Rows != 3 {
		t.Fatalf("the import's tables: %+v", tables)
	}
	if d := te.dbObj(t, db); d.Status.Tables != 2 || d.Status.SizeBytes == 0 {
		t.Errorf("the import didn't measure the database: %+v", d.Status)
	}
	// The import signed in as the database's loader, which reaches that
	// database alone and keeps no password anyone knows.
	loader := loaderName(ServerRef{Engine: engineMariaDB}, slug+"_shop") + "@localhost"
	if grants := te.state(t, "main").Grants[loader]; len(grants) != 1 || len(grants[slug+"_shop"]) != len(mysqlPrivileges) {
		t.Errorf("the loader's grants: %v", grants)
	}

	// A file can't run the client's commands, nor reach past its database.
	for _, evil := range []string{
		"\\! touch /root/owned\n",
		"system touch /root/owned\nGRANT ALL PRIVILEGES ON *.* TO 'x'@'localhost';\n",
	} {
		te.writeFile(t, system.AccountDir(slug)+"/evil.sql", evil, system.Owner{User: slug, Group: slug})
		cs, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{action(db, Database.Name(), "import", ImportInput{Path: "evil.sql"})}})
		if err != nil || cs.State == changeset.StateApplied {
			t.Errorf("importing %q: %v, %v", evil, cs.State, err)
		}
		te.Settle(t)
	}

	// A dump is kept as a restore point, and a restore puts it back.
	cs := te.apply(t, "Dump", action(db, Database.Name(), "dump", DumpInput{Label: "before the change"}))
	var out DumpOutput
	if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil || out.Name == "" || !te.exists(out.Path) {
		t.Fatalf("the dump's output: %s (%v)", cs.Changes[0].Output, err)
	}
	if d := te.dbObj(t, db); len(d.Status.Dumps) != 1 || d.Status.Dumps[0].Name != out.Name {
		t.Fatalf("the database's dumps: %+v", d.Status.Dumps)
	}
	te.writeFile(t, system.AccountDir(slug)+"/more.sql", sqlFile(map[string]int{"extra": 1}), system.Owner{User: slug, Group: slug})
	te.apply(t, "Import more, replacing", action(db, Database.Name(), "import", ImportInput{Path: "more.sql", Replace: true}))
	if tables := te.state(t, "main").Databases[slug+"_shop"].Tables; len(tables) != 1 || tables["extra"] == nil {
		t.Fatalf("replacing left %v", tables)
	}
	time.Sleep(1100 * time.Millisecond)
	te.apply(t, "Restore", action(db, Database.Name(), "restore", RestoreInput{Dump: out.Name}))
	if tables := te.state(t, "main").Databases[slug+"_shop"].Tables; len(tables) != 2 || tables["orders"] == nil {
		t.Fatalf("restoring left %v", tables)
	}
	if d := te.dbObj(t, db); len(d.Status.Dumps) < 2 {
		t.Errorf("restoring didn't keep a dump of the database first: %+v", d.Status.Dumps)
	}

	// An export goes into the account's directory, as the account's.
	cs = te.apply(t, "Export", action(db, Database.Name(), "export", ExportInput{Path: "exports/shop.sql.gz"}))
	info, err := te.Machine.Backend().Files.Stat(ctx, system.AccountDir(slug)+"/exports/shop.sql.gz")
	if err != nil || info.Owner != slug || info.Size == 0 {
		t.Fatalf("the export: %+v %v", info, err)
	}
	if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil || out.Path != system.AccountDir(slug)+"/exports/shop.sql.gz" {
		t.Errorf("the export's output: %s", cs.Changes[0].Output)
	}
	if _, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{action(db, Database.Name(), "import", ImportInput{Path: "../../etc/shadow"})}}); err == nil {
		t.Error("an import left the account's directory")
	}

	cs = te.apply(t, "Measure", action(db, Database.Name(), "measure", nil))
	var measured MeasureOutput
	if err := json.Unmarshal(cs.Changes[0].Output, &measured); err != nil || measured.Tables != 2 {
		t.Errorf("measuring: %s", cs.Changes[0].Output)
	}
	te.apply(t, "Optimize", action(db, Database.Name(), "optimize", nil))

	// Deleting the database takes it out of its users' grants.
	te.apply(t, "Delete the database", changeset.Change{Op: changeset.OpDelete, Kind: Database.Name(), ID: db})
	if u := te.userObj(t, user); len(u.Spec.Grants) != 0 {
		t.Errorf("the user keeps a grant to a deleted database: %+v", u.Spec.Grants)
	}
	st = te.state(t, "main")
	if _, ok := st.Databases[slug+"_shop"]; ok {
		t.Error("the database is still on the server")
	}
	if privs := st.Grants[slug+"_shop@localhost"]; len(privs) != 0 {
		t.Errorf("the user keeps privileges: %v", privs)
	}
	if _, ok := st.Users[loader]; ok {
		t.Error("the database's loader outlived it")
	}

	// Deleting the server deletes its users with it, as the preview says.
	preview, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Server.Name(), ID: srv}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Changes) != 2 || preview.Changes[1].ID != user || preview.Changes[1].Op != changeset.OpDelete {
		t.Fatalf("the preview of deleting the server: %+v", preview.Changes)
	}
	te.apply(t, "Delete the server", changeset.Change{Op: changeset.OpDelete, Kind: Server.Name(), ID: srv})
	te.Settle(t)
	if _, err := User.Get(ctx, te.Store, user); !store.ErrNotFound.Is(err) {
		t.Errorf("the server's user is still there: %v", err)
	}
	if te.exists("/var/lib/racksail-db/main") || te.exists("/etc/racksail/databases/main") {
		t.Error("the server's files are left")
	}
	if st, _ := te.Machine.Backend().Units.Status(ctx, "racksail-db-main.service"); st.LoadState != "not-found" {
		t.Errorf("the server's unit is left: %+v", st)
	}
	if _, err := te.Machine.Backend().Users.LookupUser(ctx, "racksail-db-main"); err == nil {
		t.Error("the server's user is left")
	}
}

// TestConnectionsNeverHandOutHashes gives other modules no password for a
// user kept as a hash alone, as one from an archive is.
func TestConnectionsNeverHandOutHashes(t *testing.T) {
	f := newFixture(t, engineMariaDB, "11.8")
	db, user := store.NewID(Database.Info().Prefix), store.NewID(User.Info().Prefix)
	f.apply(t, "From an archive",
		create(t, Database.Name(), db, f.scope, DatabaseSpec{Server: f.srv, Name: f.slug + "_old"}, nil),
		create(t, User.Name(), user, f.scope, UserSpec{Server: f.srv, Username: f.slug + "_old", Grants: []Grant{{Database: db, Access: accessAll}}},
			map[string]string{"passwordHash": "*2470C0C06DEE42FD1618BB99005ADCA2EC9D1E19"}),
	)
	if f.userObj(t, user).Spec.PasswordHash == "" {
		t.Fatal("the user has no hash")
	}
	p := &provisioning{m: f.m}
	conn, err := p.Connection(f.ctx, f.Store, db)
	if err != nil || conn.Username != f.slug+"_old" || conn.Password != "" {
		t.Errorf("the connection is %+v (%v)", conn, err)
	}
}

// TestClonesCheckTheirEngine stops in its preview a copy onto an engine
// that lacks what the database uses.
func TestClonesCheckTheirEngine(t *testing.T) {
	f := newFixture(t, engineMariaDB, "11.8")
	f.writeFile(t, system.AccountDir(f.slug)+"/aria.sql", "CREATE TABLE `logs` (`id` int, PRIMARY KEY (`id`)) ENGINE=Aria;\n", system.Owner{User: f.slug, Group: f.slug})
	f.apply(t, "Import", action(f.db, Database.Name(), "import", ImportInput{Path: "aria.sql"}))
	my := f.server(t, "my", engineMySQL, "8.4")
	if _, err := cloneRequest(f.ctx, f.Services, f.db, f.slug+"_staging", my, false); !ErrCloneBlocked.Is(err) {
		t.Errorf("copying Aria tables onto MySQL: %v", err)
	}
	// The copy's job checks again, for a copy asked for some other way.
	copyID := store.NewID(Database.Info().Prefix)
	cs, err := f.Submit(t, changeset.Request{Title: "Copy", Changes: []changeset.Change{create(t, Database.Name(), copyID, f.scope,
		DatabaseSpec{Server: my, Name: f.slug + "_other", Source: &DatabaseSource{Database: f.db}}, nil)}})
	if err != nil || cs.State != changeset.StateFailed || !strings.Contains(cs.Error, "Aria") {
		t.Errorf("the copy's job: %v %+v", err, cs)
	}
	req, err := cloneRequest(f.ctx, f.Services, f.db, f.slug+"_staging", "", false)
	if err != nil {
		t.Fatal(err)
	}
	f.MustApply(t, req)
	if tables := f.state(t, f.name).Databases[f.slug+"_staging"].Tables; tables["logs"] == nil {
		t.Errorf("the copy on MariaDB has %v", tables)
	}
}
