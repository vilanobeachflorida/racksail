package databases

import (
	"context"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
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
