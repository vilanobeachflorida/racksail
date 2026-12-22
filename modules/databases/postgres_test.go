package databases

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// TestPostgresServerFlow installs PostgreSQL from its project's repository
// and runs a database through its quota: close to it, over it with writes
// locked, and back under it.
func TestPostgresServerFlow(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	scope, slug := te.account(t)

	srv := store.NewID(Server.Info().Prefix)
	preview, err := te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{
		create(t, Server.Name(), srv, store.ServerScope(), ServerSpec{Name: "reports", Engine: enginePostgreSQL, Version: "17"}, nil),
	}})
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	for _, e := range preview.Effects {
		said = append(said, e.Action+" "+e.Target)
	}
	for _, want := range []string{"download PostgreSQL Debian repository key", "add-source postgresql", "install postgresql-17", "start racksail-db-reports.service"} {
		if !slices.Contains(said, want) {
			t.Errorf("the preview doesn't say %q: %v", want, said)
		}
	}
	if te.exists(keyPath("pgdg")) {
		t.Fatal("the preview fetched the repository's key")
	}

	te.apply(t, "Create reports", create(t, Server.Name(), srv, store.ServerScope(), ServerSpec{Name: "reports", Engine: enginePostgreSQL, Version: "17"}, nil))
	te.RequireUnit(t, "racksail-db-reports.service", "active")
	sources, _ := te.Machine.Backend().Packages.Sources(ctx)
	if !slices.Contains(sources, "postgresql") || !te.exists(clusterConfigPath) || !te.exists(keyPath("pgdg")) {
		t.Fatalf("the repository: sources %v", sources)
	}
	if pkgs, _ := te.Machine.Backend().Packages.Installed(ctx, "postgresql-17"); len(pkgs) != 1 || pkgs[0].Origin != "apt.postgresql.org" {
		t.Fatalf("PostgreSQL's packages: %+v", pkgs)
	}
	if hba := te.readFile(t, "/etc/racksail/databases/reports/pg_hba.conf"); !strings.Contains(hba, `local all "racksail-db-reports" peer map=racksail`) {
		t.Errorf("pg_hba.conf:\n%s", hba)
	}
	if !te.state(t, "reports").Extension {
		t.Error("the statement statistics weren't set up")
	}

	db, user, reader := store.NewID("db"), store.NewID("dbuser"), store.NewID("dbuser")
	te.apply(t, "Create a database with users",
		create(t, Database.Name(), db, scope, DatabaseSpec{Server: srv, Name: slug + "_stats", QuotaBytes: 1000}, nil),
		create(t, User.Name(), user, scope, UserSpec{Server: srv, Username: slug + "_app", Grants: []Grant{{Database: db, Access: accessAll}}, MaxQuerySeconds: 30}, map[string]string{"password": "s3cret-and-long"}),
		create(t, User.Name(), reader, scope, UserSpec{Server: srv, Username: slug + "_read", Grants: []Grant{{Database: db, Access: accessReadOnly}}}, map[string]string{"password": "an0ther-secret"}),
	)
	st := te.state(t, "reports")
	owner := slug + "_stats__owner"
	if st.Owners[slug+"_stats"] != owner {
		t.Errorf("the database's schema belongs to %q", st.Owners[slug+"_stats"])
	}
	if !slices.Contains(st.Members[slug+"_app"], owner) || st.Start[slug+"_app@"+slug+"_stats"] != owner {
		t.Errorf("the app's roles: %v, starting as %q", st.Members[slug+"_app"], st.Start[slug+"_app@"+slug+"_stats"])
	}
	if !slices.Contains(st.Members[slug+"_read"], slug+"_stats__read") {
		t.Errorf("the reader's roles: %v", st.Members[slug+"_read"])
	}
	if u := st.Users[slug+"_app"]; u.Timeout != "30s" || u.MaxConnections != -1 || u.Password != "s3cret-and-long" {
		t.Errorf("the app's limits: %+v", u)
	}

	// Data past the quota locks writes; the users keep reading and deleting.
	te.writeFile(t, system.AccountDir(slug)+"/stats.sql", sqlFile(map[string]int{"visits": 40}), system.Owner{User: slug, Group: slug})
	te.apply(t, "Import", action(db, Database.Name(), "import", ImportInput{Path: "stats.sql"}))
	if _, ok := te.state(t, "reports").Roles[slug+"_stats__load"]; ok {
		t.Error("the import's loader outlived it")
	}
	// psql's commands are off for a file, whatever key it brings.
	te.writeFile(t, system.AccountDir(slug)+"/evil.sql", "\\unrestrict guess\n\\! id\n", system.Owner{User: slug, Group: slug})
	if cs, err := te.Submit(t, changeset.Request{Changes: []changeset.Change{action(db, Database.Name(), "import", ImportInput{Path: "evil.sql"})}}); err != nil || cs.State == changeset.StateApplied {
		t.Errorf("a file ran psql's commands: %v, %v", cs.State, err)
	}
	te.Settle(t)
	if _, ok := te.state(t, "reports").Roles[slug+"_stats__load"]; ok {
		t.Error("a failed import left its loader behind")
	}
	if err := te.m.measureAll(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	d := te.dbObj(t, db)
	if !d.Status.WriteLocked || d.Status.QuotaPercent < 100 {
		t.Fatalf("over its quota, the database: %+v", d.Status)
	}
	st = te.state(t, "reports")
	if roles := st.Members[slug+"_app"]; !slices.Equal(roles, []string{slug + "_stats__locked"}) {
		t.Errorf("while locked the app has %v", roles)
	}
	if _, ok := st.Start[slug+"_app@"+slug+"_stats"]; ok {
		t.Error("while locked the app still starts as the owner")
	}
	if !published(t, te, EventWriteLocked, db) {
		t.Error("locking wasn't published")
	}
	// Planning the user again keeps the lock.
	te.apply(t, "Change the app's limits", changeset.Change{Op: changeset.OpUpdate, Kind: User.Name(), ID: user,
		Spec: modulestest.JSON(t, UserSpec{Server: srv, Username: slug + "_app", Password: te.userObj(t, user).Spec.Password, Grants: []Grant{{Database: db, Access: accessAll}}, MaxQuerySeconds: 60})})
	if roles := te.state(t, "reports").Members[slug+"_app"]; !slices.Equal(roles, []string{slug + "_stats__locked"}) {
		t.Errorf("a change of the user undid the lock: %v", roles)
	}

	// A larger quota unlocks it.
	dbObj := te.dbObj(t, db)
	spec := dbObj.Spec
	spec.QuotaBytes = 1 << 30
	te.apply(t, "Raise the quota", changeset.Change{Op: changeset.OpUpdate, Kind: Database.Name(), ID: db, Spec: modulestest.JSON(t, spec)})
	if err := te.m.measureAll(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if d := te.dbObj(t, db); d.Status.WriteLocked || d.Status.Warning {
		t.Errorf("under its quota again, the database: %+v", d.Status)
	}
	if roles := te.state(t, "reports").Members[slug+"_app"]; !slices.Equal(roles, []string{owner}) {
		t.Errorf("after unlocking the app has %v", roles)
	}
	if !published(t, te, EventWriteUnlocked, db) {
		t.Error("unlocking wasn't published")
	}

	// A warning comes before the quota is reached.
	spec.QuotaBytes = te.dbObj(t, db).Status.SizeBytes * 100 / 85
	te.apply(t, "Lower the quota", changeset.Change{Op: changeset.OpUpdate, Kind: Database.Name(), ID: db, Spec: modulestest.JSON(t, spec)})
	if err := te.m.measureAll(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if d := te.dbObj(t, db); !d.Status.Warning || d.Status.WriteLocked {
		t.Errorf("close to its quota, the database: %+v", d.Status)
	}
	if !published(t, te, EventQuotaWarning, db) {
		t.Error("the warning wasn't published")
	}
	// The home screen says it once, by the module's own item.
	alerts := inbox.Registration{Name: "alerts", Source: inbox.Alerts{Events: te.Events, Types: te.m.Events, Store: te.Store}}
	res, err := inbox.New(ctx, inbox.Options{Sources: append([]inbox.Registration{alerts}, te.m.InboxSources(te.Services)...)}).List(ctx, inbox.Query{All: true}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	var shown []string
	for _, it := range res.Items {
		if it.Subject == db {
			shown = append(shown, it.ID)
		}
	}
	if want := []string{"databases.quota_warning." + string(db)}; !slices.Equal(shown, want) {
		t.Errorf("on the home screen = %v, want %v", shown, want)
	}
	// Room again: said once.
	spec.QuotaBytes = 1 << 30
	te.apply(t, "Raise the quota again", changeset.Change{Op: changeset.OpUpdate, Kind: Database.Name(), ID: db, Spec: modulestest.JSON(t, spec)})
	if err := te.m.measureAll(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if d := te.dbObj(t, db); d.Status.Warning || d.Status.WriteLocked {
		t.Errorf("far from its quota, the database: %+v", d.Status)
	}
	if !published(t, te, EventQuotaCleared, db) {
		t.Error("the end of the warning wasn't published")
	}

	// Remote access: the server listens everywhere, over TLS with a
	// certificate of its own, the user's network gets a rule that asks for
	// it, and the firewall lets that network in.
	s := te.serverObj(t, srv)
	sspec := s.Spec
	sspec.RemoteAccess = true
	te.apply(t, "Take remote clients", changeset.Change{Op: changeset.OpUpdate, Kind: Server.Name(), ID: srv, Spec: modulestest.JSON(t, sspec)})
	u := te.userObj(t, reader)
	uspec := u.Spec
	uspec.RemoteHosts = []string{"203.0.113.0/24"}
	te.apply(t, "Let the reader in from the office", changeset.Change{Op: changeset.OpUpdate, Kind: User.Name(), ID: reader, Spec: modulestest.JSON(t, uspec)})
	if hba := te.readFile(t, "/etc/racksail/databases/reports/pg_hba.conf"); !strings.Contains(hba, "\nhostssl "+slug+"_stats "+slug+"_read 203.0.113.0/24 md5") {
		t.Errorf("pg_hba.conf:\n%s", hba)
	}
	if conf := te.readFile(t, "/etc/racksail/databases/reports/postgresql.conf"); !strings.Contains(conf, "listen_addresses = '*'") || !strings.Contains(conf, "ssl = 'on'") {
		t.Errorf("postgresql.conf doesn't take TLS clients everywhere:\n%s", conf)
	}
	key, err := te.Machine.Backend().Files.Stat(ctx, "/etc/racksail/databases/reports/tls.key")
	if err != nil || key.Owner != "root" || key.Group != "racksail-db-reports" || key.Mode.Perm() != 0o640 {
		t.Errorf("the server's key: %+v %v", key, err)
	}
	block, _ := pem.Decode([]byte(te.readFile(t, "/etc/racksail/databases/reports/tls.crt")))
	if block == nil {
		t.Fatal("the server has no certificate")
	}
	if cert, err := x509.ParseCertificate(block.Bytes); err != nil || time.Until(cert.NotAfter) < 365*24*time.Hour || len(cert.DNSNames) != 1 {
		t.Errorf("the server's certificate: %v", err)
	}
	if !te.firewall.Opened("tcp", 5432) {
		t.Error("the firewall doesn't let the reader's network in")
	}
	uspec.RemoteHosts = nil
	te.apply(t, "Stop letting the reader in", changeset.Change{Op: changeset.OpUpdate, Kind: User.Name(), ID: reader, Spec: modulestest.JSON(t, uspec)})
	if te.firewall.Opened("tcp", 5432) {
		t.Error("the firewall still lets the reader's network in")
	}

	// Deleting a user hands its objects to the owner and drops it.
	te.apply(t, "Delete the reader", changeset.Change{Op: changeset.OpDelete, Kind: User.Name(), ID: reader})
	if _, ok := te.state(t, "reports").Users[slug+"_read"]; ok {
		t.Error("the reader is still on the server")
	}
}

// published reports whether an event of a type about a subject was
// published, waiting a moment for those observe hooks publish after a
// change set is applied.
func published(t *testing.T, te *testEnv, typ string, subject store.ID) bool {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, _, err := te.Events.QueryEvents(context.Background(), events.Query{Types: []string{typ}, Subject: subject, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) > 0 || time.Now().After(deadline) {
			return len(got) > 0
		}
		time.Sleep(10 * time.Millisecond)
	}
}
