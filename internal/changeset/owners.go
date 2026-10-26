package changeset

import (
	"context"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// What a module's hook makes on the server for a resource someone changes,
// such as an app's firewall openings, may stand though the actor's grants
// don't reach the server's kinds (decision D8 in
// docs/architecture/decisions.md). Only kinds that say whom their resources
// are for (store.OwnersKind) take part, and such a change stands only as
// made for those owners: each of them an account's or a reseller's resource
// the change set changes with the actor's own grants, so nobody gets
// anything made on the server for what they couldn't change themselves.
// Everything else every change goes through still holds it: validation,
// the validate hooks, which keep plans' limits and keep what is made for one
// owner from reaching another's, and the rules.

// ownersChange is a change the actor's grants don't reach that may stand as
// made for other resources: it does when the change set changes each of
// them with the actor's own grants.
type ownersChange struct {
	// index is where the change is in the change set.
	index  int
	owners []store.ID
	perm   auth.Permission
	r      *store.Resource
	title  string
	// cause is why the authorizer refused the change, which the audit log
	// records, and answer what the request gets if it stays refused.
	cause, answer error
}

// ownersOf returns the resources a change the actor's grants don't reach is
// for, when it may stand as made for them: a change of a server resource
// whose kind keeps what capabilities make for others (store.OwnersKind),
// which a module's hook added, or which an undo reverts as a module's hook
// made it. What a request asks for itself, and what add-ons' and rules'
// hooks add, is never made for anyone.
func (p *draft) ownersOf(kind store.Kind, source Source, next, old *store.Resource) ([]store.ID, bool) {
	k, ok := kind.(store.OwnersKind)
	if !ok || next.Scope.Level != store.ScopeServer {
		return nil, false
	}
	switch {
	case source.Type == "module":
	case source == RequestSource && p.madeFor[next.ID]:
	default:
		return nil, false
	}
	owners, ok := k.ChangeOwners(next, old)
	if !ok || len(owners) == 0 || slices.Contains(owners, next.ID) {
		return nil, false
	}
	return owners, true
}

// holdForOwners keeps a change until the change set is planned, in place of
// what was kept for the same change before, as when a hook rewrote it.
func (p *draft) holdForOwners(h ownersChange) {
	p.forOwners = slices.DeleteFunc(p.forOwners, func(o ownersChange) bool { return o.index == h.index })
	p.forOwners = append(p.forOwners, h)
}

// indexOf returns where a change is in the change set.
func (p *draft) indexOf(c *ResourceChange) int {
	for i := range p.cs.Changes {
		if &p.cs.Changes[i] == c {
			return i
		}
	}
	return -1
}

// settleOwners refuses the first change that stood only as made for others
// unless everything it is for is an account's or a reseller's resource the
// change set changes with the actor's own grants, as the request a module's
// hook made it for does. A server resource someone may change isn't one:
// what is made for it is the server's to make. requested is how many
// changes the request asked for.
func (e *Engine) settleOwners(ctx context.Context, p *draft, actor *auth.Actor, requested int) error {
	for _, h := range p.forOwners {
		if p.ownersAllowed(ctx, h.owners) {
			continue
		}
		p.recorded = true
		e.audit(ctx, actor, string(h.perm), h.r, "", events.OutcomeDenied, h.cause, h.title)
		n := requested
		if h.index >= requested {
			n = len(p.cs.Changes)
		}
		return atChange(h.answer, h.index, n)
	}
	return nil
}

// ownersAllowed reports whether each owner is a resource of an account or
// a reseller the change set changes with the actor's own grants.
func (p *draft) ownersAllowed(ctx context.Context, owners []store.ID) bool {
	for _, id := range owners {
		if !p.allowed[id] {
			return false
		}
		r, err := p.view.Get(ctx, id)
		if err != nil || (r.Scope.Level != store.ScopeAccount && r.Scope.Level != store.ScopeReseller) {
			return false
		}
	}
	return true
}

// maxUndoDepth bounds how far back an undo of undos is followed to find
// what modules' hooks made for others.
const maxUndoDepth = 64

// madeForOthers lists the resources of a change set that modules' hooks
// changed for others, which undoing it reverts as they were made: what its
// own modules' hooks changed and, for an undo, what the change set it undid
// had them change, which it changed back. A chain of undos too long to
// follow makes nothing for others.
func (e *Engine) madeForOthers(ctx context.Context, cs *ChangeSet) (map[store.ID]bool, error) {
	out := map[store.ID]bool{}
	for depth := 0; ; depth++ {
		if depth > maxUndoDepth {
			return map[store.ID]bool{}, nil
		}
		for _, c := range cs.Changes {
			if c.Source.Type == "module" {
				out[c.ID] = true
			}
		}
		if cs.UndoOf == "" {
			return out, nil
		}
		prev, err := e.Get(ctx, cs.UndoOf)
		if err != nil {
			return nil, err
		}
		cs = prev
	}
}
