package ai

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// terminalHooks keep assistant terminals to their people: each sets up
// their own alone, with a system user no other has, and it goes when they
// do.
func (m *Module) terminalHooks(svc *modules.Services) []hooks.Registration {
	const owner = "module:ai"
	var out []hooks.Registration
	for _, op := range []string{"create", "update"} {
		out = append(out, hooks.Registration{
			Point: hooks.KindPoint(Terminal.Name(), op, changeset.StageValidate), Kind: hooks.Validate, Owner: owner,
			Security: true, Failure: hooks.Block, Deadline: 5 * time.Second, Label: "Assistant",
			OnValidate: func(ctx context.Context, c *hooks.Context) error {
				if err := ownTerminalOnly(ctx, c); err != nil {
					return err
				}
				return ownSystemUser(ctx, c)
			},
		})
	}
	// The panel's users are a kind of their own, whose points are there
	// whenever its package is.
	person := identity.UserKind.Name()
	for _, r := range []hooks.Registration{{
		Point: hooks.KindPoint(person, "delete", changeset.StagePlan), Kind: hooks.Modify, Owner: owner,
		// Without it the terminal's reconciler still takes what it kept off
		// the server once its person is gone.
		Failure: hooks.Allow, Deadline: 5 * time.Second, Label: "Assistant",
		OnModify: m.deletePersonsTerminal,
	}, {
		Point: hooks.Point(person + ".*.applied"), Kind: hooks.Observe, Owner: owner,
		OnObserve: m.personChanged,
	}} {
		if svc != nil && svc.Hooks != nil && svc.Hooks.Registry != nil && len(svc.Hooks.Registry.Matching(r.Point)) > 0 {
			out = append(out, r)
		}
	}
	return out
}

// ownTerminalOnly has people set up assistant terminals for themselves
// alone: whose terminal it is accepts the vendor's terms for its program,
// which nobody does for someone else. Undoing a change brings back what
// its person had accepted, whoever undoes it.
func ownTerminalOnly(_ context.Context, c *hooks.Context) error {
	if c.Change == nil || c.Actor == nil || c.Actor.Type == auth.ActorSystem || (c.ChangeSet != nil && c.ChangeSet.UndoOf != "") {
		return nil
	}
	var spec TerminalSpec
	if err := json.Unmarshal(c.Change.After, &spec); err != nil {
		return i18n.Invalid(i18n.Field("spec", i18n.ErrBadValue, "reason", "the spec isn't an assistant terminal's"))
	}
	if person := c.Actor.Person(); person == "" || person != spec.User {
		return ErrTerminalNotYours.New()
	}
	return nil
}

// ownSystemUser refuses a terminal whose program would run as the system
// user of another, whose sign-in it could then read. That user's name comes
// from the terminal's ID, which whoever makes one may choose, and is short
// enough to find an ID for that gives the name of another.
func ownSystemUser(ctx context.Context, c *hooks.Context) error {
	if c.Change == nil {
		return nil
	}
	user := terminalUser(c.Change.ID)
	shares := func(other store.ID) bool { return other != c.Change.ID && terminalUser(other) == user }
	taken := i18n.Invalid(i18n.Field("id", i18n.ErrBadValue, "reason", "another assistant terminal has the system user it stands for"))
	if c.ChangeSet != nil {
		for _, ch := range c.ChangeSet.Changes {
			if ch.Kind == Terminal.Name() && shares(ch.ID) {
				return taken
			}
		}
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	for q := (store.Query{Kind: Terminal.Name(), Limit: store.MaxLimit}); ; {
		list, next, err := Terminal.List(ctx, rd, q)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(list, func(o *store.Object[TerminalSpec, TerminalStatus]) bool { return shares(o.ID) }) {
			return taken
		}
		if next == "" {
			return nil
		}
		q.Cursor = next
	}
}

// deletePersonsTerminal deletes someone's assistant terminal with them, so
// the preview shows it and undoing the change brings both back.
func (m *Module) deletePersonsTerminal(ctx context.Context, c *hooks.Context) error {
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	if az, ok := auth.AuthorizerFrom(ctx); ok && c.Actor != nil &&
		az.Authorize(ctx, c.Actor, auth.KindPermission(Terminal.Name(), "delete"), auth.Target{Scope: store.ServerScope()}) != nil {
		// Someone who may delete people and not this: the reconciler clears
		// up after them.
		return nil
	}
	deleting := map[store.ID]bool{}
	for _, ch := range c.ChangeSet.Changes {
		if ch.Op == changeset.OpDelete {
			deleting[ch.ID] = true
		}
	}
	for _, i := range c.Changes {
		obj, err := terminalOf(ctx, rd, c.ChangeSet.Changes[i].ID)
		if err != nil {
			return err
		}
		if obj == nil || deleting[obj.ID] {
			continue
		}
		if err := capabilities.Contribute(c.ChangeSet, []changeset.Change{{Op: changeset.OpDelete, Kind: Terminal.Name(), ID: obj.ID}}); err != nil {
			return err
		}
	}
	return nil
}

// personChanged has the terminals of people who changed reconciled, which
// takes what the terminal of someone who is gone kept off the server.
func (m *Module) personChanged(ctx context.Context, c *hooks.Context) {
	svc := m.services()
	if svc == nil || svc.Modules == nil || svc.Store == nil {
		return
	}
	for _, i := range c.Changes {
		ch := c.ChangeSet.Changes[i]
		if ch.Op != changeset.OpDelete {
			continue
		}
		if obj, err := terminalOf(ctx, svc.Store, ch.ID); err == nil && obj != nil {
			svc.Modules.Enqueue(obj.ID, "its person is gone")
		}
	}
}
