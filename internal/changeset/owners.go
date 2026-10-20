package changeset

import (
	"context"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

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
// unless the change set changes everything it is for with the actor's own
// grants, as the request a module's hook made it for does. requested is how
// many changes the request asked for.
func (e *Engine) settleOwners(ctx context.Context, p *draft, actor *auth.Actor, requested int) error {
	for _, h := range p.forOwners {
		if !slices.ContainsFunc(h.owners, func(id store.ID) bool { return !p.allowed[id] }) {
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

// madeForOthers lists the resources of a change set that modules' hooks
// changed for others, which undoing it reverts as they were made. Every
// change of an undo reverts what was there, so undoing an undo puts back
// what was made for others too.
func madeForOthers(cs *ChangeSet) map[store.ID]bool {
	out := map[store.ID]bool{}
	for _, c := range cs.Changes {
		if c.Source.Type == "module" || cs.UndoOf != "" {
			out[c.ID] = true
		}
	}
	return out
}
