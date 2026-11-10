package performance

import (
	"context"
	"encoding/json"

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

// makerOf is who an actor is, as a comparison records it.
func makerOf(a *auth.Actor) *Maker {
	if a == nil {
		return nil
	}
	return &Maker{Type: string(a.Type), ID: a.ID, Name: a.Name, User: a.Person()}
}

// sameMaker says two records name the same maker, whatever it was called.
func sameMaker(a, b *Maker) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Type == b.Type && a.ID == b.ID && a.User == b.User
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

// rollbackActor is who rolls back on its own a change that measured worse:
// Racksail, acting for whoever made the change with the access they have
// now, so a rollback never does what they couldn't. A change Racksail made
// itself is rolled back within the comparison's scope. It returns nil when
// nobody's access is known: who made the change isn't recorded, they are
// gone or turned off, or there is no directory of users to ask. The change
// then waits for a person to keep it or roll it back.
func (m *Module) rollbackActor(ctx context.Context, c *comparisonObj) *auth.Actor {
	by := c.Spec.MadeBy
	switch {
	case by == nil:
		return nil
	case by.Type == string(auth.ActorSystem) && by.User == "":
		return withinScope(auth.System("performance"), c.Scope)
	case by.User == "":
		return nil
	}
	svc := m.services()
	if svc == nil || svc.Identity == nil {
		return nil
	}
	u, err := svc.Identity.User(ctx, by.User)
	if err != nil || u.Disabled {
		return nil
	}
	a := auth.System("performance")
	a.User, a.UserName = u.ID, u.Username
	a.Grants = make([]auth.Grant, len(u.Grants))
	for i, g := range u.Grants {
		a.Grants[i] = g.Clone()
	}
	return a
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
