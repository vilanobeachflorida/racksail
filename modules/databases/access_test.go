package databases

import (
	"context"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// ownerOf is an account's owner, who signs in to manage the account alone.
func ownerOf(scope store.Scope) *auth.Actor {
	return &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "owner", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: scope}}}
}

// TestGrantsReachOnlyWhatTheGiverReads keeps an account's owner from giving
// the account's users databases of the server's own.
func TestGrantsReachOnlyWhatTheGiverReads(t *testing.T) {
	te := newEnv(t)
	scope, slug := te.account(t)
	srv := te.server(t, "main", engineMariaDB, "")
	secret, own := store.NewID("db"), store.NewID("db")
	te.apply(t, "Databases",
		create(t, Database.Name(), secret, store.ServerScope(), DatabaseSpec{Server: srv, Name: "platform_secrets"}, nil),
		create(t, Database.Name(), own, scope, DatabaseSpec{Server: srv, Name: slug + "_shop"}, nil),
	)
	owner := ownerOf(scope)
	user := store.NewID("dbuser")
	spec := UserSpec{Server: srv, Username: slug + "_x", Grants: []Grant{{Database: own, Access: accessAll}, {Database: secret, Access: accessAll}}}
	cs, err := te.Submit(t, changeset.Request{Actor: owner, Changes: []changeset.Change{create(t, User.Name(), user, scope, spec, map[string]string{"password": "a-long-password-1"})}})
	if err == nil && cs.State == changeset.StateApplied {
		t.Fatal("an account's owner gave its user a database of the server's own")
	}
	if privs := te.state(t, "main").Grants[slug+"_x@localhost"]["platform_secrets"]; len(privs) > 0 {
		t.Fatalf("the server granted %v", privs)
	}

	// The server's admin may give it, and the owner may then change the
	// user's limits without losing it.
	te.apply(t, "Create the user", create(t, User.Name(), user, scope, spec, map[string]string{"password": "a-long-password-1"}))
	u := te.userObj(t, user)
	changed := u.Spec
	changed.MaxConnections = 5
	if _, err := te.Submit(t, changeset.Request{Actor: owner, Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: User.Name(), ID: user, Revision: u.Revision, Spec: mustJSON(changed)}}}); err != nil {
		t.Errorf("changing a granted user's limits: %v", err)
	}
}

// TestAdminerSignsInOnlyAsReadableUsers keeps an account's owner from
// opening Adminer as a user of the server's own.
func TestAdminerSignsInOnlyAsReadableUsers(t *testing.T) {
	f := newFixture(t, engineMariaDB, "11.8")
	f.SetAvailable(t, "web", true)
	f.apply(t, "Set up Adminer", create(t, Adminer.Name(), store.NewID(Adminer.Info().Prefix), store.ServerScope(), AdminerSpec{}, nil))
	reporting := store.NewID("dbuser")
	f.apply(t, "A reporting user of the server's",
		create(t, User.Name(), reporting, store.ServerScope(), UserSpec{Server: f.srv, Username: "reporting", Grants: []Grant{{Database: f.db, Access: accessAll}}}, map[string]string{"password": "reporting-password"}),
	)
	ctx := auth.WithAuthorizer(auth.WithActor(context.Background(), ownerOf(f.scope)), f.Services.Authorizer)
	link, err := f.m.openAdminer(ctx, f.Services, f.db, "", true)
	if err != nil || link.Username != f.userName() {
		t.Fatalf("the owner opens Adminer as %q: %v", link.Username, err)
	}
	if link, err := f.m.openAdminer(ctx, f.Services, f.db, reporting, true); err == nil {
		t.Errorf("the owner opened Adminer as the server's user %q", link.Username)
	}
	// With the account's user unable to change the database, the server's
	// user still isn't offered.
	u := f.userObj(t, f.user)
	spec := u.Spec
	spec.Grants = []Grant{{Database: f.db, Access: accessReadOnly}}
	f.apply(t, "Read only", changeset.Change{Op: changeset.OpUpdate, Kind: User.Name(), ID: f.user, Spec: mustJSON(spec)})
	if link, err := f.m.openAdminer(ctx, f.Services, f.db, "", true); !ErrNoUserForAdminer.Is(err) {
		t.Errorf("the owner opened Adminer as %q: %v", link.Username, err)
	}
	// The server's admin may sign in as it.
	admin := auth.WithAuthorizer(auth.WithActor(context.Background(), f.Admin), f.Services.Authorizer)
	if link, err := f.m.openAdminer(admin, f.Services, f.db, "", true); err != nil || link.Username != "reporting" {
		t.Errorf("the admin opens Adminer as %q: %v", link.Username, err)
	}
}

// TestAccountsUseSharedServers lets an account's owner, who can't read the
// shared servers, see where databases can go and make them there.
func TestAccountsUseSharedServers(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	scope, slug := te.account(t)
	reports := te.server(t, "reports", enginePostgreSQL, "")
	main := store.NewID(Server.Info().Prefix)
	te.apply(t, "The default server", create(t, Server.Name(), main, store.ServerScope(), ServerSpec{Name: "main", Engine: engineMariaDB, Default: true}, nil))
	te.apply(t, "A cache", create(t, Server.Name(), store.NewID(Server.Info().Prefix), store.ServerScope(), ServerSpec{Name: "cache", Engine: engineValkey}, nil))

	places, err := placements(ctx, te.Store, scope)
	if err != nil || len(places) != 2 || places[0].ID != main || !places[0].Default || !places[0].Shared || places[1].ID != reports || places[1].Default {
		t.Fatalf("the places: %+v %v", places, err)
	}

	owner := ownerOf(scope)
	db, pgdb, user := store.NewID("db"), store.NewID("db"), store.NewID("dbuser")
	cs, err := te.Submit(t, changeset.Request{Actor: owner, Changes: []changeset.Change{
		create(t, Database.Name(), db, scope, DatabaseSpec{Name: slug + "_shop"}, nil),
		create(t, Database.Name(), pgdb, scope, DatabaseSpec{Server: reports, Name: slug + "_stats"}, nil),
	}})
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("the owner's databases: %v %v", cs.Error, err)
	}
	if d := te.dbObj(t, db); d.Spec.Server != main {
		t.Errorf("a database naming no server went on %s", d.Spec.Server)
	}
	cs, err = te.Submit(t, changeset.Request{Actor: owner, Changes: []changeset.Change{
		create(t, User.Name(), user, scope, UserSpec{Username: slug + "_stats", Grants: []Grant{{Database: pgdb, Access: accessAll}}}, map[string]string{"password": "a-long-password-1"}),
	}})
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("the owner's user: %v %v", cs.Error, err)
	}
	if u := te.userObj(t, user); u.Spec.Server != reports {
		t.Errorf("a user naming no server went on %s", u.Spec.Server)
	}
	if _, ok := te.state(t, "reports").Users[slug+"_stats"]; !ok {
		t.Error("the user isn't on the server")
	}
}

// TestDumpsKeepToArchives loads only the agent's own files from where
// archives and backups are made, and dumps over nothing else there.
func TestDumpsKeepToArchives(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	_, slug := te.account(t)
	te.server(t, "main", engineMariaDB, "")
	ref := ServerRef{Name: "main", Engine: engineMariaDB, Version: "11.8"}
	if err := te.Machine.Backend().Files.Mkdir(ctx, transferDir, 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	te.writeFile(t, transferDir+"/theirs.sql", "SELECT 1;\n", system.Owner{User: slug, Group: slug})
	te.writeFile(t, transferDir+"/ours.sql", "SELECT 1;\n", system.Owner{})
	check := agent.CallOptions{Check: true}
	if _, err := LoadDump.Call(ctx, te.Agent, LoadInput{Server: ref, Database: "shop", From: FilePlace{Place: placeDir, Path: transferDir + "/theirs.sql"}}, check); !ErrBadPath.Is(err) {
		t.Errorf("loading an account's file from where archives are made: %v", err)
	}
	if _, err := LoadDump.Call(ctx, te.Agent, LoadInput{Server: ref, Database: "shop", From: FilePlace{Place: placeDir, Path: transferDir + "/ours.sql"}}, check); err != nil {
		t.Errorf("loading a dump of the agent's: %v", err)
	}
	if _, err := DumpDatabase.Call(ctx, te.Agent, DumpOpInput{Server: ref, Database: "shop", To: FilePlace{Place: placeDir, Path: transferDir + "/theirs.sql"}}, agent.CallOptions{}); !ErrBadPath.Is(err) {
		t.Errorf("dumping over an account's file: %v", err)
	}
	if _, err := LoadDump.Call(ctx, te.Agent, LoadInput{Server: ref, Database: "shop", From: FilePlace{Place: placeDir, Path: "/var/lib/racksail/secrets/key"}}, check); err == nil {
		t.Error("loading the panel's secrets")
	}
}

// TestCrossScopeGrantsNeverWiden keeps an account's owner from widening a
// grant the server's admin gave on a database of the server's own, and
// someone who may only read such a database from letting users change it.
func TestCrossScopeGrantsNeverWiden(t *testing.T) {
	te := newEnv(t)
	scope, slug := te.account(t)
	srv := te.server(t, "main", engineMariaDB, "")
	secret := store.NewID("db")
	te.apply(t, "Databases", create(t, Database.Name(), secret, store.ServerScope(), DatabaseSpec{Server: srv, Name: "platform_secrets"}, nil))
	user := store.NewID("dbuser")
	login := slug + "_x@localhost"
	te.apply(t, "Create the user", create(t, User.Name(), user, scope,
		UserSpec{Server: srv, Username: slug + "_x", Grants: []Grant{{Database: secret, Access: accessReadWrite}}},
		map[string]string{"password": "a-long-password-1"}))
	readWrite := slices.Clone(te.state(t, "main").Grants[login]["platform_secrets"])

	owner := ownerOf(scope)
	update := func(actor *auth.Actor, access string) (*changeset.ChangeSet, error) {
		u := te.userObj(t, user)
		spec := u.Spec
		spec.Grants = []Grant{{Database: secret, Access: access}}
		return te.Submit(t, changeset.Request{Actor: actor, Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: User.Name(), ID: user, Revision: u.Revision, Spec: mustJSON(spec)}}})
	}
	if cs, err := update(owner, accessAll); err == nil && cs.State == changeset.StateApplied {
		t.Fatal("an account's owner widened a grant on a database of the server's own")
	}
	if got := te.state(t, "main").Grants[login]["platform_secrets"]; !slices.Equal(got, readWrite) {
		t.Fatalf("the server granted %v, want %v", got, readWrite)
	}
	if cs, err := update(owner, accessReadOnly); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("narrowing the grant: %v", err)
	}
	if cs, err := update(owner, accessReadWrite); err == nil && cs.State == changeset.StateApplied {
		t.Fatal("an account's owner widened a narrowed grant back")
	}

	// Someone who may read the server's databases but not change them may
	// give read access alone.
	reader := ownerOf(scope)
	reader.Grants = append(reader.Grants, auth.Grant{Role: auth.RoleReadOnly, Scope: store.ServerScope()})
	other := store.NewID("dbuser")
	spec := UserSpec{Server: srv, Username: slug + "_y", Grants: []Grant{{Database: secret, Access: accessReadWrite}}}
	_, err := te.Submit(t, changeset.Request{Actor: reader, Changes: []changeset.Change{create(t, User.Name(), other, scope, spec, map[string]string{"password": "a-long-password-2"})}})
	if e := i18n.From(err); err == nil || !slices.ContainsFunc(e.Fields, func(f i18n.FieldError) bool { return f.Code == ErrGrantTooWide.Code }) {
		t.Fatalf("a reader let a user change a database of the server's own: %v", err)
	}
	spec.Grants[0].Access = accessReadOnly
	if cs, err := te.Submit(t, changeset.Request{Actor: reader, Changes: []changeset.Change{create(t, User.Name(), other, scope, spec, map[string]string{"password": "a-long-password-2"})}}); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("a reader giving read access: %v", err)
	}
}

// TestOwnersDeleteDatabasesTheServerUses lets an account's owner delete a
// database of the account that a user of the server's own may use, which
// keeps no access to it on the server.
func TestOwnersDeleteDatabasesTheServerUses(t *testing.T) {
	te := newEnv(t)
	scope, slug := te.account(t)
	srv := te.server(t, "main", engineMariaDB, "")
	own := store.NewID("db")
	te.apply(t, "A database", create(t, Database.Name(), own, scope, DatabaseSpec{Server: srv, Name: slug + "_shop"}, nil))
	reporting := store.NewID("dbuser")
	te.apply(t, "A user of the server's", create(t, User.Name(), reporting, store.ServerScope(),
		UserSpec{Server: srv, Username: "reporting", Grants: []Grant{{Database: own, Access: accessReadOnly}}}, map[string]string{"password": "reporting-password"}))
	if privs := te.state(t, "main").Grants["reporting@localhost"][slug+"_shop"]; len(privs) == 0 {
		t.Fatal("the server's user has no access to the database")
	}
	db := te.dbObj(t, own)
	cs, err := te.Submit(t, changeset.Request{Actor: ownerOf(scope), Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Database.Name(), ID: own, Revision: db.Revision}}})
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("the owner deleting the database: %v", err)
	}
	if privs := te.state(t, "main").Grants["reporting@localhost"][slug+"_shop"]; len(privs) > 0 {
		t.Errorf("the server kept %v for the deleted database", privs)
	}
	// The server's admin can still change the user.
	u := te.userObj(t, reporting)
	spec := u.Spec
	spec.MaxConnections = 3
	te.apply(t, "Limit the user", changeset.Change{Op: changeset.OpUpdate, Kind: User.Name(), ID: reporting, Revision: u.Revision, Spec: mustJSON(spec)})
}
