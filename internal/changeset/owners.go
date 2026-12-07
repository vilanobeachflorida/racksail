package changeset

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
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
// That is settled where the authorizer refused the change, so a change
// that doesn't stand is refused there and then, as every change the
// actor's grants don't allow is, before anything else runs for it.
// Everything else every change goes through still holds one that stands:
// validation, the validate hooks, which keep plans' limits and keep what
// is made for one owner from reaching another's, and the rules.

// madeForOwners reports whether a change the authorizer refused stands as
// made for others: its kind keeps what capabilities make for others
// (ownersOf), and the change set changes every one of its owners, an
// account's or a reseller's resource, with the actor's own grants.
func (e *Engine) madeForOwners(ctx context.Context, p *draft, actor *auth.Actor, kind store.Kind, source Source, next, old *store.Resource) bool {
	owners, ok := p.ownersOf(kind, source, next, old)
	if !ok {
		return false
	}
	for _, id := range owners {
		if !e.changedWithOwnGrants(ctx, p, actor, id) {
			return false
		}
	}
	return true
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

// changedWithOwnGrants reports whether the change set changes a resource of
// an account or a reseller with the actor's own grants. It looks at every
// change the change set has so far, planned or still to be checked, as
// hooks' contributions are while the first of them is, and at the
// request's changes still to be planned, as an undo's are, which reverts
// what a hook made before the request's changes that it was made for. The
// authorizer answers by grants and stored state alone, so asking about a
// change before its turn answers as its turn will.
func (e *Engine) changedWithOwnGrants(ctx context.Context, p *draft, actor *auth.Actor, id store.ID) bool {
	op, action, kind, scope, ok := p.changeOf(id)
	if !ok {
		return false
	}
	if op != OpCreate {
		// A resource that is there is where it is, whatever a hook said.
		r, err := p.view.Get(ctx, id)
		if err != nil {
			return false
		}
		scope = r.Scope
	}
	if scope.Level != store.ScopeAccount && scope.Level != store.ScopeReseller {
		return false
	}
	operation := string(op)
	if op == OpAction {
		operation = action
	}
	target := auth.Target{Scope: scope, Object: id}
	if op == OpCreate {
		target.Object = ""
	}
	return e.opts.Authorizer.Authorize(ctx, actor, auth.KindPermission(kind, operation), target) == nil
}

// changeOf finds the first change of a resource in the change set, or among
// the request's changes still to be planned.
func (p *draft) changeOf(id store.ID) (op Op, action, kind string, scope store.Scope, ok bool) {
	for _, c := range p.cs.Changes {
		if c.ID == id {
			return c.Op, c.Action, c.Kind, c.Scope, true
		}
	}
	for _, c := range p.requested {
		if c.ID == id {
			return c.Op, c.Action, c.Kind, c.Scope, true
		}
	}
	return "", "", "", store.Scope{}, false
}

// ownersOfMade lists the resources that what modules' hooks changed for
// others in a change set was made for, as its kinds say (ownersOf): an
// undo reverts those changes as made for the same resources.
func (e *Engine) ownersOfMade(ctx context.Context, cs *ChangeSet) (map[store.ID]bool, error) {
	madeFor, err := e.madeForOthers(ctx, cs)
	if err != nil {
		return nil, err
	}
	out := map[store.ID]bool{}
	for _, c := range cs.Changes {
		if !madeFor[c.ID] || c.Scope.Level != store.ScopeServer {
			continue
		}
		kind, ok := e.opts.Kinds.Get(c.Kind)
		if !ok {
			continue
		}
		k, ok := kind.(store.OwnersKind)
		if !ok {
			continue
		}
		next, old := c.states(cs.CreatedAt)
		owners, ok := k.ChangeOwners(next, old)
		if !ok {
			continue
		}
		for _, id := range owners {
			out[id] = true
		}
	}
	return out, nil
}

// states returns the resource as a change left it, deleted at the time
// given for a delete, and as the change found it, nil for a create.
func (c ResourceChange) states(at time.Time) (next, old *store.Resource) {
	state := func(spec json.RawMessage, labels map[string]string) *store.Resource {
		return &store.Resource{Meta: store.Meta{ID: c.ID, Kind: c.Kind, Scope: c.Scope, Server: c.Server, Labels: labels}, Spec: spec}
	}
	switch c.Op {
	case OpCreate:
		return state(c.After, c.Labels), nil
	case OpDelete:
		old = state(c.Before, c.Labels)
		next = old.Clone()
		next.DeletedAt = &at
		return next, old
	}
	return state(c.After, c.Labels), state(c.Before, c.LabelsBefore)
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
