package databases

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Each capability of the module has a suite here that every engine and
// version offering it passes, on a simulated server that answers as the
// engine does.

// fixture is one engine version with a server of it, a database and its
// user, in an account.
type fixture struct {
	*testEnv
	engine, version string
	scope           store.Scope
	slug            string
	srv, db, user   store.ID
	name            string
	ctx             context.Context
}

func (f *fixture) dbName() string   { return f.slug + "_app" }
func (f *fixture) userName() string { return f.slug + "_app" }

func newFixture(t *testing.T, engineID, version string) *fixture {
	t.Helper()
	te := newEnv(t)
	scope, slug := te.account(t)
	f := &fixture{testEnv: te, engine: engineID, version: version, scope: scope, slug: slug, name: "srv", ctx: context.Background()}
	f.srv = te.server(t, f.name, engineID, version)
	f.db, f.user = store.NewID("db"), store.NewID("dbuser")
	te.apply(t, "Create a database with its user",
		create(t, Database.Name(), f.db, scope, DatabaseSpec{Server: f.srv, Name: f.dbName()}, nil),
		create(t, User.Name(), f.user, scope, UserSpec{Server: f.srv, Username: f.userName(), Grants: []Grant{{Database: f.db, Access: accessAll}}}, map[string]string{"password": "first-password-1"}),
	)
	return f
}

// password is what the server has of a user's password.
func (f *fixture) password(t *testing.T, user string) string {
	st := f.state(t, f.name)
	if mysqlLike(f.engine) {
		if u := st.Users[user+"@localhost"]; u != nil {
			return u.Password
		}
		return ""
	}
	if u := st.Users[user]; u != nil {
		return u.Password
	}
	return ""
}

// access is the access level a user has to a database, as the server
// keeps it.
func (f *fixture) access(t *testing.T, user, db string) string {
	st := f.state(t, f.name)
	if mysqlLike(f.engine) {
		privs := st.Grants[user+"@localhost"][db]
		for _, level := range accessLevels {
			if slices.Equal(privs, mysqlPrivilegesFor(level, false)) {
				return level
			}
		}
		if len(privs) > 0 && slices.Equal(privs, mysqlPrivilegesFor(accessAll, true)) {
			return "locked"
		}
		return strings.Join(privs, ",")
	}
	for _, r := range st.Members[user] {
		switch r {
		case postgresRole(db, roleOwner):
			return accessAll
		case postgresRole(db, roleWrite):
			return accessReadWrite
		case postgresRole(db, roleRead):
			return accessReadOnly
		case postgresRole(db, roleLocked):
			return "locked"
		}
	}
	return ""
}

type suite struct {
	name string
	// for says whether an engine version offers the capability.
	for_ func(engineID, version string) bool
	run  func(t *testing.T, f *fixture)
}

func sqlEngine(engineID, _ string) bool { return mustEngine(engineID).sql() }

var suites = []suite{
	{"databases", sqlEngine, func(t *testing.T, f *fixture) {
		st := f.state(t, f.name)
		db, ok := st.Databases[f.dbName()]
		if !ok {
			t.Fatalf("the database isn't on the server: %v", st.Databases)
		}
		if mysqlLike(f.engine) && db.Charset != "utf8mb4" {
			t.Errorf("the database's character set is %q", db.Charset)
		}
		if f.dbObj(t, f.db).Status.Phase != store.PhaseReady {
			t.Errorf("the database is %s", f.dbObj(t, f.db).Status.Phase)
		}
		// A spec that leaves the character set out, as a recipe's for any
		// engine does, keeps the one the database has; another is refused.
		spec := f.dbObj(t, f.db).Spec
		spec.Charset = ""
		f.apply(t, "Leave the character set out", changeset.Change{Op: changeset.OpUpdate, Kind: Database.Name(), ID: f.db, Spec: mustJSON(spec)})
		if mysqlLike(f.engine) && f.state(t, f.name).Databases[f.dbName()].Charset != "utf8mb4" {
			t.Errorf("the database's character set became %q", f.state(t, f.name).Databases[f.dbName()].Charset)
		}
		spec.Charset = "latin1"
		if _, err := f.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Database.Name(), ID: f.db, Spec: mustJSON(spec)}}}); !refusedAt(err, "spec.charset") {
			t.Errorf("a new character set: %v", err)
		}
		other := store.NewID("db")
		f.apply(t, "Create another", create(t, Database.Name(), other, f.scope, DatabaseSpec{Server: f.srv, Name: f.slug + "_other"}, nil))
		f.apply(t, "Delete it", changeset.Change{Op: changeset.OpDelete, Kind: Database.Name(), ID: other})
		if _, ok := f.state(t, f.name).Databases[f.slug+"_other"]; ok {
			t.Error("a deleted database stays on the server")
		}
		if _, err := f.Submit(t, changeset.Request{Changes: []changeset.Change{create(t, Database.Name(), "", f.scope, DatabaseSpec{Server: f.srv, Name: "shop"}, nil)}}); !refused(err, ErrNamePrefix) {
			t.Errorf("a name without the account's prefix: %v", err)
		}
		if _, err := f.Submit(t, changeset.Request{Changes: []changeset.Change{create(t, Database.Name(), "", f.scope, DatabaseSpec{Server: f.srv, Name: f.dbName()}, nil)}}); !refused(err, ErrDatabaseTaken) {
			t.Errorf("a name taken on the server: %v", err)
		}
	}},
	{"users", sqlEngine, func(t *testing.T, f *fixture) {
		if got := f.password(t, f.userName()); got != "first-password-1" {
			t.Fatalf("the server has the password %q", got)
		}
		u := f.userObj(t, f.user)
		f.apply(t, "Rotate", changeset.Change{Op: changeset.OpUpdate, Kind: User.Name(), ID: f.user, Spec: modulestest.JSON(t, u.Spec), Secrets: map[string]string{"password": "second-password-2"}})
		if got := f.password(t, f.userName()); got != "second-password-2" {
			t.Fatalf("after rotating, the server has the password %q", got)
		}
		if u := f.userObj(t, f.user); u.Status.RotatedAt.IsZero() {
			t.Error("the rotation isn't in the user's status")
		}
		if !published(t, f.testEnv, EventPasswordRotated, f.user) {
			t.Error("the rotation wasn't published")
		}
	}},
	{"grants", sqlEngine, func(t *testing.T, f *fixture) {
		for _, level := range []string{accessReadWrite, accessReadOnly, accessAll} {
			u := f.userObj(t, f.user)
			spec := u.Spec
			spec.Grants = []Grant{{Database: f.db, Access: level}}
			f.apply(t, "Grant "+level, changeset.Change{Op: changeset.OpUpdate, Kind: User.Name(), ID: f.user, Spec: modulestest.JSON(t, spec)})
			if got := f.access(t, f.userName(), f.dbName()); got != level {
				t.Errorf("granted %s, the user has %s", level, got)
			}
		}
	}},
	{"limits", sqlEngine, func(t *testing.T, f *fixture) {
		u := f.userObj(t, f.user)
		spec := u.Spec
		spec.MaxConnections, spec.MaxQuerySeconds = 7, 45
		f.apply(t, "Limit", changeset.Change{Op: changeset.OpUpdate, Kind: User.Name(), ID: f.user, Spec: modulestest.JSON(t, spec)})
		st := f.state(t, f.name)
		switch f.engine {
		case enginePostgreSQL:
			if u := st.Users[f.userName()]; u.MaxConnections != 7 || u.Timeout != "45s" {
				t.Errorf("the role's limits: %+v", u)
			}
		case engineMariaDB:
			if u := st.Users[f.userName()+"@localhost"]; u.MaxConnections != 7 || u.MaxStatement != 45 {
				t.Errorf("the user's limits: %+v", u)
			}
		default:
			if u := st.Users[f.userName()+"@localhost"]; u.MaxConnections != 7 {
				t.Errorf("the user's limits: %+v", u)
			}
			// The engine has no query time limit of its own, so the
			// watchdog stops queries past it.
			st.Running = []simQuery{{ID: 11, User: f.userName(), Seconds: 50}, {ID: 12, User: f.userName(), Seconds: 10}}
			if err := saveState(f.ctx, f.Machine, dataDirOf(f.name), st); err != nil {
				t.Fatal(err)
			}
			if err := f.m.watchQueries(f.ctx); err != nil {
				t.Fatal(err)
			}
			if running := f.state(t, f.name).Running; len(running) != 1 || running[0].ID != 12 {
				t.Errorf("after the watchdog these run: %+v", running)
			}
		}
	}},
	{"remote access", sqlEngine, func(t *testing.T, f *fixture) {
		s := f.serverObj(t, f.srv)
		u := f.userObj(t, f.user)
		spec := u.Spec
		spec.RemoteHosts = []string{"198.51.100.7"}
		if _, err := f.Submit(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: User.Name(), ID: f.user, Spec: modulestest.JSON(t, spec)}}}); !refused(err, ErrNoRemoteAccess) {
			t.Fatalf("remote hosts on a server without remote access: %v", err)
		}
		sspec := s.Spec
		sspec.RemoteAccess = true
		f.apply(t, "Take remote clients", changeset.Change{Op: changeset.OpUpdate, Kind: Server.Name(), ID: f.srv, Spec: modulestest.JSON(t, sspec)})
		f.apply(t, "Let the user in", changeset.Change{Op: changeset.OpUpdate, Kind: User.Name(), ID: f.user, Spec: modulestest.JSON(t, spec)})
		if mysqlLike(f.engine) {
			users := f.state(t, f.name).Users
			if u, ok := users[f.userName()+"@198.51.100.7"]; !ok || !u.SSL {
				t.Errorf("from its remote host the user connects as %+v", u)
			}
			if users[f.userName()+"@localhost"].SSL {
				t.Error("the user needs TLS on this machine")
			}
			if conf := f.readFile(t, "/etc/racksail/databases/"+f.name+"/my.cnf"); !strings.Contains(conf, "ssl_cert = ") || !f.exists("/etc/racksail/databases/"+f.name+"/tls.key") {
				t.Errorf("my.cnf offers remote clients no certificate:\n%s", conf)
			}
		} else if hba := f.readFile(t, "/etc/racksail/databases/"+f.name+"/pg_hba.conf"); !strings.Contains(hba, "198.51.100.7/32") {
			t.Errorf("pg_hba.conf:\n%s", hba)
		}
		if !f.firewall.Opened("tcp", uint16(s.Spec.Port)) {
			t.Error("the firewall doesn't let the user in")
		}
	}},
	{"dumps", sqlEngine, func(t *testing.T, f *fixture) {
		sql := sqlFile(map[string]int{"posts": 5})
		if mysqlLike(f.engine) {
			sql += sqlRoutines
		}
		f.writeFile(t, system.AccountDir(f.slug)+"/app.sql", sql, system.Owner{User: f.slug, Group: f.slug})
		f.apply(t, "Import", action(f.db, Database.Name(), "import", ImportInput{Path: "app.sql"}))
		cs := f.apply(t, "Dump", action(f.db, Database.Name(), "dump", DumpInput{Label: "before the upgrade"}))
		var out DumpOutput
		if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil || out.Name == "" {
			t.Fatalf("the dump: %s", cs.Changes[0].Output)
		}
		if dumps := f.dbObj(t, f.db).Status.Dumps; len(dumps) != 1 || dumps[0].Label != "before the upgrade" {
			t.Errorf("the dumps: %+v", dumps)
		}
		f.writeFile(t, system.AccountDir(f.slug)+"/other.sql", sqlFile(map[string]int{"tags": 1}), system.Owner{User: f.slug, Group: f.slug})
		f.apply(t, "Replace", action(f.db, Database.Name(), "import", ImportInput{Path: "other.sql", Replace: true}))
		time.Sleep(1100 * time.Millisecond)
		f.apply(t, "Restore", action(f.db, Database.Name(), "restore", RestoreInput{Dump: out.Name}))
		labels := map[string]string{}
		for _, d := range f.dbObj(t, f.db).Status.Dumps {
			labels[d.Label] = d.Name
		}
		if labels["before the upgrade"] != out.Name || labels["Before importing other.sql"] == "" || labels["Before restoring "+out.Name] == "" {
			t.Errorf("the dumps are labelled %v", labels)
		}
		tables := f.state(t, f.name).Databases[f.dbName()].Tables
		if tables["posts"] == nil || tables["posts"].Rows != 5 || tables["tags"] != nil {
			t.Errorf("restored, the database has %v", tables)
		}
		if got := f.access(t, f.userName(), f.dbName()); got != accessAll {
			t.Errorf("after the restore the user has %s", got)
		}
		// What is added counts at once, though MySQL answers with sizes of a
		// day ago unless it is told to look.
		f.apply(t, "Add", action(f.db, Database.Name(), "import", ImportInput{Path: "other.sql"}))
		if size, _ := f.state(t, f.name).Databases[f.dbName()].size(); mysqlLike(f.engine) && f.dbObj(t, f.db).Status.SizeBytes != size {
			t.Errorf("the database is said to take %d bytes, not %d", f.dbObj(t, f.db).Status.SizeBytes, size)
		}
		f.apply(t, "Export", action(f.db, Database.Name(), "export", nil))
		list, err := f.Machine.Backend().Files.ReadDir(f.ctx, system.AccountDir(f.slug)+"/databases")
		if err != nil || len(list) != 1 || list[0].Owner != f.slug {
			t.Errorf("the export: %+v %v", list, err)
		}

		// A database of the server's own goes to the transfer directory.
		own := store.NewID(Database.Info().Prefix)
		f.apply(t, "A database of the server's", create(t, Database.Name(), own, store.ServerScope(), DatabaseSpec{Server: f.srv, Name: "platform"}, nil))
		for _, in := range []ExportInput{{}, {Path: "nightly/platform.sql.gz"}} {
			cs := f.apply(t, "Export", action(own, Database.Name(), "export", in))
			var exported DumpOutput
			if err := json.Unmarshal(cs.Changes[0].Output, &exported); err != nil || !strings.HasPrefix(exported.Path, transferDir+"/") || exported.SizeBytes == 0 {
				t.Errorf("exporting with %+v: %s", in, cs.Changes[0].Output)
			}
		}
	}},
	{"clones", sqlEngine, func(t *testing.T, f *fixture) {
		f.writeFile(t, system.AccountDir(f.slug)+"/app.sql", sqlFile(map[string]int{"posts": 4}), system.Owner{User: f.slug, Group: f.slug})
		f.apply(t, "Import", action(f.db, Database.Name(), "import", ImportInput{Path: "app.sql"}))
		req, err := cloneRequest(f.ctx, f.Services, f.db, f.slug+"_staging", "", true)
		if err != nil {
			t.Fatal(err)
		}
		f.MustApply(t, req)
		tables := f.state(t, f.name).Databases[f.slug+"_staging"].Tables
		if tables["posts"] == nil || tables["posts"].Rows != 4 {
			t.Errorf("the copy has %v", tables)
		}
		if got := f.access(t, f.userName(), f.slug+"_staging"); got != accessAll {
			t.Errorf("the user has %q of the copy", got)
		}
	}},
	{"quotas", sqlEngine, func(t *testing.T, f *fixture) {
		f.writeFile(t, system.AccountDir(f.slug)+"/app.sql", sqlFile(map[string]int{"posts": 30}), system.Owner{User: f.slug, Group: f.slug})
		f.apply(t, "Import", action(f.db, Database.Name(), "import", ImportInput{Path: "app.sql"}))
		d := f.dbObj(t, f.db)
		spec := d.Spec
		spec.QuotaBytes = 100
		f.apply(t, "A small quota", changeset.Change{Op: changeset.OpUpdate, Kind: Database.Name(), ID: f.db, Spec: modulestest.JSON(t, spec)})
		if err := f.m.measureAll(f.ctx, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		if !f.dbObj(t, f.db).Status.WriteLocked || f.access(t, f.userName(), f.dbName()) != "locked" {
			t.Fatalf("over its quota the user has %q", f.access(t, f.userName(), f.dbName()))
		}
		// What was loaded runs as the loader, which the lock narrows too.
		loader := loaderName(ServerRef{Engine: f.engine}, f.dbName())
		if mysqlLike(f.engine) && f.access(t, loader, f.dbName()) != "locked" {
			t.Errorf("over its quota the loader has %q", f.access(t, loader, f.dbName()))
		}
		if _, err := f.Submit(t, changeset.Request{Title: "Import", Changes: []changeset.Change{action(f.db, Database.Name(), "import", ImportInput{Path: "app.sql"})}}); !ErrWriteLocked.Is(err) {
			t.Errorf("importing into a locked database: %v", err)
		}
		if _, err := cloneRequest(f.ctx, f.Services, f.db, f.slug+"_copy", "", false); !ErrWriteLocked.Is(err) {
			t.Errorf("copying a locked database: %v", err)
		}
		spec.KeepWritable = true
		f.apply(t, "Keep it writable", changeset.Change{Op: changeset.OpUpdate, Kind: Database.Name(), ID: f.db, Spec: modulestest.JSON(t, spec)})
		if err := f.m.measureAll(f.ctx, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		d = f.dbObj(t, f.db)
		if d.Status.WriteLocked || !d.Status.Warning || f.access(t, f.userName(), f.dbName()) != accessAll {
			t.Errorf("kept writable over its quota: %+v, the user has %q", d.Status, f.access(t, f.userName(), f.dbName()))
		}
		if mysqlLike(f.engine) && f.access(t, loader, f.dbName()) != accessAll {
			t.Errorf("kept writable, the loader has %q", f.access(t, loader, f.dbName()))
		}
	}},
	{"provisioning", sqlEngine, func(t *testing.T, f *fixture) {
		p := &provisioning{m: f.m}
		owner := capabilities.Owner{ID: store.NewID("site"), Kind: "web.site", Scope: f.scope}
		req := capabilities.DatabaseRequest{Owner: owner, Name: "wordpress", Engine: f.engine, Version: f.version}
		plan, err := p.Provision(f.ctx, f.Store, req)
		if err != nil {
			t.Fatal(err)
		}
		again, err := p.Provision(f.ctx, f.Store, req)
		if err != nil || again.Database != plan.Database || again.User != plan.User {
			t.Fatalf("asking again answered %s and %s, then %s and %s (%v)", plan.Database, plan.User, again.Database, again.User, err)
		}
		f.MustApply(t, changeset.Request{Title: "Provision", Changes: plan.Changes})
		conn, err := p.Connection(f.ctx, f.Store, plan.Database)
		if err != nil {
			t.Fatal(err)
		}
		if conn != plan.Connection || conn.Engine != f.engine || conn.Database == "" || conn.Username == "" || conn.Socket == "" {
			t.Errorf("the connection: %+v, the plan said %+v", conn, plan.Connection)
		}
		pw, err := f.Services.Secrets.Get(f.ctx, conn.Password)
		if err != nil || f.password(t, conn.Username) != string(pw) {
			t.Errorf("the password the owner reads isn't the server's (%v)", err)
		}
		if again, err := p.Provision(f.ctx, f.Store, req); err != nil || len(again.Changes) != 0 || again.Connection != conn {
			t.Errorf("asking once it exists: %+v (%v)", again, err)
		}
		release, err := p.Release(f.ctx, f.Store, owner.ID)
		if err != nil || len(release) != 2 {
			t.Fatalf("release: %+v %v", release, err)
		}
		f.MustApply(t, changeset.Request{Title: "Release", Changes: release})
		if _, ok := f.state(t, f.name).Databases[conn.Database]; ok {
			t.Error("the released database is still on the server")
		}
	}},
	{"archive", sqlEngine, func(t *testing.T, f *fixture) {
		a := &archive{m: f.m}
		f.writeFile(t, system.AccountDir(f.slug)+"/app.sql", sqlFile(map[string]int{"posts": 2}), system.Owner{User: f.slug, Group: f.slug})
		f.apply(t, "Import", action(f.db, Database.Name(), "import", ImportInput{Path: "app.sql"}))
		dir := "/var/lib/racksail/archives/test"
		if err := ensureDirs(f.ctx, f.Machine.Backend().Files, "/var/lib/racksail", dir, 0o700); err != nil {
			t.Fatal(err)
		}
		var items []capabilities.ArchiveItem
		var secretsOut []capabilities.ArchiveSecret
		for _, id := range []store.ID{f.db, f.user} {
			r, err := f.Store.Get(f.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			export, err := a.Export(f.ctx, f.Store, r, dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, step := range export.Steps {
				raw, _ := json.Marshal(step.Input)
				if _, err := f.Agent.Call(f.ctx, step.Op, raw, agent.CallOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			items = append(items, export.Items...)
			secretsOut = append(secretsOut, export.Secrets...)
		}
		if len(secretsOut) != 1 || secretsOut[0].Name != "spec.password" {
			t.Fatalf("the archive's secrets: %+v", secretsOut)
		}
		other, otherSlug := f.account(t)
		plan, err := a.Import(f.ctx, f.Store, capabilities.ArchiveImport{
			Scope: other, Source: capabilities.ArchiveSource{Product: "racksail"}, Items: items, Secrets: secretsOut,
			Data: []capabilities.ImportData{{Item: databaseKey(f.dbName()), Name: "dump", Type: capabilities.ContentDatabase, Format: capabilities.FormatSQL, Path: dir + "/data/databases/" + f.dbName() + ".sql"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Skipped) > 0 {
			t.Fatalf("the import skipped %+v", plan.Skipped)
		}
		f.MustApply(t, changeset.Request{Title: "Import", Changes: plan.Changes})
		for _, step := range plan.Steps {
			raw, _ := json.Marshal(step.Input)
			if _, err := f.Agent.Call(f.ctx, step.Op, raw, agent.CallOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		imported := otherSlug + "_" + f.dbName()
		srv := f.serverObj(t, f.dbObj(t, plan.IDs[databaseKey(f.dbName())]).Spec.Server)
		if v, _ := mustEngine(f.engine).version(f.version); v.Release != nil && f.engine == engineMariaDB {
			// A MariaDB version from MariaDB's archives loads into Debian's.
			if want := mustEngine(f.engine).defaultVersion().Version; srv.Spec.Version != want {
				t.Errorf("a database of MariaDB %s went to %s, not %s", f.version, srv.Spec.Version, want)
			}
		} else if srv.ID != f.srv {
			t.Errorf("the database went to %s, not the server of its engine and version", srv.Spec.Name)
		}
		st := f.state(t, srv.Spec.Name)
		if tables := st.Databases[imported].Tables; tables["posts"] == nil || tables["posts"].Rows != 2 {
			t.Errorf("the imported database %s has %v", imported, tables)
		}
		user := otherSlug + "_" + f.userName()
		if mysqlLike(f.engine) {
			user += "@localhost"
		}
		if u := st.Users[user]; u == nil || u.Password != "first-password-1" {
			t.Error("the imported user doesn't sign in with its password")
		}
	}},
	{"slow queries", sqlEngine, func(t *testing.T, f *fixture) {
		f.writeFile(t, system.AccountDir(f.slug)+"/app.sql", sqlFile(map[string]int{"orders": 3}), system.Owner{User: f.slug, Group: f.slug})
		f.apply(t, "Import", action(f.db, Database.Name(), "import", ImportInput{Path: "app.sql"}))
		query := "SELECT * FROM orders WHERE email = 'someone@example.com' ORDER BY created"
		if mysqlLike(f.engine) {
			log := fmt.Sprintf("# Time: 2026-10-19T12:00:00.000000Z\n# User@Host: %[1]s[%[1]s] @ localhost []  Id: 8\n"+
				"# Query_time: 2.500000  Lock_time: 0.000100 Rows_sent: 1  Rows_examined: 250000\nuse %[2]s;\nSET timestamp=1760875200;\n%[3]s;\n",
				f.userName(), f.dbName(), query)
			f.writeFile(t, "/var/lib/racksail-db/"+f.name+"/log/slow.log", log+strings.Replace(log, "2.500000", "3.000000", 1), system.Owner{})
		} else {
			st := f.state(t, f.name)
			st.Stats = []SlowEntry{{Database: f.dbName(), User: f.userName(), Count: 4, QueryMS: 9000, MaxMS: 4000, RowsSent: 4, Query: "SELECT * FROM orders WHERE email = $1 ORDER BY created"}}
			if err := saveState(f.ctx, f.Machine, dataDirOf(f.name), st); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.m.collectSlow(f.ctx, time.Date(2026, 10, 19, 13, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		s := f.serverObj(t, f.srv)
		if len(s.Status.SlowQueries) != 1 {
			t.Fatalf("the digests: %+v", s.Status.SlowQueries)
		}
		d := s.Status.SlowQueries[0]
		if d.Database != f.dbName() || !strings.Contains(d.Fingerprint, "where email = ?") || strings.Contains(d.Example, "someone@") {
			t.Errorf("the digest: %+v", d)
		}
		if len(d.Suggestions) != 1 || !strings.Contains(d.Suggestions[0], "(") || !strings.Contains(d.Suggestions[0], "email") {
			t.Errorf("the suggestions: %v", d.Suggestions)
		}
		if !published(t, f.testEnv, EventSlowQueries, f.srv) {
			t.Error("the new slow queries weren't published")
		}
	}},
}

// TestConformance runs every capability's suite against every engine and
// version that offers it.
func TestConformance(t *testing.T) {
	for _, e := range engines {
		for _, v := range e.Versions {
			for _, s := range suites {
				if !s.for_(e.ID, v.Version) {
					continue
				}
				t.Run(e.ID+"-"+v.Version+"/"+s.name, func(t *testing.T) {
					t.Parallel()
					s.run(t, newFixture(t, e.ID, v.Version))
				})
			}
		}
	}
}

// TestCacheConformance runs the object cache's suite against every
// key-value engine: a cache for a site, dedicated to its account, reached
// on its socket alone.
func TestCacheConformance(t *testing.T) {
	for _, e := range engines {
		if e.sql() {
			continue
		}
		for _, v := range e.Versions {
			t.Run(e.ID+"-"+v.Version, func(t *testing.T) {
				t.Parallel()
				te := newEnv(t)
				ctx := context.Background()
				scope, slug := te.account(t)
				p := &provisioning{m: te.m}
				owner := capabilities.Owner{ID: store.NewID("site"), Kind: "web.site", Scope: scope}
				plan, err := p.Provision(ctx, te.Store, capabilities.DatabaseRequest{Owner: owner, Name: "cache", Engine: e.ID})
				if err != nil {
					t.Fatal(err)
				}
				te.MustApply(t, changeset.Request{Title: "Cache", Changes: plan.Changes})
				srv := te.serverObj(t, plan.Database)
				if srv.Scope != scope || srv.Spec.Port != 0 || srv.Labels[capabilities.OwnerLabel] != string(owner.ID) {
					t.Fatalf("the cache: %+v %+v", srv.Meta, srv.Spec)
				}
				unit := te.readFile(t, "/etc/systemd/system/racksail-db-"+srv.Spec.Name+".service")
				for _, want := range []string{"User=" + slug, "Slice=racksail-accounts-" + slug + ".slice", "ProtectSystem=strict", "SocketBindDeny=any"} {
					if !strings.Contains(unit, want) {
						t.Errorf("the cache's unit lacks %s:\n%s", want, unit)
					}
				}
				te.RequireUnit(t, "racksail-db-"+srv.Spec.Name+".service", "active")
				conn, err := p.Connection(ctx, te.Store, plan.Database)
				if err != nil || conn != plan.Connection || conn.Family != capabilities.DatabaseKeyValue || conn.Socket == "" || conn.Port != 0 {
					t.Errorf("the connection: %+v (%v)", conn, err)
				}
				release, err := p.Release(ctx, te.Store, owner.ID)
				if err != nil || len(release) != 1 {
					t.Fatalf("release: %+v %v", release, err)
				}
				te.MustApply(t, changeset.Request{Title: "Release", Changes: release})
				te.Settle(t)
				if te.exists("/var/lib/racksail-db/" + srv.Spec.Name) {
					t.Error("the released cache's files are left")
				}
			})
		}
	}
}
