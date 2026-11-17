package builder

import (
	"context"
	"encoding/json"
	"reflect"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// ErrUsesAdminOnly refuses a change that sets what restarts on a build of
// an account, or what checks it, unless an admin or the module the recipe
// is made for makes it.
var ErrUsesAdminOnly = i18n.Define("builder.uses_admin_only", 403,
	"Only an admin, or the module a build is made for, chooses which services restart on a build of an account and the checks that confirm it.")

// ErrOwnedRecipe refuses deleting a recipe made for a resource that runs
// on its build, such as a site, which lets it go itself.
var ErrOwnedRecipe = i18n.Define("builder.owned_recipe", 409,
	"This recipe was made for {owner}, which runs on its build. Have {owner} stop asking the builder for its runtime, or delete it, and the recipe goes with it.")

// Hooks implements modules.HookProvider. The services a recipe restarts
// and the checks it runs act beyond the build itself: the agent restarts
// the services and the panel runs the checks. On a recipe of an account,
// only the module that made it for its owner through builder.runtimes,
// whose hook adds the change, or an admin sets them; the account's own
// people change everything else of it. A recipe made for a resource goes
// when that resource lets it go, not before, as its services run from the
// recipe's link.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	var out []hooks.Registration
	for _, op := range []string{"create", "update"} {
		out = append(out, hooks.Registration{
			Point: hooks.KindPoint(Recipe.Name(), op, changeset.StageValidate), Kind: hooks.Validate, Owner: "module:builder",
			Security: true, Label: "Builds of accounts restart and check only what their owner asks",
			OnValidate: func(ctx context.Context, c *hooks.Context) error { return checkUses(ctx, svc, c) },
		})
	}
	out = append(out, hooks.Registration{
		Point: hooks.KindPoint(Recipe.Name(), "delete", changeset.StageValidate), Kind: hooks.Validate, Owner: "module:builder",
		Label: "Builds made for a resource go with it", OnValidate: checkOwnedDelete,
	})
	return out
}

// checkOwnedDelete refuses deleting a recipe made for a resource that stays
// as the change set leaves it. The owner's module releases the recipe in
// the change that lets it go, and an undo puts back what it undoes; a
// recipe whose owner is gone, or in another scope, goes as any other.
func checkOwnedDelete(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Op != changeset.OpDelete || ch.Source.Type == hooks.OwnerModule || c.ChangeSet != nil && c.ChangeSet.UndoOf != "" {
		return nil
	}
	owner := store.ID(ch.Labels[capabilities.OwnerLabel])
	rd, ok := store.ReaderFrom(ctx)
	if owner == "" || !ok {
		return nil
	}
	o, err := rd.Get(ctx, owner)
	switch {
	case store.ErrNotFound.Is(err):
		return nil
	case err != nil:
		return err
	case o.Deleted() || ch.Scope.Level != store.ScopeServer && o.Scope != ch.Scope:
		return nil
	}
	name := string(owner)
	var named struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(o.Spec, &named) == nil && named.Name != "" {
		name = named.Name
	}
	return ErrOwnedRecipe.New("owner", name)
}

// uses are what a recipe does beyond building: what restarts on it and
// what checks it.
type uses struct {
	Restart []string                `json:"restart"`
	Checks  []reconcile.HealthCheck `json:"checks"`
}

func usesOf(spec json.RawMessage) uses {
	var u uses
	if len(spec) > 0 {
		_ = json.Unmarshal(spec, &u)
	}
	if len(u.Restart) == 0 {
		u.Restart = nil
	}
	if len(u.Checks) == 0 {
		u.Checks = nil
	}
	return u
}

func (u uses) same(o uses) bool { return reflect.DeepEqual(u, o) }

// checkUses lets a change of a recipe of an account set its restarts and
// checks when they stay as they are, when a module's hook added the
// change, when a server admin asked for it, or when an undo puts back what
// the recipe had before the change it undoes.
func checkUses(ctx context.Context, svc *modules.Services, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Scope.Level == store.ScopeServer || (ch.Op != changeset.OpCreate && ch.Op != changeset.OpUpdate) {
		return nil
	}
	after, before := usesOf(ch.After), usesOf(ch.Before)
	if after.same(before) {
		return nil
	}
	if ch.Source.Type == hooks.OwnerModule {
		return nil
	}
	if ch.Source != changeset.RequestSource {
		return ErrUsesAdminOnly.New()
	}
	if c.Requested != nil && usesOf(c.Requested.After).same(before) {
		// The person didn't ask for it; the hooks that rewrote the change
		// did, which only modules may.
		if rewrittenByModules(c) {
			return nil
		}
		return ErrUsesAdminOnly.New()
	}
	if serverAdmin(ctx, svc, c.Actor, ch.Op) || undoes(ctx, svc, c.ChangeSet, ch, after) {
		return nil
	}
	return ErrUsesAdminOnly.New()
}

// serverAdmin reports whether the actor may make the change on the whole
// server, as an admin may.
func serverAdmin(ctx context.Context, svc *modules.Services, actor *auth.Actor, op changeset.Op) bool {
	if actor == nil {
		return false
	}
	if svc != nil && svc.Authorizer != nil {
		return svc.Authorizer.Authorize(ctx, actor, auth.KindPermission(Recipe.Name(), string(op)), auth.Target{Scope: store.ServerScope()}) == nil
	}
	for _, g := range actor.Grants {
		if g.Role == auth.RoleAdmin && g.Scope.Level == store.ScopeServer && g.Object == "" {
			return true
		}
	}
	return false
}

// undoes reports whether the change is an undo's that puts back the
// restarts and checks the recipe had before the change set it undoes
// changed them, which were set as this hook allowed then.
func undoes(ctx context.Context, svc *modules.Services, cs *changeset.ChangeSet, ch *changeset.ResourceChange, after uses) bool {
	if cs == nil || cs.UndoOf == "" || svc == nil || svc.Pipeline == nil {
		return false
	}
	orig, err := svc.Pipeline.Get(ctx, cs.UndoOf)
	if err != nil {
		return false
	}
	for _, oc := range orig.Changes {
		if oc.ID == ch.ID && oc.Kind == ch.Kind && (oc.Op == changeset.OpUpdate || oc.Op == changeset.OpDelete || oc.Op == changeset.OpAction) &&
			usesOf(oc.Before).same(after) {
			return true
		}
	}
	return false
}

// rewrittenByModules reports whether every hook that changed the change a
// validate hook decides on is a module's.
func rewrittenByModules(c *hooks.Context) bool {
	if c.ChangeSet == nil {
		return false
	}
	at := -1
	for i := range c.ChangeSet.Changes {
		if &c.ChangeSet.Changes[i] == c.Change {
			at = i
		}
	}
	found := false
	for _, con := range c.ChangeSet.Contributions {
		for _, i := range con.Changes {
			if i != at {
				continue
			}
			if con.Source.Type != hooks.OwnerModule {
				return false
			}
			found = true
		}
	}
	return found
}
