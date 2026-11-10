package performance

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A comparison records who made its change, so that what Racksail does
// with the change on its own afterwards, rolling it back when it measured
// worse, has no more access than they have. Racksail's own changes, such
// as auto-tune's, act within the target's scope only.

// makerOf is who an actor is, as a comparison records it, with what an API
// token was narrowed to.
func makerOf(a *auth.Actor) *Maker {
	if a == nil {
		return nil
	}
	return &Maker{
		Type: string(a.Type), ID: a.ID, Name: a.Name, User: a.Person(),
		Limit: slices.Clone(a.Limit), Accounts: slices.Clone(a.Accounts),
	}
}

// sameMaker says two records name the same maker, narrowed the same way,
// whatever it was called.
func sameMaker(a, b *Maker) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Type == b.Type && a.ID == b.ID && a.User == b.User &&
		slices.Equal(a.Limit, b.Limit) && slices.Equal(a.Accounts, b.Accounts)
}

// withinScope narrows an actor of Racksail's own to one scope: an
// account's owner, a reseller, or the whole server's admin.
func withinScope(a *auth.Actor, scope store.Scope) *auth.Actor {
	switch scope.Level {
	case store.ScopeAccount:
		a.Grants = []auth.Grant{{Role: auth.RoleOwner, Scope: scope}}
	case store.ScopeReseller:
		a.Grants = []auth.Grant{{Role: auth.RoleReseller, Scope: scope}}
	default:
		a.Grants = []auth.Grant{{Role: auth.RoleAdmin, Scope: store.ServerScope()}}
	}
	return a
}

// submitWithin submits changes Racksail makes on its own as one change set
// for each scope the changed resources are in, each acting within its
// scope only, so a change of one account's resources can't reach another
// account's. A resource that is gone already needs no change.
func (m *Module) submitWithin(ctx context.Context, name, title string, changes []changeset.Change) error {
	svc := m.services()
	byScope := map[store.Scope][]changeset.Change{}
	var scopes []store.Scope
	for _, ch := range changes {
		scope := ch.Scope
		if ch.Op != changeset.OpCreate {
			r, err := svc.Store.Get(ctx, ch.ID)
			switch {
			case store.ErrNotFound.Is(err) || err == nil && r.Deleted() && ch.Op == changeset.OpDelete:
				continue
			case err != nil:
				return err
			}
			scope = r.Scope
		}
		if _, ok := byScope[scope]; !ok {
			scopes = append(scopes, scope)
		}
		byScope[scope] = append(byScope[scope], ch)
	}
	var errs []error
	for _, scope := range scopes {
		req := changeset.Request{Actor: withinScope(auth.System(name), scope), Title: title, Changes: byScope[scope]}
		if _, err := svc.Pipeline.Submit(ctx, req); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// rollbackActor is who rolls back on its own a change that measured worse:
// Racksail, acting for whoever made the change with the access they have
// now, so a rollback never does what they couldn't. A person's change is
// rolled back with their grants; an API token's, while the token still
// works, with its person's grants narrowed as the token narrows them; and
// a change Racksail made itself within the comparison's scope. It returns
// nil for whatever else made the change, an automation, an add-on or the
// assistant, whose access may be narrower than their person's in ways a
// comparison doesn't record, and when who made the change isn't recorded,
// is gone, turned off or revoked, or there is no directory of users to
// ask. The change then waits for a person to keep it or roll it back.
func (m *Module) rollbackActor(ctx context.Context, c *comparisonObj) *auth.Actor {
	by := c.Spec.MadeBy
	if by == nil {
		return nil
	}
	switch auth.ActorType(by.Type) {
	case auth.ActorSystem:
		if by.User != "" {
			return nil
		}
		return withinScope(auth.System("performance"), c.Scope)
	case auth.ActorUser, auth.ActorToken:
	default:
		return nil
	}
	svc := m.services()
	if by.User == "" || svc == nil || svc.Identity == nil {
		return nil
	}
	u, err := svc.Identity.User(ctx, by.User)
	if err != nil || u.Disabled {
		return nil
	}
	a := auth.System("performance")
	a.User, a.UserName = u.ID, u.Username
	if by.Type == string(auth.ActorUser) {
		a.Grants = make([]auth.Grant, len(u.Grants))
		for i, g := range u.Grants {
			a.Grants[i] = g.Clone()
		}
		return a
	}
	signIns, ok := svc.Identity.(auth.SignInChecker)
	if !ok || !signIns.SignedIn(ctx, &auth.Actor{Type: auth.ActorToken, ID: by.ID, Name: by.Name, User: by.User}) {
		return nil
	}
	grants, err := tokenGrants(ctx, svc.Authorizer, u.Grants, by.Limit, by.Accounts)
	if err != nil {
		m.log().Warn("narrowing a rollback to what the token that made the change may do", "comparison", c.ID, "error", err)
		return nil
	}
	if len(grants) == 0 {
		return nil
	}
	a.Grants, a.Limit, a.Accounts = grants, slices.Clone(by.Limit), slices.Clone(by.Accounts)
	return a
}

// tokenGrants narrows a person's grants as signing in with an API token
// narrows them: special permissions stay with the person unless the token
// names them, the token's permissions limit every grant, and grants on the
// server or a reseller reach the token's accounts only, as their owner.
// Without a way to tell which accounts a grant reaches, a token narrowed
// to accounts has nothing.
func tokenGrants(ctx context.Context, az auth.Authorizer, grants []auth.Grant, limit []string, accounts []store.ID) ([]auth.Grant, error) {
	gc, _ := az.(auth.GrantChecker)
	if len(accounts) > 0 && gc == nil {
		return nil, nil
	}
	var out []auth.Grant
	for _, g := range grants {
		n := g.Clone()
		n.Permissions = slices.DeleteFunc(n.Permissions, func(p auth.Permission) bool {
			return p.Special() && !slices.Contains(limit, string(p))
		})
		narrowed, ok := auth.NarrowLimit(g.Limit, limit)
		if !ok {
			continue
		}
		n.Limit = narrowed
		if len(accounts) == 0 {
			out = append(out, n)
			continue
		}
		for _, id := range accounts {
			scope := store.AccountScope(id)
			reaches, err := gc.Covers(ctx, g.Scope, scope)
			if err != nil {
				return nil, err
			}
			if !reaches {
				continue
			}
			on := n.Clone()
			on.Scope = scope
			if on.Role == auth.RoleAdmin || on.Role == auth.RoleReseller {
				on.Role = auth.RoleOwner
			}
			out = append(out, on)
		}
	}
	return out, nil
}

// recordMaker is the modify hook of a comparison's create: the comparison
// records the change set's actor as who made the change, whatever the
// request said.
func (m *Module) recordMaker(ctx context.Context, c *hooks.Context) error {
	maker := makerOf(c.Actor)
	for _, i := range c.Changes {
		ch := &c.ChangeSet.Changes[i]
		if ch.Kind != Comparison.Name() || ch.Op != changeset.OpCreate {
			continue
		}
		doc, err := decodeDoc(ch.After)
		if err != nil {
			return err
		}
		if maker == nil {
			delete(doc, "madeBy")
		} else {
			doc["madeBy"] = maker
		}
		ch.After = mustJSON(doc)
	}
	return nil
}

// checkMaker is the validate hook of a comparison's create that holds who
// made the change to the change set's actor, for comparisons a hook adds
// as well as those asked for: nobody records a change as someone else's,
// least of all as Racksail's own.
func (m *Module) checkMaker(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Kind != Comparison.Name() || ch.Op != changeset.OpCreate {
		return nil
	}
	var spec struct {
		MadeBy *Maker `json:"madeBy"`
	}
	if err := json.Unmarshal(ch.After, &spec); err != nil {
		return err
	}
	if spec.MadeBy == nil || sameMaker(spec.MadeBy, makerOf(c.Actor)) {
		return nil
	}
	return i18n.Invalid(ErrNotMaker.New().At("spec.madeBy"))
}
