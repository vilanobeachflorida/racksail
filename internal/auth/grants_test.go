package auth

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func TestCanGrant(t *testing.T) {
	ctx := context.Background()
	reseller, customer, other := store.NewID("rsl"), store.NewID("acct"), store.NewID("acct")
	site := store.NewID("site")
	az := NewRoleAuthorizer(owners{customer: reseller})

	admin := &Actor{Grants: []Grant{{Role: RoleAdmin, Scope: store.ServerScope(), Permissions: []Permission{PermImpersonate}}}}
	res := &Actor{Grants: []Grant{{Role: RoleReseller, Scope: store.ResellerScope(reseller)}}}
	owner := &Actor{Grants: []Grant{{Role: RoleOwner, Scope: store.AccountScope(customer)}}}
	helper := &Actor{Grants: []Grant{{Role: RoleCollaborator, Scope: store.AccountScope(customer), Permissions: []Permission{"web.*", "core.user.create"}}}}
	siteHelper := &Actor{Grants: []Grant{{Role: RoleCollaborator, Scope: store.AccountScope(customer), Object: site, Permissions: []Permission{"web.site.read", "web.site.deploy"}}}}
	viewer := &Actor{Grants: []Grant{{Role: RoleReadOnly, Scope: store.ServerScope()}}}
	limited := &Actor{Grants: []Grant{{Role: RoleOwner, Scope: store.AccountScope(customer), Limit: []string{"*.read"}}}}

	ownerOf := func(acct store.ID) Grant { return Grant{Role: RoleOwner, Scope: store.AccountScope(acct)} }
	tests := []struct {
		name  string
		actor *Actor
		grant Grant
		allow bool
	}{
		{"admin gives admin", admin, Grant{Role: RoleAdmin, Scope: store.ServerScope()}, true},
		{"admin passes on impersonation", admin, Grant{Role: RoleAdmin, Scope: store.ServerScope(), Permissions: []Permission{PermImpersonate}}, true},
		{"admin can't pass on override", admin, Grant{Role: RoleAdmin, Scope: store.ServerScope(), Permissions: []Permission{PermOverride}}, false},
		{"reseller gives owner of customer", res, ownerOf(customer), true},
		{"reseller gives reseller of own", res, Grant{Role: RoleReseller, Scope: store.ResellerScope(reseller)}, true},
		{"reseller can't give owner elsewhere", res, ownerOf(other), false},
		{"reseller can't give admin", res, Grant{Role: RoleAdmin, Scope: store.ServerScope()}, false},
		{"reseller can't pass on impersonation", res, Grant{Role: RoleReseller, Scope: store.ResellerScope(reseller), Permissions: []Permission{PermImpersonate}}, false},
		{"owner gives owner", owner, ownerOf(customer), true},
		{"owner gives collaborator on a site", owner, Grant{Role: RoleCollaborator, Scope: store.AccountScope(customer), Object: site, Permissions: []Permission{"web.site.deploy"}}, true},
		{"owner can't reach another account", owner, ownerOf(other), false},
		{"collaborator can't give owner", helper, ownerOf(customer), false},
		{"collaborator gives within its permissions", helper, Grant{Role: RoleCollaborator, Scope: store.AccountScope(customer), Permissions: []Permission{"web.site.read"}}, true},
		{"collaborator can't widen", helper, Grant{Role: RoleCollaborator, Scope: store.AccountScope(customer), Permissions: []Permission{"mail.*"}}, false},
		{"collaborator can't give read-only on everything", helper, Grant{Role: RoleReadOnly, Scope: store.AccountScope(customer)}, false},
		{"site helper passes on the same site", siteHelper, Grant{Role: RoleCollaborator, Scope: store.AccountScope(customer), Object: site, Permissions: []Permission{"web.site.read"}}, true},
		{"site helper can't pass on the account", siteHelper, Grant{Role: RoleCollaborator, Scope: store.AccountScope(customer), Permissions: []Permission{"web.site.read"}}, false},
		{"viewer gives read-only", viewer, Grant{Role: RoleReadOnly, Scope: store.AccountScope(other)}, true},
		{"viewer can't give owner", viewer, ownerOf(other), false},
		{"limited owner gives read-only", limited, Grant{Role: RoleReadOnly, Scope: store.AccountScope(customer)}, true},
		{"limited owner can't give owner", limited, ownerOf(customer), false},
		{"limited owner gives a limited owner", limited, Grant{Role: RoleOwner, Scope: store.AccountScope(customer), Limit: []string{"web.site.read"}}, true},
		{"a role off its level", admin, Grant{Role: RoleOwner, Scope: store.ServerScope()}, false},
		{"reseller can't name the server's", res, Grant{Role: RoleCollaborator, Scope: store.ResellerScope(reseller), Permissions: []Permission{"core.signin_policy.update"}}, false},
		{"admin passes on the server's", admin, Grant{Role: RoleCollaborator, Scope: store.ServerScope(), Permissions: []Permission{"core.signin_policy.update"}}, true},
	}
	for _, tt := range tests {
		err := az.CanGrant(ctx, tt.actor, tt.grant)
		if (err == nil) != tt.allow {
			t.Errorf("%s: %v", tt.name, err)
		}
	}
	if err := az.CanGrant(ctx, nil, ownerOf(customer)); !errors.Is(err, i18n.ErrUnauthenticated) {
		t.Errorf("nobody: %v", err)
	}
	// Holding every special permission, as the server's console does,
	// passes each of them on; changing the list given changes nothing.
	every := SpecialPermissions()
	console := &Actor{Grants: []Grant{{Role: RoleAdmin, Scope: store.ServerScope(), Permissions: every}}}
	if err := az.CanGrant(ctx, console, Grant{Role: RoleAdmin, Scope: store.ServerScope(), Permissions: every}); err != nil {
		t.Errorf("every special permission: %v", err)
	}
	kept := slices.Clone(special)
	every[0] = "web.site.read"
	if !slices.Equal(special, kept) {
		t.Error("SpecialPermissions gives the list itself")
	}
}

// A grant passes on only what its own scope carries: a reseller's patterns
// match what belongs to the whole server, and an owner's what changes the
// account, but neither grant carries those, so neither passes them on.
func TestGrantablePassesOnWhatItsScopeCarries(t *testing.T) {
	reseller, acct := store.NewID("rsl"), store.NewID("acct")
	for _, tc := range []struct {
		name   string
		holder Grant
		given  Grant
		ok     bool
	}{
		{"the server's, from a reseller", Grant{Role: RoleReseller, Scope: store.ResellerScope(reseller)},
			Grant{Role: RoleCollaborator, Scope: store.ResellerScope(reseller), Permissions: []Permission{"core.signin_policy.update"}}, false},
		{"the server's by pattern, from a reseller", Grant{Role: RoleReseller, Scope: store.ResellerScope(reseller)},
			Grant{Role: RoleCollaborator, Scope: store.ResellerScope(reseller), Permissions: []Permission{"storage.*"}}, false},
		{"changing the account, from its owner", Grant{Role: RoleOwner, Scope: store.AccountScope(acct)},
			Grant{Role: RoleCollaborator, Scope: store.AccountScope(acct), Permissions: []Permission{"core.account.update"}}, false},
		{"reading the account, from its owner", Grant{Role: RoleOwner, Scope: store.AccountScope(acct)},
			Grant{Role: RoleCollaborator, Scope: store.AccountScope(acct), Permissions: []Permission{"core.account.read"}}, true},
		{"sites, from a reseller", Grant{Role: RoleReseller, Scope: store.ResellerScope(reseller)},
			Grant{Role: RoleCollaborator, Scope: store.ResellerScope(reseller), Permissions: []Permission{"web.*"}}, true},
		{"the server's, from an admin", Grant{Role: RoleAdmin, Scope: store.ServerScope()},
			Grant{Role: RoleCollaborator, Scope: store.ServerScope(), Permissions: []Permission{"core.signin_policy.update"}}, true},
	} {
		if got := grantable(tc.holder, tc.given); got != tc.ok {
			t.Errorf("%s: grantable = %v", tc.name, got)
		}
	}
}

func TestLimitsAndAccountLevel(t *testing.T) {
	ctx := context.Background()
	acct := store.NewID("acct")
	az := NewRoleAuthorizer(nil)
	target := Target{Scope: store.AccountScope(acct), Object: acct}
	owner := &Actor{Grants: []Grant{{Role: RoleOwner, Scope: store.AccountScope(acct)}}}
	if err := az.Authorize(ctx, owner, "core.account.read", target); err != nil {
		t.Errorf("owners see their account: %v", err)
	}
	for _, perm := range []Permission{"core.account.update", "core.account.delete"} {
		if err := az.Authorize(ctx, owner, perm, target); err == nil {
			t.Errorf("owners can't %s", perm)
		}
	}
	named := &Actor{Grants: []Grant{{Role: RoleCollaborator, Scope: store.AccountScope(acct), Permissions: []Permission{"core.account.update"}}}}
	if err := az.Authorize(ctx, named, "core.account.update", target); err == nil {
		t.Error("naming an account permission doesn't carry it on an account")
	}
	token := &Actor{Grants: []Grant{{Role: RoleOwner, Scope: store.AccountScope(acct), Limit: []string{"web.*", "dns.zone.read"}}}}
	for perm, want := range map[Permission]bool{"web.site.deploy": true, "dns.zone.read": true, "dns.zone.update": false, "mail.mailbox.read": false} {
		if err := az.Authorize(ctx, token, perm, Target{Scope: store.AccountScope(acct)}); (err == nil) != want {
			t.Errorf("limited %s: %v", perm, err)
		}
	}
}

// Everyone may see their own user, and people in the panel change their
// profile and SSH keys, but an API token narrowed to other things gets no
// more of its user than its narrowing allows.
func TestOwnUser(t *testing.T) {
	ctx := context.Background()
	az := NewRoleAuthorizer(nil)
	acct, me := store.NewID("acct"), store.NewID("user")
	mine := Target{Scope: store.AccountScope(acct), Object: me}
	viewer := []Grant{{Role: RoleReadOnly, Scope: store.AccountScope(store.NewID("acct"))}}
	for _, tc := range []struct {
		name  string
		actor *Actor
		perm  Permission
		allow bool
	}{
		{"person reads", &Actor{Type: ActorUser, ID: me, Grants: viewer}, PermUserRead, true},
		{"person changes their profile", &Actor{Type: ActorUser, ID: me, Grants: viewer}, PermUserUpdateProfile, true},
		{"person changes their roles", &Actor{Type: ActorUser, ID: me, Grants: viewer}, PermUserUpdate, false},
		{"impersonator reads", &Actor{Type: ActorUser, ID: me, Impersonator: store.NewID("user")}, PermUserRead, true},
		{"impersonator adds a key", &Actor{Type: ActorUser, ID: me, Impersonator: store.NewID("user")}, PermUserAddSSHKey, false},
		{"token reads", &Actor{Type: ActorToken, User: me}, PermUserRead, true},
		{"token adds a key", &Actor{Type: ActorToken, User: me}, PermUserAddSSHKey, false},
		{"token kept to reads", &Actor{Type: ActorToken, User: me, Limit: []string{"*.read"}}, PermUserRead, true},
		{"token kept to sites", &Actor{Type: ActorToken, User: me, Limit: []string{"web.*"}}, PermUserRead, false},
		{"token kept to an account", &Actor{Type: ActorToken, User: me, Accounts: []store.ID{acct}}, PermUserRead, false},
		{"automation reads the person responsible", &Actor{Type: ActorAutomation, ID: store.NewID("auwf"), User: me, Grants: viewer}, PermUserRead, false},
	} {
		if got := SelfAllowed(tc.actor, tc.perm); got != tc.allow {
			t.Errorf("%s: SelfAllowed = %v", tc.name, got)
		}
		if err := az.Authorize(ctx, tc.actor, tc.perm, mine); (err == nil) != tc.allow {
			t.Errorf("%s: Authorize = %v", tc.name, err)
		}
	}
	// A token whose grants reach its user still reads it through them.
	owner := &Actor{Type: ActorToken, User: me, Accounts: []store.ID{acct}, Limit: []string{"core.user.*"},
		Grants: []Grant{{Role: RoleOwner, Scope: store.AccountScope(acct), Limit: []string{"core.user.*"}}}}
	if err := az.Authorize(ctx, owner, PermUserRead, mine); err != nil {
		t.Errorf("a token whose grants reach its user = %v", err)
	}
}

// People and tokens narrowed to nothing use add-ons as their scope says,
// but what an add-on's routes do is the add-on's to say: a token kept to
// some permissions uses them only when it names add-ons' use, and one kept
// to some accounts never those of the whole server.
func TestAddonsAllowed(t *testing.T) {
	me, acct := store.NewID("user"), store.NewID("acct")
	for _, tc := range []struct {
		name          string
		actor         *Actor
		server, owned bool
	}{
		{"nobody", nil, false, false},
		{"person", &Actor{Type: ActorUser, ID: me}, true, true},
		{"someone viewing as them", &Actor{Type: ActorUser, ID: me, Impersonator: store.NewID("user")}, true, true},
		{"token", &Actor{Type: ActorToken, User: me}, true, true},
		{"token kept to looking", &Actor{Type: ActorToken, User: me, Limit: []string{"*.read"}}, false, false},
		{"token kept to records", &Actor{Type: ActorToken, User: me, Limit: []string{"dns.record.read"}}, false, false},
		{"token kept to add-ons", &Actor{Type: ActorToken, User: me, Limit: []string{"dns.*", string(PermAddonUse)}}, true, true},
		{"token kept to a pattern of add-ons", &Actor{Type: ActorToken, User: me, Limit: []string{"core.addon.*"}}, true, true},
		{"token kept to anything", &Actor{Type: ActorToken, User: me, Limit: []string{"*"}}, true, true},
		{"token kept to an account", &Actor{Type: ActorToken, User: me, Accounts: []store.ID{acct}}, false, true},
		{"token kept to an account's records", &Actor{Type: ActorToken, User: me, Accounts: []store.ID{acct}, Limit: []string{"dns.*"}}, false, false},
	} {
		if got := AddonsAllowed(tc.actor, true); got != tc.server {
			t.Errorf("%s using the server's add-ons = %v", tc.name, got)
		}
		if got := AddonsAllowed(tc.actor, false); got != tc.owned {
			t.Errorf("%s using an account's add-ons = %v", tc.name, got)
		}
	}
	// No role carries it, so the permission matrix doesn't misstate who may
	// use add-ons.
	for _, p := range Permissions(nil) {
		if p.Name == PermAddonUse {
			t.Errorf("%s is registered", PermAddonUse)
		}
	}
}

func TestGrantValidation(t *testing.T) {
	acct := store.NewID("acct")
	for _, tc := range []struct {
		grant Grant
		ok    bool
	}{
		{Grant{Role: RoleAdmin, Scope: store.ServerScope()}, true},
		{Grant{Role: RoleAdmin, Scope: store.AccountScope(acct)}, false},
		{Grant{Role: RoleReseller, Scope: store.AccountScope(acct)}, false},
		{Grant{Role: RoleOwner, Scope: store.AccountScope(acct)}, true},
		{Grant{Role: RoleReadOnly, Scope: store.ServerScope()}, true},
		{Grant{Role: "root", Scope: store.ServerScope()}, false},
		{Grant{Role: RoleOwner, Scope: store.Scope{Level: store.ScopeAccount}}, false},
		{Grant{Role: RoleOwner, Scope: store.AccountScope(acct), Object: store.NewID("site")}, false},
		{Grant{Role: RoleCollaborator, Scope: store.AccountScope(acct), Object: store.NewID("site"), Permissions: []Permission{"web.site.deploy"}}, true},
		{Grant{Role: RoleCollaborator, Scope: store.AccountScope(acct), Permissions: []Permission{"Web Site"}}, false},
		{Grant{Role: RoleOwner, Scope: store.AccountScope(acct), Permissions: []Permission{PermOverride}}, false},
		{Grant{Role: RoleAdmin, Scope: store.ServerScope(), Permissions: []Permission{PermOverride}}, true},
		{Grant{Role: RoleOwner, Scope: store.AccountScope(acct), Limit: []string{"secrets.read"}}, false},
		// A grant names nothing its scope never carries.
		{Grant{Role: RoleCollaborator, Scope: store.ResellerScope(store.NewID("rsl")), Permissions: []Permission{"core.signin_policy.update"}}, false},
		{Grant{Role: RoleCollaborator, Scope: store.AccountScope(acct), Permissions: []Permission{"storage.*"}}, false},
		{Grant{Role: RoleCollaborator, Scope: store.ServerScope(), Permissions: []Permission{"core.signin_policy.update"}}, true},
		{Grant{Role: RoleCollaborator, Scope: store.AccountScope(acct), Permissions: []Permission{"core.account.update"}}, false},
		{Grant{Role: RoleCollaborator, Scope: store.AccountScope(acct), Permissions: []Permission{"core.account.read", "core.*"}}, true},
		{Grant{Role: RoleReseller, Scope: store.ResellerScope(store.NewID("rsl")), Permissions: []Permission{PermImpersonate}}, true},
		// Other roles than collaborators name special permissions only.
		{Grant{Role: RoleReadOnly, Scope: store.ServerScope(), Permissions: []Permission{"core.module.turn_on"}}, false},
		{Grant{Role: RoleReadOnly, Scope: store.ServerScope(), Permissions: []Permission{PermSecretsRead}}, true},
		{Grant{Role: RoleOwner, Scope: store.AccountScope(acct), Permissions: []Permission{"web.*"}}, false},
		{Grant{Role: RoleAdmin, Scope: store.ServerScope(), Permissions: []Permission{"web.site.delete"}}, false},
	} {
		err := tc.grant.Validate()
		if (err == nil) != tc.ok {
			t.Errorf("%+v: %v", tc.grant, err)
		}
	}
}

// A grant other than a collaborator's carries its role's patterns and the
// special permissions it names, and nothing else it names, so handing it
// out asks for everything it gives: someone who may give read-only access
// can't slip the server's modules in with it.
func TestOnlyCollaboratorsCarryNames(t *testing.T) {
	ctx := context.Background()
	az := NewRoleAuthorizer(nil)
	server := Target{Scope: store.ServerScope()}
	saved := Grant{Role: RoleReadOnly, Scope: store.ServerScope(), Permissions: []Permission{"core.module.turn_on", "core.user.delete", PermSecretsRead}}
	holder := &Actor{Grants: []Grant{saved}}
	for perm, want := range map[Permission]bool{"web.site.read": true, "core.module.turn_on": false, "core.user.delete": false, PermSecretsRead: true} {
		if err := az.Authorize(ctx, holder, perm, server); (err == nil) != want {
			t.Errorf("%s: %v", perm, err)
		}
	}
	if got := Patterns(holder); !slices.Equal(got, []string{"*.read", "secrets.read"}) {
		t.Errorf("patterns = %v", got)
	}
	if err := saved.Validate(); err == nil {
		t.Error("a read-only grant named ordinary permissions")
	}

	helpdesk := &Actor{Grants: []Grant{{Role: RoleCollaborator, Scope: store.ServerScope(),
		Permissions: []Permission{"core.user.read", "core.user.update", "core.user.create", "core.user.reset", "*.read"}}}}
	for _, perm := range []Permission{"core.module.turn_on", "core.module.update", "core.signin_policy.update", "core.user.delete"} {
		escalated := &Actor{Grants: []Grant{{Role: RoleReadOnly, Scope: store.ServerScope(), Permissions: []Permission{perm}}}}
		if az.Authorize(ctx, escalated, perm, server) == nil {
			t.Errorf("read-only access naming %s carries it", perm)
		}
	}
	// One saved before Validate refused it is judged by what it gives, so
	// whoever may give read-only access can still take it away.
	if err := az.CanGrant(ctx, helpdesk, Grant{Role: RoleReadOnly, Scope: store.ServerScope(), Permissions: []Permission{"core.module.turn_on"}}); err != nil {
		t.Errorf("taking away a saved grant = %v", err)
	}
	if err := az.CanGrant(ctx, helpdesk, saved); err == nil {
		t.Error("the special permission it names still takes holding it")
	}
	// Whatever a grant carries, giving it asks for: every permission a
	// grant permits is one an actor holding only its patterns has too.
	for _, g := range []Grant{
		saved,
		{Role: RoleOwner, Scope: store.AccountScope(store.NewID("acct")), Permissions: []Permission{"core.account.update", PermImpersonate}},
		{Role: RoleCollaborator, Scope: store.ServerScope(), Permissions: []Permission{"core.module.*", PermSecretsRead}},
	} {
		for _, perm := range []Permission{"web.site.read", "core.module.turn_on", "core.account.update", "core.user.delete", PermSecretsRead, PermImpersonate} {
			if permits(g, perm) && !matchAny(Patterns(&Actor{Grants: []Grant{g}}), string(perm)) {
				t.Errorf("%+v carries %s, which its patterns hide", g, perm)
			}
		}
	}
}

// A token carries no more of a grant than its person does: special
// permissions only when it names them, and nothing at all of a
// collaborator's grant that named only special ones, which without them
// would look at everything.
func TestForToken(t *testing.T) {
	ctx := context.Background()
	az := NewRoleAuthorizer(nil)
	acct := store.AccountScope(store.NewID("acct"))
	secretsOnly := Grant{Role: RoleCollaborator, Scope: acct, Permissions: []Permission{PermSecretsRead}}
	for _, tc := range []struct {
		name   string
		grant  Grant
		token  []string
		ok     bool
		allows []Permission
		denies []Permission
	}{
		{"named only special permissions", secretsOnly, nil, false, nil, nil},
		{"named only special permissions, narrowed", secretsOnly, []string{"web.*"}, false, nil, nil},
		{"the token names them too", secretsOnly, []string{"secrets.read"}, true, []Permission{PermSecretsRead}, []Permission{"web.site.read"}},
		{"named ordinary ones besides", Grant{Role: RoleCollaborator, Scope: acct, Permissions: []Permission{PermSecretsRead, "web.site.read"}}, nil, true,
			[]Permission{"web.site.read"}, []Permission{PermSecretsRead, "mail.mailbox.read"}},
		{"named nothing, and looks", Grant{Role: RoleCollaborator, Scope: acct}, nil, true, []Permission{"web.site.read"}, []Permission{"web.site.delete"}},
		{"an owner's role carries what it does", Grant{Role: RoleOwner, Scope: acct, Permissions: []Permission{PermImpersonate}}, nil, true,
			[]Permission{"web.site.delete"}, []Permission{PermImpersonate}},
		{"narrowed by the token", Grant{Role: RoleOwner, Scope: acct}, []string{"web.*"}, true, []Permission{"web.site.delete"}, []Permission{"mail.mailbox.read"}},
		{"nothing of the limit left", Grant{Role: RoleOwner, Scope: acct, Limit: []string{"*.read"}}, []string{"web.*"}, false, nil, nil},
	} {
		got, ok := ForToken(tc.grant, tc.token)
		if ok != tc.ok {
			t.Errorf("%s: ok = %v, %+v", tc.name, ok, got)
			continue
		}
		actor := &Actor{Grants: []Grant{got}, Limit: tc.token}
		for _, perm := range tc.allows {
			if err := az.Authorize(ctx, actor, perm, Target{Scope: acct}); err != nil {
				t.Errorf("%s: %s = %v", tc.name, perm, err)
			}
		}
		for _, perm := range tc.denies {
			if az.Authorize(ctx, actor, perm, Target{Scope: acct}) == nil {
				t.Errorf("%s: %s allowed", tc.name, perm)
			}
		}
	}
	if !slices.Equal(secretsOnly.Permissions, []Permission{PermSecretsRead}) {
		t.Errorf("the grant itself changed: %+v", secretsOnly)
	}
}

func TestPatternsAndMatrix(t *testing.T) {
	acct := store.NewID("acct")
	actor := &Actor{Grants: []Grant{
		{Role: RoleReadOnly, Scope: store.ServerScope()},
		{Role: RoleCollaborator, Scope: store.AccountScope(acct), Permissions: []Permission{"web.site.deploy", PermImpersonate}},
		{Role: RoleOwner, Scope: store.AccountScope(acct), Limit: []string{"dns.*"}},
	}}
	got := Patterns(actor)
	want := []string{"*.read", "core.impersonate", "dns.*", "web.site.deploy"}
	if !slices.Equal(got, want) {
		t.Errorf("patterns = %v", got)
	}
	if got := Patterns(nil); got == nil || len(got) != 0 {
		t.Errorf("nobody = %v", got)
	}

	account := []store.ScopeLevel{store.ScopeAccount}
	server := []store.ScopeLevel{store.ScopeServer}
	rows := MatrixFor([]PermissionInfo{
		{Name: "web.site.read", Levels: account}, {Name: "web.site.delete", Levels: account}, {Name: "network.ip.update", Levels: server},
		{Name: "core.account.update", Levels: account}, {Name: PermOverride, Levels: server}, {Name: PermImpersonate},
		{Name: "web.site.read", Levels: account}, {Name: "core.metrics.read", Levels: server}, {Name: "core.webhook.update", Levels: server},
		{Name: "core.audit.read"},
	})
	if len(rows) != 9 {
		t.Fatalf("rows = %+v", rows)
	}
	byName := map[Permission]map[Role]Access{}
	for _, r := range rows {
		byName[r.Permission] = r.Roles
	}
	for _, c := range []struct {
		perm Permission
		role Role
		want Access
	}{
		{"web.site.read", RoleAdmin, AccessEverywhere},
		{"web.site.read", RoleReadOnly, AccessOwnScope},
		{"web.site.delete", RoleOwner, AccessOwnScope},
		{"web.site.delete", RoleCollaborator, AccessNone},
		{"network.ip.update", RoleReseller, AccessNone},
		{"network.ip.update", RoleAdmin, AccessEverywhere},
		{"core.account.update", RoleOwner, AccessNone},
		{"core.account.update", RoleReseller, AccessOwnScope},
		{PermOverride, RoleAdmin, AccessByName},
		{PermOverride, RoleReseller, AccessNone},
		{PermOverride, RoleCollaborator, AccessNone},
		{PermImpersonate, RoleReseller, AccessByName},
		{PermImpersonate, RoleCollaborator, AccessByName},
		// Where a permission is checked decides who can use it: grants on
		// a reseller or an account never reach what only the server's
		// scope holds.
		{"core.metrics.read", RoleAdmin, AccessEverywhere},
		{"core.metrics.read", RoleReseller, AccessNone},
		{"core.metrics.read", RoleOwner, AccessNone},
		{"core.metrics.read", RoleReadOnly, AccessOwnScope},
		{"core.webhook.update", RoleReseller, AccessNone},
		{"core.audit.read", RoleOwner, AccessOwnScope},
		{"core.audit.read", RoleReseller, AccessOwnScope},
	} {
		if got := byName[c.perm][c.role]; got != c.want {
			t.Errorf("%s for %s = %s, want %s", c.perm, c.role, got, c.want)
		}
	}
	if len(Roles()) != 5 || Roles()[0].Role != RoleAdmin {
		t.Errorf("roles = %+v", Roles())
	}
	if !Known(PermUserRead, nil) || Known("web.site.read", nil) {
		t.Error("registered permissions are known, kinds' only with their kinds")
	}
}

// A token's grants are its person's, narrowed: special permissions stay
// with the person unless the token names them, the token's permissions
// limit every grant, and a token narrowed to accounts reaches them only,
// as their owner, through grants that cover them.
func TestTokenGrants(t *testing.T) {
	ctx := context.Background()
	reseller, customer, other := store.NewID("rsl"), store.NewID("acct"), store.NewID("acct")
	az := NewRoleAuthorizer(owners{customer: reseller, other: store.NewID("rsl")})
	admin := Grant{Role: RoleAdmin, Scope: store.ServerScope(), Permissions: []Permission{PermOverride, PermImpersonate}}
	res := Grant{Role: RoleReseller, Scope: store.ResellerScope(reseller)}
	readOnly := Grant{Role: RoleOwner, Scope: store.AccountScope(other), Limit: []string{"*.read"}}

	// A token with its person's access keeps every grant, without the
	// special permissions it doesn't name.
	got, err := TokenGrants(ctx, []Grant{admin, res}, nil, nil, az.Covers)
	if err != nil || len(got) != 2 || len(got[0].Permissions) != 0 || got[0].Scope != store.ServerScope() || got[0].Role != RoleAdmin {
		t.Fatalf("a token with its person's access = %+v, %v", got, err)
	}
	if len(admin.Permissions) != 2 {
		t.Error("narrowing changed the person's own grant")
	}
	// One that names a special permission keeps it.
	got, _ = TokenGrants(ctx, []Grant{admin}, []string{"web.*", string(PermImpersonate)}, nil, az.Covers)
	if len(got) != 1 || !slices.Equal(got[0].Permissions, []Permission{PermImpersonate}) || !slices.Contains(got[0].Limit, "web.*") {
		t.Errorf("a token that names a special permission = %+v", got)
	}
	// The token's permissions limit every grant, and a grant they leave
	// nothing of goes.
	got, _ = TokenGrants(ctx, []Grant{admin, readOnly}, []string{"web.site.update"}, nil, az.Covers)
	if len(got) != 1 || got[0].Role != RoleAdmin || !slices.Equal(got[0].Limit, []string{"web.site.update"}) {
		t.Errorf("a token that may update sites = %+v", got)
	}
	// Narrowed to an account, the server's and the reseller's grants reach
	// it as its owner; the reseller's doesn't reach another reseller's.
	got, err = TokenGrants(ctx, []Grant{admin, res}, nil, []store.ID{customer}, az.Covers)
	if err != nil || len(got) != 2 {
		t.Fatalf("a token for the customer = %+v, %v", got, err)
	}
	for _, g := range got {
		if g.Role != RoleOwner || g.Scope != store.AccountScope(customer) {
			t.Errorf("a token for the customer has %+v", g)
		}
	}
	if got, _ := TokenGrants(ctx, []Grant{res}, nil, []store.ID{other}, az.Covers); len(got) != 0 {
		t.Errorf("a reseller's token for another reseller's customer = %+v", got)
	}
	// Without a way to tell which accounts a grant reaches, a token
	// narrowed to accounts has nothing.
	if got, err := TokenGrants(ctx, []Grant{admin}, nil, []store.ID{customer}, nil); err != nil || len(got) != 0 {
		t.Errorf("accounts with nothing to tell what reaches them = %+v, %v", got, err)
	}
	broken := errors.New("the directory is gone")
	if _, err := TokenGrants(ctx, []Grant{admin}, nil, []store.ID{customer}, func(context.Context, store.Scope, store.Scope) (bool, error) {
		return false, broken
	}); !errors.Is(err, broken) {
		t.Errorf("a failure to tell = %v", err)
	}
}
